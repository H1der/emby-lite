package scraper

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"emby-lite/internal/model"
)

func TestTMDBFallbackCancelDoesNotOverwriteItem(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)

	var enabled atomic.Bool
	enabled.Store(true)
	svc.SetEnhanceEnabledGate(func() bool { return enabled.Load() })

	var cancel context.CancelFunc
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/movie/101" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("language") {
		case "zh-CN":
			_, _ = w.Write([]byte(`{"id":101,"title":"After","overview":"中文简介","original_language":"en"}`))
		case "zh-HK":
			enabled.Store(false)
			if cancel != nil {
				cancel()
			}
			_, _ = w.Write([]byte(`{"id":101,"title":"After HK","overview":"中文簡介","original_language":"en"}`))
		default:
			_, _ = w.Write([]byte(`{"id":101,"title":"After","overview":"中文简介","original_language":"en"}`))
		}
	}))
	defer server.Close()

	if err := svc.SaveConfig(TMDBConfig{
		APIKey:       "test-key",
		APIBaseURL:   server.URL,
		ImageBaseURL: "https://image.tmdb.org/t/p",
		Language:     "zh-CN",
		WriteNFO:     false,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if _, err := svc.SaveEnhanceConfig(EnhanceConfig{
		MaxConcurrentCount:             1,
		EnableAlternativeTitleFallback: true,
		FallbackLanguages:              []string{"zh-HK"},
	}); err != nil {
		t.Fatalf("SaveEnhanceConfig: %v", err)
	}

	libID := "lib-p1a"
	createStage2ALibrary(t, db, libID, model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherTMDB},
		MetadataFetcherOrder: []string{model.FetcherTMDB},
		ImageFetchers:        []string{},
		ImageFetcherOrder:    []string{},
	})
	item := createStage2AMovie(t, db, model.Item{
		ID:              "movie-p1a",
		LibraryID:       libID,
		Name:            "Before",
		OriginalName:    "Before",
		Overview:        "原有简介",
		ProviderIDsJSON: `{"Tmdb":"101"}`,
	})

	ctx, cancelFn := context.WithCancel(context.Background())
	cancel = cancelFn
	defer cancelFn()

	outcome, err := svc.ScrapeItem(ctx, item.ID, true)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("ScrapeItem outcome=%q err=%v, want context.Canceled", outcome, err)
	}

	var got model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatalf("reload item: %v", err)
	}
	if got.Name != "Before" || got.OriginalName != "Before" || got.Overview != "原有简介" {
		t.Fatalf("cancelled fallback overwrote item: name=%q original=%q overview=%q", got.Name, got.OriginalName, got.Overview)
	}
}
