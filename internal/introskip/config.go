package introskip

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
)

const (
	SettingConfigKey       = "introskip.config"
	DefaultIntroDBURL      = "https://api.introdb.app"
	DefaultTheIntroDBURL   = "https://api.theintrodb.org/v4"

	ModeCurrentOnly = "CurrentOnly"
	ModeFillMissing = "FillMissing"
	ModeOverwrite   = "Overwrite"

	SourceManual           = "manual"
	SourceAudioFingerprint = "audio_fingerprint"
	SourceChapterMap       = "chapter_map"
	SourceTheIntroDB       = "theintrodb"
	SourceIntroDB          = "introdb"
	SourcePlayBehavior     = "play_behavior"
)

// Config is the persisted intro/credits detection, online provider, and playback-marking config.
type Config struct {
	EnableIntroDB                    bool     `json:"enable_introdb"`
	IntroDBBaseURL                   string   `json:"introdb_base_url"`
	IntroDBAPIKeyEnc                 string   `json:"introdb_api_key_enc,omitempty"`
	EnableTheIntroDB                 bool     `json:"enable_theintrodb"`
	TheIntroDBBaseURL                string   `json:"theintrodb_base_url"`
	TheIntroDBAPIKeyEnc              string   `json:"theintrodb_api_key_enc,omitempty"`
	ScanIntroOnFavorite              bool     `json:"scan_intro_on_favorite"`
	FilterPlainChapters              bool     `json:"filter_plain_chapters"`
	IntroDetectionFingerprintMinutes int      `json:"intro_detection_fingerprint_minutes"`
	IntroDetectionMaxConcurrentCount int      `json:"intro_detection_max_concurrent_count"`
	EnableIntroMarker                bool     `json:"enable_intro_marker"`
	IntroMarkerMode                  string   `json:"intro_marker_mode"`
	EnableCreditsMarker              bool     `json:"enable_credits_marker"`
	CreditsMarkerMode                string   `json:"credits_marker_mode"`
	MinOpeningPlotDurationSeconds    int      `json:"min_opening_plot_duration_seconds"`
	MaxIntroDurationSeconds          int      `json:"max_intro_duration_seconds"`
	MaxCreditsDurationSeconds        int      `json:"max_credits_duration_seconds"`
	LibraryScope                     []string `json:"library_scope"`
	UserScope                        []string `json:"user_scope"`
	SubmitWindowDays                 int      `json:"submit_window_days"`
	SubmitLibraryIDs                 []string `json:"submit_library_ids"`
}

// PublicConfig is the sanitized admin API representation (API keys are write-only).
type PublicConfig struct {
	EnableIntroDB                    bool     `json:"enable_introdb"`
	IntroDBBaseURL                   string   `json:"introdb_base_url"`
	HasIntroDBAPIKey                 bool     `json:"has_introdb_api_key"`
	IntroDBAPIKey                    string   `json:"introdb_api_key,omitempty"`
	ClearIntroDBAPIKey               bool     `json:"clear_introdb_api_key,omitempty"`
	EnableTheIntroDB                 bool     `json:"enable_theintrodb"`
	TheIntroDBBaseURL                string   `json:"theintrodb_base_url"`
	HasTheIntroDBAPIKey              bool     `json:"has_theintrodb_api_key"`
	TheIntroDBAPIKey                 string   `json:"theintrodb_api_key,omitempty"`
	ClearTheIntroDBAPIKey            bool     `json:"clear_theintrodb_api_key,omitempty"`
	ScanIntroOnFavorite              bool     `json:"scan_intro_on_favorite"`
	FilterPlainChapters              bool     `json:"filter_plain_chapters"`
	IntroDetectionFingerprintMinutes int      `json:"intro_detection_fingerprint_minutes"`
	IntroDetectionMaxConcurrentCount int      `json:"intro_detection_max_concurrent_count"`
	EnableIntroMarker                bool     `json:"enable_intro_marker"`
	IntroMarkerMode                  string   `json:"intro_marker_mode"`
	EnableCreditsMarker              bool     `json:"enable_credits_marker"`
	CreditsMarkerMode                string   `json:"credits_marker_mode"`
	MinOpeningPlotDurationSeconds    int      `json:"min_opening_plot_duration_seconds"`
	MaxIntroDurationSeconds          int      `json:"max_intro_duration_seconds"`
	MaxCreditsDurationSeconds        int      `json:"max_credits_duration_seconds"`
	LibraryScope                     []string `json:"library_scope"`
	UserScope                        []string `json:"user_scope"`
	SubmitWindowDays                 int      `json:"submit_window_days"`
	SubmitLibraryIDs                 []string `json:"submit_library_ids"`
}

func DefaultConfig() Config {
	return Config{
		EnableIntroDB:                    true,
		IntroDBBaseURL:                   DefaultIntroDBURL,
		EnableTheIntroDB:                 true,
		TheIntroDBBaseURL:                DefaultTheIntroDBURL,
		ScanIntroOnFavorite:              true,
		FilterPlainChapters:              true,
		IntroDetectionFingerprintMinutes: 10,
		IntroDetectionMaxConcurrentCount: 1,
		EnableIntroMarker:                false,
		IntroMarkerMode:                  ModeFillMissing,
		EnableCreditsMarker:              false,
		CreditsMarkerMode:                ModeFillMissing,
		MinOpeningPlotDurationSeconds:    60,
		MaxIntroDurationSeconds:          180,
		MaxCreditsDurationSeconds:        360,
		LibraryScope:                     []string{},
		UserScope:                        []string{},
		SubmitWindowDays:                 3,
		SubmitLibraryIDs:                 []string{},
	}
}

func (c Config) Normalize() Config {
	c.IntroDBBaseURL = strings.TrimRight(strings.TrimSpace(c.IntroDBBaseURL), "/")
	if c.IntroDBBaseURL == "" {
		c.IntroDBBaseURL = DefaultIntroDBURL
	}
	c.TheIntroDBBaseURL = strings.TrimRight(strings.TrimSpace(c.TheIntroDBBaseURL), "/")
	if c.TheIntroDBBaseURL == "" {
		c.TheIntroDBBaseURL = DefaultTheIntroDBURL
	}
	c.IntroDetectionFingerprintMinutes = clampInt(c.IntroDetectionFingerprintMinutes, 2, 20, 10)
	c.IntroDetectionMaxConcurrentCount = clampInt(c.IntroDetectionMaxConcurrentCount, 1, 10, 1)
	c.MinOpeningPlotDurationSeconds = clampInt(c.MinOpeningPlotDurationSeconds, 30, 120, 60)
	c.MaxIntroDurationSeconds = clampInt(c.MaxIntroDurationSeconds, 10, 600, 180)
	c.MaxCreditsDurationSeconds = clampInt(c.MaxCreditsDurationSeconds, 10, 600, 360)
	if c.SubmitWindowDays < 0 {
		c.SubmitWindowDays = 0
	}
	if c.SubmitWindowDays > 3650 {
		c.SubmitWindowDays = 3650
	}
	c.IntroMarkerMode = normalizeMode(c.IntroMarkerMode)
	c.CreditsMarkerMode = normalizeMode(c.CreditsMarkerMode)
	c.LibraryScope = cleanStringSlice(c.LibraryScope)
	c.UserScope = cleanStringSlice(c.UserScope)
	c.SubmitLibraryIDs = cleanStringSlice(c.SubmitLibraryIDs)
	return c
}

func normalizeMode(raw string) string {
	switch strings.TrimSpace(raw) {
	case ModeCurrentOnly:
		return ModeCurrentOnly
	case ModeOverwrite:
		return ModeOverwrite
	default:
		return ModeFillMissing
	}
}

func clampInt(val, minV, maxV, def int) int {
	if val == 0 {
		return def
	}
	if val < minV {
		return minV
	}
	if val > maxV {
		return maxV
	}
	return val
}

func cleanStringSlice(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	return out
}

func unmarshalConfig(raw string) Config {
	def := DefaultConfig()
	if strings.TrimSpace(raw) == "" {
		return def
	}
	cfg := def
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return def
	}
	return cfg.Normalize()
}

func toPublicConfig(c Config) PublicConfig {
	return PublicConfig{
		EnableIntroDB:                    c.EnableIntroDB,
		IntroDBBaseURL:                   c.IntroDBBaseURL,
		HasIntroDBAPIKey:                 c.IntroDBAPIKeyEnc != "",
		EnableTheIntroDB:                 c.EnableTheIntroDB,
		TheIntroDBBaseURL:                c.TheIntroDBBaseURL,
		HasTheIntroDBAPIKey:              c.TheIntroDBAPIKeyEnc != "",
		ScanIntroOnFavorite:              c.ScanIntroOnFavorite,
		FilterPlainChapters:              c.FilterPlainChapters,
		IntroDetectionFingerprintMinutes: c.IntroDetectionFingerprintMinutes,
		IntroDetectionMaxConcurrentCount: c.IntroDetectionMaxConcurrentCount,
		EnableIntroMarker:                c.EnableIntroMarker,
		IntroMarkerMode:                  c.IntroMarkerMode,
		EnableCreditsMarker:              c.EnableCreditsMarker,
		CreditsMarkerMode:                c.CreditsMarkerMode,
		MinOpeningPlotDurationSeconds:    c.MinOpeningPlotDurationSeconds,
		MaxIntroDurationSeconds:          c.MaxIntroDurationSeconds,
		MaxCreditsDurationSeconds:        c.MaxCreditsDurationSeconds,
		LibraryScope:                     append([]string{}, c.LibraryScope...),
		UserScope:                        append([]string{}, c.UserScope...),
		SubmitWindowDays:                 c.SubmitWindowDays,
		SubmitLibraryIDs:                 append([]string{}, c.SubmitLibraryIDs...),
	}
}

func encryptSecret(secret, plain string) (string, error) {
	if plain == "" {
		return "", nil
	}
	sum := sha256.Sum256([]byte("emby-lite-introskip:" + secret))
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
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func decryptSecret(secret, encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte("emby-lite-introskip:" + secret))
	block, err := aes.NewCipher(sum[:])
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
