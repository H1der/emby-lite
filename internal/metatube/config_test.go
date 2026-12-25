package metatube

import (
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if cfg.Enabled {
		t.Fatalf("expected Enabled default false")
	}
	if cfg.Timeout != 30 {
		t.Fatalf("expected Timeout 30, got %d", cfg.Timeout)
	}
	if cfg.PrimaryImageRatio != -1 {
		t.Fatalf("expected PrimaryImageRatio -1, got %v", cfg.PrimaryImageRatio)
	}
	if cfg.DefaultImageQuality != 90 {
		t.Fatalf("expected DefaultImageQuality 90, got %d", cfg.DefaultImageQuality)
	}
	if cfg.DefaultTitleTemplate != "{number} {title}" {
		t.Fatalf("unexpected title template: %q", cfg.DefaultTitleTemplate)
	}
	if cfg.DefaultTaglineTemplate != "{series}" {
		t.Fatalf("unexpected tagline template: %q", cfg.DefaultTaglineTemplate)
	}
	if !cfg.EnableTemplate || !cfg.EnableFallback {
		t.Fatalf("expected template/fallback enabled by default")
	}
	if cfg.TranslationMode != TranslationModeDisabled {
		t.Fatalf("unexpected translation mode: %q", cfg.TranslationMode)
	}
	if cfg.TranslationEngine != TranslationEngineGoogleFree {
		t.Fatalf("unexpected translation engine: %q", cfg.TranslationEngine)
	}
	if cfg.OrganizeMetadataIntervalHours != 24 {
		t.Fatalf("unexpected organize interval: %d", cfg.OrganizeMetadataIntervalHours)
	}
}

func TestConfigNormalize(t *testing.T) {
	in := Config{
		ServerURL:                     "  https://metatube.example.com///  ",
		Token:                         "  tok  ",
		Timeout:                       999,
		PrimaryImageRatio:             -5,
		DefaultImageQuality:           0,
		DefaultTitleTemplate:          "   ",
		DefaultTaglineTemplate:        "",
		TranslationMode:               " BOTH ",
		TranslationEngine:             " OPENAI ",
		MovieProviderFilter:           []string{" tmdb ", "tmdb", "", "metatube"},
		OrganizeMetadataIntervalHours: 0,
	}
	out := in.Normalize()
	if out.ServerURL != "https://metatube.example.com" {
		t.Fatalf("ServerURL = %q", out.ServerURL)
	}
	if out.Token != "tok" {
		t.Fatalf("Token = %q", out.Token)
	}
	if out.Timeout != 300 {
		t.Fatalf("Timeout = %d", out.Timeout)
	}
	if out.PrimaryImageRatio != -1 {
		t.Fatalf("PrimaryImageRatio = %v", out.PrimaryImageRatio)
	}
	if out.DefaultImageQuality != 90 {
		t.Fatalf("DefaultImageQuality = %d", out.DefaultImageQuality)
	}
	if out.DefaultTitleTemplate != "{number} {title}" || out.DefaultTaglineTemplate != "{series}" {
		t.Fatalf("templates not restored: %q / %q", out.DefaultTitleTemplate, out.DefaultTaglineTemplate)
	}
	if out.TranslationMode != TranslationModeBoth {
		t.Fatalf("TranslationMode = %q", out.TranslationMode)
	}
	if out.TranslationEngine != TranslationEngineOpenAI {
		t.Fatalf("TranslationEngine = %q", out.TranslationEngine)
	}
	if len(out.MovieProviderFilter) != 2 || out.MovieProviderFilter[0] != "tmdb" || out.MovieProviderFilter[1] != "metatube" {
		t.Fatalf("MovieProviderFilter = %#v", out.MovieProviderFilter)
	}
	if out.OrganizeMetadataIntervalHours != 24 {
		t.Fatalf("OrganizeMetadataIntervalHours = %d", out.OrganizeMetadataIntervalHours)
	}

	nanCfg := Config{PrimaryImageRatio: math.NaN(), TranslationMode: "bogus", TranslationEngine: "bogus", Timeout: -1}.Normalize()
	if nanCfg.PrimaryImageRatio != -1 || nanCfg.TranslationMode != TranslationModeDisabled || nanCfg.TranslationEngine != TranslationEngineGoogleFree || nanCfg.Timeout != 30 {
		t.Fatalf("unexpected fallback normalize result: %+v", nanCfg)
	}

	large := Config{PrimaryImageRatio: 2.5, DefaultImageQuality: 75, Timeout: 10, OrganizeMetadataIntervalHours: 100000}.Normalize()
	if large.PrimaryImageRatio != 2.5 || large.DefaultImageQuality != 75 || large.Timeout != 10 || large.OrganizeMetadataIntervalHours != 24*30 {
		t.Fatalf("unexpected large normalize result: %+v", large)
	}
}

func TestConfigValidate(t *testing.T) {
	valid := DefaultConfig()
	valid.ServerURL = "https://metatube.example.com"
	valid.BadgeURL = "http://192.168.1.5/badge.png"
	valid.GoogleFreeURL = "https://translate.example.com"
	if err := valid.Validate(); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
	empty := DefaultConfig()
	if err := empty.Validate(); err != nil {
		t.Fatalf("empty optional URLs should be valid, got %v", err)
	}
	cases := []struct {
		name string
		mod  func(*Config)
	}{
		{"bad scheme", func(c *Config) { c.ServerURL = "ftp://metatube.example.com" }},
		{"missing scheme", func(c *Config) { c.ServerURL = "metatube.example.com" }},
		{"missing host", func(c *Config) { c.ServerURL = "http://" }},
		{"bad badge url", func(c *Config) { c.BadgeURL = "not-a-url" }},
		{"bad openai url", func(c *Config) { c.OpenAIURL = "file:///tmp/x" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			tc.mod(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("expected validation error")
			}
		})
	}
}

func TestConfigToPublicMasksSecrets(t *testing.T) {
	cfg := DefaultConfig()
	cfg.ServerURL = " http://localhost:8080/ "
	cfg.Token = "token-secret"
	cfg.BaiduKey = "baidu-secret"
	cfg.GoogleAPIKey = "google-secret"
	cfg.DeepLAPIKey = "deepl-secret"
	cfg.OpenAIAPIKey = "openai-secret"
	cfg.PrimaryImageRatio = 1.5
	cfg.MovieProviderFilter = []string{"tmdb", "metatube"}

	pub := cfg.ToPublic()
	if pub.ServerURL != "http://localhost:8080" {
		t.Fatalf("ServerURL = %q", pub.ServerURL)
	}
	if pub.Token != MaskedSecret || !pub.HasToken {
		t.Fatalf("Token mask/has = %q/%v", pub.Token, pub.HasToken)
	}
	if pub.BaiduKey != MaskedSecret || !pub.HasBaiduKey ||
		pub.GoogleAPIKey != MaskedSecret || !pub.HasGoogleAPIKey ||
		pub.DeepLAPIKey != MaskedSecret || !pub.HasDeepLAPIKey ||
		pub.OpenAIAPIKey != MaskedSecret || !pub.HasOpenAIAPIKey {
		t.Fatalf("expected all keys masked: %+v", pub)
	}
	data, err := json.Marshal(pub)
	if err != nil {
		t.Fatalf("marshal public config: %v", err)
	}
	for _, secret := range []string{"token-secret", "baidu-secret", "google-secret", "deepl-secret", "openai-secret"} {
		if strings.Contains(string(data), secret) {
			t.Fatalf("public config JSON leaked secret %q: %s", secret, data)
		}
	}

	empty := DefaultConfig().ToPublic()
	if empty.Token != "" || empty.HasToken || empty.HasBaiduKey || empty.HasGoogleAPIKey || empty.HasDeepLAPIKey || empty.HasOpenAIAPIKey {
		t.Fatalf("empty secrets should not be masked: %+v", empty)
	}
}

func TestIsMaskedPlaceholder(t *testing.T) {
	masked := []string{"", "   ", MaskedSecret, "********", "••••", "***"}
	for _, v := range masked {
		if !isMaskedPlaceholder(v) {
			t.Fatalf("expected %q to be treated as masked/empty", v)
		}
	}
	for _, v := range []string{"abc", " token ", "enc:v1:xyz"} {
		if isMaskedPlaceholder(v) {
			t.Fatalf("did not expect %q to be masked", v)
		}
	}
}
