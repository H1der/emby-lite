package scraper

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func openPhase3TestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.Open(&config.Config{
		Database: config.DatabaseConfig{
			Type:       "sqlite",
			SQLitePath: filepath.Join(t.TempDir(), "p3.db"),
		},
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestTMDBChineseFallbackOriginalPosterAndDoubanRoles(t *testing.T) {
	db := openPhase3TestDB(t)
	svc := NewService(db)
	svc.SetDataDir(t.TempDir())

	mockAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/movie/101":
			switch r.URL.Query().Get("language") {
			case "zh-CN":
				_, _ = w.Write([]byte(`{
					"id": 101,
					"imdb_id": "tt0371746",
					"original_language": "en",
					"title": "Iron Man",
					"original_title": "Iron Man",
					"overview": "English plot only",
					"poster_path": "/cn-poster.jpg",
					"credits": {"cast": [{"id": 3223, "name": "Robert Downey Jr.", "character": "Tony Stark / Iron Man"}]}
				}`))
			case "zh-TW":
				_, _ = w.Write([]byte(`{
					"id": 101,
					"imdb_id": "tt0371746",
					"original_language": "en",
					"title": "鋼鐵人",
					"overview": "億萬富豪東尼史塔克打造裝甲。",
					"poster_path": "/tw-poster.jpg"
				}`))
			default:
				_, _ = w.Write([]byte(`{"id":101,"title":"Iron Man","overview":""}`))
			}
		case "/movie/101/images":
			_, _ = w.Write([]byte(`{
				"posters": [
					{"file_path": "/zh-poster.jpg", "iso_639_1": "zh", "vote_count": 50, "vote_average": 8.0},
					{"file_path": "/orig-en-poster.jpg", "iso_639_1": "en", "vote_count": 120, "vote_average": 8.5}
				]
			}`))
		case "/movie/102":
			_, _ = w.Write([]byte(`{
				"id": 102,
				"original_language": "en",
				"title": "No Chinese",
				"overview": "Pure English synopsis only"
			}`))
		case "/v2/movie/imdb/tt0371746":
			_, _ = w.Write([]byte(`{"id": "https://api.douban.com/v2/movie/1432146"}`))
		case "/api/v2/movie/1432146/celebrities":
			_, _ = w.Write([]byte(`{
				"actors": [
					{"name": "小罗伯特·唐尼", "latin_name": "Robert Downey Jr.", "character": "饰 钢铁侠 Tony Stark"}
				]
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockAPI.Close()

	svc.SetDoubanBaseForTesting(mockAPI.URL)
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:       "test-key",
		APIBaseURL:   mockAPI.URL,
		ImageBaseURL: "https://image.tmdb.org/t/p",
		Language:     "zh-CN",
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if _, err := svc.SaveEnhanceConfig(EnhanceConfig{
		MaxConcurrentCount:             3,
		EnableAlternativeTitleFallback: true,
		FallbackLanguages:              []string{"zh-SG", "zh-TW"},
		BlockNonFallbackLanguage:       true,
		EnableOriginalPoster:           true,
		EnableDoubanRole:               true,
	}); err != nil {
		t.Fatalf("SaveEnhanceConfig: %v", err)
	}

	now := time.Now().UTC()
	lib := model.Library{ID: "lib1", Name: "Movies", Kind: "movies", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	m1 := model.Item{ID: "m1", LibraryID: "lib1", Type: "Movie", Name: "Iron Man", ScanKey: "m1", AddedAt: now}
	m2 := model.Item{ID: "m2", LibraryID: "lib1", Type: "Movie", Name: "No Chinese", ScanKey: "m2", AddedAt: now}
	db.Gorm.Create(&lib)
	db.Gorm.Create(&m1)
	db.Gorm.Create(&m2)

	// 1. Movie 101: zh-CN has English title/overview -> falls back to zh-TW, picks orig-en poster, and Douban fills Chinese role!
	if err := svc.ApplyTMDBMatch(context.Background(), &m1, "movie", 101); err != nil {
		t.Fatalf("ApplyTMDBMatch 101: %v", err)
	}
	if m1.Name != "鋼鐵人" || !ContainsChinese(m1.Overview) {
		t.Fatalf("expected zh-TW fallback title/overview, got name=%q overview=%q", m1.Name, m1.Overview)
	}
	var img model.ItemImage
	db.Read().Where("item_id = ? AND kind = 'Primary'", "m1").First(&img)
	if img.SourceRef != "https://image.tmdb.org/t/p/w780/orig-en-poster.jpg" {
		t.Fatalf("expected original-language poster, got %q", img.SourceRef)
	}
	var ip model.ItemPerson
	db.Read().Where("item_id = ? AND role_type = 'Actor'", "m1").First(&ip)
	if ip.RoleName != "钢铁侠" {
		t.Fatalf("expected Douban cleaned Chinese role '钢铁侠', got %q", ip.RoleName)
	}
	if parseProviderIDsMap(m1.ProviderIDsJSON)["douban"] != "1432146" {
		t.Fatalf("expected Douban provider ID persisted, got %s", m1.ProviderIDsJSON)
	}

	// 2. Movie 102: no Chinese in any fallback -> BlockNonFallbackLanguage blanks overview!
	if err := svc.ApplyTMDBMatch(context.Background(), &m2, "movie", 102); err != nil {
		t.Fatalf("ApplyTMDBMatch 102: %v", err)
	}
	if m2.Overview != "" {
		t.Fatalf("expected English overview blocked, got %q", m2.Overview)
	}
}

func TestEpisodeGroupMissingEpisodesAndRecentRefresh(t *testing.T) {
	db := openPhase3TestDB(t)
	dataDir := t.TempDir()
	seriesDir := t.TempDir()
	svc := NewService(db)
	svc.SetDataDir(dataDir)

	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/tv/episode_group/eg-001":
			_, _ = w.Write([]byte(`{
				"id": "eg-001",
				"name": "DVD Order",
				"groups": [
					{
						"id": "g1",
						"name": "第一季",
						"order": 1,
						"episodes": [
							{"id": 1, "name": "第一话：启程", "overview": "旅程开始", "air_date": "2024-01-01", "order": 0, "still_path": "/s1e1.jpg"},
							{"id": 2, "name": "第二话：相遇", "overview": "遇见伙伴", "air_date": "2024-01-08", "order": 1, "still_path": "/s1e2.jpg"},
							{"id": 3, "name": "第三话：未播", "overview": "预告", "air_date": "2099-01-01", "order": 2}
						]
					}
				]
			}`))
		case "/tv/555":
			_, _ = w.Write([]byte(`{
				"id": 555,
				"name": "测试番剧",
				"overview": "完结剧集简介",
				"status": "Ended",
				"first_air_date": "2026-12-03"
			}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockTMDB.Close()

	_ = svc.SaveConfig(TMDBConfig{APIKey: "k", APIBaseURL: mockTMDB.URL, Language: "zh-CN"})
	_, _ = svc.SaveEnhanceConfig(EnhanceConfig{
		MaxConcurrentCount:           2,
		EnableMovieDbEpisodeGroup:    true,
		EnableLocalEpisodeGroup:      true,
		EnableMissingEpisodesEnhance: true,
	})

	now := time.Now().UTC()
	lib := model.Library{ID: "lib-tv", Name: "TV", Kind: "tvshows", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	ser := model.Item{
		ID:              "ser1",
		LibraryID:       "lib-tv",
		Type:            "Series",
		Name:            "测试番剧",
		Status:          "Returning Series",
		DirPath:         seriesDir,
		ProviderIDsJSON: `{"Tmdb":"555","TmdbEg":"eg-001"}`,
		ScanKey:         "ser1",
		AddedAt:         now,
	}
	ep1 := model.Item{ID: "ep1", LibraryID: "lib-tv", SeriesID: "ser1", Type: "Episode", Name: "第 1 集", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep1", AddedAt: now}
	oldMovie := model.Item{ID: "oldm", LibraryID: "lib-tv", Type: "Movie", Name: "Old Classic", PremiereDate: "1995-05-01", ScanKey: "oldm", AddedAt: now}
	db.Gorm.Create(&lib)
	db.Gorm.Create(&ser)
	db.Gorm.Create(&ep1)
	db.Gorm.Create(&oldMovie)

	// 1. Missing episodes (aired only -> E2; with unaired -> E2 + E3)
	missingAired, err := svc.FindMissingEpisodesForSeries(context.Background(), &ser, false)
	if err != nil || len(missingAired) != 1 || missingAired[0].EpisodeNumber != 2 {
		t.Fatalf("expected 1 aired missing episode (E2), got %+v err=%v", missingAired, err)
	}
	missingAll, err := svc.FindMissingEpisodesForSeries(context.Background(), &ser, true)
	if err != nil || len(missingAll) != 2 {
		t.Fatalf("expected 2 missing episodes with unaired, got %+v err=%v", missingAll, err)
	}

	// Local episodegroup.json should have been written to seriesDir!
	egFile := filepath.Join(seriesDir, LocalEpisodeGroupFileName)
	rawEG, err := os.ReadFile(egFile)
	if err != nil {
		t.Fatalf("expected local episodegroup.json written to %s: %v", egFile, err)
	}
	var parsedEG TMDBEpisodeGroup
	if err := json.Unmarshal(rawEG, &parsedEG); err != nil || parsedEG.ID != "eg-001" {
		t.Fatalf("invalid local episodegroup.json: %v", err)
	}

	// 2. RefreshRecentMetadata: skips oldMovie via premiere date filter, refreshes ser1 -> status becomes Ended -> refreshes ep1 via episode group!
	stats, err := svc.RefreshRecentMetadata(context.Background(), RecentRefreshConfig{
		Days:                           7,
		Mode:                           RefreshModeReplace,
		EnablePremiereDateFilter:       true,
		RefreshCompletedSeriesEpisodes: true,
	}, nil)
	if err != nil {
		t.Fatalf("RefreshRecentMetadata: %v", err)
	}
	if stats.Refreshed != 1 || stats.EpisodesRefreshed != 1 || stats.Skipped != 1 {
		t.Fatalf("unexpected recent refresh stats: %+v", stats)
	}
	var freshEp1 model.Item
	db.Read().Where("id = ?", "ep1").First(&freshEp1)
	if freshEp1.Name != "第一话：启程" {
		t.Fatalf("expected ep1 updated from episode group, got %q", freshEp1.Name)
	}
}
