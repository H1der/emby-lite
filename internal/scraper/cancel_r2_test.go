package scraper

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestScrapeSeriesEpisodesAbortsMidwayOnDisableAndCancel(t *testing.T) {
	db := openPhase3TestDB(t)
	seriesDir := t.TempDir()
	svc := NewService(db)
	svc.SetDataDir(t.TempDir())

	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/tv/episode_group/eg-r2" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{
			"id": "eg-r2",
			"name": "DVD Order",
			"groups": [{
				"id": "g1", "name": "第一季", "order": 1,
				"episodes": [
					{"id": 1, "name": "新标题一", "overview": "o1", "air_date": "2024-01-01", "order": 0},
					{"id": 2, "name": "新标题二", "overview": "o2", "air_date": "2024-01-08", "order": 1}
				]
			}]
		}`))
	}))
	defer mockTMDB.Close()

	_ = svc.SaveConfig(TMDBConfig{APIKey: "k", APIBaseURL: mockTMDB.URL, Language: "zh-CN"})
	if _, err := svc.SaveEnhanceConfig(EnhanceConfig{
		MaxConcurrentCount:        1,
		EnableMovieDbEpisodeGroup: true,
		EnableLocalEpisodeGroup:   false,
	}); err != nil {
		t.Fatalf("SaveEnhanceConfig: %v", err)
	}

	now := time.Now().UTC()
	lib := model.Library{ID: "lib-r2-tv", Name: "TV", Kind: "tvshows", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	ser := model.Item{
		ID:              "ser-r2-tv",
		LibraryID:       lib.ID,
		Type:            "Series",
		Name:            "测试番剧",
		DirPath:         seriesDir,
		ProviderIDsJSON: `{"Tmdb":"555","TmdbEg":"eg-r2"}`,
		ScanKey:         "ser-r2-tv",
		AddedAt:         now,
	}
	ep1 := model.Item{ID: "ep-r2-1", LibraryID: lib.ID, SeriesID: ser.ID, Type: "Episode", Name: "第 1 集", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep-r2-1", AddedAt: now}
	ep2 := model.Item{ID: "ep-r2-2", LibraryID: lib.ID, SeriesID: ser.ID, Type: "Episode", Name: "第 2 集", SeasonNum: 1, EpisodeNum: 2, ScanKey: "ep-r2-2", AddedAt: now}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatalf("create lib: %v", err)
	}
	if err := db.Gorm.Create(&ser).Error; err != nil {
		t.Fatalf("create series: %v", err)
	}
	if err := db.Gorm.Create(&ep1).Error; err != nil {
		t.Fatalf("create ep1: %v", err)
	}
	if err := db.Gorm.Create(&ep2).Error; err != nil {
		t.Fatalf("create ep2: %v", err)
	}

	var enabled atomic.Bool
	enabled.Store(true)
	svc.SetEnhanceEnabledGate(func() bool { return enabled.Load() })

	entered := make(chan struct{})
	release := make(chan struct{})
	var once atomic.Bool
	svc.testHookAfterEpisodeWrite = func(id string) {
		if id == ep1.ID && once.CompareAndSwap(false, true) {
			close(entered)
			<-release
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		n, err := svc.ScrapeSeriesEpisodes(ctx, &ser, false)
		done <- result{n: n, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("episode write hook was not reached")
	}

	// Simulate plugin disable: cancel the task context and close the gate.
	enabled.Store(false)
	cancel()
	close(release)

	select {
	case res := <-done:
		if !errors.Is(res.err, context.Canceled) && !errors.Is(res.err, context.DeadlineExceeded) {
			t.Fatalf("expected cancellation error after disable mid-series, got %v", res.err)
		}
		if res.n != 1 {
			t.Fatalf("expected only first episode to be updated before abort, got %d", res.n)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ScrapeSeriesEpisodes did not abort after disable/cancel")
	}

	var fresh2 model.Item
	if err := db.Read().Where("id = ?", ep2.ID).First(&fresh2).Error; err != nil {
		t.Fatalf("reload ep2: %v", err)
	}
	if fresh2.Name != "第 2 集" {
		t.Fatalf("second episode was updated after cancellation: %q", fresh2.Name)
	}
	var fresh1 model.Item
	if err := db.Read().Where("id = ?", ep1.ID).First(&fresh1).Error; err != nil {
		t.Fatalf("reload ep1: %v", err)
	}
	if fresh1.Name != "新标题一" {
		t.Fatalf("first episode should have been updated before abort, got %q", fresh1.Name)
	}

	// Fast re-enable must not let the retired invocation resume writing.
	enabled.Store(true)
	time.Sleep(50 * time.Millisecond)
	if err := db.Read().Where("id = ?", ep2.ID).First(&fresh2).Error; err != nil {
		t.Fatalf("reload ep2 after re-enable: %v", err)
	}
	if fresh2.Name != "第 2 集" {
		t.Fatalf("retired task resumed writing after re-enable: %q", fresh2.Name)
	}
}
