package scraper

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"emby-lite/internal/model"
)

func TestDecodeProviderIDsNullHandled(t *testing.T) {
	pids := decodeProviderIDsMap("null")
	if pids == nil {
		t.Fatal("decodeProviderIDsMap(null) returned nil map")
	}
	pids["MetaTube"] = "javbus:NULL-1"
	if len(pids) != 1 {
		t.Fatalf("unexpected map after assignment: %+v", pids)
	}
	merged := mergeProviderIDsJSON("null", map[string]string{"MetaTube": "javbus:NULL-1"})
	if got := decodeProviderIDsMap(merged)["MetaTube"]; got != "javbus:NULL-1" {
		t.Fatalf("merged null provider ids = %q", got)
	}

	svc, db, _ := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-stage2a", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})
	_ = svc.SaveConfig(TMDBConfig{AutoThreshold: 75})
	meta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		searchFn: func(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
			return []MetadataSearchResult{{Provider: "metatube", ProviderItemID: "javbus:NULL-1", Title: "NULL-1", Number: "NULL-1", Year: 2024}}, nil
		},
		fetchFn: func(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
			return &MetadataResult{Provider: "metatube", ProviderItemID: req.ProviderItemID, Title: "NULL-1", Overview: "null ids ok"}, nil
		},
	}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatal(err)
	}
	item := createStage2AMovie(t, db, model.Item{
		ID:              "item-null-pids",
		LibraryID:       "lib-stage2a",
		Name:            "NULL-1",
		Year:            2024,
		ProviderIDsJSON: "null",
	})
	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItem outcome=%q err=%v", outcome, err)
	}
	var got model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if decodeProviderIDsMap(got.ProviderIDsJSON)["MetaTube"] != "javbus:NULL-1" {
		t.Fatalf("saved provider ids = %q", got.ProviderIDsJSON)
	}
}

func TestCanScrapeLibraryUsesMetaTubeWhenNoTMDB(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-meta", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})
	if svc.CanScrapeLibrary("lib-meta") {
		t.Fatal("library should not be scannable before MetaTube provider is registered")
	}
	meta := &stage2aMetadataProvider{id: model.FetcherMetaTube, available: true}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatal(err)
	}
	if !svc.CanScrapeLibrary("lib-meta") {
		t.Fatal("pure MetaTube library with available plugin should be scannable without TMDB credentials")
	}
	meta.setAvailable(false)
	if svc.CanScrapeLibrary("lib-meta") {
		t.Fatal("unavailable MetaTube plugin must not make library scannable")
	}

	createStage2ALibrary(t, db, "lib-img-meta", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{},
		MetadataFetcherOrder: []string{},
		ImageFetchers:        []string{model.FetcherMetaTube},
		ImageFetcherOrder:    []string{model.FetcherMetaTube},
	})
	if svc.CanScrapeLibrary("lib-img-meta") {
		t.Fatal("image-only MetaTube library needs registered image provider")
	}
	img := &stage2aImageProvider{id: model.FetcherMetaTube, available: true}
	if err := svc.RegisterImageProvider(img); err != nil {
		t.Fatal(err)
	}
	if !svc.CanScrapeLibrary("lib-img-meta") {
		t.Fatal("image-only MetaTube library with available image provider should be scannable")
	}
	img.available = false
	if svc.CanScrapeLibrary("lib-img-meta") {
		t.Fatal("unavailable MetaTube image provider must not make library scannable")
	}
	if svc.CanScrapeLibrary("missing-library") {
		t.Fatal("missing library must not be scannable")
	}
}

func TestMixedMetadataAndImageFetcherOrder(t *testing.T) {
	svc, db, tmp := newStage2ATestService(t)
	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/configuration":
			_, _ = w.Write([]byte(`{"images":{"base_url":"https://image.tmdb.org/t/p/"}}`))
		case "/search/movie":
			_, _ = w.Write([]byte(`{"results":[{"id":777,"title":"混合来源","original_title":"Mixed Source","release_date":"2024-05-01","overview":"tmdb search","poster_path":"/poster.jpg","vote_average":8.0}]}`))
		case "/movie/777":
			_, _ = w.Write([]byte(`{"id":777,"title":"混合来源","original_title":"Mixed Source","overview":"TMDB 元数据简介","release_date":"2024-05-01","poster_path":"/poster.jpg","backdrop_path":"/bg.jpg"}`))
		case "/movie/777/images":
			_, _ = w.Write([]byte(`{"posters":[],"backdrops":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockTMDB.Close()
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:        "test-key",
		APIBaseURL:    mockTMDB.URL,
		ImageBaseURL:  mockTMDB.URL + "/img",
		Language:      "zh-CN",
		AutoThreshold: 75,
	}); err != nil {
		t.Fatal(err)
	}
	createStage2ALibrary(t, db, "lib-mixed", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherTMDB},
		MetadataFetcherOrder: []string{model.FetcherTMDB},
		ImageFetchers:        []string{model.FetcherMetaTube, model.FetcherTMDB},
		ImageFetcherOrder:    []string{model.FetcherMetaTube, model.FetcherTMDB},
	})
	metaMeta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		searchFn: func(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
			return []MetadataSearchResult{{Provider: "metatube", ProviderItemID: "javbus:MIX-1", Title: "混合来源", Year: 2024}}, nil
		},
	}
	if err := svc.RegisterMetadataProvider(metaMeta); err != nil {
		t.Fatal(err)
	}
	pngData := []byte("\x89PNG\r\n\x1a\nmixed-local-primary")
	var mu sync.Mutex
	var metaKinds []string
	metaImg := &stage2aImageProvider{
		id:        model.FetcherMetaTube,
		available: true,
		fetchFn: func(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error) {
			mu.Lock()
			metaKinds = append(metaKinds, strings.ToLower(req.Kind))
			mu.Unlock()
			if strings.EqualFold(req.Kind, "primary") {
				return []ProviderImage{{Provider: "metatube", Kind: "primary", Data: pngData, ContentType: "image/png", Width: 800, Height: 1200}}, nil
			}
			return nil, nil
		},
	}
	if err := svc.RegisterImageProvider(metaImg); err != nil {
		t.Fatal(err)
	}
	item := createStage2AMovie(t, db, model.Item{
		ID:        "item-mixed",
		LibraryID: "lib-mixed",
		Name:      "混合来源",
		Year:      2024,
	})
	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItem outcome=%q err=%v", outcome, err)
	}
	var updated model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&updated).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Overview != "TMDB 元数据简介" {
		t.Fatalf("TMDB metadata not applied: %+v", updated)
	}
	var images []model.ItemImage
	if err := db.Gorm.Where("item_id = ?", item.ID).Find(&images).Error; err != nil {
		t.Fatal(err)
	}
	byKind := map[string]model.ItemImage{}
	for _, im := range images {
		byKind[im.Kind] = im
	}
	primary, ok := byKind["Primary"]
	if !ok {
		t.Fatalf("missing primary image, got %+v", images)
	}
	if primary.SourceType != "local" || !strings.HasPrefix(primary.SourceRef, filepath.Join(tmp, "data")) {
		t.Fatalf("primary should come from MetaTube local cache, got %+v", primary)
	}
	raw, err := os.ReadFile(primary.SourceRef)
	if err != nil || string(raw) != string(pngData) {
		t.Fatalf("primary bytes mismatch: %v %q", err, string(raw))
	}
	backdrop, ok := byKind["Backdrop"]
	if !ok {
		t.Fatalf("missing backdrop fallback image, got %+v", images)
	}
	if backdrop.SourceType != "remote" || !strings.Contains(backdrop.SourceRef, "bg.jpg") {
		t.Fatalf("backdrop should fall back to TMDB remote image, got %+v", backdrop)
	}
	mu.Lock()
	sawBackdropCall := false
	for _, k := range metaKinds {
		if k == "backdrop" {
			sawBackdropCall = true
		}
	}
	mu.Unlock()
	if !sawBackdropCall {
		t.Fatalf("MetaTube image provider should be attempted before TMDB for backdrop, calls=%v", metaKinds)
	}
}

func TestMetaTubeMetadataWithTMDBImageFetcher(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/movie/888":
			_, _ = w.Write([]byte(`{"id":888,"title":"TMDB Reverse","overview":"reverse","poster_path":"/reverse-poster.jpg"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockTMDB.Close()
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:        "test-key",
		APIBaseURL:    mockTMDB.URL,
		ImageBaseURL:  mockTMDB.URL + "/img",
		Language:      "zh-CN",
		AutoThreshold: 75,
	}); err != nil {
		t.Fatal(err)
	}
	createStage2ALibrary(t, db, "lib-reverse", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherTMDB, model.FetcherMetaTube},
		ImageFetcherOrder:    []string{model.FetcherTMDB, model.FetcherMetaTube},
	})
	meta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		fetchFn: func(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
			return &MetadataResult{Provider: "metatube", ProviderItemID: req.ProviderItemID, Title: "MetaTube 标题", Overview: "MetaTube 简介"}, nil
		},
	}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatal(err)
	}
	img := &stage2aImageProvider{id: model.FetcherMetaTube, available: true}
	if err := svc.RegisterImageProvider(img); err != nil {
		t.Fatal(err)
	}
	item := createStage2AMovie(t, db, model.Item{
		ID:              "item-reverse",
		LibraryID:       "lib-reverse",
		Name:            "REV-1",
		ProviderIDsJSON: `{"MetaTube":"javbus:REV-1","Tmdb":"888"}`,
	})
	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItem outcome=%q err=%v", outcome, err)
	}
	var updated model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&updated).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Overview != "MetaTube 简介" {
		t.Fatalf("MetaTube metadata not applied: %+v", updated)
	}
	var primary model.ItemImage
	if err := db.Gorm.Where("item_id = ? AND kind = 'Primary' AND index_num = 0", item.ID).First(&primary).Error; err != nil {
		t.Fatalf("missing TMDB fallback image: %v", err)
	}
	if primary.SourceType != "remote" || !strings.Contains(primary.SourceRef, "reverse-poster.jpg") {
		t.Fatalf("primary should come from TMDB image fetcher, got %+v", primary)
	}
}

func TestProviderCacheImageOverwriteAndManualLocalPreserved(t *testing.T) {
	svc, db, tmp := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-cache", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherMetaTube},
		ImageFetcherOrder:    []string{model.FetcherMetaTube},
	})
	_ = svc.SaveConfig(TMDBConfig{AutoThreshold: 75})
	meta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		fetchFn: func(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
			return &MetadataResult{Provider: "metatube", ProviderItemID: req.ProviderItemID, Title: "缓存图", Overview: "缓存图简介"}, nil
		},
	}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatal(err)
	}
	var dataMu sync.Mutex
	current := []byte("\x89PNG\r\n\x1a\nV1")
	setData := func(v string) {
		dataMu.Lock()
		current = []byte("\x89PNG\r\n\x1a\n" + v)
		dataMu.Unlock()
	}
	imgP := &stage2aImageProvider{
		id:        model.FetcherMetaTube,
		available: true,
		fetchFn: func(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error) {
			if strings.EqualFold(req.Kind, "primary") {
				dataMu.Lock()
				data := append([]byte(nil), current...)
				dataMu.Unlock()
				return []ProviderImage{{Provider: "metatube", Kind: "primary", Data: data, ContentType: "image/png"}}, nil
			}
			return nil, nil
		},
	}
	if err := svc.RegisterImageProvider(imgP); err != nil {
		t.Fatal(err)
	}
	item := createStage2AMovie(t, db, model.Item{
		ID:              "item-cache",
		LibraryID:       "lib-cache",
		Name:            "IMG-1",
		ProviderIDsJSON: `{"MetaTube":"javbus:IMG-1"}`,
	})
	loadImage := func(itemID string) model.ItemImage {
		t.Helper()
		var img model.ItemImage
		if err := db.Gorm.Where("item_id = ? AND kind = 'Primary' AND index_num = 0", itemID).First(&img).Error; err != nil {
			t.Fatalf("load image for %s: %v", itemID, err)
		}
		return img
	}
	if outcome, err := svc.ScrapeItem(context.Background(), item.ID, false); err != nil || outcome != "matched" {
		t.Fatalf("first scrape outcome=%q err=%v", outcome, err)
	}
	first := loadImage(item.ID)
	tag1 := first.Tag
	if !strings.HasPrefix(first.SourceRef, filepath.Join(tmp, "data")) {
		t.Fatalf("expected provider cache path, got %q", first.SourceRef)
	}
	if raw, _ := os.ReadFile(first.SourceRef); !strings.HasSuffix(string(raw), "V1") {
		t.Fatalf("expected V1 image, got %q", string(raw))
	}

	setData("V2")
	if _, err := svc.ScrapeItem(context.Background(), item.ID, false); err != nil {
		t.Fatalf("non-force rescrape: %v", err)
	}
	if raw, _ := os.ReadFile(first.SourceRef); !strings.HasSuffix(string(raw), "V1") {
		t.Fatalf("non-force scrape should keep cached image, got %q", string(raw))
	}

	setData("V3")
	if _, err := svc.ScrapeItem(context.Background(), item.ID, true); err != nil {
		t.Fatalf("force rescrape: %v", err)
	}
	forced := loadImage(item.ID)
	if raw, _ := os.ReadFile(forced.SourceRef); !strings.HasSuffix(string(raw), "V3") {
		t.Fatalf("force scrape should overwrite provider cache image, got %q", string(raw))
	}
	if forced.Tag == "" || forced.Tag == tag1 {
		t.Fatalf("force overwrite should refresh tag, old=%q new=%q", tag1, forced.Tag)
	}

	setData("V4")
	if _, err := svc.ScrapeItemWithSource(context.Background(), item.ID, false, model.FetcherMetaTube); err != nil {
		t.Fatalf("explicit source rescrape: %v", err)
	}
	sourced := loadImage(item.ID)
	if raw, _ := os.ReadFile(sourced.SourceRef); !strings.HasSuffix(string(raw), "V4") {
		t.Fatalf("explicit source should overwrite provider cache image, got %q", string(raw))
	}
	if sourced.Tag == "" || sourced.Tag == forced.Tag {
		t.Fatalf("explicit source overwrite should refresh tag, old=%q new=%q", forced.Tag, sourced.Tag)
	}

	manualPath := filepath.Join(t.TempDir(), "manual-poster.jpg")
	if err := os.WriteFile(manualPath, []byte("MANUAL"), 0o644); err != nil {
		t.Fatal(err)
	}
	item2 := createStage2AMovie(t, db, model.Item{
		ID:              "item-manual-local",
		LibraryID:       "lib-cache",
		Name:            "IMG-2",
		ProviderIDsJSON: `{"MetaTube":"javbus:IMG-2"}`,
	})
	if err := db.Gorm.Create(&model.ItemImage{
		ID: "img-manual", ItemID: item2.ID, Kind: "Primary", IndexNum: 0,
		SourceType: "local", SourceRef: manualPath, Tag: "manual-tag",
	}).Error; err != nil {
		t.Fatal(err)
	}
	setData("V5")
	if outcome, err := svc.ScrapeItem(context.Background(), item2.ID, true); err != nil || outcome != "matched" {
		t.Fatalf("manual image scrape outcome=%q err=%v", outcome, err)
	}
	manual := loadImage(item2.ID)
	if manual.SourceRef != manualPath || manual.Tag != "manual-tag" {
		t.Fatalf("manual local image must not be overwritten: %+v", manual)
	}
	if raw, _ := os.ReadFile(manualPath); string(raw) != "MANUAL" {
		t.Fatalf("manual image content changed: %q", string(raw))
	}
}

func TestSearchManualCandidatesFollowsLibraryFetchersWithoutUnenabledTMDB(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	var tmdbHits atomic.Int32
	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tmdbHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"id":123,"title":"ABC-123","release_date":"2024-01-01","vote_average":8.0}]}`))
	}))
	defer mockTMDB.Close()
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:        "test-key",
		APIBaseURL:    mockTMDB.URL,
		Language:      "zh-CN",
		AutoThreshold: 75,
	}); err != nil {
		t.Fatal(err)
	}
	createStage2ALibrary(t, db, "lib-meta-multi", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube, model.FetcherTMDB},
		MetadataFetcherOrder: []string{model.FetcherMetaTube, model.FetcherTMDB},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})
	meta1 := &stage2aMetadataProvider{id: model.FetcherMetaTube, available: true}
	if err := svc.RegisterMetadataProvider(meta1); err != nil {
		t.Fatal(err)
	}
	cands, err := svc.SearchManualCandidates(context.Background(), "ABC-123", 2024, "movie", "", "lib-meta-multi")
	if err != nil || len(cands) != 1 || cands[0].Provider != model.FetcherTMDB {
		t.Fatalf("manual search fallback cands=%+v err=%v", cands, err)
	}
	if meta1.searchCount() != 1 {
		t.Fatalf("expected metatube attempted first, count=%d", meta1.searchCount())
	}
	if tmdbHits.Load() != 1 {
		t.Fatalf("enabled TMDB should be queried once on fallback, got %d", tmdbHits.Load())
	}

	createStage2ALibrary(t, db, "lib-meta-only", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})
	cands, err = svc.SearchManualCandidates(context.Background(), "ABC-123", 2024, "movie", "", "lib-meta-only")
	if err != nil || len(cands) != 0 {
		t.Fatalf("exhausted metatube search should return empty, cands=%+v err=%v", cands, err)
	}
	meta1.setAvailable(false)
	cands, err = svc.SearchManualCandidates(context.Background(), "ABC-123", 2024, "movie", "", "lib-meta-only")
	if err != nil || len(cands) != 0 {
		t.Fatalf("unavailable metatube search should return empty, cands=%+v err=%v", cands, err)
	}
	if tmdbHits.Load() != 1 {
		t.Fatalf("unenabled TMDB was queried after metatube unavailable: %d", tmdbHits.Load())
	}

	meta1.setAvailable(true)
	meta1.searchFn = func(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
		return nil, errors.New("boom")
	}
	if _, err := svc.SearchManualCandidates(context.Background(), "ABC-123", 2024, "movie", "", "lib-meta-only"); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("exhausted fetcher error should surface, got %v", err)
	}
	if tmdbHits.Load() != 1 {
		t.Fatalf("unenabled TMDB was queried on failing search: %d", tmdbHits.Load())
	}
}

func TestExplicitSourcesApplyOutsideLibraryAndOnlyResolveOnSuccess(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/movie/777":
			_, _ = w.Write([]byte(`{"id":777,"title":"TMDB 显式标题","overview":"显式 TMDB 简介","release_date":"2024-02-02"}`))
		case "/movie/999":
			http.Error(w, "boom", http.StatusInternalServerError)
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockTMDB.Close()
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:        "test-key",
		APIBaseURL:    mockTMDB.URL,
		ImageBaseURL:  mockTMDB.URL + "/img",
		Language:      "zh-CN",
		AutoThreshold: 75,
	}); err != nil {
		t.Fatal(err)
	}
	createStage2ALibrary(t, db, "lib-meta-only", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})
	createPendingQueue := func(itemID string) {
		t.Helper()
		if err := db.Gorm.Create(&model.ScrapeMatchQueue{
			ID: "q-" + itemID, ItemID: itemID, LibraryID: "lib-meta-only", ItemType: "Movie",
			ItemName: "待匹配", Status: "pending", Provider: "metatube", ExternalID: "javbus:OLD",
			CandidatesJSON: "[]",
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	queueStatus := func(itemID string) string {
		t.Helper()
		var q model.ScrapeMatchQueue
		if err := db.Gorm.Where("item_id = ?", itemID).First(&q).Error; err != nil {
			t.Fatal(err)
		}
		return q.Status
	}
	item1 := createStage2AMovie(t, db, model.Item{ID: "item-resolve-tmdb", LibraryID: "lib-meta-only", Name: "原始标题"})
	createPendingQueue(item1.ID)
	if err := svc.ResolveManualMatchByProvider(context.Background(), item1.ID, model.FetcherTMDB, "movie", "777"); err != nil {
		t.Fatalf("explicit TMDB resolve in MetaTube-only library failed: %v", err)
	}
	var got1 model.Item
	if err := db.Gorm.Where("id = ?", item1.ID).First(&got1).Error; err != nil {
		t.Fatal(err)
	}
	if got1.Name != "TMDB 显式标题" || got1.Overview != "显式 TMDB 简介" {
		t.Fatalf("explicit TMDB metadata not applied: %+v", got1)
	}
	if queueStatus(item1.ID) != "resolved" {
		t.Fatalf("queue should be resolved after successful explicit TMDB apply")
	}

	item2 := createStage2AMovie(t, db, model.Item{ID: "item-fail-tmdb", LibraryID: "lib-meta-only", Name: "失败保持"})
	createPendingQueue(item2.ID)
	if err := svc.ResolveManualMatchByProvider(context.Background(), item2.ID, model.FetcherTMDB, "movie", "999"); err == nil {
		t.Fatal("expected failed TMDB resolve to return error")
	}
	var got2 model.Item
	if err := db.Gorm.Where("id = ?", item2.ID).First(&got2).Error; err != nil {
		t.Fatal(err)
	}
	if got2.Name != "失败保持" {
		t.Fatalf("failed resolve mutated item: %+v", got2)
	}
	if queueStatus(item2.ID) != "pending" {
		t.Fatalf("failed resolve must not mark queue resolved, got %q", queueStatus(item2.ID))
	}

	item3 := createStage2AMovie(t, db, model.Item{ID: "item-source-tmdb", LibraryID: "lib-meta-only", Name: "来源 TMDB", ProviderIDsJSON: `{"Tmdb":"777"}`})
	createPendingQueue(item3.ID)
	outcome, err := svc.ScrapeItemWithSource(context.Background(), item3.ID, false, model.FetcherTMDB)
	if err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItemWithSource tmdb outcome=%q err=%v", outcome, err)
	}
	var got3 model.Item
	if err := db.Gorm.Where("id = ?", item3.ID).First(&got3).Error; err != nil {
		t.Fatal(err)
	}
	if got3.Name != "TMDB 显式标题" {
		t.Fatalf("explicit TMDB scrape not applied: %+v", got3)
	}
	if queueStatus(item3.ID) != "resolved" {
		t.Fatalf("queue should be resolved after successful explicit TMDB scrape")
	}

	createStage2ALibrary(t, db, "lib-tmdb-only", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherTMDB},
		MetadataFetcherOrder: []string{model.FetcherTMDB},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})
	meta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		fetchFn: func(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
			return &MetadataResult{Provider: "metatube", ProviderItemID: req.ProviderItemID, Title: "MetaTube 显式标题", Overview: "显式 MetaTube 简介"}, nil
		},
	}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatal(err)
	}
	item4 := createStage2AMovie(t, db, model.Item{ID: "item-resolve-meta", LibraryID: "lib-tmdb-only", Name: "原始元", ProviderIDsJSON: `{"MetaTube":"javbus:EX-1"}`})
	if err := db.Gorm.Create(&model.ScrapeMatchQueue{
		ID: "q-item-resolve-meta", ItemID: item4.ID, LibraryID: "lib-tmdb-only", ItemType: "Movie",
		ItemName: "原始元", Status: "pending", Provider: "metatube", ExternalID: "javbus:EX-1", CandidatesJSON: "[]",
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.ResolveManualMatchByProvider(context.Background(), item4.ID, model.FetcherMetaTube, "movie", "javbus:EX-1"); err != nil {
		t.Fatalf("explicit MetaTube resolve in TMDB-only library failed: %v", err)
	}
	var got4 model.Item
	if err := db.Gorm.Where("id = ?", item4.ID).First(&got4).Error; err != nil {
		t.Fatal(err)
	}
	if got4.Name != "MetaTube 显式标题" || got4.Overview != "显式 MetaTube 简介" {
		t.Fatalf("explicit MetaTube metadata not applied: %+v", got4)
	}
	if queueStatus(item4.ID) != "resolved" {
		t.Fatalf("queue should be resolved after explicit MetaTube apply")
	}

	item5 := createStage2AMovie(t, db, model.Item{ID: "item-source-meta", LibraryID: "lib-tmdb-only", Name: "来源元", ProviderIDsJSON: `{"MetaTube":"javbus:EX-2"}`})
	outcome, err = svc.ScrapeItemWithSource(context.Background(), item5.ID, false, model.FetcherMetaTube)
	if err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItemWithSource metatube outcome=%q err=%v", outcome, err)
	}
	var got5 model.Item
	if err := db.Gorm.Where("id = ?", item5.ID).First(&got5).Error; err != nil {
		t.Fatal(err)
	}
	if got5.Name != "MetaTube 显式标题" {
		t.Fatalf("explicit MetaTube scrape not applied: %+v", got5)
	}
}

func TestCatalogNumberBoundaryMatching(t *testing.T) {
	hits := []MetadataSearchResult{{Provider: "metatube", ProviderItemID: "x", Title: "无关标题", Number: "ABC-123", Year: 2024}}
	for _, local := range []string{"prefixABC-123suffix", "x_ABC-123_y", "ABC-1234"} {
		cands := ScoreMetadataCandidates(local, "", 2024, "movie", "metatube", hits)
		if len(cands) != 1 {
			t.Fatalf("local %q: expected 1 candidate, got %+v", local, cands)
		}
		if cands[0].Score >= 80 {
			t.Fatalf("local %q should not get substring exact-number score: %+v", local, cands[0])
		}
		for _, reason := range cands[0].Reasons {
			if strings.Contains(reason, "番号精确匹配") {
				t.Fatalf("local %q got false exact-number reason: %v", local, cands[0].Reasons)
			}
		}
	}
	exact := ScoreMetadataCandidates("【ABC-123】", "", 2024, "movie", "metatube", hits)
	if len(exact) != 1 || exact[0].Score < 80 {
		t.Fatalf("boundary-delimited exact number should score >=80: %+v", exact)
	}
}

func parseTestTMDBDetail(t *testing.T, raw string) TMDBDetail {
	t.Helper()
	var detail TMDBDetail
	if err := json.Unmarshal([]byte(raw), &detail); err != nil {
		t.Fatalf("parse TMDBDetail: %v", err)
	}
	return detail
}

func TestPeopleLockAndPersonFieldPreservation(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-people", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherTMDB, model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherTMDB, model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})
	if err := svc.SaveConfig(TMDBConfig{APIKey: "test-key", ImageBaseURL: "https://img.example/t/p", Language: "zh-CN", AutoThreshold: 75}); err != nil {
		t.Fatal(err)
	}
	shared := model.Person{
		ID: "p-shared", Name: "同名演员", Overview: "MetaTube 旧简介", PremiereDate: "1991-02-03",
		ProductionLocationsJSON: `["JP"]`, ProviderIDsJSON: `{"MetaTube":"javbus-person:1"}`, MetadataSource: "metatube",
	}
	if err := db.Gorm.Create(&shared).Error; err != nil {
		t.Fatal(err)
	}
	itemA := createStage2AMovie(t, db, model.Item{ID: "item-p12-a", LibraryID: "lib-people", Name: "TMDB 人物", ProviderIDsJSON: `{"MetaTube":"javbus:ITEM-A"}`})
	if err := db.Gorm.Create(&model.ItemPerson{ItemID: itemA.ID, PersonID: shared.ID, RoleType: "Actor", RoleName: "旧角色"}).Error; err != nil {
		t.Fatal(err)
	}
	detail := parseTestTMDBDetail(t, `{"id":42,"title":"TMDB 人物","overview":"TMDB 简介","credits":{"cast":[{"id":42,"name":"同名演员","character":"新角色","profile_path":"/p.jpg"}]}}`)
	if err := svc.applyTMDBMatchWithOptions(context.Background(), &itemA, "movie", 42, true, false, &detail, nil, true); err != nil {
		t.Fatalf("applyTMDBMatchWithOptions: %v", err)
	}
	var gotPerson model.Person
	if err := db.Gorm.Where("id = ?", "p-shared").First(&gotPerson).Error; err != nil {
		t.Fatalf("shared person missing: %v", err)
	}
	if gotPerson.Overview != "MetaTube 旧简介" || gotPerson.PremiereDate != "1991-02-03" || gotPerson.ProductionLocationsJSON != `["JP"]` || gotPerson.MetadataSource != "metatube" {
		t.Fatalf("TMDB update cleared MetaTube person fields: %+v", gotPerson)
	}
	revPids := decodeProviderIDsMap(gotPerson.ProviderIDsJSON)
	if revPids["MetaTube"] != "javbus-person:1" {
		t.Fatalf("TMDB update dropped MetaTube provider id: %+v", revPids)
	}
	if gotPerson.TMDBID != "42" {
		t.Fatalf("TMDB id not updated: %+v", gotPerson)
	}
	var sameNameCount int64
	if err := db.Gorm.Model(&model.Person{}).Where("LOWER(name) = ?", "同名演员").Count(&sameNameCount).Error; err != nil {
		t.Fatal(err)
	}
	if sameNameCount != 1 {
		t.Fatalf("same-name person duplicated, count=%d", sameNameCount)
	}
	var itemALinks []model.ItemPerson
	if err := db.Gorm.Where("item_id = ?", itemA.ID).Find(&itemALinks).Error; err != nil {
		t.Fatal(err)
	}
	if len(itemALinks) != 1 || itemALinks[0].PersonID != "p-shared" || itemALinks[0].RoleName != "新角色" {
		t.Fatalf("itemA people link = %+v", itemALinks)
	}

	lockedPerson := model.Person{ID: "p-locked", Name: "锁定演员"}
	if err := db.Gorm.Create(&lockedPerson).Error; err != nil {
		t.Fatal(err)
	}
	itemLock := createStage2AMovie(t, db, model.Item{ID: "item-p12-lock", LibraryID: "lib-people", Name: "锁定人物"})
	if err := db.Gorm.Create(&model.ItemPerson{ItemID: itemLock.ID, PersonID: lockedPerson.ID, RoleType: "Actor", RoleName: "旧锁定角色"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.ItemMetadataLock{ItemID: itemLock.ID, LockedFieldsJSON: `["people"]`}).Error; err != nil {
		t.Fatal(err)
	}
	lockedDetail := parseTestTMDBDetail(t, `{"id":43,"title":"锁定人物","overview":"锁定简介","credits":{"cast":[{"id":43,"name":"新演员","character":"新角色","profile_path":"/n.jpg"}]}}`)
	if err := svc.applyTMDBMatchWithOptions(context.Background(), &itemLock, "movie", 43, true, false, &lockedDetail, nil, true); err != nil {
		t.Fatalf("locked applyTMDBMatchWithOptions: %v", err)
	}
	checkLockedLinks := func() {
		t.Helper()
		var links []model.ItemPerson
		if err := db.Gorm.Where("item_id = ?", itemLock.ID).Find(&links).Error; err != nil {
			t.Fatal(err)
		}
		if len(links) != 1 || links[0].PersonID != "p-locked" || links[0].RoleName != "旧锁定角色" {
			t.Fatalf("people lock violated: %+v", links)
		}
	}
	checkLockedLinks()
	var newActorCount int64
	if err := db.Gorm.Model(&model.Person{}).Where("name = ?", "新演员").Count(&newActorCount).Error; err != nil {
		t.Fatal(err)
	}
	if newActorCount != 0 {
		t.Fatalf("locked TMDB apply created new person row")
	}
	metaLockRes := &MetadataResult{
		Provider: "metatube", ProviderItemID: "javbus:LOCK",
		People: []MetadataPerson{{Name: "另一个新演员", RoleType: "Actor", RoleName: "元数据角色"}},
	}
	if err := svc.applyMetadataResult(context.Background(), &itemLock, model.FetcherMetaTube, metaLockRes, []string{model.FetcherLocalImages}, true); err != nil {
		t.Fatalf("locked applyMetadataResult: %v", err)
	}
	checkLockedLinks()

	revPerson := model.Person{
		ID: "p-rev", Name: "反向演员", Overview: "旧简介", PremiereDate: "1990-01-01",
		ProductionLocationsJSON: `["US"]`, ProviderIDsJSON: `{"Tmdb":"456"}`, MetadataSource: "tmdb",
	}
	if err := db.Gorm.Create(&revPerson).Error; err != nil {
		t.Fatal(err)
	}
	itemB := createStage2AMovie(t, db, model.Item{ID: "item-p12-b", LibraryID: "lib-people", Name: "反向条目"})
	revRes := &MetadataResult{
		Provider: "metatube", ProviderItemID: "javbus:B", Title: "反向条目", Overview: "新条目简介",
		People: []MetadataPerson{{Name: "反向演员", RoleType: "Actor", RoleName: "主角", ProviderIDs: map[string]string{"MetaTube": "javbus-person:2"}}},
	}
	if err := svc.applyMetadataResult(context.Background(), &itemB, model.FetcherMetaTube, revRes, []string{model.FetcherLocalImages}, true); err != nil {
		t.Fatalf("applyMetadataResult reverse write: %v", err)
	}
	var revGot model.Person
	if err := db.Gorm.Where("id = ?", "p-rev").First(&revGot).Error; err != nil {
		t.Fatalf("reverse person missing: %v", err)
	}
	revMerged := decodeProviderIDsMap(revGot.ProviderIDsJSON)
	if revMerged["Tmdb"] != "456" || revMerged["MetaTube"] != "javbus-person:2" {
		t.Fatalf("reverse write did not merge provider ids: %+v", revMerged)
	}
	if revGot.Overview != "旧简介" || revGot.PremiereDate != "1990-01-01" || revGot.ProductionLocationsJSON != `["US"]` {
		t.Fatalf("reverse write cleared existing person fields: %+v", revGot)
	}
	var revLinks []model.ItemPerson
	if err := db.Gorm.Where("item_id = ?", itemB.ID).Find(&revLinks).Error; err != nil {
		t.Fatal(err)
	}
	if len(revLinks) != 1 || revLinks[0].PersonID != "p-rev" || revLinks[0].RoleName != "主角" {
		t.Fatalf("reverse item people link = %+v", revLinks)
	}
	var revCount int64
	if err := db.Gorm.Model(&model.Person{}).Where("LOWER(name) = ?", "反向演员").Count(&revCount).Error; err != nil {
		t.Fatal(err)
	}
	if revCount != 1 {
		t.Fatalf("reverse write duplicated same-name person, count=%d", revCount)
	}
}
