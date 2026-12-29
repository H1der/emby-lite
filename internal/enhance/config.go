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

	mu          sync.RWMutex
	cfg         Config
	enabledGate func() bool

	// persistMu serializes full PUT and partial PATCH saves (read-modify-write)
	// so concurrent display-enhance and deep-delete panels can never lose fields.
	persistMu sync.Mutex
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

// SetEnabledGate attaches the MediaInfoKeeper master switch. Runtime consumers
// must use EffectiveConfig so disabling the plugin immediately disables every
// enhancement without touching the persisted settings.
func (s *Service) SetEnabledGate(fn func() bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.enabledGate = fn
	s.mu.Unlock()
}

// Enabled reports whether the MediaInfoKeeper master switch is on. A nil gate
// defaults to enabled so standalone services and tests keep working.
func (s *Service) Enabled() bool {
	if s == nil {
		return false
	}
	s.mu.RLock()
	fn := s.enabledGate
	s.mu.RUnlock()
	return fn == nil || fn()
}

// DisabledConfig returns the neutral enhancement configuration used while the
// MediaInfoKeeper plugin is disabled.
func DisabledConfig() Config {
	c := DefaultConfig()
	c.EnablePlaybackMediaSourceName = false
	c.EnableIntroMarkerCards = false
	c.EnableEpisodeBackdropFallback = false
	c.EnableEpisodeImageAspectRatioOptimize = false
	c.HidePersonNoImage = false
	c.HidePersonPreference = []string{}
	c.EnablePinyinSortName = false
	c.EnableSeriesTotalEpisodeCount = false
	c.EnforceLibraryOrder = false
	c.ExcludeOriginalTitleFromSearch = false
	c.SearchScope = []string{}
	c.MergeMultiVersion = false
	c.MergeMoviesScope = "library"
	c.MergeSeriesScope = "library"
	c.EnableDeepDelete = false
	c.DeepDeleteAllowedPaths = []string{}
	c.EnableNotificationEnhance = false
	c.TakeOverSystemLibraryNew = false
	return c
}

// EffectiveConfig returns the persisted configuration while the plugin is
// enabled, or a neutral all-disabled configuration while it is switched off.
func (s *Service) EffectiveConfig() Config {
	if s == nil {
		return DisabledConfig()
	}
	if !s.Enabled() {
		return DisabledConfig()
	}
	return s.GetConfig()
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
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.saveConfigLocked(in)
}

// PatchConfig applies only the provided JSON fields onto the latest persisted
// configuration under persistMu, preserving every omitted field. This is the
// safe endpoint for panels sharing enhance.config (display enhancements vs deep
// delete) so concurrent saves never overwrite each other's settings.
func (s *Service) PatchConfig(patch map[string]json.RawMessage) (Config, error) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	cur := s.GetConfig()
	base, err := json.Marshal(cur)
	if err != nil {
		return Config{}, err
	}
	merged := map[string]json.RawMessage{}
	if err := json.Unmarshal(base, &merged); err != nil {
		return Config{}, err
	}
	for k, v := range patch {
		merged[k] = v
	}
	rawMerged, err := json.Marshal(merged)
	if err != nil {
		return Config{}, err
	}
	var next Config
	if err := json.Unmarshal(rawMerged, &next); err != nil {
		return Config{}, err
	}
	return s.saveConfigLocked(next)
}

func (s *Service) saveConfigLocked(in Config) (Config, error) {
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
