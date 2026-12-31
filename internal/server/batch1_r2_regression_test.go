package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"emby-lite/internal/model"
)

func TestR2ScopedUserResolutionViewsLatestItemsErrors(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username": "admin", "password": "SecretPass123!", "server_name": "R2 Scope",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin", "Pw": "SecretPass123!",
	})
	var login struct {
		AccessToken string
		User        struct{ Id string }
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &login)
	adminTok, adminID := login.AccessToken, login.User.Id
	if adminTok == "" || adminID == "" {
		t.Fatalf("admin login failed: %s", rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/users", adminTok, map[string]any{
		"username": "alice", "password": "AlicePass123!", "is_admin": false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create alice failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "alice", "Pw": "AlicePass123!",
	})
	_ = json.Unmarshal(rec.Body.Bytes(), &login)
	aliceTok, aliceID := login.AccessToken, login.User.Id
	if aliceTok == "" || aliceID == "" {
		t.Fatalf("alice login failed: %s", rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/keys", adminTok, map[string]any{"name": "r2-key"})
	var keyBody struct{ Key string }
	_ = json.Unmarshal(rec.Body.Bytes(), &keyBody)
	apiKey := keyBody.Key
	if apiKey == "" {
		t.Fatalf("create api key failed: %s", rec.Body.String())
	}

	// Two libraries: visible and hidden (hidden excluded from alice's Views).
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", adminTok, map[string]any{
		"name": "Movies", "kind": "movies", "paths": []string{tmp + "/movies"},
	})
	var pubLib struct{ Id string }
	_ = json.Unmarshal(rec.Body.Bytes(), &pubLib)
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", adminTok, map[string]any{
		"name": "Hidden", "kind": "movies", "hidden": true, "paths": []string{tmp + "/hidden"},
	})
	var hidLib struct{ Id string }
	_ = json.Unmarshal(rec.Body.Bytes(), &hidLib)
	if pubLib.Id == "" || hidLib.Id == "" {
		t.Fatalf("create libraries failed")
	}
	// Give alice explicit access only to the public library.
	if err := srv.DB.Gorm.Create(&model.UserLibrary{UserID: aliceID, LibraryID: pubLib.Id}).Error; err != nil {
		t.Fatal(err)
	}
	if err := srv.DB.Gorm.Exec(`
INSERT INTO items (id, library_id, type, name, sort_name, runtime_ticks, dir_path, scan_key, added_at, created_at, updated_at)
VALUES (?, ?, 'Movie', 'Visible Movie', 'visible movie', 72000000000, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		"r2-vis-movie", pubLib.Id, tmp+"/movies/Visible", "seed-r2-vis").Error; err != nil {
		t.Fatal(err)
	}
	if err := srv.DB.Gorm.Exec(`
INSERT INTO items (id, library_id, type, name, sort_name, runtime_ticks, dir_path, scan_key, added_at, created_at, updated_at)
VALUES (?, ?, 'Movie', 'Hidden Movie', 'hidden movie', 72000000000, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`,
		"r2-hid-movie", hidLib.Id, tmp+"/hidden/Hidden", "seed-r2-hid").Error; err != nil {
		t.Fatal(err)
	}

	// API key scoped to alice: Views must only include alice's visible library.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Views?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key alice views status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), hidLib.Id) {
		t.Fatalf("scoped Views leaked hidden library: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), pubLib.Id) {
		t.Fatalf("scoped Views missing visible library: %s", rec.Body.String())
	}

	// Admin delegated to alice via API key: Latest must be scoped to alice (no hidden movie).
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Items/Latest?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scoped latest status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "r2-hid-movie") {
		t.Fatalf("scoped Latest leaked hidden movie: %s", rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "r2-vis-movie") {
		t.Fatalf("scoped Latest missing visible movie: %s", rec.Body.String())
	}

	// Admin token delegated to alice: /Users/alice/Items must only return visible items.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Items?Recursive=true", adminTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin->alice items status=%d body=%s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "r2-hid-movie") {
		t.Fatalf("admin delegated GetItems leaked hidden movie: %s", rec.Body.String())
	}

	// Unknown userId via API key must be 404, not a silent global fallback.
	for _, path := range []string{
		"/emby/Users/does-not-exist/Views?api_key=" + apiKey,
		"/emby/Users/does-not-exist/Items/Latest?api_key=" + apiKey,
		"/emby/Users/does-not-exist/Items?Recursive=true&api_key=" + apiKey,
	} {
		rec = doJSON(t, h, http.MethodGet, path, "", nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s expected 404, got %d body=%s", path, rec.Code, rec.Body.String())
		}
	}

	// Non-admin token targeting another user must remain 403.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Views", aliceTok, nil)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("alice->admin views expected 403, got %d body=%s", rec.Code, rec.Body.String())
	}
	_ = httptest.NewRecorder
}

func TestR2AdminUserSavePreservesDataRevision(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username": "admin", "password": "SecretPass123!", "server_name": "R2 Rev",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin", "Pw": "SecretPass123!",
	})
	var login struct {
		AccessToken string
		User        struct{ Id string }
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &login)
	adminTok, adminID := login.AccessToken, login.User.Id

	rec = doJSON(t, h, http.MethodPost, "/api/admin/users", adminTok, map[string]any{
		"username": "bob", "password": "{{SECRET_bob12345}}", "is_admin": false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create bob failed: %d %s", rec.Code, rec.Body.String())
	}
	var bob struct{ Id string }
	_ = json.Unmarshal(rec.Body.Bytes(), &bob)
	if err := srv.DB.Gorm.Exec(`UPDATE users SET data_revision = ? WHERE id = ?`, "rev-keep-123", bob.Id).Error; err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodPut, "/api/admin/users/"+bob.Id, adminTok, map[string]any{"display_name": "Bob Updated"})
	if rec.Code != http.StatusOK {
		t.Fatalf("update bob failed: %d %s", rec.Code, rec.Body.String())
	}
	var u model.User
	if err := srv.DB.Gorm.Where("id = ?", bob.Id).First(&u).Error; err != nil {
		t.Fatal(err)
	}
	if u.DataRevision != "rev-keep-123" {
		t.Fatalf("user save clobbered data_revision: %q", u.DataRevision)
	}
	_ = adminID
}
