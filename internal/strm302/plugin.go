package strm302

import "emby-lite/internal/plugin"

// PluginID is the stable identifier used by the plugin manager and the APIs.
const PluginID = "strm302"

// Plugin adapts the STRM 302 manager to the plugin framework. The master switch is
// the existing `enabled` field of strm302.config, so playback interception, probe
// resolution and the admin page all observe one source of truth. AES-encrypted
// rule credentials are preserved verbatim across toggles.
type Plugin struct {
	mgr *Manager
}

// NewPlugin wraps a STRM 302 manager as a plugin descriptor.
func NewPlugin(mgr *Manager) *Plugin { return &Plugin{mgr: mgr} }

// Meta implements plugin.Plugin.
func (p *Plugin) Meta() plugin.Meta {
	return plugin.Meta{
		ID:          PluginID,
		Name:        "STRM 302 直链",
		Description: "把 .strm 内部地址解析为网盘直链，支持 302 跳转、反代兜底、OpenList API 与客户端黑名单",
		Version:     "1.0.0",
		Category:    plugin.CategoryPlayback,
		BuiltIn:     true,
		Order:       20,
		// ConfigSettingKey documents that `enabled` lives inside strm302.config.
		ConfigSettingKey: settingConfigKey,
		Capabilities: []string{
			string(plugin.CapabilityAdminRoutes),
			string(plugin.CapabilityPlaybackHook),
			string(plugin.CapabilityProbeResolver),
			string(plugin.CapabilityExternalAPI),
		},
	}
}

// Enabled implements plugin.Plugin.
func (p *Plugin) Enabled() bool {
	return p != nil && p.mgr != nil && p.mgr.Enabled()
}

// SetEnabled implements plugin.Plugin.
func (p *Plugin) SetEnabled(enabled bool) error {
	if p == nil || p.mgr == nil {
		return plugin.ErrUnavailable
	}
	return p.mgr.SetEnabled(enabled)
}
