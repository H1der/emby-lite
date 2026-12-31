package mediainfo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
	"emby-lite/internal/progress"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

const (
	nextEpisodePrefetchDelay = 5 * time.Second
	playbackProbeCooldown    = 10 * time.Minute
	// maxConcurrentLimit caps the extraction worker slots so a stray config value
	// cannot spawn an unbounded number of ffprobe processes.
	maxConcurrentLimit = 20
)

// STRMResolveFunc resolves a STRM media source into an HTTP(S) direct target URL + UA.
type STRMResolveFunc func(ctx context.Context, src *model.MediaSource) (targetURL, userAgent string, err error)

// ProgressFunc reports batch export/restore task progress.
type ProgressFunc func(progress, total int, msg string)

// QueueStats summarizes live MediaInfo extraction worker activity.
type QueueStats struct {
	Running       int `json:"running"`
	Waiting       int `json:"waiting"`
	MaxConcurrent int `json:"max_concurrent"`
}

// ExtractOutcome summarizes the result of extracting MediaInfo for a single item.
type ExtractOutcome struct {
	ItemID        string   `json:"item_id"`
	SourcesTotal  int      `json:"sources_total"`
	RestoredJSON  int      `json:"restored_json"`
	ProbedFresh   int      `json:"probed_fresh"`
	WrittenJSON   int      `json:"written_json"`
	FallbackUsed  int      `json:"fallback_used"`
	FailedSources int      `json:"failed_sources"`
	JSONPaths     []string `json:"json_paths,omitempty"`
}

// BatchStats summarizes batch export or restore results.
type BatchStats struct {
	Total     int `json:"total"`
	Succeeded int `json:"succeeded"`
	Skipped   int `json:"skipped"`
	Failed    int `json:"failed"`
}

// DiagnosticSource reports persistence and stream diagnostics for a single MediaSource.
type DiagnosticSource struct {
	SourceID       string   `json:"source_id"`
	SourceType     string   `json:"source_type"`
	Path           string   `json:"path"`
	Container      string   `json:"container"`
	Width          int      `json:"width"`
	Height         int      `json:"height"`
	VideoCodec     string   `json:"video_codec"`
	HDRType        string   `json:"hdr_type"`
	Bitrate        int64    `json:"bitrate"`
	DurationSecs   float64  `json:"duration_secs"`
	StreamCount    int      `json:"stream_count"`
	ProbedAt       string   `json:"probed_at,omitempty"`
	PrimaryJSON    string   `json:"primary_json_path"`
	FallbackJSON   string   `json:"fallback_json_path"`
	ExistingJSON   string   `json:"existing_json_path,omitempty"`
	CandidatePaths []string `json:"candidate_paths"`
}

// DiagnosticReport provides MediaInfoKeeper-style per-item MediaInfo diagnostics.
type DiagnosticReport struct {
	ItemID       string             `json:"item_id"`
	ItemName     string             `json:"item_name"`
	ItemType     string             `json:"item_type"`
	RuntimeTicks int64              `json:"runtime_ticks"`
	ChapterCount int                `json:"chapter_count"`
	Sources      []DiagnosticSource `json:"sources"`
	Queue        QueueStats         `json:"queue"`
}

type extractJob struct {
	itemID string
	source string
	force  bool
	// generation is the configuration epoch the job was enqueued in.
	generation uint64
}

// prefetchEntry tracks one debounced prefetch timer. The pointer is the timer's
// identity: a goroutine only removes its own entry, so it can never delete a
// newer timer scheduled for the same playback session.
type prefetchEntry struct {
	gen    uint64
	cancel context.CancelFunc
}

// Service coordinates MediaInfo JSON persistence, concurrent extraction with retry,
// next-episode prefetching, item-detail on-demand probing, and batch export/restore.
type Service struct {
	db      *database.DB
	prober  *nativeprobe.Prober
	dataDir string

	// persistMu serializes the whole read→merge→persist→publish→cleanup cycle of
	// configuration writes, so a concurrent save and enable/disable toggle can
	// never interleave and let a stale snapshot overwrite the other one.
	persistMu         sync.Mutex
	mu                sync.RWMutex
	cfg               Config
	strmResolver      STRMResolveFunc
	onChaptersApplied func(item *model.Item, chapters []nativeprobe.ChapterInfo)
	enabledHookMu     sync.RWMutex
	onEnabledChange   func(enabled bool)

	// Extraction worker queue
	ctx              context.Context
	cancel           context.CancelFunc
	wg               sync.WaitGroup
	queueMu          sync.Mutex
	inFlight         map[string]uint64
	playbackProbedAt map[string]time.Time
	queue            []extractJob
	queueCond        *sync.Cond
	runningCount     atomic.Int32
	waitingCount     atomic.Int32
	workerStopCh     chan struct{}
	workerStarted    bool

	// generation identifies the current configuration epoch. Every enqueued job
	// carries the generation it was created in, so a quick disable/enable cycle
	// can drop jobs and dedup marks from the older epoch without re-creating the
	// worker pool or clearing marks that belong to live work.
	generation atomic.Uint64
	// genMu guards genCtx/genCancel, the cancellable context bound to the current
	// generation. Rotating and cancelling it on a generation switch aborts
	// in-flight probes and writes of the old epoch immediately.
	genMu     sync.Mutex
	genCtx    context.Context
	genCancel context.CancelFunc

	// gateMu guards gateUsed, the live number of running extractions. It replaces
	// a channel semaphore so changing MaxConcurrentCount never strands workers.
	gateMu   sync.Mutex
	gateCond *sync.Cond
	gateUsed int

	// Prefetch timer tracking per PlaySessionId
	prefetchMu       sync.Mutex
	prefetchSessions map[string]*prefetchEntry
	prefetchDelay    time.Duration
}

// NewService constructs a MediaInfo service and loads its persisted configuration.
func NewService(db *database.DB, prober *nativeprobe.Prober, dataDir string) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		db:               db,
		prober:           prober,
		dataDir:          dataDir,
		cfg:              DefaultConfig(dataDir),
		ctx:              ctx,
		cancel:           cancel,
		inFlight:         make(map[string]uint64),
		playbackProbedAt: make(map[string]time.Time),
		prefetchSessions: make(map[string]*prefetchEntry),
		prefetchDelay:    nextEpisodePrefetchDelay,
		workerStopCh:     make(chan struct{}),
	}
	s.generation.Store(1)
	s.genCtx, s.genCancel = context.WithCancel(ctx)
	s.queueCond = sync.NewCond(&s.queueMu)
	s.gateCond = sync.NewCond(&s.gateMu)
	s.Reload()
	s.startDispatcher()
	return s
}

// Close shuts down background extraction workers and cancels pending prefetch timers.
func (s *Service) Close() {
	if s.cancel != nil {
		s.cancel()
	}
	s.prefetchMu.Lock()
	for id, entry := range s.prefetchSessions {
		entry.cancel()
		delete(s.prefetchSessions, id)
	}
	s.prefetchMu.Unlock()

	s.queueMu.Lock()
	select {
	case <-s.workerStopCh:
	default:
		close(s.workerStopCh)
	}
	s.queueCond.Broadcast()
	s.queueMu.Unlock()

	s.gateMu.Lock()
	s.gateCond.Broadcast()
	s.gateMu.Unlock()
	s.wg.Wait()
}

// SetSTRMResolver attaches a resolver for remote .strm targets (e.g. strm302 pipeline).
func (s *Service) SetSTRMResolver(fn STRMResolveFunc) {
	s.mu.Lock()
	s.strmResolver = fn
	s.mu.Unlock()
}

// SetChaptersAppliedHook registers a callback invoked after chapters are extracted/restored for an item.
func (s *Service) SetChaptersAppliedHook(fn func(item *model.Item, chapters []nativeprobe.ChapterInfo)) {
	s.mu.Lock()
	s.onChaptersApplied = fn
	s.mu.Unlock()
}

// SetPrefetchDelayForTesting adjusts the next-episode prefetch debounce delay in unit tests.
func (s *Service) SetPrefetchDelayForTesting(d time.Duration) {
	s.prefetchMu.Lock()
	s.prefetchDelay = d
	s.prefetchMu.Unlock()
}

// Reload reads mediainfo.config from the settings table and re-applies the
// concurrency limit. It never tears the worker pool down.
func (s *Service) Reload() {
	raw := ""
	if s.db != nil {
		raw = s.db.GetSetting(SettingConfigKey, "")
	}
	cfg := unmarshalConfig(raw, s.dataDir)
	s.mu.Lock()
	s.cfg = cfg
	s.mu.Unlock()
	s.refreshGate()
}

// GetConfig returns the active configuration.
func (s *Service) GetConfig() Config {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

// SaveConfig validates, persists, and hot-applies MediaInfo settings.
//
// The whole read→merge→persist→publish→cleanup cycle runs under persistMu, so a
// concurrent save and enable/disable toggle cannot interleave and let a stale
// snapshot resurrect the plugin switch or overwrite sibling options. Explicitly
// flipping `enabled` off here goes through the same teardown as SetEnabled(false).
func (s *Service) SaveConfig(in Config) (Config, error) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.saveConfigLocked(in)
}

// UpdateConfig applies mutate to the live configuration inside the same
// persistMu critical section as SaveConfig/SetEnabled, then persists and hot
// applies the result. Callers patch the *current* snapshot instead of one read
// before acquiring the lock, so a concurrent enable/disable toggle can never be
// overwritten by a stale POST body.
func (s *Service) UpdateConfig(mutate func(cfg *Config) error) (Config, error) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	next := s.GetConfig()
	if err := mutate(&next); err != nil {
		return Config{}, err
	}
	return s.saveConfigLocked(next)
}

// saveConfigLocked persists and hot-applies cfg. Callers must hold persistMu.
func (s *Service) saveConfigLocked(in Config) (Config, error) {
	norm := in.Normalize()
	raw, err := json.Marshal(norm)
	if err != nil {
		return Config{}, err
	}
	if s.db != nil {
		if err := s.db.SetSetting(SettingConfigKey, string(raw), false); err != nil {
			return Config{}, err
		}
	}
	wasEnabled := s.Enabled()
	s.mu.Lock()
	s.cfg = norm
	s.mu.Unlock()
	s.refreshGate()
	if wasEnabled && !norm.Enabled {
		s.stopAllWork()
	}
	if wasEnabled != norm.Enabled {
		if s.db != nil {
			s.db.BumpLibraryRevision()
		}
		s.fireEnabledChange(norm.Enabled)
	}
	return norm, nil
}

// QueueStats returns live extraction queue counters.
func (s *Service) QueueStats() QueueStats {
	cfg := s.GetConfig()
	return QueueStats{
		Running:       int(s.runningCount.Load()),
		Waiting:       int(s.waitingCount.Load()),
		MaxConcurrent: cfg.MaxConcurrentCount,
	}
}

// startDispatcher launches the single queue consumer that hands jobs to workers
// while respecting the currently configured concurrency limit.
func (s *Service) startDispatcher() {
	s.queueMu.Lock()
	if s.workerStarted {
		s.queueMu.Unlock()
		return
	}
	s.workerStarted = true
	s.queueMu.Unlock()
	// Count the dispatcher before launching it so Close's wg.Wait can never
	// return early, and so the worker Add calls below always run while the
	// counter is non-zero.
	s.wg.Add(1)

	go func() {
		defer s.wg.Done()
		for {
			s.queueMu.Lock()
			for len(s.queue) == 0 {
				select {
				case <-s.workerStopCh:
					s.queueMu.Unlock()
					return
				default:
				}
				s.queueCond.Wait()
			}
			select {
			case <-s.workerStopCh:
				s.queueMu.Unlock()
				return
			default:
			}
			job := s.queue[0]
			s.queue = s.queue[1:]
			s.waitingCount.Add(-1)
			s.queueMu.Unlock()

			// A job enqueued before the plugin was toggled belongs to an older
			// generation and must not run against the new configuration.
			if job.generation != s.currentGeneration() || !s.active() {
				s.forgetInFlight(job.itemID, job.generation)
				continue
			}

			if !s.acquireSlot(s.workerStopCh) {
				s.forgetInFlight(job.itemID, job.generation)
				return
			}

			// Re-check the generation *after* acquiring a slot: a job that sat in
			// the gate while the plugin was disabled and re-enabled must not
			// revive as work of the new epoch.
			baseCtx, ok := s.generationContext(job.generation)
			if !ok {
				s.releaseSlot()
				s.forgetInFlight(job.itemID, job.generation)
				continue
			}

			s.runningCount.Add(1)
			s.wg.Add(1)
			go func(j extractJob, base context.Context) {
				defer func() {
					s.releaseSlot()
					s.runningCount.Add(-1)
					s.forgetInFlight(j.itemID, j.generation)
					s.wg.Done()
				}()
				ctx, cancel := context.WithTimeout(withGeneration(base, j.generation), 2*time.Minute)
				defer cancel()
				outcome, err := s.ExtractItem(ctx, j.itemID, j.force)
				if err != nil {
					if !errors.Is(err, context.Canceled) && !errors.Is(err, ErrPluginDisabled) {
						slog.Warn("background mediainfo extraction failed", "source", j.source, "item_id", j.itemID, "err", err)
					}
					return
				}
				slog.Info("background mediainfo extraction finished",
					"source", j.source, "item_id", j.itemID,
					"restored", outcome.RestoredJSON, "probed", outcome.ProbedFresh, "written", outcome.WrittenJSON)
			}(job, baseCtx)
		}
	}()
}

// acquireSlot blocks until a worker slot under the current limit is free.
func (s *Service) acquireSlot(stop <-chan struct{}) bool {
	s.gateMu.Lock()
	defer s.gateMu.Unlock()
	for {
		select {
		case <-stop:
			return false
		default:
		}
		if s.gateUsed < s.maxConcurrent() {
			s.gateUsed++
			return true
		}
		s.gateCond.Wait()
	}
}

// releaseSlot returns a worker slot and wakes any waiting dispatcher.
func (s *Service) releaseSlot() {
	s.gateMu.Lock()
	if s.gateUsed > 0 {
		s.gateUsed--
	}
	s.gateCond.Broadcast()
	s.gateMu.Unlock()
}

// maxConcurrent reads the configured limit under the config lock.
func (s *Service) maxConcurrent() int {
	s.mu.RLock()
	n := s.cfg.MaxConcurrentCount
	s.mu.RUnlock()
	if n < 1 {
		n = 1
	}
	if n > maxConcurrentLimit {
		n = maxConcurrentLimit
	}
	return n
}

// refreshGate wakes workers so a changed limit takes effect immediately.
func (s *Service) refreshGate() {
	s.gateMu.Lock()
	s.gateCond.Broadcast()
	s.gateMu.Unlock()
}

// forgetInFlight drops the dedup mark only when it still belongs to gen, so a
// worker from an older generation can never delete a newer mark.
func (s *Service) forgetInFlight(itemID string, gen uint64) {
	s.queueMu.Lock()
	if cur, ok := s.inFlight[itemID]; ok && cur == gen {
		delete(s.inFlight, itemID)
	}
	s.queueMu.Unlock()
}

// currentGeneration returns the active configuration generation.
func (s *Service) currentGeneration() uint64 {
	return s.generation.Load()
}

// generationContext returns the cancellable context bound to gen when gen is
// still the active generation and the plugin is enabled.
func (s *Service) generationContext(gen uint64) (context.Context, bool) {
	s.genMu.Lock()
	defer s.genMu.Unlock()
	if gen != s.generation.Load() || !s.active() {
		return nil, false
	}
	return s.genCtx, true
}

type generationCtxKey struct{}

// withGeneration tags ctx with the generation that launched the work so write
// paths can abort once that epoch has been retired.
func withGeneration(ctx context.Context, gen uint64) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, generationCtxKey{}, gen)
}

// checkGeneration aborts work whose context belongs to a retired generation or
// whose context has been cancelled (e.g. the generation teardown on disable).
func (s *Service) checkGeneration(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if gen, ok := ctx.Value(generationCtxKey{}).(uint64); ok {
		if gen != s.generation.Load() || !s.active() {
			return fmt.Errorf("%w: mediainfo generation changed", context.Canceled)
		}
	}
	return ctx.Err()
}

// EnqueueExtractItem schedules background MediaInfo extraction with item-level deduplication.
func (s *Service) EnqueueExtractItem(itemID, source string, force bool) bool {
	return s.enqueueExtractItemAt(itemID, source, force, 0)
}

// enqueueExtractItemAt enqueues a job, optionally requiring that expectGen (when
// non-zero) is still the live generation, so a prefetch timer that fired across
// a disable/enable boundary cannot schedule work into the new epoch.
func (s *Service) enqueueExtractItemAt(itemID, source string, force bool, expectGen uint64) bool {
	if !s.active() {
		return false
	}
	itemID = strings.TrimSpace(itemID)
	if itemID == "" {
		return false
	}
	s.queueMu.Lock()
	defer s.queueMu.Unlock()
	// Re-check inside the lock: a disable/teardown may have published while this
	// call waited, and enqueueing under a stale generation would resurrect work.
	if !s.active() {
		return false
	}
	gen := s.currentGeneration()
	if expectGen != 0 && gen != expectGen {
		return false
	}
	select {
	case <-s.workerStopCh:
		return false
	default:
	}
	// Only a mark from the current generation dedupes; a stale one is replaced.
	if cur, exists := s.inFlight[itemID]; exists && cur == gen {
		return false
	}
	if cur, exists := s.inFlight[itemID]; exists && cur != gen {
		s.dequeueStaleLocked(cur)
	}
	s.inFlight[itemID] = gen
	s.queue = append(s.queue, extractJob{itemID: itemID, source: source, force: force, generation: gen})
	s.waitingCount.Add(1)
	s.queueCond.Signal()
	return true
}

// dequeueStaleLocked removes queued jobs that belong to an obsolete generation
// and drops their dedup marks. Callers must hold queueMu.
func (s *Service) dequeueStaleLocked(gen uint64) {
	if len(s.queue) == 0 {
		return
	}
	kept := s.queue[:0]
	for _, job := range s.queue {
		if job.generation == gen {
			delete(s.inFlight, job.itemID)
			continue
		}
		kept = append(kept, job)
	}
	dropped := len(s.queue) - len(kept)
	s.queue = kept
	if dropped > 0 {
		s.waitingCount.Add(int32(-dropped))
	}
}

// TryRestoreFromJSON attempts to read an existing -mediainfo.json for a media file path.
// Designed to be invoked during library scanning for zero-I/O-probe fast ingest.
func (s *Service) TryRestoreFromJSON(in PathInput) (*nativeprobe.Result, string, bool) {
	if !s.active() {
		return nil, "", false
	}
	cfg := s.GetConfig()
	doc, path, err := ReadDocument(in, cfg.MediaInfoJsonRootFolder, s.dataDir)
	if err != nil || doc == nil {
		return nil, "", false
	}
	res := doc.ToProbeResult()
	if res == nil || len(res.Streams) == 0 {
		return nil, "", false
	}
	return res, path, true
}

// HasValidMediaInfo reports whether an item already has probed video/audio streams in DB.
func (s *Service) HasValidMediaInfo(itemID string) bool {
	if s.db == nil || strings.TrimSpace(itemID) == "" {
		return false
	}
	var sources []model.MediaSource
	if err := s.db.Read().Where("item_id = ?", itemID).Find(&sources).Error; err != nil || len(sources) == 0 {
		return false
	}
	for _, src := range sources {
		if !sourceHasVideoOrAudio(src.ProbeJSON) {
			return false
		}
	}
	return true
}

// OnItemDetailViewed triggers background MediaInfo extraction when enabled and the video item lacks streams.
func (s *Service) OnItemDetailViewed(item *model.Item) {
	if !s.active() || item == nil || (item.Type != "Movie" && item.Type != "Episode") {
		return
	}
	if !s.GetConfig().ExtractMediaInfoOnItemDetail {
		return
	}
	if s.HasValidMediaInfo(item.ID) {
		return
	}
	s.EnqueueExtractItem(item.ID, "item_detail", false)
}

// EnsurePlaybackMediaInfo mirrors Jellyfin's MediaSourceManager.GetPlaybackMediaSources
// remote content probe for .strm / unprobed items without blocking direct-play startup:
// if the playing Movie/Episode has duration already in media_sources it backfills items.runtime_ticks
// immediately, otherwise it schedules a deduplicated, cooldown-guarded background probe so
// runtime_ticks and streams are populated before playback finishes.
func (s *Service) EnsurePlaybackMediaInfo(item *model.Item, source string) bool {
	if !s.active() || s.db == nil || item == nil || (item.Type != "Movie" && item.Type != "Episode") {
		return false
	}
	var sources []model.MediaSource
	if err := s.db.Read().Where("item_id = ?", item.ID).Find(&sources).Error; err != nil || len(sources) == 0 {
		return false
	}
	missingStreams := false
	var maxDurSecs float64
	for _, src := range sources {
		if !sourceHasVideoOrAudio(src.ProbeJSON) {
			missingStreams = true
		}
		if src.DurationSecs > maxDurSecs {
			maxDurSecs = src.DurationSecs
		}
	}
	if item.RuntimeTicks <= 0 && maxDurSecs > 0 {
		ticks := int64(maxDurSecs * 1e7)
		item.RuntimeTicks = ticks
		if berr := s.backfillRuntimeTicks(item.ID, ticks); berr != nil {
			slog.Warn("playback runtime backfill invalidation failed", "item", item.ID, "err", berr)
		}
	}
	missingRuntime := item.RuntimeTicks <= 0
	if !missingStreams && !missingRuntime {
		return false
	}

	now := time.Now()
	s.queueMu.Lock()
	if last, ok := s.playbackProbedAt[item.ID]; ok && now.Sub(last) < playbackProbeCooldown {
		s.queueMu.Unlock()
		return false
	}
	s.playbackProbedAt[item.ID] = now
	s.queueMu.Unlock()

	if strings.TrimSpace(source) == "" {
		source = "playback_start"
	}
	return s.EnqueueExtractItem(item.ID, source, false)
}

// backfillRuntimeTicks persists a probed duration and invalidates dependent
// caches/progress state, bumping library revision for movie/list eviction.
func (s *Service) backfillRuntimeTicks(itemID string, ticks int64) error {
	if s == nil || s.db == nil || itemID == "" || ticks <= 0 {
		return nil
	}
	affected := false
	txErr := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&model.Item{}).Where("id = ? AND runtime_ticks = 0", itemID).Update("runtime_ticks", ticks)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return nil
		}
		affected = true
		// Record the pending invalidation in the SAME transaction as the
		// runtime_ticks write: if the immediate invalidation attempt below
		// fails, this durable row survives for a later flush to retry --
		// unlike relying on runtime_ticks still being 0, which it no longer is.
		return progress.RecordPendingInvalidation(tx, itemID, "runtime")
	})
	if txErr != nil {
		return txErr
	}
	if !affected {
		return nil
	}
	return progress.FlushPendingInvalidations(s.db)
}

// OnPlaybackStarted ensures the currently playing item has MediaInfo/runtime probed (like
// OnPlaybackStarted ensures the currently playing item has MediaInfo/runtime probed (like
// Jellyfin's playback-time remote probe for .strm) and schedules a 5-second debounced
// prefetch of the next episode's MediaInfo.
func (s *Service) OnPlaybackStarted(playSessionID string, item *model.Item) {
	if !s.active() || item == nil {
		return
	}
	s.EnsurePlaybackMediaInfo(item, "playback_start")
	if item.Type != "Episode" || item.SeriesID == "" {
		return
	}
	if !s.GetConfig().EnableMediaInfoPrefetch {
		return
	}
	nextEp := s.findNextEpisode(item)
	if nextEp == nil || s.HasValidMediaInfo(nextEp.ID) {
		return
	}

	sessionKey := strings.TrimSpace(playSessionID)
	if sessionKey == "" {
		sessionKey = "ep:" + item.ID
	}

	gen := s.currentGeneration()
	baseCtx, ok := s.generationContext(gen)
	if !ok {
		return
	}

	s.prefetchMu.Lock()
	if s.currentGeneration() != gen {
		s.prefetchMu.Unlock()
		return
	}
	if old, exists := s.prefetchSessions[sessionKey]; exists {
		old.cancel()
	}
	ctx, cancel := context.WithCancel(baseCtx)
	entry := &prefetchEntry{gen: gen, cancel: cancel}
	s.prefetchSessions[sessionKey] = entry
	delay := s.prefetchDelay
	s.prefetchMu.Unlock()

	go func(targetID, key string, entry *prefetchEntry) {
		defer func() {
			s.prefetchMu.Lock()
			// Match on this exact timer instance: a newer timer scheduled for the
			// same session key must never be removed by an older goroutine.
			if cur, ok := s.prefetchSessions[key]; ok && cur == entry {
				delete(s.prefetchSessions, key)
			}
			s.prefetchMu.Unlock()
			entry.cancel()
		}()
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		// Re-check inside the prefetch lock: the generation may have been
		// retired while this timer was firing, and a fresh epoch must not be
		// polluted by an old-session prefetch.
		s.prefetchMu.Lock()
		live := s.currentGeneration() == entry.gen && s.active()
		s.prefetchMu.Unlock()
		if !live {
			return
		}
		if !s.HasValidMediaInfo(targetID) {
			s.enqueueExtractItemAt(targetID, "next_episode_prefetch", false, entry.gen)
		}
	}(nextEp.ID, sessionKey, entry)
}

// OnPlaybackStopped cancels any pending next-episode prefetch timer for the session.
func (s *Service) OnPlaybackStopped(playSessionID string) {
	sessionKey := strings.TrimSpace(playSessionID)
	if sessionKey == "" {
		return
	}
	s.prefetchMu.Lock()
	if entry, ok := s.prefetchSessions[sessionKey]; ok {
		entry.cancel()
		delete(s.prefetchSessions, sessionKey)
	}
	s.prefetchMu.Unlock()
}

// OnItemRemoved removes persisted -mediainfo.json files when DeleteMediaInfoJsonOnRemove is enabled.
func (s *Service) OnItemRemoved(item *model.Item, mediaPaths []string) {
	if !s.active() || item == nil || !s.GetConfig().DeleteMediaInfoJsonOnRemove {
		return
	}
	cfg := s.GetConfig()
	tmdbID := ExtractTMDBID(item.ProviderIDsJSON)
	for _, p := range mediaPaths {
		if strings.TrimSpace(p) == "" {
			continue
		}
		DeleteDocument(PathInput{
			MediaPath: p,
			ItemType:  item.Type,
			TMDBID:    tmdbID,
		}, cfg.MediaInfoJsonRootFolder, s.dataDir)
	}
}

// OnStrmPathChanged invalidates cached probe state and re-extracts MediaInfo when a .strm file's
// target URL changed on disk.
func (s *Service) OnStrmPathChanged(strmPath string) {
	if !s.active() || s.db == nil || !s.GetConfig().WatchStrmContentChanges {
		return
	}
	var src model.MediaSource
	if err := s.db.Read().Where("path = ? AND source_type = ?", strmPath, "strm").First(&src).Error; err != nil {
		return
	}
	slog.Info("strm content changed, scheduling mediainfo re-extract", "path", strmPath, "item_id", src.ItemID)
	s.queueMu.Lock()
	delete(s.playbackProbedAt, src.ItemID)
	s.queueMu.Unlock()
	s.EnqueueExtractItem(src.ItemID, "strm_changed", true)
}

// ExtractItem extracts or restores MediaInfo for all MediaSources of an Item, writing -mediainfo.json.
func (s *Service) ExtractItem(ctx context.Context, itemID string, force bool) (*ExtractOutcome, error) {
	if err := s.checkGeneration(ctx); err != nil {
		return nil, err
	}
	if !s.active() {
		return nil, ErrPluginDisabled
	}
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}
	var item model.Item
	if err := s.db.Read().Where("id = ? AND soft_deleted_at IS NULL", itemID).First(&item).Error; err != nil {
		return nil, err
	}
	var sources []model.MediaSource
	if err := s.db.Read().Where("item_id = ?", item.ID).Find(&sources).Error; err != nil {
		return nil, err
	}

	cfg := s.GetConfig()
	tmdbID := ExtractTMDBID(item.ProviderIDsJSON)
	outcome := &ExtractOutcome{
		ItemID:       item.ID,
		SourcesTotal: len(sources),
	}

	changed := false
	for i := range sources {
		src := &sources[i]
		pathIn := PathInput{
			MediaPath: src.Path,
			ItemType:  item.Type,
			TMDBID:    tmdbID,
		}

		// 1. Unless forced, try restoring from existing -mediainfo.json first.
		if !force {
			if res, jsonPath, ok := s.TryRestoreFromJSON(pathIn); ok {
				if err := s.checkGeneration(ctx); err != nil {
					return outcome, err
				}
				if err := s.applyProbeResultToDB(&item, src, res); err == nil {
					outcome.RestoredJSON++
					outcome.JSONPaths = append(outcome.JSONPaths, jsonPath)
					changed = true
					// Only skip live probe when duration is also known; if an old JSON had
					// streams without duration and the item still lacks runtime_ticks, fall
					// through to live probe so completion detection has real runtime.
					if res.DurationSecs > 0 || item.RuntimeTicks > 0 {
						continue
					}
				}
			}
		}

		// 2. Live probe with configured retry attempts when no valid video/audio stream is detected.
		var res *nativeprobe.Result
		var lastErr error
		for attempt := 1; attempt <= cfg.ExtractMediaInfoAttemptCount; attempt++ {
			if err := s.checkGeneration(ctx); err != nil {
				return outcome, err
			}
			res, lastErr = s.probeSingleSource(ctx, src)
			if lastErr == nil && res != nil && hasVideoOrAudioStream(res.Streams) {
				break
			}
			if attempt < cfg.ExtractMediaInfoAttemptCount {
				backoff := time.Duration(attempt) * 1500 * time.Millisecond
				select {
				case <-ctx.Done():
					return outcome, ctx.Err()
				case <-time.After(backoff):
				}
			}
		}

		if lastErr != nil || res == nil || !hasVideoOrAudioStream(res.Streams) {
			outcome.FailedSources++
			continue
		}

		if err := s.checkGeneration(ctx); err != nil {
			return outcome, err
		}
		if err := s.applyProbeResultToDB(&item, src, res); err != nil {
			outcome.FailedSources++
			continue
		}
		outcome.ProbedFresh++
		changed = true

		if err := s.checkGeneration(ctx); err != nil {
			return outcome, err
		}
		doc := FromProbeResult(src, res)
		if writtenPath, usedFB, err := WriteDocument(pathIn, doc, cfg.MediaInfoJsonRootFolder, s.dataDir); err == nil {
			outcome.WrittenJSON++
			if usedFB {
				outcome.FallbackUsed++
			}
			outcome.JSONPaths = append(outcome.JSONPaths, writtenPath)
		} else {
			slog.Warn("failed to persist -mediainfo.json", "item_id", item.ID, "path", src.Path, "err", err)
		}
	}

	if changed {
		if err := s.checkGeneration(ctx); err != nil {
			return outcome, err
		}
		s.db.BumpLibraryRevision()
	}
	return outcome, nil
}

// DeleteItemPersistedJSON deletes all persisted -mediainfo.json files for an item.
func (s *Service) DeleteItemPersistedJSON(itemID string) ([]string, error) {
	if !s.active() {
		return nil, ErrPluginDisabled
	}
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}
	var item model.Item
	if err := s.db.Read().Where("id = ?", itemID).First(&item).Error; err != nil {
		return nil, err
	}
	var sources []model.MediaSource
	if err := s.db.Read().Where("item_id = ?", item.ID).Find(&sources).Error; err != nil {
		return nil, err
	}
	cfg := s.GetConfig()
	tmdbID := ExtractTMDBID(item.ProviderIDsJSON)
	var allDeleted []string
	for _, src := range sources {
		del := DeleteDocument(PathInput{
			MediaPath: src.Path,
			ItemType:  item.Type,
			TMDBID:    tmdbID,
		}, cfg.MediaInfoJsonRootFolder, s.dataDir)
		allDeleted = append(allDeleted, del...)
	}
	return allDeleted, nil
}

// ExportLibrary exports existing DB MediaInfo of items in libraryIDs (empty = all libraries) to -mediainfo.json.
func (s *Service) ExportLibrary(ctx context.Context, libraryIDs []string, report ProgressFunc) (*BatchStats, error) {
	if !s.active() {
		return nil, ErrPluginDisabled
	}
	items, err := s.loadTargetItems(libraryIDs)
	if err != nil {
		return nil, err
	}
	cfg := s.GetConfig()
	stats := &BatchStats{Total: len(items)}
	for i, it := range items {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		var sources []model.MediaSource
		_ = s.db.Read().Where("item_id = ?", it.ID).Find(&sources).Error
		var chapters []model.ItemChapter
		_ = s.db.Read().Where("item_id = ?", it.ID).Order("index_num ASC").Find(&chapters).Error
		tmdbID := ExtractTMDBID(it.ProviderIDsJSON)

		wroteAny := false
		failedAny := false
		for _, src := range sources {
			doc := FromDBSource(&src, chapters)
			if doc == nil {
				continue
			}
			_, _, err := WriteDocument(PathInput{
				MediaPath: src.Path,
				ItemType:  it.Type,
				TMDBID:    tmdbID,
			}, doc, cfg.MediaInfoJsonRootFolder, s.dataDir)
			if err != nil {
				failedAny = true
			} else {
				wroteAny = true
			}
		}
		switch {
		case wroteAny:
			stats.Succeeded++
		case failedAny:
			stats.Failed++
		default:
			stats.Skipped++
		}
		if report != nil && (i%20 == 0 || i == len(items)-1) {
			report(i+1, len(items), fmt.Sprintf("备份媒体信息：%d / %d（成功 %d，跳过 %d，失败 %d）", i+1, len(items), stats.Succeeded, stats.Skipped, stats.Failed))
		}
	}
	return stats, nil
}

// RestoreLibrary restores MediaInfo from existing -mediainfo.json files into DB (empty libraryIDs = all libraries).
func (s *Service) RestoreLibrary(ctx context.Context, libraryIDs []string, report ProgressFunc) (*BatchStats, error) {
	if !s.active() {
		return nil, ErrPluginDisabled
	}
	items, err := s.loadTargetItems(libraryIDs)
	if err != nil {
		return nil, err
	}
	stats := &BatchStats{Total: len(items)}
	anyRestored := false
	for i, it := range items {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		var sources []model.MediaSource
		_ = s.db.Read().Where("item_id = ?", it.ID).Find(&sources).Error
		tmdbID := ExtractTMDBID(it.ProviderIDsJSON)

		restoredAny := false
		failedAny := false
		for idx := range sources {
			src := &sources[idx]
			res, _, ok := s.TryRestoreFromJSON(PathInput{
				MediaPath: src.Path,
				ItemType:  it.Type,
				TMDBID:    tmdbID,
			})
			if !ok {
				continue
			}
			if err := s.applyProbeResultToDB(&it, src, res); err != nil {
				failedAny = true
			} else {
				restoredAny = true
				anyRestored = true
			}
		}
		switch {
		case restoredAny:
			stats.Succeeded++
		case failedAny:
			stats.Failed++
		default:
			stats.Skipped++
		}
		if report != nil && (i%20 == 0 || i == len(items)-1) {
			report(i+1, len(items), fmt.Sprintf("恢复媒体信息：%d / %d（成功 %d，跳过 %d，失败 %d）", i+1, len(items), stats.Succeeded, stats.Skipped, stats.Failed))
		}
	}
	if anyRestored {
		s.db.BumpLibraryRevision()
	}
	return stats, nil
}

// DiagnoseItem returns detailed MediaInfo & JSON sidecar status for an item.
func (s *Service) DiagnoseItem(itemID string) (*DiagnosticReport, error) {
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}
	var item model.Item
	if err := s.db.Read().Where("id = ?", itemID).First(&item).Error; err != nil {
		return nil, err
	}
	var sources []model.MediaSource
	_ = s.db.Read().Where("item_id = ?", item.ID).Find(&sources).Error
	var chCount int64
	_ = s.db.Read().Model(&model.ItemChapter{}).Where("item_id = ?", item.ID).Count(&chCount).Error

	cfg := s.GetConfig()
	tmdbID := ExtractTMDBID(item.ProviderIDsJSON)
	rep := &DiagnosticReport{
		ItemID:       item.ID,
		ItemName:     item.Name,
		ItemType:     item.Type,
		RuntimeTicks: item.RuntimeTicks,
		ChapterCount: int(chCount),
		Queue:        s.QueueStats(),
	}
	for _, src := range sources {
		in := PathInput{MediaPath: src.Path, ItemType: item.Type, TMDBID: tmdbID}
		cands := CandidateReadPaths(in, cfg.MediaInfoJsonRootFolder, s.dataDir)
		existing := ""
		for _, p := range cands {
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				existing = p
				break
			}
		}
		var streams []nativeprobe.StreamInfo
		_ = json.Unmarshal([]byte(src.ProbeJSON), &streams)
		probedAt := ""
		if src.ProbedAt != nil {
			probedAt = src.ProbedAt.UTC().Format(time.RFC3339)
		}
		rep.Sources = append(rep.Sources, DiagnosticSource{
			SourceID:       src.ID,
			SourceType:     src.SourceType,
			Path:           src.Path,
			Container:      src.Container,
			Width:          src.Width,
			Height:         src.Height,
			VideoCodec:     src.VideoCodec,
			HDRType:        src.HDRType,
			Bitrate:        src.Bitrate,
			DurationSecs:   src.DurationSecs,
			StreamCount:    len(streams),
			ProbedAt:       probedAt,
			PrimaryJSON:    ResolvePath(in, cfg.MediaInfoJsonRootFolder),
			FallbackJSON:   FallbackPath(in, s.dataDir),
			ExistingJSON:   existing,
			CandidatePaths: cands,
		})
	}
	return rep, nil
}

func (s *Service) probeSingleSource(ctx context.Context, src *model.MediaSource) (*nativeprobe.Result, error) {
	if s.prober == nil {
		return nil, errors.New("prober unavailable")
	}
	if src.SourceType == "strm" {
		targetURL := strings.TrimSpace(src.StrmURL)
		if targetURL == "" && src.Path != "" {
			if raw, err := os.ReadFile(src.Path); err == nil {
				for _, line := range strings.Split(string(raw), "\n") {
					line = strings.TrimSpace(line)
					if line != "" && !strings.HasPrefix(line, "#") {
						targetURL = line
						break
					}
				}
			}
		}
		if targetURL == "" {
			return nil, errors.New("empty strm target")
		}
		lower := strings.ToLower(targetURL)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			probeUA := ""
			s.mu.RLock()
			resolver := s.strmResolver
			s.mu.RUnlock()
			if resolver != nil {
				if resolvedURL, resolvedUA, err := resolver(ctx, src); err == nil && resolvedURL != "" {
					targetURL = resolvedURL
					probeUA = resolvedUA
				}
			}
			return s.prober.ProbeFullRemoteWithUA(ctx, targetURL, src.Container, probeUA)
		}
		return s.prober.ProbeFullLocal(ctx, targetURL)
	}
	return s.prober.ProbeFullLocal(ctx, src.Path)
}

func (s *Service) applyProbeResultToDB(item *model.Item, src *model.MediaSource, res *nativeprobe.Result) error {
	now := time.Now().UTC()
	streamsJSON, err := json.Marshal(res.Streams)
	if err != nil {
		return err
	}

	if res.Container != "" {
		src.Container = res.Container
	}
	if res.FileSize > 0 {
		src.FileSize = res.FileSize
	}
	if res.VideoCodec != "" {
		src.VideoCodec = res.VideoCodec
	}
	if res.Width > 0 {
		src.Width = res.Width
	}
	if res.Height > 0 {
		src.Height = res.Height
	}
	if res.HDRType != "" {
		src.HDRType = res.HDRType
	}
	if res.DurationSecs > 0 {
		src.DurationSecs = res.DurationSecs
	}
	if res.Bitrate > 0 {
		src.Bitrate = res.Bitrate
	}
	src.ProbeJSON = string(streamsJSON)
	src.ProbedAt = &now
	src.UpdatedAt = now

	runtimeChanged := false
	err = s.db.Gorm.Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(src).Error; err != nil {
			return err
		}
		if res.DurationSecs > 0 {
			ticks := int64(res.DurationSecs * 1e7)
			if item.RuntimeTicks == 0 || item.RuntimeTicks != ticks {
				item.RuntimeTicks = ticks
				runtimeChanged = true
				if err := tx.Model(&model.Item{}).Where("id = ?", item.ID).Update("runtime_ticks", ticks).Error; err != nil {
					return err
				}
			}
		}
		if len(res.Chapters) > 0 {
			var existingCount int64
			tx.Model(&model.ItemChapter{}).Where("item_id = ?", item.ID).Count(&existingCount)
			if existingCount == 0 {
				rows := make([]model.ItemChapter, 0, len(res.Chapters))
				for idx, ch := range res.Chapters {
					name := strings.TrimSpace(ch.Title)
					if name == "" {
						name = fmt.Sprintf("Chapter %d", idx+1)
					}
					rows = append(rows, model.ItemChapter{
						ItemID:     item.ID,
						IndexNum:   idx,
						StartTicks: int64(ch.StartSecs * 1e7),
						Name:       name,
					})
				}
				if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil && runtimeChanged {
		err = progress.InvalidateForItemIDs(s.db, item.ID)
	}
	if err == nil && len(res.Chapters) > 0 {
		s.mu.RLock()
		hook := s.onChaptersApplied
		s.mu.RUnlock()
		if hook != nil {
			hook(item, res.Chapters)
		}
	}
	return err
}

func (s *Service) loadTargetItems(libraryIDs []string) ([]model.Item, error) {
	if s.db == nil {
		return nil, errors.New("database unavailable")
	}
	q := s.db.Read().Where("soft_deleted_at IS NULL AND type IN ?", []string{"Movie", "Episode"})
	if len(libraryIDs) > 0 {
		q = q.Where("library_id IN ?", libraryIDs)
	}
	var items []model.Item
	if err := q.Order("added_at DESC").Find(&items).Error; err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Service) findNextEpisode(ep *model.Item) *model.Item {
	if s.db == nil || ep == nil || ep.SeriesID == "" {
		return nil
	}
	var next model.Item
	// Next episode in same season
	err := s.db.Read().
		Where("series_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL AND season_num = ? AND episode_num > ?",
			ep.SeriesID, ep.SeasonNum, ep.EpisodeNum).
		Order("episode_num ASC").
		First(&next).Error
	if err == nil {
		return &next
	}
	// First episode of next season
	err = s.db.Read().
		Where("series_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL AND season_num > ?",
			ep.SeriesID, ep.SeasonNum).
		Order("season_num ASC, episode_num ASC").
		First(&next).Error
	if err == nil {
		return &next
	}
	return nil
}

func hasVideoOrAudioStream(streams []nativeprobe.StreamInfo) bool {
	for _, st := range streams {
		if st.Type == "Video" || st.Type == "Audio" {
			return true
		}
	}
	return false
}

func sourceHasVideoOrAudio(probeJSON string) bool {
	if strings.TrimSpace(probeJSON) == "" || strings.TrimSpace(probeJSON) == "null" {
		return false
	}
	var streams []nativeprobe.StreamInfo
	if err := json.Unmarshal([]byte(probeJSON), &streams); err != nil {
		return false
	}
	return hasVideoOrAudioStream(streams)
}
