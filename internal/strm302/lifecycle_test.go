package strm302

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/cache"
	"emby-lite/internal/database"
)

func rewriteTestConfig(enabled bool) PublicConfig {
	return PublicConfig{
		Enabled: enabled,
		Rules: []PublicRule{{
			Name:            "rewrite",
			Enabled:         true,
			MatchType:       MatchPrefix,
			MatchPattern:    "http://cdn.local/",
			Mode:            ModeRewriteOnly,
			RewriteFrom:     "http://cdn.local/",
			RewriteTo:       "https://cdn.example.com/",
			CacheTTLSeconds: 60,
		}},
	}
}

// failingCache wraps a Store and can simulate a Redis outage during purges.
type failingCache struct {
	cache.Store
	fail atomic.Bool
}

func (f *failingCache) DeletePrefix(ctx context.Context, prefix string) error {
	if f.fail.Load() {
		return errors.New("redis unavailable")
	}
	return f.Store.DeletePrefix(ctx, prefix)
}

// TestBootNonceIsolatesCacheAcrossRestart pins the boot namespace: a restarted
// process reloads the same rules and restarts its revision sequence, but must
// never serve entries a previous process left in a shared cache.
func TestBootNonceIsolatesCacheAcrossRestart(t *testing.T) {
	db := openTestDB(t)
	mem := cache.NewMemoryStore(64)
	t.Cleanup(func() { _ = mem.Close() })
	ctx := context.Background()

	m1 := NewManager(db, mem)
	if _, err := m1.SavePublicConfig(ctx, rewriteTestConfig(true)); err != nil {
		t.Fatalf("save config: %v", err)
	}
	req := httptest.NewRequest(http.MethodGet, "/Videos/1/stream.mkv", nil)
	r1, err := m1.Resolve(ctx, req, "http://cdn.local/a.mkv")
	if err != nil {
		t.Fatalf("resolve in first boot: %v", err)
	}
	if r1.Cached {
		t.Fatal("first resolve in a fresh boot must not be a cache hit")
	}

	m2 := NewManager(db, mem)
	if m1.cacheNamespace() == m2.cacheNamespace() {
		t.Fatal("each process boot must own a distinct cache namespace")
	}
	r2, err := m2.Resolve(ctx, req, "http://cdn.local/a.mkv")
	if err != nil {
		t.Fatalf("resolve after restart: %v", err)
	}
	if r2.Cached {
		t.Fatal("a restarted process must not reuse entries cached by a previous boot")
	}
	r3, err := m2.Resolve(ctx, req, "http://cdn.local/a.mkv")
	if err != nil {
		t.Fatalf("second resolve after restart: %v", err)
	}
	if !r3.Cached {
		t.Fatal("same-boot repeat resolve should hit the cache")
	}
}

// TestCacheInvalidationFailureKeepsCommittedConfig verifies that a failed purge
// neither rolls back nor hides the committed configuration: the snapshot is
// published, the revision bumped, the warning surfaced, and the purge retried.
func TestCacheInvalidationFailureKeepsCommittedConfig(t *testing.T) {
	db := openTestDB(t)
	mem := cache.NewMemoryStore(64)
	t.Cleanup(func() { _ = mem.Close() })
	fc := &failingCache{Store: mem}
	mgr := NewManager(db, fc)
	ctx := context.Background()

	if err := mem.Set(ctx, mgr.cacheNamespace()+"stale", []byte("1"), time.Minute); err != nil {
		t.Fatalf("seed stale entry: %v", err)
	}
	beforeLib := db.GetLibraryRevision()

	fc.fail.Store(true)
	pub, err := mgr.SavePublicConfig(ctx, rewriteTestConfig(true))
	var cacheErr *CacheInvalidationError
	if !errors.As(err, &cacheErr) {
		t.Fatalf("expected CacheInvalidationError, got %v", err)
	}
	if !pub.Enabled || len(pub.Rules) != 1 {
		t.Fatalf("committed snapshot must accompany the warning, got %+v", pub)
	}
	live := mgr.GetPublicConfig()
	if !live.Enabled || len(live.Rules) != 1 || live.Rules[0].RewriteTo != "https://cdn.example.com/" {
		t.Fatalf("new config must already be published, got %+v", live)
	}
	if !mgr.CacheClearPending() {
		t.Fatal("a failed purge must leave the pending marker set")
	}
	if got := db.GetLibraryRevision(); got == beforeLib {
		t.Fatal("library revision must be bumped after the new snapshot is published")
	}
	if _, ok := mem.Get(ctx, mgr.cacheNamespace()+"stale"); !ok {
		t.Fatal("a failed purge must not report removing stale entries")
	}

	req := httptest.NewRequest(http.MethodGet, "/Videos/1/stream.mkv", nil)
	res, err := mgr.Resolve(ctx, req, "http://cdn.local/a.mkv")
	if err != nil || res.Action != ActionRedirect {
		t.Fatalf("new rules must be live despite the purge failure: res=%+v err=%v", res, err)
	}

	fc.fail.Store(false)
	if err := mgr.ClearCache(ctx); err != nil {
		t.Fatalf("retry clear: %v", err)
	}
	if mgr.CacheClearPending() {
		t.Fatal("a successful retry must clear the pending marker")
	}
	if _, ok := mem.Get(ctx, mgr.cacheNamespace()+"stale"); ok {
		t.Fatal("retry must remove the previously stale entry")
	}
}

// TestSecretCiphertextPreservedAcrossToggleAndReload pins that toggling never
// re-encrypts or drops stored secret ciphertext, and a reloaded manager still
// decrypts the same value.
func TestSecretCiphertextPreservedAcrossToggleAndReload(t *testing.T) {
	mgr, _ := newPluginTestManager(t)
	ctx := context.Background()
	plaintext := "openlist-token-preserve"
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
	stored := func() Config {
		var c Config
		if err := json.Unmarshal([]byte(mgr.db.GetSetting(settingConfigKey, "")), &c); err != nil {
			t.Fatalf("decode stored config: %v", err)
		}
		return c
	}
	before := stored()
	if len(before.Rules) != 1 || before.Rules[0].OpenListTokenEnc == "" {
		t.Fatalf("expected encrypted token, got %+v", before.Rules)
	}
	if strings.Contains(before.Rules[0].OpenListTokenEnc, plaintext) {
		t.Fatal("stored token must be ciphertext, not plaintext")
	}

	p := NewPlugin(mgr)
	if err := p.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := p.SetEnabled(true); err != nil {
		t.Fatalf("enable: %v", err)
	}
	after := stored()
	if len(after.Rules) != 1 || after.Rules[0].OpenListTokenEnc != before.Rules[0].OpenListTokenEnc {
		t.Fatalf("toggle must preserve stored ciphertext verbatim: %q -> %q", before.Rules[0].OpenListTokenEnc, after.Rules[0].OpenListTokenEnc)
	}

	reloaded := NewManager(mgr.db, nil)
	reloaded.mu.RLock()
	compiled := append([]compiledRule(nil), reloaded.compiled...)
	reloaded.mu.RUnlock()
	if len(compiled) != 1 || compiled[0].openListToken != plaintext {
		t.Fatalf("reloaded manager must decrypt the preserved token, got %+v", compiled)
	}
	if pub := reloaded.GetPublicConfig(); len(pub.Rules) != 1 || !pub.Rules[0].HasOpenListToken {
		t.Fatalf("reloaded public config must report the token, got %+v", pub)
	}
}

// TestPublishPrecedesLibraryRevisionBump pins the ordering contract: the new
// snapshot and its manager revision are live before the library revision bump
// notifies readers.
func TestPublishPrecedesLibraryRevisionBump(t *testing.T) {
	mgr, _ := newPluginTestManager(t)
	ctx := context.Background()

	orig := bumpLibraryRevision
	t.Cleanup(func() { bumpLibraryRevision = orig })

	var called bool
	var observedEnabled bool
	var observedRev uint64
	bumpLibraryRevision = func(db *database.DB) {
		called = true
		observedEnabled = mgr.GetPublicConfig().Enabled
		mgr.mu.RLock()
		observedRev = mgr.revision
		mgr.mu.RUnlock()
		db.BumpLibraryRevision()
	}

	if _, err := mgr.SavePublicConfig(ctx, rewriteTestConfig(true)); err != nil {
		t.Fatalf("save config: %v", err)
	}
	if !called {
		t.Fatal("saving config must bump the library revision")
	}
	if !observedEnabled {
		t.Fatal("library revision must be bumped only after the new snapshot is published")
	}
	mgr.mu.RLock()
	finalRev := mgr.revision
	mgr.mu.RUnlock()
	if observedRev != finalRev || finalRev == 0 {
		t.Fatalf("revision must already be bumped at library-bump time: observed=%d final=%d", observedRev, finalRev)
	}
}
