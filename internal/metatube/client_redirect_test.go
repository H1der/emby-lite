package metatube

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestClientRedirectPolicyRejectsCredentialAndCrossOriginRedirects(t *testing.T) {
	var targetHits atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		_, _ = w.Write([]byte(`"target"`))
	}))
	defer target.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/target", http.StatusFound)
		case "/target":
			_, _ = w.Write([]byte(`"ok"`))
		case "/cross":
			http.Redirect(w, r, target.URL+"/target", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	ctx := context.Background()
	keyless := NewClient(srv.URL, "", 5*time.Second)
	data, _, err := keyless.request(ctx, http.MethodGet, "/same", nil, nil, "application/json", maxJSONResponseBytes)
	if err != nil || string(data) != `"ok"` {
		t.Fatalf("same-origin keyless redirect should follow: data=%s err=%v", data, err)
	}
	_, _, err = keyless.request(ctx, http.MethodGet, "/cross", nil, nil, "application/json", maxJSONResponseBytes)
	if err == nil || !strings.Contains(err.Error(), "cross-origin redirect") {
		t.Fatalf("cross-origin keyless redirect must be rejected, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("cross-origin redirect reached target server")
	}

	credentialed := NewClient(srv.URL, "server-token", 5*time.Second)
	_, _, err = credentialed.request(ctx, http.MethodGet, "/same", nil, nil, "application/json", maxJSONResponseBytes)
	if err == nil || !strings.Contains(err.Error(), "redirects are not allowed") {
		t.Fatalf("credentialed same-origin redirect must be rejected, got %v", err)
	}
	_, _, err = credentialed.request(ctx, http.MethodGet, "/cross", nil, nil, "application/json", maxJSONResponseBytes)
	if err == nil || !strings.Contains(err.Error(), "redirects are not allowed") {
		t.Fatalf("credentialed cross-origin redirect must be rejected, got %v", err)
	}
	if targetHits.Load() != 0 {
		t.Fatalf("credentialed redirect reached target server")
	}
}

func TestSafeRedirectPolicyRejectsSensitiveHeadersAndQuerySecrets(t *testing.T) {
	policy := safeRedirectPolicy(nil)
	next, _ := http.NewRequest(http.MethodGet, "https://api.example/next", nil)
	for _, header := range []string{"Authorization", "Proxy-Authorization", "X-Goog-Api-Key", "X-Api-Key", "Api-Key", "Cookie"} {
		orig, _ := http.NewRequest(http.MethodGet, "https://api.example/start", nil)
		orig.Header.Set(header, "secret-value")
		if err := policy(next, []*http.Request{orig}); err == nil || !strings.Contains(err.Error(), "redirects are not allowed") {
			t.Fatalf("header %s redirect should be rejected, got %v", header, err)
		}
	}
	for _, rawURL := range []string{
		"https://api.example/start?api_key=secret",
		"https://api.example/start?access_token=secret",
		"https://api.example/start?client_secret=secret",
	} {
		orig, _ := http.NewRequest(http.MethodGet, rawURL, nil)
		if err := policy(next, []*http.Request{orig}); err == nil || !strings.Contains(err.Error(), "redirects are not allowed") {
			t.Fatalf("query secret redirect %s should be rejected, got %v", rawURL, err)
		}
	}
	sameOrig, _ := http.NewRequest(http.MethodGet, "https://api.example/start", nil)
	nextOrig, _ := http.NewRequest(http.MethodGet, "https://api.example:443/next", nil)
	if err := policy(nextOrig, []*http.Request{sameOrig}); err != nil {
		t.Fatalf("same-origin keyless redirect should be allowed: %v", err)
	}
	cross, _ := http.NewRequest(http.MethodGet, "https://other.example/next", nil)
	if err := policy(cross, []*http.Request{sameOrig}); err == nil || !strings.Contains(err.Error(), "cross-origin redirect") {
		t.Fatalf("cross-origin redirect should be rejected, got %v", err)
	}
	_, _ = url.Parse("https://api.example/start")
}
