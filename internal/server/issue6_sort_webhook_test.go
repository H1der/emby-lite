package server_test

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"emby-lite/internal/webhook"
)

func TestIssue6SeriesSortingLatestAndWebhookDelivery(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	var mu sync.Mutex
	var received []webhook.Payload
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		var raw []byte
		if strings.EqualFold(mediaType, "multipart/form-data") {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			raw = []byte(r.FormValue("data"))
		} else {
			raw, _ = io.ReadAll(r.Body)
		}
		var p webhook.Payload
		if err := json.Unmarshal(raw, &p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, p)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer receiver.Close()

	waitEvent := func(wantEvent string, check func(webhook.Payload) bool) webhook.Payload {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			for _, p := range received {
				if p.Event == wantEvent && (check == nil || check(p)) {
					mu.Unlock()
					return p
				}
			}
			mu.Unlock()
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for webhook event %q", wantEvent)
		return webhook.Payload{}
	}

	// Setup admin and authenticate.
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "Issue6 Test",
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
	tok, _ := login["AccessToken"].(string)
	uid := login["User"].(map[string]any)["Id"].(string)

	// Register webhook rule subscribed to library.new.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/webhooks", tok, map[string]any{
		"name":            "TG Bot Bridge",
		"url":             receiver.URL + "/webhook",
		"content_type":    "application/json",
		"enabled":         true,
		"events":          []string{webhook.EventLibraryNew},
		"group_by_series": true,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create webhook failed: %d %s", rec.Code, rec.Body.String())
	}

	// Create TV and Movie libraries.
	tvRoot := filepath.Join(tmp, "tv")
	mvRoot := filepath.Join(tmp, "movies")
	showAlphaDir := filepath.Join(tvRoot, "Alpha Show", "Season 01")
	showBetaDir := filepath.Join(tvRoot, "Beta Show", "Season 01")
	if err := os.MkdirAll(showAlphaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(showBetaDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(mvRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	alphaEp1 := filepath.Join(showAlphaDir, "Alpha.S01E01.strm")
	betaEp1 := filepath.Join(showBetaDir, "Beta.S01E01.strm")
	movie1 := filepath.Join(mvRoot, "Old Movie (2020).strm")
	if err := os.WriteFile(filepath.Join(tvRoot, "Alpha Show", "tvshow.nfo"),
		[]byte(`<tvshow><title>Alpha Show</title><genre>悬疑</genre><rating>8.4</rating></tvshow>`), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{alphaEp1, betaEp1, movie1} {
		if err := os.WriteFile(f, []byte("https://example.com/media.mkv\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	t1 := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	t2 := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	t3 := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(alphaEp1, t1, t1)
	_ = os.Chtimes(betaEp1, t2, t2)
	_ = os.Chtimes(movie1, t3, t3)

	createLib := func(name, kind, dir string) string {
		r := doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
			"name":                    name,
			"kind":                    kind,
			"paths":                   []string{dir},
			"enable_realtime_monitor": false,
		})
		if r.Code != http.StatusCreated {
			t.Fatalf("create lib %s failed: %d %s", name, r.Code, r.Body.String())
		}
		return decodeObject(t, r.Body.Bytes())["id"].(string)
	}
	tvLibID := createLib("剧集", "tvshows", tvRoot)
	mvLibID := createLib("电影", "movies", mvRoot)

	if _, err := srv.Scanner.ScanLibrary(t.Context(), tvLibID); err != nil {
		t.Fatalf("scan tv failed: %v", err)
	}
	if _, err := srv.Scanner.ScanLibrary(t.Context(), mvLibID); err != nil {
		t.Fatalf("scan movies failed: %v", err)
	}

	// 1. DateCreated DESC on Series must order Beta Show (t2) before Alpha Show (t1).
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+tvLibID+"&IncludeItemTypes=Series&SortBy=DateCreated&SortOrder=Descending", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get series DateCreated failed: %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items []struct {
			Name string `json:"Name"`
		} `json:"Items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 2 || listResp.Items[0].Name != "Beta Show" || listResp.Items[1].Name != "Alpha Show" {
		t.Fatalf("Series DateCreated DESC got %+v, want [Beta Show, Alpha Show]", listResp.Items)
	}

	// 2. Add a brand-new episode to Alpha Show (t4 > t3 > t2 > t1) via partial scan.
	alphaEp2 := filepath.Join(showAlphaDir, "Alpha.S01E02.strm")
	if err := os.WriteFile(alphaEp2, []byte("https://example.com/alpha-e2.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t4 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	_ = os.Chtimes(alphaEp2, t4, t4)
	if _, err := srv.Scanner.ScanPaths(t.Context(), tvLibID, []string{alphaEp2}, nil); err != nil {
		t.Fatalf("ScanPaths alpha ep2 failed: %v", err)
	}

	// Verify library.new webhook fired with enriched genres/DateCreated format.
	ev := waitEvent(webhook.EventLibraryNew, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.SeriesName == "Alpha Show" && p.Item.IndexNumber == 2
	})
	if len(ev.Item.Genres) != 1 || ev.Item.Genres[0] != "悬疑" {
		t.Fatalf("expected series genre inherited on episode webhook, got %+v", ev.Item.Genres)
	}
	if !strings.HasSuffix(ev.Item.DateCreated, ".0000000Z") {
		t.Fatalf("expected Emby fractional UTC DateCreated, got %q", ev.Item.DateCreated)
	}

	// 3. DateCreated DESC still puts Beta Show first (newer show join date),
	//    while DateLastContentAdded DESC puts Alpha Show first (newer episode update).
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+tvLibID+"&IncludeItemTypes=Series&SortBy=DateLastContentAdded&SortOrder=Descending", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get series DateLastContentAdded failed: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &listResp)
	if len(listResp.Items) != 2 || listResp.Items[0].Name != "Alpha Show" {
		t.Fatalf("Series DateLastContentAdded DESC got %+v, want Alpha Show first", listResp.Items)
	}

	// 4. Multi-library /Items/Latest must rank Alpha Show (ep2 at t4) ahead of Old Movie (t3) and Beta Show (t2).
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items/Latest?Limit=10", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("get latest failed: %d %s", rec.Code, rec.Body.String())
	}
	var latest []struct {
		Name string `json:"Name"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &latest)
	if len(latest) < 3 || latest[0].Name != "Alpha Show" || latest[1].Name != "Old Movie" || latest[2].Name != "Beta Show" {
		t.Fatalf("/Items/Latest got %+v, want [Alpha Show, Old Movie, Beta Show]", latest)
	}

	// 5. Realtime ScanPaths on a brand-new library with LastScannedAt == nil must STILL emit library.new.
	freshRoot := filepath.Join(tmp, "fresh-movies")
	if err := os.MkdirAll(freshRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	freshLibID := createLib("新电影库", "movies", freshRoot)
	freshMovieDir := filepath.Join(freshRoot, "Fresh Arrival (2026)")
	if err := os.MkdirAll(freshMovieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	freshMovie := filepath.Join(freshMovieDir, "Fresh Arrival (2026).strm")
	if err := os.WriteFile(freshMovie, []byte("https://example.com/fresh.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Scanner.ScanPaths(t.Context(), freshLibID, []string{freshMovie}, nil); err != nil {
		t.Fatalf("ScanPaths on unscanned library failed: %v", err)
	}
	waitEvent(webhook.EventLibraryNew, func(p webhook.Payload) bool {
		return p.Item != nil && strings.Contains(p.Item.Name, "Fresh Arrival")
	})
}
