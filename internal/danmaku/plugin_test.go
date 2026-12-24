package danmaku

import (
	"encoding/json"
	"sync"
	"testing"

	"emby-lite/internal/plugin"
)

func TestPluginMetaDeclaresSingleSourceOfTruth(t *testing.T) {
	svc := NewService(openTestDB(t), nil, t.TempDir())
	p := NewPlugin(svc)
	meta := p.Meta()
	if meta.ID != PluginID || PluginID != "danmaku" {
		t.Fatalf("unexpected plugin id: %q", meta.ID)
	}
	if meta.Name != "Web 弹幕" || !meta.BuiltIn {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.ConfigSettingKey != SettingConfigKey {
		t.Fatalf("plugin must declare its own config key as single source of truth, got %q", meta.ConfigSettingKey)
	}
	// A declared config key means the plugin manages its own switch.
	var _ plugin.Plugin = p
}

func TestPluginNilServiceIsUnavailable(t *testing.T) {
	p := NewPlugin(nil)
	if p.Enabled() {
		t.Fatal("nil service must report disabled")
	}
	if err := p.SetEnabled(true); err != plugin.ErrUnavailable {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}
}

func TestPluginSetEnabledSyncsDanmakuConfig(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, nil, t.TempDir())
	if _, err := svc.SavePublicConfig(PublicConfig{
		Enabled:       true,
		APIURL:        "https://api.dandanplay.net",
		AppID:         "app-id",
		AppSecret:     "app-secret-value",
		ChConvert:     1,
		CacheTTLHours: 12,
		MaxComments:   1234,
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	p := NewPlugin(svc)
	if !p.Enabled() {
		t.Fatal("plugin should start enabled")
	}

	if err := p.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if p.Enabled() || svc.GetConfig().Enabled {
		t.Fatal("disable must flip the danmaku.config enabled field")
	}
	cfg := svc.GetConfig()
	if cfg.APIURL != "https://api.dandanplay.net" || cfg.AppID != "app-id" || cfg.CacheTTLHours != 12 || cfg.MaxComments != 1234 {
		t.Fatalf("disabling must preserve every other config field, got %+v", cfg)
	}
	if cfg.AppSecret != "app-secret-value" {
		t.Fatalf("disabling must preserve the app secret, got %q", cfg.AppSecret)
	}

	// The persisted row must stay encrypted and carry the same key.
	raw := db.GetSetting(SettingConfigKey, "")
	if raw == "" {
		t.Fatal("expected a persisted danmaku.config row")
	}
	var stored Config
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("persisted row should be plain JSON at rest (encrypted at the setting layer): %v", err)
	}
	if stored.Enabled {
		t.Fatal("persisted enabled should be false")
	}

	// A fresh service over the same DB observes the disabled state after reload.
	fresh := NewService(db, nil, t.TempDir())
	if fresh.GetConfig().Enabled {
		t.Fatal("reloaded service should observe the disabled state")
	}

	if err := p.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if !p.Enabled() || !svc.GetConfig().IsActive() {
		t.Fatal("re-enable should restore IsActive()")
	}
}

func TestPluginSetEnabledIsIdempotent(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, nil, t.TempDir())
	p := NewPlugin(svc)
	if svc.GetConfig().Enabled {
		t.Fatal("default danmaku config should start disabled")
	}
	if err := p.SetEnabled(false); err != nil {
		t.Fatalf("no-op disable: %v", err)
	}
	if db.GetSetting(SettingConfigKey, "") != "" {
		t.Fatal("a no-op switch flip must not write the settings row")
	}
}

// TestConcurrentSaveAndToggleKeepsConfigConsistent runs saves and enable/disable
// flips in parallel; the final in-memory snapshot must agree with the persisted
// row (secret, enabled state and options all survive).
func TestConcurrentSaveAndToggleKeepsConfigConsistent(t *testing.T) {
	db := openTestDB(t)
	svc := NewService(db, nil, t.TempDir())

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if _, err := svc.SavePublicConfig(PublicConfig{
				Enabled:       n%2 == 0,
				APIURL:        "https://api.dandanplay.net",
				AppID:         "app-id",
				AppSecret:     "app-secret",
				ChConvert:     n % 3,
				CacheTTLHours: 12,
				MaxComments:   100 + n,
			}); err != nil {
				errCh <- err
			}
		}(i)
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if err := svc.SetEnabled(n%2 == 0); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent save/toggle failed: %v", err)
	}

	live := svc.GetConfig()
	fresh := NewService(db, nil, t.TempDir()).GetConfig()
	if live.Enabled != fresh.Enabled {
		t.Fatalf("in-memory enabled (%v) must match persisted (%v)", live.Enabled, fresh.Enabled)
	}
	if live.AppSecret != "app-secret" || fresh.AppSecret != "app-secret" {
		t.Fatalf("secret must survive concurrent writes: live=%q persisted=%q", live.AppSecret, fresh.AppSecret)
	}
	if live.MaxComments < 100 || live.MaxComments > 108 {
		t.Fatalf("max comments out of written range: %d", live.MaxComments)
	}
	if live.CacheTTLHours != 12 || live.APIURL != "https://api.dandanplay.net" {
		t.Fatalf("options must survive: %+v", live)
	}
}
