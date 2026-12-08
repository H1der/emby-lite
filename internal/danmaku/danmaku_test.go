package danmaku

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync/atomic"
	"testing"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func openTestDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("migrate test db: %v", err)
	}
	t.Cleanup(func() {
		_ = db.Close()
	})
	return db
}

func TestParseDandanCommentAndDownsample(t *testing.T) {
	c1, ok := ParseDandanComment("12.5,1,16777215,u1", "前方高能")
	if !ok || c1.Mode != 0 || c1.Color != "#ffffff" || c1.Time != 12.5 || c1.Text != "前方高能" {
		t.Fatalf("unexpected scroll comment: %+v ok=%v", c1, ok)
	}
	cTop, ok := ParseDandanComment("30,5,16711680,u2", "顶部弹幕")
	if !ok || cTop.Mode != 1 || cTop.Color != "#ff0000" {
		t.Fatalf("unexpected top comment: %+v ok=%v", cTop, ok)
	}
	cBottom, ok := ParseDandanComment("45.2,4,255,u3", "底部弹幕")
	if !ok || cBottom.Mode != 2 || cBottom.Color != "#0000ff" {
		t.Fatalf("unexpected bottom comment: %+v ok=%v", cBottom, ok)
	}
	if _, ok := ParseDandanComment("bad", "empty"); ok {
		t.Fatalf("expected invalid p string to be rejected")
	}

	many := make([]Comment, 100)
	for i := range many {
		many[i] = Comment{Time: float64(i), Text: "x"}
	}
	sampled := DownsampleComments(many, 10)
	if len(sampled) != 10 {
		t.Fatalf("expected 10 sampled comments, got %d", len(sampled))
	}
	if sampled[0].Time != 0 || sampled[9].Time != 90 {
		t.Fatalf("expected uniform sampling across timeline, got first=%v last=%v", sampled[0].Time, sampled[9].Time)
	}
}

func TestServiceAutoMatchCacheSignatureAndBindings(t *testing.T) {
	var commentHits atomic.Int32
	var lastSigValid atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		appID := r.Header.Get("X-AppId")
		ts := r.Header.Get("X-Timestamp")
		sig := r.Header.Get("X-Signature")
		if appID == "my-app" && ts != "" {
			sum := sha256.Sum256([]byte(appID + ts + r.URL.Path + "my-secret"))
			expected := base64.StdEncoding.EncodeToString(sum[:])
			if sig == expected {
				lastSigValid.Store(true)
			}
		}

		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/match":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"isMatched": true,
				"matches": []map[string]any{
					{
						"episodeId":    10001,
						"animeId":      100,
						"animeTitle":   "测试番剧",
						"episodeTitle": "第1话",
					},
				},
			})
		case "/api/v2/bangumi/200":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"bangumi": map[string]any{
					"animeId":    200,
					"animeTitle": "手动绑定番剧",
					"episodes": []map[string]any{
						{"episodeId": 20001, "episodeTitle": "第1集 开始", "episodeNumber": "1"},
						{"episodeId": 20002, "episodeTitle": "第2集 继续", "episodeNumber": "2"},
					},
				},
			})
		case "/api/v2/comment/10001":
			commentHits.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"comments": []map[string]any{
					{"p": "20.0,1,16777215,1", "m": "第二条"},
					{"p": "5.5,5,16711680,2", "m": "第一条"},
					{"p": "5.5,5,16711680,99", "m": "第一条"},
				},
			})
		case "/api/v2/comment/20002":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"comments": []map[string]any{
					{"p": "8.0,4,65280,3", "m": "第二集弹幕"},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	db := openTestDB(t)
	cacheDir := t.TempDir()
	svc := NewService(db, nil, cacheDir)

	// Save config with signature credentials
	savedCfg, err := svc.SavePublicConfig(PublicConfig{
		Enabled:       true,
		APIURL:        srv.URL,
		AppID:         "my-app",
		AppSecret:     "my-secret",
		ChConvert:     1,
		CacheTTLHours: 24,
		MaxComments:   8000,
	})
	if err != nil {
		t.Fatalf("save config: %v", err)
	}
	if !savedCfg.HasAppSecret || savedCfg.AppSecret != "" {
		t.Fatalf("expected app_secret masked in public config: %+v", savedCfg)
	}

	series := model.Item{ID: "series-1", LibraryID: "lib-1", Type: "Series", Name: "测试番剧", ScanKey: "series-1"}
	ep1 := model.Item{ID: "ep-1", LibraryID: "lib-1", SeriesID: "series-1", Type: "Episode", Name: "第一集", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep-1"}
	ep2 := model.Item{ID: "ep-2", LibraryID: "lib-1", SeriesID: "series-1", Type: "Episode", Name: "第二集", SeasonNum: 1, EpisodeNum: 2, ScanKey: "ep-2"}
	for _, it := range []model.Item{series, ep1, ep2} {
		if err := db.Gorm.Create(&it).Error; err != nil {
			t.Fatalf("seed item %s: %v", it.ID, err)
		}
	}

	// 1. Auto-match ep1 + verify sorting & signature
	res1, err := svc.ResolveForItem(context.Background(), &ep1, 0, false)
	if err != nil {
		t.Fatalf("resolve ep1: %v", err)
	}
	if !res1.Enabled || !res1.Matched || res1.EpisodeID != 10001 || res1.FromCache {
		t.Fatalf("unexpected res1: %+v", res1)
	}
	if len(res1.Comments) != 2 || res1.Comments[0].Text != "第一条" || res1.Comments[0].Mode != 1 {
		t.Fatalf("expected sorted comments, got %+v", res1.Comments)
	}
	if !lastSigValid.Load() {
		t.Fatalf("expected valid DandanPlay v2 X-Signature header")
	}

	// 2. Second resolve hits disk cache
	res1Cached, err := svc.ResolveForItem(context.Background(), &ep1, 0, false)
	if err != nil || !res1Cached.FromCache {
		t.Fatalf("expected cache hit on second resolve, err=%v res=%+v", err, res1Cached)
	}
	if commentHits.Load() != 1 {
		t.Fatalf("expected upstream comment hits=1, got %d", commentHits.Load())
	}

	// 3. Force refresh bypasses cache
	if _, err := svc.ResolveForItem(context.Background(), &ep1, 0, true); err != nil {
		t.Fatalf("refresh ep1: %v", err)
	}
	if commentHits.Load() != 2 {
		t.Fatalf("expected upstream comment hits=2 after refresh, got %d", commentHits.Load())
	}

	// 4. Save season-level binding on ep1 -> resolving ep2 automatically picks episode 20002!
	if _, err := svc.SaveBinding(&ep1, BindingInput{
		Scope:        "season",
		AnimeID:      200,
		AnimeTitle:   "手动绑定番剧",
		EpisodeID:    20001,
		EpisodeTitle: "第1集 开始",
	}, "user-1"); err != nil {
		t.Fatalf("save season binding: %v", err)
	}
	res2, err := svc.ResolveForItem(context.Background(), &ep2, 0, false)
	if err != nil {
		t.Fatalf("resolve ep2 with season binding: %v", err)
	}
	if !res2.Matched || res2.BindingScope != "season" || res2.EpisodeID != 20002 {
		t.Fatalf("expected ep2 to resolve via season binding to 20002, got %+v", res2)
	}
	if len(res2.Comments) != 1 || res2.Comments[0].Text != "第二集弹幕" || res2.Comments[0].Mode != 2 {
		t.Fatalf("unexpected ep2 comments: %+v", res2.Comments)
	}

	// 5. Clear binding & cache
	if err := svc.DeleteBinding(&ep1, true); err != nil {
		t.Fatalf("delete binding: %v", err)
	}
	removed, err := svc.ClearCache()
	if err != nil || removed < 2 {
		t.Fatalf("expected >=2 cache files cleared, got removed=%d err=%v", removed, err)
	}
}
