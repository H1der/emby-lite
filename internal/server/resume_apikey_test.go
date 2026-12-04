package server_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// decodeObject unmarshals a JSON object body, failing the test on malformed JSON.
func decodeResumeObject(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("parse object: %v body=%s", err, string(body))
	}
	return out
}

// TestResumeWorksForAPIKeyPrincipals guards per-user rails against the API-key
// principal having no user attached.
//
// MoviePilot (and similar integrations) authenticate with an API key only and
// then read Continue Watching from /Users/{userId}/Items/Resume. Those endpoints
// are scoped by an explicit userId, but the principal itself carries no user, so
// an early "no user" return made the rail permanently empty even though the
// scoped user had real playback progress. The same shape applies to Next Up and
// the per-section aliases, so all of them are checked for parity with a
// user-token caller.
func TestResumeWorksForAPIKeyPrincipals(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Resume",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}

	// Login to obtain a user token, then mint an API key for the API-key path.
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	login := decodeResumeObject(t, rec.Body.Bytes())
	token, _ := login["AccessToken"].(string)
	loginUser, _ := login["User"].(map[string]any)
	userID, _ := loginUser["Id"].(string)
	if token == "" || userID == "" {
		t.Fatalf("login missing token/user: %s", rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/keys", token, map[string]any{"name": "resume-test"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create api key failed: %d %s", rec.Code, rec.Body.String())
	}
	keyBody := decodeResumeObject(t, rec.Body.Bytes())
	apiKey, _ := keyBody["key"].(string)
	if apiKey == "" {
		t.Fatalf("api key missing from %s", rec.Body.String())
	}

	// A library plus a movie with real playback progress.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", token, map[string]any{
		"name":  "Movies",
		"kind":  "movies",
		"paths": []string{tmp + "/movies"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create library failed: %d %s", rec.Code, rec.Body.String())
	}
	lib := decodeResumeObject(t, rec.Body.Bytes())
	libID, _ := lib["id"].(string)

	// Seed a resumable item directly: scanning needs real media files, and this
	// test targets the auth/scope path rather than the scanner.
	const movieID = "movie-resume-1"
	seed := `
INSERT INTO items (id, library_id, type, name, sort_name, runtime_ticks, dir_path, scan_key, added_at, created_at, updated_at)
VALUES (?, ?, 'Movie', 'Resume Movie', 'resume movie', 7200000000, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`
	if err := srv.DB.Gorm.Exec(seed, movieID, libID, tmp+"/movies/Resume Movie (2021)", "seed-movie").Error; err != nil {
		t.Fatalf("seed item: %v", err)
	}
	// 20% of 720s runtime: inside the default 5%-90% resume window.
	const positionTicks = 1440000000
	seedUD := `
INSERT INTO user_data (user_id, item_id, played, position_ticks, play_count, is_favorite, hide_from_resume, last_played_at, updated_at)
VALUES (?, ?, 0, ?, 1, 0, 0, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`
	if err := srv.DB.Gorm.Exec(seedUD, userID, movieID, positionTicks).Error; err != nil {
		t.Fatalf("seed user_data: %v", err)
	}

	resumePath := "/emby/Users/" + userID + "/Items/Resume"

	// User token must see the seeded item.
	rec = doJSON(t, h, http.MethodGet, resumePath+"?Limit=100", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("token resume status=%d body=%s", rec.Code, rec.Body.String())
	}
	tokenTotal := decodeResumeObject(t, rec.Body.Bytes())["TotalRecordCount"]
	if tokenTotal != float64(1) {
		t.Fatalf("token resume TotalRecordCount=%v, want 1 body=%s", tokenTotal, rec.Body.String())
	}

	// The regression: an API-key principal scoped by :userId must return the same
	// result instead of short-circuiting to an empty list.
	rec = doJSON(t, h, http.MethodGet, resumePath+"?Limit=100&api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key resume status=%d body=%s", rec.Code, rec.Body.String())
	}
	keyBody2 := decodeResumeObject(t, rec.Body.Bytes())
	if got := keyBody2["TotalRecordCount"]; got != tokenTotal {
		t.Fatalf("api-key resume TotalRecordCount=%v, want %v (token parity) body=%s",
			got, tokenTotal, rec.Body.String())
	}
	items, _ := keyBody2["Items"].([]any)
	if len(items) != 1 {
		t.Fatalf("api-key resume Items=%d, want 1 body=%s", len(items), rec.Body.String())
	}
	first, _ := items[0].(map[string]any)
	if got, _ := first["Id"].(string); got != movieID {
		t.Fatalf("api-key resume Id=%q, want %q", got, movieID)
	}

	// The per-section alias delegates to the same handler and must match too.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+userID+"/Sections/resume/Items?Limit=100&api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key section resume status=%d body=%s", rec.Code, rec.Body.String())
	}
	if got := decodeResumeObject(t, rec.Body.Bytes())["TotalRecordCount"]; got != tokenTotal {
		t.Fatalf("api-key section resume TotalRecordCount=%v, want %v body=%s", got, tokenTotal, rec.Body.String())
	}
}
