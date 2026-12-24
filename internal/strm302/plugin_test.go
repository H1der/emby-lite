package strm302

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"emby-lite/internal/cache"
	"emby-lite/internal/plugin"
)

func newPluginTestManager(t *testing.T) (*Manager, *cache.MemoryStore) {
	t.Helper()
	mem := cache.NewMemoryStore(64)
	t.Cleanup(func() { _ = mem.Close() })
	return NewManager(openTestDB(t), mem), mem
}

func TestPluginMetaDeclaresSingleSourceOfTruth(t *testing.T) {
	mgr, _ := newPluginTestManager(t)
	p := NewPlugin(mgr)
	meta := p.Meta()
	if meta.ID != PluginID || PluginID != "strm302" {
		t.Fatalf("unexpected plugin id: %q", meta.ID)
	}
	if meta.Name != "STRM 302 直链" || !meta.BuiltIn {
		t.Fatalf("unexpected meta: %+v", meta)
	}
	if meta.ConfigSettingKey != settingConfigKey {
		t.Fatalf("plugin must share strm302.config as the single source of truth, got %q", meta.ConfigSettingKey)
	}
}

func TestPluginNilManagerIsUnavailable(t *testing.T) {
	p := NewPlugin(nil)
	if p.Enabled() {
		t.Fatal("nil manager must report disabled")
	}
	if err := p.SetEnabled(true); err != plugin.ErrUnavailable {
		t.Fatalf("expected ErrUnavailable, got %v", err)
	}
}

func TestPluginSetEnabledKeepsRulesAndEncryptedSecrets(t *testing.T) {
	mgr, mem := newPluginTestManager(t)
	ctx := context.Background()

	saved, err := mgr.SavePublicConfig(ctx, PublicConfig{
		Enabled:          true,
		ReadDiskOnPlay:   true,
		ProbeConcurrency: 3,
		Rules: []PublicRule{{
			Name:            "openlist",
			Enabled:         true,
			MatchType:       MatchPrefix,
			MatchPattern:    "http://openlist:5244/d/",
			Mode:            ModeOpenListAPI,
			OpenListBaseURL: "http://openlist:5244",
			OpenListToken:   "token-abc-123",
		}},
	})
	if err != nil {
		t.Fatalf("seed config: %v", err)
	}
	if len(saved.Rules) != 1 {
		t.Fatalf("expected one rule, got %d", len(saved.Rules))
	}

	p := NewPlugin(mgr)
	if !p.Enabled() {
		t.Fatal("plugin should start enabled")
	}

	if err := p.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if p.Enabled() {
		t.Fatal("disable must flip strm302.config enabled")
	}
	pub := mgr.GetPublicConfig()
	if pub.Enabled || !pub.ReadDiskOnPlay || pub.ProbeConcurrency != 3 {
		t.Fatalf("disabling must preserve other settings, got %+v", pub)
	}
	if len(pub.Rules) != 1 || pub.Rules[0].Name != "openlist" || !pub.Rules[0].HasOpenListToken {
		t.Fatalf("disabling must preserve rules and their encrypted secrets, got %+v", pub.Rules)
	}

	// The encrypted row survives: the stored JSON still carries ciphertext, not plaintext.
	raw := mgr.db.GetSetting(settingConfigKey, "")
	if raw == "" {
		t.Fatal("expected a persisted strm302.config row")
	}
	var stored Config
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("decode stored config: %v", err)
	}
	if stored.Enabled {
		t.Fatal("stored config should be disabled")
	}
	if len(stored.Rules) != 1 || stored.Rules[0].OpenListTokenEnc == "" {
		t.Fatalf("stored rule must keep its encrypted token, got %+v", stored.Rules)
	}
	if stored.Rules[0].OpenListTokenEnc == "token-abc-123" {
		t.Fatal("secret must remain encrypted at rest")
	}

	// Disabled plugin must not intercept playback traffic at all.
	req, _ := http.NewRequest(http.MethodGet, "/Videos/1/stream.mkv", nil)
	if mgr.ShouldInterceptRequest(req, "http://openlist:5244/d/115/movie.mkv") {
		t.Fatal("disabled plugin must not intercept")
	}

	if err := p.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}
	if !p.Enabled() || !mgr.ShouldInterceptRequest(req, "http://openlist:5244/d/115/movie.mkv") {
		t.Fatal("re-enable should restore interception")
	}
	_ = mem
}

func TestPluginSetEnabledClearsResolutionCache(t *testing.T) {
	mgr, mem := newPluginTestManager(t)
	ctx := context.Background()
	if _, err := mgr.SavePublicConfig(ctx, PublicConfig{
		Enabled: true,
		Rules: []PublicRule{{
			Name:         "rewrite",
			Enabled:      true,
			MatchType:    MatchPrefix,
			MatchPattern: "http://cdn.local/",
			Mode:         ModeRewriteOnly,
			RewriteFrom:  "http://cdn.local/",
			RewriteTo:    "https://cdn.example.com/",
		}},
	}); err != nil {
		t.Fatalf("seed config: %v", err)
	}

	req, _ := http.NewRequest(http.MethodGet, "/Videos/1/stream.mkv", nil)
	if _, err := mgr.Resolve(ctx, req, "http://cdn.local/a/b.mkv"); err != nil {
		t.Fatalf("resolve before disable: %v", err)
	}
	if _, ok := mem.Get(ctx, cacheKeyPrefix+"sentinel"); ok {
		t.Fatal("sentinel should not exist yet")
	}
	if err := mem.Set(ctx, cacheKeyPrefix+"sentinel", []byte("1"), time.Minute); err != nil {
		t.Fatalf("seed cached entry: %v", err)
	}

	p := NewPlugin(mgr)
	if err := p.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if _, ok := mem.Get(ctx, cacheKeyPrefix+"sentinel"); ok {
		t.Fatal("disabling must drop cached STRM 302 resolutions")
	}
}

// TestConfigCommitsBumpRevisionAndPreserveCiphertext pins the publish ordering
// contract: every committed configuration gets a new revision (so stale cache and
// singleflight entries become unreachable) and the plaintext secret never reaches
// the persisted row.
func TestConfigCommitsBumpRevisionAndPreserveCiphertext(t *testing.T) {
	mgr, mem := newPluginTestManager(t)
	ctx := context.Background()

	mgr.mu.RLock()
	startRev := mgr.revision
	mgr.mu.RUnlock()

	plaintext := "openlist-token-plaintext"
	if _, err := mgr.SavePublicConfig(ctx, PublicConfig{
		Enabled: true,
		Rules: []PublicRule{{
			Name:            "openlist",
			Enabled:         true,
			MatchType:       MatchPrefix,
			MatchPattern:    "http://openlist:5244/d/",
			Mode:            ModeOpenListAPI,
			OpenListBaseURL: "http://openlist:5244",
			OpenListToken:   plaintext,
		}},
	}); err != nil {
		t.Fatalf("save config: %v", err)
	}
	mgr.mu.RLock()
	afterSave := mgr.revision
	mgr.mu.RUnlock()
	if afterSave != startRev+1 {
		t.Fatalf("save must bump the revision exactly once: %d -> %d", startRev, afterSave)
	}

	raw := mgr.db.GetSetting(settingConfigKey, "")
	if strings.Contains(raw, plaintext) {
		t.Fatalf("persisted row must not contain the plaintext secret: %s", raw)
	}
	var stored Config
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("decode stored config: %v", err)
	}
	if len(stored.Rules) != 1 || stored.Rules[0].OpenListTokenEnc == "" {
		t.Fatalf("stored rule must carry ciphertext, got %+v", stored.Rules)
	}

	// The public read decrypts it back for the admin UI.
	pub := mgr.GetPublicConfig()
	if len(pub.Rules) != 1 || !pub.Rules[0].HasOpenListToken {
		t.Fatalf("public config should report an available token, got %+v", pub.Rules)
	}

	// A toggle is a commit too: it bumps the revision and drops old cache entries.
	if err := NewPlugin(mgr).SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	mgr.mu.RLock()
	afterToggle := mgr.revision
	mgr.mu.RUnlock()
	if afterToggle != afterSave+1 {
		t.Fatalf("toggle must bump the revision exactly once: %d -> %d", afterSave, afterToggle)
	}
	if err := mem.Set(ctx, mgr.cacheKey(afterSave, "rule", "http://openlist:5244/d/x.mkv", "", false), []byte("stale"), time.Minute); err != nil {
		t.Fatalf("seed stale entry: %v", err)
	}
	mgr.mu.RLock()
	cur := mgr.revision
	mgr.mu.RUnlock()
	if cur == afterSave {
		t.Fatal("cache keys must be revision-scoped so older entries can never match")
	}
	if _, ok := mem.Get(ctx, mgr.cacheKey(cur, "rule", "http://openlist:5244/d/x.mkv", "", false)); ok {
		t.Fatal("a fresh revision must not resolve to an older revision's cache entry")
	}
}

// TestConcurrentSaveAndToggleKeepsConfigConsistent runs saves and enable/disable
// flips in parallel; the surviving snapshot must always be internally consistent
// (rules, limits and the master switch agree with the persisted row).
func TestConcurrentSaveAndToggleKeepsConfigConsistent(t *testing.T) {
	mgr, _ := newPluginTestManager(t)
	ctx := context.Background()

	var wg sync.WaitGroup
	errCh := make(chan error, 64)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if _, err := mgr.SavePublicConfig(ctx, PublicConfig{
				Enabled:          true,
				ProbeConcurrency: 2 + n%3,
				Rules: []PublicRule{{
					Name:         "rewrite",
					Enabled:      true,
					MatchType:    MatchPrefix,
					MatchPattern: "http://cdn.local/",
					Mode:         ModeRewriteOnly,
					RewriteFrom:  "http://cdn.local/",
					RewriteTo:    "https://cdn.example.com/",
				}},
			}); err != nil {
				errCh <- err
			}
		}(i)
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			if err := NewPlugin(mgr).SetEnabled(n%2 == 0); err != nil {
				errCh <- err
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent save/toggle failed: %v", err)
	}

	pub := mgr.GetPublicConfig()
	if len(pub.Rules) != 1 || pub.Rules[0].RewriteTo != "https://cdn.example.com/" {
		t.Fatalf("concurrent writes must never drop the rule, got %+v", pub.Rules)
	}
	if pub.ProbeConcurrency < 2 || pub.ProbeConcurrency > 4 {
		t.Fatalf("concurrency must stay within the written range, got %d", pub.ProbeConcurrency)
	}

	raw := mgr.db.GetSetting(settingConfigKey, "")
	var stored Config
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatalf("decode stored config: %v", err)
	}
	if stored.Enabled != pub.Enabled {
		t.Fatalf("persisted state (%v) must match the published state (%v)", stored.Enabled, pub.Enabled)
	}
	if len(stored.Rules) != 1 {
		t.Fatalf("persisted row must keep the rule, got %+v", stored.Rules)
	}
}
