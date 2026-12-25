package scraper

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func newProtectedTMDBImageOnlyFixture(t *testing.T, itemID, providerIDs string, requests *atomic.Int32, respond http.HandlerFunc) (*Service, *database.DB, model.Item) {
	t.Helper()
	svc, db, _ := newStage2ATestService(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests != nil {
			requests.Add(1)
		}
		if respond != nil {
			respond(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"status_message":"forced offline"}`))
	}))
	t.Cleanup(server.Close)
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:        "test-api-key",
		APIBaseURL:    server.URL,
		ImageBaseURL:  server.URL + "/img",
		Language:      "zh-CN",
		AutoThreshold: 75,
		WriteNFO:      true,
	}); err != nil {
		t.Fatal(err)
	}
	libID := "lib-" + itemID
	createStage2ALibrary(t, db, libID, model.LibraryMetadataOptions{
		MetadataFetchers:     []string{},
		MetadataFetcherOrder: []string{},
		ImageFetchers:        []string{model.FetcherTMDB},
		ImageFetcherOrder:    []string{model.FetcherTMDB},
	})
	item := createStage2AMovie(t, db, model.Item{
		ID:              itemID,
		LibraryID:       libID,
		Name:            "保留原始标题",
		OriginalName:    "保留原始原名",
		Overview:        "保留原始简介",
		ProviderIDsJSON: providerIDs,
	})
	for _, img := range []model.ItemImage{
		{ID: itemID + "-Primary-0", ItemID: item.ID, Kind: "Primary", IndexNum: 0, SourceType: "upload", SourceRef: "uploaded-poster.png"},
		{ID: itemID + "-Backdrop-0", ItemID: item.ID, Kind: "Backdrop", IndexNum: 0, SourceType: "upload", SourceRef: "uploaded-bg.png"},
	} {
		img := img
		if err := db.Gorm.Create(&img).Error; err != nil {
			t.Fatal(err)
		}
	}
	return svc, db, item
}

func TestTMDBImageOnlyProtectedNoIDSkipsThumbWithZeroRequestsAndNoQueue(t *testing.T) {
	var requests atomic.Int32
	svc, db, item := newProtectedTMDBImageOnlyFixture(
		t,
		"tmdb-protected-no-id",
		`{}`,
		&requests,
		func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"images":{"base_url":"https://image.tmdb.org/t/p/"},"page":1,"results":[],"total_results":0,"total_pages":0}`))
		},
	)
	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "skipped" {
		t.Fatalf("ScrapeItem outcome=%q err=%v, want skipped", outcome, err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("expected zero TMDB requests for protected supported images, got %d", n)
	}
	var queueCount int64
	if err := db.Gorm.Model(&model.ScrapeMatchQueue{}).Where("item_id = ?", item.ID).Count(&queueCount).Error; err != nil {
		t.Fatal(err)
	}
	if queueCount != 0 {
		t.Fatalf("protected no-ID item created %d match queue rows", queueCount)
	}
}

func TestTMDBImageOnlyProtectedKnownIDUpstreamOfflineReturnsSkipped(t *testing.T) {
	var requests atomic.Int32
	svc, db, item := newProtectedTMDBImageOnlyFixture(
		t,
		"tmdb-protected-offline",
		`{"TMDB":"888"}`,
		&requests,
		nil,
	)
	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "skipped" {
		t.Fatalf("ScrapeItem outcome=%q err=%v, want skipped without TMDB requests", outcome, err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("expected zero TMDB requests while upstream is offline, got %d", n)
	}
	var queueCount int64
	if err := db.Gorm.Model(&model.ScrapeMatchQueue{}).Where("item_id = ?", item.ID).Count(&queueCount).Error; err != nil {
		t.Fatal(err)
	}
	if queueCount != 0 {
		t.Fatalf("protected known-ID item created %d match queue rows", queueCount)
	}
}

func TestTMDBImageOnlyProtectedZeroWritePreservesPendingQueue(t *testing.T) {
	var requests atomic.Int32
	svc, db, item := newProtectedTMDBImageOnlyFixture(
		t,
		"tmdb-protected-pending",
		`{"TMDB":"888"}`,
		&requests,
		nil,
	)
	const candidates = `[{"provider":"tmdb","provider_id":"888","title":"Protected Movie","score":100}]`
	queue := model.ScrapeMatchQueue{
		ID:             "q-pending-protected",
		ItemID:         item.ID,
		LibraryID:      item.LibraryID,
		ItemType:       "Movie",
		ItemName:       item.Name,
		ItemYear:       item.Year,
		Status:         "pending",
		Provider:       "tmdb",
		ExternalID:     "888",
		BestScore:      95,
		CandidatesJSON: candidates,
	}
	if err := db.Gorm.Create(&queue).Error; err != nil {
		t.Fatal(err)
	}
	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "skipped" {
		t.Fatalf("ScrapeItem outcome=%q err=%v, want skipped", outcome, err)
	}
	if n := requests.Load(); n != 0 {
		t.Fatalf("expected zero TMDB requests for protected pending item, got %d", n)
	}
	var got model.ScrapeMatchQueue
	if err := db.Gorm.Where("item_id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.ID != queue.ID || got.Status != "pending" || got.Provider != "tmdb" || got.ExternalID != "888" || got.BestScore != 95 || got.CandidatesJSON != candidates {
		t.Fatalf("pending queue mutated after zero-write scrape: %+v", got)
	}
	var queueCount int64
	if err := db.Gorm.Model(&model.ScrapeMatchQueue{}).Where("item_id = ?", item.ID).Count(&queueCount).Error; err != nil {
		t.Fatal(err)
	}
	if queueCount != 1 {
		t.Fatalf("pending queue item has %d queue rows, want 1", queueCount)
	}
}
