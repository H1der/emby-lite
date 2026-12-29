package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/featuregate"
	"emby-lite/internal/model"
	"emby-lite/internal/scraper"
	"emby-lite/internal/webhook"
)

const mediainfoKeeperPluginID = "mediainfo-keeper"

func setMediaInfoKeeperEnabled(t *testing.T, h http.Handler, token string, enabled bool) {
	t.Helper()
	rec := doJSON(t, h, http.MethodPut, "/api/admin/plugins/"+mediainfoKeeperPluginID+"/enabled", token, map[string]any{"enabled": enabled})
	if rec.Code != http.StatusOK {
		t.Fatalf("set %s enabled=%v: %d %s", mediainfoKeeperPluginID, enabled, rec.Code, rec.Body.String())
	}
}

func getMap(t *testing.T, h http.Handler, path, token string) map[string]any {
	t.Helper()
	rec := doJSON(t, h, http.MethodGet, path, token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", path, rec.Code, rec.Body.String())
	}
	return decodeObject(t, rec.Body.Bytes())
}

func putMap(t *testing.T, h http.Handler, path, token string, body map[string]any) map[string]any {
	t.Helper()
	rec := doJSON(t, h, http.MethodPut, path, token, body)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT %s: %d %s", path, rec.Code, rec.Body.String())
	}
	return decodeObject(t, rec.Body.Bytes())
}

func assertDisabledResponse(t *testing.T, gotCode int, body, label string) {
	t.Helper()
	if gotCode != http.StatusServiceUnavailable {
		t.Fatalf("%s: want 503 plugin_disabled, got %d %s", label, gotCode, body)
	}
	if !strings.Contains(body, "plugin_disabled") {
		t.Fatalf("%s: missing plugin_disabled reason: %s", label, body)
	}
}

func waitTaskFinished(t *testing.T, srvT interface {
	Get(string) (*model.BackgroundTask, error)
}, id string) *model.BackgroundTask {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		task, err := srvT.Get(id)
		if err != nil {
			t.Fatalf("get task %s: %v", id, err)
		}
		if task.Status == "failed" || task.Status == "completed" || task.Status == "cancelled" {
			return task
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatalf("task %s did not finish in time", id)
	return nil
}

// TestMediaInfoKeeperConfigPersistsAndRuntimePausesWhileDisabled verifies that
// every migrated settings document stays readable/writable while the plugin is
// off, while all runtime enhancement consumers immediately fall back to neutral
// behavior and recover as soon as the plugin is switched back on.
func TestMediaInfoKeeperConfigPersistsAndRuntimePausesWhileDisabled(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	setMediaInfoKeeperEnabled(t, h, token, false)

	// --- persisted config docs remain editable while disabled ---------------
	mi := getMap(t, h, "/api/admin/mediainfo/config", token)
	if enabled, _ := mi["enabled"].(bool); enabled {
		t.Fatalf("mediainfo config should report disabled, got %v", mi)
	}
	mi["enable_mediainfo_prefetch"] = true
	putMap(t, h, "/api/admin/mediainfo/config", token, mi)
	if got := getMap(t, h, "/api/admin/mediainfo/config", token)["enable_mediainfo_prefetch"]; got != true {
		t.Fatalf("mediainfo prefetch not persisted while disabled: %v", got)
	}

	introDoc := getMap(t, h, "/api/admin/introskip/config", token)
	introCfg, ok := introDoc["config"].(map[string]any)
	if !ok {
		t.Fatalf("introskip config payload missing config: %v", introDoc)
	}
	introCfg["filter_plain_chapters"] = true
	introCfg["intro_detection_fingerprint_minutes"] = float64(7)
	putMap(t, h, "/api/admin/introskip/config", token, introCfg)
	introAfter := getMap(t, h, "/api/admin/introskip/config", token)["config"].(map[string]any)
	if introAfter["intro_detection_fingerprint_minutes"] != float64(7) {
		t.Fatalf("introskip fingerprint not persisted while disabled: %v", introAfter)
	}

	enhCfg := getMap(t, h, "/api/admin/enhance/config", token)
	enhCfg["enable_pinyin_sort_name"] = true
	enhCfg["enable_deep_delete"] = true
	enhCfg["enable_notification_enhance"] = true
	enhCfg["merge_multi_version"] = true
	putMap(t, h, "/api/admin/enhance/config", token, enhCfg)
	enhAfter := getMap(t, h, "/api/admin/enhance/config", token)
	if enhAfter["enable_pinyin_sort_name"] != true || enhAfter["enable_deep_delete"] != true || enhAfter["enable_notification_enhance"] != true {
		t.Fatalf("enhance config not persisted while disabled: %v", enhAfter)
	}

	logCfg := getMap(t, h, "/api/admin/logging/config", token)
	logCfg["enable_system_log_reverse"] = true
	logCfg["enable_detailed_network_request_logging"] = true
	logCfg["system_log_name_blacklist"] = "HttpClient"
	putMap(t, h, "/api/admin/logging/config", token, logCfg)
	logAfter := getMap(t, h, "/api/admin/logging/config", token)
	if logAfter["enable_system_log_reverse"] != true || logAfter["enable_detailed_network_request_logging"] != true {
		t.Fatalf("logging config not persisted while disabled: %v", logAfter)
	}

	scrapeCfg := getMap(t, h, "/api/admin/scraper/enhance", token)
	scrapeCfg["enable_original_poster"] = true
	scrapeCfg["enable_moviedb_episode_group"] = true
	scrapeCfg["enable_douban_role"] = true
	putMap(t, h, "/api/admin/scraper/enhance", token, scrapeCfg)
	scrapeAfter := getMap(t, h, "/api/admin/scraper/enhance", token)
	if scrapeAfter["enable_original_poster"] != true || scrapeAfter["enable_douban_role"] != true {
		t.Fatalf("scraper enhance config not persisted while disabled: %v", scrapeAfter)
	}

	refreshCfg := getMap(t, h, "/api/admin/scraper/recent-refresh/config", token)
	refreshCfg["days"] = float64(14)
	putMap(t, h, "/api/admin/scraper/recent-refresh/config", token, refreshCfg)
	refreshAfter := getMap(t, h, "/api/admin/scraper/recent-refresh/config", token)
	if refreshAfter["days"] != float64(14) {
		t.Fatalf("recent refresh config not persisted while disabled: %v", refreshAfter)
	}

	// --- runtime behavior is neutral while disabled --------------------------
	if srv.IntroSkip.Enabled() {
		t.Fatal("introskip runtime must be disabled while mediainfo-keeper is off")
	}
	if _, err := srv.IntroSkip.ScanItem(context.Background(), "x"); !errors.Is(err, featuregate.ErrDisabled) {
		t.Fatalf("introskip ScanItem should return ErrDisabled while off, got %v", err)
	}
	if srv.Enhance.Enabled() {
		t.Fatal("enhance runtime must be disabled while mediainfo-keeper is off")
	}
	effEnh := srv.Enhance.EffectiveConfig()
	if effEnh.EnablePinyinSortName || effEnh.EnableDeepDelete || effEnh.EnableNotificationEnhance || effEnh.MergeMultiVersion {
		t.Fatalf("enhance EffectiveConfig should be neutral while off, got %+v", effEnh)
	}
	if !srv.Enhance.GetConfig().EnablePinyinSortName {
		t.Fatal("enhance persisted config must stay intact while off")
	}
	if _, err := srv.Enhance.DeepDeleteItem(context.Background(), "x", true); !errors.Is(err, featuregate.ErrDisabled) {
		t.Fatalf("DeepDeleteItem(deep=true) should return ErrDisabled while off, got %v", err)
	}
	effLog := srv.Logging.EffectiveConfig()
	if effLog.EnableSystemLogReverse || effLog.EnableDetailedNetworkRequestLogging || effLog.SystemLogNameBlacklist != "" {
		t.Fatalf("logging EffectiveConfig should be neutral while off, got %+v", effLog)
	}
	if !srv.Logging.GetConfig().EnableSystemLogReverse {
		t.Fatal("logging persisted config must stay intact while off")
	}
	if srv.Scraper.EnhanceEnabled() {
		t.Fatal("scraper enhance runtime must be disabled while mediainfo-keeper is off")
	}
	effScrape := srv.Scraper.EffectiveEnhanceConfig()
	if effScrape.EnableOriginalPoster || effScrape.EnableMovieDbEpisodeGroup || effScrape.EnableDoubanRole || effScrape.EnableAlternativeTitleFallback {
		t.Fatalf("scraper EffectiveEnhanceConfig should be disabled while off, got %+v", effScrape)
	}
	if !srv.Scraper.GetEnhanceConfig().EnableOriginalPoster {
		t.Fatal("scraper persisted enhance config must stay intact while off")
	}

	// --- re-enabling immediately restores runtime behavior -------------------
	setMediaInfoKeeperEnabled(t, h, token, true)
	if !srv.IntroSkip.Enabled() || !srv.Enhance.Enabled() || !srv.Scraper.EnhanceEnabled() || !srv.Logging.Enabled() {
		t.Fatal("runtime gates should recover immediately after re-enabling mediainfo-keeper")
	}
	if !srv.Enhance.EffectiveConfig().EnablePinyinSortName || !srv.Enhance.EffectiveConfig().EnableDeepDelete {
		t.Fatalf("enhance EffectiveConfig should restore persisted values, got %+v", srv.Enhance.EffectiveConfig())
	}
	if !srv.Logging.EffectiveConfig().EnableSystemLogReverse {
		t.Fatalf("logging EffectiveConfig should restore persisted values, got %+v", srv.Logging.EffectiveConfig())
	}
	if !srv.Scraper.EffectiveEnhanceConfig().EnableOriginalPoster || !srv.Scraper.EffectiveEnhanceConfig().EnableDoubanRole {
		t.Fatalf("scraper EffectiveEnhanceConfig should restore persisted values, got %+v", srv.Scraper.EffectiveEnhanceConfig())
	}
}

// TestMediaInfoKeeperDisabledRejectsActionsButKeepsManualAndBaseFeatures
// pins the migration boundary: migrated actions fail fast, while manual intro
// markers, normal soft delete, generic scraping and independent plugins keep
// working while MediaInfoKeeper is disabled.
func TestMediaInfoKeeperDisabledRejectsActionsButKeepsManualAndBaseFeatures(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	// Independent plugins stay enabled across the MediaInfoKeeper toggle.
	for _, id := range []string{"danmaku", "strm302"} {
		rec := doJSON(t, h, http.MethodPut, "/api/admin/plugins/"+id+"/enabled", token, map[string]any{"enabled": true})
		if rec.Code != http.StatusOK {
			t.Fatalf("enable %s: %d %s", id, rec.Code, rec.Body.String())
		}
	}
	setMediaInfoKeeperEnabled(t, h, token, false)

	actionRoutes := []struct {
		method string
		path   string
	}{
		{http.MethodPost, "/api/admin/introskip/scan"},
		{http.MethodPost, "/api/admin/introskip/submit"},
		{http.MethodPost, "/api/admin/scraper/recent-refresh/run"},
		{http.MethodPost, "/api/admin/maintenance/run"},
		{http.MethodDelete, "/api/admin/items/deep-item?deep=true"},
	}
	// Watch deep.delete webhook events: the disabled deep-delete call must never
	// reach EmitDeepDelete (either via the HTTP handler or the service guard).
	deepEvents := make(chan string, 8)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), webhook.EventDeepDelete) {
			deepEvents <- string(body)
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer receiver.Close()
	whRec := doJSON(t, h, http.MethodPost, "/api/admin/webhooks", token, map[string]any{
		"name":         "DeepDelete Guard",
		"url":          receiver.URL,
		"content_type": "application/json",
		"enabled":      true,
		"events":       []string{webhook.EventDeepDelete},
	})
	if whRec.Code != http.StatusCreated {
		t.Fatalf("create deep.delete webhook failed: %d %s", whRec.Code, whRec.Body.String())
	}

	for _, route := range actionRoutes {
		rec := doJSON(t, h, route.method, route.path, token, map[string]any{})
		assertDisabledResponse(t, rec.Code, rec.Body.String(), route.method+" "+route.path)
	}

	// Manual intro markers keep working and reading them back is unaffected.
	lib := model.Library{ID: "lib-test", Name: "Test Library", Kind: "mixed", PathsJSON: "[]"}
	if err := srv.DB.Gorm.Create(&lib).Error; err != nil {
		t.Fatalf("create library: %v", err)
	}
	item := model.Item{ID: "manual-item", Type: "Episode", Name: "Manual Episode", LibraryID: "lib-test", ScanKey: "manual-item", AddedAt: time.Now().UTC()}
	if err := srv.DB.Gorm.Create(&item).Error; err != nil {
		t.Fatalf("create item: %v", err)
	}
	rec := doJSON(t, h, http.MethodPost, "/api/admin/items/manual-item/intro/set", token, map[string]any{
		"intro_start_ticks": int64(5 * 1e7),
		"intro_end_ticks":   int64(12 * 1e7),
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("manual intro set should succeed while disabled: %d %s", rec.Code, rec.Body.String())
	}
	webIntro := doJSON(t, h, http.MethodGet, "/api/web/intro/manual-item", token, nil)
	if webIntro.Code != http.StatusOK || !strings.Contains(webIntro.Body.String(), `"has_marker":true`) {
		t.Fatalf("manual intro web read should succeed while disabled: %d %s", webIntro.Code, webIntro.Body.String())
	}
	list := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers?item_id=manual-item", token, nil)
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), "manual-item") {
		t.Fatalf("manual intro list should succeed while disabled: %d %s", list.Code, list.Body.String())
	}
	// Manual marker clearing and subsequent player reads stay available too.
	clear := doJSON(t, h, http.MethodDelete, "/api/admin/items/manual-item/intro", token, nil)
	if clear.Code != http.StatusOK || !strings.Contains(clear.Body.String(), `"cleared":1`) {
		t.Fatalf("manual intro clear should succeed while disabled: %d %s", clear.Code, clear.Body.String())
	}
	webAfterClear := doJSON(t, h, http.MethodGet, "/api/web/intro/manual-item", token, nil)
	if webAfterClear.Code != http.StatusOK || strings.Contains(webAfterClear.Body.String(), `"has_marker":true`) {
		t.Fatalf("manual intro web read after clear should report no marker while disabled: %d %s", webAfterClear.Code, webAfterClear.Body.String())
	}
	listAfterClear := doJSON(t, h, http.MethodGet, "/api/admin/intro-markers?item_id=manual-item", token, nil)
	if listAfterClear.Code != http.StatusOK {
		t.Fatalf("manual intro list after clear failed: %d %s", listAfterClear.Code, listAfterClear.Body.String())
	}
	if total, _ := decodeObject(t, listAfterClear.Body.Bytes())["total"].(float64); total != 0 {
		t.Fatalf("manual intro list after clear should be empty, got %s", listAfterClear.Body.String())
	}

	// Normal deep=false soft delete still works; deep=true is already rejected.
	softItem := model.Item{ID: "soft-item", Type: "Movie", Name: "Soft Movie", LibraryID: "lib-test", ScanKey: "soft-item", AddedAt: time.Now().UTC()}
	if err := srv.DB.Gorm.Create(&softItem).Error; err != nil {
		t.Fatalf("create soft item: %v", err)
	}
	rec = doJSON(t, h, http.MethodDelete, "/api/admin/items/soft-item?deep=false", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("deep=false delete should succeed while disabled: %d %s", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "plugin_disabled") {
		t.Fatalf("deep=false delete must not be plugin-guarded: %s", rec.Body.String())
	}

	// Service-level deep delete must fail closed with ErrDisabled as well, without
	// deleting the item or emitting any deep.delete webhook event.
	if _, err := srv.Enhance.DeepDeleteItem(context.Background(), "manual-item", true); !errors.Is(err, featuregate.ErrDisabled) {
		t.Fatalf("service DeepDeleteItem(deep=true) while disabled = %v, want featuregate.ErrDisabled", err)
	}
	var manualAlive int64
	if err := srv.DB.Gorm.Model(&model.Item{}).Where("id = ? AND soft_deleted_at IS NULL", "manual-item").Count(&manualAlive).Error; err != nil {
		t.Fatalf("count manual item: %v", err)
	}
	if manualAlive != 1 {
		t.Fatalf("disabled service deep delete must not remove manual-item, alive=%d", manualAlive)
	}
	select {
	case ev := <-deepEvents:
		t.Fatalf("disabled deep delete must emit zero deep.delete webhook events, got %s", ev)
	case <-time.After(400 * time.Millisecond):
	}
	// Generic scraping and independent plugins remain reachable.
	queue := doJSON(t, h, http.MethodGet, "/api/admin/scraper/queue", token, nil)
	if queue.Code != http.StatusOK || strings.Contains(queue.Body.String(), "plugin_disabled") {
		t.Fatalf("generic scraper queue should stay available: %d %s", queue.Code, queue.Body.String())
	}
	scrapeEpisodes := doJSON(t, h, http.MethodPost, "/api/admin/items/missing/scrape-episodes", token, map[string]any{})
	if strings.Contains(scrapeEpisodes.Body.String(), "plugin_disabled") || scrapeEpisodes.Code == http.StatusServiceUnavailable {
		t.Fatalf("generic scrape-episodes must not be plugin-disabled gated: %d %s", scrapeEpisodes.Code, scrapeEpisodes.Body.String())
	}
	for _, id := range []string{"danmaku", "strm302"} {
		if !srv.Plugins.IsEnabled(id) {
			t.Fatalf("independent plugin %s must stay enabled when mediainfo-keeper is disabled", id)
		}
	}
	for _, path := range []string{"/api/admin/danmaku/config", "/api/admin/strm302/config"} {
		cfg := doJSON(t, h, http.MethodGet, path, token, nil)
		if cfg.Code != http.StatusOK || strings.Contains(cfg.Body.String(), "plugin_disabled") {
			t.Fatalf("%s should stay available: %d %s", path, cfg.Code, cfg.Body.String())
		}
	}
	webDanmaku := doJSON(t, h, http.MethodGet, "/api/web/danmaku/item/missing", token, nil)
	if webDanmaku.Code == http.StatusServiceUnavailable || strings.Contains(webDanmaku.Body.String(), "plugin_disabled") {
		t.Fatalf("danmaku web route should stay enabled independently: %d %s", webDanmaku.Code, webDanmaku.Body.String())
	}
}

// TestMediaInfoKeeperToggleInvalidatesEmbyBFFCache preloads a cacheable Items
// request carrying MediaSources, then toggles the plugin off/on and verifies
// the very next request reflects the new runtime state without waiting for the
// 60s hot-cache TTL.
func TestMediaInfoKeeperToggleInvalidatesEmbyBFFCache(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	tok := loginAdmin(t, h)

	var admin model.User
	if err := srv.DB.Gorm.Where("username = ?", "admin").First(&admin).Error; err != nil {
		t.Fatalf("load admin: %v", err)
	}

	now := time.Now().UTC()
	libID := "lib-toggle-cache"
	if err := srv.DB.Gorm.Create(&model.Library{
		ID: libID, Name: "Toggle Movies", Kind: "movies", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("create library: %v", err)
	}
	itemID := "movie-toggle-cache"
	if err := srv.DB.Gorm.Create(&model.Item{
		ID: itemID, LibraryID: libID, ParentID: libID, Type: "Movie", Name: "Toggle Movie",
		ScanKey: "toggle-cache", AddedAt: now, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("create item: %v", err)
	}
	if err := srv.DB.Gorm.Create(&model.MediaSource{
		ID: "src-toggle-1", ItemID: itemID, SourceType: "local", Path: "/tmp/toggle.mkv",
		Container: "mkv", Width: 3840, Height: 2160, Bitrate: 80_000_000,
		ProbeJSON: `[{"Type":"Video","Width":3840,"Height":2160,"BitRate":80000000}]`,
	}).Error; err != nil {
		t.Fatalf("create media source: %v", err)
	}

	setMediaInfoKeeperEnabled(t, h, tok, true)
	enhCfg := getMap(t, h, "/api/admin/enhance/config", tok)
	enhCfg["enable_playback_mediasource_name"] = true
	putMap(t, h, "/api/admin/enhance/config", tok, enhCfg)

	listPath := "/emby/Users/" + admin.ID + "/Items?ParentId=" + libID + "&Recursive=true&Fields=MediaSources"
	firstName := func(label string) string {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, listPath, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: GET items failed: %d %s", label, rec.Code, rec.Body.String())
		}
		var resp struct {
			Items []struct {
				MediaSources []struct {
					Name string `json:"Name"`
				} `json:"MediaSources"`
			} `json:"Items"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s: decode items: %v", label, err)
		}
		if len(resp.Items) != 1 || len(resp.Items[0].MediaSources) != 1 {
			t.Fatalf("%s: expected 1 item with 1 MediaSource, got %s", label, rec.Body.String())
		}
		return resp.Items[0].MediaSources[0].Name
	}

	if got := firstName("enabled prime"); !strings.Contains(got, "4K - 80 Mbps") {
		t.Fatalf("enabled prime: expected beautified source name, got %q", got)
	}
	setMediaInfoKeeperEnabled(t, h, tok, false)
	if got := firstName("disabled immediate"); strings.Contains(got, "80 Mbps") {
		t.Fatalf("disabled immediate: stale cached beautified source name %q", got)
	}
	setMediaInfoKeeperEnabled(t, h, tok, true)
	if got := firstName("re-enabled immediate"); !strings.Contains(got, "4K - 80 Mbps") {
		t.Fatalf("re-enabled immediate: expected beautified source name, got %q", got)
	}
}

// TestMediaInfoKeeperDisabledTasksFailFast verifies all six tasks owned by the
// MediaInfoKeeper plugin fail with the plugin-disabled guard instead of running.
func TestMediaInfoKeeperDisabledTasksFailFast(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)
	setMediaInfoKeeperEnabled(t, h, token, false)

	taskTypes := []string{
		"export_mediainfo",
		"restore_mediainfo",
		"scan_intro",
		"submit_intro_markers",
		"refresh_recent_metadata",
		"maintain_database",
	}
	ids := make(map[string]string, len(taskTypes))
	for _, taskType := range taskTypes {
		task, _, err := srv.Tasks.Enqueue(taskType, 1, map[string]any{}, "disabled guard test")
		if err != nil {
			t.Fatalf("enqueue %s: %v", taskType, err)
		}
		ids[taskType] = task.ID
	}
	for _, taskType := range taskTypes {
		finished := waitTaskFinished(t, srv.Tasks, ids[taskType])
		if finished.Status != "failed" {
			t.Fatalf("%s should fail while plugin disabled, got status=%s err=%q", taskType, finished.Status, finished.Error)
		}
		if !strings.Contains(finished.Error, "插件未启用：MediaInfoKeeper") {
			t.Fatalf("%s should fail via plugin guard, got %q", taskType, finished.Error)
		}
	}
}

// TestMediaInfoKeeperScrapeEpisodesEnhancementGate exercises a real Series
// fixture with a local episodegroup.json plus a fake TMDB server: while enabled
// scrape-episodes follows the local episode group enhancement, and when the
// plugin is disabled the same route falls back to plain TMDB season scraping
// without touching enhancement paths (even with a library-level Douban switch).
func TestMediaInfoKeeperScrapeEpisodesEnhancementGate(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler
	token := loginAdmin(t, h)

	var seasonHits atomic.Int32
	var episodeGroupHits atomic.Int32
	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tv/555/season/1":
			seasonHits.Add(1)
			_, _ = w.Write([]byte(`{
				"id": 1, "name": "普通季名", "overview": "普通季简介", "season_number": 1,
				"episodes": [
					{"id": 1, "episode_number": 1, "name": "普通集名", "overview": "普通集简介", "air_date": "2024-01-02", "still_path": "/plain.jpg"}
				]
			}`))
		case "/tv/episode_group/eg-001":
			episodeGroupHits.Add(1)
			w.WriteHeader(http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockTMDB.Close()

	if err := srv.Scraper.SaveConfig(scraper.TMDBConfig{
		APIKey:       "test-key",
		APIBaseURL:   mockTMDB.URL,
		ImageBaseURL: mockTMDB.URL,
		Language:     "zh-CN",
	}); err != nil {
		t.Fatalf("save TMDB config: %v", err)
	}
	if _, err := srv.Scraper.SaveEnhanceConfig(scraper.EnhanceConfig{
		MaxConcurrentCount:           2,
		EnableMovieDbEpisodeGroup:    true,
		EnableLocalEpisodeGroup:      true,
		EnableMissingEpisodesEnhance: true,
		EnableDoubanRole:             false,
	}); err != nil {
		t.Fatalf("save enhance config: %v", err)
	}

	seriesDir := filepath.Join(tmp, "guard-series")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatalf("mkdir series dir: %v", err)
	}
	localEG := `{
		"id": "eg-001",
		"name": "Local Order",
		"groups": [{
			"id": "g1", "name": "增强季名", "order": 1,
			"episodes": [
				{"id": 1, "name": "增强集名", "overview": "增强集简介", "air_date": "2024-02-03", "order": 0, "still_path": "/enhanced.jpg"}
			]
		}]
	}`
	if err := os.WriteFile(filepath.Join(seriesDir, scraper.LocalEpisodeGroupFileName), []byte(localEG), 0o644); err != nil {
		t.Fatalf("write episodegroup.json: %v", err)
	}

	now := time.Now().UTC()
	lib := model.Library{
		ID: "lib-guard-tv", Name: "Guard TV", Kind: "tvshows", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["local_nfo","tmdb"],"metadata_fetcher_order":["local_nfo","tmdb"],"image_fetchers":["local_images","tmdb"],"image_fetcher_order":["local_images","tmdb"],"enable_douban_role":true}`,
		CreatedAt:           now, UpdatedAt: now,
	}
	series := model.Item{
		ID: "guard-series", LibraryID: lib.ID, Type: "Series", Name: "Guard Series",
		DirPath: seriesDir, ProviderIDsJSON: `{"Tmdb":"555","TmdbEg":"eg-001"}`,
		ScanKey: "guard-series", AddedAt: now,
	}
	season := model.Item{
		ID: "guard-season-1", LibraryID: lib.ID, SeriesID: series.ID, ParentID: series.ID,
		Type: "Season", Name: "初始季名", SeasonNum: 1, ScanKey: "guard-season-1", AddedAt: now,
	}
	episode := model.Item{
		ID: "guard-ep-1", LibraryID: lib.ID, SeriesID: series.ID, ParentID: season.ID,
		Type: "Episode", Name: "初始集名", SeasonNum: 1, EpisodeNum: 1,
		ScanKey: "guard-ep-1", AddedAt: now,
	}
	for _, row := range []any{&lib, &series, &season, &episode} {
		if err := srv.DB.Gorm.Create(row).Error; err != nil {
			t.Fatalf("seed fixture: %v", err)
		}
	}
	if !lib.EffectiveMetadataOptions().EnableDoubanRole {
		t.Fatal("library-level Douban role option fixture not active")
	}

	setMediaInfoKeeperEnabled(t, h, token, true)
	rec := doJSON(t, h, http.MethodPost, "/api/admin/items/"+series.ID+"/scrape-episodes", token, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("enabled scrape-episodes: %d %s", rec.Code, rec.Body.String())
	}
	var gotSeason model.Item
	if err := srv.DB.Gorm.Where("id = ?", season.ID).First(&gotSeason).Error; err != nil {
		t.Fatalf("reload season: %v", err)
	}
	var gotEpisode model.Item
	if err := srv.DB.Gorm.Where("id = ?", episode.ID).First(&gotEpisode).Error; err != nil {
		t.Fatalf("reload episode: %v", err)
	}
	if gotSeason.Name != "增强季名" || gotEpisode.Name != "增强集名" || gotEpisode.Overview != "增强集简介" {
		t.Fatalf("enabled scrape-episodes should use local episode group enhancement, season=%q episode=%q overview=%q", gotSeason.Name, gotEpisode.Name, gotEpisode.Overview)
	}
	if seasonHits.Load() != 0 || episodeGroupHits.Load() != 0 {
		t.Fatalf("enabled local episode group should not hit TMDB season/group API, seasonHits=%d groupHits=%d", seasonHits.Load(), episodeGroupHits.Load())
	}

	setMediaInfoKeeperEnabled(t, h, token, false)
	rec = doJSON(t, h, http.MethodPost, "/api/admin/items/"+series.ID+"/scrape-episodes", token, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("disabled scrape-episodes should still run plain season scrape: %d %s", rec.Code, rec.Body.String())
	}
	if err := srv.DB.Gorm.Where("id = ?", season.ID).First(&gotSeason).Error; err != nil {
		t.Fatalf("reload season after disable: %v", err)
	}
	if err := srv.DB.Gorm.Where("id = ?", episode.ID).First(&gotEpisode).Error; err != nil {
		t.Fatalf("reload episode after disable: %v", err)
	}
	if gotSeason.Name != "普通季名" || gotEpisode.Name != "普通集名" || gotEpisode.Overview != "普通集简介" {
		t.Fatalf("disabled scrape-episodes should only run plain season scraping, season=%q episode=%q overview=%q", gotSeason.Name, gotEpisode.Name, gotEpisode.Overview)
	}
	if seasonHits.Load() == 0 {
		t.Fatal("disabled scrape-episodes should have fetched plain TMDB /tv/555/season/1")
	}
	if srv.Scraper.EnhanceEnabled() || srv.Scraper.EffectiveEnhanceConfig().EnableDoubanRole {
		t.Fatal("scraper enhance runtime must remain disabled with library-level Douban switch configured")
	}
	roles, err := srv.Scraper.EnhanceItemDoubanRoles(context.Background(), &series)
	if err != nil || roles != 0 {
		t.Fatalf("disabled Douban role enhancement with library-level switch should be a no-op, roles=%d err=%v", roles, err)
	}
}
