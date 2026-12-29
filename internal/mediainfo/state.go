package mediainfo

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
)

// PluginID is the stable identifier used by the plugin manager and the APIs.
const PluginID = "mediainfo-keeper"

// configHasEnabledKey reports whether a persisted mediainfo.config document
// already carries the plugin master switch. Documents written before the switch
// existed do not, and must be migrated instead of silently defaulted to off.
func configHasEnabledKey(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &probe); err != nil {
		return false
	}
	_, ok := probe["enabled"]
	return ok
}

// legacyConfigActive reports whether an unmigrated settings document carries
// evidence that the operator configured MediaInfoKeeper, so the upgrade keeps it
// on instead of silently disabling a working installation.
//
// Only keys physically present in the stored document count: an omitted switch
// inherits an active default from DefaultConfig, and an omitted JSON root falls
// back to the default DATA_DIR/mediainfo path. Treating either inherited value as
// operator intent would resurrect a legacy all-false row — and the empty object
// `{}` — as an enabled plugin.
func legacyConfigActive(rawMap map[string]json.RawMessage) bool {
	for _, key := range []string{
		"enable_mediainfo_prefetch",
		"extract_mediainfo_on_item_detail",
		"delete_mediainfo_json_on_remove",
		"watch_strm_content_changes",
	} {
		rawValue, ok := rawMap[key]
		if !ok {
			continue
		}
		var on bool
		if err := json.Unmarshal(rawValue, &on); err == nil && on {
			return true
		}
	}
	if rawRoot, ok := rawMap["mediainfo_json_root_folder"]; ok {
		var root string
		if err := json.Unmarshal(rawRoot, &root); err == nil {
			return strings.TrimSpace(root) != ""
		}
	}
	return false
}

// Enabled reports the plugin master switch stored inside mediainfo.config.
func (s *Service) Enabled() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Enabled
}

// SetEnabled flips the plugin master switch while preserving every persisted
// sub-option, the JSON root folder and the retry/concurrency limits.
//
// It shares the persistMu-serialized save path with SaveConfig so a concurrent
// settings save can never resurrect the switch or clobber a sibling option, and
// disabling runs the same teardown as an explicit config save.
func (s *Service) SetEnabled(enabled bool) error {
	if s == nil {
		return nil
	}
	s.persistMu.Lock()
	defer s.persistMu.Unlock()

	s.mu.RLock()
	next := s.cfg
	s.mu.RUnlock()
	if next.Enabled == enabled {
		return nil
	}
	next.Enabled = enabled
	_, err := s.saveConfigLocked(next)
	return err
}

// stopAllWork retires the current configuration generation.
//
// Bumping the generation isolates in-flight and queued work instead of tearing
// down the worker pool: the dispatcher drops jobs from older generations before
// they run, running workers keep their dedup marks keyed by their own generation
// so they can never delete a mark created by the new epoch, and pending prefetch
// timers are cancelled. Nothing that belongs to the fresh state is cleared, so a
// quick disable/enable cycle cannot revive stale probes.
func (s *Service) stopAllWork() {
	gen := s.generation.Add(1)

	// Rotate the generation context: cancelling the previous epoch aborts
	// in-flight probes and writes immediately, while the fresh context serves
	// work enqueued under the new generation.
	s.genMu.Lock()
	oldCancel := s.genCancel
	s.genCtx, s.genCancel = context.WithCancel(s.ctx)
	s.genMu.Unlock()
	if oldCancel != nil {
		oldCancel()
	}

	s.queueMu.Lock()
	kept := s.queue[:0]
	for _, job := range s.queue {
		// Jobs enqueued after the bump carry the new generation and must survive;
		// everything older is retired, and dropping its mark is safe because dedup
		// guarantees a mark of generation G belongs to exactly one enqueue.
		if job.generation == gen {
			kept = append(kept, job)
			continue
		}
		if cur, ok := s.inFlight[job.itemID]; ok && cur == job.generation {
			delete(s.inFlight, job.itemID)
		}
	}
	dropped := len(s.queue) - len(kept)
	s.queue = kept
	if dropped > 0 {
		s.waitingCount.Add(int32(-dropped))
	}
	s.queueCond.Broadcast()
	s.queueMu.Unlock()

	s.prefetchMu.Lock()
	for id, entry := range s.prefetchSessions {
		// Keep timers scheduled for the new generation, drop every older one.
		if entry.gen == gen {
			continue
		}
		entry.cancel()
		delete(s.prefetchSessions, id)
	}
	s.prefetchMu.Unlock()
}

// active reports whether the plugin master switch allows hook work to proceed.
func (s *Service) active() bool {
	return s != nil && s.Enabled()
}

// ErrPluginDisabled is returned when a MediaInfo operation is requested while the
// plugin master switch is off, so the admin UI can show an actionable message.
var ErrPluginDisabled = errors.New("MediaInfoKeeper 插件未启用，请先在管理后台启用插件")

// SetEnabledChangeHook registers a callback invoked after the master switch has
// actually changed and been applied. It is used to clear runtime-only state in
// migrated modules (e.g. introskip playback sessions) immediately on disable.
func (s *Service) SetEnabledChangeHook(fn func(enabled bool)) {
	if s == nil {
		return
	}
	s.enabledHookMu.Lock()
	s.onEnabledChange = fn
	s.enabledHookMu.Unlock()
}

func (s *Service) fireEnabledChange(enabled bool) {
	s.enabledHookMu.RLock()
	fn := s.onEnabledChange
	s.enabledHookMu.RUnlock()
	if fn != nil {
		fn(enabled)
	}
}

// ActiveContext returns a context bound to the current enabled generation. When
// the plugin is disabled (or disabled and re-enabled while an old task is still
// unwinding), the returned context is cancelled immediately and callers must stop
// issuing external requests or DB writes.
func (s *Service) ActiveContext(parent context.Context) (context.Context, context.CancelFunc, error) {
	if s == nil {
		return nil, nil, ErrPluginDisabled
	}
	if parent == nil {
		parent = context.Background()
	}
	if err := parent.Err(); err != nil {
		return nil, nil, err
	}
	// Lock order is always genMu -> mu (see generationContext and stopAllWork)
	// so configuration saves, ActiveContext and worker dispatch cannot deadlock
	// around the generation context and master switch.
	s.genMu.Lock()
	s.mu.RLock()
	enabled := s.cfg.Enabled
	genCtx := s.genCtx
	s.mu.RUnlock()
	s.genMu.Unlock()
	if !enabled || genCtx == nil {
		return nil, nil, ErrPluginDisabled
	}
	ctx, cancel := context.WithCancel(genCtx)
	stopParent := context.AfterFunc(parent, cancel)
	if err := parent.Err(); err != nil {
		stopParent()
		cancel()
		return nil, nil, err
	}
	if err := genCtx.Err(); err != nil {
		stopParent()
		cancel()
		return nil, nil, err
	}
	return ctx, func() {
		stopParent()
		cancel()
	}, nil
}
