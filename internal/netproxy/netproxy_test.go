package netproxy

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
)

func openTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.Open(&config.Config{
		Database: config.DatabaseConfig{
			Type:       "sqlite",
			SQLitePath: filepath.Join(t.TempDir(), "test.db"),
		},
	})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestDomainMatchingAndLiveRouting(t *testing.T) {
	db := openTestDB(t)
	mgr := NewManager(db)

	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.Header().Set("X-Via", "test-proxy")
		w.WriteHeader(http.StatusNoContent)
	}))
	defer proxySrv.Close()

	directSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Via", "direct")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok")
	}))
	defer directSrv.Close()

	// Save config with credentials and restricted domains.
	saved, err := mgr.SavePublicConfig(PublicConfig{
		EnableProxyServer:           true,
		ProxyServerURL:              strings.Replace(proxySrv.URL, "http://", "http://alice:secret@", 1),
		ProxyDomains:                "themoviedb.org; introdb.app\nexample.test",
		IgnoreCertificateValidation: false,
		EnableGzip:                  true,
		CustomLocalDiscoveryAddress: "http://192.168.1.10:8096/",
	})
	if err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}
	if !saved.HasProxyServerURL {
		t.Fatalf("expected HasProxyServerURL=true")
	}
	if strings.Contains(saved.ProxyServerURLDisplay, "secret") {
		t.Fatalf("proxy password leaked in display URL: %s", saved.ProxyServerURLDisplay)
	}
	if saved.CustomLocalDiscoveryAddress != "http://192.168.1.10:8096" {
		t.Fatalf("unexpected discovery address: %s", saved.CustomLocalDiscoveryAddress)
	}

	// Verify domain matching semantics.
	if !mgr.ShouldProxyHost("api.themoviedb.org:443") {
		t.Fatalf("expected subdomain api.themoviedb.org to match")
	}
	if !mgr.ShouldProxyHost("introdb.app") {
		t.Fatalf("expected exact domain introdb.app to match")
	}
	if mgr.ShouldProxyHost("evilthemoviedb.org") {
		t.Fatalf("did not expect non-boundary suffix evilthemoviedb.org to match")
	}
	if mgr.ShouldProxyHost("127.0.0.1:8096") {
		t.Fatalf("did not expect 127.0.0.1 to match domain list")
	}

	// Client created from manager routes matching domain through proxy, non-matching direct.
	client := mgr.NewHTTPClient(5 * time.Second)

	resp, err := client.Get("http://api.example.test/ping")
	if err != nil {
		t.Fatalf("proxied GET failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-Via") != "test-proxy" || proxyHits.Load() != 1 {
		t.Fatalf("expected request to hit proxy, got via=%q hits=%d", resp.Header.Get("X-Via"), proxyHits.Load())
	}

	resp2, err := client.Get(directSrv.URL + "/direct")
	if err != nil {
		t.Fatalf("direct GET failed: %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.Header.Get("X-Via") != "direct" {
		t.Fatalf("expected direct request to bypass proxy, got via=%q", resp2.Header.Get("X-Via"))
	}

	// Verify TestProxy hits proxy server.
	mgr.SetTestURLForTesting("http://gstatic.test/generate_204")
	testRes := mgr.TestProxy(context.Background(), "", nil)
	if !testRes.OK || testRes.StatusCode != http.StatusNoContent {
		t.Fatalf("expected TestProxy OK 204, got %+v", testRes)
	}

	// Empty domains => all hosts proxied; Reload preserves encrypted secret.
	mgr2 := NewManager(db)
	if !mgr2.ShouldProxyHost("api.themoviedb.org") {
		t.Fatalf("reloaded manager lost proxy config")
	}
	_, err = mgr2.SavePublicConfig(PublicConfig{
		EnableProxyServer:           true,
		ProxyDomains:                "",
		EnableGzip:                  true,
		CustomLocalDiscoveryAddress: "BLOCKED",
	})
	if err != nil {
		t.Fatalf("save empty domains failed: %v", err)
	}
	if !mgr2.ShouldProxyHost("any-domain.invalid") {
		t.Fatalf("expected empty domains to proxy all hosts")
	}
	if mgr2.CustomLocalDiscoveryAddress() != "BLOCKED" {
		t.Fatalf("expected BLOCKED discovery address")
	}
}
