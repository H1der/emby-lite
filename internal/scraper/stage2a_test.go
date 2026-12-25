package scraper

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
)

type stage2aMetadataProvider struct {
	id         string
	available  bool
	mu         sync.Mutex
	searchReqs []MetadataSearchRequest
	fetchReqs  []MetadataFetchRequest
	afterCalls int
	searchFn   func(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error)
	fetchFn    func(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error)
	afterFn    func(ctx context.Context, item *model.Item, result *MetadataResult) error
}

func (p *stage2aMetadataProvider) ID() string   { return p.id }
func (p *stage2aMetadataProvider) Name() string { return p.id }
func (p *stage2aMetadataProvider) Available() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.available
}

func (p *stage2aMetadataProvider) setAvailable(v bool) {
	p.mu.Lock()
	p.available = v
	p.mu.Unlock()
}

func (p *stage2aMetadataProvider) Search(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
	p.mu.Lock()
	p.searchReqs = append(p.searchReqs, req)
	p.mu.Unlock()
	if p.searchFn != nil {
		return p.searchFn(ctx, req)
	}
	return nil, nil
}

func (p *stage2aMetadataProvider) Fetch(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
	p.mu.Lock()
	p.fetchReqs = append(p.fetchReqs, req)
	p.mu.Unlock()
	if p.fetchFn != nil {
		return p.fetchFn(ctx, req)
	}
	return &MetadataResult{Provider: p.id, ProviderItemID: req.ProviderItemID, Title: req.ProviderItemID}, nil
}

func (p *stage2aMetadataProvider) AfterApply(ctx context.Context, item *model.Item, result *MetadataResult) error {
	p.mu.Lock()
	p.afterCalls++
	p.mu.Unlock()
	if p.afterFn != nil {
		return p.afterFn(ctx, item, result)
	}
	return nil
}

func (p *stage2aMetadataProvider) searchCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.searchReqs)
}

func (p *stage2aMetadataProvider) fetchCount() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.fetchReqs)
}

func (p *stage2aMetadataProvider) lastFetch() MetadataFetchRequest {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.fetchReqs) == 0 {
		return MetadataFetchRequest{}
	}
	return p.fetchReqs[len(p.fetchReqs)-1]
}

type stage2aImageProvider struct {
	id        string
	available bool
	mu        sync.Mutex
	reqs      []ProviderImageRequest
	fetchFn   func(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error)
}

func (p *stage2aImageProvider) ID() string   { return p.id }
func (p *stage2aImageProvider) Name() string { return p.id }
func (p *stage2aImageProvider) Available() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.available
}

func (p *stage2aImageProvider) FetchImages(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error) {
	p.mu.Lock()
	p.reqs = append(p.reqs, req)
	p.mu.Unlock()
	if p.fetchFn != nil {
		return p.fetchFn(ctx, req)
	}
	return nil, nil
}

func newStage2ATestService(t *testing.T) (*Service, *database.DB, string) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "stage2a.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := NewService(db)
	svc.SetDataDir(filepath.Join(tmp, "data"))
	return svc, db, tmp
}

func createStage2ALibrary(t *testing.T, db *database.DB, id string, opts model.LibraryMetadataOptions) {
	t.Helper()
	lib := model.Library{
		ID:                  id,
		Name:                "Stage2A Movies",
		Kind:                "movies",
		PathsJSON:           "[]",
		MetadataOptionsJSON: model.EncodeMetadataOptions(opts),
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatalf("create library: %v", err)
	}
}

func createStage2AMovie(t *testing.T, db *database.DB, item model.Item) model.Item {
	t.Helper()
	if item.ID == "" {
		item.ID = "item-stage2a"
	}
	if item.LibraryID == "" {
		item.LibraryID = "lib-stage2a"
	}
	if item.ParentID == "" {
		item.ParentID = item.LibraryID
	}
	if item.Type == "" {
		item.Type = "Movie"
	}
	if item.SortName == "" {
		item.SortName = item.Name
	}
	if item.ScanKey == "" {
		item.ScanKey = "stage2a-scan-" + item.ID
	}
	if item.DirPath == "" {
		item.DirPath = t.TempDir()
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatalf("create item: %v", err)
	}
	return item
}

func TestStage2AMultiFetcherOrderFallbackAndUnavailableSkip(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-stage2a", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube, model.FetcherTMDB},
		MetadataFetcherOrder: []string{model.FetcherMetaTube, model.FetcherTMDB},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})

	var mu sync.Mutex
	var calls []string
	record := func(name string) {
		mu.Lock()
		calls = append(calls, name)
		mu.Unlock()
	}
	hasCall := func(name string) bool {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range calls {
			if c == name {
				return true
			}
		}
		return false
	}
	callIndex := func(name string) int {
		mu.Lock()
		defer mu.Unlock()
		for i, c := range calls {
			if c == name {
				return i
			}
		}
		return -1
	}

	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/configuration":
			_, _ = w.Write([]byte(`{"images":{"base_url":"https://image.tmdb.org/t/p/"}}`))
		case "/search/movie":
			record("tmdb:search")
			_, _ = w.Write([]byte(`{"results":[{"id":27205,"title":"盗梦空间","original_title":"Inception","release_date":"2010-07-16","overview":"tmdb overview","poster_path":"/p.jpg","vote_average":8.4}]}`))
		case "/movie/27205":
			record("tmdb:fetch")
			_, _ = w.Write([]byte(`{"id":27205,"title":"盗梦空间","original_title":"Inception","overview":"tmdb fallback overview","release_date":"2010-07-16","vote_average":8.4}`))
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
		t.Fatalf("SaveConfig: %v", err)
	}

	meta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		searchFn: func(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
			record("metatube:search")
			// Simulate a miss so the scraper must fall back to TMDB.
			return nil, nil
		},
	}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatalf("register metatube: %v", err)
	}

	item := createStage2AMovie(t, db, model.Item{
		ID:        "item-order",
		LibraryID: "lib-stage2a",
		Name:      "盗梦空间",
		Year:      2010,
	})

	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItem outcome=%q err=%v, want matched", outcome, err)
	}
	if !hasCall("metatube:search") || !hasCall("tmdb:search") {
		t.Fatalf("expected both metatube and tmdb searches, calls=%v", calls)
	}
	if callIndex("metatube:search") > callIndex("tmdb:search") {
		t.Fatalf("metatube should run before tmdb per fetcher order, calls=%v", calls)
	}
	var updated model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&updated).Error; err != nil {
		t.Fatal(err)
	}
	if updated.Overview != "tmdb fallback overview" {
		t.Fatalf("expected TMDB fallback metadata, got overview=%q", updated.Overview)
	}

	// Unavailable provider must be skipped without calling Search.
	meta.setAvailable(false)
	before := meta.searchCount()
	item2 := createStage2AMovie(t, db, model.Item{
		ID:        "item-unavailable",
		LibraryID: "lib-stage2a",
		Name:      "盗梦空间",
		Year:      2010,
	})
	outcome, err = svc.ScrapeItem(context.Background(), item2.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("unavailable skip scrape outcome=%q err=%v, want matched", outcome, err)
	}
	if meta.searchCount() != before {
		t.Fatalf("unavailable provider Search should be skipped, count before=%d after=%d", before, meta.searchCount())
	}
	var updated2 model.Item
	if err := db.Gorm.Where("id = ?", item2.ID).First(&updated2).Error; err != nil {
		t.Fatal(err)
	}
	if updated2.Overview != "tmdb fallback overview" {
		t.Fatalf("expected fallback to tmdb after unavailable skip, got overview=%q", updated2.Overview)
	}
}

func TestStage2AMetaTubeMatchQueueManualResolveAndNFO(t *testing.T) {
	svc, db, _ := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-stage2a", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherLocalImages},
		ImageFetcherOrder:    []string{model.FetcherLocalImages},
	})
	if err := svc.SaveConfig(TMDBConfig{
		APIKey:        "test-key",
		Language:      "zh-CN",
		AutoThreshold: 75,
		WriteNFO:      true,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	meta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		searchFn: func(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
			return []MetadataSearchResult{
				{Provider: "metatube", ProviderItemID: "javbus:ABC-123", Title: "ABC-123", Number: "ABC-123", Year: 2024},
				{Provider: "metatube", ProviderItemID: "javbus:ABC-124", Title: "ABC-123", Number: "ABC-123", Year: 2024},
			}, nil
		},
		fetchFn: func(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
			return &MetadataResult{
				Provider:       "metatube",
				ProviderItemID: req.ProviderItemID,
				Title:          "Changed Title Should Be Locked",
				Overview:       "resolved overview",
			}, nil
		},
	}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatalf("register metatube: %v", err)
	}

	item := createStage2AMovie(t, db, model.Item{
		ID:              "item-manual",
		LibraryID:       "lib-stage2a",
		Name:            "ABC-123",
		Year:            2024,
		ProviderIDsJSON: `{"Tmdb":"12345"}`,
	})

	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "queued" {
		t.Fatalf("ambiguous metatube scrape outcome=%q err=%v, want queued", outcome, err)
	}
	var queue model.ScrapeMatchQueue
	if err := db.Gorm.Where("item_id = ?", item.ID).First(&queue).Error; err != nil {
		t.Fatalf("expected queue row: %v", err)
	}
	if queue.Status != "pending" || queue.Provider != model.FetcherMetaTube || queue.ExternalID != "javbus:ABC-123" {
		t.Fatalf("unexpected queue row: status=%q provider=%q external_id=%q", queue.Status, queue.Provider, queue.ExternalID)
	}
	var candidates []MatchCandidate
	if err := json.Unmarshal([]byte(queue.CandidatesJSON), &candidates); err != nil || len(candidates) != 2 {
		t.Fatalf("expected 2 queued candidates, got %d err=%v", len(candidates), err)
	}

	if err := svc.UpdateItemMetadata(item.ID, MetadataUpdatePayload{LockedFields: []string{"name"}}); err != nil {
		t.Fatalf("lock name: %v", err)
	}
	// Empty external id must resolve from the queued provider/external_id.
	if err := svc.ResolveManualMatchByProvider(context.Background(), item.ID, "metatube", "movie", ""); err != nil {
		t.Fatalf("ResolveManualMatchByProvider: %v", err)
	}
	if meta.lastFetch().ProviderItemID != "javbus:ABC-123" {
		t.Fatalf("expected fetch by queued external id, got %q", meta.lastFetch().ProviderItemID)
	}
	if meta.afterCalls != 1 {
		t.Fatalf("expected AfterApply called once, got %d", meta.afterCalls)
	}

	var resolved model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&resolved).Error; err != nil {
		t.Fatal(err)
	}
	if resolved.Name != "ABC-123" {
		t.Fatalf("locked name should not be overwritten, got %q", resolved.Name)
	}
	if resolved.Overview != "resolved overview" {
		t.Fatalf("expected resolved overview, got %q", resolved.Overview)
	}
	var pids map[string]string
	if err := json.Unmarshal([]byte(resolved.ProviderIDsJSON), &pids); err != nil {
		t.Fatalf("unmarshal provider ids: %v", err)
	}
	if pids["MetaTube"] != "javbus:ABC-123" {
		t.Fatalf("expected MetaTube provider id, got %+v", pids)
	}
	if pids["Tmdb"] != "12345" {
		t.Fatalf("expected existing Tmdb provider id preserved, got %+v", pids)
	}
	if err := db.Gorm.Where("item_id = ?", item.ID).First(&queue).Error; err != nil {
		t.Fatal(err)
	}
	if queue.Status != "resolved" {
		t.Fatalf("expected queue status resolved, got %q", queue.Status)
	}

	nfoPath := filepath.Join(resolved.DirPath, "movie.nfo")
	raw, err := os.ReadFile(nfoPath)
	if err != nil {
		t.Fatalf("read written nfo: %v", err)
	}
	if !strings.Contains(string(raw), `<uniqueid type="MetaTube">javbus:ABC-123</uniqueid>`) {
		t.Fatalf("NFO missing MetaTube uniqueid: %s", string(raw))
	}
	parsed, ok := scanner.ReadFirstNFO(nfoPath)
	if !ok {
		t.Fatalf("ReadFirstNFO failed to parse written NFO")
	}
	if parsed.ProviderIDs()["MetaTube"] != "javbus:ABC-123" {
		t.Fatalf("NFO roundtrip MetaTube id mismatch: %+v", parsed.ProviderIDs())
	}
	if parsed.ProviderIDs()["Tmdb"] != "12345" {
		t.Fatalf("NFO roundtrip Tmdb id mismatch: %+v", parsed.ProviderIDs())
	}
}

func TestStage2AProviderImagesSavedLocally(t *testing.T) {
	svc, db, tmp := newStage2ATestService(t)
	createStage2ALibrary(t, db, "lib-stage2a", model.LibraryMetadataOptions{
		MetadataFetchers:     []string{model.FetcherMetaTube},
		MetadataFetcherOrder: []string{model.FetcherMetaTube},
		ImageFetchers:        []string{model.FetcherMetaTube},
		ImageFetcherOrder:    []string{model.FetcherMetaTube},
		AutoAddToCollection:  true,
	})
	if err := svc.SaveConfig(TMDBConfig{APIKey: "test-key", AutoThreshold: 75}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	pngData := []byte("\x89PNG\r\n\x1a\nstage2a-primary")
	jpgData := []byte("\xff\xd8\xff\xe0stage2a-backdrop")
	meta := &stage2aMetadataProvider{
		id:        model.FetcherMetaTube,
		available: true,
		searchFn: func(ctx context.Context, req MetadataSearchRequest) ([]MetadataSearchResult, error) {
			return []MetadataSearchResult{
				{Provider: "metatube", ProviderItemID: "javbus:XYZ-001", Title: "XYZ-001", Number: "XYZ-001", Year: 2024},
			}, nil
		},
		fetchFn: func(ctx context.Context, req MetadataFetchRequest) (*MetadataResult, error) {
			return &MetadataResult{
				Provider:       "metatube",
				ProviderItemID: req.ProviderItemID,
				Title:          "XYZ Title",
				Overview:       "XYZ Overview",
				CollectionName: "XYZ Collection",
				PosterURL:      "http://10.0.0.1/internal-poster.jpg",
				BackdropURL:    "http://10.0.0.1/internal-backdrop.jpg",
			}, nil
		},
	}
	if err := svc.RegisterMetadataProvider(meta); err != nil {
		t.Fatalf("register metatube metadata: %v", err)
	}
	imgP := &stage2aImageProvider{
		id:        model.FetcherMetaTube,
		available: true,
		fetchFn: func(ctx context.Context, req ProviderImageRequest) ([]ProviderImage, error) {
			switch strings.ToLower(req.Kind) {
			case "primary":
				return []ProviderImage{{Provider: "metatube", Kind: "primary", URL: "http://10.0.0.1/internal-poster.jpg", Data: pngData, ContentType: "image/png", Width: 800, Height: 1200}}, nil
			case "backdrop":
				return []ProviderImage{{Provider: "metatube", Kind: "backdrop", URL: "http://10.0.0.1/internal-backdrop.jpg", Data: jpgData, ContentType: "image/jpeg", Width: 1920, Height: 1080}}, nil
			}
			return nil, nil
		},
	}
	if err := svc.RegisterImageProvider(imgP); err != nil {
		t.Fatalf("register metatube image: %v", err)
	}

	item := createStage2AMovie(t, db, model.Item{
		ID:        "item-images",
		LibraryID: "lib-stage2a",
		Name:      "XYZ-001",
		Year:      2024,
	})
	outcome, err := svc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("image scrape outcome=%q err=%v, want matched", outcome, err)
	}
	var updated model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&updated).Error; err != nil {
		t.Fatal(err)
	}
	if updated.CollectionName != "XYZ Collection" {
		t.Fatalf("expected collection applied, got %q", updated.CollectionName)
	}

	var images []model.ItemImage
	if err := db.Gorm.Where("item_id = ?", item.ID).Order("kind asc, index_num asc").Find(&images).Error; err != nil {
		t.Fatalf("query item images: %v", err)
	}
	if len(images) != 2 {
		t.Fatalf("expected 2 local images, got %d: %+v", len(images), images)
	}
	byKind := map[string]model.ItemImage{}
	for _, img := range images {
		byKind[img.Kind] = img
	}
	for _, tc := range []struct {
		kind string
		data []byte
		ext  string
	}{
		{"Primary", pngData, ".png"},
		{"Backdrop", jpgData, ".jpg"},
	} {
		img, ok := byKind[tc.kind]
		if !ok {
			t.Fatalf("missing image kind %s, got %+v", tc.kind, images)
		}
		if img.SourceType != "local" {
			t.Fatalf("expected local source for %s, got %q", tc.kind, img.SourceType)
		}
		if strings.Contains(img.SourceRef, "http") || strings.Contains(img.SourceRef, "10.0.0.1") {
			t.Fatalf("source ref must be local path, got %q", img.SourceRef)
		}
		if !strings.HasPrefix(img.SourceRef, filepath.Join(tmp, "data")) {
			t.Fatalf("expected local path under data dir, got %q", img.SourceRef)
		}
		if !strings.HasSuffix(img.SourceRef, tc.ext) {
			t.Fatalf("expected %s extension, got %q", tc.ext, img.SourceRef)
		}
		got, err := os.ReadFile(img.SourceRef)
		if err != nil {
			t.Fatalf("read saved image %s: %v", img.SourceRef, err)
		}
		if string(got) != string(tc.data) {
			t.Fatalf("saved image bytes mismatch for %s", tc.kind)
		}
	}
}
