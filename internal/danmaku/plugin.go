package danmaku

import "emby-lite/internal/plugin"

// PluginID is the stable identifier used by the plugin manager, the admin API,
// and the web /plugins/enabled endpoint.
const PluginID = "danmaku"

// Plugin adapts the danmaku service to the plugin framework. The master switch is
// the existing `enabled` field of danmaku.config, so the plugin manager and the
// Web 弹幕 settings page always read and write the exact same value.
type Plugin struct {
	svc *Service
}

// NewPlugin wraps a danmaku service as a plex-style plugin descriptor.
func NewPlugin(svc *Service) *Plugin { return &Plugin{svc: svc} }

// Meta implements plugin.Plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Name:        "Web 弹幕",
		Description: "为 Web 播放器接入弹弹play / 自建 danmu_api 弹幕，支持自动匹配、手动绑定与弹幕搜索",
		Version:     "1.0.0",
		Category:    plugin.CategoryPlayback,
		BuiltIn:     true,
		Order:       30,
		// ConfigSettingKey documents that `enabled` lives inside danmaku.config.
		ConfigSettingKey: SettingConfigKey,
		Capabilities: []string{
			string(plugin.CapabilityAdminRoutes),
			string(plugin.CapabilityWebRoutes),
			string(plugin.CapabilityWebPlayer),
			string(plugin.CapabilityExternalAPI),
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
