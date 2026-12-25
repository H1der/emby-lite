package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"emby-lite/internal/model"
	"emby-lite/internal/scheduler"
)

func TestMetaTubeAdminAPIAndPluginLifecycle(t *testing.T) {
	var mu sync.Mutex
	var authHeaders []string
	mtServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		authHeaders = append(authHeaders, r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case r.URL.Path == "/v1/providers":
			_, _ = w.Write([]byte(`[{"id":"javdb","name":"JavDB","type":"movie"}]`))
		case r.URL.Path == "/v1/actors/javdb/actor-1":
			_, _ = w.Write([]byte(`{"provider":"javdb","id":"actor-1","name":"Test Actor","overview":"Actor bio","birth_date":"1990-01-02","production_locations":["Japan"]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mtServer.Close()

	// Second server used to verify testing unsaved server_url + token.
	var tempAuth string
	tempServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tempAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/healthz":
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/v1/providers":
			_, _ = w.Write([]byte(`[{"id":"temp","name":"Temp","type":"movie"}]`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer tempServer.Close()

	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	// Config read works while the plugin is disabled.
	rec := doJSON(t, h, http.MethodGet, "/api/admin/metatube/config", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get config: %d %s", rec.Code, rec.Body.String())
	}
	cfg := decodeObject(t, rec.Body.Bytes())
	if enabled, _ := cfg["enabled"].(bool); enabled {
		t.Fatalf("expected metatube disabled by default: %v", cfg)
	}

	// Save config with secret token and schedule while disabled.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/metatube/config", token, map[string]any{
		"enabled":                      false,
		"server_url":                   mtServer.URL,
		"token":                        "secret-token",
		"timeout":                      10,
		"enable_substitutions":         true,
		"enable_organize_metadata":     true,
		"organize_metadata_interval_h": 24,
		"organize_metadata_schedule":   "1h",
		"enable_actor_enrichment":      true,
		"enable_real_actor_names":      false,
		"write_nfo":                    false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put config: %d %s", rec.Code, rec.Body.String())
	}
	saved := decodeObject(t, rec.Body.Bytes())
	masked, _ := saved["token"].(string)
	if masked == "" || masked == "secret-token" {
		t.Fatalf("token must be masked in public config: %v", saved)
	}
	if enabled, _ := saved["enabled"].(bool); enabled {
		t.Fatalf("enabled should stay false: %v", saved)
	}
	if got := srv.MetaTube.Config().Token; got != "secret-token" {
		t.Fatalf("stored token = %q", got)
	}
	if info, ok := srv.Scheduler.GetTask(scheduler.OrganizeMetadataTaskID); !ok || len(info.Triggers) != 1 {
		t.Fatalf("organize schedule not synced to scheduler: ok=%v info=%+v", ok, info)
	}

	// Saving the masked placeholder must preserve the stored secret.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/metatube/config", token, map[string]any{
		"enabled":    false,
		"server_url": mtServer.URL,
		"token":      masked,
		"timeout":    10,
		"write_nfo":  false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("put config with masked token: %d %s", rec.Code, rec.Body.String())
	}
	if got := srv.MetaTube.Config().Token; got != "secret-token" {
		t.Fatalf("masked placeholder overwrote stored token: %q", got)
	}

	// Connection test with empty token falls back to stored token.
	mu.Lock()
	authHeaders = nil
	mu.Unlock()
	rec = doJSON(t, h, http.MethodPost, "/api/admin/metatube/test", token, map[string]any{
		"server_url": mtServer.URL,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("test connection: %d %s", rec.Code, rec.Body.String())
	}
	testBody := decodeObject(t, rec.Body.Bytes())
	if ok, _ := testBody["ok"].(bool); !ok {
		t.Fatalf("expected ok test response: %v", testBody)
	}
	if providers, _ := testBody["providers"].([]any); len(providers) != 1 {
		t.Fatalf("expected one provider: %v", testBody)
	}
	mu.Lock()
	gotAuth := strings.Join(authHeaders, ",")
	mu.Unlock()
	if !strings.Contains(gotAuth, "Bearer secret-token") {
		t.Fatalf("connection test did not use stored token fallback: %q", gotAuth)
	}

	// Connection test with clear_token=true must not fall back to the stored token.
	mu.Lock()
	authHeaders = nil
	mu.Unlock()
	rec = doJSON(t, h, http.MethodPost, "/api/admin/metatube/test", token, map[string]any{
		"server_url":  mtServer.URL,
		"clear_token": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("test connection with clear_token: %d %s", rec.Code, rec.Body.String())
	}
	mu.Lock()
	clearAuth := append([]string(nil), authHeaders...)
	mu.Unlock()
	if len(clearAuth) == 0 {
		t.Fatalf("clear_token connection test recorded no requests")
	}
	for _, got := range clearAuth {
		if strings.TrimSpace(got) != "" {
			t.Fatalf("clear_token connection test must not send Authorization: %q", got)
		}
	}
	// Connection test with unsaved server_url and token.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/metatube/test", token, map[string]any{
		"server_url": tempServer.URL,
		"token":      "temp-token",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("test unsaved connection: %d %s", rec.Code, rec.Body.String())
	}
	if tempAuth != "Bearer temp-token" {
		t.Fatalf("unsaved token not used: %q", tempAuth)
	}

	// Providers list uses saved server.
	rec = doJSON(t, h, http.MethodGet, "/api/admin/metatube/providers", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list providers: %d %s", rec.Code, rec.Body.String())
	}
	providersBody := decodeObject(t, rec.Body.Bytes())
	if providers, _ := providersBody["providers"].([]any); len(providers) != 1 {
		t.Fatalf("expected one provider from saved server: %v", providersBody)
	}

	// Action endpoints are rejected while disabled.
	for _, path := range []string{
		"/api/admin/metatube/organize",
		"/api/admin/metatube/actors/refresh",
		"/api/admin/metatube/actors/person-1/refresh",
	} {
		rec = doJSON(t, h, http.MethodPost, path, token, map[string]any{})
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s while disabled: %d %s", path, rec.Code, rec.Body.String())
		}
		errBody := decodeObject(t, rec.Body.Bytes())
		if errBody["reason"] != "plugin_disabled" || errBody["plugin_id"] != "metatube" {
			t.Fatalf("%s disabled body: %v", path, errBody)
		}
	}

	// Enable the plugin through the config API.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/metatube/config", token, map[string]any{
		"enabled":    true,
		"server_url": mtServer.URL,
		"token":      "secret-token",
		"timeout":    10,
		"write_nfo":  false,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("enable config: %d %s", rec.Code, rec.Body.String())
	}
	if !srv.MetaTube.Enabled() {
		t.Fatalf("service not enabled after config save")
	}
	rec = doJSON(t, h, http.MethodGet, "/api/admin/plugins", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list plugins: %d", rec.Code)
	}
	plugins := decodeObject(t, rec.Body.Bytes())
	items, _ := plugins["plugins"].([]any)
	found := false
	for _, raw := range items {
		item, _ := raw.(map[string]any)
		if item["id"] == "metatube" {
			found = true
			if enabled, _ := item["enabled"].(bool); !enabled {
				t.Fatalf("plugin list shows metatube disabled: %v", item)
			}
		}
	}
	if !found {
		t.Fatalf("metatube plugin missing from list: %v", plugins)
	}

	// Enqueue organize task.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/metatube/organize", token, map[string]any{
		"library_id": "lib-1",
		"write_nfo":  false,
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("enqueue organize: %d %s", rec.Code, rec.Body.String())
	}
	orgBody := decodeObject(t, rec.Body.Bytes())
	if id, _ := orgBody["task_id"].(string); id == "" {
		t.Fatalf("missing task_id: %v", orgBody)
	}
	if taskMap, _ := orgBody["task"].(map[string]any); taskMap["type"] != "metatube_organize" {
		t.Fatalf("unexpected organize task: %v", orgBody)
	}

	// Enqueue batch missing actor refresh.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/metatube/actors/refresh", token, map[string]any{
		"item_id": "item-1",
	})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("enqueue actors refresh: %d %s", rec.Code, rec.Body.String())
	}
	actorTask := decodeObject(t, rec.Body.Bytes())
	if taskMap, _ := actorTask["task"].(map[string]any); taskMap["type"] != "metatube_fill_missing_actors" {
		t.Fatalf("unexpected actor task: %v", actorTask)
	}

	// Seed a person and force refresh it from the fake server.
	person := model.Person{
		ID:              "person-1",
		Name:            "Test Actor",
		ProviderIDsJSON: `{"MetaTube":"javdb:actor-1"}`,
	}
	if err := srv.DB.Gorm.Create(&person).Error; err != nil {
		t.Fatalf("create person: %v", err)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/admin/metatube/actors/person-1/refresh", token, map[string]any{
		"force": true,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh actor: %d %s", rec.Code, rec.Body.String())
	}
	refreshBody := decodeObject(t, rec.Body.Bytes())
	if ok, _ := refreshBody["ok"].(bool); !ok {
		t.Fatalf("refresh actor body: %v", refreshBody)
	}
	if refreshed, _ := refreshBody["refreshed"].(bool); !refreshed {
		t.Fatalf("expected refreshed=true: %v", refreshBody)
	}
	var updated model.Person
	if err := srv.DB.Gorm.Where("id = ?", "person-1").First(&updated).Error; err != nil {
		t.Fatalf("load person: %v", err)
	}
	if updated.Overview != "Actor bio" || updated.PremiereDate != "1990-01-02" {
		b, _ := json.Marshal(updated)
		t.Fatalf("person not refreshed: %s", b)
	}
	if updated.MetadataSource != "metatube" {
		t.Fatalf("metadata_source = %q", updated.MetadataSource)
	}

	// Unknown person returns 404.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/metatube/actors/does-not-exist/refresh", token, map[string]any{})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown person refresh: %d %s", rec.Code, rec.Body.String())
	}
}
