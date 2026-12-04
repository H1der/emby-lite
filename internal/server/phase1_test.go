package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/mediainfo"
	"emby-lite/internal/nativeprobe"
)

func TestPhase1NetProxyMediaInfoAndSTRMBlacklist(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	// 1. Setup admin & login
	setupResp := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Phase1 Test",
	})
	if setupResp.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", setupResp.Code, setupResp.Body.String())
	}
	loginResp := doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	if loginResp.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginResp.Code, loginResp.Body.String())
	}
	login := decodeObject(t, loginResp.Body.Bytes())
	token := login["AccessToken"].(string)

	// 2. Test NetProxy Config + Connectivity Test
	mockProxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	defer mockProxy.Close()
	srv.NetProxy.SetTestURLForTesting("http://gstatic.test/generate_204")

	putProxy := doJSON(t, h, http.MethodPut, "/api/admin/netproxy/config", token, map[string]any{
		"enable_proxy_server":            true,
		"proxy_server_url":               mockProxy.URL,
		"proxy_domains":                  "themoviedb.org, introdb.app",
		"ignore_certificate_validation":  false,
		"enable_gzip":                    true,
		"custom_local_discovery_address": "http://192.168.1.99:8096",
	})
	if putProxy.Code != http.StatusOK {
		t.Fatalf("PUT netproxy config failed: %d %s", putProxy.Code, putProxy.Body.String())
	}

	testProxy := doJSON(t, h, http.MethodPost, "/api/admin/netproxy/test", token, map[string]any{})
	if testProxy.Code != http.StatusOK {
		t.Fatalf("POST netproxy test failed: %d %s", testProxy.Code, testProxy.Body.String())
	}
	var proxyRes struct {
		OK         bool `json:"ok"`
		StatusCode int  `json:"status_code"`
	}
	_ = json.Unmarshal(testProxy.Body.Bytes(), &proxyRes)
	if !proxyRes.OK || proxyRes.StatusCode != http.StatusNoContent {
		t.Fatalf("expected proxy test ok=true 204, got %+v", proxyRes)
	}

	// 3. Test Scanner instant restore from pre-existing -mediainfo.json + Admin MediaInfo APIs
	mediaDir := filepath.Join(tmp, "movies-mi")
	if err := os.MkdirAll(mediaDir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	strmPath := filepath.Join(mediaDir, "Arrival (2016).mkv.strm")
	if err := os.WriteFile(strmPath, []byte("http://upstream.local/d/Arrival.mkv\n"), 0o644); err != nil {
		t.Fatalf("write strm: %v", err)
	}

	// Place a pre-existing -mediainfo.json beside the .strm file (MediaInfoKeeper format).
	preDoc := mediainfo.FromProbeResult(nil, &nativeprobe.Result{
		Container:    "mkv",
		FileSize:     9876543210,
		DurationSecs: 6960,
		Bitrate:      11352348,
		Streams: []nativeprobe.StreamInfo{
			{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, BitDepth: 10, ExtendedVideoType: "DolbyVision", ExtendedVideoSubType: "DoviProfile81"},
			{Type: "Audio", Codec: "truehd", Channels: 8, ChannelLayout: "7.1", Language: "eng"},
		},
	})
	if _, _, err := mediainfo.WriteDocument(mediainfo.PathInput{MediaPath: strmPath, ItemType: "Movie"}, preDoc, "", srv.Cfg.Storage.DataDir); err != nil {
		t.Fatalf("write pre-existing mediainfo json: %v", err)
	}

	createLib := doJSON(t, h, http.MethodPost, "/api/admin/libraries", token, map[string]any{
		"name":  "MI Movies",
		"kind":  "movies",
		"paths": []string{mediaDir},
	})
	if createLib.Code != http.StatusCreated && createLib.Code != http.StatusOK {
		t.Fatalf("create library failed: %d %s", createLib.Code, createLib.Body.String())
	}
	var libResp struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(createLib.Body.Bytes(), &libResp)

	if _, err := srv.Scanner.ScanLibrary(context.Background(), libResp.ID); err != nil {
		t.Fatalf("scan library failed: %v", err)
	}

	// Fetch scanned item and verify MediaInfo was restored instantly during scan!
	var itemID string
	err := srv.DB.Read().Table("items").Select("id").Where("library_id = ? AND type = 'Movie'", libResp.ID).Scan(&itemID).Error
	if err != nil || itemID == "" {
		t.Fatalf("failed to locate scanned movie: %v", err)
	}

	diagResp := doJSON(t, h, http.MethodGet, "/api/admin/items/"+itemID+"/mediainfo/diagnose", token, nil)
	if diagResp.Code != http.StatusOK {
		t.Fatalf("diagnose failed: %d %s", diagResp.Code, diagResp.Body.String())
	}
	var diag mediainfo.DiagnosticReport
	_ = json.Unmarshal(diagResp.Body.Bytes(), &diag)
	if len(diag.Sources) != 1 || diag.Sources[0].Width != 3840 || diag.Sources[0].HDRType != "DOVI" || diag.Sources[0].ExistingJSON == "" {
		t.Fatalf("expected restored 4K DOVI MediaInfo from sidecar json, got %+v", diag)
	}

	// Export MediaInfo batch task
	expResp := doJSON(t, h, http.MethodPost, "/api/admin/mediainfo/export", token, map[string]any{
		"library_ids": []string{libResp.ID},
	})
	if expResp.Code != http.StatusAccepted {
		t.Fatalf("export mediainfo failed: %d %s", expResp.Code, expResp.Body.String())
	}
	time.Sleep(150 * time.Millisecond)

	// 4. Test STRM 302 Client Blacklist
	cdnTarget := "https://cdn.example.net/arrival-final.mkv?t=2147483000"
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, cdnTarget, http.StatusFound)
	}))
	defer upstream.Close()

	_ = os.WriteFile(strmPath, []byte(upstream.URL+"/d/Arrival.mkv\n"), 0o644)
	_ = srv.DB.Gorm.Table("media_sources").Where("item_id = ?", itemID).Update("strm_url", upstream.URL+"/d/Arrival.mkv").Error

	putSTRM := doJSON(t, h, http.MethodPut, "/api/admin/strm302/config", token, map[string]any{
		"enabled":          true,
		"client_blacklist": "Emby Web, Fileball",
		"rules": []map[string]any{
			{
				"name":          "Mock302",
				"enabled":       true,
				"match_type":    "prefix",
				"match_pattern": upstream.URL,
				"mode":          "http_follow",
			},
		},
	})
	if putSTRM.Code != http.StatusOK {
		t.Fatalf("PUT strm302 config failed: %d %s", putSTRM.Code, putSTRM.Body.String())
	}

	// Non-blacklisted client (Infuse) -> redirected to resolved CDN target
	reqInfuse := httptest.NewRequest(http.MethodGet, "/Videos/"+itemID+"/stream.mkv?Static=true&api_key="+token, nil)
	reqInfuse.Header.Set("X-Emby-Client", "Infuse")
	recInfuse := httptest.NewRecorder()
	h.ServeHTTP(recInfuse, reqInfuse)
	if recInfuse.Code != http.StatusFound || recInfuse.Header().Get("Location") != cdnTarget {
		t.Fatalf("expected Infuse 302 to %s, got %d loc=%q", cdnTarget, recInfuse.Code, recInfuse.Header().Get("Location"))
	}

	// Blacklisted client (Emby Web) -> skips 302 rule, falls back to DirectResolver (raw upstream URL)
	reqWeb := httptest.NewRequest(http.MethodGet, "/Videos/"+itemID+"/stream.mkv?Static=true&api_key="+token, nil)
	reqWeb.Header.Set("X-Emby-Client", "Emby Web")
	recWeb := httptest.NewRecorder()
	h.ServeHTTP(recWeb, reqWeb)
	if recWeb.Code != http.StatusFound || !strings.HasPrefix(recWeb.Header().Get("Location"), upstream.URL) {
		t.Fatalf("expected blacklisted Emby Web to bypass 302 rule and redirect to raw upstream %s, got %d loc=%q",
			upstream.URL, recWeb.Code, recWeb.Header().Get("Location"))
	}
}
