package enhance

import (
	"encoding/json"
	"strings"
	"sync"

	"emby-lite/internal/database"
)

const SettingConfigKey = "enhance.config"

// Config holds persisted browsing, playback display, search, cross-library merge,
// deep delete, and notification enhancement settings.
type Config struct {
	EnablePlaybackMediaSourceName         bool     `json:"enable_playback_mediasource_name"`
	EnableIntroMarkerCards                bool     `json:"enable_intro_marker_cards"`
	EnableEpisodeBackdropFallback         bool     `json:"enable_episode_backdrop_fallback"`
	EnableEpisodeImageAspectRatioOptimize bool     `json:"enable_episode_image_aspect_ratio_optimize"`
	HidePersonNoImage                     bool     `json:"hide_person_no_image"`
	HidePersonPreference                  []string `json:"hide_person_preference"` // no_image | actor_only
	EnablePinyinSortName                  bool     `json:"enable_pinyin_sort_name"`
	EnableSeriesTotalEpisodeCount         bool     `json:"enable_series_total_episode_count"`
	EnforceLibraryOrder                   bool     `json:"enforce_library_order"`
	ExcludeOriginalTitleFromSearch        bool     `json:"exclude_original_title_from_search"`
	SearchScope                           []string `json:"search_scope"` // Movie | BoxSet | Series | Season | Episode | Person
	MergeMultiVersion                     bool     `json:"merge_multi_version"`
	MergeMoviesScope                      string   `json:"merge_movies_scope"` // folder | library | global
	MergeSeriesScope                      string   `json:"merge_series_scope"` // library | global
	EnableDeepDelete                      bool     `json:"enable_deep_delete"`
	DeepDeleteAllowedPaths                []string `json:"deep_delete_allowed_paths"`
	EnableNotificationEnhance             bool     `json:"enable_notification_enhance"`
	TakeOverSystemLibraryNew              bool     `json:"take_over_system_library_new"`
}

func DefaultConfig() Config {
	return Config{
		EnablePlaybackMediaSourceName:         false,
		EnableIntroMarkerCards:                true,
		EnableEpisodeBackdropFallback:         false,
		EnableEpisodeImageAspectRatioOptimize: false,
		HidePersonNoImage:                     false,
		HidePersonPreference:                  []string{},
		EnablePinyinSortName:                  false,
		EnableSeriesTotalEpisodeCount:         false,
		EnforceLibraryOrder:                   false,
		ExcludeOriginalTitleFromSearch:        false,
		SearchScope:                           []string{"Movie", "BoxSet", "Series", "Person"},
		MergeMultiVersion:                     false,
		MergeMoviesScope:                      "library",
		MergeSeriesScope:                      "library",
		EnableDeepDelete:                      false,
		DeepDeleteAllowedPaths:                []string{},
		EnableNotificationEnhance:             true,
		TakeOverSystemLibraryNew:              false,
	}
}

func (c Config) Normalize() Config {
	c.HidePersonPreference = filterAllowed(c.HidePersonPreference, map[string]string{
		"no_image":   "no_image",
		"noimage":    "no_image",
		"actor_only": "actor_only",
		"actoronly":  "actor_only",
	})
	c.SearchScope = filterAllowed(c.SearchScope, map[string]string{
		"movie":      "Movie",
		"collection": "BoxSet",
		"boxset":     "BoxSet",
		"series":     "Series",
		"season":     "Season",
		"episode":    "Episode",
		"person":     "Person",
	})
	switch strings.ToLower(strings.TrimSpace(c.MergeMoviesScope)) {
	case "folder", "folderscope":
		c.MergeMoviesScope = "folder"
	case "global", "globalscope":
		c.MergeMoviesScope = "global"
	default:
		c.MergeMoviesScope = "library"
	}
	switch strings.ToLower(strings.TrimSpace(c.MergeSeriesScope)) {
	case "global", "globalscope":
		c.MergeSeriesScope = "global"
	default:
		c.MergeSeriesScope = "library"
	}
	seenPaths := make(map[string]bool, len(c.DeepDeleteAllowedPaths))
	cleanPaths := make([]string, 0, len(c.DeepDeleteAllowedPaths))
	for _, p := range c.DeepDeleteAllowedPaths {
		p = strings.TrimSpace(p)
		if p == "" || seenPaths[p] {
			continue
		}
		seenPaths[p] = true
		cleanPaths = append(cleanPaths, p)
	}
	c.DeepDeleteAllowedPaths = cleanPaths
	return c
}

func (c Config) HideNoImage() bool {
	if !c.HidePersonNoImage {
		return false
	}
	if len(c.HidePersonPreference) == 0 {
		return true
	}
	for _, p := range c.HidePersonPreference {
		if p == "no_image" {
			return true
		}
	}
	return false
}

func (c Config) HideNonActors() bool {
	if !c.HidePersonNoImage {
		return false
	}
	for _, p := range c.HidePersonPreference {
		if p == "actor_only" {
			return true
		}
	}
	return false
}

func filterAllowed(in []string, allowed map[string]string) []string {
	if len(in) == 0 {
		return []string{}
	}
	seen := make(map[string]bool, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		k := strings.ToLower(strings.TrimSpace(s))
		if canon, ok := allowed[k]; ok && !seen[canon] {
			seen[canon] = true
			out = append(out, canon)
		}
	}
	return out
}

// Service manages enhancement config, deep delete, cross-library virtual merge, and maintenance.
type Service struct {
	db *database.DB

	mu  sync.RWMutex
	cfg Config
}

func NewService(db *database.DB) *Service {
	s := &Service{
		db:  db,
		cfg: DefaultConfig(),
	}
	s.Reload()
	return s
}

func (s *Service) Reload() {
	def := DefaultConfig()
	if s.db == nil {
		s.mu.Lock()
		s.cfg = def
		s.mu.Unlock()
		return
	}
	raw := strings.TrimSpace(s.db.GetSetting(SettingConfigKey, ""))
	if raw == "" {
		s.mu.Lock()
		s.cfg = def
		s.mu.Unlock()
		return
	}
	cfg := def
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		cfg = def
	}
	s.mu.Lock()
	s.cfg = cfg.Normalize()
	s.mu.Unlock()
}

func (s *Service) GetConfig() Config {
	if s == nil {
		return DefaultConfig()
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg
}

func (s *Service) SaveConfig(in Config) (Config, error) {
	norm := in.Normalize()
	raw, err := json.Marshal(norm)
	if err != nil {
		return Config{}, err
	}
	if s.db != nil {
		if err := s.db.SetSetting(SettingConfigKey, string(raw), false); err != nil {
			return Config{}, err
		}
		s.db.BumpLibraryRevision()
	}
	s.mu.Lock()
	s.cfg = norm
	s.mu.Unlock()
	return norm, nil
}
