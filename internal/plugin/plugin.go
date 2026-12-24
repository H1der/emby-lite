// Package plugin provides a lightweight, dependency-free plugin framework for
// emby-lite's built-in feature modules (Web danmaku, STRM 302, MediaInfoKeeper).
//
// Design goals:
//   - Zero import cycles: this package must not import any feature package. Feature
//     packages implement the core Plugin interface (Meta/Enabled/SetEnabled) and,
//     optionally, capability interfaces such as AdminRouteRegistrar. The server
//     assembles everything through plugin.Manager.
//   - Capability interfaces instead of a fat interface: a plugin only implements
//     what it needs.
//   - Thread safety: Manager is safe for concurrent use from HTTP handlers,
//     playback hot paths, and background tasks.
//   - Backward compatibility: plugins that already own an `enabled` field inside
//     their own persisted config keep that field as the single source of truth.
//     Plugins without one fall back to `plugin.<id>.enabled` in the settings table.
package plugin

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"

	"emby-lite/internal/database"

	"github.com/gin-gonic/gin"
)

// Category groups plugins in the admin UI.
type Category string

const (
	CategoryPlayback Category = "playback"
	CategoryMetadata Category = "metadata"
	CategoryOther    Category = "other"
)

// Capability names a self-described plugin capability, surfaced through the API.
type Capability string

const (
	CapabilityAdminRoutes   Capability = "admin_routes"
	CapabilityWebRoutes     Capability = "web_routes"
	CapabilityTasks         Capability = "tasks"
	CapabilityPlaybackHook  Capability = "playback_hook"
	CapabilityScannerHook   Capability = "scanner_hook"
	CapabilityWebPlayer     Capability = "web_player"
	CapabilityProbeResolver Capability = "probe_resolver"
	CapabilityExternalAPI   Capability = "external_api"
)

// Errors returned by Manager.
var (
	ErrUnknownPlugin = errors.New("unknown plugin")
	ErrNoDB          = errors.New("plugin manager requires a settings database")
	ErrUnavailable   = errors.New("plugin service unavailable")
)

// Meta is the static identity of a plugin.
type Meta struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Version     string   `json:"version"`
	Category    Category `json:"category"`
	BuiltIn     bool     `json:"built_in"`
	// ConfigSettingKey names the DB settings row that owns this plugin's `enabled`
	// flag when the plugin persists its switch inside its own config document.
	// Empty means the manager persists `plugin.<id>.enabled` itself.
	ConfigSettingKey string `json:"config_setting_key,omitempty"`
	// Order is the display order inside a category (ascending).
	Order        int      `json:"order"`
	Capabilities []string `json:"capabilities"`
}

// Info is the live, API-facing snapshot of a registered plugin.
type Info struct {
	Meta
	Enabled     bool   `json:"enabled"`
	Status      string `json:"status"`
	EnabledKey  string `json:"enabled_key"`
	SelfManaged bool   `json:"self_managed"`
}

// Plugin is the minimal contract every plugin must satisfy.
type Plugin interface {
	// Meta returns the static plugin identity.
	Meta() Meta
	// Enabled reports whether the plugin is currently switched on.
	Enabled() bool
	// SetEnabled flips the plugin switch and persists it.
	SetEnabled(enabled bool) error
}

// CommittedWarning is implemented by errors that report a non-fatal follow-up
// failure after a plugin mutation was already persisted and published (for
// example a cache purge failure). Callers must treat the mutation as committed
// and surface the warning instead of reporting the toggle as failed.
type CommittedWarning interface {
	error
	Committed() bool
	Warning() string
	CacheInvalidationPending() bool
}

// AdminRouteRegistrar is implemented by plugins that expose admin console APIs.
// Registration must be idempotent and must not depend on the enabled state: admin
// config endpoints stay reachable so an operator can configure a disabled plugin.
type AdminRouteRegistrar interface {
	RegisterAdminRoutes(g *gin.RouterGroup)
}

// WebRouteRegistrar is implemented by plugins that expose logged-in user APIs.
// The manager guards every route with an enabled check, returning 503 when the
// plugin is disabled, so plugins never need to repeat the check.
type WebRouteRegistrar interface {
	RegisterWebRoutes(g *gin.RouterGroup)
}

// TaskHandler has the exact shape of task.HandlerFunc, so the manager can wrap
// plugin handlers without importing the task package (avoids an import cycle).
type TaskHandler func(ctx context.Context, payload []byte, report ProgressReporter) error

// ProgressReporter mirrors task.ProgressReporter.
type ProgressReporter func(progress, total int, message string)

// TaskRegistrar is implemented by plugins that own background task types.
type TaskRegistrar interface {
	RegisterTasks(reg TaskRegistration)
}

// TaskRegistration is the thin surface the manager hands to plugins for task
// registration. It keeps the plugin package free of a task package dependency.
type TaskRegistration interface {
	// Register registers a handler that is skipped (with a clear error) when the
	// plugin is disabled.
	Register(taskType, description string, fn TaskHandler)
}

// PlaybackGate lets playback consult a plugin before intercepting a STRM URL.
type PlaybackGate interface {
	// ShouldIntercept reports whether this plugin wants to handle rawURL.
	ShouldIntercept(r *http.Request, rawURL string) bool
}

type entry struct {
	plug     Plugin
	info     Meta
	enabled  func() bool
	setState func(bool) error
	// setMu serializes enable/disable commits for this plugin so a slow switch
	// (which may persist to the DB) cannot interleave with a concurrent toggle
	// and leave memory and the settings table disagreeing.
	setMu sync.Mutex
}

// Manager owns the registry and the global enable/disable switches.
type Manager struct {
	db *database.DB

	mu      sync.RWMutex
	entries map[string]*entry
	order   []string

	// webGuards run before the per-plugin enabled guard on web route groups.
	webGuards []gin.HandlerFunc
}

// NewManager creates a manager. db may be nil for plugins that fully self-manage
// their enabled flag (used by unit tests); plugins without a self-managed flag
// then report ErrNoDB when toggled.
func NewManager(db *database.DB) *Manager {
	return &Manager{
		db:      db,
		entries: make(map[string]*entry, 8),
	}
}

func enabledSettingKey(id string) string {
	return "plugin." + id + ".enabled"
}

// Register adds a plugin to the registry. Re-registering the same id replaces the
// previous entry, which keeps tests and hot reloads simple.
func (m *Manager) Register(p Plugin) error {
	if m == nil || p == nil {
		return errors.New("plugin is nil")
	}
	meta := p.Meta()
	id := strings.TrimSpace(meta.ID)
	if id == "" {
		return errors.New("plugin id is required")
	}
	meta.ID = id
	if meta.Capabilities == nil {
		meta.Capabilities = []string{}
	}
	e := &entry{
		plug: p,
		info: meta,
	}
	if key := strings.TrimSpace(meta.ConfigSettingKey); key != "" {
		// The plugin persists `enabled` inside its own config document.
		e.enabled = p.Enabled
		e.setState = p.SetEnabled
	} else {
		// The manager persists `plugin.<id>.enabled`.
		e.enabled = func() bool {
			if m.db == nil {
				return p.Enabled()
			}
			return strings.TrimSpace(m.db.GetSetting(enabledSettingKey(id), "")) == "true"
		}
		e.setState = func(v bool) error {
			if m.db == nil {
				return ErrNoDB
			}
			// Apply in memory first, then persist: a plugin whose own switch
			// cannot change must never leave a "true" row behind, and a failed
			// write rolls the in-memory state back so both agree.
			prev := p.Enabled()
			if prev != v {
				if err := p.SetEnabled(v); err != nil {
					return err
				}
			}
			val := "false"
			if v {
				val = "true"
			}
			if err := m.db.SetSetting(enabledSettingKey(id), val, false); err != nil {
				if prev != v {
					if rbErr := p.SetEnabled(prev); rbErr != nil {
						slog.Error("failed to roll back plugin state after persist failure",
							"plugin", id, "rollback_to", prev, "err", rbErr)
					}
				}
				return err
			}
			return nil
		}
		if m.db != nil {
			// Startup sync: a persisted switch always wins over the instance
			// default, and a first-ever registration persists the default so the
			// row exists before any toggle rolls back against it.
			if stored := strings.TrimSpace(m.db.GetSetting(enabledSettingKey(id), "")); stored != "" {
				want := stored == "true"
				if p.Enabled() != want {
					if err := p.SetEnabled(want); err != nil {
						return fmt.Errorf("sync persisted state for plugin %s: %w", id, err)
					}
				}
			} else {
				val := "false"
				if p.Enabled() {
					val = "true"
				}
				if err := m.db.SetSetting(enabledSettingKey(id), val, false); err != nil {
					return fmt.Errorf("persist initial state for plugin %s: %w", id, err)
				}
			}
		}
	}
	m.mu.Lock()
	if _, exists := m.entries[id]; !exists {
		m.order = append(m.order, id)
	}
	m.entries[id] = e
	m.mu.Unlock()
	return nil
}

// List returns every registered plugin ordered by registration sequence.
func (m *Manager) List() []Info {
	if m == nil {
		return []Info{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Info, 0, len(m.order))
	for _, id := range m.order {
		e := m.entries[id]
		if e == nil {
			continue
		}
		out = append(out, m.snapshot(e))
	}
	return out
}

// SortedList returns plugins ordered by category then id (stable for the admin UI).
func (m *Manager) SortedList() []Info {
	out := m.List()
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Category != out[j].Category {
			return out[i].Category < out[j].Category
		}
		if out[i].Order != out[j].Order {
			return out[i].Order < out[j].Order
		}
		return out[i].ID < out[j].ID
	})
	return out
}

func (m *Manager) snapshot(e *entry) Info {
	enabled := false
	if e.enabled != nil {
		enabled = e.enabled()
	} else {
		enabled = e.plug.Enabled()
	}
	return snapshotWithEnabled(e, enabled)
}

// snapshotWithEnabled builds the Info for e using an explicit enabled value, so
// a toggle response can report the value this call committed without re-reading
// live state that a concurrent config PUT could already have flipped.
func snapshotWithEnabled(e *entry, enabled bool) Info {
	status := "disabled"
	if enabled {
		status = "enabled"
	}
	key := enabledSettingKey(e.info.ID)
	if k := strings.TrimSpace(e.info.ConfigSettingKey); k != "" {
		key = k
	}
	return Info{
		Meta:        e.info,
		Enabled:     enabled,
		Status:      status,
		EnabledKey:  key,
		SelfManaged: strings.TrimSpace(e.info.ConfigSettingKey) != "",
	}
}

// Get returns a single plugin snapshot.
func (m *Manager) Get(id string) (Info, bool) {
	if m == nil {
		return Info{}, false
	}
	m.mu.RLock()
	e := m.entries[strings.TrimSpace(id)]
	m.mu.RUnlock()
	if e == nil {
		return Info{}, false
	}
	return m.snapshot(e), true
}

// IsEnabled reports whether the plugin exists and is switched on.
func (m *Manager) IsEnabled(id string) bool {
	if m == nil {
		return false
	}
	m.mu.RLock()
	e := m.entries[strings.TrimSpace(id)]
	m.mu.RUnlock()
	if e == nil || e.enabled == nil {
		return false
	}
	return e.enabled()
}

// EnabledIDs returns the ids of all enabled plugins.
func (m *Manager) EnabledIDs() []string {
	if m == nil {
		return []string{}
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]string, 0, len(m.order))
	for _, id := range m.order {
		if e := m.entries[id]; e != nil && e.enabled != nil && e.enabled() {
			out = append(out, id)
		}
	}
	sort.Strings(out)
	return out
}

// SetEnabled flips the switch for one plugin and returns its updated snapshot.
func (m *Manager) SetEnabled(id string, enabled bool) (Info, error) {
	if m == nil {
		return Info{}, ErrUnknownPlugin
	}
	m.mu.RLock()
	e := m.entries[strings.TrimSpace(id)]
	m.mu.RUnlock()
	if e == nil {
		return Info{}, fmt.Errorf("%w: %s", ErrUnknownPlugin, id)
	}
	if e.setState == nil {
		return Info{}, fmt.Errorf("plugin %s does not support enable/disable", id)
	}
	e.setMu.Lock()
	defer e.setMu.Unlock()
	if err := e.setState(enabled); err != nil {
		// A committed-with-warning mutation (e.g. strm302 cache purge failure)
		// still committed: return the snapshot for this call's value together
		// with the warning error so the caller reports 200 + warning.
		var cw CommittedWarning
		if errors.As(err, &cw) && cw.Committed() {
			return snapshotWithEnabled(e, enabled), err
		}
		return Info{}, err
	}
	// Report the value this call committed, never a re-read that a concurrent
	// config PUT could already have raced against.
	return snapshotWithEnabled(e, enabled), nil
}

// RegisterAdminRoutes lets every plugin register its admin endpoints.
func (m *Manager) RegisterAdminRoutes(g *gin.RouterGroup) {
	if m == nil || g == nil {
		return
	}
	for _, e := range m.snapshotEntries() {
		if r, ok := e.plug.(AdminRouteRegistrar); ok {
			r.RegisterAdminRoutes(g)
		}
	}
}

// RegisterWebRoutes lets every plugin register its web endpoints, wrapping each
// in the manager-level auth guards first and then the enabled guard, so a
// disabled plugin answers 503 uniformly while an anonymous caller is rejected
// with 401 before it can learn whether the plugin is on.
func (m *Manager) RegisterWebRoutes(g *gin.RouterGroup) {
	if m == nil || g == nil {
		return
	}
	m.mu.RLock()
	guards := make([]gin.HandlerFunc, len(m.webGuards))
	copy(guards, m.webGuards)
	m.mu.RUnlock()
	for _, e := range m.snapshotEntries() {
		if r, ok := e.plug.(WebRouteRegistrar); ok {
			id := e.info.ID
			handlers := make([]gin.HandlerFunc, 0, len(guards)+1)
			handlers = append(handlers, guards...)
			handlers = append(handlers, m.RequireEnabled(id))
			guarded := g.Group("", handlers...)
			r.RegisterWebRoutes(guarded)
		}
	}
}

// SetWebGuards installs handlers that run on every plugin web route group
// before its enabled guard. The server uses it to require a logged-in user, so
// a disabled plugin never leaks its state to anonymous callers.
func (m *Manager) SetWebGuards(guards ...gin.HandlerFunc) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.webGuards = append([]gin.HandlerFunc(nil), guards...)
	m.mu.Unlock()
}

// RequireEnabled aborts with 503 when the named plugin is disabled. The display
// name is resolved once so the guard does no map lookups per request.
func (m *Manager) RequireEnabled(id string) gin.HandlerFunc {
	name := id
	if info, ok := m.Get(id); ok && strings.TrimSpace(info.Name) != "" {
		name = info.Name
	}
	return func(c *gin.Context) {
		if m.IsEnabled(id) {
			c.Next()
			return
		}
		c.JSON(http.StatusServiceUnavailable, gin.H{
			"error":     "plugin disabled: " + name,
			"plugin_id": id,
			"plugin":    name,
			"reason":    "plugin_disabled",
		})
		c.Abort()
	}
}

func (m *Manager) snapshotEntries() []*entry {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]*entry, 0, len(m.order))
	for _, id := range m.order {
		if e := m.entries[id]; e != nil {
			out = append(out, e)
		}
	}
	return out
}

// RegisterTasks hands each plugin to the supplied task registry. Handlers are
// wrapped so a disabled plugin fails fast with a clear error instead of running.
func (m *Manager) RegisterTasks(inner TaskRegistration) {
	if m == nil || inner == nil {
		return
	}
	for _, e := range m.snapshotEntries() {
		r, ok := e.plug.(TaskRegistrar)
		if !ok {
			continue
		}
		pluginID := e.info.ID
		pluginName := strings.TrimSpace(e.info.Name)
		if pluginName == "" {
			pluginName = pluginID
		}
		r.RegisterTasks(&guardedTaskRegistration{
			inner:      inner,
			pluginID:   pluginID,
			pluginName: pluginName,
			isEnabled:  m.IsEnabled,
		})
	}
}

type guardedTaskRegistration struct {
	inner      TaskRegistration
	pluginID   string
	pluginName string
	isEnabled  func(string) bool
}

func (g *guardedTaskRegistration) Register(taskType, description string, fn TaskHandler) {
	if g.inner == nil || fn == nil {
		return
	}
	// The guard reads only immutable fields, so concurrent task executions do
	// not race on a captured plugin name.
	wrapped := func(ctx context.Context, payload []byte, report ProgressReporter) error {
		if g.isEnabled != nil && !g.isEnabled(g.pluginID) {
			return fmt.Errorf("插件未启用：%s（请在管理后台启用后重试）", g.pluginName)
		}
		return fn(ctx, payload, report)
	}
	g.inner.Register(taskType, description, wrapped)
}

