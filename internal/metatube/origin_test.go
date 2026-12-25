package metatube

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

type testRoundTripFunc func(*http.Request) (*http.Response, error)

func (f testRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func TestSafeDialerRejectsDisallowedAddressesAndDialsVerifiedIPOnce(t *testing.T) {
	var gotAddr string
	dialCalls := 0
	d := &safeDialer{
		resolver: func(ctx context.Context, host string) ([]net.IP, error) {
			if host != "rebind.example" {
				return nil, errors.New("unexpected host: " + host)
			}
			return []net.IP{net.ParseIP("93.184.216.34")}, nil
		},
		dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialCalls++
			gotAddr = address
			return nil, errors.New("test dial stop")
		},
	}
	_, err := d.DialContext(context.Background(), "tcp", "rebind.example:443")
	if err == nil || !strings.Contains(err.Error(), "test dial stop") {
		t.Fatalf("DialContext error = %v, want test dial stop", err)
	}
	if dialCalls != 1 || gotAddr != "93.184.216.34:443" {
		t.Fatalf("dial calls=%d addr=%q, want verified numeric IP once", dialCalls, gotAddr)
	}

	dialCalls = 0
	mixed := &safeDialer{
		resolver: func(ctx context.Context, host string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("127.0.0.1")}, nil
		},
		dial: func(ctx context.Context, network, address string) (net.Conn, error) {
			dialCalls++
			return nil, nil
		},
	}
	_, err = mixed.DialContext(context.Background(), "tcp", "mixed.example:443")
	if err == nil || !strings.Contains(err.Error(), "disallowed address") {
		t.Fatalf("mixed DNS result should be rejected, got %v", err)
	}
	if dialCalls != 0 {
		t.Fatalf("mixed DNS result dialed %d times, want 0", dialCalls)
	}

	for _, raw := range []string{
		"0.0.0.0", "127.0.0.1", "10.0.0.1", "172.16.0.1", "192.168.1.1",
		"169.254.169.254", "100.64.0.1", "224.0.0.1", "240.0.0.1",
		"::1", "fc00::1", "fe80::1", "ff02::1", "::",
	} {
		ip := net.ParseIP(raw)
		if ip == nil || !isDisallowedIP(ip) {
			t.Fatalf("expected %s to be disallowed", raw)
		}
	}
	if isDisallowedIP(net.ParseIP("93.184.216.34")) {
		t.Fatalf("public address must be allowed")
	}
}

func TestExternalImageTransportDisablesProxyAndUsesHostServerName(t *testing.T) {
	tr := newExternalImageTransport()
	if tr.Proxy != nil {
		t.Fatalf("external image transport must disable proxies")
	}
	if tr.DialContext == nil {
		t.Fatalf("external image transport missing hardened DialContext")
	}
	if tr.TLSClientConfig == nil || tr.TLSClientConfig.InsecureSkipVerify {
		t.Fatalf("external image transport must verify TLS and keep a non-nil TLS config")
	}
	if tr.TLSClientConfig.ServerName != "" {
		t.Fatalf("TLS ServerName must be derived from the request host, got %q", tr.TLSClientConfig.ServerName)
	}

	serverURL, _ := url.Parse("https://metatube.example")
	var internalCalls, externalCalls atomic.Int32
	rt := &originRoutingTransport{
		serverURL: serverURL,
		internal: testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			internalCalls.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: req}, nil
		}),
		external: testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
			externalCalls.Add(1)
			return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: http.NoBody, Request: req}, nil
		}),
	}
	sameReq, _ := http.NewRequest(http.MethodGet, "https://metatube.example:443/a.png", nil)
	if _, err := rt.RoundTrip(sameReq); err != nil {
		t.Fatalf("same-origin round trip: %v", err)
	}
	crossReq, _ := http.NewRequest(http.MethodGet, "https://cdn.example/a.png", nil)
	if _, err := rt.RoundTrip(crossReq); err != nil {
		t.Fatalf("cross-origin round trip: %v", err)
	}
	if internalCalls.Load() != 1 || externalCalls.Load() != 1 {
		t.Fatalf("routing calls internal=%d external=%d, want 1/1", internalCalls.Load(), externalCalls.Load())
	}
}

func TestActorImageRedirectRevalidatesTargetAndStripsAuthorization(t *testing.T) {
	svc, _ := openMetaTubeTestEnv(t)
	serverURL, _ := url.Parse("https://metatube.example")
	const token = "avatar-token"
	var mu sync.Mutex
	var requests []string
	var auths []string
	hc := svc.actorImageHTTPClient(context.Background(), serverURL, token)
	hc.Transport = testRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		requests = append(requests, req.URL.String())
		auths = append(auths, req.Header.Get("Authorization"))
		mu.Unlock()
		switch req.URL.String() {
		case "https://metatube.example/cross":
			return redirectResponse(req, "https://93.184.216.34/avatar.png"), nil
		case "https://metatube.example/same":
			return redirectResponse(req, "https://metatube.example/avatar.png"), nil
		case "https://metatube.example/private":
			return redirectResponse(req, "http://127.0.0.1/avatar.png"), nil
		case "https://93.184.216.34/avatar.png", "https://metatube.example/avatar.png":
			return imageResponse(req, testPNG), nil
		default:
			return &http.Response{
				StatusCode: http.StatusNotFound,
				Status:     "404 Not Found",
				Header:     make(http.Header),
				Body:       http.NoBody,
				Request:    req,
			}, nil
		}
	})
	do := func(path string) (*http.Response, error) {
		req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, "https://metatube.example"+path, nil)
		if err != nil {
			t.Fatalf("build request: %v", err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		return hc.Do(req)
	}
	reset := func() {
		mu.Lock()
		requests = nil
		auths = nil
		mu.Unlock()
	}

	reset()
	resp, err := do("/cross")
	if err != nil {
		t.Fatalf("cross-origin public redirect: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	if resp.Request.URL.String() != "https://93.184.216.34/avatar.png" {
		t.Fatalf("final URL = %q", resp.Request.URL.String())
	}
	mu.Lock()
	if len(requests) != 2 || auths[0] != "Bearer "+token || auths[1] != "" {
		t.Fatalf("cross-origin redirect auth handling mismatch: requests=%v auths=%v", requests, auths)
	}
	mu.Unlock()

	reset()
	resp, err = do("/same")
	if err != nil {
		t.Fatalf("same-origin redirect: %v", err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	mu.Lock()
	if len(requests) != 2 || auths[0] != "Bearer "+token || auths[1] != "Bearer "+token {
		t.Fatalf("same-origin redirect auth handling mismatch: requests=%v auths=%v", requests, auths)
	}
	mu.Unlock()

	reset()
	if _, err := do("/private"); err == nil || !strings.Contains(err.Error(), "disallowed address") {
		t.Fatalf("private redirect target must be rejected, got %v", err)
	}
	mu.Lock()
	if len(requests) != 1 {
		t.Fatalf("rejected private redirect reached second hop: %v", requests)
	}
	mu.Unlock()
}

func redirectResponse(req *http.Request, location string) *http.Response {
	return &http.Response{
		StatusCode: http.StatusFound,
		Status:     "302 Found",
		Header:     http.Header{"Location": []string{location}},
		Body:       http.NoBody,
		Request:    req,
	}
}

func imageResponse(req *http.Request, data []byte) *http.Response {
	return &http.Response{
		StatusCode:    http.StatusOK,
		Status:        "200 OK",
		Header:        http.Header{"Content-Type": []string{"image/png"}},
		Body:          io.NopCloser(bytes.NewReader(data)),
		ContentLength: int64(len(data)),
		Request:       req,
	}
}
