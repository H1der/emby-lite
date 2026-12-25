package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/scraper"

	"github.com/gin-gonic/gin"
)

type metatubeSkipProbeProvider struct {
	calls atomic.Int32
}

func (p *metatubeSkipProbeProvider) ID() string   { return "metatube" }
func (p *metatubeSkipProbeProvider) Name() string { return "MetaTube" }
func (p *metatubeSkipProbeProvider) Search(_ context.Context, req scraper.MetadataSearchRequest) ([]scraper.MetadataSearchResult, error) {
	p.calls.Add(1)
	return []scraper.MetadataSearchResult{{Provider: "metatube", ProviderItemID: "javbus:ABC-123", Title: req.Query}}, nil
}
func (p *metatubeSkipProbeProvider) Fetch(_ context.Context, _ scraper.MetadataFetchRequest) (*scraper.MetadataResult, error) {
	return nil, nil
}

func TestManualTMDBSearchRejectsMetaTubeForNonMovieItem(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = tmp
	cfg.Database.SQLitePath = filepath.Join(tmp, "server.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Gorm.Create(&model.Item{
		ID:        "series-mt",
		LibraryID: "lib-mt",
		Type:      "Series",
		Name:      "Series Item",
		ScanKey:   "series-mt",
	}).Error; err != nil {
		t.Fatal(err)
	}
	h := &AdminHandler{db: db, scraper: scraper.NewService(db)}

	for _, typ := range []string{"Series", "Season", "Episode", "BoxSet"} {
		id := "item-" + strings.ToLower(typ)
		if typ != "Series" {
			if err := db.Gorm.Create(&model.Item{
				ID:        id,
				LibraryID: "lib-mt",
				Type:      typ,
				Name:      "Non Movie",
				ScanKey:   id,
			}).Error; err != nil {
				t.Fatal(err)
			}
		} else {
			id = "series-mt"
		}
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		body := `{"query":"ABC-123","media_type":"movie","source":"metatube","item_id":"` + id + `"}`
		c.Request = httptest.NewRequest(http.MethodPost, "/api/scraper/search", strings.NewReader(body))
		c.Request.Header.Set("Content-Type", "application/json")
		h.ManualTMDBSearch(c)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "仅支持 Movie") {
			t.Fatalf("%s MetaTube manual search status=%d body=%s", typ, w.Code, w.Body.String())
		}
	}
}

func TestManualTMDBSearchSkipsMetaTubeForBoxSetWithoutSource(t *testing.T) {
	gin.SetMode(gin.TestMode)
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = tmp
	cfg.Database.SQLitePath = filepath.Join(tmp, "server.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })

	if err := db.Gorm.Create(&model.Library{
		ID:                  "lib-boxset",
		Name:                "BoxSet Library",
		Kind:                "movies",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube","tmdb"],"metadata_fetcher_order":["metatube","tmdb"]}`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Item{
		ID:        "boxset-item",
		LibraryID: "lib-boxset",
		Type:      "BoxSet",
		Name:      "ABC-123 Collection",
		ScanKey:   "boxset-item",
	}).Error; err != nil {
		t.Fatal(err)
	}

	mockTMDB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/search/movie" {
			t.Errorf("unexpected TMDB request: %s", r.URL.String())
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte(`{"results":[{"id":123,"title":"ABC-123","release_date":"2024-01-01","vote_average":8.0}]}`))
	}))
	defer mockTMDB.Close()

	svc := scraper.NewService(db)
	if err := svc.SaveConfig(scraper.TMDBConfig{
		APIKey:     "test-api-key",
		APIBaseURL: mockTMDB.URL,
		Language:   "zh-CN",
	}); err != nil {
		t.Fatal(err)
	}
	probe := &metatubeSkipProbeProvider{}
	if err := svc.RegisterMetadataProvider(probe); err != nil {
		t.Fatal(err)
	}
	h := &AdminHandler{db: db, scraper: svc}

	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	body := `{"query":"ABC-123","media_type":"movie","item_id":"boxset-item"}`
	c.Request = httptest.NewRequest(http.MethodPost, "/api/scraper/search", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/json")
	h.ManualTMDBSearch(c)

	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if got := probe.calls.Load(); got != 0 {
		t.Fatalf("MetaTube search calls = %d, want 0 for BoxSet default order", got)
	}
	if !strings.Contains(w.Body.String(), `"provider":"tmdb"`) || !strings.Contains(w.Body.String(), `"provider_id":123`) {
		t.Fatalf("expected TMDB candidate, body=%s", w.Body.String())
	}
}
