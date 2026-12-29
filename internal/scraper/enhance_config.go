package scraper

import (
	"encoding/json"
	"regexp"
	"strings"
	"unicode"
)

const (
	SettingEnhanceConfigKey       = "scraper.enhance.config"
	SettingRecentRefreshConfigKey = "scheduled.recent_metadata.config"

	RefreshModeFill    = "Fill"
	RefreshModeReplace = "Replace"
)

var (
	placeholderEpisodeRe = regexp.MustCompile(`(?i)^(第\s*\d+\s*集|episode\s*\d+|ep\.?\s*\d+)$`)
	supportedFallbackMap = map[string]string{
		"zh-cn": "zh-CN",
		"zh-sg": "zh-SG",
		"zh-hk": "zh-HK",
		"zh-tw": "zh-TW",
	}
)

// EnhanceConfig holds TMDB fallback, episode group, missing episodes, and Douban role settings.
type EnhanceConfig struct {
	MaxConcurrentCount             int      `json:"max_concurrent_count"`
	EnableAlternativeTitleFallback bool     `json:"enable_alternative_title_fallback"`
	FallbackLanguages              []string `json:"fallback_languages"`
	BlockNonFallbackLanguage       bool     `json:"block_non_fallback_language"`
	EnableOriginalPoster           bool     `json:"enable_original_poster"`
	EnableMovieDbEpisodeGroup      bool     `json:"enable_moviedb_episode_group"`
	EnableMissingEpisodesEnhance   bool     `json:"enable_missing_episodes_enhance"`
	EnableLocalEpisodeGroup        bool     `json:"enable_local_episode_group"`
	EnableDoubanRole               bool     `json:"enable_douban_role"`
}

// RecentRefreshConfig configures the "Refresh Recent Metadata" scheduled/manual task.
type RecentRefreshConfig struct {
	Days                           int      `json:"days"`
	Mode                           string   `json:"mode"` // Fill | Replace
	ReplaceExistingImages          bool     `json:"replace_existing_images"`
	ReplaceExistingThumbnails      bool     `json:"replace_existing_thumbnails"`
	EnablePremiereDateFilter       bool     `json:"enable_premiere_date_filter"`
	RefreshCompletedSeriesEpisodes bool     `json:"refresh_completed_series_episodes"`
	LibraryIDs                     []string `json:"library_ids"`
}

func DefaultEnhanceConfig() EnhanceConfig {
	return EnhanceConfig{
		MaxConcurrentCount:             3,
		EnableAlternativeTitleFallback: true,
		FallbackLanguages:              []string{"zh-SG", "zh-HK", "zh-TW"},
		BlockNonFallbackLanguage:       false,
		EnableOriginalPoster:           false,
		EnableMovieDbEpisodeGroup:      true,
		EnableMissingEpisodesEnhance:   true,
		EnableLocalEpisodeGroup:        false,
		EnableDoubanRole:               false,
	}
}

func (c EnhanceConfig) Normalize() EnhanceConfig {
	if c.MaxConcurrentCount < 1 {
		c.MaxConcurrentCount = 3
	}
	if c.MaxConcurrentCount > 20 {
		c.MaxConcurrentCount = 20
	}
	seen := make(map[string]bool, len(c.FallbackLanguages))
	langs := make([]string, 0, len(c.FallbackLanguages))
	for _, raw := range c.FallbackLanguages {
		k := strings.ToLower(strings.TrimSpace(raw))
		if canon, ok := supportedFallbackMap[k]; ok && !seen[canon] {
			seen[canon] = true
			langs = append(langs, canon)
		}
	}
	c.FallbackLanguages = langs
	return c
}

func DefaultRecentRefreshConfig() RecentRefreshConfig {
	return RecentRefreshConfig{
		Days:                           3,
		Mode:                           RefreshModeFill,
		ReplaceExistingImages:          false,
		ReplaceExistingThumbnails:      false,
		EnablePremiereDateFilter:       true,
		RefreshCompletedSeriesEpisodes: true,
		LibraryIDs:                     []string{},
	}
}

func (c RecentRefreshConfig) Normalize() RecentRefreshConfig {
	if c.Days < 0 {
		c.Days = 0
	}
	if c.Days > 3650 {
		c.Days = 3650
	}
	if !strings.EqualFold(strings.TrimSpace(c.Mode), RefreshModeReplace) {
		c.Mode = RefreshModeFill
	} else {
		c.Mode = RefreshModeReplace
	}
	seen := make(map[string]bool, len(c.LibraryIDs))
	libs := make([]string, 0, len(c.LibraryIDs))
	for _, id := range c.LibraryIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			libs = append(libs, id)
		}
	}
	c.LibraryIDs = libs
	return c
}

// Disabled returns the neutral metadata-enhancement configuration used while
// the MediaInfoKeeper plugin is switched off. General scraping (TMDB
// credentials, queue, search, manual scrape, cover extraction) is unaffected.
func (c EnhanceConfig) Disabled() EnhanceConfig {
	c.EnableAlternativeTitleFallback = false
	c.FallbackLanguages = []string{}
	c.BlockNonFallbackLanguage = false
	c.EnableOriginalPoster = false
	c.EnableMovieDbEpisodeGroup = false
	c.EnableMissingEpisodesEnhance = false
	c.EnableLocalEpisodeGroup = false
	c.EnableDoubanRole = false
	return c
}

// SetEnhanceEnabledGate attaches the MediaInfoKeeper master switch for
// metadata enhancement runtime behavior.
func (s *Service) SetEnhanceEnabledGate(fn func() bool) {
	if s == nil {
		return
	}
	s.enhanceGateMu.Lock()
	s.enhanceGate = fn
	s.enhanceGateMu.Unlock()
}

// EnhanceEnabled reports whether MediaInfoKeeper metadata enhancements are on.
func (s *Service) EnhanceEnabled() bool {
	if s == nil {
		return false
	}
	s.enhanceGateMu.RLock()
	fn := s.enhanceGate
	s.enhanceGateMu.RUnlock()
	return fn == nil || fn()
}

// EffectiveEnhanceConfig returns persisted enhancement settings while enabled,
// or all enhancement toggles disabled while MediaInfoKeeper is off.
func (s *Service) EffectiveEnhanceConfig() EnhanceConfig {
	if s == nil {
		return DefaultEnhanceConfig().Disabled()
	}
	cfg := s.GetEnhanceConfig()
	if !s.EnhanceEnabled() {
		return cfg.Disabled()
	}
	return cfg
}

// GetEnhanceConfig loads persisted metadata enhancement config.
func (s *Service) GetEnhanceConfig() EnhanceConfig {
	def := DefaultEnhanceConfig()
	if s.db == nil {
		return def
	}
	raw := strings.TrimSpace(s.db.GetSetting(SettingEnhanceConfigKey, ""))
	if raw == "" {
		return def
	}
	cfg := def
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return def
	}
	return cfg.Normalize()
}

// SaveEnhanceConfig persists metadata enhancement settings.
func (s *Service) SaveEnhanceConfig(in EnhanceConfig) (EnhanceConfig, error) {
	norm := in.Normalize()
	raw, err := json.Marshal(norm)
	if err != nil {
		return EnhanceConfig{}, err
	}
	if s.db != nil {
		if err := s.db.SetSetting(SettingEnhanceConfigKey, string(raw), false); err != nil {
			return EnhanceConfig{}, err
		}
	}
	return norm, nil
}

// GetRecentRefreshConfig loads persisted recent-metadata refresh task settings.
func (s *Service) GetRecentRefreshConfig() RecentRefreshConfig {
	def := DefaultRecentRefreshConfig()
	if s.db == nil {
		return def
	}
	raw := strings.TrimSpace(s.db.GetSetting(SettingRecentRefreshConfigKey, ""))
	if raw == "" {
		return def
	}
	cfg := def
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return def
	}
	return cfg.Normalize()
}

// SaveRecentRefreshConfig persists recent-metadata refresh task settings.
func (s *Service) SaveRecentRefreshConfig(in RecentRefreshConfig) (RecentRefreshConfig, error) {
	norm := in.Normalize()
	raw, err := json.Marshal(norm)
	if err != nil {
		return RecentRefreshConfig{}, err
	}
	if s.db != nil {
		if err := s.db.SetSetting(SettingRecentRefreshConfigKey, string(raw), false); err != nil {
			return RecentRefreshConfig{}, err
		}
	}
	return norm, nil
}

// ContainsChinese reports whether s contains at least one CJK unified ideograph.
func ContainsChinese(s string) bool {
	for _, r := range s {
		if unicode.Is(unicode.Han, r) {
			return true
		}
	}
	return false
}

// IsPlaceholderEpisodeName reports whether an episode title is an untranslated placeholder like "第 1 集" or "Episode 1".
func IsPlaceholderEpisodeName(s string) bool {
	s = strings.TrimSpace(s)
	if s == "" {
		return true
	}
	return placeholderEpisodeRe.MatchString(s)
}

func wantsChineseLanguage(lang string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(lang)), "zh")
}
