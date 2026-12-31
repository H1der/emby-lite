package emby

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/cache"

	"github.com/gin-gonic/gin"
)

func TestGetOrBuildRawSWRAndNoErrorCache(t *testing.T) {
	oldSoft := hotCacheSoftTTL
	oldHard := hotCacheHardTTL
	hotCacheSoftTTL = 30 * time.Millisecond
	hotCacheHardTTL = 5 * time.Minute
	defer func() {
		hotCacheSoftTTL = oldSoft
		hotCacheHardTTL = oldHard
	}()

	h := &Handler{
		cache:        cache.NewMemoryStore(64),
		cacheFlights: make(map[string]*jsonFlightCall),
		cacheRefresh: make(map[string]bool),
	}
	defer h.cache.Close()
	ctx := context.Background()

	var calls int32
	build := func(context.Context) (any, error) {
		n := atomic.AddInt32(&calls, 1)
		return gin.H{"n": n}, nil
	}
	raw1, fromCache, err := h.getOrBuildRaw(ctx, "swr:key", hotCacheTTL, build)
	if err != nil || fromCache {
		t.Fatalf("cold get err=%v fromCache=%v", err, fromCache)
	}
	if !strings.Contains(string(raw1), `"n":1`) {
		t.Fatalf("unexpected cold payload: %s", raw1)
	}
	raw2, fromCache, err := h.getOrBuildRaw(ctx, "swr:key", hotCacheTTL, build)
	if err != nil || !fromCache {
		t.Fatalf("fresh hit err=%v fromCache=%v", err, fromCache)
	}
	if string(raw2) != string(raw1) || atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("fresh hit should not rebuild, calls=%d raw=%s", calls, raw2)
	}

	// Wait until soft TTL expires; next call must immediately return stale and
	// refresh in the background, never blocking on rebuild.
	time.Sleep(50 * time.Millisecond)
	start := time.Now()
	raw3, fromCache, err := h.getOrBuildRaw(ctx, "swr:key", hotCacheTTL, build)
	if err != nil || !fromCache {
		t.Fatalf("stale hit err=%v fromCache=%v", err, fromCache)
	}
	if time.Since(start) > 25*time.Millisecond {
		t.Fatalf("stale hit blocked for %v", time.Since(start))
	}
	if !strings.Contains(string(raw3), `"n":1`) {
		t.Fatalf("expected stale payload n=1, got %s", raw3)
	}
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&calls) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("expected background refresh to run once, calls=%d", calls)
	}
	// Allow background cache write to land.
	time.Sleep(10 * time.Millisecond)
	raw4, _, err := h.getOrBuildRaw(ctx, "swr:key", hotCacheTTL, build)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]int
	if err := json.Unmarshal(raw4, &obj); err != nil || obj["n"] != 2 {
		t.Fatalf("expected refreshed payload n=2, got %s err=%v", raw4, err)
	}

	// Errors must never be cached.
	var badCalls int32
	badBuild := func(context.Context) (any, error) {
		atomic.AddInt32(&badCalls, 1)
		if atomic.LoadInt32(&badCalls) == 1 {
			return nil, errors.New("boom")
		}
		return gin.H{"ok": true}, nil
	}
	if _, _, err := h.getOrBuildRaw(ctx, "swr:err", hotCacheTTL, badBuild); err == nil {
		t.Fatal("expected first build error")
	}
	raw, fromCache, err := h.getOrBuildRaw(ctx, "swr:err", hotCacheTTL, badBuild)
	if err != nil || fromCache {
		t.Fatalf("error should not have been cached: err=%v fromCache=%v", err, fromCache)
	}
	if !strings.Contains(string(raw), `"ok":true`) || atomic.LoadInt32(&badCalls) != 2 {
		t.Fatalf("unexpected retry result raw=%s calls=%d", raw, badCalls)
	}
}
