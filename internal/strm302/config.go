package strm302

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
	"net/url"
	"regexp"
	"strings"

	"github.com/google/uuid"
)

const (
	settingConfigKey        = "strm302.config"
	defaultTTLSeconds       = 300
	defaultProbeConcurrency = 2
	defaultMaxHops          = 3
	defaultTimeoutSeconds   = 10
	maxAllowedHops          = 10
	maxAllowedTimeout       = 60
	maxAllowedTTL           = 86400
)

const (
	MatchPrefix = "prefix"
	MatchRegex  = "regex"

	ModeHTTPFollow  = "http_follow"
	ModeOpenListAPI = "openlist_api"
	ModeRewriteOnly = "rewrite_only"
)

// Config is the persisted STRM 302 pipeline configuration.
type Config struct {
	Enabled           bool   `json:"enabled"`
	ReadDiskOnPlay    bool   `json:"read_disk_on_play"`
	ProbeConcurrency  int    `json:"probe_concurrency"`
	DefaultTTLSeconds int    `json:"default_ttl_seconds"`
	ClientBlacklist   string `json:"client_blacklist,omitempty"`
	Rules             []Rule `json:"rules"`
}

// Rule describes a single ordered STRM 302 resolution rule.
type Rule struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Enabled      bool   `json:"enabled"`
	MatchType    string `json:"match_type"`
	MatchPattern string `json:"match_pattern"`

	RewriteFrom string `json:"rewrite_from,omitempty"`
	RewriteTo   string `json:"rewrite_to,omitempty"`

	Mode string `json:"mode"`

	MaxHops        int `json:"max_hops,omitempty"`
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`

	OpenListBaseURL     string `json:"openlist_base_url,omitempty"`
	OpenListTokenEnc    string `json:"openlist_token_enc,omitempty"`
	OpenListPathPrefix  string `json:"openlist_path_prefix,omitempty"`
	OpenListPasswordEnc string `json:"openlist_password_enc,omitempty"`

	ForwardUserAgent   bool   `json:"forward_user_agent"`
	CacheTTLSeconds    int    `json:"cache_ttl_seconds"`
	AllowProxyFallback bool   `json:"allow_proxy_fallback"`
	ClientBlacklist    string `json:"client_blacklist,omitempty"`
}

// PublicConfig is the admin API representation (secrets are write-only, never echoed).
type PublicConfig struct {
	Enabled           bool         `json:"enabled"`
	ReadDiskOnPlay    bool         `json:"read_disk_on_play"`
	ProbeConcurrency  int          `json:"probe_concurrency"`
	DefaultTTLSeconds int          `json:"default_ttl_seconds"`
	ClientBlacklist   string       `json:"client_blacklist,omitempty"`
	Rules             []PublicRule `json:"rules"`
}

// PublicRule is the admin API representation of a single rule.
type PublicRule struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Enabled      bool   `json:"enabled"`
	MatchType    string `json:"match_type"`
	MatchPattern string `json:"match_pattern"`

	RewriteFrom string `json:"rewrite_from,omitempty"`
	RewriteTo   string `json:"rewrite_to,omitempty"`

	Mode string `json:"mode"`

	MaxHops        int `json:"max_hops,omitempty"`
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`

	OpenListBaseURL       string `json:"openlist_base_url,omitempty"`
	OpenListPathPrefix    string `json:"openlist_path_prefix,omitempty"`
	HasOpenListToken      bool   `json:"has_openlist_token"`
	HasOpenListPassword   bool   `json:"has_openlist_password"`
	OpenListToken         string `json:"openlist_token,omitempty"`
	ClearOpenListToken    bool   `json:"clear_openlist_token,omitempty"`
	OpenListPassword      string `json:"openlist_password,omitempty"`
	ClearOpenListPassword bool   `json:"clear_openlist_password,omitempty"`

	ForwardUserAgent   bool   `json:"forward_user_agent"`
	CacheTTLSeconds    int    `json:"cache_ttl_seconds"`
	AllowProxyFallback bool   `json:"allow_proxy_fallback"`
	ClientBlacklist    string `json:"client_blacklist,omitempty"`
}

type compiledRule struct {
	rule             Rule
	matchRe          *regexp.Regexp
	rewriteRe        *regexp.Regexp
	openListToken    string
	openListPassword string
	blacklistTokens  []string
}

// DefaultConfig returns safe disabled-by-default settings.
func DefaultConfig() Config {
	return Config{
		Enabled:           false,
		ReadDiskOnPlay:    false,
		ProbeConcurrency:  defaultProbeConcurrency,
		DefaultTTLSeconds: defaultTTLSeconds,
		Rules:             []Rule{},
	}
}

func normalizeConfigDefaults(cfg *Config) {
	if cfg.ProbeConcurrency <= 0 {
		cfg.ProbeConcurrency = defaultProbeConcurrency
	}
	if cfg.ProbeConcurrency > 8 {
		cfg.ProbeConcurrency = 8
	}
	if cfg.DefaultTTLSeconds < 0 {
		cfg.DefaultTTLSeconds = 0
	}
	if cfg.DefaultTTLSeconds == 0 {
		cfg.DefaultTTLSeconds = defaultTTLSeconds
	}
	if cfg.DefaultTTLSeconds > maxAllowedTTL {
		cfg.DefaultTTLSeconds = maxAllowedTTL
	}
	if cfg.Rules == nil {
		cfg.Rules = []Rule{}
	}
}

func normalizeAndValidateRule(r *Rule) error {
	r.ID = strings.TrimSpace(r.ID)
	if r.ID == "" {
		r.ID = strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	}
	r.Name = strings.TrimSpace(r.Name)
	if r.Name == "" {
		r.Name = "STRM 302 规则"
	}
	r.MatchType = strings.ToLower(strings.TrimSpace(r.MatchType))
	if r.MatchType == "" {
		r.MatchType = MatchPrefix
	}
	if r.MatchType != MatchPrefix && r.MatchType != MatchRegex {
		return fmt.Errorf("rule %q: invalid match_type %q", r.Name, r.MatchType)
	}
	r.MatchPattern = strings.TrimSpace(r.MatchPattern)
	if r.MatchPattern == "" {
		return fmt.Errorf("rule %q: match_pattern is required", r.Name)
	}
	if r.MatchType == MatchRegex {
		if _, err := regexp.Compile(r.MatchPattern); err != nil {
			return fmt.Errorf("rule %q: invalid match regex: %w", r.Name, err)
		}
	}

	r.RewriteFrom = strings.TrimSpace(r.RewriteFrom)
	r.RewriteTo = strings.TrimSpace(r.RewriteTo)
	if r.MatchType == MatchRegex && r.RewriteFrom != "" {
		if _, err := regexp.Compile(r.RewriteFrom); err != nil {
			return fmt.Errorf("rule %q: invalid rewrite regex: %w", r.Name, err)
		}
	}

	r.Mode = strings.ToLower(strings.TrimSpace(r.Mode))
	if r.Mode == "" {
		r.Mode = ModeHTTPFollow
	}
	switch r.Mode {
	case ModeHTTPFollow, ModeOpenListAPI, ModeRewriteOnly:
	default:
		return fmt.Errorf("rule %q: invalid mode %q", r.Name, r.Mode)
	}

	if r.MaxHops <= 0 {
		r.MaxHops = defaultMaxHops
	}
	if r.MaxHops > maxAllowedHops {
		r.MaxHops = maxAllowedHops
	}
	if r.TimeoutSeconds <= 0 {
		r.TimeoutSeconds = defaultTimeoutSeconds
	}
	if r.TimeoutSeconds > maxAllowedTimeout {
		r.TimeoutSeconds = maxAllowedTimeout
	}
	if r.CacheTTLSeconds < -1 {
		r.CacheTTLSeconds = -1
	}
	if r.CacheTTLSeconds > maxAllowedTTL {
		r.CacheTTLSeconds = maxAllowedTTL
	}

	r.OpenListBaseURL = strings.TrimRight(strings.TrimSpace(r.OpenListBaseURL), "/")
	r.OpenListPathPrefix = strings.TrimSpace(r.OpenListPathPrefix)
	if r.Mode == ModeOpenListAPI {
		if r.OpenListBaseURL == "" {
			return fmt.Errorf("rule %q: openlist_base_url is required in openlist_api mode", r.Name)
		}
		u, err := url.Parse(r.OpenListBaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("rule %q: invalid openlist_base_url %q", r.Name, r.OpenListBaseURL)
		}
	}

	return nil
}

func compileRules(cfg Config, secret string) ([]compiledRule, error) {
	out := make([]compiledRule, 0, len(cfg.Rules))
	for _, r := range cfg.Rules {
		cr := compiledRule{rule: r}
		if r.MatchType == MatchRegex {
			re, err := regexp.Compile(r.MatchPattern)
			if err != nil {
				return nil, err
			}
			cr.matchRe = re
			if r.RewriteFrom != "" {
				rre, err := regexp.Compile(r.RewriteFrom)
				if err != nil {
					return nil, err
				}
				cr.rewriteRe = rre
			}
		}
		if r.OpenListTokenEnc != "" {
			tok, err := decryptSecret(secret, r.OpenListTokenEnc)
			if err == nil {
				cr.openListToken = tok
			}
		}
		if r.OpenListPasswordEnc != "" {
			pwd, err := decryptSecret(secret, r.OpenListPasswordEnc)
			if err == nil {
				cr.openListPassword = pwd
			}
		}
		cr.blacklistTokens = parseBlacklistTokens(r.ClientBlacklist)
		out = append(out, cr)
	}
	return out, nil
}

func parseBlacklistTokens(raw string) []string {
	fields := strings.FieldsFunc(raw, func(r rune) bool {
		switch r {
		case ',', ';', '\n', '\r':
			return true
		default:
			return false
		}
	})
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		t := strings.ToLower(strings.TrimSpace(f))
		if t != "" {
			out = append(out, t)
		}
	}
	return out
}

func matchesBlacklist(tokens []string, hints ...string) bool {
	if len(tokens) == 0 {
		return false
	}
	for _, h := range hints {
		lh := strings.ToLower(strings.TrimSpace(h))
		if lh == "" {
			continue
		}
		for _, tok := range tokens {
			if strings.Contains(lh, tok) {
				return true
			}
		}
	}
	return false
}

func toPublicConfig(cfg Config) PublicConfig {
	pub := PublicConfig{
		Enabled:           cfg.Enabled,
		ReadDiskOnPlay:    cfg.ReadDiskOnPlay,
		ProbeConcurrency:  cfg.ProbeConcurrency,
		DefaultTTLSeconds: cfg.DefaultTTLSeconds,
		ClientBlacklist:   cfg.ClientBlacklist,
		Rules:             make([]PublicRule, 0, len(cfg.Rules)),
	}
	for _, r := range cfg.Rules {
		pub.Rules = append(pub.Rules, PublicRule{
			ID:                  r.ID,
			Name:                r.Name,
			Enabled:             r.Enabled,
			MatchType:           r.MatchType,
			MatchPattern:        r.MatchPattern,
			RewriteFrom:         r.RewriteFrom,
			RewriteTo:           r.RewriteTo,
			Mode:                r.Mode,
			MaxHops:             r.MaxHops,
			TimeoutSeconds:      r.TimeoutSeconds,
			OpenListBaseURL:     r.OpenListBaseURL,
			OpenListPathPrefix:  r.OpenListPathPrefix,
			HasOpenListToken:    r.OpenListTokenEnc != "",
			HasOpenListPassword: r.OpenListPasswordEnc != "",
			ForwardUserAgent:    r.ForwardUserAgent,
			CacheTTLSeconds:     r.CacheTTLSeconds,
			AllowProxyFallback:  r.AllowProxyFallback,
			ClientBlacklist:     r.ClientBlacklist,
		})
	}
	return pub
}

func mergePublicConfig(in PublicConfig, existing Config, secret string) (Config, error) {
	existingByID := make(map[string]Rule, len(existing.Rules))
	for _, r := range existing.Rules {
		existingByID[r.ID] = r
	}

	out := Config{
		Enabled:           in.Enabled,
		ReadDiskOnPlay:    in.ReadDiskOnPlay,
		ProbeConcurrency:  in.ProbeConcurrency,
		DefaultTTLSeconds: in.DefaultTTLSeconds,
		ClientBlacklist:   strings.TrimSpace(in.ClientBlacklist),
		Rules:             make([]Rule, 0, len(in.Rules)),
	}
	normalizeConfigDefaults(&out)

	seenIDs := make(map[string]bool, len(in.Rules))
	for _, pr := range in.Rules {
		prev := existingByID[strings.TrimSpace(pr.ID)]
		r := Rule{
			ID:                  strings.TrimSpace(pr.ID),
			Name:                pr.Name,
			Enabled:             pr.Enabled,
			MatchType:           pr.MatchType,
			MatchPattern:        pr.MatchPattern,
			RewriteFrom:         pr.RewriteFrom,
			RewriteTo:           pr.RewriteTo,
			Mode:                pr.Mode,
			MaxHops:             pr.MaxHops,
			TimeoutSeconds:      pr.TimeoutSeconds,
			OpenListBaseURL:     pr.OpenListBaseURL,
			OpenListPathPrefix:  pr.OpenListPathPrefix,
			OpenListTokenEnc:    prev.OpenListTokenEnc,
			OpenListPasswordEnc: prev.OpenListPasswordEnc,
			ForwardUserAgent:    pr.ForwardUserAgent,
			CacheTTLSeconds:     pr.CacheTTLSeconds,
			AllowProxyFallback:  pr.AllowProxyFallback,
			ClientBlacklist:     strings.TrimSpace(pr.ClientBlacklist),
		}
		if pr.ClearOpenListToken {
			r.OpenListTokenEnc = ""
		} else if tok := strings.TrimSpace(pr.OpenListToken); tok != "" {
			enc, err := encryptSecret(secret, tok)
			if err != nil {
				return Config{}, err
			}
			r.OpenListTokenEnc = enc
		}
		if pr.ClearOpenListPassword {
			r.OpenListPasswordEnc = ""
		} else if pwd := strings.TrimSpace(pr.OpenListPassword); pwd != "" {
			enc, err := encryptSecret(secret, pwd)
			if err != nil {
				return Config{}, err
			}
			r.OpenListPasswordEnc = enc
		}
		if err := normalizeAndValidateRule(&r); err != nil {
			return Config{}, err
		}
		if seenIDs[r.ID] {
			r.ID = strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
		}
		seenIDs[r.ID] = true
		out.Rules = append(out.Rules, r)
	}
	return out, nil
}

func marshalConfig(cfg Config) (string, error) {
	b, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

func unmarshalConfig(raw string) (Config, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return DefaultConfig(), errors.New("strm302 config must be a JSON object")
	}
	cfg := DefaultConfig()
	if err := json.Unmarshal([]byte(trimmed), &cfg); err != nil {
		return DefaultConfig(), err
	}
	normalizeConfigDefaults(&cfg)
	for i := range cfg.Rules {
		if err := normalizeAndValidateRule(&cfg.Rules[i]); err != nil {
			return DefaultConfig(), err
		}
	}
	return cfg, nil
}

func deriveKey(secret string) []byte {
	sum := sha256.Sum256([]byte("emby-lite-secret:" + secret))
	return sum[:]
}

func encryptSecret(secret, plaintext string) (string, error) {
	if plaintext == "" {
		return "", nil
	}
	block, err := aes.NewCipher(deriveKey(secret))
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
	sealed := gcm.Seal(nonce, nonce, []byte(plaintext), nil)
	return base64.StdEncoding.EncodeToString(sealed), nil
}

func decryptSecret(secret, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(deriveKey(secret))
	if err != nil {
		return "", err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	ns := gcm.NonceSize()
	if len(raw) < ns {
		return "", errors.New("ciphertext too short")
	}
	plain, err := gcm.Open(nil, raw[:ns], raw[ns:], nil)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}
