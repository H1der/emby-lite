package scraper

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"emby-lite/internal/model"
)

func TestMetaTubeOnlySupportsRealMovieAcrossEntryPoints(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-meta-all", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherMetaTube},
		ImageFetcherOrder:    []string{model.FetcherMetaTube},
	})
	createStage2ALibrary(t, db, "lib-meta-img-only", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{},
		MetadataFetcherOrder: []string{},
		ImageFetchers:        []string{model.FetcherMetaTube},
		ImageFetcherOrder:    []string{model.FetcherMetaTube},
	})

	meta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		searchFn: func(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
			return []MetadataSearchResult{{Provider: "metatube", ProviderItemID: "javbus:OLD-Movie", Title: "不应命中", Number: "OLD-Movie", Year: 2024}}, nil
		},
		fetchFn: func(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
			return &MetadataResult{Provider: "metatube", ProviderItemID: req.ProviderItemID, Title: "不应写入"}, nil
		},
	}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatal(err)
	}
	img := &stage2aImageProvider{
		id:        model.FetcherMetaTube,
		available: true,
		fetchFn: func(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error) {
			return []ProviderImage{{Provider: "metatube", Kind: req.Kind, Data: []byte("\x89PNG\r\n\x1a\nnon-movie"), ContentType: "image/png"}}, nil
		},
	}
	if err := svc.RegisterImageProvider(img); err != nil {
		t.Fatal(err)
	}

	if got := itemTypeForContent(" Episode "); got != "Episode" {
		t.Fatalf("itemTypeForContent trimmed exact type = %q", got)
	}
	if got := itemTypeForContent("BoxSet"); got != "BoxSet" {
		t.Fatalf("itemTypeForContent exact type = %q", got)
	}

	types := []string{"Series", "Season", "Episode", "BoxSet"}
	for _, typ := range types {
		id := "nonmovie-" + strings.ToLower(typ)
		item := createStage2AMovie(t, db, model.Item{
			ID:              id,
			LibraryID:       "lib-meta-all",
			Type:            typ,
			Name:            "旧名称-" + typ,
			OriginalName:    "OLD-Movie",
			Year:            2024,
			ProviderIDsJSON: `{"MetaTube":"javbus:OLD-Movie"}`,
		})

		// Explicit scrape must reject MetaTube for every non-Movie type.
		if _, err := svc.ScrapeItemWithSource(context.Background(), item.ID, true, model.FetcherMetaTube); err == nil || !strings.Contains(err.Error(), "仅支持 Movie") {
			t.Fatalf("%s explicit MetaTube scrape error = %v", typ, err)
		}
		// Automatic flow must skip non-Movie MetaTube candidates/images.
		outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
		if err != nil || outcome != "skipped" {
			t.Fatalf("%s automatic scrape outcome=%q err=%v", typ, outcome, err)
		}
		// Manual resolve must reject MetaTube for non-Movie types.
		if err := svc.ResolveManualMatchByProvider(context.Background(), item.ID, model.FetcherMetaTube, "movie", "javbus:OLD-Movie"); err == nil || !strings.Contains(err.Error(), "仅支持 Movie") {
			t.Fatalf("%s manual resolve error = %v", typ, err)
		}
	}

	// Image-only entry point must not fetch MetaTube artwork for non-Movie items.
	imgOnly := createStage2AMovie(t, db, model.Item{
		ID:              "nonmovie-image-only",
		LibraryID:       "lib-meta-img-only",
		Type:            "Series",
		Name:            "Only Image Series",
		OriginalName:    "OLD-Movie",
		ProviderIDsJSON: `{"MetaTube":"javbus:OLD-Movie"}`,
	})
	outcome, err := svc.ScrapeItem(context.Background(), imgOnly.ID, true)
	if err != nil || outcome != "skipped" {
		t.Fatalf("image-only series scrape outcome=%q err=%v", outcome, err)
	}
	if saved := svc.applyProviderImages(context.Background(), &imgOnly, model.FetcherMetaTube, &MetadataResult{Provider: "metatube", ProviderItemID: "javbus:OLD-Movie"}, []string{model.FetcherMetaTube}); saved != 0 {
		t.Fatalf("applyProviderImages saved non-Movie MetaTube image: %d", saved)
	}

	// Manual MetaTube search must reject tv/series media types.
	if _, err := svc.SearchManualCandidates(context.Background(), "OLD-Movie", 2024, "tv", model.FetcherMetaTube, "lib-meta-all"); err == nil || !strings.Contains(err.Error(), "仅支持 Movie") {
		t.Fatalf("manual search tv error = %v", err)
	}
	if meta.searchCount() != 0 || meta.fetchCount() != 0 {
		t.Fatalf("MetaTube metadata provider was reached for non-Movie items: search=%d fetch=%d", meta.searchCount(), meta.fetchCount())
	}
	img.mu.Lock()
	imageCalls := len(img.reqs)
	img.mu.Unlock()
	if imageCalls != 0 {
		t.Fatalf("MetaTube image provider called %d times for non-Movie items", imageCalls)
	}
	var imageCount int64
	if err := db.Gorm.Model(&model.ItemImage{}).Where("item_id LIKE ?", "nonmovie-%").Count(&imageCount).Error; err != nil {
		t.Fatal(err)
	}
	if imageCount != 0 {
		t.Fatalf("non-Movie MetaTube items got %d images", imageCount)
	}
	var series model.Item
	if err := db.Gorm.Where("id = ?", "nonmovie-series").First(&series).Error; err != nil {
		t.Fatal(err)
	}
	if series.Name != "旧名称-Series" {
		t.Fatalf("non-Movie item metadata overwritten: %q", series.Name)
	}
}

func TestTMDBImageOnlyAttemptDoesNotWriteMetadataOrNFO(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/configuration":
			_, _ = w.Write([]byte(`{"images":{"base_url":"https://image.tmdb.org/t/p/"}}`))
		case "/movie/777", "/movie/777/images":
			_, _ = w.Write([]byte(`{"id":777,"title":"TMDB 电影标题","original_title":"TMDB Movie","overview":"TMDB 元数据不应写入","release_date":"2024-05-01","poster_path":"/poster.jpg","backdrop_path":"/bg.jpg","posters":[],"backdrops":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockTMDB.Close()
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:        "test-api-key",
		APIBaseURL:    mockTMDB.URL,
		ImageBaseURL:  mockTMDB.URL + "/img",
		Language:      "zh-CN",
		AutoThreshold: 75,
		WriteNFO:      true,
	}); err != nil {
		t.Fatal(err)
	}
	createStage2ALibrary(t, db, "lib-img-only-tmdb", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{},
		MetadataFetcherOrder: []string{},
		ImageFetchers:        []string{model.FetcherTMDB},
		ImageFetcherOrder:    []string{model.FetcherTMDB},
	})
	item := createStage2AMovie(t, db, model.Item{
		ID:              "item-tmdb-image-only",
		LibraryID:       "lib-img-only-tmdb",
		Name:            "保留原始标题",
		OriginalName:    "保留原始原名",
		Overview:        "保留原始简介",
		ProviderIDsJSON: `{"TMDB":"777"}`,
	})
	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItem outcome=%q err=%v", outcome, err)
	}
	var got model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "保留原始标题" || got.OriginalName != "保留原始原名" || got.Overview != "保留原始简介" {
		t.Fatalf("pure image attempt overwrote metadata: name=%q original=%q overview=%q", got.Name, got.OriginalName, got.Overview)
	}
	nfoPath := filepath.Join(item.DirPath, "movie.nfo")
	if _, err := os.Stat(nfoPath); !os.IsNotExist(err) {
		t.Fatalf("pure image attempt wrote NFO %s: %v", nfoPath, err)
	}
	var images []model.ItemImage
	if err := db.Gorm.Where("item_id = ?", item.ID).Find(&images).Error; err != nil {
		t.Fatal(err)
	}
	if len(images) == 0 {
		t.Fatal("pure image attempt saved no image")
	}
	foundPrimary := false
	for _, im := range images {
		if im.Kind == "Primary" && strings.Contains(im.SourceRef, "poster.jpg") {
			foundPrimary = true
		}
	}
	if !foundPrimary {
		t.Fatalf("pure image attempt did not save TMDB poster, images=%+v", images)
	}
}

func TestThumbnailImageKindCanonicalAndUploadProtected(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-thumb", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{},
		MetadataFetcherOrder: []string{},
		ImageFetchers:        []string{model.FetcherMetaTube},
		ImageFetcherOrder:    []string{model.FetcherMetaTube},
	})
	img := &stage2aImageProvider{
		id:        model.FetcherMetaTube,
		available: true,
		fetchFn: func(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error) {
			if strings.EqualFold(req.Kind, "thumb") {
				return []ProviderImage{{Provider: "metatube", Kind: "thumb", Data: []byte("\x89PNG\r\n\x1a\nthumb"), ContentType: "image/png"}}, nil
			}
			return nil, nil
		},
	}
	if err := svc.RegisterImageProvider(img); err != nil {
		t.Fatal(err)
	}
	if got := canonicalImageKind("THUMB"); got != "Thumb" {
		t.Fatalf("canonicalImageKind(THUMB) = %q, want Thumb", got)
	}
	if got := canonicalImageKind("thumb"); got != "Thumb" {
		t.Fatalf("canonicalImageKind(thumb) = %q, want Thumb", got)
	}

	item := createStage2AMovie(t, db, model.Item{
		ID:              "item-thumb-written",
		LibraryID:       "lib-thumb",
		Name:            "缩略图写入",
		ProviderIDsJSON: `{"MetaTube":"javbus:THUMB-1"}`,
	})
	if outcome, err := svc.ScrapeItem(context.Background(), item.ID, true); err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItem outcome=%q err=%v", outcome, err)
	}
	var saved model.ItemImage
	if err := db.Gorm.Where("item_id = ? AND kind = ? AND index_num = ?", item.ID, "Thumb", 0).First(&saved).Error; err != nil {
		t.Fatalf("Thumb image row missing: %v", err)
	}
	var upperCount int64
	if err := db.Gorm.Model(&model.ItemImage{}).Where("item_id = ? AND kind = ?", item.ID, "THUMB").Count(&upperCount).Error; err != nil {
		t.Fatal(err)
	}
	if upperCount != 0 {
		t.Fatalf("found legacy uppercase THUMB rows: %d", upperCount)
	}

	protected := createStage2AMovie(t, db, model.Item{
		ID:              "item-thumb-upload",
		LibraryID:       "lib-thumb",
		Name:            "缩略图保护",
		ProviderIDsJSON: `{"MetaTube":"javbus:THUMB-2"}`,
	})
	upload := model.ItemImage{
		ItemID:     protected.ID,
		Kind:       "Thumb",
		IndexNum:   0,
		SourceType: "upload",
		SourceRef:  "uploaded-thumb.png",
	}
	if err := db.Gorm.Create(&upload).Error; err != nil {
		t.Fatal(err)
	}
	if outcome, err := svc.ScrapeItem(context.Background(), protected.ID, true); err != nil || outcome == "matched" {
		t.Fatalf("protected ScrapeItem outcome=%q err=%v", outcome, err)
	}
	img.mu.Lock()
	for _, req := range img.reqs {
		if req.ItemID == protected.ID && strings.EqualFold(req.Kind, "thumb") {
			img.mu.Unlock()
			t.Fatalf("uploaded Thumb protection was bypassed, request=%+v", req)
		}
	}
	img.mu.Unlock()
	var after model.ItemImage
	if err := db.Gorm.Where("item_id = ? AND kind = ? AND index_num = ?", protected.ID, "Thumb", 0).First(&after).Error; err != nil {
		t.Fatal(err)
	}
	if after.SourceType != "upload" || after.SourceRef != "uploaded-thumb.png" {
		t.Fatalf("existing uploaded Thumb was overwritten: %+v", after)
	}
}

func TestTMDBImageOnlyProtectedKnownIDDoesNotQueueOrResetResolved(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/configuration":
			_, _ = w.Write([]byte(`{"images":{"base_url":"https://image.tmdb.org/t/p/"}}`))
		case "/movie/888", "/movie/888/images":
			_, _ = w.Write([]byte(`{"id":888,"title":"Protected Movie","original_title":"Protected Movie","release_date":"2024-05-01","poster_path":"/poster.jpg","backdrop_path":"/bg.jpg","posters":[],"backdrops":[]}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer mockTMDB.Close()
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:        "test-api-key",
		APIBaseURL:    mockTMDB.URL,
		ImageBaseURL:  mockTMDB.URL + "/img",
		Language:      "zh-CN",
		AutoThreshold: 75,
		WriteNFO:      true,
	}); err != nil {
		t.Fatal(err)
	}
	createStage2ALibrary(t, db, "lib-img-only-protected", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{},
		MetadataFetcherOrder: []string{},
		ImageFetchers:        []string{model.FetcherTMDB},
		ImageFetcherOrder:    []string{model.FetcherTMDB},
	})

	createProtected := func(id string) model.Item {
		t.Helper()
		item := createStage2AMovie(t, db, model.Item{
			ID:              id,
			LibraryID:       "lib-img-only-protected",
			Name:            "保留原始标题",
			OriginalName:    "保留原始原名",
			Overview:        "保留原始简介",
			ProviderIDsJSON: `{"TMDB":"888"}`,
		})
		for _, img := range []model.ItemImage{
			{ID: id + "-Primary-0", ItemID: id, Kind: "Primary", IndexNum: 0, SourceType: "upload", SourceRef: "uploaded-poster.png"},
			{ID: id + "-Backdrop-0", ItemID: id, Kind: "Backdrop", IndexNum: 0, SourceType: "upload", SourceRef: "uploaded-bg.png"},
		} {
			img := img
			if err := db.Gorm.Create(&img).Error; err != nil {
				t.Fatal(err)
			}
		}
		return item
	}

	withQueue := createProtected("item-tmdb-protected-resolved")
	const resolvedCandidates = `[{"provider":"tmdb","provider_id":"888","title":"Protected Movie","score":100}]`
	if err := db.Gorm.Create(&model.ScrapeMatchQueue{
		ID: "q-item-tmdb-protected-resolved", ItemID: withQueue.ID, LibraryID: withQueue.LibraryID, ItemType: "Movie",
		ItemName: withQueue.Name, Status: "resolved", Provider: "tmdb", ExternalID: "888", CandidatesJSON: resolvedCandidates,
	}).Error; err != nil {
		t.Fatal(err)
	}
	outcome, err := svc.ScrapeItem(context.Background(), withQueue.ID, true)
	if err != nil || outcome == "queued" || outcome == "error" {
		t.Fatalf("protected resolved ScrapeItem outcome=%q err=%v", outcome, err)
	}
	var queue model.ScrapeMatchQueue
	if err := db.Gorm.Where("item_id = ?", withQueue.ID).First(&queue).Error; err != nil {
		t.Fatal(err)
	}
	if queue.Status != "resolved" || queue.CandidatesJSON != resolvedCandidates || queue.Provider != "tmdb" || queue.ExternalID != "888" {
		t.Fatalf("resolved queue changed after protected image scrape: %+v", queue)
	}
	var queueCount int64
	if err := db.Gorm.Model(&model.ScrapeMatchQueue{}).Where("item_id = ?", withQueue.ID).Count(&queueCount).Error; err != nil {
		t.Fatal(err)
	}
	if queueCount != 1 {
		t.Fatalf("resolved item got extra queue rows: %d", queueCount)
	}

	fresh := createProtected("item-tmdb-protected-fresh")
	outcome, err = svc.ScrapeItem(context.Background(), fresh.ID, true)
	if err != nil || outcome != "skipped" {
		t.Fatalf("protected fresh ScrapeItem outcome=%q err=%v, want skipped", outcome, err)
	}
	if err := db.Gorm.Model(&model.ScrapeMatchQueue{}).Where("item_id = ?", fresh.ID).Count(&queueCount).Error; err != nil {
		t.Fatal(err)
	}
	if queueCount != 0 {
		t.Fatalf("known-ID protected item created %d empty queue rows", queueCount)
	}
	if _, err := os.Stat(filepath.Join(fresh.DirPath, "movie.nfo")); !os.IsNotExist(err) {
		t.Fatalf("protected image-only scrape wrote NFO: %v", err)
	}
}
