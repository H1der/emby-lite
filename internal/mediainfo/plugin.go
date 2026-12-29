package mediainfo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"emby-lite/internal/plugin"
)

// Plugin exposes MediaInfoKeeper through the plugin framework. The master switch
// lives in mediainfo.config (field `enabled`); disabling it stops every Emby /
// scanner / STRM hook and refuses export/restore tasks, while the admin config
// endpoints stay reachable.
// decodeLibraryIDsPayload parses a batch task payload. An empty payload is the
// documented "all libraries" request, but a payload that is present and
// malformed (including top-level null/arrays, unknown or misspelled fields)
// must be rejected instead of silently degrading to an all-library operation.
// Historical payloads that carry `"library_ids": null` remain valid.
func decodeLibraryIDsPayload(payload []byte, dst any) error {
	trimmed := bytes.TrimSpace(payload)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '{' {
		return fmt.Errorf("expected a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return fmt.Errorf("unexpected trailing data after JSON object")
	}
	return nil
}

// ExtraTask describes an additional plugin-owned background task handler.
type ExtraTask struct {
	Type        string
	Description string
	Handler     plugin.TaskHandler
}

type Plugin struct {
	svc        *Service
	extraTasks []ExtraTask
}

// NewPlugin wraps a MediaInfo service as a plugin descriptor.
func NewPlugin(svc *Service) *Plugin { return &Plugin{svc: svc} }

// SetExtraTasks attaches handlers for features migrated under MediaInfoKeeper's
// master switch (intro detection, recent metadata refresh, DB maintenance).
func (p *Plugin) SetExtraTasks(tasks []ExtraTask) {
	if p == nil {
		return
	}
	p.extraTasks = append([]ExtraTask(nil), tasks...)
}

// Meta implements plugin.Plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Name:        "MediaInfoKeeper",
		Description: "MediaInfo 持久化/探测与备份恢复、片头片尾自动检测、深度删除、显示与体验增强、元数据增强（TMDB/豆瓣/NFO/剧集组/缺失剧集）",
		Version:     "1.0.0",
		Category:    plugin.CategoryMetadata,
		BuiltIn:     true,
		Order:       40,
		// ConfigSettingKey documents that `enabled` lives inside mediainfo.config.
		ConfigSettingKey: SettingConfigKey,
		Capabilities: []string{
			string(plugin.CapabilityAdminRoutes),
			string(plugin.CapabilityTasks),
			string(plugin.CapabilityScannerHook),
			string(plugin.CapabilityPlaybackHook),
		},
	}
}

// Enabled implements plugin.Plugin.
func (p *Plugin) Enabled() bool {
	return p != nil && p.svc != nil && p.svc.Enabled()
}

// SetEnabled implements plugin.Plugin.
func (p *Plugin) SetEnabled(enabled bool) error {
	if p == nil || p.svc == nil {
		return plugin.ErrUnavailable
	}
	return p.svc.SetEnabled(enabled)
}

// RegisterTasks implements plugin.TaskRegistrar. The manager wraps each handler
// with an enabled guard, so a disabled plugin fails the task with a clear message
// instead of running a half-configured export/restore.
func (p *Plugin) RegisterTasks(reg plugin.TaskRegistration) {
	svc := p.svc
	if svc == nil || reg == nil {
		return
	}
	reg.Register("export_mediainfo", "备份媒体信息到 -mediainfo.json", func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
		var body struct {
			LibraryIDs []string `json:"library_ids"`
		}
		if err := decodeLibraryIDsPayload(payload, &body); err != nil {
			// A malformed payload must fail the task instead of silently expanding
			// the scope to "every library" through a zero-valued filter.
			return fmt.Errorf("decode mediainfo task payload: %w", err)
		}
		stats, err := svc.ExportLibrary(ctx, body.LibraryIDs, func(progress, total int, msg string) {
			report(progress, total, msg)
		})
		if err == nil && stats != nil {
			report(stats.Total, stats.Total, fmt.Sprintf("媒体信息备份完成：成功 %d，跳过 %d，失败 %d", stats.Succeeded, stats.Skipped, stats.Failed))
		}
		return err
	})
	reg.Register("restore_mediainfo", "从 -mediainfo.json 恢复媒体信息", func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
		var body struct {
			LibraryIDs []string `json:"library_ids"`
		}
		if err := decodeLibraryIDsPayload(payload, &body); err != nil {
			return fmt.Errorf("decode mediainfo task payload: %w", err)
		}
		stats, err := svc.RestoreLibrary(ctx, body.LibraryIDs, func(progress, total int, msg string) {
			report(progress, total, msg)
		})
		if err == nil && stats != nil {
			report(stats.Total, stats.Total, fmt.Sprintf("媒体信息恢复完成：成功 %d，跳过 %d，失败 %d", stats.Succeeded, stats.Skipped, stats.Failed))
		}
		return err
	})
	for _, extra := range p.extraTasks {
		if extra.Type == "" || extra.Handler == nil {
			continue
		}
		handler := extra.Handler
		reg.Register(extra.Type, extra.Description, func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
			activeCtx, cancel, err := svc.ActiveContext(ctx)
			if err != nil {
				return err
			}
			defer cancel()
			err = handler(activeCtx, payload, report)
			if err != nil {
				return err
			}
			// A handler may swallow cancellation (for example a final HTTP POST
			// that was cancelled and counted as failed). Surface the retired
			// generation/context error so the task queue never reports completed.
			if ctxErr := activeCtx.Err(); ctxErr != nil {
				return ctxErr
			}
			return nil
		})
	}
}
