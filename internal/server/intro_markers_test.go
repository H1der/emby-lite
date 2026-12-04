package server_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/model"
)

// TestIntroMarkersListEnriched verifies that the admin marker list resolves
// human-readable series/episode names, supports free-text search, and filters by
// scope, because a bare item ID is unusable for an operator.
func TestIntroMarkersListEnriched(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler

	setupResp := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "Intro Markers Test",
	})
	if setupResp.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", setupResp.Code, setupResp.Body.String())
	}
	loginResp := doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	if loginResp.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginResp.Code, loginResp.Body.String())
	}
	login := decodeObject(t, loginResp.Body.Bytes())
	token := login["AccessToken"].(string)

	now := time.Now().UTC()
	lib := model.Library{ID: "lib-tv", Name: "动漫库", Kind: "tvshows", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	series := model.Item{ID: "ser-1", LibraryID: "lib-tv", Type: "Series", Name: "斗罗大陆", IsFolder: true, ScanKey: "ser-1", AddedAt: now}
	ep1 := model.Item{ID: "ep-1", LibraryID: "lib-tv", SeriesID: "ser-1", Type: "Episode", Name: "觉醒", SeasonNum: 1, EpisodeNum: 5, RuntimeTicks: 2400 * 1e7, ScanKey: "ep-1", AddedAt: now}
	ep2 := model.Item{ID: "ep-2", LibraryID: "lib-tv", SeriesID: "ser-1", Type: "Episode", Name: "初战", SeasonNum: 1, EpisodeNum: 6, RuntimeTicks: 2400 * 1e7, ScanKey: "ep-2", AddedAt: now}
	movie := model.Item{ID: "mov-1", LibraryID: "lib-tv", Type: "Movie", Name: "星际穿越", Year: 2014, RuntimeTicks: 9000 * 1e7, ScanKey: "mov-1", AddedAt: now}
	for _, row := range []any{&lib, &series, &ep1, &ep2, &movie} {
		if err := srv.DB.Gorm.Create(row).Error; err != nil {
			t.Fatalf("seed failed: %v", err)
		}
	}

	// Episode-level marker, season-level marker and a movie marker.
	for _, body := range []map[string]any{
		{"item_id": "ep-1", "intro_start_secs": 0, "intro_end_secs": 90},
		{"series_id": "ser-1", "season_num": 1, "intro_start_secs": 5, "intro_end_secs": 80},
		{"item_id": "mov-1", "intro_start_secs": 0, "intro_end_secs": 120, "credits_start_secs": 8000},
	} {
		rec := doJSON(t, h, http.MethodPut, "/api/admin/intro-markers", token, body)
		if rec.Code != http.StatusOK {
			t.Fatalf("upsert %v failed: %d %s", body, rec.Code, rec.Body.String())
		}
	}

	// 1. The list must carry real names, not just IDs.
	recList := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers", token, nil)
	if recList.Code != http.StatusOK {
		t.Fatalf("list failed: %d %s", recList.Code, recList.Body.String())
	}
	list := decodeObject(t, recList.Body.Bytes())
	items, _ := list["items"].([]any)
	if len(items) != 3 {
		t.Fatalf("expected 3 markers, got %d: %s", len(items), recList.Body.String())
	}
	var sawEpisode, sawSeason, sawMovie bool
	for _, raw := range items {
		row := raw.(map[string]any)
		title, _ := row["title"].(string)
		if title == "" {
			t.Fatalf("marker row has no title: %v", row)
		}
		if strings.Contains(title, "ep-1") || strings.Contains(title, "mov-1") {
			t.Fatalf("title leaked a raw item ID: %q", title)
		}
		switch row["scope"] {
		case "episode":
			sawEpisode = true
			if !strings.Contains(title, "斗罗大陆") || !strings.Contains(title, "S01E05") {
				t.Fatalf("episode title should name series and episode code, got %q", title)
			}
			if row["library_name"] != "动漫库" {
				t.Fatalf("episode row should carry library name, got %v", row["library_name"])
			}
		case "season":
			sawSeason = true
			if !strings.Contains(title, "斗罗大陆") || !strings.Contains(title, "第 1 季") {
				t.Fatalf("season title should name series and season, got %q", title)
			}
		case "movie":
			sawMovie = true
			if title != "星际穿越" {
				t.Fatalf("movie title should be the movie name, got %q", title)
			}
			if row["has_credits"] != true {
				t.Fatalf("movie marker should report credits, got %v", row["has_credits"])
			}
		}
	}
	if !sawEpisode || !sawSeason || !sawMovie {
		t.Fatalf("expected episode+season+movie rows, got episode=%v season=%v movie=%v", sawEpisode, sawSeason, sawMovie)
	}

	// 2. Free-text search by series name returns both the season rule and the episode rule.
	recSearch := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers?q="+urlQuery("斗罗"), token, nil)
	searchObj := decodeObject(t, recSearch.Body.Bytes())
	if total, _ := searchObj["total"].(float64); total < 2 {
		t.Fatalf("search by series name should match season and episode rules, got %s", recSearch.Body.String())
	}

	// 3. Search by episode name surfaces the episode row plus the season rule that
	// covers it, because both actually affect that episode's playback.
	recEpSearch := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers?q="+urlQuery("觉醒"), token, nil)
	epObj := decodeObject(t, recEpSearch.Body.Bytes())
	epItems, _ := epObj["items"].([]any)
	scopes := map[string]bool{}
	for _, raw := range epItems {
		scopes[raw.(map[string]any)["scope"].(string)] = true
	}
	if !scopes["episode"] {
		t.Fatalf("episode-name search must include the episode rule: %s", recEpSearch.Body.String())
	}
	if !scopes["season"] {
		t.Fatalf("episode-name search should also surface the covering season rule: %s", recEpSearch.Body.String())
	}
	if len(epItems) != 2 {
		t.Fatalf("expected episode + covering season rule, got %s", recEpSearch.Body.String())
	}

	// 4. Scope filters isolate season vs episode vs movie rules.
	for scope, want := range map[string]int{"season": 1, "episode": 1, "movie": 1} {
		rec := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers?scope="+scope, token, nil)
		obj := decodeObject(t, rec.Body.Bytes())
		rows, _ := obj["items"].([]any)
		if len(rows) != want {
			t.Fatalf("scope=%s expected %d rows, got %d: %s", scope, want, len(rows), rec.Body.String())
		}
	}

	// 5. Library filter keeps all three (single library) and excludes on mismatch.
	recLib := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers?library_id=lib-tv", token, nil)
	if total, _ := decodeObject(t, recLib.Body.Bytes())["total"].(float64); total != 3 {
		t.Fatalf("library filter should keep 3 rows, got %s", recLib.Body.String())
	}
	recLibMiss := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers?library_id=lib-none", token, nil)
	if total, _ := decodeObject(t, recLibMiss.Body.Bytes())["total"].(float64); total != 0 {
		t.Fatalf("unknown library should match nothing, got %s", recLibMiss.Body.String())
	}

	// 6. Target search powers the add-marker picker.
	recTargets := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers/targets?q="+urlQuery("斗罗"), token, nil)
	if recTargets.Code != http.StatusOK {
		t.Fatalf("target search failed: %d %s", recTargets.Code, recTargets.Body.String())
	}
	targets := decodeObject(t, recTargets.Body.Bytes())
	tItems, _ := targets["items"].([]any)
	if len(tItems) == 0 {
		t.Fatalf("target search returned nothing for 斗罗: %s", recTargets.Body.String())
	}
	var sawSeriesTarget, sawEpisodeTarget bool
	for _, raw := range tItems {
		row := raw.(map[string]any)
		switch row["type"] {
		case "Series":
			sawSeriesTarget = true
		case "Episode":
			sawEpisodeTarget = true
			if label, _ := row["label"].(string); !strings.Contains(label, "S01E") {
				t.Fatalf("episode target label should carry the episode code, got %q", label)
			}
		}
	}
	if !sawSeriesTarget || !sawEpisodeTarget {
		t.Fatalf("target search should offer series and episodes, got %s", recTargets.Body.String())
	}

	// 7. Sources endpoint lists the values present for the filter dropdown.
	recSources := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers/sources", token, nil)
	srcObj := decodeObject(t, recSources.Body.Bytes())
	srcItems, _ := srcObj["items"].([]any)
	if len(srcItems) != 1 || srcItems[0] != "manual" {
		t.Fatalf("expected only manual sources, got %s", recSources.Body.String())
	}

	// 7b. Seasons endpoint reports the seasons that really exist for a series.
	recSeasons := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers/seasons?series_id=ser-1", token, nil)
	if recSeasons.Code != http.StatusOK {
		t.Fatalf("seasons failed: %d %s", recSeasons.Code, recSeasons.Body.String())
	}
	seasonObj := decodeObject(t, recSeasons.Body.Bytes())
	seasonItems, _ := seasonObj["items"].([]any)
	if len(seasonItems) != 1 {
		t.Fatalf("expected 1 real season, got %s", recSeasons.Body.String())
	}
	only := seasonItems[0].(map[string]any)
	if num, _ := only["season_num"].(float64); num != 1 {
		t.Fatalf("expected season_num 1, got %v", only["season_num"])
	}
	if eps, _ := only["episodes"].(float64); eps != 2 {
		t.Fatalf("expected 2 episodes in season 1, got %v", only["episodes"])
	}
	// A series with no episodes yields no seasons rather than an error.
	recNoSeasons := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers/seasons?series_id=ser-unknown", token, nil)
	noSeasonObj := decodeObject(t, recNoSeasons.Body.Bytes())
	if items, _ := noSeasonObj["items"].([]any); len(items) != 0 {
		t.Fatalf("unknown series should report no seasons, got %s", recNoSeasons.Body.String())
	}

	// 8. A bogus target is rejected instead of creating an orphan marker.
	recBad := doJSON(t, h, http.MethodPut, "/api/admin/intro-markers", token, map[string]any{
		"item_id": "does-not-exist", "intro_start_secs": 0, "intro_end_secs": 60,
	})
	if recBad.Code != http.StatusBadRequest {
		t.Fatalf("unknown item_id should be rejected, got %d %s", recBad.Code, recBad.Body.String())
	}

	// 9. Pagination reports totals for the pager.
	recPage := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers?limit=1&offset=0", token, nil)
	pageObj := decodeObject(t, recPage.Body.Bytes())
	pageRows, _ := pageObj["items"].([]any)
	if len(pageRows) != 1 {
		t.Fatalf("limit=1 should return 1 row, got %s", recPage.Body.String())
	}
	if total, _ := pageObj["total"].(float64); total != 3 {
		t.Fatalf("pagination total should be 3, got %v", pageObj["total"])
	}
	if pageObj["has_more"] != true {
		t.Fatalf("has_more should be true on page 1, got %v", pageObj["has_more"])
	}
}

// urlQuery percent-encodes a UTF-8 string for use in a test URL.
func urlQuery(s string) string {
	var b strings.Builder
	for _, c := range []byte(s) {
		b.WriteString("%")
		b.WriteString(string("0123456789ABCDEF"[c>>4]))
		b.WriteString(string("0123456789ABCDEF"[c&0x0f]))
	}
	return b.String()
}
