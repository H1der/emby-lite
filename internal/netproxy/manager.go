package netproxy

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"emby-lite/internal/database"
)

// TestResult captures the outcome of probing outbound proxy connectivity.
type TestResult struct {
	OK         bool   `json:"ok"`
	StatusCode int    `json:"status_code,omitempty"`
	LatencyMs  int64  `json:"latency_ms"`
	TestURL    string `json:"test_url"`
	Error      string `json:"error,omitempty"`
}

// Manager provides live-reloading domain-routed HTTP proxy transports and network settings.
type Manager struct {
	db *database.DB

	mu        sync.RWMutex
	cfg       Config
	proxyURL  *url.URL
	rawProxy  string
	domains   []string
	transport *http.Transport

	testURL string
}

// NewManager initializes a global network proxy manager from the database settings table.
func NewManager(db *database.DB) *Manager {
	m := &Manager{
		db:      db,
		cfg:     DefaultConfig(),
		testURL: DefaultTestURL,
	}
	m.Reload()
	return m
}

func (m *Manager) secret() string {
	if m.db == nil {
		return "default-secret"
	}
	return m.db.GetSetting("image_secret", "default-secret")
}

// SetTestURLForTesting overrides the connectivity probe URL (used in unit tests).
func (m *Manager) SetTestURLForTesting(u string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if strings.TrimSpace(u) != "" {
		m.testURL = u
	}
}

// Reload loads persisted network config from the settings table and rebuilds the active transport.
func (m *Manager) Reload() {
	cfg := DefaultConfig()
	if m.db != nil {
		raw := m.db.GetSetting(SettingConfigKey, "")
		if parsed, err := unmarshalConfig(raw); err == nil {
			cfg = parsed
		}
	}
	m.applyConfig(cfg)
}

func (m *Manager) applyConfig(cfg Config) {
	rawProxy := ""
	var parsedProxy *url.URL
	if cfg.ProxyServerURLEnc != "" {
		if plain, err := decryptSecret(m.secret(), cfg.ProxyServerURLEnc); err == nil && strings.TrimSpace(plain) != "" {
			if u, err := validateProxyURL(plain); err == nil {
				rawProxy = plain
				parsedProxy = u
			}
		}
	}
	domains := parseDomainList(cfg.ProxyDomains)
	tr := buildTransport(cfg.EnableProxyServer, parsedProxy, domains, cfg.IgnoreCertificateValidation, cfg.EnableGzip)

	m.mu.Lock()
	old := m.transport
	m.cfg = cfg
	m.rawProxy = rawProxy
	m.proxyURL = parsedProxy
	m.domains = domains
	m.transport = tr
	m.mu.Unlock()

	if old != nil {
		old.CloseIdleConnections()
	}
}

func buildTransport(enabled bool, proxyURL *url.URL, domains []string, insecureSkipVerify bool, enableGzip bool) *http.Transport {
	tr := &http.Transport{
		DialContext: (&net.Dialer{
			Timeout:   15 * time.Second,
			KeepAlive: 30 * time.Second,
		}).DialContext,
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          100,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
		DisableCompression:    !enableGzip,
	}
	if insecureSkipVerify {
		tr.TLSClientConfig = &tls.Config{InsecureSkipVerify: true} //nolint:gosec // explicitly configured by admin
	}
	if enabled && proxyURL != nil {
		domainsCopy := append([]string(nil), domains...)
		uCopy := *proxyURL
		tr.Proxy = func(req *http.Request) (*url.URL, error) {
			if req == nil || req.URL == nil {
				return nil, nil
			}
			if matchDomain(req.URL.Host, domainsCopy) {
				cp := uCopy
				return &cp, nil
			}
			return nil, nil
		}
	} else {
		tr.Proxy = http.ProxyFromEnvironment
	}
	return tr
}

// GetPublicConfig returns the sanitized configuration for the admin UI.
func (m *Manager) GetPublicConfig() PublicConfig {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return PublicConfig{
		EnableProxyServer:           m.cfg.EnableProxyServer,
		HasProxyServerURL:           m.rawProxy != "",
		ProxyServerURLDisplay:       maskProxyURL(m.rawProxy),
		ProxyDomains:                m.cfg.ProxyDomains,
		IgnoreCertificateValidation: m.cfg.IgnoreCertificateValidation,
		EnableGzip:                  m.cfg.EnableGzip,
		CustomLocalDiscoveryAddress: m.cfg.CustomLocalDiscoveryAddress,
	}
}

// SavePublicConfig validates, encrypts, persists, and hot-reloads network configuration.
func (m *Manager) SavePublicConfig(in PublicConfig) (PublicConfig, error) {
	discoveryAddr, err := validateDiscoveryAddress(in.CustomLocalDiscoveryAddress)
	if err != nil {
		return PublicConfig{}, err
	}

	m.mu.RLock()
	existing := m.cfg
	existingPlain := m.rawProxy
	m.mu.RUnlock()

	next := Config{
		EnableProxyServer:           in.EnableProxyServer,
		ProxyServerURLEnc:           existing.ProxyServerURLEnc,
		ProxyDomains:                strings.TrimSpace(in.ProxyDomains),
		IgnoreCertificateValidation: in.IgnoreCertificateValidation,
		EnableGzip:                  in.EnableGzip,
		CustomLocalDiscoveryAddress: discoveryAddr,
	}

	effectivePlain := existingPlain
	if in.ClearProxyServerURL {
		next.ProxyServerURLEnc = ""
		effectivePlain = ""
	} else if trimmed := strings.TrimSpace(in.ProxyServerURL); trimmed != "" {
		if _, err := validateProxyURL(trimmed); err != nil {
			return PublicConfig{}, err
		}
		enc, err := encryptSecret(m.secret(), trimmed)
		if err != nil {
			return PublicConfig{}, err
		}
		next.ProxyServerURLEnc = enc
		effectivePlain = trimmed
	}

	if next.EnableProxyServer && strings.TrimSpace(effectivePlain) == "" {
		return PublicConfig{}, errors.New("proxy_server_url is required when enable_proxy_server is true")
	}

	encoded, err := marshalConfig(next)
	if err != nil {
		return PublicConfig{}, err
	}
	if m.db != nil {
		if err := m.db.SetSetting(SettingConfigKey, encoded, true); err != nil {
			return PublicConfig{}, err
		}
	}

	m.applyConfig(next)
	return m.GetPublicConfig(), nil
}

// ShouldProxyHost reports whether the given host (or host:port) is routed through the proxy under current config.
func (m *Manager) ShouldProxyHost(host string) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.cfg.EnableProxyServer || m.proxyURL == nil {
		return false
	}
	return matchDomain(host, m.domains)
}

// CustomLocalDiscoveryAddress returns the configured local discovery address (empty, BLOCKED, or http(s)://host:port).
func (m *Manager) CustomLocalDiscoveryAddress() string {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.CustomLocalDiscoveryAddress
}

// RoundTripper returns a dynamic http.RoundTripper that always delegates to the active live transport.
func (m *Manager) RoundTripper() http.RoundTripper {
	return &dynamicRoundTripper{mgr: m}
}

// NewHTTPClient returns an *http.Client backed by this manager's dynamic domain-routed transport.
func (m *Manager) NewHTTPClient(timeout time.Duration) *http.Client {
	if timeout <= 0 {
		timeout = 15 * time.Second
	}
	return &http.Client{
		Timeout:   timeout,
		Transport: m.RoundTripper(),
	}
}

type dynamicRoundTripper struct {
	mgr *Manager
}

func (d *dynamicRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	if d == nil || d.mgr == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	d.mgr.mu.RLock()
	tr := d.mgr.transport
	d.mgr.mu.RUnlock()
	if tr == nil {
		return http.DefaultTransport.RoundTrip(req)
	}
	return tr.RoundTrip(req)
}

// TestProxy tests proxy reachability and latency against Google's generate_204 endpoint.
// If overrideProxyURL is non-empty, tests that URL before saving; otherwise tests the persisted proxy URL.
func (m *Manager) TestProxy(ctx context.Context, overrideProxyURL string, ignoreCert *bool) TestResult {
	m.mu.RLock()
	targetProxyRaw := m.rawProxy
	insecure := m.cfg.IgnoreCertificateValidation
	enableGzip := m.cfg.EnableGzip
	testURL := m.testURL
	m.mu.RUnlock()

	if strings.TrimSpace(overrideProxyURL) != "" {
		targetProxyRaw = strings.TrimSpace(overrideProxyURL)
	}
	if ignoreCert != nil {
		insecure = *ignoreCert
	}

	res := TestResult{TestURL: testURL}
	if strings.TrimSpace(targetProxyRaw) == "" {
		res.Error = "proxy_server_url is empty"
		return res
	}
	parsed, err := validateProxyURL(targetProxyRaw)
	if err != nil {
		res.Error = err.Error()
		return res
	}

	tr := buildTransport(true, parsed, nil, insecure, enableGzip)
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Timeout:   10 * time.Second,
		Transport: tr,
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, testURL, nil)
	if err != nil {
		res.Error = err.Error()
		return res
	}
	req.Header.Set("User-Agent", "Emby-Lite/ProxyCheck")

	start := time.Now()
	resp, err := client.Do(req)
	res.LatencyMs = time.Since(start).Milliseconds()
	if err != nil {
		res.Error = err.Error()
		return res
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	res.StatusCode = resp.StatusCode
	if resp.StatusCode >= 200 && resp.StatusCode < 400 {
		res.OK = true
		return res
	}
	res.Error = fmt.Sprintf("unexpected HTTP status %d", resp.StatusCode)
	return res
}
