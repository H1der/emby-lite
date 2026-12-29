package server

import (
	"errors"
	"log/slog"
	"net/http"

	"emby-lite/internal/mediainfo"
	"emby-lite/internal/plugin"

	"github.com/gin-gonic/gin"
)

// SetPlugins attaches the plugin manager used by the admin console.
func (a *AdminHandler) SetPlugins(mgr *plugin.Manager) {
	a.plugins = mgr
}

// ListPlugins returns every registered plugin with its live enabled state.
// GET /api/admin/plugins
func (a *AdminHandler) ListPlugins(c *gin.Context) {
	if a.plugins == nil {
		c.JSON(http.StatusOK, gin.H{"plugins": []plugin.Info{}, "total": 0})
		return
	}
	list := a.plugins.SortedList()
	c.JSON(http.StatusOK, gin.H{"plugins": list, "total": len(list)})
}

// GetPlugin returns one plugin snapshot.
// GET /api/admin/plugins/:id
func (a *AdminHandler) GetPlugin(c *gin.Context) {
	if a.plugins == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "plugin manager unavailable"})
		return
	}
	id := c.Param("id")
	info, ok := a.plugins.Get(id)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "plugin not found", "plugin_id": id})
		return
	}
	c.JSON(http.StatusOK, info)
}

// SetPluginEnabled is the single master switch that keeps the plugin manager and
// the plugin's own persisted `enabled` field in sync.
// PUT /api/admin/plugins/:id/enabled
func (a *AdminHandler) SetPluginEnabled(c *gin.Context) {
	if a.plugins == nil {
		c.JSON(http.StatusServiceUnavailable, gin.H{"error": "plugin manager unavailable"})
		return
	}
	id := c.Param("id")
	if _, ok := a.plugins.Get(id); !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "plugin not found", "plugin_id": id})
		return
	}
	var body struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&body); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid request body: " + err.Error()})
		return
	}
	if body.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "field 'enabled' is required"})
		return
	}
	info, err := a.plugins.SetEnabled(id, *body.Enabled)
	if err != nil {
		var cw plugin.CommittedWarning
		if errors.As(err, &cw) && cw.Committed() {
			warning := cw.Warning()
			pending := cw.CacheInvalidationPending()
			a.recordAudit(c, "plugin.enabled.update", "plugins", id, map[string]any{
				"enabled":                    info.Enabled,
				"warning":                    warning,
				"cache_invalidation_pending": pending,
			})
			c.JSON(http.StatusOK, gin.H{
				"plugin":                     info,
				"warning":                    warning,
				"cache_invalidation_pending": pending,
			})
			return
		}
		// A persist/apply failure is a server-side problem, not a bad request,
		// and the internal error detail stays in the log.
		if errors.Is(err, plugin.ErrUnknownPlugin) {
			c.JSON(http.StatusNotFound, gin.H{"error": "plugin not found", "plugin_id": id})
			return
		}
		slog.Error("failed to toggle plugin", "plugin_id", id, "enabled", *body.Enabled, "err", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "failed to update plugin state", "plugin_id": id})
		return
	}
	a.recordAudit(c, "plugin.enabled.update", "plugins", id, map[string]any{"enabled": info.Enabled})
	c.JSON(http.StatusOK, info)
}

// EnabledPlugins is the lightweight web-facing endpoint the player page uses to
// decide which optional features to render. Login is required (same group as the
// other /api/web routes).
// GET /api/web/plugins/enabled
func (a *AdminHandler) EnabledPlugins(c *gin.Context) {
	enabled := []string{}
	if a.plugins != nil {
		enabled = a.plugins.EnabledIDs()
	}
	c.JSON(http.StatusOK, gin.H{"enabled": enabled})
}

// featurePlugin attaches HTTP route registrars to a plugin implementation. The
// registrars live in this package because they need AdminHandler (services,
// audit logging), which the feature packages must not import.
//
// The embed keeps every optional capability reachable: because featurePlugin
// itself implements plugin.TaskRegistrar (delegating to the wrapped plugin), the
// manager's type assertion succeeds and export/restore tasks stay registered.
type featurePlugin struct {
	plugin.Plugin
	adminRoutes func(g *gin.RouterGroup)
	webRoutes   func(g *gin.RouterGroup)
}

// withRoutes wraps a plugin with its HTTP route registrars.
func withRoutes(base plugin.Plugin, admin, web func(g *gin.RouterGroup)) plugin.Plugin {
	return featurePlugin{Plugin: base, adminRoutes: admin, webRoutes: web}
}

// RegisterAdminRoutes implements plugin.AdminRouteRegistrar.
func (p featurePlugin) RegisterAdminRoutes(g *gin.RouterGroup) {
	if p.adminRoutes != nil {
		p.adminRoutes(g)
	}
}

// RegisterWebRoutes implements plugin.WebRouteRegistrar.
func (p featurePlugin) RegisterWebRoutes(g *gin.RouterGroup) {
	if p.webRoutes != nil {
		p.webRoutes(g)
	}
}

// RegisterTasks implements plugin.TaskRegistrar by forwarding to the wrapped
// plugin. Without this method the embed would swallow the wrapped plugin's task
// capability and the queue would have no handler for its task types.
func (p featurePlugin) RegisterTasks(reg plugin.TaskRegistration) {
	if inner, ok := p.Plugin.(plugin.TaskRegistrar); ok {
		inner.RegisterTasks(reg)
	}
}

// Unwrap returns the wrapped plugin instance (used by tests and diagnostics).
func (p featurePlugin) Unwrap() plugin.Plugin {
	return p.Plugin
}

// registerPlugin registers a built-in plugin with the manager and logs its boot
// state, so a wiring mistake is visible in the startup log instead of silent.
func registerPlugin(mgr *plugin.Manager, p plugin.Plugin) {
	if mgr == nil || p == nil {
		return
	}
	if err := mgr.Register(p); err != nil {
		slog.Warn("failed to register built-in plugin", "plugin", p.Meta().ID, "err", err)
		return
	}
	slog.Info("registered built-in plugin", "plugin", p.Meta().ID, "name", p.Meta().Name, "enabled", p.Enabled())
}

// registerDanmakuAdminRoutes exposes the Web 弹幕 settings. These stay reachable
// while the plugin is disabled so an operator can configure it first.
func (a *AdminHandler) registerDanmakuAdminRoutes(g *gin.RouterGroup) {
	g.GET("/danmaku/config", a.GetDanmakuConfig)
	g.PUT("/danmaku/config", a.UpdateDanmakuConfig)
	g.POST("/danmaku/test", a.TestDanmakuConfig)
	g.POST("/danmaku/cache/clear", a.ClearDanmakuCache)
}

// registerDanmakuWebRoutes exposes the player-facing danmaku APIs. The manager
// wraps this group with an enabled guard, so a disabled plugin answers 503.
func (a *AdminHandler) registerDanmakuWebRoutes(g *gin.RouterGroup) {
	g.GET("/danmaku/item/:itemId", a.GetItemDanmakuWeb)
	g.GET("/danmaku/search", a.SearchDanmakuWeb)
	g.GET("/danmaku/bangumi/:animeId", a.GetDanmakuBangumiWeb)
	g.PUT("/danmaku/binding/:itemId", a.SaveDanmakuBindingWeb)
	g.DELETE("/danmaku/binding/:itemId", a.DeleteDanmakuBindingWeb)
}

// registerSTRM302AdminRoutes exposes the STRM 302 settings and diagnostics.
func (a *AdminHandler) registerSTRM302AdminRoutes(g *gin.RouterGroup) {
	g.GET("/strm302/config", a.GetSTRM302Config)
	g.PUT("/strm302/config", a.UpdateSTRM302Config)
	g.POST("/strm302/test", a.TestSTRM302)
	g.DELETE("/strm302/cache", a.ClearSTRM302Cache)
}

// registerMediaInfoAdminRoutes exposes MediaInfoKeeper settings, diagnostics and
// the per-item maintenance actions. Configuration and read-only inspection stay
// reachable while the plugin is disabled so an operator can prepare it; every
// action that touches media files or the extraction queue is guarded and answers
// 503 plugin_disabled instead of silently doing nothing.
func (a *AdminHandler) registerMediaInfoAdminRoutes(g *gin.RouterGroup) {
	g.GET("/mediainfo/config", a.GetMediaInfoConfig)
	g.PUT("/mediainfo/config", a.UpdateMediaInfoConfig)
	g.GET("/mediainfo/status", a.GetMediaInfoStatus)
	g.GET("/items/:id/mediainfo/diagnose", a.DiagnoseItemMediaInfo)

	action := g.Group("", a.requireMediaInfoEnabled())
	action.POST("/mediainfo/export", a.ExportMediaInfo)
	action.POST("/mediainfo/restore", a.RestoreMediaInfo)
	action.POST("/items/:id/mediainfo/extract", a.ExtractItemMediaInfo)
	action.DELETE("/items/:id/mediainfo/json", a.DeleteItemMediaInfoJSON)
}

// requireMediaInfoEnabled rejects MediaInfo maintenance actions while the plugin
// master switch is off, using the same 503 contract as the manager's web guard.
func (a *AdminHandler) requireMediaInfoEnabled() gin.HandlerFunc {
	return func(c *gin.Context) {
		if a.mediainfoActive() {
			c.Next()
			return
		}
		a.writeMediaInfoDisabled(c)
		c.Abort()
	}
}

// writeMediaInfoDisabled emits the standard 503 plugin_disabled payload.
func (a *AdminHandler) writeMediaInfoDisabled(c *gin.Context) {
	c.JSON(http.StatusServiceUnavailable, gin.H{
		"error":     "plugin disabled: MediaInfoKeeper",
		"plugin_id": mediainfo.PluginID,
		"plugin":    "MediaInfoKeeper",
		"reason":    "plugin_disabled",
	})
}

// mediainfoActive reports whether the MediaInfo plugin allows action work.
func (a *AdminHandler) mediainfoActive() bool {
	return a.mediaInfo != nil && a.mediaInfo.Enabled()
}
