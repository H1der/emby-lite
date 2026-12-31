package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func r3Login(t *testing.T, h http.Handler, username, password string) (string, string) {
	t.Helper()
	rec := doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": username, "Pw": password,
	})
	var login struct {
		AccessToken string
		User        struct{ Id string }
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &login)
	if login.AccessToken == "" || login.User.Id == "" {
		t.Fatalf("login %s failed: %d %s", username, rec.Code, rec.Body.String())
	}
	return login.AccessToken, login.User.Id
}

func r3CreateLibrary(t *testing.T, h http.Handler, adminTok, tmp, name, kind string, hidden bool) string {
	t.Helper()
	rec := doJSON(t, h, http.MethodPost, "/api/admin/libraries", adminTok, map[string]any{
		"name": name, "kind": kind, "hidden": hidden, "paths": []string{tmp + "/" + strings.ToLower(name)},
	})
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("create library %s failed: %d %s", name, rec.Code, rec.Body.String())
	}
	var out struct{ Id string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Id == "" {
		t.Fatalf("create library %s missing id: %s", name, rec.Body.String())
	}
	return out.Id
}

func r3CreateUser(t *testing.T, h http.Handler, adminTok, username, password string, libIDs []string) string {
	t.Helper()
	rec := doJSON(t, h, http.MethodPost, "/api/admin/users", adminTok, map[string]any{
		"username": username, "password": password, "is_admin": false, "library_ids": libIDs,
	})
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Fatalf("create user %s failed: %d %s", username, rec.Code, rec.Body.String())
	}
	var out struct{ Id string }
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	if out.Id == "" {
		t.Fatalf("create user %s missing id: %s", username, rec.Body.String())
	}
	return out.Id
}

func TestR3MediaSourcesNoCrossCredentialCacheLeak(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username": "admin", "password": "SecretPass123!", "server_name": "R3 Cred",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	adminTok, _ := r3Login(t, h, "admin", "SecretPass123!")
	libID := r3CreateLibrary(t, h, adminTok, tmp, "R3Lib", "movies", false)
	aliceID := r3CreateUser(t, h, adminTok, "alice", "AlicePass123!", []string{libID})
	aliceTok, _ := r3Login(t, h, "alice", "AlicePass123!")

	now := time.Now().UTC()
	movies := []model.Item{
		{ID: "r3-cred-mov1", LibraryID: libID, Type: "Movie", Name: "Cred Movie 1", SortName: "cred movie 1", RuntimeTicks: 3600 * 1e7, ScanKey: "sk-r3-cred-1", RandomKey: "rk-r3-cred-1", AddedAt: now, CreatedAt: now, UpdatedAt: now},
		{ID: "r3-cred-mov2", LibraryID: libID, Type: "Movie", Name: "Cred Movie 2", SortName: "cred movie 2", RuntimeTicks: 3600 * 1e7, ScanKey: "sk-r3-cred-2", RandomKey: "rk-r3-cred-2", AddedAt: now.Add(-time.Minute), CreatedAt: now, UpdatedAt: now},
	}
	for i := range movies {
		if err := srv.DB.Gorm.Create(&movies[i]).Error; err != nil {
			t.Fatal(err)
		}
		if err := srv.DB.Gorm.Create(&model.MediaSource{ID: "src-" + movies[i].ID, ItemID: movies[i].ID, SourceType: "local", Path: "/media/" + movies[i].ID + ".mkv", Container: "mkv"}).Error; err != nil {
			t.Fatal(err)
		}
	}

	checkNoLeak := func(label, path, firstTok, secondTok string) {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, path, firstTok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s first status=%d body=%s", label, rec.Code, rec.Body.String())
		}
		body := rec.Body.String()
		if strings.Contains(body, secondTok) {
			t.Fatalf("%s first response leaked other principal token: %s", label, body)
		}
		if !strings.Contains(body, firstTok) {
			t.Fatalf("%s first response missing caller credential token: %s", label, body)
		}
		rec = doJSON(t, h, http.MethodGet, path, secondTok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s second status=%d body=%s", label, rec.Code, rec.Body.String())
		}
		body = rec.Body.String()
		if strings.Contains(body, firstTok) {
			t.Fatalf("%s second response leaked other principal token: %s", label, body)
		}
		if !strings.Contains(body, secondTok) {
			t.Fatalf("%s second response missing caller credential token: %s", label, body)
		}
	}
	// Bidirectional prewarm: admin delegating to alice vs alice herself.
	checkNoLeak("latest", "/emby/Users/"+aliceID+"/Items/Latest?Fields=MediaSources&Limit=10", adminTok, aliceTok)
	checkNoLeak("items", "/emby/Users/"+aliceID+"/Items?Recursive=true&Fields=MediaSources&Limit=10", adminTok, aliceTok)
	checkNoLeak("similar", "/emby/Users/"+aliceID+"/Items/r3-cred-mov1/Similar?Fields=MediaSources&Limit=10", adminTok, aliceTok)
	// Reverse order too.
	checkNoLeak("latest-rev", "/emby/Users/"+aliceID+"/Items/Latest?Fields=MediaSources&Limit=10", aliceTok, adminTok)
}

func TestR3ClearSingleMovieInvalidatesPrewarmedCache(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username": "admin", "password": "SecretPass123!", "server_name": "R3 Clear",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	adminTok, adminID := r3Login(t, h, "admin", "SecretPass123!")
	libID := r3CreateLibrary(t, h, adminTok, tmp, "R3ClearLib", "movies", false)
	now := time.Now().UTC()
	movie := model.Item{ID: "r3-clr-mov", LibraryID: libID, Type: "Movie", Name: "Clear Movie", SortName: "clear movie", RuntimeTicks: 3600 * 1e7, ScanKey: "sk-r3-clr", RandomKey: "rk-r3-clr", AddedAt: now, CreatedAt: now, UpdatedAt: now}
	if err := srv.DB.Gorm.Create(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if err := srv.DB.Gorm.Create(&model.MediaSource{ID: "src-r3-clr", ItemID: movie.ID, SourceType: "local", Path: "/media/clr.mkv", Container: "mkv", DurationSecs: 3600}).Error; err != nil {
		t.Fatal(err)
	}
	base := now.Add(-5 * time.Minute)
	if err := srv.DB.Gorm.Create(&model.UserData{UserID: adminID, ItemID: movie.ID, Played: false, PositionTicks: 1200 * 1e7, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Items/Resume?Limit=20", adminTok, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), movie.ID) {
		t.Fatalf("prewarm resume failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/web/home?sections=resume", adminTok, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), movie.ID) {
		t.Fatalf("prewarm webhome failed: %d %s", rec.Code, rec.Body.String())
	}
	var before model.User
	if err := srv.DB.Gorm.Where("id = ?", adminID).First(&before).Error; err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodDelete, "/emby/Items/"+movie.ID+"/Resume", adminTok, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("clear resume status=%d body=%s", rec.Code, rec.Body.String())
	}
	var after model.User
	if err := srv.DB.Gorm.Where("id = ?", adminID).First(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after.DataRevision == before.DataRevision {
		t.Fatalf("movie clear did not advance data_revision: %q", after.DataRevision)
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Items/Resume?Limit=20", adminTok, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), movie.ID) {
		t.Fatalf("resume still served stale movie: %d %s", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), `"TotalRecordCount":0`) {
		t.Fatalf("resume total not zero: %s", rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/web/home?sections=resume", adminTok, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), movie.ID) {
		t.Fatalf("webhome resume still served stale movie: %d %s", rec.Code, rec.Body.String())
	}
}

func TestP001SeasonsEpisodesVisibilityAndPlaybackInfoScope(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username": "admin", "password": "SecretPass123!", "server_name": "R3 Auth",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	adminTok, _ := r3Login(t, h, "admin", "SecretPass123!")
	visLib := r3CreateLibrary(t, h, adminTok, tmp, "R3VisLib", "tvshows", false)
	hidLib := r3CreateLibrary(t, h, adminTok, tmp, "R3HidLib", "movies", true)
	aliceID := r3CreateUser(t, h, adminTok, "alice", "AlicePass123!", []string{visLib})
	aliceTok, _ := r3Login(t, h, "alice", "AlicePass123!")
	now := time.Now().UTC()
	mk := func(it model.Item) {
		it.ScanKey = "sk-" + it.ID
		it.RandomKey = "rk-" + it.ID
		it.AddedAt, it.CreatedAt, it.UpdatedAt = now, now, now
		if err := srv.DB.Gorm.Create(&it).Error; err != nil {
			t.Fatal(err)
		}
	}
	mk(model.Item{ID: "r3-auth-series", LibraryID: visLib, ParentID: visLib, Type: "Series", Name: "Cross Series", IsFolder: true})
	mk(model.Item{ID: "r3-auth-s1", LibraryID: visLib, ParentID: "r3-auth-series", SeriesID: "r3-auth-series", Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	mk(model.Item{ID: "r3-auth-s2-hidden", LibraryID: hidLib, ParentID: "r3-auth-series", SeriesID: "r3-auth-series", Type: "Season", Name: "S2 Hidden", SeasonNum: 2, IsFolder: true})
	mk(model.Item{ID: "r3-auth-e1", LibraryID: visLib, ParentID: "r3-auth-s1", SeriesID: "r3-auth-series", SeasonID: "r3-auth-s1", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	mk(model.Item{ID: "r3-auth-e-hidden", LibraryID: hidLib, ParentID: "r3-auth-s2-hidden", SeriesID: "r3-auth-series", SeasonID: "r3-auth-s2-hidden", Type: "Episode", Name: "Hidden E", SeasonNum: 2, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	mk(model.Item{ID: "r3-auth-hidden-movie", LibraryID: hidLib, ParentID: hidLib, Type: "Movie", Name: "Hidden Movie", RuntimeTicks: 3600 * 1e7})
	mk(model.Item{ID: "r3-auth-visible-movie", LibraryID: visLib, ParentID: visLib, Type: "Movie", Name: "Visible Movie", RuntimeTicks: 3600 * 1e7})
	if err := srv.DB.Gorm.Create(&model.MediaSource{ID: "r3-auth-src", ItemID: "r3-auth-visible-movie", SourceType: "local", Path: "/media/v.mkv", Container: "mkv"}).Error; err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Shows/r3-auth-series/Seasons", aliceTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("seasons status=%d body=%s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "r3-auth-s2-hidden") || !strings.Contains(body, "r3-auth-s1") || !strings.Contains(body, `"TotalRecordCount":1`) {
		t.Fatalf("seasons visibility/count mismatch: %s", body)
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Shows/r3-auth-series/Episodes", aliceTok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("episodes status=%d body=%s", rec.Code, rec.Body.String())
	}
	body = rec.Body.String()
	if strings.Contains(body, "r3-auth-e-hidden") || !strings.Contains(body, "r3-auth-e1") || !strings.Contains(body, `"TotalRecordCount":1`) {
		t.Fatalf("episodes visibility/count mismatch: %s", body)
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+aliceID+"/Shows/r3-auth-series/Episodes?SeasonId=r3-auth-s2-hidden", aliceTok, nil)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("hidden season episodes expected 404, got %d %s", rec.Code, rec.Body.String())
	}
	// PlaybackInfo delegated by admin to alice must use alice's visible scope.
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/"+aliceID+"/Items/r3-auth-hidden-movie/PlaybackInfo", adminTok, map[string]any{})
	if rec.Code != http.StatusNotFound {
		t.Fatalf("delegated hidden playbackinfo expected 404, got %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/"+aliceID+"/Items/r3-auth-visible-movie/PlaybackInfo", adminTok, map[string]any{})
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "r3-auth-src") {
		t.Fatalf("delegated visible playbackinfo failed: %d %s", rec.Code, rec.Body.String())
	}
}

func TestP101DurationBackfillEvictsOtherUserCachedCardHTTP(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username": "admin", "password": "SecretPass123!", "server_name": "R3 Dur",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	adminTok, adminID := r3Login(t, h, "admin", "SecretPass123!")
	libID := r3CreateLibrary(t, h, adminTok, tmp, "R3DurLib", "movies", false)
	bobID := r3CreateUser(t, h, adminTok, "bob", "{{SECRET_bob12345}}", []string{libID})
	bobTok, _ := r3Login(t, h, "bob", "{{SECRET_bob12345}}")
	now := time.Now().UTC()
	movie := model.Item{ID: "r3-dur-http-mov", LibraryID: libID, Type: "Movie", Name: "Dur HTTP", SortName: "dur http", RuntimeTicks: 0, ScanKey: "sk-r3-dur-http", RandomKey: "rk-r3-dur-http", AddedAt: now, CreatedAt: now, UpdatedAt: now}
	if err := srv.DB.Gorm.Create(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if err := srv.DB.Gorm.Create(&model.MediaSource{ID: "r3-dur-http-src", ItemID: movie.ID, SourceType: "local", Path: "/media/dur.mkv", DurationSecs: 0}).Error; err != nil {
		t.Fatal(err)
	}
	base := now.Add(-10 * time.Minute)
	for _, uid := range []string{adminID, bobID} {
		if err := srv.DB.Gorm.Create(&model.UserData{UserID: uid, ItemID: movie.ID, Played: false, PositionTicks: 65 * 1e7, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
			t.Fatal(err)
		}
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Items/Resume?Limit=20", adminTok, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), movie.ID) {
		t.Fatalf("admin prewarm failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+bobID+"/Items/Resume?Limit=20", bobTok, nil)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), movie.ID) {
		t.Fatalf("bob prewarm failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Sessions/Playing/Progress", adminTok, map[string]any{
		"ItemId": movie.ID, "MediaSourceId": "r3-dur-http-src", "PositionTicks": 65 * 1e7, "RunTimeTicks": 3600 * 1e7,
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("progress status=%d body=%s", rec.Code, rec.Body.String())
	}
	var stored model.Item
	if err := srv.DB.Gorm.Where("id = ?", movie.ID).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.RuntimeTicks <= 0 {
		t.Fatalf("runtime ticks not backfilled: %+v", stored)
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+bobID+"/Items/Resume?Limit=20", bobTok, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), movie.ID) {
		t.Fatalf("bob cached card not evicted after duration backfill: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Items/Resume?Limit=20", adminTok, nil)
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), movie.ID) {
		t.Fatalf("admin card still present after duration backfill: %d %s", rec.Code, rec.Body.String())
	}
}
