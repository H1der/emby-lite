package server_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestPhase2IntroSkipEndToEnd(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler

	// 1. Setup & login
	setupResp := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Phase2 Test",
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
	uid := login["User"].(map[string]any)["Id"].(string)

	// 2. Configure introskip via Admin API (verify secrets are write-only)
	putCfg := doJSON(t, h, http.MethodPut, "/api/admin/introskip/config", token, map[string]any{
		"enable_introdb":                       true,
		"introdb_api_key":                      "introdb-key-xyz",
		"enable_theintrodb":                    true,
		"theintrodb_api_key":                   "theintrodb-key-xyz",
		"filter_plain_chapters":                true,
		"enable_intro_marker":                  true,
		"intro_marker_mode":                    "FillMissing",
		"enable_credits_marker":                true,
		"credits_marker_mode":                  "FillMissing",
		"min_opening_plot_duration_seconds":    60,
		"max_intro_duration_seconds":           180,
		"max_credits_duration_seconds":         300,
		"intro_detection_fingerprint_minutes":  10,
		"intro_detection_max_concurrent_count": 2,
		"submit_window_days":                   7,
	})
	if putCfg.Code != http.StatusOK {
		t.Fatalf("PUT introskip config failed: %d %s", putCfg.Code, putCfg.Body.String())
	}
	var cfgResp struct {
		Config struct {
			HasIntroDBAPIKey    bool `json:"has_introdb_api_key"`
			HasTheIntroDBAPIKey bool `json:"has_theintrodb_api_key"`
			FilterPlainChapters bool `json:"filter_plain_chapters"`
		} `json:"config"`
	}
	_ = json.Unmarshal(putCfg.Body.Bytes(), &cfgResp)
	if !cfgResp.Config.HasIntroDBAPIKey || !cfgResp.Config.HasTheIntroDBAPIKey || !cfgResp.Config.FilterPlainChapters {
		t.Fatalf("unexpected introskip config response: %s", putCfg.Body.String())
	}

	// 3. Seed TV library, series, 2 episodes, and chapters (1 plain + 1 named)
	now := time.Now().UTC()
	lib := model.Library{ID: "lib-tv", Name: "TV", Kind: "tvshows", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	ser := model.Item{ID: "ser-1", LibraryID: "lib-tv", Type: "Series", Name: "Demo Show", IsFolder: true, ScanKey: "ser-1", AddedAt: now}
	ep1 := model.Item{ID: "ep-1", LibraryID: "lib-tv", SeriesID: "ser-1", Type: "Episode", Name: "Episode 1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 1e7, ScanKey: "ep-1", AddedAt: now}
	ep2 := model.Item{ID: "ep-2", LibraryID: "lib-tv", SeriesID: "ser-1", Type: "Episode", Name: "Episode 2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 2400 * 1e7, ScanKey: "ep-2", AddedAt: now}
	srv.DB.Gorm.Create(&lib)
	srv.DB.Gorm.Create(&ser)
	srv.DB.Gorm.Create(&ep1)
	srv.DB.Gorm.Create(&ep2)
	srv.DB.Gorm.Create(&model.ItemChapter{ItemID: "ep-1", IndexNum: 0, StartTicks: 0, Name: "Chapter 01"})
	srv.DB.Gorm.Create(&model.ItemChapter{ItemID: "ep-1", IndexNum: 1, StartTicks: 10 * 1e7, Name: "Opening Theme"})

	// Verify plain chapter "Chapter 01" is filtered out of Emby item DTO
	detailResp := doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items/ep-1?Fields=Chapters", token, nil)
	if detailResp.Code != http.StatusOK {
		t.Fatalf("GetItemDetail failed: %d %s", detailResp.Code, detailResp.Body.String())
	}
	detailObj := decodeObject(t, detailResp.Body.Bytes())
	rawChapters, _ := detailObj["Chapters"].([]any)
	if len(rawChapters) != 1 {
		t.Fatalf("expected plain chapter filtered leaving 1 chapter, got %v", rawChapters)
	}

	// 4. Test playback seek auto-marking via Emby /Sessions/Playing*
	_ = doJSON(t, h, http.MethodPost, "/emby/Sessions/Playing", token, map[string]any{
		"ItemId":        "ep-1",
		"PlaySessionId": "ps-intro-1",
		"PositionTicks": 0,
	})
	_ = doJSON(t, h, http.MethodPost, "/emby/Sessions/Playing/Progress", token, map[string]any{
		"ItemId":        "ep-1",
		"PlaySessionId": "ps-intro-1",
		"EventName":     "Pause",
		"IsPaused":      true,
		"PositionTicks": 5 * 1e7,
	})
	time.Sleep(250 * time.Millisecond)
	_ = doJSON(t, h, http.MethodPost, "/emby/Sessions/Playing/Progress", token, map[string]any{
		"ItemId":        "ep-1",
		"PlaySessionId": "ps-intro-1",
		"EventName":     "Unpause",
		"IsPaused":      false,
		"PositionTicks": 92 * 1e7,
	})

	// Both ep-1 and ep-2 should now expose Intro segment [0, 92s] via /emby/MediaSegments/:id
	segResp := doJSON(t, h, http.MethodGet, "/emby/MediaSegments/ep-2", token, nil)
	if segResp.Code != http.StatusOK {
		t.Fatalf("GetMediaSegments failed: %d %s", segResp.Code, segResp.Body.String())
	}
	var segObj struct {
		Items []struct {
			Type       string `json:"Type"`
			StartTicks int64  `json:"StartTicks"`
			EndTicks   int64  `json:"EndTicks"`
		} `json:"Items"`
	}
	_ = json.Unmarshal(segResp.Body.Bytes(), &segObj)
	if len(segObj.Items) == 0 || segObj.Items[0].EndTicks != 92*1e7 {
		t.Fatalf("expected propagated 92s intro on ep-2, got %+v", segObj)
	}

	// 5. Manual set & clear APIs
	setResp := doJSON(t, h, http.MethodPost, "/api/admin/items/ep-1/intro/set", token, map[string]any{
		"intro_start_ticks":   12 * 1e7,
		"intro_end_ticks":     98 * 1e7,
		"credits_start_ticks": 2250 * 1e7,
	})
	if setResp.Code != http.StatusOK {
		t.Fatalf("SetItemIntroManual failed: %d %s", setResp.Code, setResp.Body.String())
	}
	clrResp := doJSON(t, h, http.MethodDelete, "/api/admin/items/ep-1/intro", token, nil)
	if clrResp.Code != http.StatusOK {
		t.Fatalf("ClearItemIntro failed: %d %s", clrResp.Code, clrResp.Body.String())
	}

	// 6. Enqueue scan & submit tasks
	scanResp := doJSON(t, h, http.MethodPost, "/api/admin/introskip/scan", token, map[string]any{
		"series_id": "ser-1",
	})
	if scanResp.Code != http.StatusAccepted {
		t.Fatalf("ScanIntroSkip failed: %d %s", scanResp.Code, scanResp.Body.String())
	}
	subResp := doJSON(t, h, http.MethodPost, "/api/admin/introskip/submit", token, map[string]any{
		"days": 7,
	})
	if subResp.Code != http.StatusAccepted {
		t.Fatalf("SubmitIntroSkipMarkers failed: %d %s", subResp.Code, subResp.Body.String())
	}
}
