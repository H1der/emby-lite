package server_test

import (
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/discovery"
	"emby-lite/internal/model"
)

func TestPhase4EnhancementsCrossLibDeepDeleteLogsAndDiscovery(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	// 1. Setup primary admin and a restricted user (access to libA only).
	setupResp := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Phase4 Test",
	})
	if setupResp.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d", setupResp.Code)
	}
	adminLogin := decodeObject(t, doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	}).Body.Bytes())
	adminToken := adminLogin["AccessToken"].(string)
	adminID := adminLogin["User"].(map[string]any)["Id"].(string)

	// Seed two movie libraries + one TV library + restricted user with libA only.
	now := time.Now().UTC()
	libARoot := filepath.Join(tmp, "libA")
	libBRoot := filepath.Join(tmp, "libB")
	movieADir := filepath.Join(libARoot, "Interstellar (2014)")
	_ = os.MkdirAll(movieADir, 0o755)
	_ = os.MkdirAll(libBRoot, 0o755)
	movieAFile := filepath.Join(movieADir, "Interstellar.mkv")
	movieANFO := filepath.Join(movieADir, "Interstellar.nfo")
	movieBFile := filepath.Join(libBRoot, "Interstellar.1080p.mkv")
	_ = os.WriteFile(movieAFile, []byte("4k-data"), 0o644)
	_ = os.WriteFile(movieANFO, []byte("<movie/>"), 0o644)
	_ = os.WriteFile(movieBFile, []byte("1080p-data"), 0o644)

	libAPaths, _ := json.Marshal([]string{libARoot})
	libBPaths, _ := json.Marshal([]string{libBRoot})
	srv.DB.Gorm.Create(&model.Library{ID: "libA", Name: "4K电影", Kind: "movies", PathsJSON: string(libAPaths), SortOrder: 1, ShowInMyMedia: true, CreatedAt: now, UpdatedAt: now})
	srv.DB.Gorm.Create(&model.Library{ID: "libB", Name: "1080p电影", Kind: "movies", PathsJSON: string(libBPaths), SortOrder: 2, ShowInMyMedia: true, CreatedAt: now, UpdatedAt: now})
	srv.DB.Gorm.Create(&model.Library{ID: "libTV", Name: "剧集", Kind: "tvshows", PathsJSON: "[]", SortOrder: 3, ShowInMyMedia: true, CreatedAt: now, UpdatedAt: now})

	createUserResp := doJSON(t, h, http.MethodPost, "/api/admin/users", adminToken, map[string]any{
		"username":    "guest",
		"password":    "GuestPass123!",
		"is_admin":    false,
		"library_ids": []string{"libA", "libTV"},
	})
	if createUserResp.Code != http.StatusCreated && createUserResp.Code != http.StatusOK {
		t.Fatalf("create guest user failed: %d %s", createUserResp.Code, createUserResp.Body.String())
	}
	guestLogin := decodeObject(t, doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "guest",
		"Pw":       "GuestPass123!",
	}).Body.Bytes())
	guestToken := guestLogin["AccessToken"].(string)
	guestID := guestLogin["User"].(map[string]any)["Id"].(string)

	// Seed Movie in libA and peer Movie in libB with same TMDB ID.
	srv.DB.Gorm.Create(&model.Item{
		ID: "movA", LibraryID: "libA", Type: "Movie", Name: "星际穿越", OriginalName: "Interstellar",
		SortName: "星际穿越", PinyinInitials: "xjcy", ProviderIDsJSON: `{"Tmdb":"157336"}`,
		DirPath: movieADir, ScanKey: "sk-movA", AddedAt: now,
	})
	srv.DB.Gorm.Create(&model.MediaSource{
		ID: "srcA", ItemID: "movA", SourceType: "local", Path: movieAFile,
		Width: 3840, Height: 2160, Bitrate: 40_000_000, Container: "mkv", VideoCodec: "hevc",
		ProbeJSON: `[{"Index":0,"Type":"Video","Codec":"hevc","Width":3840,"Height":2160,"BitRate":40000000}]`,
	})
	srv.DB.Gorm.Create(&model.Item{
		ID: "movB", LibraryID: "libB", Type: "Movie", Name: "星际穿越", OriginalName: "Interstellar",
		SortName: "星际穿越", PinyinInitials: "xjcy", ProviderIDsJSON: `{"Tmdb":"157336"}`,
		DirPath: libBRoot, ScanKey: "sk-movB", AddedAt: now,
	})
	srv.DB.Gorm.Create(&model.MediaSource{
		ID: "srcB", ItemID: "movB", SourceType: "local", Path: movieBFile,
		Width: 1920, Height: 1080, Bitrate: 12_000_000, Container: "mkv", VideoCodec: "h264",
		ProbeJSON: `[{"Index":0,"Type":"Video","Codec":"h264","Width":1920,"Height":1080,"BitRate":12000000}]`,
	})

	// Seed People on movA: 1 Actor with local thumb, 1 Actor without thumb, 1 Director with thumb.
	actorImg := filepath.Join(tmp, "actor.jpg")
	_ = os.WriteFile(actorImg, []byte{0xff, 0xd8, 0xff, 0xd9}, 0o644)
	srv.DB.Gorm.Create(&model.Person{ID: "p-actor-img", Name: "Matthew", TMDBID: "10297", ThumbPath: actorImg})
	srv.DB.Gorm.Create(&model.Person{ID: "p-actor-noimg", Name: "NoImgActor", TMDBID: "99999", ThumbPath: ""})
	srv.DB.Gorm.Create(&model.Person{ID: "p-dir", Name: "Nolan", TMDBID: "525", ThumbPath: actorImg})
	srv.DB.Gorm.Create(&model.Person{ID: "p-dir-dup", Name: "Christopher Nolan", TMDBID: "525", ThumbPath: ""})
	srv.DB.Gorm.Create(&model.ItemPerson{ItemID: "movA", PersonID: "p-actor-img", RoleType: "Actor", RoleName: "Cooper", SortIdx: 0})
	srv.DB.Gorm.Create(&model.ItemPerson{ItemID: "movA", PersonID: "p-actor-noimg", RoleType: "Actor", RoleName: "Extra", SortIdx: 1})
	srv.DB.Gorm.Create(&model.ItemPerson{ItemID: "movA", PersonID: "p-dir", RoleType: "Director", SortIdx: 2})
	srv.DB.Gorm.Create(&model.ItemPerson{ItemID: "movB", PersonID: "p-dir-dup", RoleType: "Director", SortIdx: 0})

	// Seed TV Series with Backdrop + 2 episodes (E1 played, E2 unplayed) + IntroMarker on E1.
	backdropFile := filepath.Join(tmp, "backdrop.jpg")
	_ = os.WriteFile(backdropFile, []byte{0xff, 0xd8, 0xff, 0xd9}, 0o644)
	srv.DB.Gorm.Create(&model.Item{ID: "ser1", LibraryID: "libTV", Type: "Series", Name: "测试剧", IsFolder: true, ScanKey: "sk-ser1", AddedAt: now})
	srv.DB.Gorm.Create(&model.ItemImage{ID: "img-ser1-bg", ItemID: "ser1", Kind: "Backdrop", IndexNum: 0, SourceType: "local", SourceRef: backdropFile, Tag: "bgtag"})
	srv.DB.Gorm.Create(&model.Item{ID: "ep1", LibraryID: "libTV", SeriesID: "ser1", Type: "Episode", Name: "E01", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 2400 * 10_000_000, ScanKey: "sk-ep1", AddedAt: now})
	srv.DB.Gorm.Create(&model.Item{ID: "ep2", LibraryID: "libTV", SeriesID: "ser1", Type: "Episode", Name: "E02", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 2400 * 10_000_000, ScanKey: "sk-ep2", AddedAt: now})
	srv.DB.Gorm.Create(&model.MediaSource{ID: "src-ep1", ItemID: "ep1", SourceType: "local", Path: movieBFile, Width: 1920, Height: 1080, Bitrate: 8_000_000, Container: "mkv", VideoCodec: "h264"})
	srv.DB.Gorm.Create(&model.UserData{UserID: adminID, ItemID: "ep1", Played: true, UpdatedAt: now})
	srv.DB.Gorm.Create(&model.IntroMarker{ID: "mk-ep1", SeriesID: "ser1", SeasonNum: 1, ItemID: "ep1", IntroStartTicks: 10 * 10_000_000, IntroEndTicks: 90 * 10_000_000, CreditsStartTicks: 2200 * 10_000_000, Source: "manual"})

	// 2. Enable Phase 4 enhancements via admin API.
	putCfg := doJSON(t, h, http.MethodPut, "/api/admin/enhance/config", adminToken, map[string]any{
		"enable_playback_mediasource_name":           true,
		"enable_intro_marker_cards":                  true,
		"enable_episode_backdrop_fallback":           true,
		"enable_episode_image_aspect_ratio_optimize": true,
		"hide_person_no_image":                       true,
		"hide_person_preference":                     []string{"no_image", "actor_only"},
		"enable_pinyin_sort_name":                    true,
		"enable_series_total_episode_count":          true,
		"enforce_library_order":                      true,
		"exclude_original_title_from_search":         true,
		"search_scope":                               []string{"Movie", "Series"},
		"merge_multi_version":                        true,
		"merge_movies_scope":                         "global",
		"merge_series_scope":                         "global",
		"enable_deep_delete":                         false,
	})
	if putCfg.Code != http.StatusOK {
		t.Fatalf("PUT enhance config failed: %d %s", putCfg.Code, putCfg.Body.String())
	}

	// 3. Cross-library virtual merge + beautified source names:
	// Admin sees 2 versions (4K + 1080p); guest (libA only) sees ONLY 1 version!
	pbAdmin := decodeObject(t, doJSON(t, h, http.MethodPost, "/emby/Items/movA/PlaybackInfo", adminToken, map[string]any{"IsPlayback": false}).Body.Bytes())
	adminSources := pbAdmin["MediaSources"].([]any)
	if len(adminSources) != 2 {
		t.Fatalf("expected admin to see 2 cross-library versions, got %d", len(adminSources))
	}
	firstName := adminSources[0].(map[string]any)["Name"].(string)
	if firstName != "4K - 40 Mbps" {
		t.Fatalf("expected beautified source name '4K - 40 Mbps', got %q", firstName)
	}

	pbGuest := decodeObject(t, doJSON(t, h, http.MethodPost, "/emby/Items/movA/PlaybackInfo", guestToken, map[string]any{"IsPlayback": false}).Body.Bytes())
	guestSources := pbGuest["MediaSources"].([]any)
	if len(guestSources) != 1 {
		t.Fatalf("restricted guest must ONLY see 1 version (libA), got %d", len(guestSources))
	}

	// 4. Intro marker cards in PlaybackInfo (non-playback vs playback).
	// Strongly-typed clients (e.g. Yamby) pass IsPlayback=false even on playback info fetch and
	// require non-nullable MediaStream flags (IsDefault/IsForced/etc.) on every MediaStream entry.
	pbEpDetail := decodeObject(t, doJSON(t, h, http.MethodPost, "/emby/Items/ep1/PlaybackInfo?IsPlayback=false", adminToken, map[string]any{}).Body.Bytes())
	epStreams := pbEpDetail["MediaSources"].([]any)[0].(map[string]any)["MediaStreams"].([]any)
	foundIntroCard := false
	for _, st := range epStreams {
		m := st.(map[string]any)
		for _, flag := range []string{
			"IsDefault",
			"IsForced",
			"IsExternal",
			"IsExternalUrl",
			"IsInterlaced",
			"IsHearingImpaired",
			"IsTextSubtitleStream",
			"SupportsExternalStream",
		} {
			if _, ok := m[flag].(bool); !ok {
				t.Fatalf("MediaStream %+v missing required boolean %s", m, flag)
			}
		}
		if proto, _ := m["Protocol"].(string); proto == "" {
			t.Fatalf("MediaStream %+v missing required Protocol", m)
		}
		if m["Type"] == "Attachment" && m["DisplayTitle"] == "片头" {
			foundIntroCard = true
		}
	}
	if !foundIntroCard {
		t.Fatalf("expected Intro marker card in non-playback PlaybackInfo, got %+v", epStreams)
	}
	pbEpPlay := decodeObject(t, doJSON(t, h, http.MethodPost, "/emby/Items/ep1/PlaybackInfo", adminToken, map[string]any{"IsPlayback": true}).Body.Bytes())
	epPlayStreams := pbEpPlay["MediaSources"].([]any)[0].(map[string]any)["MediaStreams"].([]any)
	for _, st := range epPlayStreams {
		if st.(map[string]any)["Type"] == "Attachment" {
			t.Fatalf("intro marker cards must NOT appear when IsPlayback=true")
		}
	}

	// 5. Hide person no-image + actor-only on movA detail DTO.
	movDetail := decodeObject(t, doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Items/movA", adminToken, nil).Body.Bytes())
	people := movDetail["People"].([]any)
	if len(people) != 1 || people[0].(map[string]any)["Id"] != "p-actor-img" {
		t.Fatalf("expected only actor with image (p-actor-img), got %+v", people)
	}

	// 6. Episode backdrop fallback + 16:9 + Series total episode count (2 instead of 1 unplayed).
	epDetail := decodeObject(t, doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Items/ep1", adminToken, nil).Body.Bytes())
	if epDetail["PrimaryImageItemId"] != "ep1" {
		t.Fatalf("expected episode backdrop fallback PrimaryImageItemId=ep1, got %v", epDetail["PrimaryImageItemId"])
	}
	imgResp := doJSON(t, h, http.MethodGet, "/emby/Items/ep1/Images/Primary", adminToken, nil)
	if imgResp.Code != http.StatusOK {
		t.Fatalf("expected episode Primary image fallback to serve Series Backdrop (200), got %d", imgResp.Code)
	}
	serDetail := decodeObject(t, doJSON(t, h, http.MethodGet, "/emby/Users/"+adminID+"/Items/ser1", adminToken, nil).Body.Bytes())
	if int(serDetail["UserData"].(map[string]any)["UnplayedItemCount"].(float64)) != 2 {
		t.Fatalf("expected EnableSeriesTotalEpisodeCount UnplayedItemCount=2, got %v", serDetail["UserData"])
	}

	// 7. Enforce primary admin library order for guest user.
	putAdminOrder := doJSON(t, h, http.MethodPut, "/api/web/home-settings", adminToken, map[string]any{
		"ordered_views": []string{"libTV", "libA", "libB"},
	})
	if putAdminOrder.Code != http.StatusOK {
		t.Fatalf("update admin home settings failed: %d", putAdminOrder.Code)
	}
	guestViews := decodeObject(t, doJSON(t, h, http.MethodGet, "/emby/Users/"+guestID+"/Views", guestToken, nil).Body.Bytes())
	gItems := guestViews["Items"].([]any)
	if len(gItems) < 2 || gItems[0].(map[string]any)["Id"] != "libTV" || gItems[1].(map[string]any)["Id"] != "libA" {
		t.Fatalf("expected guest views to inherit primary admin order [libTV, libA], got %+v", gItems)
	}

	// 8. ExcludeOriginalTitleFromSearch: searching "Interstellar" should NOT match movA; searching "星际" should!
	searchOrig := decodeObject(t, doJSON(t, h, http.MethodGet, "/emby/Search/Hints?SearchTerm=Interstellar", adminToken, nil).Body.Bytes())
	if int(searchOrig["TotalRecordCount"].(float64)) != 0 {
		t.Fatalf("expected original title excluded from search, got %+v", searchOrig)
	}
	searchName := decodeObject(t, doJSON(t, h, http.MethodGet, "/emby/Search/Hints?SearchTerm=%E6%98%9F%E9%99%85", adminToken, nil).Body.Bytes())
	if int(searchName["TotalRecordCount"].(float64)) < 1 {
		t.Fatalf("expected Chinese title search to match, got %+v", searchName)
	}

	// 9. Controlled DeepDelete: 403 when disabled, 200 & physical deletion when enabled.
	delDenied := doJSON(t, h, http.MethodDelete, "/api/admin/items/movA?deep=true", adminToken, nil)
	if delDenied.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when deep delete disabled, got %d", delDenied.Code)
	}
	cfgNow := srv.Enhance.GetConfig()
	cfgNow.EnableDeepDelete = true
	_, _ = srv.Enhance.SaveConfig(cfgNow)
	delOK := doJSON(t, h, http.MethodDelete, "/api/admin/items/movA?deep=true", adminToken, nil)
	if delOK.Code != http.StatusOK {
		t.Fatalf("expected 200 deep delete, got %d %s", delOK.Code, delOK.Body.String())
	}
	if _, err := os.Stat(movieAFile); !os.IsNotExist(err) {
		t.Fatal("expected movieAFile to be deleted")
	}
	if _, err := os.Stat(movieADir); !os.IsNotExist(err) {
		t.Fatal("expected empty movieADir to be pruned")
	}
	if _, err := os.Stat(libARoot); err != nil {
		t.Fatal("expected libARoot to be preserved")
	}

	// 10. One-click DB maintenance endpoint enqueues task and merges duplicate people.
	maintResp := doJSON(t, h, http.MethodPost, "/api/admin/maintenance/run", adminToken, nil)
	if maintResp.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for maintenance run, got %d %s", maintResp.Code, maintResp.Body.String())
	}
	// Poll task completion briefly (fast in-memory SQLite).
	taskID := decodeObject(t, maintResp.Body.Bytes())["id"].(string)
	for i := 0; i < 40; i++ {
		st := decodeObject(t, doJSON(t, h, http.MethodGet, "/api/admin/tasks/"+taskID, adminToken, nil).Body.Bytes())
		if st["status"] == "completed" {
			break
		}
		if st["status"] == "failed" {
			t.Fatalf("maintenance task failed: %v", st["error"])
		}
		time.Sleep(50 * time.Millisecond)
	}
	var dirCount int64
	srv.DB.Gorm.Model(&model.Person{}).Where("tmdb_id = ?", "525").Count(&dirCount)
	if dirCount != 1 {
		t.Fatalf("expected duplicate person merged to 1 row, got %d", dirCount)
	}

	// 11. Logging config + Emby /System/Logs & /System/Logs/Log reverse output.
	srv.Logging.Record("INFO", "Scanner", "line-one", nil)
	srv.Logging.Record("INFO", "Scanner", "line-two", nil)
	putLog := doJSON(t, h, http.MethodPut, "/api/admin/logging/config", adminToken, map[string]any{
		"system_log_name_blacklist":               "HttpClient;",
		"enable_detailed_network_request_logging": false,
		"enable_system_log_reverse":               true,
	})
	if putLog.Code != http.StatusOK {
		t.Fatalf("PUT logging config failed: %d", putLog.Code)
	}
	logsList := doJSON(t, h, http.MethodGet, "/emby/System/Logs", adminToken, nil)
	if logsList.Code != http.StatusOK || !strings.Contains(logsList.Body.String(), "emby-lite.log") {
		t.Fatalf("GET /emby/System/Logs unexpected: %d %s", logsList.Code, logsList.Body.String())
	}
	logText := doJSON(t, h, http.MethodGet, "/emby/System/Logs/Log", adminToken, nil)
	if logText.Code != http.StatusOK || !strings.Contains(strings.Split(logText.Body.String(), "\n")[0], "line-two") {
		t.Fatalf("expected reversed log text starting with line-two, got: %d %s", logText.Code, logText.Body.String())
	}

	// 12. CustomLocalDiscoveryAddress on /System/Info/Public + UDP discovery responder.
	putProxy := doJSON(t, h, http.MethodPut, "/api/admin/netproxy/config", adminToken, map[string]any{
		"custom_local_discovery_address": "http://10.0.0.88:8096",
	})
	if putProxy.Code != http.StatusOK {
		t.Fatalf("PUT netproxy config failed: %d", putProxy.Code)
	}
	pubInfo := decodeObject(t, doJSON(t, h, http.MethodGet, "/emby/System/Info/Public", "", nil).Body.Bytes())
	if pubInfo["LocalAddress"] != "http://10.0.0.88:8096" {
		t.Fatalf("expected custom LocalAddress, got %v", pubInfo["LocalAddress"])
	}
	if err := srv.StartDiscovery("127.0.0.1:0"); err != nil {
		t.Fatalf("StartDiscovery failed: %v", err)
	}
	conn, err := net.Dial("udp4", srv.Discovery.LocalAddr())
	if err != nil {
		t.Fatalf("dial udp: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	_, _ = conn.Write([]byte(discovery.EmbyProbeMessage))
	buf := make([]byte, 1024)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read discovery reply: %v", err)
	}
	if !strings.Contains(string(buf[:n]), "http://10.0.0.88:8096") {
		t.Fatalf("unexpected UDP discovery reply: %s", string(buf[:n]))
	}
}
