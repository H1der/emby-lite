package metatube

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
)

func newMetatubeTestDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "metatube.db")
	cfg.Storage.DataDir = t.TempDir()
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestStoreEncryptsSecretsAndMasksPublicConfig(t *testing.T) {
	db := newMetatubeTestDB(t)
	store := NewStore(db)

	pub, err := store.SavePublicConfig(PublicConfig{
		Enabled:                       true,
		ServerURL:                     "http://localhost:8080/",
		Token:                         "token-secret",
		Timeout:                       30,
		PrimaryImageRatio:             -1,
		DefaultImageQuality:           90,
		EnableFallback:                true,
		EnableTemplate:                true,
		DefaultTitleTemplate:          "{number} {title}",
		DefaultTaglineTemplate:        "{series}",
		TranslationMode:               TranslationModeBoth,
		TranslationEngine:             TranslationEngineBaidu,
		BaiduKey:                      "baidu-secret",
		GoogleAPIKey:                  "google-secret",
		DeepLAPIKey:                   "deepl-secret",
		OpenAIAPIKey:                  "openai-secret",
		EnableOrganizeMetadata:        true,
		OrganizeMetadataIntervalHours: 12,
	})
	if err != nil {
		t.Fatalf("SavePublicConfig: %v", err)
	}
	if !pub.Enabled || pub.ServerURL != "http://localhost:8080" {
		t.Fatalf("unexpected public config: %+v", pub)
	}
	if pub.Token != MaskedSecret || !pub.HasToken || pub.BaiduKey != MaskedSecret || pub.GoogleAPIKey != MaskedSecret ||
		pub.DeepLAPIKey != MaskedSecret || pub.OpenAIAPIKey != MaskedSecret {
		t.Fatalf("secrets not masked: %+v", pub)
	}

	raw := db.GetSetting(SettingConfigKey, "")
	if raw == "" {
		t.Fatalf("config setting was not persisted")
	}
	for _, secret := range []string{"token-secret", "baidu-secret", "google-secret", "deepl-secret", "openai-secret"} {
		if strings.Contains(raw, secret) {
			t.Fatalf("persisted config leaked plaintext secret %q: %s", secret, raw)
		}
	}
	if !strings.Contains(raw, secretCipherPrefix) {
		t.Fatalf("persisted config missing encryption prefix: %s", raw)
	}

	cfg := store.GetConfig()
	if cfg.Token != "token-secret" || cfg.BaiduKey != "baidu-secret" || cfg.GoogleAPIKey != "google-secret" ||
		cfg.DeepLAPIKey != "deepl-secret" || cfg.OpenAIAPIKey != "openai-secret" {
		t.Fatalf("decrypted secrets mismatch: %+v", cfg)
	}
	if cfg.OrganizeMetadataIntervalHours != 12 || cfg.TranslationMode != TranslationModeBoth {
		t.Fatalf("unexpected decrypted config: %+v", cfg)
	}

	// Submitting masked/empty placeholders must preserve stored secrets.
	pub2, err := store.SavePublicConfig(PublicConfig{
		Enabled:             true,
		ServerURL:           "http://localhost:8080",
		Token:               MaskedSecret,
		BaiduKey:            "",
		GoogleAPIKey:        "***",
		DeepLAPIKey:         "deepl-new",
		OpenAIAPIKey:        "openai-new",
		ClearOpenAIAPIKey:   true,
		Timeout:             45,
		PrimaryImageRatio:   -1,
		DefaultImageQuality: 85,
		EnableFallback:      true,
		TranslationMode:     TranslationModeTitle,
		TranslationEngine:   TranslationEngineGoogleFree,
	})
	if err != nil {
		t.Fatalf("second SavePublicConfig: %v", err)
	}
	cfg2 := store.GetConfig()
	if cfg2.Token != "token-secret" {
		t.Fatalf("masked token should preserve existing, got %q", cfg2.Token)
	}
	if cfg2.BaiduKey != "baidu-secret" {
		t.Fatalf("empty baidu key should preserve existing, got %q", cfg2.BaiduKey)
	}
	if cfg2.GoogleAPIKey != "google-secret" {
		t.Fatalf("masked google key should preserve existing, got %q", cfg2.GoogleAPIKey)
	}
	if cfg2.DeepLAPIKey != "deepl-new" {
		t.Fatalf("new deepl key not applied, got %q", cfg2.DeepLAPIKey)
	}
	if cfg2.OpenAIAPIKey != "" {
		t.Fatalf("clear flag should remove openai key, got %q", cfg2.OpenAIAPIKey)
	}
	if pub2.HasOpenAIAPIKey || !pub2.HasDeepLAPIKey || pub2.ServerURL != "http://localhost:8080" || pub2.Timeout != 45 {
		t.Fatalf("unexpected second public config: %+v", pub2)
	}

	// A fresh store instance reads the same persisted configuration.
	reloaded := NewStore(db).GetPublicConfig()
	if !reloaded.Enabled || !reloaded.HasToken || reloaded.HasOpenAIAPIKey || reloaded.Timeout != 45 {
		t.Fatalf("reloaded public config mismatch: %+v", reloaded)
	}
}

func TestStoreSaveConfigValidationAndLegacyPlaintext(t *testing.T) {
	db := newMetatubeTestDB(t)
	store := NewStore(db)

	bad := DefaultConfig()
	bad.ServerURL = "ftp://invalid"
	if _, err := store.SaveConfig(bad); err == nil {
		t.Fatalf("expected validation error for invalid server url")
	}
	if got := db.GetSetting(SettingConfigKey, ""); got != "" {
		t.Fatalf("invalid config should not be persisted, got %q", got)
	}

	// Hand-edited/legacy plaintext values should still decode.
	legacy := DefaultConfig()
	legacy.Enabled = true
	legacy.ServerURL = "http://legacy:8080"
	legacy.Token = "legacy-plain-token"
	data, err := json.Marshal(legacy)
	if err != nil {
		t.Fatalf("marshal legacy config: %v", err)
	}
	if err := db.SetSetting(SettingConfigKey, string(data), true); err != nil {
		t.Fatalf("seed legacy setting: %v", err)
	}
	cfg := NewStore(db).GetConfig()
	if cfg.Token != "legacy-plain-token" || !cfg.Enabled {
		t.Fatalf("legacy plaintext config not decoded: %+v", cfg)
	}

	saved, err := store.SaveConfig(cfg)
	if err != nil {
		t.Fatalf("SaveConfig valid: %v", err)
	}
	if saved.Token != "legacy-plain-token" {
		t.Fatalf("saved token mismatch: %q", saved.Token)
	}
	raw := db.GetSetting(SettingConfigKey, "")
	if strings.Contains(raw, "legacy-plain-token") {
		t.Fatalf("token should be encrypted after SaveConfig: %s", raw)
	}
}

func TestStoreCrossOriginTokenAndAtomicEnabledPatch(t *testing.T) {
	db := newMetatubeTestDB(t)
	store := NewStore(db)

	base := PublicConfig{
		Enabled:   false,
		ServerURL: "http://localhost:8080",
		Token:     "token-secret",
		Timeout:   10,
	}
	if _, err := store.SavePublicConfig(base); err != nil {
		t.Fatalf("initial save: %v", err)
	}

	enabled := true
	patch := base
	patch.Enabled = false
	patch.Token = MaskedSecret
	saved, err := store.SavePublicConfig(patch, &enabled)
	if err != nil {
		t.Fatalf("atomic enabled save: %v", err)
	}
	if !saved.Enabled || !store.GetConfig().Enabled {
		t.Fatalf("enabled patch was not applied atomically: %+v", saved)
	}

	// A supplied nil patch preserves the stored switch.
	saved, err = store.SavePublicConfig(patch, nil)
	if err != nil {
		t.Fatalf("nil enabled patch save: %v", err)
	}
	if !saved.Enabled {
		t.Fatalf("nil patch should preserve enabled=true: %+v", saved)
	}

	// Cross-origin server URL change must not reuse the old token.
	cross := base
	cross.ServerURL = "http://localhost:9090"
	cross.Token = MaskedSecret
	if _, err := store.SavePublicConfig(cross, &enabled); err == nil || !strings.Contains(err.Error(), "不同源") {
		t.Fatalf("expected cross-origin token error, got %v", err)
	}
	cfg := store.GetConfig()
	if cfg.ServerURL != "http://localhost:8080" || cfg.Token != "token-secret" {
		t.Fatalf("cross-origin rejection changed stored config: %+v", cfg)
	}

	// ClearToken is explicit and allowed across origins.
	cleared := base
	cleared.ServerURL = "http://localhost:9090"
	cleared.Token = MaskedSecret
	cleared.ClearToken = true
	saved, err = store.SavePublicConfig(cleared, &enabled)
	if err != nil {
		t.Fatalf("cross-origin clear token save: %v", err)
	}
	if saved.HasToken || saved.ServerURL != "http://localhost:9090" {
		t.Fatalf("clear token save mismatch: %+v", saved)
	}
}

func TestStoreCorruptCiphertextIsPreserved(t *testing.T) {
	db := newMetatubeTestDB(t)
	store := NewStore(db)
	if _, err := store.SavePublicConfig(PublicConfig{
		ServerURL: "http://localhost:8080",
		Token:     "token-secret",
		Timeout:   10,
	}); err != nil {
		t.Fatalf("initial save: %v", err)
	}

	var stored map[string]any
	if err := json.Unmarshal([]byte(db.GetSetting(SettingConfigKey, "")), &stored); err != nil {
		t.Fatalf("decode stored config: %v", err)
	}
	stored["token"] = secretCipherPrefix + "corrupted-ciphertext"
	tampered, err := json.Marshal(stored)
	if err != nil {
		t.Fatalf("marshal tampered config: %v", err)
	}
	if err := db.SetSetting(SettingConfigKey, string(tampered), true); err != nil {
		t.Fatalf("seed tampered config: %v", err)
	}

	if _, err := store.SavePublicConfig(PublicConfig{
		ServerURL: "http://localhost:8080",
		Token:     MaskedSecret,
		Timeout:   10,
	}); err == nil {
		t.Fatalf("expected decrypt error when saving with corrupted ciphertext")
	}
	if got := db.GetSetting(SettingConfigKey, ""); got != string(tampered) {
		t.Fatalf("corrupted ciphertext should be preserved, got %s", got)
	}
	cfg := store.GetConfig()
	if cfg.Token != "" {
		t.Fatalf("GetConfig should fail closed to defaults, got token %q", cfg.Token)
	}
}

func TestStoreRetainedSecretsBoundToTheirTargetOrigins(t *testing.T) {
	newBase := func() PublicConfig {
		return PublicConfig{
			Enabled:      true,
			ServerURL:    "https://metatube.example",
			Token:        "server-token",
			Timeout:      10,
			BaiduAppID:   "baidu-app",
			BaiduKey:     "baidu-secret",
			GoogleAPIKey: "google-secret",
			DeepLAPIKey:  "deepl-secret",
			OpenAIAPIKey: "openai-secret",
		}
	}
	maskAll := func(in PublicConfig) PublicConfig {
		in.Token = MaskedSecret
		in.BaiduKey = MaskedSecret
		in.GoogleAPIKey = MaskedSecret
		in.DeepLAPIKey = MaskedSecret
		in.OpenAIAPIKey = MaskedSecret
		return in
	}
	fresh := func(t *testing.T) (*Store, PublicConfig) {
		t.Helper()
		db := newMetatubeTestDB(t)
		store := NewStore(db)
		base := newBase()
		if _, err := store.SavePublicConfig(base); err != nil {
			t.Fatalf("initial save: %v", err)
		}
		return store, base
	}
	assertRejected := func(t *testing.T, store *Store, patch PublicConfig, want string) {
		t.Helper()
		before := store.GetConfig()
		if _, err := store.SavePublicConfig(patch); err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("expected error containing %q, got %v", want, err)
		}
		after := store.GetConfig()
		if after.ServerURL != before.ServerURL || after.Token != before.Token ||
			after.BaiduKey != before.BaiduKey || after.BaiduURL != before.BaiduURL ||
			after.GoogleAPIKey != before.GoogleAPIKey || after.GoogleURL != before.GoogleURL ||
			after.DeepLAPIKey != before.DeepLAPIKey || after.DeepLURL != before.DeepLURL ||
			after.OpenAIAPIKey != before.OpenAIAPIKey || after.OpenAIURL != before.OpenAIURL {
			t.Fatalf("rejected save mutated config: before=%+v after=%+v", before, after)
		}
	}

	t.Run("Token bound to ServerURL", func(t *testing.T) {
		store, base := fresh(t)
		patch := maskAll(base)
		patch.ServerURL = "https://other.example"
		patch.ClearBaiduKey = true
		patch.ClearGoogleAPIKey = true
		patch.ClearDeepLAPIKey = true
		patch.ClearOpenAIAPIKey = true
		assertRejected(t, store, patch, "MetaTube Server URL 已变更")
	})

	t.Run("BaiduKey bound to ServerURL", func(t *testing.T) {
		store, base := fresh(t)
		patch := maskAll(base)
		patch.ServerURL = "https://other.example"
		patch.ClearToken = true
		patch.ClearGoogleAPIKey = true
		patch.ClearDeepLAPIKey = true
		patch.ClearOpenAIAPIKey = true
		assertRejected(t, store, patch, "百度翻译")
	})

	t.Run("BaiduKey bound to BaiduURL", func(t *testing.T) {
		store, base := fresh(t)
		patch := maskAll(base)
		patch.BaiduURL = "https://fanyi.example/api/trans/vip/translate"
		assertRejected(t, store, patch, "百度翻译")

		patch.BaiduKey = "new-baidu-secret"
		if _, err := store.SavePublicConfig(patch); err != nil {
			t.Fatalf("explicit replacement key should be accepted: %v", err)
		}
		cfg := store.GetConfig()
		if cfg.BaiduKey != "new-baidu-secret" || !strings.Contains(cfg.BaiduURL, "fanyi.example") {
			t.Fatalf("replacement baidu config mismatch: key=%q url=%q", cfg.BaiduKey, cfg.BaiduURL)
		}

		sameOrigin := patch
		sameOrigin.BaiduKey = MaskedSecret
		sameOrigin.BaiduURL = "https://fanyi.example/api2"
		if _, err := store.SavePublicConfig(sameOrigin); err != nil {
			t.Fatalf("same-origin BaiduURL change should retain key: %v", err)
		}
		if cfg = store.GetConfig(); cfg.BaiduKey != "new-baidu-secret" {
			t.Fatalf("same-origin change dropped baidu key: %q", cfg.BaiduKey)
		}

		back := sameOrigin
		back.BaiduURL = ""
		back.BaiduKey = MaskedSecret
		assertRejected(t, store, back, "百度翻译")

		clear := sameOrigin
		clear.BaiduURL = ""
		clear.BaiduKey = MaskedSecret
		clear.ClearBaiduKey = true
		saved, err := store.SavePublicConfig(clear)
		if err != nil {
			t.Fatalf("clear baidu key across origin: %v", err)
		}
		if saved.HasBaiduKey || store.GetConfig().BaiduKey != "" {
			t.Fatalf("clear baidu key did not remove secret: %+v", saved)
		}
	})

	t.Run("GoogleAPIKey bound to GoogleURL", func(t *testing.T) {
		store, base := fresh(t)
		patch := maskAll(base)
		patch.GoogleURL = "https://google.example/v2"
		assertRejected(t, store, patch, "Google 翻译")
		patch.GoogleAPIKey = "new-google-secret"
		if _, err := store.SavePublicConfig(patch); err != nil {
			t.Fatalf("explicit Google key replacement: %v", err)
		}
		cfg := store.GetConfig()
		if cfg.GoogleAPIKey != "new-google-secret" || !strings.Contains(cfg.GoogleURL, "google.example") {
			t.Fatalf("replacement google config mismatch: %+v", cfg)
		}
		clear := patch
		clear.GoogleAPIKey = MaskedSecret
		clear.GoogleURL = ""
		clear.ClearGoogleAPIKey = true
		saved, err := store.SavePublicConfig(clear)
		if err != nil || saved.HasGoogleAPIKey || store.GetConfig().GoogleAPIKey != "" {
			t.Fatalf("clear google key: saved=%+v err=%v", saved, err)
		}
	})

	t.Run("DeepLAPIKey bound to DeepLURL", func(t *testing.T) {
		store, base := fresh(t)
		patch := maskAll(base)
		patch.DeepLURL = "https://deepl.example/v2/translate"
		assertRejected(t, store, patch, "DeepL URL")
		patch.DeepLAPIKey = "new-deepl-secret"
		if _, err := store.SavePublicConfig(patch); err != nil {
			t.Fatalf("explicit DeepL key replacement: %v", err)
		}
		cfg := store.GetConfig()
		if cfg.DeepLAPIKey != "new-deepl-secret" || !strings.Contains(cfg.DeepLURL, "deepl.example") {
			t.Fatalf("replacement deepl config mismatch: %+v", cfg)
		}
		clear := patch
		clear.DeepLAPIKey = MaskedSecret
		clear.DeepLURL = ""
		clear.ClearDeepLAPIKey = true
		saved, err := store.SavePublicConfig(clear)
		if err != nil || saved.HasDeepLAPIKey || store.GetConfig().DeepLAPIKey != "" {
			t.Fatalf("clear deepl key: saved=%+v err=%v", saved, err)
		}
	})

	t.Run("OpenAIAPIKey bound to OpenAIURL", func(t *testing.T) {
		store, base := fresh(t)
		patch := maskAll(base)
		patch.OpenAIURL = "https://openai.example/v1"
		assertRejected(t, store, patch, "OpenAI URL")
		patch.OpenAIAPIKey = "new-openai-secret"
		if _, err := store.SavePublicConfig(patch); err != nil {
			t.Fatalf("explicit OpenAI key replacement: %v", err)
		}
		cfg := store.GetConfig()
		if cfg.OpenAIAPIKey != "new-openai-secret" || !strings.Contains(cfg.OpenAIURL, "openai.example") {
			t.Fatalf("replacement openai config mismatch: %+v", cfg)
		}
		clear := patch
		clear.OpenAIAPIKey = MaskedSecret
		clear.OpenAIURL = ""
		clear.ClearOpenAIAPIKey = true
		saved, err := store.SavePublicConfig(clear)
		if err != nil || saved.HasOpenAIAPIKey || store.GetConfig().OpenAIAPIKey != "" {
			t.Fatalf("clear openai key: saved=%+v err=%v", saved, err)
		}
	})
}
