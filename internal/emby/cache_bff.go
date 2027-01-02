package emby

import (
	"context"
	"crypto/sha256"
	"emby-lite/internal/auth"
	"emby-lite/internal/cache"
	"emby-lite/internal/model"
	"emby-lite/internal/progress"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"log/slog"
	"net/http"
	"net/url"
	"runtime/debug"
	"sort"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

const (
	hotCacheTTL = 5 * time.Minute
	// v6: item DTOs now carry BaseItemDto.Collections and dtoFieldMask gained a bit.
	// v7: folder browsing (Emby Folder items, ChildCount, Video type expansion).
	// v8: IsFolder sort is Emby-faithful (containers first) and scanned Series/Season
	// rows now report is_folder=true, so cached item lists must be rebuilt.
	// v9: IsFolder ranking puts real directory entries (type=Folder) ahead of the
	// other containers, so folder-tab pages must be rebuilt again.
	// v10: folder listings also surface media that lives in the folder's directory
	// but is parented elsewhere (Emby AncestorIds2 allows multiple homes).
	// v11: physical library root folders materialized and Web library defaults to recursive media.
	// v12: folder cards inherit PrimaryImageItemId/PrimaryImageTag from descendants, Filename sort
	// ranks by base name, and non-recursive library queries keep root folder semantics.
	// v13: Phase 4 browsing/display enhancements (episode backdrop fallback, 16:9 aspect ratio,
	// person filtering, series total episode count, enforce library order, beautified source names).
	// v14: GetItems supports ListItemIds filtering for BoxSet/Playlist membership and blocks
	// v15: GetItems supports ListItemIds filtering for BoxSet/Playlist membership and blocks
	// unscoped Playlist,BoxSet queries.
	// v16: SWR cache envelope namespace (0x01 magic) isolated from legacy plain JSON keys.
	// v17: Folder browsing preserves nested Folders across client query variants.
	// v18: Latest TV series ranks by latest episode AddedAt (COALESCE(MAX(ep.added_at), series.added_at)).
	// v19: CRC32 SWR cache envelope, credential/STRM-scoped MediaSources/Path caching, and WebHome fast path.
	dtoCacheVersion = "v19"
)

var (
	hotCacheSoftTTL = 60 * time.Second
	hotCacheHardTTL = hotCacheTTL
)

// uncachedJSON can be returned to this flight's callers, but its input
// revisions no longer match the key captured before the build.
type uncachedJSON gin.H

type cacheFetchMeta struct {
	fromCache   bool
	stale       bool
	cacheable   bool
	softExpires time.Time
}

type jsonFlightCall struct {
	done        chan struct{}
	raw         []byte
	err         error
	cacheable   bool
	softExpires time.Time

	waiters  int
	buildCtx context.Context
	cancel   context.CancelFunc
}

type userDataRevCtxKey struct{}
type cacheSnapshotCtxKey struct{}

// dtoCacheSnapshot freezes the four dimensions shared by cache keys, singleflight
// builds and SWR background refreshes: library revision, per-user data revision,
// policy fingerprint and resume rule version.
type dtoCacheSnapshot struct {
	LibraryRev string
	UserRev    string
	PolicyFP   string
	RuleVer    string
}

func cacheSnapshotFromCtx(ctx context.Context) (dtoCacheSnapshot, bool) {
	if ctx == nil {
		return dtoCacheSnapshot{}, false
	}
	snap, ok := ctx.Value(cacheSnapshotCtxKey{}).(dtoCacheSnapshot)
	return snap, ok
}

// captureCacheSnapshot resolves and freezes all key dimensions once per request.
func (h *Handler) captureCacheSnapshot(ctx context.Context, p *auth.Principal, uid string) (context.Context, dtoCacheSnapshot, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if snap, ok := cacheSnapshotFromCtx(ctx); ok {
		return ctx, snap, nil
	}
	libRev, err := h.db.GetLibraryRevisionErr()
	if err != nil {
		return ctx, dtoCacheSnapshot{}, err
	}
	userRev, err := h.getUserDataRev(ctx, uid)
	if err != nil {
		return ctx, dtoCacheSnapshot{}, err
	}
	rule := progress.RuleFromContext(ctx, h.db)
	snap := dtoCacheSnapshot{
		LibraryRev: libRev,
		UserRev:    userRev,
		PolicyFP:   policyFingerprint(p),
		RuleVer:    rule.Version,
	}
	ctx = progress.WithRuleSnapshot(ctx, rule)
	ctx = context.WithValue(ctx, cacheSnapshotCtxKey{}, snap)
	return ctx, snap, nil
}

func (h *Handler) captureSTRMCacheScope(ctx context.Context, r *http.Request) (context.Context, string) {
	if ctx == nil {
		ctx = context.Background()
	}
	if h == nil || h.playback == nil {
		return ctx, "off"
	}
	return h.playback.CaptureSTRMSnapshot(ctx, r)
}

func (h *Handler) strmCacheKey(r *http.Request) string {
	if h == nil || h.playback == nil {
		return "off"
	}
	return h.playback.STRMCacheKey(r)
}

// credentialCacheScope returns a cryptographic credential- and STRM-client-scoped
// cache key suffix for responses that embed caller credentials or client-dependent
// STRM URLs (MediaSources embeds p.Token and STRM display paths; lightweight
// Path DTOs can also emit STRM upstream URLs depending on client blacklists).
func credentialCacheScope(caller, p *auth.Principal, mask dtoFieldMask, delegated bool, strmScope string) (suffix string, bypass bool) {
	if !mask.MediaSources && !mask.Path {
		return "", false
	}
	if !mask.MediaSources {
		// Lightweight Path-only DTOs do not embed caller tokens, but their STRM
		// Path depends on STRM interception rules and client blacklists.
		sum := sha256.Sum256([]byte("path|strm:" + strmScope))
		return ":strm:" + hex.EncodeToString(sum[:8]), false
	}
	if p == nil || (delegated && caller == nil) {
		return "", true
	}
	var b strings.Builder
	b.Grow(160)
	if delegated {
		b.WriteString("d:1|")
	} else {
		b.WriteString("d:0|")
	}
	b.WriteString("strm:")
	b.WriteString(strmScope)
	b.WriteByte('|')
	writePrincipal := func(pr *auth.Principal) {
		if pr == nil {
			b.WriteString("nil|")
			return
		}
		if pr.IsAPIKey {
			b.WriteString("api:1|")
		} else {
			b.WriteString("api:0|")
		}
		b.WriteString(pr.APIKeyID)
		b.WriteByte('|')
		b.WriteString(pr.TokenID)
		b.WriteByte('|')
		b.WriteString(pr.Token)
		b.WriteByte('|')
		if pr.User != nil {
			b.WriteString(pr.User.ID)
		}
		b.WriteByte('|')
	}
	writePrincipal(caller)
	writePrincipal(p)
	sum := sha256.Sum256([]byte(b.String()))
	return ":cred:" + hex.EncodeToString(sum[:12]), false
}

// cacheStoreFor selects the backing cache store for a response. Responses that
// embed caller credentials (MediaSources) never leave process memory when an
// external Redis cache is configured.
func (h *Handler) cacheStoreFor(hasCredential bool) cache.Store {
	if h == nil || h.cache == nil {
		return nil
	}
	if !hasCredential || h.cache.BackendName() == "memory" {
		return h.cache
	}
	h.cacheFlightMu.Lock()
	defer h.cacheFlightMu.Unlock()
	if h.credCacheClosed {
		return nil
	}
	if h.credCache == nil {
		h.credCache = cache.NewMemoryStoreWithLimit(512, 16<<20)
	}
	return h.credCache
}

// Close stops any process-local helper caches owned by the Handler (such as the
// Redis-mode credential cache eviction goroutine). Safe to call multiple times.
func (h *Handler) Close() {
	if h == nil {
		return
	}
	h.cacheFlightMu.Lock()
	h.credCacheClosed = true
	cc := h.credCache
	h.credCache = nil
	h.cacheFlightMu.Unlock()
	if cc != nil {
		_ = cc.Close()
	}
}

// ClearLocalCache purges process-local caches owned by the Handler (credential
// MediaSources cache and library cover caches) when an admin clears cache.
func (h *Handler) ClearLocalCache(ctx context.Context) {
	if h == nil {
		return
	}
	h.cacheFlightMu.Lock()
	cc := h.credCache
	h.cacheFlightMu.Unlock()
	if cc != nil {
		_ = cc.DeletePrefix(ctx, "")
	}
	h.libNoCoverMu.Lock()
	h.libNoCover = make(map[string]time.Time, 64)
	h.libNoCoverMu.Unlock()
	h.libCoverMu.Lock()
	h.libCover = make(map[string]libraryCoverCacheEntry, 64)
	h.libCoverMu.Unlock()
}

// filterPresentTypesForLibrary narrows a multi-type filter (e.g. Movie,Series)
// to the subset of types that actually exist in libID using O(log N) index
// seeks on idx_items_browse_added. Always executes live on cache misses so
// mid-scan inserts or direct DB writes are never hidden behind stale negatives.
func (h *Handler) filterPresentTypesForLibrary(ctx context.Context, libID string, types []string) ([]string, error) {
	if h == nil || h.db == nil || libID == "" || len(types) <= 1 {
		return types, nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out := make([]string, 0, len(types))
	for _, typ := range types {
		var found int
		err := h.db.Read().WithContext(ctx).
			Raw(`SELECT 1 FROM items WHERE library_id = ? AND soft_deleted_at IS NULL AND type = ? LIMIT 1`, libID, typ).
			Scan(&found).Error
		if err != nil {
			return nil, err
		}
		if found == 1 {
			out = append(out, typ)
		}
	}
	return out, nil
}

// extractNextCursorFast extracts the top-level "NextCursor" string from a
// marshaled GetItems JSON payload without unmarshaling the entire Items array.
func extractNextCursorFast(raw []byte) string {
	// Keys in gin.H are marshaled in alphabetical order: HasMore, Items,
	// NextCursor, StartIndex, TotalRecordCount — so "NextCursor" always sits in
	// the trailing slice after the final closing bracket of "Items".
	tailStart := 0
	if idx := strings.LastIndexByte(string(raw), ']'); idx >= 0 {
		tailStart = idx + 1
	}
	tail := string(raw[tailStart:])
	const needle = `"NextCursor":"`
	pos := strings.Index(tail, needle)
	if pos < 0 {
		return ""
	}
	rest := tail[pos+len(needle):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		return ""
	}
	val := rest[:end]
	if strings.ContainsRune(val, '\\') {
		var meta struct {
			NextCursor string `json:"NextCursor"`
		}
		if json.Unmarshal(raw, &meta) == nil {
			return meta.NextCursor
		}
		return ""
	}
	return val
}

// mustBypassSharedDTOCache reports whether a response may carry caller
// credentials (MediaSources/DirectStreamUrl/DeliveryUrl embed p.Token). Such
// responses must never be shared across principals or credentials through the
// response cache or singleflight.
func mustBypassSharedDTOCache(p *auth.Principal, mask dtoFieldMask, delegated bool) bool {
	if !mask.MediaSources {
		return false
	}
	if delegated {
		return true
	}
	if p == nil {
		return true
	}
	return p.Token != "" || p.TokenID != "" || p.IsAPIKey || p.APIKeyID != ""
}

// snapshotForKeys resolves the snapshot from ctx or computes it lazily.
func (h *Handler) snapshotForKeys(ctx context.Context, p *auth.Principal, uid string) (dtoCacheSnapshot, error) {
	if snap, ok := cacheSnapshotFromCtx(ctx); ok {
		return snap, nil
	}
	libRev, err := h.db.GetLibraryRevisionErr()
	if err != nil {
		return dtoCacheSnapshot{}, err
	}
	userRev, err := h.getUserDataRev(ctx, uid)
	if err != nil {
		return dtoCacheSnapshot{}, err
	}
	rule := progress.RuleFromContext(ctx, h.db)
	return dtoCacheSnapshot{
		LibraryRev: libRev,
		UserRev:    userRev,
		PolicyFP:   policyFingerprint(p),
		RuleVer:    rule.Version,
	}, nil
}
func freezeRequest(r *http.Request) *http.Request {
	if r == nil {
		return &http.Request{Method: http.MethodGet, Header: make(http.Header), URL: &url.URL{Path: "/"}}
	}
	cp := r.Clone(context.Background())
	cp.RequestURI = ""
	cp.Body = nil
	if cp.Header == nil {
		cp.Header = make(http.Header)
	}
	return cp
}

func freezePrincipal(p *auth.Principal) *auth.Principal {
	if p == nil {
		return nil
	}
	cp := *p
	if p.User != nil {
		u := *p.User
		cp.User = &u
	}
	return &cp
}
func (h *Handler) buildSemaphore() chan struct{} {
	h.cacheFlightMu.Lock()
	if h.cacheBuildSem == nil {
		h.cacheBuildSem = make(chan struct{}, 8)
	}
	sem := h.cacheBuildSem
	h.cacheFlightMu.Unlock()
	return sem
}

func policyFingerprint(p *auth.Principal) string {
	if p == nil {
		return "anon"
	}
	isAdmin := p.User != nil && p.User.IsAdmin
	canDelete := isAdmin
	return fmt.Sprintf("pol:%v:%v:%v:%v:%v:%v:%v:%v", p.IsAPIKey, p.Policy.AllowPlayback, p.Policy.AllowDownload, p.Policy.MaxDevices, p.Policy.MaxConcurrentStreams, p.Policy.CanViewHidden, isAdmin, canDelete)
}

func (h *Handler) resolveUserDataRev(ctx context.Context, uid string) (string, error) {
	if uid == "" || uid == "anon" || h == nil || h.db == nil {
		return "0", nil
	}
	var row struct{ DataRevision string }
	q := h.db.Read().WithContext(ctx).Table("users").Select("data_revision").Where("id = ?", uid)
	if err := q.Take(&row).Error; err != nil {
		return "", err
	}
	if row.DataRevision == "" {
		return "0", nil
	}
	return row.DataRevision, nil
}
func isRecordNotFound(err error) bool {
	if err == nil {
		return false
	}
	return err.Error() == "record not found" || strings.Contains(err.Error(), "no rows") || strings.Contains(err.Error(), "not found")
}

func (h *Handler) withUserDataRevSnapshot(ctx context.Context, uid string) (context.Context, error) {
	rev, err := h.resolveUserDataRev(ctx, uid)
	if err != nil {
		return ctx, err
	}
	return context.WithValue(ctx, userDataRevCtxKey{}, rev), nil
}

func (h *Handler) getUserDataRev(ctx context.Context, uid string) (string, error) {
	if ctx != nil {
		if v, ok := ctx.Value(userDataRevCtxKey{}).(string); ok {
			return v, nil
		}
	}
	return h.resolveUserDataRev(ctx, uid)
}

func (h *Handler) bumpUserDataRev(ctx context.Context, uid string) {
	if uid == "" || h == nil || h.db == nil {
		return
	}
	rev := fmt.Sprintf("%d", time.Now().UnixNano())
	if err := h.db.Gorm.WithContext(ctx).Exec(`UPDATE users SET data_revision = ? WHERE id = ?`, rev, uid).Error; err != nil {
		slog.Warn("bump user data revision failed", "user", uid, "err", err)
	}
}

func visibleIDsHash(ids []string) string {
	if len(ids) == 0 {
		return "none"
	}
	cp := make([]string, len(ids))
	copy(cp, ids)
	sort.Strings(cp)
	sum := sha256.Sum256([]byte(strings.Join(cp, ",")))
	return hex.EncodeToString(sum[:8])
}

const cacheEnvelopeMagic byte = 0x01
const cacheEnvelopeHeaderLen = 13

func encodeCacheEnvelope(raw []byte, softExpires time.Time) []byte {
	b := make([]byte, cacheEnvelopeHeaderLen+len(raw))
	b[0] = cacheEnvelopeMagic
	binary.BigEndian.PutUint64(b[1:9], uint64(softExpires.UnixNano()))
	binary.BigEndian.PutUint32(b[9:13], crc32.ChecksumIEEE(raw))
	copy(b[cacheEnvelopeHeaderLen:], raw)
	return b
}

func decodeCacheEnvelope(b []byte) (raw []byte, softExpires time.Time, valid bool) {
	if len(b) <= cacheEnvelopeHeaderLen || b[0] != cacheEnvelopeMagic {
		return nil, time.Time{}, false
	}
	payload := b[cacheEnvelopeHeaderLen:]
	if payload[0] != '{' && payload[0] != '[' {
		return nil, time.Time{}, false
	}
	expectedCRC := binary.BigEndian.Uint32(b[9:13])
	if crc32.ChecksumIEEE(payload) != expectedCRC {
		return nil, time.Time{}, false
	}
	ns := int64(binary.BigEndian.Uint64(b[1:9]))
	return payload, time.Unix(0, ns), true
}

func cacheTTLs(ttl time.Duration) (soft, hard time.Duration) {
	hard = ttl
	if hard <= 0 {
		return 0, 0
	}
	if ttl == hotCacheTTL && hotCacheHardTTL > 0 {
		hard = hotCacheHardTTL
	}
	if hard > time.Minute {
		soft = hotCacheSoftTTL
		if soft <= 0 || soft > hard {
			soft = hard
		}
	} else {
		soft = hard
	}
	return soft, hard
}

func addServerTiming(c *gin.Context, name string, d time.Duration) {
	if c == nil || name == "" {
		return
	}
	entry := fmt.Sprintf("%s;dur=%.2f", name, float64(d.Microseconds())/1000.0)
	if prev := c.Writer.Header().Get("Server-Timing"); prev != "" {
		c.Header("Server-Timing", prev+", "+entry)
	} else {
		c.Header("Server-Timing", entry)
	}
}

func (h *Handler) storeRawCache(ctx context.Context, key string, raw []byte, soft, hard time.Duration) {
	h.storeRawCacheInStore(ctx, h.cache, key, raw, soft, hard)
}

func (h *Handler) storeRawCacheInStore(ctx context.Context, store cache.Store, key string, raw []byte, soft, hard time.Duration) {
	if store == nil || hard <= 0 {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return
	}
	env := encodeCacheEnvelope(raw, time.Now().Add(soft))
	_ = store.Set(ctx, key, env, hard)
}

// scheduleCacheRefresh performs stale-while-revalidate in the background with
// one in-flight refresh per key. Errors/panics are never allowed to overwrite cache.
func (h *Handler) scheduleCacheRefresh(baseCtx context.Context, key string, soft, hard time.Duration, build func(context.Context) (any, error)) {
	h.scheduleCacheRefreshInStore(baseCtx, h.cache, key, soft, hard, build)
}

func (h *Handler) scheduleCacheRefreshInStore(baseCtx context.Context, store cache.Store, key string, soft, hard time.Duration, build func(context.Context) (any, error)) {
	h.cacheRefreshMu.Lock()
	if h.cacheRefresh == nil {
		h.cacheRefresh = make(map[string]bool)
	}
	if h.cacheRefresh[key] {
		h.cacheRefreshMu.Unlock()
		return
	}
	h.cacheRefresh[key] = true
	h.cacheRefreshMu.Unlock()
	go func() {
		defer func() {
			if r := recover(); r != nil {
				slog.Error("cache refresh goroutine panic", "err", r, "stack", string(debug.Stack()))
			}
			h.cacheRefreshMu.Lock()
			delete(h.cacheRefresh, key)
			h.cacheRefreshMu.Unlock()
		}()
		bgBase := context.Background()
		if baseCtx != nil {
			bgBase = context.WithoutCancel(baseCtx)
		}
		ctx, cancel := context.WithTimeout(bgBase, 30*time.Second)
		defer cancel()
		if _, _, err := h.buildWithFlightInStore(ctx, store, key, soft, hard, build); err != nil {
			slog.Warn("cache background refresh failed", "err", err)
		}
	}()
}

// buildWithFlight runs one build per key (shared by cold requests and SWR
// refresh), bounded by a per-build timeout, with panic recovery and ref-counted
// waiter cancellation: canceling one caller only aborts the shared build when
// every active waiter has disconnected.
func (h *Handler) buildWithFlight(ctx context.Context, key string, soft, hard time.Duration, build func(context.Context) (any, error)) (resRaw []byte, resErr error) {
	raw, _, err := h.buildWithFlightInStore(ctx, h.cache, key, soft, hard, build)
	return raw, err
}

func (h *Handler) buildWithFlightInStore(ctx context.Context, store cache.Store, key string, soft, hard time.Duration, build func(context.Context) (any, error)) ([]byte, cacheFetchMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, cacheFetchMeta{}, err
	}
	h.cacheFlightMu.Lock()
	if h.cacheFlights == nil {
		h.cacheFlights = make(map[string]*jsonFlightCall)
	}
	call, isFollower := h.cacheFlights[key]
	if isFollower {
		call.waiters++
		h.cacheFlightMu.Unlock()
	} else {
		// Budget starts at queue time and covers waiting for the semaphore,
		// the build, SQL and cache publication. Decoupled from any single
		// caller's cancellation; canceled only if all waiters leave or timeout.
		buildCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
		call = &jsonFlightCall{
			done:     make(chan struct{}),
			waiters:  1,
			buildCtx: buildCtx,
			cancel:   cancel,
		}
		h.cacheFlights[key] = call
		h.cacheFlightMu.Unlock()

		go func() {
			defer cancel()
			defer func() {
				if r := recover(); r != nil {
					slog.Error("cache build panic", "err", r, "stack", string(debug.Stack()))
					call.err = fmt.Errorf("cache build panic")
				}
				h.cacheFlightMu.Lock()
				if h.cacheFlights[key] == call {
					delete(h.cacheFlights, key)
				}
				h.cacheFlightMu.Unlock()
				close(call.done)
			}()

			sem := h.buildSemaphore()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-buildCtx.Done():
				call.err = buildCtx.Err()
				return
			}
			if err := buildCtx.Err(); err != nil {
				call.err = err
				return
			}

			localHard := hard
			raw, err := func() (out []byte, err error) {
				defer func() {
					if r := recover(); r != nil {
						slog.Error("cache build panic", "err", r, "stack", string(debug.Stack()))
						err = fmt.Errorf("cache build panic")
					}
				}()
				payload, err := build(buildCtx)
				if err != nil {
					return nil, err
				}
				if cerr := buildCtx.Err(); cerr != nil {
					return nil, cerr
				}
				if _, skip := payload.(uncachedJSON); skip {
					localHard = 0
				}
				b, err := json.Marshal(payload)
				if err != nil {
					return nil, err
				}
				return b, nil
			}()
			if err == nil {
				if cerr := buildCtx.Err(); cerr != nil {
					err = cerr
				}
			}
			if err == nil && store != nil && localHard > 0 {
				softExp := time.Now().Add(soft)
				env := encodeCacheEnvelope(raw, softExp)
				if buildCtx.Err() == nil {
					if setErr := store.Set(buildCtx, key, env, localHard); setErr == nil {
						call.cacheable = true
						call.softExpires = softExp
					}
				}
			}
			call.raw = raw
			call.err = err
		}()
	}

	finishDone := func() ([]byte, cacheFetchMeta, error) {
		h.cacheFlightMu.Lock()
		call.waiters--
		h.cacheFlightMu.Unlock()
		if call.err != nil {
			return nil, cacheFetchMeta{}, call.err
		}
		return call.raw, cacheFetchMeta{
			fromCache:   false,
			stale:       false,
			cacheable:   call.cacheable,
			softExpires: call.softExpires,
		}, nil
	}

	select {
	case <-call.done:
		return finishDone()
	case <-call.buildCtx.Done():
		// Worker defers cancel() immediately after close(call.done); always
		// prioritize a completed result over buildCtx cancellation so normal
		// completions never race into returning context.Canceled.
		select {
		case <-call.done:
			return finishDone()
		default:
		}
		// Shared build budget expired (even if a non-cooperative step inside the
		// worker is still blocked): evict the wedged flight and fail fast.
		h.cacheFlightMu.Lock()
		call.waiters--
		if h.cacheFlights[key] == call {
			delete(h.cacheFlights, key)
		}
		h.cacheFlightMu.Unlock()
		return nil, cacheFetchMeta{}, call.buildCtx.Err()
	case <-ctx.Done():
		var toCancel context.CancelFunc
		h.cacheFlightMu.Lock()
		call.waiters--
		if call.waiters <= 0 {
			if h.cacheFlights[key] == call {
				delete(h.cacheFlights, key)
			}
			toCancel = call.cancel
		}
		h.cacheFlightMu.Unlock()
		if toCancel != nil {
			toCancel()
		}
		return nil, cacheFetchMeta{}, ctx.Err()
	}
}

// getOrBuildRaw fetches a cached raw JSON payload with soft/hard TTL SWR and
// singleflight cold builds. Cache failures/errors are never exposed as valid data.
func (h *Handler) getOrBuildRaw(ctx context.Context, key string, ttl time.Duration, build func(context.Context) (any, error)) ([]byte, bool, error) {
	raw, meta, err := h.getOrBuildRawWithMeta(ctx, h.cache, key, ttl, build)
	return raw, meta.fromCache, err
}

func (h *Handler) getOrBuildRawInStore(ctx context.Context, store cache.Store, key string, ttl time.Duration, build func(context.Context) (any, error)) ([]byte, bool, error) {
	raw, meta, err := h.getOrBuildRawWithMeta(ctx, store, key, ttl, build)
	return raw, meta.fromCache, err
}

func (h *Handler) getOrBuildRawWithMeta(ctx context.Context, store cache.Store, key string, ttl time.Duration, build func(context.Context) (any, error)) ([]byte, cacheFetchMeta, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	soft, hard := cacheTTLs(ttl)
	if store != nil && hard > 0 {
		if b, ok := store.Get(ctx, key); ok {
			raw, softAt, valid := decodeCacheEnvelope(b)
			if valid {
				stale := !softAt.IsZero() && time.Now().After(softAt)
				if stale {
					h.scheduleCacheRefreshInStore(ctx, store, key, soft, hard, build)
				}
				return raw, cacheFetchMeta{
					fromCache:   true,
					stale:       stale,
					cacheable:   !stale,
					softExpires: softAt,
				}, nil
			}
			// Corrupt/legacy envelope is a miss.
		}
	}
	raw, meta, err := h.buildWithFlightInStore(ctx, store, key, soft, hard, build)
	if err != nil {
		return nil, cacheFetchMeta{}, err
	}
	return raw, meta, nil
}

func (h *Handler) writeCachedJSON(c *gin.Context, key string, ttl time.Duration, build func(context.Context) (any, error)) {
	h.writeCachedJSONWithHook(c, key, ttl, nil, build)
}

func (h *Handler) writeCachedJSONCtx(c *gin.Context, ctx context.Context, key string, ttl time.Duration, build func(context.Context) (any, error)) {
	h.writeCachedJSONWithHookCtx(c, ctx, key, ttl, nil, build)
}

func (h *Handler) writeCachedJSONWithHook(c *gin.Context, key string, ttl time.Duration, beforeWrite func(raw []byte), build func(context.Context) (any, error)) {
	if c == nil || c.Request == nil {
		return
	}
	h.writeCachedJSONWithHookCtx(c, c.Request.Context(), key, ttl, beforeWrite, build)
}

func (h *Handler) writeCachedJSONWithHookCtx(c *gin.Context, ctx context.Context, key string, ttl time.Duration, beforeWrite func(raw []byte), build func(context.Context) (any, error)) {
	if c == nil || c.Request == nil {
		return
	}
	if ctx == nil {
		ctx = c.Request.Context()
	}
	raw, _, err := h.getOrBuildRaw(ctx, key, ttl, func(bctx context.Context) (any, error) {
		return build(bctx)
	})
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if beforeWrite != nil {
		beforeWrite(raw)
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

// writeDirectJSON runs a cache-bypassing build with the request context.
func (h *Handler) writeDirectJSON(c *gin.Context, ctx context.Context, beforeWrite func(raw []byte), build func(context.Context) (any, error)) {
	if c == nil || c.Request == nil {
		return
	}
	if ctx == nil {
		ctx = c.Request.Context()
	}
	payload, err := build(ctx)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if cerr := ctx.Err(); cerr != nil {
		jsonErr(c, http.StatusInternalServerError, cerr.Error())
		return
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if beforeWrite != nil {
		beforeWrite(raw)
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

// handleCachedJSON resolves key errors by bypassing the shared cache so a failed
// revision read never silently collapses to a fixed revision.
func (h *Handler) handleCachedJSON(c *gin.Context, ctx context.Context, key string, kerr error, ttl time.Duration, beforeWrite func(raw []byte), build func(context.Context) (any, error)) {
	h.handleCachedJSONStore(c, ctx, h.cache, key, kerr, ttl, beforeWrite, build)
}

func (h *Handler) handleCachedJSONStore(c *gin.Context, ctx context.Context, store cache.Store, key string, kerr error, ttl time.Duration, beforeWrite func(raw []byte), build func(context.Context) (any, error)) {
	if kerr != nil {
		h.writeDirectJSON(c, ctx, beforeWrite, build)
		return
	}
	if c == nil || c.Request == nil {
		return
	}
	if ctx == nil {
		ctx = c.Request.Context()
	}
	raw, _, err := h.getOrBuildRawInStore(ctx, store, key, ttl, func(bctx context.Context) (any, error) {
		return build(bctx)
	})
	if err != nil {
		jsonErr(c, http.StatusInternalServerError, err.Error())
		return
	}
	if beforeWrite != nil {
		beforeWrite(raw)
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", raw)
}

// buildUserViewsItems lists the user's libraries. filterSidebar applies the
// per-user "sidebar" section toggles, used by the IncludeHidden views call the
// web sidebar makes; /library/mediafolders keeps every visible library.
func (h *Handler) buildUserViewsItems(ctx context.Context, p *auth.Principal, visibleIDs []string, includeHidden bool, filterSidebar bool) ([]map[string]any, error) {
	uid := ""
	if p != nil && p.User != nil {
		uid = p.User.ID
	}
	snap, err := h.buildViewsConfigSnapshot(ctx, p, uid, visibleIDs)
	if err != nil {
		return nil, err
	}
	return h.buildUserViewsItemsWithSnapshot(ctx, p, visibleIDs, includeHidden, filterSidebar, snap)
}

func (h *Handler) buildUserViewsItemsWithSnapshot(ctx context.Context, p *auth.Principal, visibleIDs []string, includeHidden bool, filterSidebar bool, snap *viewsConfigSnapshot) ([]map[string]any, error) {
	if len(visibleIDs) == 0 {
		return []map[string]any{}, nil
	}
	if snap == nil {
		return nil, fmt.Errorf("views config snapshot missing")
	}
	myMediaExc := idSliceToSet(snap.MyMediaExcludes)
	sidebarExc := idSliceToSet(snap.SidebarExcludes)

	filteredIDs := visibleIDs
	switch {
	case filterSidebar:
		filteredIDs = snap.filterLibraryIDs(visibleIDs, "sidebar")
	case !includeHidden:
		filteredIDs = snap.filterLibraryIDs(visibleIDs, "mymedia")
	}

	var items []map[string]any
	if len(filteredIDs) > 0 {
		var libs []model.Library
		if err := h.db.Read().WithContext(ctx).Where("id IN ?", filteredIDs).Order("sort_order ASC, name ASC").Find(&libs).Error; err != nil {
			return nil, err
		}
		var verr error
		items, verr = h.libraryViewsDTOs(ctx, libs, p)
		if verr != nil {
			return nil, verr
		}
	} else {
		items = []map[string]any{}
	}

	var vlibs []model.VirtualLibrary
	if err := h.db.Read().WithContext(ctx).Where("enabled = ?", true).Order("sort_order ASC, name ASC").Find(&vlibs).Error; err != nil {
		return nil, err
	}
	for i := range vlibs {
		if filterSidebar && sidebarExc[vlibs[i].ID] {
			continue
		}
		if !includeHidden && myMediaExc[vlibs[i].ID] {
			continue
		}
		items = append(items, h.virtualLibraryViewDTOCtx(ctx, &vlibs[i], p))
	}

	sortViewsByOrderedViews(items, snap.OrderedViews)
	return items, nil
}

func (h *Handler) buildLatestDTOs(r *http.Request, p *auth.Principal, visibleIDs []string, parentID string, limit int) []map[string]any {
	out, _ := h.buildLatestDTOsWithMaskE(r, p, visibleIDs, parentID, limit, nil, "", dtoFieldsBasic())
	return out
}

func (h *Handler) buildLatestDTOsWithOpts(r *http.Request, p *auth.Principal, visibleIDs []string, parentID string, limit int, includeTypes []string, isPlayed string, detail bool) []map[string]any {
	mask := dtoFieldsBasic()
	if detail {
		mask = dtoFieldsFull()
	}
	out, _ := h.buildLatestDTOsWithMaskE(r, p, visibleIDs, parentID, limit, includeTypes, isPlayed, mask)
	return out
}

func (h *Handler) buildLatestDTOsWithMask(r *http.Request, p *auth.Principal, visibleIDs []string, parentID string, limit int, includeTypes []string, isPlayed string, mask dtoFieldMask) []map[string]any {
	out, _ := h.buildLatestDTOsWithMaskE(r, p, visibleIDs, parentID, limit, includeTypes, isPlayed, mask)
	return out
}

func (h *Handler) buildLatestDTOsWithMaskE(r *http.Request, p *auth.Principal, visibleIDs []string, parentID string, limit int, includeTypes []string, isPlayed string, mask dtoFieldMask) ([]map[string]any, error) {
	if len(visibleIDs) == 0 {
		return []map[string]any{}, nil
	}
	effectiveIDs := visibleIDs
	if parentID == "" || parentID == "root" {
		var err error
		effectiveIDs, err = h.filterLibraryIDsForSectionCtx(r.Context(), p, visibleIDs, "latest")
		if err != nil {
			return nil, err
		}
		if len(effectiveIDs) == 0 {
			return []map[string]any{}, nil
		}
	}
	rawTypes := normalizeItemTypes(includeTypes)
	types := make([]string, 0, len(rawTypes))
	seenTypes := make(map[string]bool, len(rawTypes))
	for _, t := range rawTypes {
		if t != "" && !seenTypes[t] {
			seenTypes[t] = true
			types = append(types, t)
		}
	}
	if len(types) == 0 {
		types = []string{"Movie", "Series"}
	}
	hidePlayed := false
	if p != nil && p.User != nil {
		if isPlayed == "" {
			cfg, err := h.loadUserConfigCtx(r.Context(), p.User.ID)
			if err != nil {
				return nil, err
			}
			hidePlayed = cfg.HidePlayedInLatest
		}
	}
	wantSeries := containsCI(types, "Series")
	queryNeedsSeries := func(singleType string) bool {
		if singleType != "" {
			return strings.EqualFold(singleType, "Series")
		}
		return wantSeries
	}
	queryOrderFor := func(singleType string) string {
		if queryNeedsSeries(singleType) {
			return "COALESCE(ep_latest.max_added_at, items.added_at) DESC, items.id ASC"
		}
		return "items.added_at DESC, items.id ASC"
	}
	buildQuery := func(libIDs []string, singleLib, singleType string) *gorm.DB {
		q := h.db.Read().WithContext(r.Context()).Model(&model.Item{}).
			Where("items.soft_deleted_at IS NULL")
		if singleLib != "" {
			q = q.Where("items.library_id = ?", singleLib)
		} else {
			q = q.Where("items.library_id IN ?", libIDs)
		}
		if singleType != "" {
			q = q.Where("items.type = ?", singleType)
		} else if len(types) == 1 {
			q = q.Where("items.type = ?", types[0])
		} else {
			q = q.Where("items.type IN ?", types)
		}
		if parentID != "" && parentID != "root" && !strings.HasPrefix(parentID, "vlib-") {
			q = q.Where("items.library_id = ?", parentID)
		}
		if p != nil && p.User != nil {
			if strings.EqualFold(isPlayed, "false") || hidePlayed {
				q = q.Where("NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.played = ?)", p.User.ID, true)
			} else if strings.EqualFold(isPlayed, "true") {
				q = q.Where("EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.played = ?)", p.User.ID, true)
			}
		}
		if queryNeedsSeries(singleType) {
			q = q.Select("items.*")
			if singleLib != "" {
				q = q.Joins("LEFT JOIN (SELECT series_id, MAX(added_at) AS max_added_at FROM items WHERE library_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL GROUP BY series_id) AS ep_latest ON ep_latest.series_id = items.id", singleLib)
			} else if parentID != "" && parentID != "root" && !strings.HasPrefix(parentID, "vlib-") {
				q = q.Joins("LEFT JOIN (SELECT series_id, MAX(added_at) AS max_added_at FROM items WHERE library_id = ? AND type = 'Episode' AND soft_deleted_at IS NULL GROUP BY series_id) AS ep_latest ON ep_latest.series_id = items.id", parentID)
			} else {
				q = q.Joins("LEFT JOIN (SELECT series_id, MAX(added_at) AS max_added_at FROM items WHERE library_id IN ? AND type = 'Episode' AND soft_deleted_at IS NULL GROUP BY series_id) AS ep_latest ON ep_latest.series_id = items.id", libIDs)
			}
		}
		return q
	}
	// Resolve exact target libraries for per-(library, type) equality queries so
	// SQLite/PostgreSQL uses idx_items_browse_added for non-Series types instead of
	// scanning thousands of newer episodes through idx_items_lib_added_pick.
	var targetLibs []string
	if parentID != "" && parentID != "root" && !strings.HasPrefix(parentID, "vlib-") {
		for _, id := range effectiveIDs {
			if id == parentID {
				targetLibs = []string{parentID}
				break
			}
		}
		if len(targetLibs) == 0 {
			return []map[string]any{}, nil
		}
	} else {
		targetLibs = effectiveIDs
	}
	var rows []model.Item
	usePerLibType := len(types) <= 4 && len(targetLibs)*len(types) <= 32 && (len(targetLibs) > 1 || len(types) > 1)
	if usePerLibType {
		for _, libID := range targetLibs {
			for _, typ := range types {
				var part []model.Item
				if err := buildQuery(nil, libID, typ).Order(queryOrderFor(typ)).Limit(limit).Find(&part).Error; err != nil {
					return nil, err
				}
				rows = append(rows, part...)
			}
		}
		seriesMaxAdded := make(map[string]time.Time)
		if wantSeries {
			var seriesIDs []string
			for _, row := range rows {
				if row.Type == "Series" {
					seriesIDs = append(seriesIDs, row.ID)
				}
			}
			if len(seriesIDs) > 0 {
				type epLatestRow struct {
					SeriesID string
					AddedAt  time.Time
				}
				var epRows []epLatestRow
				if err := h.db.Read().WithContext(r.Context()).
					Table("items").
					Select("series_id, added_at").
					Where("series_id IN ? AND type = 'Episode' AND soft_deleted_at IS NULL", seriesIDs).
					Find(&epRows).Error; err != nil {
					return nil, err
				}
				for _, er := range epRows {
					if er.AddedAt.IsZero() {
						continue
					}
					if cur, ok := seriesMaxAdded[er.SeriesID]; !ok || er.AddedAt.After(cur) {
						seriesMaxAdded[er.SeriesID] = er.AddedAt
					}
				}
			}
		}
		effectiveAddedAt := func(it model.Item) time.Time {
			if it.Type == "Series" {
				if t, ok := seriesMaxAdded[it.ID]; ok && !t.IsZero() {
					return t
				}
			}
			return it.AddedAt
		}
		sort.SliceStable(rows, func(i, j int) bool {
			ti := effectiveAddedAt(rows[i])
			tj := effectiveAddedAt(rows[j])
			if !ti.Equal(tj) {
				return ti.After(tj)
			}
			return rows[i].ID < rows[j].ID
		})
		if len(rows) > limit {
			rows = rows[:limit]
		}
	} else {
		singleLib := ""
		if len(targetLibs) == 1 {
			singleLib = targetLibs[0]
		}
		singleType := ""
		if len(types) == 1 {
			singleType = types[0]
		}
		if err := buildQuery(targetLibs, singleLib, singleType).Order(queryOrderFor(singleType)).Limit(limit).Find(&rows).Error; err != nil {
			return nil, err
		}
	}
	return h.itemsToDTOsWithMaskErr(r, p, rows, mask)
}

type resumeQueryOpts struct {
	ParentID     string
	IncludeTypes []string
	ExcludeTypes []string
	MediaTypes   []string
	StartIndex   int
	Limit        int
	Detail       bool
	Mask         dtoFieldMask
	HasMask      bool
	// SkipNextUp keeps the legacy behavior for callers that explicitly want
	// only in-progress rows (e.g. the WebHome endpoint, which renders a
	// separate Next Up rail).
	SkipNextUp bool
}

func (h *Handler) buildResumeDTOs(r *http.Request, p *auth.Principal, visibleIDs []string, limit int) []map[string]any {
	out, _, _ := h.buildResumeDTOsWithOptsE(r, p, visibleIDs, resumeQueryOpts{Limit: limit})
	return out
}

func (h *Handler) buildResumeDTOsPaged(r *http.Request, p *auth.Principal, visibleIDs []string, parentID string, startIndex, limit int, detail bool) ([]map[string]any, int64) {
	out, total, _ := h.buildResumeDTOsWithOptsE(r, p, visibleIDs, resumeQueryOpts{
		ParentID:   parentID,
		StartIndex: startIndex,
		Limit:      limit,
		Detail:     detail,
	})
	return out, total
}

func (h *Handler) buildResumeDTOsWithOpts(r *http.Request, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts) ([]map[string]any, int64) {
	out, total, _ := h.buildResumeDTOsWithOptsE(r, p, visibleIDs, opts)
	return out, total
}

func (h *Handler) buildResumeDTOsWithOptsE(r *http.Request, p *auth.Principal, visibleIDs []string, opts resumeQueryOpts) ([]map[string]any, int64, error) {
	if p == nil || p.User == nil || len(visibleIDs) == 0 {
		return []map[string]any{}, 0, nil
	}
	if len(opts.MediaTypes) > 0 && !containsCI(opts.MediaTypes, "Video") {
		return []map[string]any{}, 0, nil
	}
	effectiveIDs := visibleIDs
	if opts.ParentID == "" || opts.ParentID == "root" {
		var err error
		effectiveIDs, err = h.filterLibraryIDsForSectionCtx(r.Context(), p, visibleIDs, "resume")
		if err != nil {
			return nil, 0, err
		}
		if len(effectiveIDs) == 0 {
			return []map[string]any{}, 0, nil
		}
	}
	if !opts.SkipNextUp {
		return h.buildResumeDTOsMergedE(r, p, effectiveIDs, opts)
	}
	base := h.db.Read().WithContext(r.Context()).Table("user_data").
		Joins("CROSS JOIN items").
		Where("user_data.item_id = items.id").
		Where("items.soft_deleted_at IS NULL AND items.library_id IN ?", effectiveIDs).
		Where("user_data.user_id = ? AND user_data.position_ticks > 0 AND user_data.played = ? AND user_data.hide_from_resume = ?", p.User.ID, false, false)
	if opts.ParentID != "" && opts.ParentID != "root" && !strings.HasPrefix(opts.ParentID, "vlib-") {
		base = base.Where("(items.library_id = ? OR items.parent_id = ? OR items.series_id = ?)", opts.ParentID, opts.ParentID, opts.ParentID)
	}
	if len(opts.MediaTypes) > 0 {
		base = base.Where("items.type IN ?", []string{"Movie", "Episode"})
	}
	if inc := normalizeItemTypes(opts.IncludeTypes); len(inc) > 0 {
		base = base.Where("items.type IN ?", inc)
	}
	if exc := normalizeItemTypes(opts.ExcludeTypes); len(exc) > 0 {
		base = base.Where("items.type NOT IN ?", exc)
	}
	type resumeCandidate struct {
		ID                 string
		Type               string
		SeriesID           string
		SeasonID           string
		SeasonSeriesID     string
		PositionTicks      int64
		RuntimeTicks       int64
		SourceDurationSecs float64
	}
	var candidates []resumeCandidate
	if err := base.Session(&gorm.Session{}).
		Select("items.id, items.type, items.series_id, items.season_id, COALESCE(season_parent.series_id, '') AS season_series_id, user_data.position_ticks, items.runtime_ticks, COALESCE((SELECT MAX(ms.duration_secs) FROM media_sources ms WHERE ms.item_id = items.id AND ms.duration_secs > 0), 0) AS source_duration_secs").
		Joins("LEFT JOIN items AS season_parent ON season_parent.id = items.season_id AND items.type = 'Episode' AND items.series_id = ''").
		Order("COALESCE(user_data.last_played_at, user_data.updated_at) DESC, user_data.updated_at DESC, items.season_num DESC, items.episode_num DESC, items.id ASC").
		Scan(&candidates).Error; err != nil {
		return nil, 0, err
	}
	thresholds := h.resumeThresholdsCtx(dtoCtx(r))
	seenSeries := make(map[string]bool, len(candidates))
	winnerIDs := make([]string, 0, len(candidates))
	for _, cand := range candidates {
		rt := cand.RuntimeTicks
		if rt <= 0 && cand.SourceDurationSecs > 0 {
			rt = int64(cand.SourceDurationSecs * 1e7)
		}
		if !isPositionResumable(cand.PositionTicks, rt, thresholds) {
			continue
		}
		if cand.Type == "Episode" {
			seriesKey := cand.SeriesID
			if seriesKey == "" {
				seriesKey = cand.SeasonSeriesID
			}
			if seriesKey == "" && cand.SeasonID != "" {
				seriesKey = "season:" + cand.SeasonID
			}
			if seriesKey != "" {
				if seenSeries[seriesKey] {
					continue
				}
				seenSeries[seriesKey] = true
			}
		}
		winnerIDs = append(winnerIDs, cand.ID)
	}

	total := int64(len(winnerIDs))
	if opts.StartIndex >= len(winnerIDs) || opts.Limit <= 0 {
		return []map[string]any{}, total, nil
	}
	end := opts.StartIndex + opts.Limit
	if end > len(winnerIDs) {
		end = len(winnerIDs)
	}
	pageIDs := winnerIDs[opts.StartIndex:end]
	effAllowed := make(map[string]bool, len(effectiveIDs))
	for _, id := range effectiveIDs {
		effAllowed[id] = true
	}
	var fetched []model.Item
	if err := h.db.Read().WithContext(r.Context()).Where("id IN ?", pageIDs).Find(&fetched).Error; err != nil {
		return nil, 0, err
	}
	byID := make(map[string]model.Item, len(fetched))
	for _, it := range fetched {
		byID[it.ID] = it
	}
	rows := make([]model.Item, 0, len(pageIDs))
	for _, id := range pageIDs {
		if it, ok := byID[id]; ok && it.SoftDeletedAt == nil && effAllowed[it.LibraryID] {
			rows = append(rows, it)
		}
	}
	if len(rows) != len(pageIDs) {
		return nil, 0, fmt.Errorf("resume page snapshot changed")
	}

	var dtos []map[string]any
	var derr error
	if opts.HasMask {
		dtos, derr = h.itemsToDTOsWithMaskErr(r, p, rows, opts.Mask)
	} else {
		dtos, derr = h.itemsToDTOsErr(r, p, rows, opts.Detail)
	}
	if derr != nil {
		return nil, 0, derr
	}
	attachResumeSeriesArtwork(dtos)
	return dtos, total, nil
}

func (h *Handler) buildNextUpDTOs(r *http.Request, p *auth.Principal, visibleIDs []string, limit int) []map[string]any {
	out, _ := h.buildNextUpDTOsPagedMask(r, p, visibleIDs, "", "", 0, limit, dtoFieldsBasic())
	return out
}

func (h *Handler) buildNextUpDTOsPaged(r *http.Request, p *auth.Principal, visibleIDs []string, parentID, seriesID string, startIndex, limit int, detail bool) ([]map[string]any, int) {
	mask := dtoFieldsBasic()
	if detail {
		mask = dtoFieldsFull()
	}
	return h.buildNextUpDTOsPagedMask(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask)
}

func (h *Handler) buildNextUpDTOsPagedMaskLegacy(r *http.Request, p *auth.Principal, visibleIDs []string, parentID, seriesID string, startIndex, limit int, mask dtoFieldMask) ([]map[string]any, int) {
	out, total, _ := h.buildNextUpDTOsPagedMaskLegacyE(r, p, visibleIDs, parentID, seriesID, startIndex, limit, mask)
	return out, total
}

func (h *Handler) buildNextUpDTOsPagedMaskLegacyE(r *http.Request, p *auth.Principal, visibleIDs []string, parentID, seriesID string, startIndex, limit int, mask dtoFieldMask) ([]map[string]any, int, error) {
	if p == nil || p.User == nil || len(visibleIDs) == 0 {
		return []map[string]any{}, 0, nil
	}
	ctx := context.Background()
	if r != nil {
		ctx = r.Context()
	}
	effectiveIDs := visibleIDs
	if (parentID == "" || parentID == "root") && seriesID == "" {
		var err error
		effectiveIDs, err = h.filterLibraryIDsForSectionCtx(r.Context(), p, visibleIDs, "nextup")
		if err != nil {
			return nil, 0, err
		}
		if len(effectiveIDs) == 0 {
			return []map[string]any{}, 0, nil
		}
	}
	type playedEpRow struct {
		SeriesID   string
		SeasonNum  int
		EpisodeNum int
	}
	q := h.db.Read().WithContext(ctx).Table("user_data").
		Joins("CROSS JOIN items").
		Where("user_data.item_id = items.id").
		Select("items.series_id, items.season_num, items.episode_num").
		Where("items.soft_deleted_at IS NULL AND items.type = ? AND items.library_id IN ?", "Episode", effectiveIDs).
		Where("user_data.user_id = ? AND user_data.played = ?", p.User.ID, true)
	if parentID != "" && parentID != "root" && !strings.HasPrefix(parentID, "vlib-") {
		q = q.Where("items.library_id = ?", parentID)
	}
	if seriesID != "" {
		q = q.Where("items.series_id = ?", seriesID)
	}
	var playedEps []playedEpRow
	if err := q.Order("COALESCE(user_data.last_played_at, user_data.updated_at) DESC, user_data.updated_at DESC, user_data.item_id DESC").Limit(200).Scan(&playedEps).Error; err != nil {
		return nil, 0, err
	}

	type seriesCursor struct {
		seriesID   string
		seasonNum  int
		episodeNum int
	}
	seenSeries := make(map[string]bool, len(playedEps))
	orderedSeries := make([]seriesCursor, 0, len(playedEps))
	seriesIDs := make([]string, 0, len(playedEps))
	for _, ep := range playedEps {
		if ep.SeriesID == "" || seenSeries[ep.SeriesID] {
			continue
		}
		seenSeries[ep.SeriesID] = true
		orderedSeries = append(orderedSeries, seriesCursor{
			seriesID:   ep.SeriesID,
			seasonNum:  ep.SeasonNum,
			episodeNum: ep.EpisodeNum,
		})
		seriesIDs = append(seriesIDs, ep.SeriesID)
	}
	if len(seriesIDs) == 0 {
		return []map[string]any{}, 0, nil
	}

	var candidates []model.Item
	if err := h.db.Read().WithContext(ctx).Model(&model.Item{}).
		Where("items.series_id IN ? AND items.type = ? AND items.soft_deleted_at IS NULL AND items.library_id IN ?", seriesIDs, "Episode", effectiveIDs).
		Where("NOT EXISTS (SELECT 1 FROM user_data ud WHERE ud.user_id = ? AND ud.item_id = items.id AND ud.played = ?)", p.User.ID, true).
		Order("items.series_id ASC, items.season_num ASC, items.episode_num ASC, items.id ASC").
		Find(&candidates).Error; err != nil {
		return nil, 0, err
	}

	candsBySeries := make(map[string][]model.Item, len(seriesIDs))
	for _, c := range candidates {
		candsBySeries[c.SeriesID] = append(candsBySeries[c.SeriesID], c)
	}

	allNext := make([]model.Item, 0, len(orderedSeries))
	for _, sc := range orderedSeries {
		for _, cand := range candsBySeries[sc.seriesID] {
			if cand.SeasonNum > sc.seasonNum || (cand.SeasonNum == sc.seasonNum && cand.EpisodeNum > sc.episodeNum) {
				allNext = append(allNext, cand)
				break
			}
		}
	}
	total := len(allNext)
	if startIndex >= total || limit <= 0 {
		return []map[string]any{}, total, nil
	}
	end := startIndex + limit
	if end > total {
		end = total
	}
	dtos, derr := h.itemsToDTOsWithMaskErr(r, p, allNext[startIndex:end], mask)
	if derr != nil {
		return nil, 0, derr
	}
	return dtos, total, nil
}

func (h *Handler) buildCounts(ctx context.Context, visibleIDs []string) (map[string]int64, error) {
	counts := map[string]int64{
		"MovieCount":      0,
		"SeriesCount":     0,
		"EpisodeCount":    0,
		"GameCount":       0,
		"ArtistCount":     0,
		"ProgramCount":    0,
		"GameSystemCount": 0,
		"TrailerCount":    0,
		"SongCount":       0,
		"AlbumCount":      0,
		"MusicVideoCount": 0,
		"BoxSetCount":     0,
		"BookCount":       0,
		"ItemCount":       0,
	}
	if len(visibleIDs) == 0 {
		return counts, nil
	}
	type cntRow struct {
		Type string
		Cnt  int64
	}
	var rows []cntRow
	if err := h.db.Read().WithContext(ctx).Table("items").
		Select("type, COUNT(*) AS cnt").
		Where("library_id IN ? AND soft_deleted_at IS NULL AND type IN ?", visibleIDs, []string{"Movie", "Series", "Episode", "BoxSet"}).
		Group("type").
		Scan(&rows).Error; err != nil {
		return nil, err
	}
	var total int64
	for _, r := range rows {
		switch r.Type {
		case "Movie":
			counts["MovieCount"] = r.Cnt
			total += r.Cnt
		case "Series":
			counts["SeriesCount"] = r.Cnt
			total += r.Cnt
		case "Episode":
			counts["EpisodeCount"] = r.Cnt
			total += r.Cnt
		case "BoxSet":
			counts["BoxSetCount"] = r.Cnt
			total += r.Cnt
		}
	}
	counts["ItemCount"] = total
	return counts, nil
}

// WebHome is the backwards-compatible aggregate endpoint for the Web SPA
// homepage. Components are cached independently and built concurrently.
func (h *Handler) WebHome(c *gin.Context) {
	h.serveWebHome(c)
}
