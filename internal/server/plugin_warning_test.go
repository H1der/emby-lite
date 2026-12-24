package server_test

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"emby-lite/internal/cache"
	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/server"
)

// failingCacheStore wraps a real in-memory store and can be switched into a
// failing DeletePrefix mode to exercise cache-invalidation warnings.
type failingCacheStore struct {
	cache.Store
	fail  atomic.Bool
	calls atomic.Int32
}

func (f *failingCacheStore) DeletePrefix(ctx context.Context, prefix string) error {
	f.calls.Add(1)
	if f.fail.Load() {
		return errors.New("simulated cache purge failure")
	}
	return f.Store.DeletePrefix(ctx, prefix)
}

func setupWarningTestServer(t *testing.T) (*server.Server, *failingCacheStore) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "test.db")
	cfg.Storage.DataDir = tmp
	cfg.Storage.CacheDir = filepath.Join(tmp, "cache")
	cfg.Storage.BackupDir = filepath.Join(tmp, "backups")

	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	fc := &failingCacheStore{Store: cache.NewMemoryStore(512)}
	t.Cleanup(func() { _ = fc.Close() })

	srv := server.New(cfg, db, fc)
	t.Cleanup(func() { srv.Close() })
	return srv, fc
}

func TestSetPluginEnabledCommittedWarningAndRetry(t *testing.T) {
	srv, fc := setupWarningTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	fc.fail.Store(true)
	rec := doJSON(t, h, http.MethodPut, "/api/admin/plugins/strm302/enabled", token, map[string]any{"enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("committed toggle with failing cache should return 200, got %d: %s", rec.Code, rec.Body.String())
	}
	obj := decodeObject(t, rec.Body.Bytes())
	if obj["warning"] == nil || obj["warning"] == "" {
		t.Fatalf("response should carry a warning, got: %s", rec.Body.String())
	}
	if obj["cache_invalidation_pending"] != true {
		t.Fatalf("response should mark cache_invalidation_pending, got: %s", rec.Body.String())
	}
	pluginObj, ok := obj["plugin"].(map[string]any)
	if !ok || pluginObj["id"] != "strm302" || pluginObj["enabled"] != true {
		t.Fatalf("response plugin snapshot should be enabled strm302, got: %s", rec.Body.String())
	}

	// Audit log must record the warning and pending marker.
	logs := doJSON(t, h, http.MethodGet, "/api/admin/audit-logs", token, nil)
	if logs.Code != http.StatusOK {
		t.Fatalf("list audit logs: %d %s", logs.Code, logs.Body.String())
	}
	rawLogs := string(logs.Body.Bytes())
	for _, needle := range []string{"plugin.enabled.update", "cache_invalidation_pending", "旧缓存清理失败"} {
		if !strings.Contains(rawLogs, needle) {
			t.Fatalf("audit log must contain %q, got: %s", needle, rawLogs)
		}
	}
	// Same-value retry must retry the pending cache invalidation.
	before := fc.calls.Load()
	rec = doJSON(t, h, http.MethodPut, "/api/admin/plugins/strm302/enabled", token, map[string]any{"enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("same-value retry while failing should return 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if fc.calls.Load() <= before {
		t.Fatalf("same-value toggle must retry pending cache purge (calls %d -> %d)", before, fc.calls.Load())
	}
	obj = decodeObject(t, rec.Body.Bytes())
	if obj["cache_invalidation_pending"] != true || obj["warning"] == nil {
		t.Fatalf("retry with failing cache should still warn, got: %s", rec.Body.String())
	}

	// Once the cache recovers, a same-value retry clears the pending marker
	// and returns the plain plugin snapshot.
	fc.fail.Store(false)
	rec = doJSON(t, h, http.MethodPut, "/api/admin/plugins/strm302/enabled", token, map[string]any{"enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("same-value retry after cache recovery should return 200, got %d: %s", rec.Code, rec.Body.String())
	}
	obj = decodeObject(t, rec.Body.Bytes())
	if obj["id"] != "strm302" || obj["enabled"] != true {
		t.Fatalf("recovered toggle should return plain strm302 snapshot, got: %s", rec.Body.String())
	}
	if _, hasWarning := obj["warning"]; hasWarning {
		t.Fatalf("recovered toggle must not carry warning, got: %s", rec.Body.String())
	}
	if _, hasPending := obj["cache_invalidation_pending"]; hasPending {
		t.Fatalf("recovered toggle must not carry cache_invalidation_pending, got: %s", rec.Body.String())
	}

	// With pending cleared, a further same-value toggle must short-circuit.
	callsAfter := fc.calls.Load()
	rec = doJSON(t, h, http.MethodPut, "/api/admin/plugins/strm302/enabled", token, map[string]any{"enabled": true})
	if rec.Code != http.StatusOK {
		t.Fatalf("same-value no-op toggle should return 200, got %d: %s", rec.Code, rec.Body.String())
	}
	if fc.calls.Load() != callsAfter {
		t.Fatalf("same-value toggle without pending invalidation must not purge cache again (calls %d -> %d)", callsAfter, fc.calls.Load())
	}
}
