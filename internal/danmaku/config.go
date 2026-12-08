package danmaku

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"strings"
)

const SettingConfigKey = "danmaku.config"

// Config holds persisted external danmaku API settings (DandanPlay v2 / self-hosted danmu_api).
type Config struct {
	Enabled       bool   `json:"enabled"`
	APIURL        string `json:"api_url"`
	AppID         string `json:"app_id"`
	AppSecret     string `json:"app_secret,omitempty"`
	UseProxy      bool   `json:"use_proxy"`
	ChConvert     int    `json:"ch_convert"`      // 0: none, 1: simplified, 2: traditional
	CacheTTLHours int    `json:"cache_ttl_hours"` // default 24
	MaxComments   int    `json:"max_comments"`    // default 8000, 0 = unlimited
}

// PublicConfig is the sanitized representation returned to and accepted from the admin UI.
type PublicConfig struct {
	Enabled        bool   `json:"enabled"`
	APIURL         string `json:"api_url"`
	AppID          string `json:"app_id"`
	AppSecret      string `json:"app_secret,omitempty"`
	HasAppSecret   bool   `json:"has_app_secret"`
	ClearAppSecret bool   `json:"clear_app_secret,omitempty"`
	UseProxy       bool   `json:"use_proxy"`
	ChConvert      int    `json:"ch_convert"`
	CacheTTLHours  int    `json:"cache_ttl_hours"`
	MaxComments    int    `json:"max_comments"`
}

func DefaultConfig() Config {
	envURL := strings.TrimSpace(os.Getenv("DANMU_API_URL"))
	return Config{
		Enabled:       envURL != "",
		APIURL:        strings.TrimRight(envURL, "/"),
		AppID:         strings.TrimSpace(os.Getenv("DANMU_APP_ID")),
		AppSecret:     strings.TrimSpace(os.Getenv("DANMU_APP_SECRET")),
		UseProxy:      false,
		ChConvert:     1,
		CacheTTLHours: 24,
		MaxComments:   8000,
	}
}

func (c Config) Normalize() (Config, error) {
	c.APIURL = strings.TrimRight(strings.TrimSpace(c.APIURL), "/")
	c.AppID = strings.TrimSpace(c.AppID)
	c.AppSecret = strings.TrimSpace(c.AppSecret)
	if c.APIURL != "" {
		u, err := url.Parse(c.APIURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			return c, fmt.Errorf("invalid danmaku api_url: must be a valid http(s) URL")
		}
	}
	if c.ChConvert < 0 || c.ChConvert > 2 {
		c.ChConvert = 1
	}
	if c.CacheTTLHours < 1 {
		c.CacheTTLHours = 24
	}
	if c.CacheTTLHours > 24*30 {
		c.CacheTTLHours = 24 * 30
	}
	if c.MaxComments < 0 {
		c.MaxComments = 0
	}
	if c.MaxComments > 100000 {
		c.MaxComments = 100000
	}
	return c, nil
}

func (c Config) IsActive() bool {
	return c.Enabled && strings.TrimSpace(c.APIURL) != ""
}

func (c Config) ToPublic() PublicConfig {
	return PublicConfig{
		Enabled:       c.Enabled,
		APIURL:        c.APIURL,
		AppID:         c.AppID,
		HasAppSecret:  c.AppSecret != "",
		UseProxy:      c.UseProxy,
		ChConvert:     c.ChConvert,
		CacheTTLHours: c.CacheTTLHours,
		MaxComments:   c.MaxComments,
	}
}

func unmarshalConfig(raw string) (Config, bool) {
	if strings.TrimSpace(raw) == "" {
		return DefaultConfig(), false
	}
	cfg := DefaultConfig()
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		return DefaultConfig(), false
	}
	norm, err := cfg.Normalize()
	if err != nil {
		return DefaultConfig(), false
	}
	return norm, true
}
