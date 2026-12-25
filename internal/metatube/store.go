package metatube

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	"emby-lite/internal/database"
)

const secretCipherPrefix = "enc:v1:"

// Store persists MetaTube configuration in the settings table with secret
// fields encrypted and masked when read back through the admin API.
type Store struct {
	db *database.DB
	mu sync.Mutex
}

func NewStore(db *database.DB) *Store {
	return &Store{db: db}
}

func (s *Store) secret() string {
	if s == nil || s.db == nil {
		return "default-secret"
	}
	return s.db.GetSetting("image_secret", "default-secret")
}

func (s *Store) encryptField(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	enc, err := encryptSecret(s.secret(), v)
	if err != nil {
		return "", err
	}
	return secretCipherPrefix + enc, nil
}

func (s *Store) decryptField(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v == "" {
		return "", nil
	}
	if !strings.HasPrefix(v, secretCipherPrefix) {
		// Tolerate legacy/hand-edited plaintext values.
		return v, nil
	}
	plain, err := decryptSecret(s.secret(), strings.TrimPrefix(v, secretCipherPrefix))
	if err != nil {
		return "", fmt.Errorf("decrypt metatube secret: %w", err)
	}
	return plain, nil
}

func (s *Store) loadConfigUnlocked() (Config, error) {
	cfg := DefaultConfig()
	if s == nil || s.db == nil {
		return cfg.Normalize(), nil
	}
	raw := strings.TrimSpace(s.db.GetSetting(SettingConfigKey, ""))
	if raw == "" {
		return cfg.Normalize(), nil
	}
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultConfig().Normalize(), fmt.Errorf("decode metatube config: %w", err)
	}
	decrypt := func(name, value string) (string, error) {
		plain, err := s.decryptField(value)
		if err != nil {
			return "", fmt.Errorf("decode metatube config %s: %w", name, err)
		}
		return plain, nil
	}
	var err error
	if cfg.Token, err = decrypt("token", cfg.Token); err != nil {
		return DefaultConfig().Normalize(), err
	}
	if cfg.BaiduKey, err = decrypt("baidu_key", cfg.BaiduKey); err != nil {
		return DefaultConfig().Normalize(), err
	}
	if cfg.GoogleAPIKey, err = decrypt("google_api_key", cfg.GoogleAPIKey); err != nil {
		return DefaultConfig().Normalize(), err
	}
	if cfg.DeepLAPIKey, err = decrypt("deepl_api_key", cfg.DeepLAPIKey); err != nil {
		return DefaultConfig().Normalize(), err
	}
	if cfg.OpenAIAPIKey, err = decrypt("openai_api_key", cfg.OpenAIAPIKey); err != nil {
		return DefaultConfig().Normalize(), err
	}
	return cfg.Normalize(), nil
}

func (s *Store) saveConfigUnlocked(cfg Config) error {
	if s == nil || s.db == nil {
		return fmt.Errorf("metatube store requires a database")
	}
	persist := cfg
	var err error
	if persist.Token, err = s.encryptField(cfg.Token); err != nil {
		return err
	}
	if persist.BaiduKey, err = s.encryptField(cfg.BaiduKey); err != nil {
		return err
	}
	if persist.GoogleAPIKey, err = s.encryptField(cfg.GoogleAPIKey); err != nil {
		return err
	}
	if persist.DeepLAPIKey, err = s.encryptField(cfg.DeepLAPIKey); err != nil {
		return err
	}
	if persist.OpenAIAPIKey, err = s.encryptField(cfg.OpenAIAPIKey); err != nil {
		return err
	}
	data, err := json.Marshal(persist)
	if err != nil {
		return err
	}
	return s.db.SetSetting(SettingConfigKey, string(data), true)
}

// GetConfig returns the decrypted runtime configuration.
func (s *Store) GetConfig() Config {
	if s == nil {
		return DefaultConfig().Normalize()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.loadConfigUnlocked()
	if err != nil {
		slog.Error("metatube config load failed", "err", err)
		return DefaultConfig().Normalize()
	}
	return cfg
}

// SaveConfig validates, encrypts and persists a full runtime configuration.
func (s *Store) SaveConfig(in Config) (Config, error) {
	if s == nil {
		return Config{}, fmt.Errorf("metatube store unavailable")
	}
	cfg := in.Normalize()
	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.saveConfigUnlocked(cfg); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// SetEnabled atomically flips the plugin switch without overwriting other
// concurrently saved config fields.
func (s *Store) SetEnabled(enabled bool) error {
	if s == nil {
		return fmt.Errorf("metatube store unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.loadConfigUnlocked()
	if err != nil {
		return err
	}
	if cfg.Enabled == enabled {
		return nil
	}
	cfg.Enabled = enabled
	if err := cfg.Validate(); err != nil {
		return err
	}
	return s.saveConfigUnlocked(cfg)
}

// GetPublicConfig returns the masked admin-facing configuration.
func (s *Store) GetPublicConfig() PublicConfig {
	return s.GetConfig().ToPublic()
}
func secretTargetOriginChanged(current, next, fallback string) bool {
	curURL := strings.TrimSpace(current)
	if curURL == "" {
		curURL = fallback
	}
	nextURL := strings.TrimSpace(next)
	if nextURL == "" {
		nextURL = fallback
	}
	return !sameOriginURL(curURL, nextURL)
}

// validateRetainedSecretOrigins rejects reusing stored secrets after their
// target origin (or the MetaTube server origin for token/baidu key) changes.
// Callers must explicitly resubmit the new secret or set the matching Clear*
// flag.
func validateRetainedSecretOrigins(old Config, in PublicConfig) error {
	serverChanged := !sameOriginURL(old.ServerURL, in.ServerURL)
	if old.Token != "" && isMaskedPlaceholder(in.Token) && !in.ClearToken && serverChanged {
		return fmt.Errorf("MetaTube Server URL 已变更到不同源，请重新填写 Token 或先清除旧 Token")
	}
	if old.BaiduKey != "" && isMaskedPlaceholder(in.BaiduKey) && !in.ClearBaiduKey {
		if serverChanged || secretTargetOriginChanged(old.BaiduURL, in.BaiduURL, defaultBaiduTranslateURL) {
			return fmt.Errorf("百度翻译 URL 或 MetaTube Server URL 已变更到不同源，请重新填写百度翻译 Key 或先清除旧 Key")
		}
	}
	if old.GoogleAPIKey != "" && isMaskedPlaceholder(in.GoogleAPIKey) && !in.ClearGoogleAPIKey {
		if secretTargetOriginChanged(old.GoogleURL, in.GoogleURL, defaultGoogleTranslateURL) {
			return fmt.Errorf("Google 翻译 URL 已变更到不同源，请重新填写 Google API Key 或先清除旧 Key")
		}
	}
	if old.DeepLAPIKey != "" && isMaskedPlaceholder(in.DeepLAPIKey) && !in.ClearDeepLAPIKey {
		if secretTargetOriginChanged(old.DeepLURL, in.DeepLURL, defaultDeepLTranslateURL) {
			return fmt.Errorf("DeepL URL 已变更到不同源，请重新填写 DeepL API Key 或先清除旧 Key")
		}
	}
	if old.OpenAIAPIKey != "" && isMaskedPlaceholder(in.OpenAIAPIKey) && !in.ClearOpenAIAPIKey {
		if secretTargetOriginChanged(old.OpenAIURL, in.OpenAIURL, defaultOpenAITranslateURL) {
			return fmt.Errorf("OpenAI URL 已变更到不同源，请重新填写 OpenAI API Key 或先清除旧 Key")
		}
	}
	return nil
}

func mergeSecret(existing, submitted string, clear bool) string {
	if clear {
		return ""
	}
	if isMaskedPlaceholder(submitted) {
		return existing
	}
	return strings.TrimSpace(submitted)
}

// SavePublicConfig merges an admin submission with stored values. Empty or
// masked secret fields preserve the existing secret; Clear* flags remove it.
// An optional enabled pointer atomically updates the plugin switch in the same
// critical section; when omitted or nil the stored switch is preserved if a
// patch pointer was supplied, otherwise in.Enabled is used for compatibility.
func (s *Store) SavePublicConfig(in PublicConfig, enabledPatch ...*bool) (PublicConfig, error) {
	if s == nil {
		return PublicConfig{}, fmt.Errorf("metatube store unavailable")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	cfg, err := s.loadConfigUnlocked()
	if err != nil {
		return PublicConfig{}, err
	}

	if len(enabledPatch) > 0 {
		if enabledPatch[0] != nil {
			cfg.Enabled = *enabledPatch[0]
		}
	} else {
		cfg.Enabled = in.Enabled
	}
	if err := validateRetainedSecretOrigins(cfg, in); err != nil {
		return PublicConfig{}, err
	}
	cfg.Token = mergeSecret(cfg.Token, in.Token, in.ClearToken)
	cfg.ServerURL = in.ServerURL
	cfg.Timeout = in.Timeout

	cfg.EnableCollections = in.EnableCollections
	cfg.EnableDirectors = in.EnableDirectors
	cfg.EnableRatings = in.EnableRatings
	cfg.EnableRealActorNames = in.EnableRealActorNames
	cfg.EnableBadges = in.EnableBadges
	cfg.BadgeURL = in.BadgeURL
	cfg.PrimaryImageRatio = in.PrimaryImageRatio
	cfg.DefaultImageQuality = in.DefaultImageQuality
	cfg.EnableTemplate = in.EnableTemplate
	cfg.DefaultTitleTemplate = in.DefaultTitleTemplate
	cfg.DefaultTaglineTemplate = in.DefaultTaglineTemplate

	cfg.EnableMovieProviderFilter = in.EnableMovieProviderFilter
	cfg.MovieProviderFilter = append([]string(nil), in.MovieProviderFilter...)
	cfg.EnableFallback = in.EnableFallback

	cfg.TranslationMode = in.TranslationMode
	cfg.TranslationEngine = in.TranslationEngine
	cfg.TargetLanguage = in.TargetLanguage
	cfg.BaiduAppID = in.BaiduAppID
	cfg.BaiduKey = mergeSecret(cfg.BaiduKey, in.BaiduKey, in.ClearBaiduKey)
	cfg.BaiduURL = in.BaiduURL
	cfg.GoogleAPIKey = mergeSecret(cfg.GoogleAPIKey, in.GoogleAPIKey, in.ClearGoogleAPIKey)
	cfg.GoogleURL = in.GoogleURL
	cfg.GoogleFreeURL = in.GoogleFreeURL
	cfg.DeepLAPIKey = mergeSecret(cfg.DeepLAPIKey, in.DeepLAPIKey, in.ClearDeepLAPIKey)
	cfg.DeepLURL = in.DeepLURL
	cfg.OpenAIAPIKey = mergeSecret(cfg.OpenAIAPIKey, in.OpenAIAPIKey, in.ClearOpenAIAPIKey)
	cfg.OpenAIURL = in.OpenAIURL
	cfg.OpenAIModel = in.OpenAIModel

	cfg.EnableSubstitutions = in.EnableSubstitutions
	cfg.TitleSubstitutionTable = in.TitleSubstitutionTable
	cfg.GenreSubstitutionTable = in.GenreSubstitutionTable
	cfg.ActorSubstitutionTable = in.ActorSubstitutionTable

	cfg.EnableOrganizeMetadata = in.EnableOrganizeMetadata
	cfg.OrganizeMetadataIntervalHours = in.OrganizeMetadataIntervalHours
	cfg.OrganizeMetadataSchedule = in.OrganizeMetadataSchedule
	cfg = cfg.Normalize()
	if err := cfg.Validate(); err != nil {
		return PublicConfig{}, err
	}
	if err := s.saveConfigUnlocked(cfg); err != nil {
		return PublicConfig{}, err
	}
	return cfg.ToPublic(), nil
}
