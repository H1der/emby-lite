package strm302

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"emby-lite/internal/cache"
	"emby-lite/internal/database"
)

const (
	cacheKeyPrefix = "strm302:v1:"
	minCacheTTL    = 15 * time.Second
	expiryMargin   = 30 * time.Second
)

// bumpLibraryRevision announces a library DTO revision change. It is a package
// seam so tests can observe that publication happened before the bump.
var bumpLibraryRevision = func(db *database.DB) { db.BumpLibraryRevision() }

// CacheInvalidationError reports that a configuration change was persisted and
// published successfully, but purging cached resolutions failed. Callers must
// treat the save as committed (the new rules are already live and, thanks to
// the boot nonce and revision in cache keys, no old entry is reachable) and
// surface a retryable warning instead of claiming the save failed.
type CacheInvalidationError struct {
	Err error
}

func (e *CacheInvalidationError) Error() string {
	return "cache invalidation failed after config save: " + e.Err.Error()
}

func (e *CacheInvalidationError) Unwrap() error { return e.Err }

// Committed reports that the configuration change was persisted and published;
// only the cache purge failed, so callers must treat the change as committed.
func (e *CacheInvalidationError) Committed() bool { return true }

// Warning returns a human-readable retry hint for the committed configuration.
func (e *CacheInvalidationError) Warning() string {
	return "配置已保存并生效，但旧缓存清理失败，系统将在下次切换或保存时重试清理"
}

// CacheInvalidationPending reports that the cache purge still needs a retry.
func (e *CacheInvalidationError) CacheInvalidationPending() bool { return true }

// Action defines how playback should handle a resolved STRM source.
type Action string

const (
	ActionNotMatched Action = "not_matched"
	ActionRedirect   Action = "redirect"
	ActionProxy      Action = "proxy"
)

// Resolution is the outcome of running the STRM 302 pipeline on a URL.
type Resolution struct {
	Action       Action     `json:"action"`
	TargetURL    string     `json:"target_url,omitempty"`
	RuleID       string     `json:"rule_id,omitempty"`
	RuleName     string     `json:"rule_name,omitempty"`
	RewrittenURL string     `json:"rewritten_url,omitempty"`
	Cached       bool       `json:"cached"`
	TTLSeconds   int        `json:"ttl_seconds,omitempty"`
	ForwardUA    bool       `json:"forward_user_agent"`
	Hops         []HopTrace `json:"hops,omitempty"`
	DurationMs   int64      `json:"duration_ms"`
}

type cachedEntry struct {
	Action     Action `json:"action"`
	TargetURL  string `json:"target_url"`
	RuleID     string `json:"rule_id"`
	RuleName   string `json:"rule_name"`
	ForwardUA  bool   `json:"forward_ua"`
	ExpiresAt  int64  `json:"expires_at"`
}

type flightCall struct {
	wg  sync.WaitGroup
	res *Resolution
	err error
}

// Manager orchestrates STRM 302 rule matching, caching, singleflight deduplication,
// upstream resolution, and live admin configuration updates.
type Manager struct {
	db    *database.DB
	cache cache.Store

	// persistMu serializes the whole read→merge→persist→publish→invalidate
	// cycle of configuration writes, so a concurrent save and enable/disable
	// toggle cannot interleave and let a stale snapshot win.
	persistMu sync.Mutex

	mu              sync.RWMutex
	cfg             Config
	compiled        []compiledRule
	globalBlacklist []string
	// revision identifies the published configuration generation. Cache keys and
	// singleflight keys embed it, so entries produced under older rules can never
	// be served after a config change, even if cache invalidation fails.
	revision uint64
	// bootNonce scopes cache keys to this process. After a restart the revision
	// restarts at 1, so without it a shared Redis cache could serve entries
	// produced by a previous process under a different rule set.
	bootNonce string
	// cacheClearPending records that a purge failed; the next successful
	// invalidation (config save, toggle or manual clear) resets it.
	cacheClearPending atomic.Bool

	flightMu sync.Mutex
	flights  map[string]*flightCall
}

// NewManager creates a STRM 302 manager and loads persisted config from settings.
func NewManager(db *database.DB, cacheStore cache.Store) *Manager {
	m := &Manager{
		db:        db,
		cache:     cacheStore,
		cfg:       DefaultConfig(),
		bootNonce: newBootNonce(),
		flights:   make(map[string]*flightCall),
	}
	m.Reload()
	return m
}

func (m *Manager) secret() string {
	if m.db == nil {
		return "default-secret"
	}
	return m.db.GetSetting("image_secret", "default-secret")
}

// Reload refreshes the in-memory compiled rules from the settings table.
func (m *Manager) Reload() {
	if m.db == nil {
		return
	}
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	raw := m.db.GetSetting(settingConfigKey, "")
	cfg, err := unmarshalConfig(raw)
	if err != nil {
		cfg = DefaultConfig()
	}
	compiled, err := compileRules(cfg, m.secret())
	if err != nil {
		compiled = nil
	}
	m.mu.Lock()
	m.cfg = cfg
	m.compiled = compiled
	m.globalBlacklist = parseBlacklistTokens(cfg.ClientBlacklist)
	// Reload replaces the published snapshot, so anything cached under the previous
	// revision must become unreachable as well.
	m.revision++
	m.mu.Unlock()
}

// GetPublicConfig returns the sanitized admin configuration.
func (m *Manager) GetPublicConfig() PublicConfig {
	m.mu.RLock()
	cfg := m.cfg
	m.mu.RUnlock()
	return toPublicConfig(cfg)
}

// SavePublicConfig validates, encrypts secrets, persists config, reloads rules,
// invalidates 302 cache entries, and bumps the library DTO revision.
func (m *Manager) SavePublicConfig(ctx context.Context, in PublicConfig) (PublicConfig, error) {
	return m.SavePublicConfigWithEnabled(ctx, in, &in.Enabled)
}

// SavePublicConfigWithEnabled persists and publishes in, optionally overriding
// the master switch. A nil enabled keeps the current stored switch value so a
// config save that omits `enabled` cannot accidentally toggle the plugin.
func (m *Manager) SavePublicConfigWithEnabled(ctx context.Context, in PublicConfig, enabled *bool) (PublicConfig, error) {
	m.persistMu.Lock()
	defer m.persistMu.Unlock()

	m.mu.RLock()
	existing := m.cfg
	m.mu.RUnlock()

	secret := m.secret()
	nextCfg, err := mergePublicConfig(in, existing, secret)
	if err != nil {
		return PublicConfig{}, err
	}
	if enabled != nil {
		nextCfg.Enabled = *enabled
	} else {
		nextCfg.Enabled = existing.Enabled
	}
	if err := m.commitConfigLocked(ctx, nextCfg, secret); err != nil {
		var cacheErr *CacheInvalidationError
		if errors.As(err, &cacheErr) {
			// The configuration is persisted and live; return the committed
			// snapshot alongside the warning so callers audit the real outcome.
			return toPublicConfig(nextCfg), err
		}
		return PublicConfig{}, err
	}
	return toPublicConfig(nextCfg), nil
}

// commitConfigLocked compiles, persists, publishes and invalidates nextCfg.
// Callers must hold persistMu.
//
// Ordering matters: rules are compiled exactly once, the new snapshot is
// published (bumping the revision that cache and singleflight keys embed) before
// any cache invalidation is attempted, and a failed invalidation is returned
// instead of silently leaving stale resolutions reachable under the new
// revision.
func (m *Manager) commitConfigLocked(ctx context.Context, nextCfg Config, secret string) error {
	compiled, err := compileRules(nextCfg, secret)
	if err != nil {
		return err
	}
	encoded, err := marshalConfig(nextCfg)
	if err != nil {
		return err
	}
	if m.db != nil {
		if err := m.db.SetSetting(settingConfigKey, encoded, true); err != nil {
			return err
		}
	}

	m.mu.Lock()
	m.cfg = nextCfg
	m.compiled = compiled
	m.globalBlacklist = parseBlacklistTokens(nextCfg.ClientBlacklist)
	m.revision++
	m.mu.Unlock()

	// Announce the library DTO revision only after the new snapshot is live, so
	// readers reacting to the bump already observe the new rules.
	if m.db != nil {
		bumpLibraryRevision(m.db)
	}

	if err := m.ClearCache(ctx); err != nil {
		return &CacheInvalidationError{Err: err}
	}
	return nil
}

// ClearCache removes all cached STRM 302 resolution results and clears any
// pending-invalidation marker. A failure leaves the marker set so the next
// successful call retries the cleanup.
func (m *Manager) ClearCache(ctx context.Context) error {
	if m.cache == nil {
		return nil
	}
	if err := m.cache.DeletePrefix(ctx, cacheKeyPrefix); err != nil {
		m.cacheClearPending.Store(true)
		return err
	}
	m.cacheClearPending.Store(false)
	return nil
}

// CacheClearPending reports whether the most recent cache invalidation failed
// and still needs to be retried.
func (m *Manager) CacheClearPending() bool { return m.cacheClearPending.Load() }

func newBootNonce() string {
	var buf [8]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return strconv.FormatInt(time.Now().UnixNano(), 36)
}

// cacheNamespace scopes all cache entries to this process boot, so a restart
// can never read entries produced under a previous revision sequence.
func (m *Manager) cacheNamespace() string {
	return cacheKeyPrefix + m.bootNonce + ":"
}

// cacheKey builds the boot- and revision-scoped key for one resolution request.
func (m *Manager) cacheKey(revision uint64, ruleID, rawURL, userAgent string, forwardUA bool) string {
	return buildCacheKey(m.cacheNamespace(), revision, ruleID, rawURL, userAgent, forwardUA)
}


// ReadDiskOnPlay reports whether playback should re-read .strm files from disk.
func (m *Manager) ReadDiskOnPlay() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.cfg.Enabled && m.cfg.ReadDiskOnPlay
}

// ProbeConcurrency returns the configured max concurrency for remote STRM probing.
// A disabled plugin reports the default: remote .strm probing must never inherit an
// operator-tuned value while STRM 302 handling is switched off.
func (m *Manager) ProbeConcurrency() int {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.cfg.Enabled || m.cfg.ProbeConcurrency <= 0 {
		return defaultProbeConcurrency
	}
	return m.cfg.ProbeConcurrency
}

// ShouldInterceptURL reports whether rawURL matches an enabled STRM 302 rule.
// Performs zero network I/O and is safe to call on hot DTO / PlaybackInfo paths.
func (m *Manager) ShouldInterceptURL(rawURL string) bool {
	return m.ShouldInterceptRequest(nil, rawURL)
}

// ShouldInterceptRequest reports whether rawURL matches an enabled STRM 302 rule and the
// requesting client is not excluded by the global or rule-level client blacklist.
func (m *Manager) ShouldInterceptRequest(r *http.Request, rawURL string) bool {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return false
	}
	clientHints := requestClientHints(r)
	m.mu.RLock()
	defer m.mu.RUnlock()
	if !m.cfg.Enabled {
		return false
	}
	if matchesBlacklist(m.globalBlacklist, clientHints...) {
		return false
	}
	for i := range m.compiled {
		if matchCompiledRule(&m.compiled[i], rawURL) {
			if matchesBlacklist(m.compiled[i].blacklistTokens, clientHints...) {
				return false
			}
			return true
		}
	}
	return false
}

// Resolve runs the STRM 302 pipeline for an incoming playback/download request.
func (m *Manager) Resolve(ctx context.Context, r *http.Request, rawURL string) (*Resolution, error) {
	ua := ""
	ip := ""
	clientHints := requestClientHints(r)
	if r != nil {
		ua = r.UserAgent()
		ip = ClientIP(r)
	}
	return m.resolveInternal(ctx, rawURL, ua, ip, false, clientHints...)
}

// ResolveForProbe runs the STRM 302 pipeline for background media probing using a fixed UA.
func (m *Manager) ResolveForProbe(ctx context.Context, rawURL, userAgent string) (*Resolution, error) {
	return m.resolveInternal(ctx, rawURL, userAgent, "", false)
}

// TestResolve executes the pipeline for admin diagnostics (optionally bypassing cache).
func (m *Manager) TestResolve(ctx context.Context, rawURL, userAgent, clientIP string, bypassCache bool) (*Resolution, error) {
	return m.resolveInternal(ctx, rawURL, userAgent, clientIP, bypassCache, userAgent)
}

func requestClientHints(r *http.Request) []string {
	if r == nil {
		return nil
	}
	return []string{
		r.Header.Get("X-Emby-Client"),
		r.Header.Get("X-Emby-Authorization"),
		r.Header.Get("Authorization"),
		r.Header.Get("X-MediaBrowser-Authorization"),
		r.UserAgent(),
	}
}

func (m *Manager) resolveInternal(ctx context.Context, rawURL, userAgent, clientIP string, bypassCache bool, clientHints ...string) (*Resolution, error) {
	started := time.Now()
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return &Resolution{Action: ActionNotMatched}, errors.New("empty strm url")
	}

	m.mu.RLock()
	enabled := m.cfg.Enabled
	defaultTTL := m.cfg.DefaultTTLSeconds
	globalBL := m.globalBlacklist
	revision := m.revision
	var matched *compiledRule
	if enabled && !matchesBlacklist(globalBL, clientHints...) {
		for i := range m.compiled {
			if matchCompiledRule(&m.compiled[i], rawURL) {
				if !matchesBlacklist(m.compiled[i].blacklistTokens, clientHints...) {
					cp := m.compiled[i]
					matched = &cp
				}
				break
			}
		}
	}
	m.mu.RUnlock()

	if !enabled || matched == nil {
		return &Resolution{
			Action:     ActionNotMatched,
			DurationMs: time.Since(started).Milliseconds(),
		}, nil
	}

	cacheTTL := computeBaseTTL(matched.rule.CacheTTLSeconds, defaultTTL)
	// The revision is part of the key, so a resolution produced under an older
	// rule set can never be served (and a stale in-flight call can never be
	// joined) after a config change, even when cache invalidation fails.
	cacheKey := m.cacheKey(revision, matched.rule.ID, rawURL, userAgent, matched.rule.ForwardUserAgent)

	if !bypassCache && cacheTTL > 0 && m.cache != nil {
		if cached, ok := m.getCached(ctx, cacheKey); ok {
			cached.DurationMs = time.Since(started).Milliseconds()
			return cached, nil
		}
	}

	// Singleflight deduplication per cacheKey so burst Range requests only hit upstream once.
	if !bypassCache {
		m.flightMu.Lock()
		if call, ok := m.flights[cacheKey]; ok {
			m.flightMu.Unlock()
			call.wg.Wait()
			if call.err != nil {
				return call.res, call.err
			}
			cp := *call.res
			cp.DurationMs = time.Since(started).Milliseconds()
			return &cp, nil
		}
		call := &flightCall{}
		call.wg.Add(1)
		m.flights[cacheKey] = call
		m.flightMu.Unlock()

		defer func() {
			m.flightMu.Lock()
			delete(m.flights, cacheKey)
			m.flightMu.Unlock()
			call.wg.Done()
		}()

		res, err := m.executeRule(ctx, matched, rawURL, userAgent, clientIP, cacheKey, cacheTTL, bypassCache)
		if res != nil {
			res.DurationMs = time.Since(started).Milliseconds()
		}
		call.res = res
		call.err = err
		return res, err
	}

	res, err := m.executeRule(ctx, matched, rawURL, userAgent, clientIP, cacheKey, cacheTTL, bypassCache)
	if res != nil {
		res.DurationMs = time.Since(started).Milliseconds()
	}
	return res, err
}

func (m *Manager) executeRule(
	ctx context.Context,
	cr *compiledRule,
	rawURL, userAgent, clientIP, cacheKey string,
	baseTTL time.Duration,
	bypassCache bool,
) (*Resolution, error) {
	rewritten := applyRewrite(cr, rawURL)
	normURL, err := NormalizeStrmURL(rewritten)
	if err != nil {
		return &Resolution{
			RuleID:       cr.rule.ID,
			RuleName:     cr.rule.Name,
			RewrittenURL: rewritten,
		}, err
	}

	var res *Resolution
	switch cr.rule.Mode {
	case ModeRewriteOnly:
		res = &Resolution{
			Action:       ActionRedirect,
			TargetURL:    normURL,
			RuleID:       cr.rule.ID,
			RuleName:     cr.rule.Name,
			RewrittenURL: normURL,
			ForwardUA:    cr.rule.ForwardUserAgent,
			Hops: []HopTrace{{
				Hop:        1,
				Method:     "REWRITE",
				RequestURL: rawURL,
				Location:   normURL,
				Note:       "仅 URL 重写并直接 302",
			}},
		}
	case ModeOpenListAPI:
		res, err = resolveOpenListAPI(ctx, cr, normURL, userAgent, clientIP)
	case ModeHTTPFollow:
		res, err = resolveHTTPFollow(ctx, cr, normURL, userAgent, clientIP)
	default:
		return nil, errors.New("unsupported strm302 mode: " + cr.rule.Mode)
	}
	if err != nil {
		return res, err
	}

	effectiveTTL := computeEffectiveTTL(baseTTL, res.TargetURL, time.Now())
	res.TTLSeconds = int(effectiveTTL.Seconds())

	if !bypassCache && effectiveTTL >= minCacheTTL && m.cache != nil && (res.Action == ActionRedirect || res.Action == ActionProxy) {
		m.setCached(ctx, cacheKey, res, effectiveTTL)
	}
	return res, nil
}

func matchCompiledRule(cr *compiledRule, rawURL string) bool {
	if !cr.rule.Enabled {
		return false
	}
	if cr.rule.MatchType == MatchRegex {
		return cr.matchRe != nil && cr.matchRe.MatchString(rawURL)
	}
	return strings.HasPrefix(rawURL, cr.rule.MatchPattern)
}

func applyRewrite(cr *compiledRule, rawURL string) string {
	if cr.rule.RewriteFrom == "" {
		return rawURL
	}
	if cr.rule.MatchType == MatchRegex && cr.rewriteRe != nil {
		return cr.rewriteRe.ReplaceAllString(rawURL, cr.rule.RewriteTo)
	}
	if strings.HasPrefix(rawURL, cr.rule.RewriteFrom) {
		return cr.rule.RewriteTo + strings.TrimPrefix(rawURL, cr.rule.RewriteFrom)
	}
	return strings.Replace(rawURL, cr.rule.RewriteFrom, cr.rule.RewriteTo, 1)
}

func computeBaseTTL(ruleTTL, globalDefault int) time.Duration {
	if ruleTTL < 0 {
		return 0
	}
	if ruleTTL > 0 {
		return time.Duration(ruleTTL) * time.Second
	}
	if globalDefault <= 0 {
		return time.Duration(defaultTTLSeconds) * time.Second
	}
	return time.Duration(globalDefault) * time.Second
}

func computeEffectiveTTL(baseTTL time.Duration, targetURL string, now time.Time) time.Duration {
	if baseTTL <= 0 {
		return 0
	}
	if exp, ok := ExtractURLExpiry(targetURL, now); ok {
		rem := exp.Sub(now) - expiryMargin
		if rem < minCacheTTL {
			return 0
		}
		if rem < baseTTL {
			return rem
		}
	}
	return baseTTL
}

func buildCacheKey(namespace string, revision uint64, ruleID, rawURL, userAgent string, forwardUA bool) string {
	uaPart := ""
	if forwardUA {
		uaPart = strings.TrimSpace(userAgent)
	}
	sum := sha256.Sum256([]byte(rawURL + "\x00" + uaPart))
	return namespace + strconv.FormatUint(revision, 10) + ":" + ruleID + ":" + hex.EncodeToString(sum[:12])
}

func (m *Manager) getCached(ctx context.Context, key string) (*Resolution, bool) {
	raw, ok := m.cache.Get(ctx, key)
	if !ok || len(raw) == 0 {
		return nil, false
	}
	var entry cachedEntry
	if err := json.Unmarshal(raw, &entry); err != nil || entry.TargetURL == "" {
		return nil, false
	}
	rem := int(time.Until(time.Unix(entry.ExpiresAt, 0)).Seconds())
	if rem <= 0 {
		return nil, false
	}
	return &Resolution{
		Action:     entry.Action,
		TargetURL:  entry.TargetURL,
		RuleID:     entry.RuleID,
		RuleName:   entry.RuleName,
		Cached:     true,
		TTLSeconds: rem,
		ForwardUA:  entry.ForwardUA,
	}, true
}

func (m *Manager) setCached(ctx context.Context, key string, res *Resolution, ttl time.Duration) {
	entry := cachedEntry{
		Action:    res.Action,
		TargetURL: res.TargetURL,
		RuleID:    res.RuleID,
		RuleName:  res.RuleName,
		ForwardUA: res.ForwardUA,
		ExpiresAt: time.Now().Add(ttl).Unix(),
	}
	b, err := json.Marshal(entry)
	if err != nil {
		return
	}
	_ = m.cache.Set(ctx, key, b, ttl)
}
