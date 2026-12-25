package metatube

import (
	"fmt"
	"math"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	// SettingConfigKey is the settings table key holding the encrypted MetaTube config.
	SettingConfigKey = "metatube.config"

	// MaskedSecret is the placeholder echoed to the admin UI for stored secrets.
	MaskedSecret = "********"
)

const (
	TranslationModeDisabled = "disabled"
	TranslationModeTitle    = "title"
	TranslationModeSummary  = "summary"
	TranslationModeBoth     = "both"
)

const (
	TranslationEngineBaidu      = "baidu"
	TranslationEngineGoogle     = "google"
	TranslationEngineGoogleFree = "google-free"
	TranslationEngineDeepL      = "deepl"
	TranslationEngineOpenAI     = "openai"
)

// Config holds all MetaTube plugin settings.
type Config struct {
	// Connection
	Enabled   bool   `json:"enabled"`
	ServerURL string `json:"server_url"`
	Token     string `json:"token,omitempty"`
	Timeout   int    `json:"timeout"` // seconds, default 30

	// General images & templates
	EnableCollections      bool    `json:"enable_collections"`
	EnableDirectors        bool    `json:"enable_directors"`
	EnableRatings          bool    `json:"enable_ratings"`
	EnableRealActorNames   bool    `json:"enable_real_actor_names"`
	EnableBadges           bool    `json:"enable_badges"`
	BadgeURL               string  `json:"badge_url"`
	PrimaryImageRatio      float64 `json:"primary_image_ratio"` // default -1 (original)
	DefaultImageQuality    int     `json:"default_image_quality"`
	EnableTemplate         bool    `json:"enable_template"`
	DefaultTitleTemplate   string  `json:"default_title_template"`
	DefaultTaglineTemplate string  `json:"default_tagline_template"`

	// Provider filter
	EnableMovieProviderFilter bool     `json:"enable_movie_provider_filter"`
	MovieProviderFilter       []string `json:"movie_provider_filter"`
	EnableFallback            bool     `json:"enable_fallback"`

	// Translation
	TranslationMode   string `json:"translation_mode"`
	TranslationEngine string `json:"translation_engine"`
	TargetLanguage    string `json:"target_language"`
	BaiduAppID        string `json:"baidu_app_id"`
	BaiduKey          string `json:"baidu_key,omitempty"`
	BaiduURL          string `json:"baidu_url"`
	GoogleAPIKey      string `json:"google_api_key,omitempty"`
	GoogleURL         string `json:"google_url"`
	GoogleFreeURL     string `json:"google_free_url"`
	DeepLAPIKey       string `json:"deepl_api_key,omitempty"`
	DeepLURL          string `json:"deepl_url"`
	OpenAIAPIKey      string `json:"openai_api_key,omitempty"`
	OpenAIURL         string `json:"openai_url"`
	OpenAIModel       string `json:"openai_model"`

	// Substitution tables
	EnableSubstitutions    bool   `json:"enable_substitutions"`
	TitleSubstitutionTable string `json:"title_substitution_table"`
	GenreSubstitutionTable string `json:"genre_substitution_table"`
	ActorSubstitutionTable string `json:"actor_substitution_table"`

	// OrganizeMetadata schedule
	// OrganizeMetadata schedule
	EnableOrganizeMetadata        bool   `json:"enable_organize_metadata"`
	OrganizeMetadataIntervalHours int    `json:"organize_metadata_interval_hours"`
	OrganizeMetadataSchedule      string `json:"organize_metadata_schedule"`
}

// PublicConfig is the sanitized representation returned to and accepted from
// the admin UI. Stored secrets are echoed as a masked placeholder and are only
// replaced when a non-empty, non-masked value is submitted.
type PublicConfig struct {
	// Connection
	Enabled    bool   `json:"enabled"`
	ServerURL  string `json:"server_url"`
	Token      string `json:"token,omitempty"`
	HasToken   bool   `json:"has_token"`
	ClearToken bool   `json:"clear_token,omitempty"`
	Timeout    int    `json:"timeout"`

	// General images & templates
	EnableCollections      bool    `json:"enable_collections"`
	EnableDirectors        bool    `json:"enable_directors"`
	EnableRatings          bool    `json:"enable_ratings"`
	EnableRealActorNames   bool    `json:"enable_real_actor_names"`
	EnableBadges           bool    `json:"enable_badges"`
	BadgeURL               string  `json:"badge_url"`
	PrimaryImageRatio      float64 `json:"primary_image_ratio"`
	DefaultImageQuality    int     `json:"default_image_quality"`
	EnableTemplate         bool    `json:"enable_template"`
	DefaultTitleTemplate   string  `json:"default_title_template"`
	DefaultTaglineTemplate string  `json:"default_tagline_template"`

	// Provider filter
	EnableMovieProviderFilter bool     `json:"enable_movie_provider_filter"`
	MovieProviderFilter       []string `json:"movie_provider_filter"`
	EnableFallback            bool     `json:"enable_fallback"`

	// Translation
	TranslationMode   string `json:"translation_mode"`
	TranslationEngine string `json:"translation_engine"`
	TargetLanguage    string `json:"target_language"`
	BaiduAppID        string `json:"baidu_app_id"`
	BaiduKey          string `json:"baidu_key,omitempty"`
	HasBaiduKey       bool   `json:"has_baidu_key"`
	ClearBaiduKey     bool   `json:"clear_baidu_key,omitempty"`
	BaiduURL          string `json:"baidu_url"`
	GoogleAPIKey      string `json:"google_api_key,omitempty"`
	HasGoogleAPIKey   bool   `json:"has_google_api_key"`
	ClearGoogleAPIKey bool   `json:"clear_google_api_key,omitempty"`
	GoogleURL         string `json:"google_url"`
	GoogleFreeURL     string `json:"google_free_url"`
	DeepLAPIKey       string `json:"deepl_api_key,omitempty"`
	HasDeepLAPIKey    bool   `json:"has_deepl_api_key"`
	ClearDeepLAPIKey  bool   `json:"clear_deepl_api_key,omitempty"`
	DeepLURL          string `json:"deepl_url"`
	OpenAIAPIKey      string `json:"openai_api_key,omitempty"`
	HasOpenAIAPIKey   bool   `json:"has_openai_api_key"`
	ClearOpenAIAPIKey bool   `json:"clear_openai_api_key,omitempty"`
	OpenAIURL         string `json:"openai_url"`
	OpenAIModel       string `json:"openai_model"`

	// Substitution tables
	EnableSubstitutions    bool   `json:"enable_substitutions"`
	TitleSubstitutionTable string `json:"title_substitution_table"`
	GenreSubstitutionTable string `json:"genre_substitution_table"`
	ActorSubstitutionTable string `json:"actor_substitution_table"`

	// OrganizeMetadata schedule
	// OrganizeMetadata schedule
	EnableOrganizeMetadata        bool   `json:"enable_organize_metadata"`
	OrganizeMetadataIntervalHours int    `json:"organize_metadata_interval_hours"`
	OrganizeMetadataSchedule      string `json:"organize_metadata_schedule"`
}

// DefaultConfig returns MetaTube defaults.
func DefaultConfig() Config {
	return Config{
		Enabled:                       false,
		Timeout:                       30,
		PrimaryImageRatio:             -1,
		DefaultImageQuality:           90,
		EnableTemplate:                true,
		DefaultTitleTemplate:          "{number} {title}",
		DefaultTaglineTemplate:        "{series}",
		EnableFallback:                true,
		TranslationMode:               TranslationModeDisabled,
		TranslationEngine:             TranslationEngineGoogleFree,
		OrganizeMetadataIntervalHours: 24,
	}
}

// Normalize trims strings, applies safe fallbacks and clamps numeric values.
func (c Config) Normalize() Config {
	c.ServerURL = strings.TrimRight(strings.TrimSpace(c.ServerURL), "/")
	c.Token = strings.TrimSpace(c.Token)
	if c.Timeout <= 0 {
		c.Timeout = 30
	} else if c.Timeout > 300 {
		c.Timeout = 300
	}

	c.BadgeURL = strings.TrimSpace(c.BadgeURL)
	if math.IsNaN(c.PrimaryImageRatio) || math.IsInf(c.PrimaryImageRatio, 0) || c.PrimaryImageRatio < -1 {
		c.PrimaryImageRatio = -1
	}
	if c.DefaultImageQuality <= 0 {
		c.DefaultImageQuality = 90
	} else if c.DefaultImageQuality > 100 {
		c.DefaultImageQuality = 100
	}
	c.DefaultTitleTemplate = strings.TrimSpace(c.DefaultTitleTemplate)
	if c.DefaultTitleTemplate == "" {
		c.DefaultTitleTemplate = "{number} {title}"
	}
	c.DefaultTaglineTemplate = strings.TrimSpace(c.DefaultTaglineTemplate)
	if c.DefaultTaglineTemplate == "" {
		c.DefaultTaglineTemplate = "{series}"
	}

	c.MovieProviderFilter = normalizeStringList(c.MovieProviderFilter)

	c.TranslationMode = strings.ToLower(strings.TrimSpace(c.TranslationMode))
	switch c.TranslationMode {
	case TranslationModeTitle, TranslationModeSummary, TranslationModeBoth:
	default:
		c.TranslationMode = TranslationModeDisabled
	}
	c.TranslationEngine = strings.ToLower(strings.TrimSpace(c.TranslationEngine))
	switch c.TranslationEngine {
	case TranslationEngineBaidu, TranslationEngineGoogle, TranslationEngineGoogleFree, TranslationEngineDeepL, TranslationEngineOpenAI:
	default:
		c.TranslationEngine = TranslationEngineGoogleFree
	}
	c.TargetLanguage = strings.TrimSpace(c.TargetLanguage)
	c.BaiduAppID = strings.TrimSpace(c.BaiduAppID)
	c.BaiduKey = strings.TrimSpace(c.BaiduKey)
	c.BaiduURL = strings.TrimRight(strings.TrimSpace(c.BaiduURL), "/")
	c.GoogleAPIKey = strings.TrimSpace(c.GoogleAPIKey)
	c.GoogleURL = strings.TrimRight(strings.TrimSpace(c.GoogleURL), "/")
	c.GoogleFreeURL = strings.TrimRight(strings.TrimSpace(c.GoogleFreeURL), "/")
	c.DeepLAPIKey = strings.TrimSpace(c.DeepLAPIKey)
	c.DeepLURL = strings.TrimRight(strings.TrimSpace(c.DeepLURL), "/")
	c.OpenAIAPIKey = strings.TrimSpace(c.OpenAIAPIKey)
	c.OpenAIURL = strings.TrimRight(strings.TrimSpace(c.OpenAIURL), "/")
	c.OpenAIModel = strings.TrimSpace(c.OpenAIModel)

	c.TitleSubstitutionTable = strings.TrimSpace(c.TitleSubstitutionTable)
	c.GenreSubstitutionTable = strings.TrimSpace(c.GenreSubstitutionTable)
	c.ActorSubstitutionTable = strings.TrimSpace(c.ActorSubstitutionTable)

	if c.OrganizeMetadataIntervalHours <= 0 {
		c.OrganizeMetadataIntervalHours = 24
	} else if c.OrganizeMetadataIntervalHours > 24*30 {
		c.OrganizeMetadataIntervalHours = 24 * 30
	}
	c.OrganizeMetadataSchedule = strings.TrimSpace(c.OrganizeMetadataSchedule)
	return c
}

// ValidateOrganizeMetadataSchedule validates the optional local organize
// schedule expression. Empty, "off" and "disabled" mean "not scheduled".
func ValidateOrganizeMetadataSchedule(expr string) error {
	s := strings.TrimSpace(expr)
	if s == "" || strings.EqualFold(s, "off") || strings.EqualFold(s, "disabled") {
		return nil
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "daily:") {
		return validateClock(s[len("daily:"):])
	}
	if strings.HasPrefix(lower, "weekly:") {
		parts := strings.SplitN(s[len("weekly:"):], ":", 2)
		if len(parts) != 2 {
			return fmt.Errorf("invalid organize_metadata_schedule %q: expected weekly:Day:HH:MM", expr)
		}
		switch strings.ToLower(strings.TrimSpace(parts[0])) {
		case "sun", "sunday", "mon", "monday", "tue", "tues", "tuesday", "wed", "wednesday", "thu", "thur", "thurs", "thursday", "fri", "friday", "sat", "saturday":
		default:
			return fmt.Errorf("invalid organize_metadata_schedule weekday: %s", parts[0])
		}
		return validateClock(parts[1])
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return fmt.Errorf("invalid organize_metadata_schedule %q: expected duration (e.g. 24h) or daily:HH:MM", expr)
	}
	if d < 5*time.Minute {
		return fmt.Errorf("invalid organize_metadata_schedule %q: interval must be at least 5m", expr)
	}
	return nil
}

func validateClock(v string) error {
	parts := strings.Split(strings.TrimSpace(v), ":")
	if len(parts) != 2 {
		return fmt.Errorf("invalid time %q, expected HH:MM", v)
	}
	h, err1 := strconv.Atoi(parts[0])
	m, err2 := strconv.Atoi(parts[1])
	if err1 != nil || err2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
		return fmt.Errorf("invalid time %q, expected 00:00..23:59", v)
	}
	return nil
}

func normalizeStringList(raw []string) []string {
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item == "" || seen[item] {
			continue
		}
		seen[item] = true
		out = append(out, item)
	}
	return out
}

// Validate checks normalized config values, including optional URLs.
func (c Config) Validate() error {
	c = c.Normalize()
	if err := ValidateOrganizeMetadataSchedule(c.OrganizeMetadataSchedule); err != nil {
		return err
	}
	checks := []struct {
		name string
		raw  string
	}{
		{"server_url", c.ServerURL},
		{"badge_url", c.BadgeURL},
		{"baidu_url", c.BaiduURL},
		{"google_url", c.GoogleURL},
		{"google_free_url", c.GoogleFreeURL},
		{"deepl_url", c.DeepLURL},
		{"openai_url", c.OpenAIURL},
	}
	for _, item := range checks {
		if item.raw == "" {
			continue
		}
		u, err := url.Parse(item.raw)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return fmt.Errorf("invalid metatube %s: must be a valid http(s) URL", item.name)
		}
	}
	return nil
}

// ToPublic returns the masked admin-facing representation of the config.
func (c Config) ToPublic() PublicConfig {
	c = c.Normalize()
	mask := func(v string) string {
		if v == "" {
			return ""
		}
		return MaskedSecret
	}
	return PublicConfig{
		Enabled:                       c.Enabled,
		ServerURL:                     c.ServerURL,
		Token:                         mask(c.Token),
		HasToken:                      c.Token != "",
		Timeout:                       c.Timeout,
		EnableCollections:             c.EnableCollections,
		EnableDirectors:               c.EnableDirectors,
		EnableRatings:                 c.EnableRatings,
		EnableRealActorNames:          c.EnableRealActorNames,
		EnableBadges:                  c.EnableBadges,
		BadgeURL:                      c.BadgeURL,
		PrimaryImageRatio:             c.PrimaryImageRatio,
		DefaultImageQuality:           c.DefaultImageQuality,
		EnableTemplate:                c.EnableTemplate,
		DefaultTitleTemplate:          c.DefaultTitleTemplate,
		DefaultTaglineTemplate:        c.DefaultTaglineTemplate,
		EnableMovieProviderFilter:     c.EnableMovieProviderFilter,
		MovieProviderFilter:           append([]string(nil), c.MovieProviderFilter...),
		EnableFallback:                c.EnableFallback,
		TranslationMode:               c.TranslationMode,
		TranslationEngine:             c.TranslationEngine,
		TargetLanguage:                c.TargetLanguage,
		BaiduAppID:                    c.BaiduAppID,
		BaiduKey:                      mask(c.BaiduKey),
		HasBaiduKey:                   c.BaiduKey != "",
		BaiduURL:                      c.BaiduURL,
		GoogleAPIKey:                  mask(c.GoogleAPIKey),
		HasGoogleAPIKey:               c.GoogleAPIKey != "",
		GoogleURL:                     c.GoogleURL,
		GoogleFreeURL:                 c.GoogleFreeURL,
		DeepLAPIKey:                   mask(c.DeepLAPIKey),
		HasDeepLAPIKey:                c.DeepLAPIKey != "",
		DeepLURL:                      c.DeepLURL,
		OpenAIAPIKey:                  mask(c.OpenAIAPIKey),
		HasOpenAIAPIKey:               c.OpenAIAPIKey != "",
		OpenAIURL:                     c.OpenAIURL,
		OpenAIModel:                   c.OpenAIModel,
		EnableSubstitutions:           c.EnableSubstitutions,
		TitleSubstitutionTable:        c.TitleSubstitutionTable,
		GenreSubstitutionTable:        c.GenreSubstitutionTable,
		ActorSubstitutionTable:        c.ActorSubstitutionTable,
		EnableOrganizeMetadata:        c.EnableOrganizeMetadata,
		OrganizeMetadataIntervalHours: c.OrganizeMetadataIntervalHours,
		OrganizeMetadataSchedule:      c.OrganizeMetadataSchedule,
	}
}

// isMaskedPlaceholder reports whether a submitted secret is empty or a masked echo.
func isMaskedPlaceholder(v string) bool {
	v = strings.TrimSpace(v)
	if v == "" || v == MaskedSecret {
		return true
	}
	// Accept variants such as "••••••••" or "******" from UI clients.
	if strings.Trim(v, "*•·") == "" {
		return true
	}
	return false
}
