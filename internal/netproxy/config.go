package netproxy

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
)

const (
	SettingConfigKey    = "netproxy.config"
	DefaultProxyDomains = "mb3admin.com, embydata.com, emby.media, emby.tv, github.com, githubusercontent.com, themoviedb.org, tmdb.org, thetvdb.com, omdbapi.com, fanart.tv, anidb.net, anilist.co, anisearch.de, trakt.tv, opensubtitles.com, musicbrainz.org, theaudiodb.com, discogs.com, telegram.org, discord.com, wikidata.org, mdblist.com, introdb.app, theintrodb.org, douban.com"
	DefaultTestURL      = "https://www.gstatic.com/generate_204"
)

// Config is the persisted global outbound network & domain-routing proxy configuration.
type Config struct {
	EnableProxyServer           bool   `json:"enable_proxy_server"`
	ProxyServerURLEnc           string `json:"proxy_server_url_enc,omitempty"`
	ProxyDomains                string `json:"proxy_domains"`
	IgnoreCertificateValidation bool   `json:"ignore_certificate_validation"`
	EnableGzip                  bool   `json:"enable_gzip"`
	CustomLocalDiscoveryAddress string `json:"custom_local_discovery_address"`
}

// PublicConfig is the sanitized admin API representation (proxy credentials are never echoed).
type PublicConfig struct {
	EnableProxyServer           bool   `json:"enable_proxy_server"`
	HasProxyServerURL           bool   `json:"has_proxy_server_url"`
	ProxyServerURLDisplay       string `json:"proxy_server_url_display"`
	ProxyServerURL              string `json:"proxy_server_url,omitempty"`
	ClearProxyServerURL         bool   `json:"clear_proxy_server_url,omitempty"`
	ProxyDomains                string `json:"proxy_domains"`
	IgnoreCertificateValidation bool   `json:"ignore_certificate_validation"`
	EnableGzip                  bool   `json:"enable_gzip"`
	CustomLocalDiscoveryAddress string `json:"custom_local_discovery_address"`
}

// DefaultConfig returns safe disabled-by-default global proxy settings.
func DefaultConfig() Config {
	return Config{
		EnableProxyServer:           false,
		ProxyDomains:                DefaultProxyDomains,
		IgnoreCertificateValidation: false,
		EnableGzip:                  true,
	}
}

func unmarshalConfig(raw string) (Config, error) {
	if strings.TrimSpace(raw) == "" {
		return DefaultConfig(), nil
	}
	var cfg Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultConfig(), err
	}
	return cfg, nil
}

func marshalConfig(cfg Config) (string, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func parseDomainList(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', ';', '\n', '\r', '\t', ' ':
			return true
		default:
			return false
		}
	})
	seen := make(map[string]struct{}, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		d := strings.ToLower(strings.TrimSpace(f))
		d = strings.TrimPrefix(d, "*.")
		d = strings.TrimPrefix(d, ".")
		d = strings.TrimSuffix(d, ".")
		if d == "" {
			continue
		}
		if _, ok := seen[d]; ok {
			continue
		}
		seen[d] = struct{}{}
		out = append(out, d)
	}
	return out
}

func normalizeHost(hostport string) string {
	h := strings.TrimSpace(hostport)
	if h == "" {
		return ""
	}
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		h = parsedHost
	}
	h = strings.TrimPrefix(h, "[")
	h = strings.TrimSuffix(h, "]")
	return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), "."))
}

func matchDomain(host string, domains []string) bool {
	if len(domains) == 0 {
		return true
	}
	h := normalizeHost(host)
	if h == "" {
		return false
	}
	for _, d := range domains {
		if h == d || strings.HasSuffix(h, "."+d) {
			return true
		}
	}
	return false
}

func validateProxyURL(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy_server_url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, fmt.Errorf("unsupported proxy scheme %q (use http/https/socks5)", u.Scheme)
	}
	if strings.TrimSpace(u.Host) == "" {
		return nil, errors.New("proxy_server_url missing host")
	}
	return u, nil
}

func maskProxyURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	if u.User != nil {
		u.User = url.UserPassword("***", "***")
	}
	return u.String()
}

func validateDiscoveryAddress(raw string) (string, error) {
	val := strings.TrimSpace(raw)
	if val == "" {
		return "", nil
	}
	if strings.EqualFold(val, "BLOCKED") {
		return "BLOCKED", nil
	}
	u, err := url.Parse(val)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || strings.TrimSpace(u.Host) == "" {
		return "", errors.New("custom_local_discovery_address must be empty, BLOCKED, or http(s)://host:port")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

func encryptSecret(secretKey, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	sum := sha256.Sum256([]byte(secretKey))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	ciphertext := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return base64.StdEncoding.EncodeToString(ciphertext), nil
}

func decryptSecret(secretKey, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(secretKey))
	block, err := aes.NewCipher(sum[:])
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(data) < gcm.NonceSize() {
		return "", errors.New("invalid encrypted secret")
	}
	plain, err := gcm.Open(nil, data[:gcm.NonceSize()], data[gcm.NonceSize():], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
