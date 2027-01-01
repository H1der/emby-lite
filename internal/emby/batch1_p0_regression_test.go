package emby

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/cache"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/progress"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestCompletedSeriesRetainedAndNewEpisodeInvalidated(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-time.Hour)
	ser := mkItem(t, db, model.Item{ID: "done-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Done", IsFolder: true})
	season := mkItem(t, db, model.Item{ID: "done-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	e1 := mkItem(t, db, model.Item{ID: "done-e1", LibraryID: lib1, ParentID: season.ID, SeriesID: ser.ID, SeasonID: season.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	mkUD(t, db, uid, e1.ID, true, 0, &base, base, false)
	ctx := context.Background()
	if err := h.progress.EnsureUserState(ctx, uid); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	var row model.UserSeriesProgress
	if err := db.Gorm.Where("user_id = ? AND series_id = ?", uid, ser.ID).First(&row).Error; err != nil {
		t.Fatalf("completed series anchor row missing: %v", err)
	}
	if row.ResumeItemID != "" || row.NextUpItemID != "" {
		t.Fatalf("expected empty candidate row, got %+v", row)
	}
	e2 := mkItem(t, db, model.Item{ID: "done-e2", LibraryID: lib1, ParentID: season.ID, SeriesID: ser.ID, SeasonID: season.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	if err := invalidateItemForTest(db, e2.ID); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	mask := dtoFieldsBasic()
	out, total, err := h.buildNextUpDTOsPagedMaskE(r, p, []string{lib1}, "", "", 0, 20, mask)
	if err != nil || total != 1 || len(out) != 1 || out[0]["Id"] != e2.ID {
		t.Fatalf("new episode not visible after invalidation: total=%d out=%v err=%v", total, out, err)
	}
	// Soft-delete then re-add another episode: no stale ghost, new item appears immediately.
	now := time.Now().UTC()
	if err := db.Gorm.Model(&model.Item{}).Where("id = ?", e2.ID).Update("soft_deleted_at", now).Error; err != nil {
		t.Fatal(err)
	}
	if err := invalidateItemForTest(db, e2.ID); err != nil {
		t.Fatal(err)
	}
	if _, total, err := h.buildNextUpDTOsPagedMaskE(r, p, []string{lib1}, "", "", 0, 20, mask); err != nil || total != 0 {
		t.Fatalf("soft-deleted candidate leaked: total=%d err=%v", total, err)
	}
	e3 := mkItem(t, db, model.Item{ID: "done-e3", LibraryID: lib1, ParentID: season.ID, SeriesID: ser.ID, SeasonID: season.ID, Type: "Episode", Name: "E3", SeasonNum: 1, EpisodeNum: 3, RuntimeTicks: 3000 * 1e7})
	if err := invalidateItemForTest(db, e3.ID); err != nil {
		t.Fatal(err)
	}
	out, total, err = h.buildNextUpDTOsPagedMaskE(r, p, []string{lib1}, "", "", 0, 20, mask)
	if err != nil || total != 1 || len(out) != 1 || out[0]["Id"] != e3.ID {
		t.Fatalf("re-added episode not visible: total=%d out=%v err=%v", total, out, err)
	}
}

func invalidateItemForTest(db *database.DB, itemID string) error {
	return progress.InvalidateForItemIDs(db, itemID)
}

func TestCrossLibraryVisibilityAndNextUpPartitionFallback(t *testing.T) {
	h, db, p, lib1, lib2 := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-time.Hour)
	// lib2 disables NextUp; E2 in lib2 must not shadow E3 in lib1.
	if err := db.Gorm.Model(&model.Library{}).Where("id = ?", lib2).Update("show_in_next_up", false).Error; err != nil {
		t.Fatal(err)
	}
	ser := mkItem(t, db, model.Item{ID: "cross-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Cross", IsFolder: true})
	s1 := mkItem(t, db, model.Item{ID: "cross-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	e1 := mkItem(t, db, model.Item{ID: "cross-e1", LibraryID: lib1, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	e2 := mkItem(t, db, model.Item{ID: "cross-e2", LibraryID: lib2, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	e3 := mkItem(t, db, model.Item{ID: "cross-e3", LibraryID: lib1, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E3", SeasonNum: 1, EpisodeNum: 3, RuntimeTicks: 3000 * 1e7})
	mkUD(t, db, uid, e1.ID, true, 0, &base, base, false)
	r := httptest.NewRequest("GET", "/", nil)
	mask := dtoFieldsBasic()
	out, total, err := h.buildNextUpDTOsPagedMaskE(r, p, []string{lib1, lib2}, "", "", 0, 20, mask)
	if err != nil || total != 1 || len(out) != 1 || out[0]["Id"] != e3.ID {
		t.Fatalf("nextup partition mismatch: total=%d out=%v err=%v (e2=%s)", total, out, err, e2.ID)
	}
	// Hidden-library history must not drive a visible-library resume cursor.
	h2, db2, p2, libA, libB := setupProgressTestHandler(t)
	uid2 := p2.User.ID
	lib3 := model.Library{ID: "lib-hidden-hist", Name: "H", Kind: "movies", PathsJSON: `["/h"]`, Hidden: true,
		ShowInMyMedia: true, ShowInResume: true, ShowInNextUp: true, ShowInSidebar: true, ShowInLatest: true}
	if err := db2.Gorm.Create(&lib3).Error; err != nil {
		t.Fatal(err)
	}
	ser2 := mkItem(t, db2, model.Item{ID: "cross-s2", LibraryID: libA, ParentID: libA, Type: "Series", Name: "Cross2", IsFolder: true})
	s21 := mkItem(t, db2, model.Item{ID: "cross-s2-1", LibraryID: libA, ParentID: ser2.ID, SeriesID: ser2.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	h1 := mkItem(t, db2, model.Item{ID: "cross-h1", LibraryID: lib3.ID, ParentID: s21.ID, SeriesID: ser2.ID, SeasonID: s21.ID, Type: "Episode", Name: "H1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	_ = mkItem(t, db2, model.Item{ID: "cross-v2", LibraryID: libA, ParentID: s21.ID, SeriesID: ser2.ID, SeasonID: s21.ID, Type: "Episode", Name: "V2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	mkUD(t, db2, uid2, h1.ID, true, 0, &base, base, false)
	outR, totalR, err := h2.buildResumeDTOsMergedE(r, p2, []string{libA}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	if err != nil || totalR != 0 || len(outR) != 0 {
		t.Fatalf("hidden history leaked into resume: total=%d out=%v err=%v", totalR, outR, err)
	}
	// Soft-deleted item must not inflate resume totals.
	mov := mkItem(t, db2, model.Item{ID: "ghost-mov", LibraryID: libA, ParentID: libA, Type: "Movie", Name: "Ghost", RuntimeTicks: 6000 * 1e7})
	mkUD(t, db2, uid2, mov.ID, false, 1200*1e7, &base, base, false)
	outM, totalM, err := h2.buildResumeDTOsMergedE(r, p2, []string{libA}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	if err != nil || totalM != 1 {
		t.Fatalf("expected resumable movie total=1 got %d err=%v out=%v", totalM, err, outM)
	}
	now := time.Now().UTC()
	if err := db2.Gorm.Model(&model.Item{}).Where("id = ?", mov.ID).Update("soft_deleted_at", now).Error; err != nil {
		t.Fatal(err)
	}
	_, totalGhost, err := h2.buildResumeDTOsMergedE(r, p2, []string{libA}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	if err != nil || totalGhost != 0 {
		t.Fatalf("soft-deleted movie ghost total=%d err=%v", totalGhost, err)
	}
	// Legacy NextUp candidate query must be constrained to visible libraries.
	serB := mkItem(t, db2, model.Item{ID: "legacy-b", LibraryID: libA, ParentID: libA, Type: "Series", Name: "LegacyB", IsFolder: true})
	sB := mkItem(t, db2, model.Item{ID: "legacy-b1", LibraryID: libA, ParentID: serB.ID, SeriesID: serB.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	p1 := mkItem(t, db2, model.Item{ID: "legacy-b-e1", LibraryID: libA, ParentID: sB.ID, SeriesID: serB.ID, SeasonID: sB.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	_ = mkItem(t, db2, model.Item{ID: "legacy-b-e2", LibraryID: libB, ParentID: sB.ID, SeriesID: serB.ID, SeasonID: sB.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	mkUD(t, db2, uid2, p1.ID, true, 0, &base, base, false)
	if _, totalB, err := h2.buildNextUpDTOsPagedMaskLegacyE(r, p2, []string{libA}, "", "", 0, 20, mask); err != nil || totalB != 0 {
		t.Fatalf("legacy nextup leaked invisible library candidate: total=%d err=%v", totalB, err)
	}
}

func TestNextUpWindowAndMissingSeriesFallback(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-10 * time.Hour)
	// Series A: 201 played episodes; Series B cursor is older than the 200-row window.
	sa := mkItem(t, db, model.Item{ID: "win-a", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "A", IsFolder: true})
	sea := mkItem(t, db, model.Item{ID: "win-a1", LibraryID: lib1, ParentID: sa.ID, SeriesID: sa.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	items := make([]model.Item, 0, 203)
	uds := make([]model.UserData, 0, 203)
	now := time.Now().UTC()
	for i := 1; i <= 201; i++ {
		id := "win-a-e" + pad3(i)
		items = append(items, model.Item{ID: id, LibraryID: lib1, ParentID: sea.ID, SeriesID: sa.ID, SeasonID: sea.ID, Type: "Episode", Name: id, SeasonNum: 1, EpisodeNum: i, RuntimeTicks: 3000 * 1e7, ScanKey: "scan:" + id, RandomKey: id, AddedAt: now, CreatedAt: now, UpdatedAt: now})
		at := base.Add(time.Duration(i) * time.Minute)
		uds = append(uds, model.UserData{UserID: uid, ItemID: id, Played: true, LastPlayedAt: &at, UpdatedAt: at})
	}
	// Series A next unplayed episode.
	nextA := model.Item{ID: "win-a-next", LibraryID: lib1, ParentID: sea.ID, SeriesID: sa.ID, SeasonID: sea.ID, Type: "Episode", Name: "A Next", SeasonNum: 1, EpisodeNum: 202, RuntimeTicks: 3000 * 1e7, ScanKey: "scan:win-a-next", RandomKey: "win-a-next", AddedAt: now, CreatedAt: now, UpdatedAt: now}
	items = append(items, nextA)
	sb := mkItem(t, db, model.Item{ID: "win-b", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "B", IsFolder: true})
	seb := mkItem(t, db, model.Item{ID: "win-b1", LibraryID: lib1, ParentID: sb.ID, SeriesID: sb.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	bE1 := mkItem(t, db, model.Item{ID: "win-b-e1", LibraryID: lib1, ParentID: seb.ID, SeriesID: sb.ID, SeasonID: seb.ID, Type: "Episode", Name: "B1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	_ = mkItem(t, db, model.Item{ID: "win-b-e2", LibraryID: lib1, ParentID: seb.ID, SeriesID: sb.ID, SeasonID: seb.ID, Type: "Episode", Name: "B2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	old := base.Add(-time.Hour)
	mkUD(t, db, uid, bE1.ID, true, 0, &old, old, false)
	if err := db.Gorm.Transaction(func(tx *gorm.DB) error {
		if err := tx.CreateInBatches(&items, 100).Error; err != nil {
			return err
		}
		return tx.CreateInBatches(&uds, 100).Error
	}); err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("GET", "/", nil)
	mask := dtoFieldsBasic()
	out, total, err := h.buildNextUpDTOsPagedMaskE(r, p, []string{lib1}, "", "", 0, 20, mask)
	if err != nil || total != 1 || len(out) != 1 || out[0]["Id"] != nextA.ID {
		t.Fatalf("200-window nextup new: total=%d out=%v err=%v", total, out, err)
	}
	outL, totalL, err := h.buildNextUpDTOsPagedMaskLegacyE(r, p, []string{lib1}, "", "", 0, 20, mask)
	if err != nil || totalL != 1 || len(outL) != 1 || outL[0]["Id"] != nextA.ID {
		t.Fatalf("200-window nextup legacy: total=%d out=%v err=%v", totalL, outL, err)
	}

	// Missing series_id fallback must only map the latest season (S1), not S2.
	hm, dmb, pm, libm, _ := setupProgressTestHandler(t)
	uidm := pm.User.ID
	sc := mkItem(t, dmb, model.Item{ID: "miss-s", LibraryID: libm, ParentID: libm, Type: "Series", Name: "Miss", IsFolder: true})
	ms1 := mkItem(t, dmb, model.Item{ID: "miss-s1", LibraryID: libm, ParentID: sc.ID, SeriesID: sc.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	ms2 := mkItem(t, dmb, model.Item{ID: "miss-s2", LibraryID: libm, ParentID: sc.ID, SeriesID: sc.ID, Type: "Season", Name: "S2", SeasonNum: 2, IsFolder: true})
	me1 := mkItem(t, dmb, model.Item{ID: "miss-e1", LibraryID: libm, ParentID: ms1.ID, SeriesID: "", SeasonID: ms1.ID, Type: "Episode", Name: "M1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	me2 := mkItem(t, dmb, model.Item{ID: "miss-e2", LibraryID: libm, ParentID: ms1.ID, SeriesID: "", SeasonID: ms1.ID, Type: "Episode", Name: "M2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	ms2e1 := mkItem(t, dmb, model.Item{ID: "miss-s2e1", LibraryID: libm, ParentID: ms2.ID, SeriesID: "", SeasonID: ms2.ID, Type: "Episode", Name: "S2E1", SeasonNum: 2, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	mkUD(t, dmb, uidm, me1.ID, true, 0, &base, base, false)
	rm := httptest.NewRequest("GET", "/", nil)
	newOut, newTotal, err := hm.buildResumeDTOsMergedE(rm, pm, []string{libm}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	if err != nil {
		t.Fatal(err)
	}
	legOut, legTotal, err := hm.buildResumeDTOsMergedLegacyE(rm, pm, []string{libm}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	if err != nil {
		t.Fatal(err)
	}
	if newTotal != legTotal {
		t.Fatalf("missing-series fallback total mismatch new=%d legacy=%d", newTotal, legTotal)
	}
	nb, _ := json.Marshal(newOut)
	lb, _ := json.Marshal(legOut)
	if string(nb) != string(lb) {
		t.Fatalf("missing-series fallback output mismatch:\nnew=%s\nlegacy=%s", nb, lb)
	}
	if newTotal != 1 || len(newOut) != 1 || newOut[0]["Id"] != me2.ID {
		t.Fatalf("expected only latest-season missing-id candidate %s, got total=%d out=%v (me1=%s s2e1=%s)", me2.ID, newTotal, newOut, me1.ID, ms2e1.ID)
	}
}

func pad3(n int) string {
	s := "000"
	if n >= 100 {
		return s[:0] + string([]byte{byte('0' + n/100), byte('0' + (n/10)%10), byte('0' + n%10)})
	}
	if n >= 10 {
		return string([]byte{'0', byte('0' + n/10), byte('0' + n%10)})
	}
	return string([]byte{'0', '0', byte('0' + n)})
}

func TestCacheFrozenContextPanicAndBadEnvelope(t *testing.T) {
	oldSoft := hotCacheSoftTTL
	hotCacheSoftTTL = 20 * time.Millisecond
	defer func() { hotCacheSoftTTL = oldSoft }()
	h := &Handler{
		cache:        cache.NewMemoryStore(128),
		cacheFlights: make(map[string]*jsonFlightCall),
		cacheRefresh: make(map[string]bool),
	}
	defer h.cache.Close()
	ctx := context.Background()

	// Background refresh must run with its own deadline even after request ctx cancel.
	reqCtx, cancelReq := context.WithCancel(ctx)
	var calls int32
	ctxErrCh := make(chan error, 2)
	deadlineCh := make(chan bool, 2)
	build := func(bctx context.Context) (any, error) {
		n := atomic.AddInt32(&calls, 1)
		_, hasDeadline := bctx.Deadline()
		deadlineCh <- hasDeadline
		if n > 1 {
			ctxErrCh <- bctx.Err()
		}
		return gin.H{"n": n}, nil
	}
	if _, _, err := h.getOrBuildRaw(reqCtx, "bg:key", hotCacheTTL, build); err != nil {
		t.Fatal(err)
	}
	time.Sleep(35 * time.Millisecond)
	if _, fromCache, err := h.getOrBuildRaw(reqCtx, "bg:key", hotCacheTTL, build); err != nil || !fromCache {
		t.Fatalf("stale hit err=%v fromCache=%v", err, fromCache)
	}
	cancelReq()
	deadline := time.Now().Add(2 * time.Second)
	for atomic.LoadInt32(&calls) < 2 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if atomic.LoadInt32(&calls) != 2 {
		t.Fatalf("background refresh did not run: calls=%d", calls)
	}
	select {
	case err := <-ctxErrCh:
		if err != nil {
			t.Fatalf("background refresh inherited canceled request ctx: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("missing background build ctx result")
	}
	if !<-deadlineCh && !<-deadlineCh {
		t.Fatal("build ctx missing deadline")
	}

	// Build errors are never cached; corrupt/legacy envelopes are treated as miss.
	var failOnce int32
	errBuild := func(context.Context) (any, error) {
		if atomic.AddInt32(&failOnce, 1) == 1 {
			return nil, errors.New("boom")
		}
		return gin.H{"ok": true}, nil
	}
	if _, _, err := h.getOrBuildRaw(ctx, "err:key", hotCacheTTL, errBuild); err == nil {
		t.Fatal("expected build error")
	}
	if _, ok := h.cache.Get(ctx, "err:key"); ok {
		t.Fatal("error result was cached")
	}
	raw, _, err := h.getOrBuildRaw(ctx, "err:key", hotCacheTTL, errBuild)
	if err != nil || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("retry after error failed raw=%s err=%v", raw, err)
	}
	if dtoCacheVersion != "v18" {
		t.Fatalf("dtoCacheVersion=%s want v18", dtoCacheVersion)
	}
	_ = h.cache.Set(ctx, "bad:env", []byte{0x01, 0, 0}, time.Minute)
	raw, fromCache, err := h.getOrBuildRaw(ctx, "bad:env", hotCacheTTL, func(context.Context) (any, error) {
		return gin.H{"rebuilt": true}, nil
	})
	if err != nil || fromCache || !strings.Contains(string(raw), `"rebuilt":true`) {
		t.Fatalf("corrupt envelope not treated as miss: raw=%s fromCache=%v err=%v", raw, fromCache, err)
	}
	_ = h.cache.Set(ctx, "old:plain", []byte(`{"old":true}`), time.Minute)
	raw, fromCache, err = h.getOrBuildRaw(ctx, "old:plain", hotCacheTTL, func(context.Context) (any, error) {
		return gin.H{"fresh": true}, nil
	})
	if err != nil || fromCache || !strings.Contains(string(raw), `"fresh":true`) {
		t.Fatalf("plain legacy value not treated as miss: raw=%s fromCache=%v err=%v", raw, fromCache, err)
	}

	// Panic in build becomes non-nil error for all waiters and is never cached.
	release := make(chan struct{})
	panicBuild := func(context.Context) (any, error) {
		<-release
		panic("boom")
	}
	var wg sync.WaitGroup
	errs := make([]error, 3)
	for i := range errs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _, errs[idx] = h.getOrBuildRaw(ctx, "panic:key", hotCacheTTL, panicBuild)
		}(i)
	}
	time.Sleep(20 * time.Millisecond)
	close(release)
	wg.Wait()
	for i, err := range errs {
		if err == nil {
			t.Fatalf("waiter %d got nil error after panic", i)
		}
	}
	if _, ok := h.cache.Get(ctx, "panic:key"); ok {
		t.Fatal("panic result cached")
	}
	raw, _, err = h.getOrBuildRaw(ctx, "panic:key", hotCacheTTL, func(context.Context) (any, error) {
		return gin.H{"ok": true}, nil
	})
	if err != nil || !strings.Contains(string(raw), `"ok":true`) {
		t.Fatalf("retry after panic failed raw=%s err=%v", raw, err)
	}

	// Frozen request snapshot is immutable after handler returns.
	orig := httptest.NewRequest(http.MethodGet, "/x?a=1", nil)
	orig.Header.Set("X-Test", "orig")
	snap := freezeRequest(orig)
	orig.URL.Path = "/changed"
	orig.Header.Set("X-Test", "mutated")
	if snap.URL.Path != "/x" || snap.Header.Get("X-Test") != "orig" {
		t.Fatalf("frozen request mutated: path=%s header=%s", snap.URL.Path, snap.Header.Get("X-Test"))
	}

	// Waiters must respect their own context cancellation while a flight is running.
	started := make(chan struct{})
	releaseWaiter := make(chan struct{})
	leaderDone := make(chan error, 1)
	go func() {
		_, _, err := h.getOrBuildRaw(ctx, "wait:key", hotCacheTTL, func(context.Context) (any, error) {
			close(started)
			<-releaseWaiter
			return gin.H{"leader": true}, nil
		})
		leaderDone <- err
	}()
	<-started
	waitCtx, cancelWait := context.WithTimeout(ctx, 15*time.Millisecond)
	defer cancelWait()
	if _, _, err := h.getOrBuildRaw(waitCtx, "wait:key", hotCacheTTL, func(context.Context) (any, error) {
		t.Error("waiter must not execute build")
		return nil, nil
	}); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter err=%v, want deadline exceeded", err)
	}
	close(releaseWaiter)
	if err := <-leaderDone; err != nil {
		t.Fatalf("leader failed: %v", err)
	}
}

func TestPolicyDimensionKeysAndPersistentUserRev(t *testing.T) {
	h, db, p, lib1, lib2 := setupProgressTestHandler(t)
	ctx := context.Background()
	pFalse := *p
	pFalse.Policy.AllowDownload = false
	pTrue := *p
	pTrue.Policy.AllowDownload = true
	k1, err := h.viewsCacheKey(ctx, &pFalse, p.User.ID, []string{lib1, lib2}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	k2, err := h.viewsCacheKey(ctx, &pTrue, p.User.ID, []string{lib1, lib2}, false, false)
	if err != nil {
		t.Fatal(err)
	}
	if k1 == k2 {
		t.Fatal("policy dimension missing from views cache key")
	}
	l1, _ := h.latestCacheKey(ctx, &pFalse, p.User.ID, []string{lib1}, "", 10, "", "", dtoFieldsBasic(), "")
	l2, _ := h.latestCacheKey(ctx, &pTrue, p.User.ID, []string{lib1}, "", 10, "", "", dtoFieldsBasic(), "")
	if l1 == l2 {
		t.Fatal("policy dimension missing from latest cache key")
	}
	rev0, err := h.getUserDataRev(ctx, p.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	h.bumpUserDataRev(ctx, p.User.ID)
	rev1, err := h.getUserDataRev(ctx, p.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	if rev1 == rev0 || rev1 == "0" {
		t.Fatalf("persistent user rev did not change: %q -> %q", rev0, rev1)
	}
	var user model.User
	if err := db.Gorm.Select("data_revision").Where("id = ?", p.User.ID).First(&user).Error; err != nil {
		t.Fatal(err)
	}
	if user.DataRevision != rev1 {
		t.Fatalf("db data_revision=%q want %q", user.DataRevision, rev1)
	}
}

func TestLibraryCoverBatchNegativeCacheAndStableOrder(t *testing.T) {
	h, db, _, lib1, lib2 := setupProgressTestHandler(t)
	imgs, err := h.firstPrimaryImagesForLibraries([]string{lib1, lib2})
	if err != nil {
		t.Fatal(err)
	}
	if len(imgs) != 0 {
		t.Fatalf("expected no images, got %v", imgs)
	}
	if !h.libraryCoverKnownEmpty(lib1) || !h.libraryCoverKnownEmpty(lib2) {
		t.Fatal("missing-image libraries were not negatively cached")
	}
	now := time.Now().UTC()
	it := mkItem(t, db, model.Item{ID: "cover-item", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Cover", AddedAt: now})
	img1 := model.ItemImage{ID: "cover-img-b", ItemID: it.ID, Kind: "Primary", IndexNum: 1, SourceType: "local", SourceRef: "/b.jpg", Tag: "tag-b"}
	img0 := model.ItemImage{ID: "cover-img-a", ItemID: it.ID, Kind: "Primary", IndexNum: 0, SourceType: "local", SourceRef: "/a.jpg", Tag: "tag-a"}
	if err := db.Gorm.Create(&img1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&img0).Error; err != nil {
		t.Fatal(err)
	}
	// Same library revision: negative cache prevents re-querying.
	if again, err := h.firstPrimaryImagesForLibraries([]string{lib1}); err != nil || len(again) != 0 {
		t.Fatalf("negative cache not honored: imgs=%v err=%v", again, err)
	}
	db.BumpLibraryRevision()
	got, err := h.firstPrimaryImagesForLibraries([]string{lib1})
	if err != nil || len(got) != 1 {
		t.Fatalf("library revision did not invalidate negative cache: got=%v err=%v", got, err)
	}
	if got[lib1].Tag != "tag-a" {
		t.Fatalf("unstable image ordering: picked tag=%q want tag-a", got[lib1].Tag)
	}
	single, err := h.firstPrimaryImageForLibrary(lib1)
	if err != nil || single.Tag != "tag-a" {
		t.Fatalf("single cover fallback tag=%q err=%v", single.Tag, err)
	}
}

var _ = auth.Principal{}
