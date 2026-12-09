package server_test

import (
	"net/http"
	"testing"
)

// TestUserDataWriteAndReadForAPIKeyAndAdmin verifies the full MoviePilot
// watchsync workflow against EmbyLite:
//   - API key callers can read scoped UserData via /Users/:userId/Items/:itemId
//     and /Users/:userId/Items
//   - API key callers can update playback progress (including LastPlayedDate),
//     PlayedItems, FavoriteItems, and HideFromResume for any existing user
//   - Admin user tokens can update another user's UserData
//   - Non-admin user tokens remain strictly forbidden from modifying another
//     user's UserData (403)
func TestUserDataWriteAndReadForAPIKeyAndAdmin(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	// 1. Setup initial admin user.
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite WatchSync",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}

	// Login as admin.
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin login failed: %d %s", rec.Code, rec.Body.String())
	}
	adminLogin := decodeResumeObject(t, rec.Body.Bytes())
	adminToken, _ := adminLogin["AccessToken"].(string)
	adminUser, _ := adminLogin["User"].(map[string]any)
	adminID, _ := adminUser["Id"].(string)

	// 2. Create a second non-admin user (sync target).
	rec = doJSON(t, h, http.MethodPost, "/api/admin/users", adminToken, map[string]any{
		"username": "alice",
		"password": "AlicePass123!",
		"is_admin": false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user alice failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "alice",
		"Pw":       "AlicePass123!",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice login failed: %d %s", rec.Code, rec.Body.String())
	}
	aliceLogin := decodeResumeObject(t, rec.Body.Bytes())
	aliceToken, _ := aliceLogin["AccessToken"].(string)
	aliceUser, _ := aliceLogin["User"].(map[string]any)
	aliceID, _ := aliceUser["Id"].(string)

	// 3. Mint an API key (how MoviePilot / watchsync authenticates).
	rec = doJSON(t, h, http.MethodPost, "/api/admin/keys", adminToken, map[string]any{"name": "watchsync"})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create api key failed: %d %s", rec.Code, rec.Body.String())
	}
	apiKey, _ := decodeResumeObject(t, rec.Body.Bytes())["key"].(string)
	if apiKey == "" {
		t.Fatalf("empty api key")
	}

	// 4. Create a library and seed a movie.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", adminToken, map[string]any{
		"name":  "Movies",
		"kind":  "movies",
		"paths": []string{tmp + "/movies"},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create library failed: %d %s", rec.Code, rec.Body.String())
	}
	libID, _ := decodeResumeObject(t, rec.Body.Bytes())["id"].(string)

	const movieID = "movie-sync-1"
	seed := `
INSERT INTO items (id, library_id, type, name, sort_name, runtime_ticks, dir_path, scan_key, added_at, created_at, updated_at)
VALUES (?, ?, 'Movie', 'Sync Test Movie', 'sync test movie', 72000000000, ?, ?, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)`
	if err := srv.DB.Gorm.Exec(seed, movieID, libID, tmp+"/movies/Sync Test Movie (2024)", "seed-sync-movie").Error; err != nil {
		t.Fatalf("seed item: %v", err)
	}

	// 5. API key: mark favorite for alice via FavoriteItems.
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/"+aliceID+"/FavoriteItems/"+movieID+"?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key favorite failed: %d %s", rec.Code, rec.Body.String())
	}
	if fav, _ := decodeResumeObject(t, rec.Body.Bytes())["IsFavorite"].(bool); !fav {
		t.Fatalf("expected IsFavorite=true, got %s", rec.Body.String())
	}

	// 6. API key: hide from resume, then sync progress via POST .../UserData (watchsync payload).
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/"+aliceID+"/Items/"+movieID+"/HideFromResume?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key hidefromresume failed: %d %s", rec.Code, rec.Body.String())
	}

	const wantPos int64 = 18000000000 // 30m of 120m (25%, within resume window)
	const wantLastPlayed = "2026-12-09T15:30:00.123456Z"
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/"+aliceID+"/Items/"+movieID+"/UserData?api_key="+apiKey, "", map[string]any{
		"PlaybackPositionTicks": wantPos,
		"LastPlayedDate":        wantLastPlayed,
		"IsFavorite":            true,
		"Played":                false,
		"PlayCount":             1,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key UpdateUserData failed: %d %s", rec.Code, rec.Body.String())
	}
	udResp := decodeResumeObject(t, rec.Body.Bytes())
	if gotPos, _ := udResp["PlaybackPositionTicks"].(float64); int64(gotPos) != wantPos {
		t.Fatalf("UpdateUserData PlaybackPositionTicks=%v, want %d body=%s", udResp["PlaybackPositionTicks"], wantPos, rec.Body.String())
	}
	if gotLP, _ := udResp["LastPlayedDate"].(string); gotLP == "" {
		t.Fatalf("expected LastPlayedDate persisted in response, got %s", rec.Body.String())
	}

	// 7. API key: watchsync's verification read via GET /Users/:userId/Items/:itemId must return alice's UserData.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Items/"+movieID+"?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key GetItemDetail failed: %d %s", rec.Code, rec.Body.String())
	}
	detail := decodeResumeObject(t, rec.Body.Bytes())
	detailUD, _ := detail["UserData"].(map[string]any)
	if gotPos, _ := detailUD["PlaybackPositionTicks"].(float64); int64(gotPos) != wantPos {
		t.Fatalf("GetItemDetail UserData.PlaybackPositionTicks=%v, want %d ud=%#v", detailUD["PlaybackPositionTicks"], wantPos, detailUD)
	}
	if fav, _ := detailUD["IsFavorite"].(bool); !fav {
		t.Fatalf("GetItemDetail UserData.IsFavorite=%v, want true", detailUD["IsFavorite"])
	}

	// Admin's own UserData must NOT have been touched by alice's update.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Items/"+movieID, adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GetItemDetail failed: %d %s", rec.Code, rec.Body.String())
	}
	adminDetailUD, _ := decodeResumeObject(t, rec.Body.Bytes())["UserData"].(map[string]any)
	if gotPos, _ := adminDetailUD["PlaybackPositionTicks"].(float64); gotPos != 0 {
		t.Fatalf("admin UserData should stay 0, got %v", gotPos)
	}

	// 8. API key: GET /Users/:userId/Items search must also carry scoped UserData.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Items?Recursive=true&SearchTerm=Sync&Fields=UserData&api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key GetItems failed: %d %s", rec.Code, rec.Body.String())
	}
	itemsList, _ := decodeResumeObject(t, rec.Body.Bytes())["Items"].([]any)
	if len(itemsList) != 1 {
		t.Fatalf("expected 1 search item, got %d body=%s", len(itemsList), rec.Body.String())
	}
	itemUD, _ := itemsList[0].(map[string]any)["UserData"].(map[string]any)
	if gotPos, _ := itemUD["PlaybackPositionTicks"].(float64); int64(gotPos) != wantPos {
		t.Fatalf("GetItems UserData.PlaybackPositionTicks=%v, want %d", itemUD["PlaybackPositionTicks"], wantPos)
	}

	// 9. Synced progress should clear HideFromResume and appear in alice's Resume rail.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Items/Resume?MediaTypes=Video", aliceToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("alice resume failed: %d %s", rec.Code, rec.Body.String())
	}
	if total, _ := decodeResumeObject(t, rec.Body.Bytes())["TotalRecordCount"].(float64); total != 1 {
		t.Fatalf("expected alice Resume TotalRecordCount=1 after progress sync, got %v body=%s", total, rec.Body.String())
	}

	// 10. API key: PlayedItems POST / DELETE and FavoriteItems DELETE.
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/"+aliceID+"/PlayedItems/"+movieID+"?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key set played failed: %d %s", rec.Code, rec.Body.String())
	}
	if played, _ := decodeResumeObject(t, rec.Body.Bytes())["Played"].(bool); !played {
		t.Fatalf("expected Played=true, got %s", rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodDelete, "/emby/Users/"+aliceID+"/PlayedItems/"+movieID+"?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key set unplayed failed: %d %s", rec.Code, rec.Body.String())
	}
	if played, _ := decodeResumeObject(t, rec.Body.Bytes())["Played"].(bool); played {
		t.Fatalf("expected Played=false, got %s", rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodDelete, "/emby/Users/"+aliceID+"/FavoriteItems/"+movieID+"?api_key="+apiKey, "", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("api-key unfavorite failed: %d %s", rec.Code, rec.Body.String())
	}
	if fav, _ := decodeResumeObject(t, rec.Body.Bytes())["IsFavorite"].(bool); fav {
		t.Fatalf("expected IsFavorite=false, got %s", rec.Body.String())
	}

	// 11. API key with unknown userId returns 404.
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/non-existent-user/Items/"+movieID+"/UserData?api_key="+apiKey, "", map[string]any{
		"PlaybackPositionTicks": 600000000,
	})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown userId, got %d %s", rec.Code, rec.Body.String())
	}

	// 12. Admin token can modify alice's UserData, and read alice's detail scoped to alice.
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/"+aliceID+"/Items/"+movieID+"/UserData", adminToken, map[string]any{
		"PlaybackPositionTicks": 9000000000,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("admin updating alice userdata failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Items/"+movieID, adminToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("admin GetItemDetail for alice failed: %d %s", rec.Code, rec.Body.String())
	}
	scopedUD, _ := decodeResumeObject(t, rec.Body.Bytes())["UserData"].(map[string]any)
	if gotPos, _ := scopedUD["PlaybackPositionTicks"].(float64); int64(gotPos) != 9000000000 {
		t.Fatalf("expected admin reading alice detail to see 9000000000, got %v", scopedUD["PlaybackPositionTicks"])
	}

	// 13. Non-admin user (alice) MUST be forbidden from modifying admin's data.
	for _, tc := range []struct {
		method string
		path   string
		body   any
	}{
		{http.MethodPost, "/emby/Users/" + adminID + "/Items/" + movieID + "/UserData", map[string]any{"PlaybackPositionTicks": 1000}},
		{http.MethodPost, "/emby/Users/" + adminID + "/PlayedItems/" + movieID, nil},
		{http.MethodPost, "/emby/Users/" + adminID + "/FavoriteItems/" + movieID, nil},
		{http.MethodPost, "/emby/Users/" + adminID + "/Items/" + movieID + "/HideFromResume", nil},
	} {
		rec = doJSON(t, h, tc.method, tc.path, aliceToken, tc.body)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("alice %s %s: expected 403, got %d %s", tc.method, tc.path, rec.Code, rec.Body.String())
		}
	}

	// Non-admin user (alice) can still modify her own data.
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/"+aliceID+"/Items/"+movieID+"/UserData", aliceToken, map[string]any{
		"PlaybackPositionTicks": 12000000000,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("alice updating own userdata failed: %d %s", rec.Code, rec.Body.String())
	}
}
