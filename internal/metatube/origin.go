package metatube

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type urlOrigin struct {
	scheme string
	host   string
	port   string
}

func originFromURL(u *url.URL) (urlOrigin, bool) {
	if u == nil {
		return urlOrigin{}, false
	}
	scheme := strings.ToLower(strings.TrimSpace(u.Scheme))
	if scheme != "http" && scheme != "https" {
		return urlOrigin{}, false
	}
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(u.Hostname()), "."))
	if host == "" {
		return urlOrigin{}, false
	}
	port := strings.TrimSpace(u.Port())
	if port == "" {
		switch scheme {
		case "http":
			port = "80"
		case "https":
			port = "443"
		}
	} else if n, err := strconv.Atoi(port); err == nil && n >= 0 && n <= 65535 {
		port = strconv.Itoa(n)
	}
	return urlOrigin{scheme: scheme, host: host, port: port}, true
}

func parseOrigin(raw string) (urlOrigin, bool) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return urlOrigin{}, false
	}
	return originFromURL(u)
}

func sameOriginParsed(a, b *url.URL) bool {
	oa, ok := originFromURL(a)
	if !ok {
		return false
	}
	ob, ok := originFromURL(b)
	return ok && oa == ob
}

// sameOriginURL reports whether a and b share the exact same scheme, host and
// normalized port. It is intentionally stricter than a string prefix check.
func sameOriginURL(a, b string) bool {
	oa, ok := parseOrigin(a)
	if !ok {
		return false
	}
	ob, ok := parseOrigin(b)
	return ok && oa == ob
}

func validateActorImageTarget(ctx context.Context, target, server *url.URL, sameServer bool) error {
	if target == nil {
		return fmt.Errorf("invalid actor image url")
	}
	scheme := strings.ToLower(strings.TrimSpace(target.Scheme))
	if scheme != "http" && scheme != "https" {
		return fmt.Errorf("invalid actor image url scheme %q", target.Scheme)
	}
	host := strings.TrimSpace(target.Hostname())
	if host == "" {
		return fmt.Errorf("invalid actor image url host")
	}
	if sameServer {
		return nil
	}
	ips, err := resolveHostIPs(ctx, host)
	if err != nil {
		return fmt.Errorf("resolve actor image host: %w", err)
	}
	if len(ips) == 0 {
		return fmt.Errorf("resolve actor image host %q: no addresses", host)
	}
	for _, ip := range ips {
		if isDisallowedIP(ip) {
			return fmt.Errorf("actor image host %q resolves to disallowed address %s", host, ip.String())
		}
	}
	return nil
}

func resolveHostIPs(ctx context.Context, host string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		return []net.IP{ip}, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	ips := make([]net.IP, 0, len(addrs))
	for _, addr := range addrs {
		if addr.IP != nil {
			ips = append(ips, addr.IP)
		}
	}
	return ips, nil
}

func isDisallowedIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		if v4.IsUnspecified() || v4.IsLoopback() || v4.IsPrivate() ||
			v4.IsLinkLocalUnicast() || v4.IsLinkLocalMulticast() || v4.IsMulticast() {
			return true
		}
		if v4[0] == 0 {
			return true
		}
		// Carrier-grade NAT (100.64.0.0/10).
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
		// Reserved and broadcast ranges.
		if v4[0] >= 240 {
			return true
		}
		return false
	}
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() ||
		ip.IsInterfaceLocalMulticast() {
		return true
	}
	return false
}

// safeDialer resolves the target host, rejects every disallowed address and
// dials a verified IP directly so a second DNS lookup cannot rebind the host.
type safeDialer struct {
	resolver func(ctx context.Context, host string) ([]net.IP, error)
	dial     func(ctx context.Context, network, address string) (net.Conn, error)
}

func (d *safeDialer) DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("invalid dial address %q: %w", address, err)
	}
	resolver := d.resolver
	if resolver == nil {
		resolver = resolveHostIPs
	}
	ips, err := resolver(ctx, host)
	if err != nil {
		return nil, fmt.Errorf("resolve external host %q: %w", host, err)
	}
	if len(ips) == 0 {
		return nil, fmt.Errorf("resolve external host %q: no addresses", host)
	}
	for _, ip := range ips {
		if isDisallowedIP(ip) {
			return nil, fmt.Errorf("external host %q resolves to disallowed address %s", host, ip.String())
		}
	}
	dialFn := d.dial
	if dialFn == nil {
		dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		dialFn = dialer.DialContext
	}
	var lastErr error
	for _, ip := range ips {
		conn, err := dialFn(ctx, network, net.JoinHostPort(ip.String(), port))
		if err == nil {
			return conn, nil
		}
		lastErr = err
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("external host %q: no dialable addresses", host)
	}
	return nil, lastErr
}

// newExternalImageTransport builds an isolated transport for actor images
// hosted on origins other than the configured metatube-server. It never uses
// environment proxies and always dials an already validated IP. TLS ServerName
// stays empty so net/http derives it from the original request host.
func newExternalImageTransport() *http.Transport {
	return &http.Transport{
		Proxy:                 nil,
		DialContext:           (&safeDialer{}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          32,
		IdleConnTimeout:       30 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: time.Second,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
	}
}

// originRoutingTransport keeps same-origin metatube-server traffic on the
// normal transport while routing every external actor image hop through the
// hardened transport.
type originRoutingTransport struct {
	serverURL *url.URL
	internal  http.RoundTripper
	external  http.RoundTripper
}

func (t *originRoutingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req != nil && req.URL != nil && t.serverURL != nil && sameOriginParsed(req.URL, t.serverURL) {
		rt := t.internal
		if rt == nil {
			rt = http.DefaultTransport
		}
		return rt.RoundTrip(req)
	}
	rt := t.external
	if rt == nil {
		rt = http.DefaultTransport
	}
	return rt.RoundTrip(req)
}
