package server_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestSTRM302EndToEnd(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	// Mock upstream OpenList / intermediate 302 server + 206 proxyable endpoint.
	cdnURL1 := "https://cdnfhnfile.115cdn.net/movie1.mkv?t=" + "2147483000"
	cdnURL2 := "https://cdnfhnfile.115cdn.net/movie1-updated.mkv?t=" + "2147483000"
	var upstreamHits atomic.Int64
	var gotUA atomic.Value

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/d/115/Dune.mkv":
			upstreamHits.Add(1)
			gotUA.Store(r.UserAgent())
			http.Redirect(w, r, cdnURL1, http.StatusFound)
		case "/d/115/Dune-v2.mkv":
			upstreamHits.Add(1)
			http.Redirect(w, r, cdnURL2, http.StatusFound)
		case "/proxy/sample.mp4":
			payload := []byte("0123456789abcdef")
			if r.Header.Get("Range") == "bytes=4-7" {
				w.Header().Set("Content-Type", "video/mp4")
				w.Header().Set("Content-Range", "bytes 4-7/16")
				w.Header().Set("Accept-Ranges", "bytes")
				w.WriteHeader(http.StatusPartialContent)
				_, _ = w.Write(payload[4:8])
				return
			}
			w.Header().Set("Content-Type", "video/mp4")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(payload)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	// Create media directory with two .strm files.
	mediaDir := filepath.Join(tmp, "strm-movies")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	duneStrmPath := filepath.Join(mediaDir, "Dune (2021).mkv.strm")
	if err := os.WriteFile(duneStrmPath, []byte(upstream.URL+"/d/115/Dune.mkv\n"), 0o644); err != nil {
		t.Fatalf("write strm: %v", err)
	}
	proxyStrmPath := filepath.Join(mediaDir, "Proxy Sample (2022).mp4.strm")
	if err := os.WriteFile(proxyStrmPath, []byte(upstream.URL+"/proxy/sample.mp4\n"), 0o644); err != nil {
		t.Fatalf("write proxy strm: %v", err)
	}

	// Setup admin and login.
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite STRM302 Test",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	login := decodeObject(t, rec.Body.Bytes())
	token := login["AccessToken"].(string)
	uid := login["User"].(map[string]any)["Id"].(string)

	// Create library and scan synchronously.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", token, map[string]any{
		"name":  "STRM Movies",
		"kind":  "movies",
		"paths": []string{mediaDir},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create library failed: %d %s", rec.Code, rec.Body.String())
	}
	lib := decodeObject(t, rec.Body.Bytes())
	libID := lib["id"].(string)
	if _, err := srv.Scanner.ScanLibrary(context.Background(), libID); err != nil {
		t.Fatalf("scan library: %v", err)
	}

	// Fetch scanned items.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+libID+"&Recursive=true&IncludeItemTypes=Movie&Fields=Path", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list items failed: %d %s", rec.Code, rec.Body.String())
	}
	listResp := decodeObject(t, rec.Body.Bytes())
	rawItems := listResp["Items"].([]any)
	var duneID, proxyID string
	for _, it := range rawItems {
		m := it.(map[string]any)
		name, _ := m["Name"].(string)
		if strings.Contains(name, "Dune") {
			duneID = m["Id"].(string)
			// Before enabling rules, light-source Path exposes raw StrmURL.
			if p, _ := m["Path"].(string); p != upstream.URL+"/d/115/Dune.mkv" {
				t.Fatalf("expected raw strm URL before rules enabled, got %q", p)
			}
		} else if strings.Contains(name, "Proxy") {
			proxyID = m["Id"].(string)
		}
	}
	if duneID == "" || proxyID == "" {
		t.Fatalf("missing scanned items: dune=%q proxy=%q", duneID, proxyID)
	}

	// Configure STRM 302 rules via Admin API.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/strm302/config", token, map[string]any{
		"enabled":             true,
		"read_disk_on_play":   true,
		"probe_concurrency":   2,
		"default_ttl_seconds": 300,
		"rules": []map[string]any{
			{
				"name":                 "OpenList Follow",
				"enabled":              true,
				"match_type":           "prefix",
				"match_pattern":        upstream.URL + "/d/",
				"mode":                 "http_follow",
				"max_hops":             3,
				"forward_user_agent":   true,
				"allow_proxy_fallback": false,
			},
			{
				"name":                 "Proxy Fallback Rule",
				"enabled":              true,
				"match_type":           "prefix",
				"match_pattern":        upstream.URL + "/proxy/",
				"mode":                 "http_follow",
				"max_hops":             2,
				"forward_user_agent":   true,
				"allow_proxy_fallback": true,
			},
		},
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update strm302 config failed: %d %s", rec.Code, rec.Body.String())
	}

	// 1. PlaybackInfo must hide the internal upstream URL and present Protocol="File" + DirectStreamUrl.
	rec = doJSON(t, h, http.MethodPost, "/emby/Items/"+duneID+"/PlaybackInfo", token, map[string]any{})
	if rec.Code != http.StatusOK {
		t.Fatalf("PlaybackInfo failed: %d %s", rec.Code, rec.Body.String())
	}
	pb := decodeObject(t, rec.Body.Bytes())
	ms := pb["MediaSources"].([]any)[0].(map[string]any)
	if ms["Protocol"] != "File" || ms["IsRemote"] != false {
		t.Fatalf("expected Protocol=File IsRemote=false for intercepted STRM, got %+v", ms)
	}
	if gotPath, _ := ms["Path"].(string); strings.HasPrefix(gotPath, "http") {
		t.Fatalf("PlaybackInfo leaked internal upstream URL in Path: %q", gotPath)
	}
	directURL, _ := ms["DirectStreamUrl"].(string)
	if !strings.HasPrefix(directURL, "/Videos/"+duneID+"/stream.") {
		t.Fatalf("unexpected DirectStreamUrl: %q", directURL)
	}

	// 2. Light-source /Items?Fields=Path must ALSO hide internal URL after rules are enabled.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+libID+"&Recursive=true&IncludeItemTypes=Movie&Fields=Path", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("list items after enable failed: %d %s", rec.Code, rec.Body.String())
	}
	for _, it := range decodeObject(t, rec.Body.Bytes())["Items"].([]any) {
		m := it.(map[string]any)
		if m["Id"] == duneID {
			if p, _ := m["Path"].(string); strings.HasPrefix(p, "http") {
				t.Fatalf("Item list leaked internal upstream URL in Path: %q", p)
			}
		}
	}

	// 3. Stream endpoint resolves upstream 302 with forwarded UA and caches result.
	req := httptest.NewRequest(http.MethodGet, "/emby"+directURL, nil)
	req.Header.Set("User-Agent", "Infuse-Direct/8.1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusFound {
		t.Fatalf("expected 302 Found, got %d %s", w.Code, w.Body.String())
	}
	if loc := w.Header().Get("Location"); loc != cdnURL1 {
		t.Fatalf("expected Location=%q, got %q", cdnURL1, loc)
	}
	if ua, _ := gotUA.Load().(string); ua != "Infuse-Direct/8.1" {
		t.Fatalf("expected forwarded UA Infuse-Direct/8.1, got %q", ua)
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("expected 1 upstream hit, got %d", upstreamHits.Load())
	}

	// Second request with same UA should hit cache.
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, req)
	if w2.Code != http.StatusFound || w2.Header().Get("Location") != cdnURL1 {
		t.Fatalf("expected cached 302, got %d %q", w2.Code, w2.Header().Get("Location"))
	}
	if upstreamHits.Load() != 1 {
		t.Fatalf("expected cache hit without upstream call, got %d hits", upstreamHits.Load())
	}

	// 4. ReadDiskOnPlay picks up updated .strm content on disk without rescanning.
	if err := os.WriteFile(duneStrmPath, []byte(upstream.URL+"/d/115/Dune-v2.mkv\n"), 0o644); err != nil {
		t.Fatalf("rewrite strm: %v", err)
	}
	w3 := httptest.NewRecorder()
	h.ServeHTTP(w3, req)
	if w3.Code != http.StatusFound || w3.Header().Get("Location") != cdnURL2 {
		t.Fatalf("expected updated disk strm target %q, got %d %q", cdnURL2, w3.Code, w3.Header().Get("Location"))
	}

	// 5. Opt-in proxy fallback streams 206 Partial Content cleanly.
	proxyReq := httptest.NewRequest(http.MethodGet, "/emby/Videos/"+proxyID+"/stream.mp4?api_key="+token, nil)
	proxyReq.Header.Set("Range", "bytes=4-7")
	pw := httptest.NewRecorder()
	h.ServeHTTP(pw, proxyReq)
	if pw.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content via proxy fallback, got %d %s", pw.Code, pw.Body.String())
	}
	if pw.Body.String() != "4567" {
		t.Fatalf("expected proxied range body '4567', got %q", pw.Body.String())
	}

	// 6. Admin online test endpoint returns hop trace + ok=true.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/strm302/test", token, map[string]any{
		"url":        upstream.URL + "/d/115/Dune.mkv",
		"user_agent": "Yamby/1.6",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("test strm302 failed: %d %s", rec.Code, rec.Body.String())
	}
	testResp := decodeObject(t, rec.Body.Bytes())
	if ok, _ := testResp["ok"].(bool); !ok {
		t.Fatalf("expected test ok=true, got %+v", testResp)
	}

	// 7. Clear cache endpoint succeeds.
	rec = doJSON(t, h, http.MethodDelete, "/api/admin/strm302/cache", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("clear cache failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = time.Now()
}
