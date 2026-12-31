package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"emby-lite/internal/model"
)

// TestR4APIKeyNoUserIdPlaybackInfoDoesNotRegressTo401 covers R4-P0-01: a
// valid, authenticated server API key with no explicit UserId scope must
// keep its own authorization and succeed, not 401. It must also still
// resolve an explicit delegated UserId correctly and reject an unknown one
// with 404 rather than falling back to the global/API-key principal.
func TestR4APIKeyNoUserIdPlaybackInfoDoesNotRegressTo401(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username": "admin", "password": "SecretPass123!", "server_name": "R4 PlaybackInfo",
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
	adminTok := login.AccessToken
	if adminTok == "" {
		t.Fatalf("admin login failed: %s", rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/users", adminTok, map[string]any{
		"username": "r4bob", "password": "{{SECRET_r4bobpw01}}", "is_admin": false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create r4bob failed: %d %s", rec.Code, rec.Body.String())
	}
	var bob struct{ Id string }
	_ = json.Unmarshal(rec.Body.Bytes(), &bob)
	if bob.Id == "" {
		t.Fatalf("create r4bob missing id: %s", rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/keys", adminTok, map[string]any{"name": "r4-key"})
	var keyBody struct{ Key string }
	_ = json.Unmarshal(rec.Body.Bytes(), &keyBody)
	apiKey := keyBody.Key
	if apiKey == "" {
		t.Fatalf("create api key failed: %s", rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", adminTok, map[string]any{
		"name": "R4 Movies", "kind": "movies", "paths": []string{tmp + "/r4movies"},
	})
	var lib struct{ Id string }
	_ = json.Unmarshal(rec.Body.Bytes(), &lib)
	if lib.Id == "" {
		t.Fatalf("create library failed: %s", rec.Body.String())
	}
	if err := srv.DB.Gorm.Create(&model.Item{ID: "r4-pb-movie", LibraryID: lib.Id, ParentID: lib.Id, Type: "Movie", Name: "R4 Movie", RuntimeTicks: 3600 * 1e7}).Error; err != nil {
		t.Fatal(err)
	}
	if err := srv.DB.Gorm.Create(&model.MediaSource{ID: "r4-pb-src", ItemID: "r4-pb-movie", SourceType: "local", Path: "/media/r4.mkv", Container: "mkv"}).Error; err != nil {
		t.Fatal(err)
	}

	// A valid server API key with no explicit UserId scope must keep its own
	// authorization and return 200, not fall into the 401 "user token
	// required" that only belongs to an unresolved explicit per-user scope.
	rec = doJSON(t, h, http.MethodGet, "/emby/Items/r4-pb-movie/PlaybackInfo?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "r4-pb-src") {
		t.Fatalf("api-key no-UserId GET PlaybackInfo status=%d body=%s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Items/r4-pb-movie/PlaybackInfo?api_key="+apiKey, "", map[string]any{})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "r4-pb-src") {
		t.Fatalf("api-key no-UserId POST PlaybackInfo status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Explicit delegated scope to a known user still resolves and works.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+bob.Id+"/Items/r4-pb-movie/PlaybackInfo?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key explicit known-user scope PlaybackInfo status=%d body=%s", rec.Code, rec.Body.String())
	}

	// Unknown explicit UserId must 404, never fall back to the global/API-key principal.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/does-not-exist/Items/r4-pb-movie/PlaybackInfo?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("api-key unknown explicit UserId PlaybackInfo expected 404, got %d body=%s", rec.Code, rec.Body.String())
	}
}
