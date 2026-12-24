package server_test

import (
	"net/http"
	"strings"
	"testing"
)

// danmakuWebRoutes are the player-facing Web 弹幕 endpoints owned by the plugin.
// Every one of them must answer 503 while the plugin is disabled, and must not be
// reachable at all without a login.
var danmakuWebRoutes = []struct {
	method string
	path   string
}{
	{http.MethodGet, "/api/web/danmaku/item/item-1"},
	{http.MethodGet, "/api/web/danmaku/search?keyword=test"},
	{http.MethodGet, "/api/web/danmaku/bangumi/1"},
	{http.MethodPut, "/api/web/danmaku/binding/item-1"},
	{http.MethodDelete, "/api/web/danmaku/binding/item-1"},
}

// TestPluginEndpointsRequireAuthentication pins the guard order: plugin state must
// never leak to an anonymous caller (401 before the enabled guard's 503) and the
// admin surface must stay admin-session-only (no API keys, no regular users).
func TestPluginEndpointsRequireAuthentication(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	adminTok := loginAdmin(t, h)

	// --- anonymous -------------------------------------------------------
	if rec := doJSON(t, h, http.MethodGet, "/api/web/plugins/enabled", "", nil); rec.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous /api/web/plugins/enabled must 401, got %d %s", rec.Code, rec.Body.String())
	}
	for _, route := range danmakuWebRoutes {
		rec := doJSON(t, h, route.method, route.path, "", nil)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("anonymous %s %s must 401 (not a plugin-state probe), got %d %s",
				route.method, route.path, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "plugin_disabled") {
			t.Fatalf("anonymous %s %s leaked the plugin state: %s", route.method, route.path, rec.Body.String())
		}
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/admin/plugins", "", nil); rec.Code != http.StatusForbidden {
		t.Fatalf("anonymous /api/admin/plugins must 403, got %d %s", rec.Code, rec.Body.String())
	}

	// --- regular (non-admin) user ---------------------------------------
	noDL := false
	bobPassword := "bob" + "-secret-123"
	if rec := doJSON(t, h, http.MethodPost, "/api/admin/users", adminTok, map[string]any{
		"username":     "bob",
		"password":     bobPassword,
		"is_admin":     false,
		"can_download": &noDL,
	}); rec.Code != http.StatusCreated {
		t.Fatalf("create regular user: %d %s", rec.Code, rec.Body.String())
	}
	loginResp := doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "bob",
		"Pw":       bobPassword,
	})
	if loginResp.Code != http.StatusOK {
		t.Fatalf("login as bob: %d %s", loginResp.Code, loginResp.Body.String())
	}
	bobTok, _ := decodeObject(t, loginResp.Body.Bytes())["AccessToken"].(string)
	if bobTok == "" {
		t.Fatalf("bob login missing AccessToken: %s", loginResp.Body.String())
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/admin/plugins", bobTok, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("regular user /api/admin/plugins must 403, got %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodPut, "/api/admin/plugins/danmaku/enabled", bobTok, map[string]any{"enabled": true}); rec.Code != http.StatusForbidden {
		t.Fatalf("regular user plugin toggle must 403, got %d %s", rec.Code, rec.Body.String())
	}
	// A logged-in non-admin still sees the shared enabled list.
	if rec := doJSON(t, h, http.MethodGet, "/api/web/plugins/enabled", bobTok, nil); rec.Code != http.StatusOK {
		t.Fatalf("regular user /api/web/plugins/enabled must 200, got %d %s", rec.Code, rec.Body.String())
	}

	// --- API key principal ----------------------------------------------
	keyResp := doJSON(t, h, http.MethodPost, "/api/admin/keys", adminTok, map[string]any{"name": "guards-test"})
	if keyResp.Code != http.StatusCreated {
		t.Fatalf("create api key: %d %s", keyResp.Code, keyResp.Body.String())
	}
	apiKey, _ := decodeObject(t, keyResp.Body.Bytes())["key"].(string)
	if apiKey == "" {
		t.Fatalf("api key missing: %s", keyResp.Body.String())
	}
	// API keys authenticate Emby traffic but must never reach the admin console.
	keyList := doJSON(t, h, http.MethodGet, "/api/admin/plugins?api_key="+apiKey, "", nil)
	if keyList.Code != http.StatusForbidden {
		t.Fatalf("api-key admin list must 403, got %d %s", keyList.Code, keyList.Body.String())
	}
}

// TestDisabledPluginWebRoutesAnswer503 locks the 503 contract for every danmaku
// player route while the plugin is switched off.
func TestDisabledPluginWebRoutesAnswer503(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	// 弹幕 starts disabled: the plugin config default is off.
	if cfg := decodeObject(t, doJSON(t, h, http.MethodGet, "/api/admin/danmaku/config", token, nil).Body.Bytes()); cfg["enabled"] != false {
		t.Fatalf("danmaku should start disabled, got %v", cfg["enabled"])
	}

	for _, route := range danmakuWebRoutes {
		rec := doJSON(t, h, route.method, route.path, token, nil)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("disabled %s %s must 503, got %d %s", route.method, route.path, rec.Code, rec.Body.String())
		}
		obj := decodeObject(t, rec.Body.Bytes())
		if obj["reason"] != "plugin_disabled" || obj["plugin_id"] != "danmaku" {
			t.Fatalf("unexpected 503 payload for %s: %v", route.path, obj)
		}
	}

	// Enabling through the plugin API unblocks every route (handlers then decide
	// on their own, but never with the enabled guard's 503 contract).
	if rec := doJSON(t, h, http.MethodPut, "/api/admin/plugins/danmaku/enabled", token, map[string]any{"enabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("enable danmaku: %d %s", rec.Code, rec.Body.String())
	}
	for _, route := range danmakuWebRoutes {
		rec := doJSON(t, h, route.method, route.path, token, nil)
		// The handlers may still refuse on their own (e.g. no API URL configured),
		// but the manager-level enabled guard must no longer answer.
		if strings.Contains(rec.Body.String(), "plugin_disabled") {
			t.Fatalf("enabled %s %s must not be guarded by the plugin manager, got %d %s",
				route.method, route.path, rec.Code, rec.Body.String())
		}
	}
}

// TestMediaInfoActionsRejectedWhileDisabled verifies the per-action guard: config
// and status stay readable, file/queue actions answer 503.
func TestMediaInfoActionsRejectedWhileDisabled(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	if rec := doJSON(t, h, http.MethodPut, "/api/admin/plugins/mediainfo-keeper/enabled", token, map[string]any{"enabled": false}); rec.Code != http.StatusOK {
		t.Fatalf("disable mediainfo: %d %s", rec.Code, rec.Body.String())
	}

	actions := []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/api/admin/mediainfo/export", map[string]any{"library_ids": []string{"lib1"}}},
		{http.MethodPost, "/api/admin/mediainfo/restore", map[string]any{"library_ids": []string{"lib1"}}},
		{http.MethodPost, "/api/admin/items/item-1/mediainfo/extract", nil},
		{http.MethodDelete, "/api/admin/items/item-1/mediainfo/json", nil},
	}
	for _, a := range actions {
		rec := doJSON(t, h, a.method, a.path, token, a.body)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("disabled %s %s must 503, got %d %s", a.method, a.path, rec.Code, rec.Body.String())
		}
		if obj := decodeObject(t, rec.Body.Bytes()); obj["reason"] != "plugin_disabled" {
			t.Fatalf("unexpected 503 payload for %s: %v", a.path, obj)
		}
	}

	// Read-only surfaces stay reachable so an operator can prepare the plugin.
	if rec := doJSON(t, h, http.MethodGet, "/api/admin/mediainfo/config", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("mediainfo config must stay readable while disabled: %d %s", rec.Code, rec.Body.String())
	}
	if rec := doJSON(t, h, http.MethodGet, "/api/admin/mediainfo/status", token, nil); rec.Code != http.StatusOK {
		t.Fatalf("mediainfo status must stay readable while disabled: %d %s", rec.Code, rec.Body.String())
	}

	// A malformed batch payload is a 4xx, never a silent all-library run.
	if rec := doJSON(t, h, http.MethodPut, "/api/admin/plugins/mediainfo-keeper/enabled", token, map[string]any{"enabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("re-enable mediainfo: %d %s", rec.Code, rec.Body.String())
	}
	badReq := doJSON(t, h, http.MethodPost, "/api/admin/mediainfo/export", token, map[string]any{"library_ids": "not-a-list"})
	if badReq.Code != http.StatusBadRequest {
		t.Fatalf("malformed export payload must 400, got %d %s", badReq.Code, badReq.Body.String())
	}
}

// TestPluginToggleWritesAuditLog checks the toggle is traceable in the audit log.
func TestPluginToggleWritesAuditLog(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	if rec := doJSON(t, h, http.MethodPut, "/api/admin/plugins/danmaku/enabled", token, map[string]any{"enabled": true}); rec.Code != http.StatusOK {
		t.Fatalf("enable danmaku: %d %s", rec.Code, rec.Body.String())
	}
	logs := doJSON(t, h, http.MethodGet, "/api/admin/audit-logs", token, nil)
	if logs.Code != http.StatusOK {
		t.Fatalf("list audit logs: %d %s", logs.Code, logs.Body.String())
	}
	if !strings.Contains(logs.Body.String(), "plugin.enabled.update") {
		t.Fatalf("expected a plugin.enabled.update audit entry, got %s", logs.Body.String())
	}

	// Configuration updates are audited with the master switch value.
	if rec := doJSON(t, h, http.MethodPut, "/api/admin/mediainfo/config", token, map[string]any{"max_concurrent_count": 2}); rec.Code != http.StatusOK {
		t.Fatalf("update mediainfo config: %d %s", rec.Code, rec.Body.String())
	}
	logs = doJSON(t, h, http.MethodGet, "/api/admin/audit-logs", token, nil)
	if !strings.Contains(logs.Body.String(), "mediainfo.config.update") {
		t.Fatalf("expected a mediainfo.config.update audit entry, got %s", logs.Body.String())
	}
}

// TestMediaInfoConfigUpdateKeepsOmittedEnabled covers the legacy-client contract:
// a PUT body without `enabled` must not flip the master switch off.
func TestMediaInfoConfigUpdateKeepsOmittedEnabled(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	before := decodeObject(t, doJSON(t, h, http.MethodGet, "/api/admin/mediainfo/config", token, nil).Body.Bytes())
	if before["enabled"] != true {
		t.Fatalf("mediainfo should default to enabled, got %v", before["enabled"])
	}

	rec := doJSON(t, h, http.MethodPut, "/api/admin/mediainfo/config", token, map[string]any{"max_concurrent_count": 3})
	if rec.Code != http.StatusOK {
		t.Fatalf("update config: %d %s", rec.Code, rec.Body.String())
	}
	after := decodeObject(t, rec.Body.Bytes())
	if after["enabled"] != true {
		t.Fatalf("omitting `enabled` must keep it true, got %v", after["enabled"])
	}
	if v, _ := after["max_concurrent_count"].(float64); int(v) != 3 {
		t.Fatalf("expected max_concurrent_count=3, got %v", after["max_concurrent_count"])
	}

	// An explicit false disables the plugin through the same path as the toggle.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/mediainfo/config", token, map[string]any{"enabled": false})
	if rec.Code != http.StatusOK {
		t.Fatalf("disable via config: %d %s", rec.Code, rec.Body.String())
	}
	if obj := decodeObject(t, rec.Body.Bytes()); obj["enabled"] != false {
		t.Fatalf("explicit enabled=false must flip the switch: %v", obj)
	}
	detail := decodeObject(t, doJSON(t, h, http.MethodGet, "/api/admin/plugins/mediainfo-keeper", token, nil).Body.Bytes())
	if detail["enabled"] != false {
		t.Fatalf("plugin manager must observe the config-driven disable: %v", detail)
	}
}
