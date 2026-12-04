package strm302

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/cache"
	"emby-lite/internal/config"
	"emby-lite/internal/database"
)

func openTestDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestNormalizeStrmURL(t *testing.T) {
	u1, err := NormalizeStrmURL("http://127.0.0.1:5244/d/115/沙丘 (2021)/沙丘 [4K].mkv?sign=abc")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want1 := "http://127.0.0.1:5244/d/115/%E6%B2%99%E4%B8%98%20%282021%29/%E6%B2%99%E4%B8%98%20%5B4K%5D.mkv?sign=abc"
	if u1 != want1 {
		t.Fatalf("got %q, want %q", u1, want1)
	}

	// Already percent-encoded URL must not be double-encoded.
	u2, err := NormalizeStrmURL(want1)
	if err != nil {
		t.Fatalf("unexpected error on encoded url: %v", err)
	}
	if u2 != want1 {
		t.Fatalf("double-encoded: got %q, want %q", u2, want1)
	}
}

func TestExtractURLExpiryAndEffectiveTTL(t *testing.T) {
	now := time.Unix(1700000000, 0)
	expTs := now.Add(120 * time.Second).Unix()

	for _, u := range []string{
		fmt.Sprintf("https://cdn.115cdn.net/movie.mkv?t=%d&u=1", expTs),
		fmt.Sprintf("https://oss.example.com/movie.mkv?Expires=%d", expTs),
		fmt.Sprintf("https://cdn.example.com/movie.mkv?auth_key=%d-0-0-deadbeef", expTs),
	} {
		exp, ok := ExtractURLExpiry(u, now)
		if !ok || exp.Unix() != expTs {
			t.Fatalf("ExtractURLExpiry(%q) = (%v, %v), want %d", u, exp, ok, expTs)
		}
		eff := computeEffectiveTTL(300*time.Second, u, now)
		if eff != 90*time.Second {
			t.Fatalf("computeEffectiveTTL = %v, want 90s", eff)
		}
	}
}

func TestHTTPFollowMultiHopAndUAPassthroughAndSingleflight(t *testing.T) {
	db := openTestDB(t)
	mem := cache.NewMemoryStore(256)
	t.Cleanup(func() { _ = mem.Close() })
	mgr := NewManager(db, mem)

	var hop1Hits atomic.Int64
	var lastUA atomic.Value
	var lastRange atomic.Value
	cdnTarget := fmt.Sprintf("https://cdnfhnfile.115cdn.net/video.mkv?t=%d", time.Now().Add(10*time.Minute).Unix())

	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/d/115/movie.mkv":
			hop1Hits.Add(1)
			lastUA.Store(r.UserAgent())
			lastRange.Store(r.Header.Get("Range"))
			time.Sleep(30 * time.Millisecond) // allow concurrent requests to coalesce in singleflight
			http.Redirect(w, r, srv.URL+"/internal/step2", http.StatusFound)
		case "/internal/step2":
			http.Redirect(w, r, cdnTarget, http.StatusFound)
		case "/direct200":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("raw-video-bytes"))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	_, err := mgr.SavePublicConfig(context.Background(), PublicConfig{
		Enabled:           true,
		DefaultTTLSeconds: 300,
		Rules: []PublicRule{
			{
				Name:             "OpenList Follow",
				Enabled:          true,
				MatchType:        MatchPrefix,
				MatchPattern:     srv.URL + "/d/",
				Mode:             ModeHTTPFollow,
				MaxHops:          3,
				ForwardUserAgent: true,
			},
			{
				Name:               "No Proxy 200",
				Enabled:            true,
				MatchType:          MatchPrefix,
				MatchPattern:       srv.URL + "/direct200",
				Mode:               ModeHTTPFollow,
				ForwardUserAgent:   true,
				AllowProxyFallback: false,
			},
		},
	})
	if err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}

	rawURL := srv.URL + "/d/115/movie.mkv"
	if !mgr.ShouldInterceptURL(rawURL) {
		t.Fatalf("expected ShouldInterceptURL=true")
	}
	if mgr.ShouldInterceptURL("https://other.example.com/a.mkv") {
		t.Fatalf("expected unmatched URL not intercepted")
	}

	// Fire 8 concurrent requests with the same UA -> singleflight should hit upstream exactly once.
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest(http.MethodGet, "/Videos/1/stream.mkv", nil)
			req.Header.Set("User-Agent", "Infuse-Direct/8.0")
			res, err := mgr.Resolve(context.Background(), req, rawURL)
			if err != nil {
				errs <- err
				return
			}
			if res.Action != ActionRedirect || res.TargetURL != cdnTarget {
				errs <- fmt.Errorf("unexpected resolution: %+v", res)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent resolve error: %v", err)
	}
	if hop1Hits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit due to singleflight, got %d", hop1Hits.Load())
	}
	if gotUA, _ := lastUA.Load().(string); gotUA != "Infuse-Direct/8.0" {
		t.Fatalf("expected forwarded UA Infuse-Direct/8.0, got %q", gotUA)
	}
	if gotRng, _ := lastRange.Load().(string); gotRng != "bytes=0-0" {
		t.Fatalf("expected Range bytes=0-0, got %q", gotRng)
	}

	// Next call with same UA should hit cache.
	reqSame := httptest.NewRequest(http.MethodGet, "/Videos/1/stream.mkv", nil)
	reqSame.Header.Set("User-Agent", "Infuse-Direct/8.0")
	resCached, err := mgr.Resolve(context.Background(), reqSame, rawURL)
	if err != nil || !resCached.Cached || resCached.TargetURL != cdnTarget {
		t.Fatalf("expected cache hit, got res=%+v err=%v", resCached, err)
	}
	if hop1Hits.Load() != 1 {
		t.Fatalf("cache hit should not call upstream, hits=%d", hop1Hits.Load())
	}

	// Different UA must miss UA-keyed cache and hit upstream again.
	reqOtherUA := httptest.NewRequest(http.MethodGet, "/Videos/1/stream.mkv", nil)
	reqOtherUA.Header.Set("User-Agent", "Yamby/1.5")
	resOther, err := mgr.Resolve(context.Background(), reqOtherUA, rawURL)
	if err != nil || resOther.Cached || resOther.TargetURL != cdnTarget {
		t.Fatalf("expected fresh resolve for different UA, got res=%+v err=%v", resOther, err)
	}
	if hop1Hits.Load() != 2 {
		t.Fatalf("expected 2 upstream hits across 2 UAs, got %d", hop1Hits.Load())
	}

	// Upstream 200 with allow_proxy_fallback=false should return error.
	req200 := httptest.NewRequest(http.MethodGet, "/Videos/2/stream.mkv", nil)
	if _, err := mgr.Resolve(context.Background(), req200, srv.URL+"/direct200"); err == nil {
		t.Fatalf("expected error on upstream 200 when allow_proxy_fallback=false")
	}

	// Enable allow_proxy_fallback=true and verify ActionProxy.
	pub := mgr.GetPublicConfig()
	pub.Rules[1].AllowProxyFallback = true
	if _, err := mgr.SavePublicConfig(context.Background(), pub); err != nil {
		t.Fatalf("update rule: %v", err)
	}
	resProxy, err := mgr.Resolve(context.Background(), req200, srv.URL+"/direct200")
	if err != nil || resProxy.Action != ActionProxy {
		t.Fatalf("expected ActionProxy, got res=%+v err=%v", resProxy, err)
	}
}

func TestOpenListAPIAndSecretPersistence(t *testing.T) {
	db := openTestDB(t)
	mem := cache.NewMemoryStore(256)
	t.Cleanup(func() { _ = mem.Close() })
	mgr := NewManager(db, mem)

	const wantToken = "openlist-secret-token-xyz"
	const cdnURL = "https://cdn.example.com/115/file.mkv?sign=ok"

	var gotPath, gotToken, gotUA, gotXFF string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/fs/get" || r.Method != http.MethodPost {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		gotToken = r.Header.Get("Authorization")
		gotUA = r.UserAgent()
		gotXFF = r.Header.Get("X-Forwarded-For")
		var body openListFsGetReq
		_ = json.NewDecoder(r.Body).Decode(&body)
		gotPath = body.Path
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":    200,
			"message": "success",
			"data": map[string]any{
				"name":    "沙丘.mkv",
				"raw_url": cdnURL,
			},
		})
	}))
	defer srv.Close()

	saved, err := mgr.SavePublicConfig(context.Background(), PublicConfig{
		Enabled: true,
		Rules: []PublicRule{{
			Name:             "OpenList API",
			Enabled:          true,
			MatchType:        MatchPrefix,
			MatchPattern:     "http://openlist:5244/d/",
			Mode:             ModeOpenListAPI,
			OpenListBaseURL:  srv.URL,
			OpenListToken:    wantToken,
			ForwardUserAgent: true,
		}},
	})
	if err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}
	if !saved.Rules[0].HasOpenListToken || saved.Rules[0].OpenListToken != "" {
		t.Fatalf("token must be write-only and masked, got %+v", saved.Rules[0])
	}

	// Re-save with empty OpenListToken -> must preserve encrypted token.
	saved.Rules[0].Name = "OpenList API Updated"
	saved2, err := mgr.SavePublicConfig(context.Background(), saved)
	if err != nil || !saved2.Rules[0].HasOpenListToken {
		t.Fatalf("expected preserved token on re-save, got %+v err=%v", saved2, err)
	}

	req := httptest.NewRequest(http.MethodGet, "/Videos/1/stream.mkv", nil)
	req.Header.Set("User-Agent", "VidHub/2.0")
	req.Header.Set("X-Forwarded-For", "203.0.113.5")

	res, err := mgr.Resolve(context.Background(), req, "http://openlist:5244/d/115/沙丘 (2021)/沙丘.mkv?sign=old")
	if err != nil {
		t.Fatalf("Resolve openlist_api: %v", err)
	}
	if res.Action != ActionRedirect || res.TargetURL != cdnURL {
		t.Fatalf("unexpected resolution: %+v", res)
	}
	if gotPath != "/115/沙丘 (2021)/沙丘.mkv" {
		t.Fatalf("got openlist path %q", gotPath)
	}
	if gotToken != wantToken {
		t.Fatalf("got token %q, want %q", gotToken, wantToken)
	}
	if gotUA != "VidHub/2.0" || gotXFF != "203.0.113.5" {
		t.Fatalf("expected UA=VidHub/2.0 XFF=203.0.113.5, got UA=%q XFF=%q", gotUA, gotXFF)
	}
}
