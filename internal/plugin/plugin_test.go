package plugin

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"emby-lite/internal/config"
	"emby-lite/internal/database"

	"github.com/gin-gonic/gin"
)

func openPluginTestDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "plugin.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// fakePlugin is a self-contained plugin whose switch lives in memory.
type fakePlugin struct {
	meta    Meta
	mu      sync.Mutex
	enabled bool
	sets    int
}

func newFakePlugin(id string, selfManaged bool, enabled bool) *fakePlugin {
	m := Meta{ID: id, Name: id + " name", Version: "1.0.0", Category: CategoryOther}
	if selfManaged {
		m.ConfigSettingKey = id + ".config"
	}
	return &fakePlugin{meta: m, enabled: enabled}
}

func (f *fakePlugin) Meta() Meta { return f.meta }

func (f *fakePlugin) Enabled() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.enabled
}

func (f *fakePlugin) SetEnabled(v bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.enabled = v
	f.sets++
	return nil
}

func TestManagerRegisterAndList(t *testing.T) {
	db := openPluginTestDB(t)
	m := NewManager(db)

	selfManaged := newFakePlugin("self", true, true)
	managed := newFakePlugin("managed", false, false)
	if err := m.Register(selfManaged); err != nil {
		t.Fatalf("register self-managed: %v", err)
	}
	if err := m.Register(managed); err != nil {
		t.Fatalf("register managed: %v", err)
	}

	list := m.List()
	if len(list) != 2 {
		t.Fatalf("expected 2 plugins, got %d", len(list))
	}
	if list[0].ID != "self" || !list[0].SelfManaged {
		t.Fatalf("first plugin should be the self-managed one: %+v", list[0])
	}
	if !list[0].Enabled {
		t.Fatal("self-managed plugin should report its own enabled state")
	}
	if list[1].SelfManaged {
		t.Fatal("managed plugin must not report self-management")
	}
	if list[1].EnabledKey != "plugin.managed.enabled" {
		t.Fatalf("unexpected enabled key: %s", list[1].EnabledKey)
	}
	if list[1].Enabled {
		t.Fatal("managed plugin should default to disabled")
	}
}

func TestManagerRegisterRejectsInvalid(t *testing.T) {
	m := NewManager(nil)
	if err := m.Register(nil); err == nil {
		t.Fatal("expected error for nil plugin")
	}
	if err := m.Register(newFakePlugin("", false, false)); err == nil {
		t.Fatal("expected error for empty id")
	}
}

func TestManagerSetEnabledPersistsForManagedPlugin(t *testing.T) {
	db := openPluginTestDB(t)
	m := NewManager(db)
	p := newFakePlugin("managed", false, false)
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}

	info, err := m.SetEnabled("managed", true)
	if err != nil {
		t.Fatalf("set enabled: %v", err)
	}
	if !info.Enabled || info.Status != "enabled" {
		t.Fatalf("unexpected info after enable: %+v", info)
	}
	if got := db.GetSetting("plugin.managed.enabled", ""); got != "true" {
		t.Fatalf("expected persisted setting, got %q", got)
	}
	if !p.Enabled() {
		t.Fatal("plugin should have received the enable call")
	}

	// A fresh manager over the same DB must observe the persisted state, which is
	// what keeps the switch stable across restarts.
	fresh := NewManager(db)
	p2 := newFakePlugin("managed", false, false)
	if err := fresh.Register(p2); err != nil {
		t.Fatalf("register on fresh manager: %v", err)
	}
	if !fresh.IsEnabled("managed") {
		t.Fatal("fresh manager should read the persisted enabled state")
	}

	if _, err := m.SetEnabled("managed", false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if got := db.GetSetting("plugin.managed.enabled", ""); got != "false" {
		t.Fatalf("expected persisted false, got %q", got)
	}
}

func TestManagerSetEnabledUnknownOrNoDB(t *testing.T) {
	db := openPluginTestDB(t)
	m := NewManager(db)
	if _, err := m.SetEnabled("missing", true); !errors.Is(err, ErrUnknownPlugin) {
		t.Fatalf("expected ErrUnknownPlugin, got %v", err)
	}

	noDB := NewManager(nil)
	if err := noDB.Register(newFakePlugin("managed", false, false)); err != nil {
		t.Fatalf("register: %v", err)
	}
	if _, err := noDB.SetEnabled("managed", true); !errors.Is(err, ErrNoDB) {
		t.Fatalf("expected ErrNoDB, got %v", err)
	}
}

func TestManagerEnabledIDsAndSortedList(t *testing.T) {
	db := openPluginTestDB(t)
	m := NewManager(db)

	a := newFakePlugin("zeta", true, true)
	a.meta.Category = CategoryPlayback
	a.meta.Order = 20
	b := newFakePlugin("alpha", true, false)
	b.meta.Category = CategoryPlayback
	b.meta.Order = 10
	c := newFakePlugin("meta", true, true)
	c.meta.Category = CategoryMetadata
	c.meta.Order = 40
	for _, p := range []*fakePlugin{a, b, c} {
		if err := m.Register(p); err != nil {
			t.Fatalf("register %s: %v", p.meta.ID, err)
		}
	}

	ids := m.EnabledIDs()
	if len(ids) != 2 || ids[0] != "meta" || ids[1] != "zeta" {
		t.Fatalf("unexpected enabled ids: %v", ids)
	}

	sorted := m.SortedList()
	if sorted[0].ID != "meta" || sorted[1].ID != "alpha" || sorted[2].ID != "zeta" {
		t.Fatalf("unexpected sorted order: %v", []string{sorted[0].ID, sorted[1].ID, sorted[2].ID})
	}
}

// routeTestPlugin records the route groups it was handed.
type routeTestPlugin struct {
	*fakePlugin
	adminHits int
	webHits   int
	handler   func(*gin.Context)
}

func (r *routeTestPlugin) RegisterAdminRoutes(g *gin.RouterGroup) {
	r.adminHits++
	g.GET("/admin-probe", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) })
}

func (r *routeTestPlugin) RegisterWebRoutes(g *gin.RouterGroup) {
	r.webHits++
	g.GET("/web-probe", func(c *gin.Context) {
		if r.handler != nil {
			r.handler(c)
			return
		}
		c.JSON(http.StatusOK, gin.H{"ok": true})
	})
}

func TestManagerWebRoutesGuardedByEnabledState(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openPluginTestDB(t)
	m := NewManager(db)

	p := &routeTestPlugin{fakePlugin: newFakePlugin("web", true, false)}
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}

	r := gin.New()
	adminAPI := r.Group("/api/admin")
	webAPI := r.Group("/api/web")
	m.RegisterAdminRoutes(adminAPI)
	m.RegisterWebRoutes(webAPI)

	// Admin routes stay reachable while the plugin is disabled.
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/admin/admin-probe", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("admin route should stay reachable, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/web/web-probe", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled plugin web route should answer 503, got %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode body: %v", err)
	}
	if body["reason"] != "plugin_disabled" || body["plugin_id"] != "web" {
		t.Fatalf("unexpected 503 body: %v", body)
	}

	if _, err := m.SetEnabled("web", true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/web/web-probe", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("enabled plugin web route should answer 200, got %d", rec.Code)
	}
}

// taskTestPlugin registers one task handler.
type taskTestPlugin struct {
	*fakePlugin
	registered []string
	handler    TaskHandler
}

func (p *taskTestPlugin) RegisterTasks(reg TaskRegistration) {
	p.registered = append(p.registered, "export_mediainfo")
	reg.Register("export_mediainfo", "test task", func(ctx context.Context, payload []byte, report ProgressReporter) error {
		if p.handler != nil {
			return p.handler(ctx, payload, report)
		}
		return nil
	})
}

// recordingRegistration captures the wrapped handlers.
type recordingRegistration struct {
	handlers map[string]TaskHandler
}

func (r *recordingRegistration) Register(taskType, description string, fn TaskHandler) {
	if r.handlers == nil {
		r.handlers = map[string]TaskHandler{}
	}
	r.handlers[taskType] = fn
}

func TestManagerTasksFailFastWhenDisabled(t *testing.T) {
	db := openPluginTestDB(t)
	m := NewManager(db)
	p := &taskTestPlugin{fakePlugin: newFakePlugin("tasked", true, false)}
	if err := m.Register(p); err != nil {
		t.Fatalf("register: %v", err)
	}

	rec := &recordingRegistration{}
	m.RegisterTasks(rec)
	fn, ok := rec.handlers["export_mediainfo"]
	if !ok {
		t.Fatalf("task should have been registered, got %v", rec.handlers)
	}

	ran := false
	p.handler = func(ctx context.Context, payload []byte, report ProgressReporter) error {
		ran = true
		return nil
	}

	err := fn(context.Background(), nil, nil)
	if err == nil {
		t.Fatal("disabled plugin task should fail")
	}
	if ran {
		t.Fatal("disabled plugin task must not execute the handler")
	}
	if !strings.Contains(err.Error(), "插件未启用") {
		t.Fatalf("expected a clear disabled message, got %v", err)
	}

	if _, err := m.SetEnabled("tasked", true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	if err := fn(context.Background(), nil, nil); err != nil {
		t.Fatalf("enabled task should run: %v", err)
	}
	if !ran {
		t.Fatal("enabled plugin task should execute the handler")
	}
}
