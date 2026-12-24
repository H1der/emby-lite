package mediainfo

import (
	"encoding/json"
	"path/filepath"
	"strings"
)

const SettingConfigKey = "mediainfo.config"

// Config holds persisted MediaInfo persistence, prefetch, and extraction settings.
type Config struct {
	// Enabled is the MediaInfoKeeper plugin master switch. It was added after the
	// original settings row shipped; legacy rows without the key are migrated in
	// unmarshalConfig from their previously active sub-switches, so an existing
	// installation never loses a working configuration on upgrade.
	Enabled                      bool   `json:"enabled"`
	EnableMediaInfoPrefetch      bool   `json:"enable_mediainfo_prefetch"`
	ExtractMediaInfoOnItemDetail bool   `json:"extract_mediainfo_on_item_detail"`
	DeleteMediaInfoJsonOnRemove  bool   `json:"delete_mediainfo_json_on_remove"`
	WatchStrmContentChanges      bool   `json:"watch_strm_content_changes"`
	MediaInfoJsonRootFolder      string `json:"mediainfo_json_root_folder"`
	ExtractMediaInfoAttemptCount int    `json:"extract_mediainfo_attempt_count"`
	MaxConcurrentCount           int    `json:"max_concurrent_count"`
}

// DefaultConfig returns defaults aligned with MediaInfoKeeper while keeping data under DATA_DIR/mediainfo.
func DefaultConfig(dataDir string) Config {
	root := filepath.Join(strings.TrimSpace(dataDir), "mediainfo")
	if strings.TrimSpace(dataDir) == "" {
		root = filepath.Join(".", "data", "mediainfo")
	}
	return Config{
		Enabled:                      true,
		EnableMediaInfoPrefetch:      true,
		ExtractMediaInfoOnItemDetail: false,
		DeleteMediaInfoJsonOnRemove:  false,
		WatchStrmContentChanges:      true,
		MediaInfoJsonRootFolder:      filepath.Clean(root),
		ExtractMediaInfoAttemptCount: 3,
		MaxConcurrentCount:           1,
	}
}

func (c Config) Normalize() Config {
	c.MediaInfoJsonRootFolder = strings.TrimSpace(c.MediaInfoJsonRootFolder)
	if c.ExtractMediaInfoAttemptCount < 1 {
		c.ExtractMediaInfoAttemptCount = 1
	}
	if c.ExtractMediaInfoAttemptCount > 10 {
		c.ExtractMediaInfoAttemptCount = 10
	}
	if c.MaxConcurrentCount < 1 {
		c.MaxConcurrentCount = 1
	}
	if c.MaxConcurrentCount > 20 {
		c.MaxConcurrentCount = 20
	}
	return c
}

func unmarshalConfig(raw string, dataDir string) Config {
	def := DefaultConfig(dataDir)
	if strings.TrimSpace(raw) == "" {
		return def
	}
	// Preserve explicit empty MediaInfoJsonRootFolder ("beside media file") vs omitted key.
	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &rawMap); err != nil {
		return def
	}
	cfg := def
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return def
	}
	if _, hasRoot := rawMap["mediainfo_json_root_folder"]; hasRoot {
		cfg.MediaInfoJsonRootFolder = strings.TrimSpace(cfg.MediaInfoJsonRootFolder)
	}
	if _, hasEnabled := rawMap["enabled"]; !hasEnabled {
		// Legacy row: the plugin switch did not exist yet. Keep a configuration the
		// operator was actively using switched on instead of silently disabling
		// MediaInfoKeeper for them after the upgrade.
		cfg.Enabled = legacyConfigActive(rawMap)
	}
	return cfg.Normalize()
}
