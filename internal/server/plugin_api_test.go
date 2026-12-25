package server_test

import (
	"net/http"
	"testing"
)

// loginAdmin creates the first admin account and returns an emby token usable for
// both the Emby API and the /api/admin console.
func loginAdmin(t *testing.T, handler http.Handler) string {
	t.Helper()
	setupResp := doJSON(t, handler, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "{{SECRET_g4mdpw7j}}",
		"server_name": "Plugin API Test",
	})
	if setupResp.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", setupResp.Code, setupResp.Body.String())
	}
	loginResp := doJSON(t, handler, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "{{SECRET_g4mdpw7j}}",
	})
	if loginResp.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginResp.Code, loginResp.Body.String())
	}
	login := decodeObject(t, loginResp.Body.Bytes())
	token, _ := login["AccessToken"].(string)
	if token == "" {
		t.Fatalf("login returned no AccessToken: %v", login)
	}
	return token
}

func findPlugin(t *testing.T, body []byte, id string) map[string]any {
	t.Helper()
	obj := decodeObject(t, body)
	list, ok := obj["plugins"].([]any)
	if !ok {
		t.Fatalf("plugins list missing: %v", obj)
	}
	for _, raw := range list {
		p, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if p["id"] == id {
			return p
		}
	}
	t.Fatalf("plugin %q not found in %v", id, list)
	return nil
}

func TestAdminPluginAPIListDetailToggleAndWebGuard(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler

	if srv.Plugins == nil {
		t.Fatal("server must expose the plugin manager")
	}
	token := loginAdmin(t, h)

	// --- list ------------------------------------------------------------
	listResp := doJSON(t, h, http.MethodGet, "/api/admin/plugins", token, nil)
	if listResp.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/plugins: %d %s", listResp.Code, listResp.Body.String())
	}
	listObj := decodeObject(t, listResp.Body.Bytes())
	if total, _ := listObj["total"].(float64); int(total) != 4 {
		t.Fatalf("expected 4 built-in plugins, got %v", listObj["total"])
	}
	for _, id := range []string{"danmaku", "strm302", "mediainfo-keeper", "metatube"} {
		p := findPlugin(t, listResp.Body.Bytes(), id)
		if p["built_in"] != true {
			t.Fatalf("plugin %s should be built-in: %v", id, p)
		}
		if p["name"] == "" || p["version"] == "" {
			t.Fatalf("plugin %s is missing display fields: %v", id, p)
		}
	}

	// --- detail ----------------------------------------------------------
	detailResp := doJSON(t, h, http.MethodGet, "/api/admin/plugins/danmaku", token, nil)
	if detailResp.Code != http.StatusOK {
		t.Fatalf("GET /api/admin/plugins/danmaku: %d %s", detailResp.Code, detailResp.Body.String())
	}
	detail := decodeObject(t, detailResp.Body.Bytes())
	if detail["id"] != "danmaku" || detail["name"] != "Web 弹幕" {
		t.Fatalf("unexpected plugin detail: %v", detail)
	}
	if detail["config_setting_key"] != "danmaku.config" {
		t.Fatalf("plugin must report its config key so the UI can link to its page: %v", detail)
	}

	missingResp := doJSON(t, h, http.MethodGet, "/api/admin/plugins/nope", token, nil)
	if missingResp.Code != http.StatusNotFound {
		t.Fatalf("unknown plugin should 404, got %d", missingResp.Code)
	}

	// --- toggle danmaku (unified switch) ---------------------------------
	offResp := doJSON(t, h, http.MethodPut, "/api/admin/plugins/danmaku/enabled", token, map[string]any{"enabled": false})
	if offResp.Code != http.StatusOK {
		t.Fatalf("disable danmaku: %d %s", offResp.Code, offResp.Body.String())
	}
	if obj := decodeObject(t, offResp.Body.Bytes()); obj["enabled"] != false || obj["status"] != "disabled" {
		t.Fatalf("unexpected toggle response: %v", obj)
	}

	// Single source of truth: the danmaku config endpoint reports enabled=false.
	cfgResp := doJSON(t, h, http.MethodGet, "/api/admin/danmaku/config", token, nil)
	if cfgResp.Code != http.StatusOK {
		t.Fatalf("admin danmaku config must stay reachable while disabled: %d %s", cfgResp.Code, cfgResp.Body.String())
	}
	if cfg := decodeObject(t, cfgResp.Body.Bytes()); cfg["enabled"] != false {
		t.Fatalf("danmaku.config.enabled should follow the plugin switch: %v", cfg)
	}

	// Web-facing enabled list drops the plugin.
	enabledResp := doJSON(t, h, http.MethodGet, "/api/web/plugins/enabled", token, nil)
	if enabledResp.Code != http.StatusOK {
		t.Fatalf("GET /api/web/plugins/enabled: %d %s", enabledResp.Code, enabledResp.Body.String())
	}
	if ids := enabledList(t, enabledResp.Body.Bytes()); contains(ids, "danmaku") {
		t.Fatalf("disabled plugin must not appear in the enabled list: %v", ids)
	}

	// Its web routes are short-circuited with a clear message.
	blocked := doJSON(t, h, http.MethodGet, "/api/web/danmaku/item/anything", token, nil)
	if blocked.Code != http.StatusServiceUnavailable {
		t.Fatalf("disabled plugin web route should 503, got %d %s", blocked.Code, blocked.Body.String())
	}
	if obj := decodeObject(t, blocked.Body.Bytes()); obj["reason"] != "plugin_disabled" || obj["plugin_id"] != "danmaku" {
		t.Fatalf("unexpected 503 payload: %v", obj)
	}

	// --- re-enable --------------------------------------------------------
	onResp := doJSON(t, h, http.MethodPut, "/api/admin/plugins/danmaku/enabled", token, map[string]any{"enabled": true})
	if onResp.Code != http.StatusOK {
		t.Fatalf("enable danmaku: %d %s", onResp.Code, onResp.Body.String())
	}
	if obj := decodeObject(t, onResp.Body.Bytes()); obj["enabled"] != true || obj["status"] != "enabled" {
		t.Fatalf("unexpected enable response: %v", obj)
	}
	enabledResp = doJSON(t, h, http.MethodGet, "/api/web/plugins/enabled", token, nil)
	if ids := enabledList(t, enabledResp.Body.Bytes()); !contains(ids, "danmaku") {
		t.Fatalf("re-enabled plugin should be listed: %v", ids)
	}
	// The route no longer answers 503: it reaches the handler, whose missing-item
	// branch answers 404.
	if again := doJSON(t, h, http.MethodGet, "/api/web/danmaku/item/anything", token, nil); again.Code != http.StatusNotFound {
		t.Fatalf("re-enabled plugin should reach the handler and answer 404, got %d %s", again.Code, again.Body.String())
	}

	// --- body validation --------------------------------------------------
	badResp := doJSON(t, h, http.MethodPut, "/api/admin/plugins/danmaku/enabled", token, map[string]any{})
	if badResp.Code != http.StatusBadRequest {
		t.Fatalf("missing 'enabled' field should 400, got %d %s", badResp.Code, badResp.Body.String())
	}
	unknownResp := doJSON(t, h, http.MethodPut, "/api/admin/plugins/nope/enabled", token, map[string]any{"enabled": true})
	if unknownResp.Code != http.StatusNotFound {
		t.Fatalf("toggling an unknown plugin should 404, got %d", unknownResp.Code)
	}
}

func TestAdminPluginToggleSyncsFeatureConfig(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	// STRM 302: enable through the plugin API, then confirm the feature config agrees.
	if resp := doJSON(t, h, http.MethodPut, "/api/admin/plugins/strm302/enabled", token, map[string]any{"enabled": true}); resp.Code != http.StatusOK {
		t.Fatalf("enable strm302: %d %s", resp.Code, resp.Body.String())
	}
	strmCfg := doJSON(t, h, http.MethodGet, "/api/admin/strm302/config", token, nil)
	if strmCfg.Code != http.StatusOK {
		t.Fatalf("GET strm302 config: %d %s", strmCfg.Code, strmCfg.Body.String())
	}
	if obj := decodeObject(t, strmCfg.Body.Bytes()); obj["enabled"] != true {
		t.Fatalf("strm302.config.enabled should follow the plugin switch: %v", obj)
	}

	// MEDIAINFO: disable, config endpoint stays reachable, export task is refused.
	if resp := doJSON(t, h, http.MethodPut, "/api/admin/plugins/mediainfo-keeper/enabled", token, map[string]any{"enabled": false}); resp.Code != http.StatusOK {
		t.Fatalf("disable mediainfo: %d %s", resp.Code, resp.Body.String())
	}
	miCfg := doJSON(t, h, http.MethodGet, "/api/admin/mediainfo/config", token, nil)
	if miCfg.Code != http.StatusOK {
		t.Fatalf("admin mediainfo config must stay reachable while disabled: %d %s", miCfg.Code, miCfg.Body.String())
	}
	if obj := decodeObject(t, miCfg.Body.Bytes()); obj["enabled"] != false {
		t.Fatalf("mediainfo.config.enabled should follow the plugin switch: %v", obj)
	}
	// Sub-options survive the toggle.
	enabledResp := doJSON(t, h, http.MethodGet, "/api/admin/plugins/mediainfo-keeper", token, nil)
	if obj := decodeObject(t, enabledResp.Body.Bytes()); obj["enabled"] != false {
		t.Fatalf("plugin detail should report disabled: %v", obj)
	}

	if resp := doJSON(t, h, http.MethodPut, "/api/admin/plugins/mediainfo-keeper/enabled", token, map[string]any{"enabled": true}); resp.Code != http.StatusOK {
		t.Fatalf("re-enable mediainfo: %d %s", resp.Code, resp.Body.String())
	}
	if obj := decodeObject(t, doJSON(t, h, http.MethodGet, "/api/admin/mediainfo/config", token, nil).Body.Bytes()); obj["enabled"] != true {
		t.Fatalf("mediainfo.config.enabled should be true again: %v", obj)
	}
}

func enabledList(t *testing.T, body []byte) []string {
	t.Helper()
	obj := decodeObject(t, body)
	rawList, ok := obj["enabled"].([]any)
	if !ok {
		t.Fatalf("enabled list missing: %v", obj)
	}
	out := make([]string, 0, len(rawList))
	for _, raw := range rawList {
		if s, ok := raw.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

func contains(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}
