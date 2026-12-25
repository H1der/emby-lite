package metatube

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"

	"emby-lite/internal/plugin"
)

const (
	// TaskTypeOrganizeMetadata is the background task type for a local organize pass.
	TaskTypeOrganizeMetadata = "metatube_organize"
	// TaskTypeFillMissingActors is the background task type for batch actor enrichment.
	TaskTypeFillMissingActors = "metatube_fill_missing_actors"
)

// Plugin exposes MetaTube through the plugin framework. The enable switch lives
// in the encrypted metatube.config document, so the plugin manager reads and
// writes it through Service.
type Plugin struct {
	svc *Service
}

// NewPlugin wraps a MetaTube service as a plugin descriptor.
func NewPlugin(svc *Service) *Plugin { return &Plugin{svc: svc} }

// Meta implements plugin.Plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Name:        "MetaTube",
		Description: "通过 MetaTube Server 刮削影片元数据、演员头像，并支持本地替换表整理",
		Version:     "1.0.0",
		Category:    plugin.CategoryMetadata,
		BuiltIn:     true,
		Order:       45,
		// ConfigSettingKey documents that `enabled` lives inside metatube.config.
		ConfigSettingKey: SettingConfigKey,
		Capabilities: []string{
			string(plugin.CapabilityAdminRoutes),
			string(plugin.CapabilityTasks),
			string(plugin.CapabilityExternalAPI),
			"metadata_provider",
			"image_provider",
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

func decodeOptionalObject(payload []byte, dst any) error {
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

// RegisterTasks implements plugin.TaskRegistrar. The manager wraps every
// handler with the plugin enabled guard.
func (p *Plugin) RegisterTasks(reg plugin.TaskRegistration) {
	svc := p.svc
	if svc == nil || reg == nil {
		return
	}
	reg.Register(TaskTypeOrganizeMetadata, "本地重新应用 MetaTube 替换表整理元数据", func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
		var body OrganizeOptions
		if err := decodeOptionalObject(payload, &body); err != nil {
			return fmt.Errorf("decode metatube organize payload: %w", err)
		}
		var cb OrganizeProgress
		if report != nil {
			cb = func(progress, total int, message string) {
				report(progress, total, message)
			}
		}
		stats, err := svc.OrganizeMetadataWithOptions(ctx, body, cb)
		if err == nil && report != nil {
			report(stats.Scanned, stats.Scanned, fmt.Sprintf("MetaTube 本地整理完成：扫描 %d，更新 %d，跳过 %d，失败 %d", stats.Scanned, stats.Updated, stats.Skipped, stats.Failed))
		}
		return err
	})
	reg.Register(TaskTypeFillMissingActors, "批量补全 MetaTube 缺失演员资料", func(ctx context.Context, payload []byte, report plugin.ProgressReporter) error {
		var body struct {
			ItemID string `json:"item_id"`
		}
		if err := decodeOptionalObject(payload, &body); err != nil {
			return fmt.Errorf("decode metatube actor payload: %w", err)
		}
		if report != nil {
			report(0, 1, "开始补全缺失演员资料")
		}
		summary, err := svc.RefreshMissingActors(ctx, body.ItemID)
		if err != nil {
			return err
		}
		if report != nil {
			report(1, 1, fmt.Sprintf("演员资料补全完成：刷新 %d，跳过 %d，失败 %d", summary.Refreshed, summary.Skipped, summary.Failed))
		}
		return nil
	})
}
