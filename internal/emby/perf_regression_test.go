package emby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/cache"
	"emby-lite/internal/model"
	"emby-lite/internal/playback"
	"emby-lite/internal/strm302"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm/logger"
)

type sqlCountLogger struct {
	count atomic.Int64
}

func (l *sqlCountLogger) LogMode(logger.LogLevel) logger.Interface { return l }
func (l *sqlCountLogger) Info(context.Context, string, ...any)     {}
func (l *sqlCountLogger) Warn(context.Context, string, ...any)     {}
func (l *sqlCountLogger) Error(context.Context, string, ...any)    {}
func (l *sqlCountLogger) Trace(context.Context, time.Time, func() (string, int64), error) {
	l.count.Add(1)
}

type fakeRedisStore struct {
	*cache.MemoryStore
	sets atomic.Int64
}

func (f *fakeRedisStore) BackendName() string { return "redis" }
func (f *fakeRedisStore) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	f.sets.Add(1)
	return f.MemoryStore.Set(ctx, key, value, ttl)
}

func TestPerfGetSettingNegativeCacheAndInvalidation(t *testing.T) {
	_, db, _, _, _ := setupProgressTestHandler(t)
	cl := &sqlCountLogger{}
	db.ReadGorm.Logger = cl
	db.Gorm.Logger = cl

	// First miss hits DB once; subsequent reads within TTL must hit negative cache (0 SQL).
	if got := db.GetSetting("missing_perf_key", "def"); got != "def" {
		t.Fatalf("first read got=%q want def", got)
	}
	if cl.count.Load() != 1 {
		t.Fatalf("first miss sql=%d want 1", cl.count.Load())
	}
	for i := 0; i < 10; i++ {
		if got := db.GetSetting("missing_perf_key", "def"); got != "def" {
			t.Fatalf("cached miss got=%q want def", got)
		}
	}
	if cl.count.Load() != 1 {
		t.Fatalf("negative cache did not absorb repeated misses: sql=%d want 1", cl.count.Load())
	}
	// SetSetting must immediately clear the negative cache entry.
	if err := db.SetSetting("missing_perf_key", "live-val", false); err != nil {
		t.Fatal(err)
	}
	if got := db.GetSetting("missing_perf_key", "def"); got != "live-val" {
		t.Fatalf("after SetSetting got=%q want live-val", got)
	}
}

func TestPerfCredentialScopedMediaSourcesCacheAndRedisIsolation(t *testing.T) {
	h, db, p1, lib1, _ := setupProgressTestHandler(t)
	h.playback = playback.NewService(db, h.auth, h.cfg)
	// Swap in a fake redis store to verify credential-bearing MediaSources
	// payloads are cached in process-local memory and NEVER written to Redis.
	redisStore := &fakeRedisStore{MemoryStore: cache.NewMemoryStore(256)}
	defer redisStore.Close()
	h.cache = redisStore
	defer func() {
		if h.credCache != nil {
			_ = h.credCache.Close()
		}
	}()

	now := time.Now().UTC()
	mov := mkItem(t, db, model.Item{ID: "cred-perf-mov", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Cred Movie", RuntimeTicks: 3600 * 1e7, AddedAt: now})
	if err := db.Gorm.Create(&model.MediaSource{ID: "src-cred-perf", ItemID: mov.ID, SourceType: "local", Path: "/media/cred.mkv", Container: "mkv"}).Error; err != nil {
		t.Fatal(err)
	}

	p1.Token = "tok-user-one-secret"
	p2 := &auth.Principal{
		User:   p1.User,
		Token:  "tok-user-two-secret",
		Policy: p1.Policy,
	}

	r := gin.New()
	var activeP *auth.Principal
	r.Use(func(c *gin.Context) {
		c.Set(principalCtxKey, activeP)
		c.Next()
	})
	r.GET("/emby/Users/:userId/Items/Latest", h.GetLatest)

	cl := &sqlCountLogger{}
	db.ReadGorm.Logger = cl

	doReq := func(pr *auth.Principal) (string, int64) {
		activeP = pr
		cl.count.Store(0)
		req := httptest.NewRequest(http.MethodGet, "/emby/Users/"+p1.User.ID+"/Items/Latest?Fields=MediaSources&Limit=10", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		return rec.Body.String(), cl.count.Load()
	}

	// Cold build for token 1.
	body1, sql1Cold := doReq(p1)
	if !strings.Contains(body1, p1.Token) || strings.Contains(body1, p2.Token) {
		t.Fatalf("p1 cold token mismatch: %s", body1)
	}
	// Warm hit for token 1: must hit local credCache (much fewer SQL queries than cold).
	body1Warm, sql1Warm := doReq(p1)
	if body1Warm != body1 {
		t.Fatalf("p1 warm body mismatch")
	}
	if sql1Warm >= sql1Cold {
		t.Fatalf("p1 MediaSources did not hit cache: warm sql=%d cold sql=%d", sql1Warm, sql1Cold)
	}
	// Different token (p2) must NEVER receive p1's cached token.
	body2, _ := doReq(p2)
	if !strings.Contains(body2, p2.Token) || strings.Contains(body2, p1.Token) {
		t.Fatalf("p2 cross-credential leak: %s", body2)
	}
	// Warm hit for token 2 also hits cache.
	body2Warm, sql2Warm := doReq(p2)
	if body2Warm != body2 || sql2Warm >= sql1Cold {
		t.Fatalf("p2 MediaSources warm did not hit cache: warm sql=%d cold sql=%d", sql2Warm, sql1Cold)
	}
	// Redis store must have received ZERO credential-bearing writes.
	if redisStore.sets.Load() != 0 {
		t.Fatalf("credential-bearing MediaSources payload was written to external Redis store: sets=%d", redisStore.sets.Load())
	}
}

func TestPerfCacheEnvelopeCRC32AndNextCursorFast(t *testing.T) {
	raw, _ := json.Marshal(gin.H{
		"Items":            []gin.H{{"Id": "a", "Name": `weird "NextCursor":"fake"`}},
		"TotalRecordCount": 100,
		"StartIndex":       0,
		"NextCursor":       "cur_real_123",
		"HasMore":          true,
	})
	if got := extractNextCursorFast(raw); got != "cur_real_123" {
		t.Fatalf("extractNextCursorFast got=%q want cur_real_123", got)
	}

	env := encodeCacheEnvelope(raw, time.Now().Add(time.Minute))
	decoded, _, ok := decodeCacheEnvelope(env)
	if !ok || string(decoded) != string(raw) {
		t.Fatalf("valid envelope failed decode: ok=%v", ok)
	}
	// Flip one bit in payload -> CRC32 must reject.
	corrupted := append([]byte(nil), env...)
	corrupted[len(corrupted)-2] ^= 0x01
	if _, _, ok := decodeCacheEnvelope(corrupted); ok {
		t.Fatal("corrupted cache envelope was accepted")
	}
}

func TestPerfEnsureUserStateCleanFastPathSingleSQL(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	ser := mkItem(t, db, model.Item{ID: "fp-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "FP", IsFolder: true})
	se := mkItem(t, db, model.Item{ID: "fp-sn", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	ep := mkItem(t, db, model.Item{ID: "fp-e1", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	now := time.Now().UTC()
	mkUD(t, db, uid, ep.ID, true, 0, &now, now, false)

	ctx := context.Background()
	if err := h.progress.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	// Prime settings negative cache so LoadRule itself does 0 SQL.
	_ = h.progress.EnsureUserState(ctx, uid)

	cl := &sqlCountLogger{}
	db.ReadGorm.Logger = cl
	if err := h.progress.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	if cl.count.Load() != 1 {
		t.Fatalf("clean EnsureUserState ran %d SQL queries, want 1", cl.count.Load())
	}
}

func TestPerfSTRMClientBlacklistIsolatesMediaSourcesCache(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	h.playback = playback.NewService(db, h.auth, h.cfg)
	strmMgr := strm302.NewManager(db, h.cache)
	_, err := strmMgr.SavePublicConfig(context.Background(), strm302.PublicConfig{
		Enabled:         true,
		ClientBlacklist: "ExemptPlayer",
		Rules: []strm302.PublicRule{
			{
				ID:        "r-secret",
				Name:      "Secret Upstream",
				Enabled:   true,
				MatchType:    "prefix",
				MatchPattern: "https://secret.upstream.internal/",
				Mode:         strm302.ModeHTTPFollow,
			},
		},
	})
	if err != nil {
		t.Fatalf("save strm302 config: %v", err)
	}
	h.playback.SetSTRM302(strmMgr)

	now := time.Now().UTC()
	mov := mkItem(t, db, model.Item{ID: "strm-iso-mov", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "STRM Movie", RuntimeTicks: 3600 * 1e7, AddedAt: now})
	if err := db.Gorm.Create(&model.MediaSource{
		ID:         "src-strm-iso",
		ItemID:     mov.ID,
		SourceType: "strm",
		Path:       "/media/strm-iso.strm",
		StrmURL:    "https://secret.upstream.internal/private-token/movie.mkv",
		Container:  "mkv",
	}).Error; err != nil {
		t.Fatal(err)
	}

	p.Token = "shared-same-token"
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(principalCtxKey, p)
		c.Next()
	})
	r.GET("/emby/Users/:userId/Items/Latest", h.GetLatest)

	callWithClient := func(client string) string {
		req := httptest.NewRequest(http.MethodGet, "/emby/Users/"+p.User.ID+"/Items/Latest?Fields=MediaSources&Limit=10", nil)
		req.Header.Set("X-Emby-Client", client)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("client=%s status=%d body=%s", client, rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// Exempt client sees raw upstream URL; non-exempt client sharing the exact
	// same token MUST NOT receive the cached raw upstream URL!
	exemptBody := callWithClient("ExemptPlayer")
	if !strings.Contains(exemptBody, "https://secret.upstream.internal/private-token/movie.mkv") {
		t.Fatalf("exempt client missing raw upstream URL: %s", exemptBody)
	}
	normalBody := callWithClient("NormalPlayer")
	if strings.Contains(normalBody, "secret.upstream.internal") {
		t.Fatalf("non-exempt client received leaked raw upstream URL from cache: %s", normalBody)
	}
	// Reverse order: warm NormalPlayer first, ExemptPlayer still gets raw URL.
	db.BumpLibraryRevision()
	normalBody2 := callWithClient("NormalPlayer")
	if strings.Contains(normalBody2, "secret.upstream.internal") {
		t.Fatalf("normal client got raw URL in reverse order: %s", normalBody2)
	}
	exemptBody2 := callWithClient("ExemptPlayer")
	if !strings.Contains(exemptBody2, "https://secret.upstream.internal/private-token/movie.mkv") {
		t.Fatalf("exempt client got intercepted URL from cache in reverse order: %s", exemptBody2)
	}
}

func TestPerfLatestDeduplicatesRepeatedTypes(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	now := time.Now().UTC()
	mkItem(t, db, model.Item{ID: "dup-m1", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "M1", AddedAt: now})
	mkItem(t, db, model.Item{ID: "dup-m2", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "M2", AddedAt: now.Add(-time.Minute)})
	mkItem(t, db, model.Item{ID: "dup-s1", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "S1", AddedAt: now.Add(-2 * time.Minute)})

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	out, err := h.buildLatestDTOsWithMaskE(req, p, []string{lib1}, "", 4, []string{"Movie", "movie", "Series"}, "", dtoFieldsBasic())
	if err != nil {
		t.Fatal(err)
	}
	if len(out) != 3 {
		t.Fatalf("expected 3 unique items, got %d: %v", len(out), out)
	}
	seen := map[string]bool{}
	for _, it := range out {
		id, _ := it["Id"].(string)
		if seen[id] {
			t.Fatalf("duplicate item %q in latest result", id)
		}
		seen[id] = true
	}
}

func TestPerfLibraryCoverPrefersServableOverRemote(t *testing.T) {
	h, db, _, lib1, _ := setupProgressTestHandler(t)
	now := time.Now().UTC()
	ser := mkItem(t, db, model.Item{ID: "cov-ser", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Remote Series", AddedAt: now})
	ep := mkItem(t, db, model.Item{ID: "cov-ep", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Episode", Name: "Local Ep", AddedAt: now.Add(-time.Minute)})
	if err := db.Gorm.Create(&model.ItemImage{ID: "img-rem", ItemID: ser.ID, Kind: "Primary", IndexNum: 0, SourceType: "remote", SourceRef: "https://example.com/poster.jpg", Tag: "remote-tag"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.ItemImage{ID: "img-loc", ItemID: ep.ID, Kind: "Primary", IndexNum: 0, SourceType: "extracted", SourceRef: "/tmp/ep.jpg", Tag: "local-tag"}).Error; err != nil {
		t.Fatal(err)
	}
	img, err := h.firstPrimaryImageForLibrary(lib1)
	if err != nil {
		t.Fatal(err)
	}
	if img.Tag != "local-tag" || img.SourceType != "extracted" {
		t.Fatalf("expected servable extracted cover, got tag=%q source=%q", img.Tag, img.SourceType)
	}
}

func TestPerfSingleflightLeaderCancelDoesNotAbortActiveWaiter(t *testing.T) {
	h := &Handler{
		cache:        cache.NewMemoryStore(64),
		cacheFlights: make(map[string]*jsonFlightCall),
		cacheRefresh: make(map[string]bool),
	}
	defer h.cache.Close()

	started := make(chan struct{})
	release := make(chan struct{})
	build := func(bctx context.Context) (any, error) {
		close(started)
		select {
		case <-release:
			return gin.H{"ok": true}, nil
		case <-bctx.Done():
			return nil, bctx.Err()
		}
	}

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderErrCh := make(chan error, 1)
	go func() {
		_, _, err := h.getOrBuildRaw(leaderCtx, "sf:key", time.Minute, build)
		leaderErrCh <- err
	}()
	<-started

	// Join as an active follower, then cancel the leader!
	followerDone := make(chan error, 1)
	followerRaw := make(chan []byte, 1)
	go func() {
		raw, _, err := h.getOrBuildRaw(context.Background(), "sf:key", time.Minute, build)
		followerRaw <- raw
		followerDone <- err
	}()
	// Wait briefly until follower registers in cacheFlights.
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		h.cacheFlightMu.Lock()
		c := h.cacheFlights["sf:key"]
		w := 0
		if c != nil {
			w = c.waiters
		}
		h.cacheFlightMu.Unlock()
		if w >= 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancelLeader()
	if err := <-leaderErrCh; err == nil {
		t.Fatal("expected leader to return context.Canceled")
	}
	close(release)
	if err := <-followerDone; err != nil {
		t.Fatalf("active follower aborted when leader canceled: %v", err)
	}
	if raw := <-followerRaw; !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("unexpected follower raw=%s", raw)
	}
}

func TestPerfCredCacheClearAndCloseLifecycle(t *testing.T) {
	h, _, _, _, _ := setupProgressTestHandler(t)
	rs := &fakeRedisStore{MemoryStore: cache.NewMemoryStore(64)}
	defer rs.Close()
	h.cache = rs

	store := h.cacheStoreFor(true)
	if store == nil || store == rs {
		t.Fatalf("expected dedicated local credCache for redis backend")
	}
	ctx := context.Background()
	if err := store.Set(ctx, "k1", []byte("v1"), time.Minute); err != nil {
		t.Fatal(err)
	}
	h.ClearLocalCache(ctx)
	if _, ok := store.Get(ctx, "k1"); ok {
		t.Fatal("ClearLocalCache did not purge credCache")
	}
	h.Close()
	if got := h.cacheStoreFor(true); got != nil {
		t.Fatalf("cacheStoreFor respawned credCache after Close: %v", got)
	}
}

func TestPerfWebHomeDoesNotRenewStaleComponentAsFresh(t *testing.T) {
	oldSoft := hotCacheSoftTTL
	hotCacheSoftTTL = 25 * time.Millisecond
	defer func() { hotCacheSoftTTL = oldSoft }()

	h, db, p, lib1, _ := setupProgressTestHandler(t)
	mkItem(t, db, model.Item{ID: "wh-m1", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "WH1", AddedAt: time.Now().UTC()})
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(principalCtxKey, p)
		c.Next()
	})
	r.GET("/api/web/home", h.WebHome)

	callHome := func() string {
		req := httptest.NewRequest(http.MethodGet, "/api/web/home?sections=counts", nil)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	first := callHome()
	if !strings.Contains(first, `"MovieCount":1`) {
		t.Fatalf("unexpected first counts: %s", first)
	}
	// Mutate DB directly without bumping libRev so SWR refresh picks up MovieCount:2.
	mkItem(t, db, model.Item{ID: "wh-m2", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "WH2", AddedAt: time.Now().UTC()})
	time.Sleep(40 * time.Millisecond)
	// First call after soft TTL returns stale (MovieCount:1) and triggers async SWR refresh,
	// and MUST NOT re-cache the stale assembled payload as fresh!
	_ = callHome()
	deadline := time.Now().Add(2 * time.Second)
	updated := false
	for time.Now().Before(deadline) {
		if strings.Contains(callHome(), `"MovieCount":2`) {
			updated = true
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !updated {
		t.Fatal("assembled WebHome cache renewed stale component as fresh and masked SWR update")
	}
}

func TestPerfSTRMFieldsPathIsolationAndCrossInstanceReload(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	h.playback = playback.NewService(db, h.auth, h.cfg)
	rs := &fakeRedisStore{MemoryStore: cache.NewMemoryStore(128)}
	defer rs.Close()
	h.cache = rs
	defer h.Close()

	// Two separate STRM302 manager instances sharing the same DB (simulating
	// two server nodes behind a shared DB/Redis).
	strmA := strm302.NewManager(db, rs)
	strmB := strm302.NewManager(db, rs)
	h.playback.SetSTRM302(strmB)

	now := time.Now().UTC()
	mov := mkItem(t, db, model.Item{ID: "strm-path-mov", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "STRM Path", RuntimeTicks: 3600 * 1e7, AddedAt: now})
	if err := db.Gorm.Create(&model.MediaSource{
		ID:         "src-strm-path",
		ItemID:     mov.ID,
		SourceType: "strm",
		Path:       "/media/strm-path.strm",
		StrmURL:    "https://secret.upstream.internal/tok/movie.mkv",
		Container:  "mkv",
	}).Error; err != nil {
		t.Fatal(err)
	}

	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set(principalCtxKey, p)
		c.Next()
	})
	r.GET("/emby/Users/:userId/Items/Latest", h.GetLatest)

	callPath := func(client string) string {
		req := httptest.NewRequest(http.MethodGet, "/emby/Users/"+p.User.ID+"/Items/Latest?Fields=Path&Limit=10", nil)
		req.Header.Set("X-Emby-Client", client)
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		return rec.Body.String()
	}

	// Initially STRM interception is disabled: Fields=Path returns raw URL,
	// and MUST NOT be written to external Redis.
	before := callPath("NormalPlayer")
	if !strings.Contains(before, "https://secret.upstream.internal/tok/movie.mkv") {
		t.Fatalf("expected raw url before enabling STRM interception: %s", before)
	}
	if rs.sets.Load() != 0 {
		t.Fatalf("Fields=Path response leaked to external Redis: sets=%d", rs.sets.Load())
	}

	// Instance A enables STRM interception in DB; Instance B must auto-reload
	// its snapshot and stop exposing the raw upstream URL immediately.
	_, err := strmA.SavePublicConfig(context.Background(), strm302.PublicConfig{
		Enabled:         true,
		ClientBlacklist: "ExemptPlayer",
		Rules: []strm302.PublicRule{
			{
				ID:           "r-path",
				Name:         "Path Rule",
				Enabled:      true,
				MatchType:    "prefix",
				MatchPattern: "https://secret.upstream.internal/",
				Mode:         strm302.ModeHTTPFollow,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	afterNormal := callPath("NormalPlayer")
	if strings.Contains(afterNormal, "secret.upstream.internal") {
		t.Fatalf("instance B still leaked raw upstream URL after instance A enabled STRM: %s", afterNormal)
	}
	afterExempt := callPath("ExemptPlayer")
	if !strings.Contains(afterExempt, "https://secret.upstream.internal/tok/movie.mkv") {
		t.Fatalf("exempt client did not get raw URL on Fields=Path: %s", afterExempt)
	}
}

func TestPerfSingleflightFastCompletionNeverReturnsCanceled(t *testing.T) {
	h := &Handler{
		cache:        nil,
		cacheFlights: make(map[string]*jsonFlightCall),
		cacheRefresh: make(map[string]bool),
	}
	for i := 0; i < 400; i++ {
		raw, _, err := h.getOrBuildRaw(context.Background(), "fast:key", time.Minute, func(context.Context) (any, error) {
			return gin.H{"i": i}, nil
		})
		if err != nil {
			t.Fatalf("iter %d: fast singleflight build returned spurious error: %v", i, err)
		}
		if len(raw) == 0 {
			t.Fatalf("iter %d: empty raw payload", i)
		}
	}
}

func TestPerfSTRMCorruptConfigFailsClosed(t *testing.T) {
	_, db, _, _, _ := setupProgressTestHandler(t)
	if err := db.SetSetting("strm302.config", "{corrupt-json", true); err != nil {
		t.Fatal(err)
	}
	mgr := strm302.NewManager(db, nil)
	if !mgr.Enabled() {
		t.Fatal("corrupt startup STRM config failed open in Enabled()")
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if !mgr.ShouldInterceptRequest(req, "https://secret.upstream.internal/file.mkv") {
		t.Fatal("corrupt startup STRM config failed open in ShouldInterceptRequest()")
	}
	if _, err := mgr.Resolve(context.Background(), req, "https://secret.upstream.internal/file.mkv"); err == nil {
		t.Fatal("corrupt startup STRM config did not fail closed in Resolve()")
	}
	// Semantically corrupt STRM config (JSON null, blank persisted value, or invalid match_type) must also fail closed.
	for _, bad := range []string{"null", "", `{"enabled":true,"rules":[{"id":"r1","name":"bad","enabled":true,"match_type":"invalid_type","match_pattern":"https://secret.upstream.internal/","mode":"http_follow"}]}`} {
		if err := db.SetSetting("strm302.config", bad, true); err != nil {
			t.Fatal(err)
		}
		mgr2 := strm302.NewManager(db, nil)
		if !mgr2.Enabled() || !mgr2.ShouldInterceptRequest(req, "https://secret.upstream.internal/file.mkv") {
			t.Fatalf("semantically corrupt STRM config %q failed open", bad)
		}
		if _, err := mgr2.Resolve(context.Background(), req, "https://secret.upstream.internal/file.mkv"); err == nil {
			t.Fatalf("semantically corrupt STRM config %q did not fail closed in Resolve()", bad)
		}
	}
}



