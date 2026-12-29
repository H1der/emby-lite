package server_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/model"
	"emby-lite/internal/scraper"
)

func TestPhase3EnhanceMissingEpisodesAndMetadataProviderIDs(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	setupResp := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Phase3 Test",
	})
	if setupResp.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d", setupResp.Code)
	}
	loginResp := doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	login := decodeObject(t, loginResp.Body.Bytes())
	token := login["AccessToken"].(string)

	// 1. Update scraper enhance config (enable local episodegroup + missing episodes)
	putEnh := doJSON(t, h, http.MethodPut, "/api/admin/scraper/enhance", token, map[string]any{
		"max_concurrent_count":              4,
		"enable_alternative_title_fallback": true,
		"fallback_languages":                []string{"zh-sg", "zh-hk", "zh-tw"},
		"block_non_fallback_language":       true,
		"enable_original_poster":            true,
		"enable_moviedb_episode_group":      true,
		"enable_missing_episodes_enhance":   true,
		"enable_local_episode_group":        true,
		"enable_douban_role":                false,
	})
	if putEnh.Code != http.StatusOK {
		t.Fatalf("PUT scraper enhance failed: %d %s", putEnh.Code, putEnh.Body.String())
	}

	// 2. Seed Series with local episodegroup.json containing 2 aired episodes, only E1 present locally
	seriesDir := filepath.Join(tmp, "anime-series")
	_ = os.MkdirAll(seriesDir, 0o755)
	_ = os.WriteFile(filepath.Join(seriesDir, scraper.LocalEpisodeGroupFileName), []byte(`{
		"id": "local-eg-1",
		"name": "Local Order",
		"groups": [{
			"id": "g1", "name": "Season 1", "order": 1,
			"episodes": [
				{"id": 1, "name": "第1话", "air_date": "2024-05-01", "order": 0},
				{"id": 2, "name": "第2话：缺失测试", "overview": "缺失集简介", "air_date": "2024-05-08", "order": 1}
			]
		}]
	}`), 0o644)

	now := time.Now().UTC()
	lib := model.Library{ID: "lib-tv3", Name: "Anime", Kind: "tvshows", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	ser := model.Item{ID: "ser-p3", LibraryID: "lib-tv3", Type: "Series", Name: "Test Anime", DirPath: seriesDir, IsFolder: true, ScanKey: "ser-p3", AddedAt: now}
	ep1 := model.Item{ID: "ep-p3-1", LibraryID: "lib-tv3", SeriesID: "ser-p3", Type: "Episode", Name: "第1话", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep-p3-1", AddedAt: now}
	srv.DB.Gorm.Create(&lib)
	srv.DB.Gorm.Create(&ser)
	srv.DB.Gorm.Create(&ep1)

	// 3. Edit TmdbEg via metadata editor API
	putMeta := doJSON(t, h, http.MethodPut, "/api/admin/metadata/ser-p3", token, map[string]any{
		"update_provider_ids": true,
		"provider_ids": map[string]string{
			"Tmdb":   "12345",
			"TmdbEg": "local-eg-1",
		},
	})
	if putMeta.Code != http.StatusOK {
		t.Fatalf("PUT metadata provider_ids failed: %d %s", putMeta.Code, putMeta.Body.String())
	}

	// 4. Verify Emby GET /emby/Shows/Missing returns E2
	embyMissing := doJSON(t, h, http.MethodGet, "/emby/Shows/Missing?SeriesId=ser-p3", token, nil)
	if embyMissing.Code != http.StatusOK {
		t.Fatalf("GET /emby/Shows/Missing failed: %d %s", embyMissing.Code, embyMissing.Body.String())
	}
	var embyResp struct {
		TotalRecordCount int `json:"TotalRecordCount"`
		Items            []struct {
			Name         string `json:"Name"`
			IndexNumber  int    `json:"IndexNumber"`
			LocationType string `json:"LocationType"`
		} `json:"Items"`
	}
	_ = json.Unmarshal(embyMissing.Body.Bytes(), &embyResp)
	if embyResp.TotalRecordCount != 1 || len(embyResp.Items) != 1 || embyResp.Items[0].IndexNumber != 2 || embyResp.Items[0].LocationType != "Virtual" {
		t.Fatalf("unexpected /emby/Shows/Missing response: %+v", embyResp)
	}

	// 5. Verify Web GET /api/web/items/ser-p3/missing-episodes returns E2
	webMissing := doJSON(t, h, http.MethodGet, "/api/web/items/ser-p3/missing-episodes", token, nil)
	if webMissing.Code != http.StatusOK {
		t.Fatalf("GET web missing-episodes failed: %d %s", webMissing.Code, webMissing.Body.String())
	}
	var webResp struct {
		Total int                      `json:"total"`
		Items []scraper.MissingEpisode `json:"items"`
	}
	_ = json.Unmarshal(webMissing.Body.Bytes(), &webResp)
	if webResp.Total != 1 || len(webResp.Items) != 1 || webResp.Items[0].Name != "第2话：缺失测试" {
		t.Fatalf("unexpected web missing episodes: %+v", webResp)
	}

	// 6. Recent refresh config CRUD
	putRec := doJSON(t, h, http.MethodPut, "/api/admin/scraper/recent-refresh/config", token, map[string]any{
		"days":                              5,
		"mode":                              "Replace",
		"replace_existing_images":           true,
		"enable_premiere_date_filter":       true,
		"refresh_completed_series_episodes": true,
	})
	if putRec.Code != http.StatusOK {
		t.Fatalf("PUT recent-refresh config failed: %d %s", putRec.Code, putRec.Body.String())
	}
}
