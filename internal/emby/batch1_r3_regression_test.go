package emby

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/model"
	"emby-lite/internal/playback"
	"emby-lite/internal/progress"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func TestR3MediaSourceSubtitleAndSimilarErrorsPropagate(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	h.playback = playback.NewService(db, h.auth, h.cfg)
	now := time.Now().UTC()
	movie := mkItem(t, db, model.Item{ID: "r3-ms-movie", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "MS Movie", RuntimeTicks: 3600 * 1e7, AddedAt: now})
	if err := db.Gorm.Create(&model.MediaSource{ID: "r3-ms-src", ItemID: movie.ID, SourceType: "local", Path: "/x/ms.mkv", Container: "mkv", DurationSecs: 3600}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.MediaSubtitle{ID: "r3-ms-sub", MediaSourceID: "r3-ms-src", ItemID: movie.ID, StreamIndex: 3, IsExternal: true, Path: "/x/ms.srt", Codec: "srt", Language: "eng"}).Error; err != nil {
		t.Fatal(err)
	}
	other := mkItem(t, db, model.Item{ID: "r3-ms-other", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Other", RuntimeTicks: 3600 * 1e7, AddedAt: now})
	_ = db.Gorm.Create(&model.ItemGenre{ItemID: movie.ID, Genre: "SciFi"}).Error
	_ = db.Gorm.Create(&model.ItemGenre{ItemID: other.ID, Genre: "SciFi"}).Error

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	full := dtoFieldsFull()
	buildLatest := func(ctx context.Context) (any, error) {
		return h.buildLatestDTOsWithMaskE(req.WithContext(ctx), p, []string{lib1}, "", 10, nil, "", full)
	}
	ctx := req.Context()
	key := "r3:media:key"
	raw, _, err := h.getOrBuildRaw(ctx, key, 5*time.Minute, buildLatest)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "DirectStreamUrl") || !strings.Contains(string(raw), "DeliveryUrl") {
		t.Fatalf("warm payload missing media source urls: %s", raw)
	}
	oldRaw := append([]byte(nil), raw...)

	// Stale SWR entry must survive a failing media-source rebuild.
	if err := h.cache.Set(ctx, key, encodeCacheEnvelope(oldRaw, time.Now().Add(-time.Second)), 5*time.Minute); err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Migrator().DropTable(&model.MediaSource{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.buildLatestDTOsWithMaskE(req, p, []string{lib1}, "", 10, nil, "", full); err == nil {
		t.Fatal("expected media source query failure to propagate")
	}
	rawStale, fromCache, err := h.getOrBuildRaw(ctx, key, 5*time.Minute, buildLatest)
	if err != nil || !fromCache || string(rawStale) != string(oldRaw) {
		t.Fatalf("SWR stale hit failed: fromCache=%v err=%v raw=%s", fromCache, err, rawStale)
	}
	time.Sleep(120 * time.Millisecond)
	if b, ok := h.cache.Get(ctx, key); ok {
		if r, _, valid := decodeCacheEnvelope(b); valid && string(r) != string(oldRaw) {
			t.Fatalf("failed SWR refresh overwrote old payload: %s", r)
		}
	}
	if _, _, err := h.getOrBuildRaw(ctx, "r3:media:cold", 5*time.Minute, buildLatest); err == nil {
		t.Fatal("expected cold media source build to fail")
	}
	if _, ok := h.cache.Get(ctx, "r3:media:cold"); ok {
		t.Fatal("failed media source build must not be cached")
	}
	if err := db.Gorm.AutoMigrate(&model.MediaSource{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.MediaSource{ID: "r3-ms-src", ItemID: movie.ID, SourceType: "local", Path: "/x/ms.mkv", Container: "mkv", DurationSecs: 3600}).Error; err != nil {
		t.Fatal(err)
	}

	// Subtitle query failure must also fail the whole DTO build.
	if err := db.Gorm.Exec("DROP TABLE media_subtitles").Error; err != nil {
		t.Fatal(err)
	}
	var probeSubs []model.MediaSubtitle
	if err := db.Read().Where("item_id = ?", movie.ID).Find(&probeSubs).Error; err == nil {
		t.Fatal("dropping media_subtitles did not take effect on read pool")
	}
	if _, err := h.buildLatestDTOsWithMaskE(req, p, []string{lib1}, "", 10, nil, "", full); err == nil {
		t.Fatal("expected subtitle query failure to propagate")
	}
	if err := db.Gorm.AutoMigrate(&model.MediaSubtitle{}); err != nil {
		t.Fatal(err)
	}

	// Similar builder must propagate query failures instead of returning a
	// truncated response that could overwrite a warm cache entry.
	simOut, err := h.buildSimilarResponseE(req, p, &movie, []string{lib1}, 10, nil, dtoFieldsBasic())
	if err != nil || len(simOut) == 0 {
		t.Fatalf("warm similar build failed: out=%v err=%v", simOut, err)
	}
	if err := db.Gorm.Migrator().DropTable(&model.ItemGenre{}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.buildSimilarResponseE(req, p, &movie, []string{lib1}, 10, nil, dtoFieldsBasic()); err == nil {
		t.Fatal("expected similar genre query failure to propagate")
	}
	if err := db.Gorm.AutoMigrate(&model.ItemGenre{}); err != nil {
		t.Fatal(err)
	}
}

func TestR3SingleWriteGenerationOnceAndDirtyConsumed(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	ser := mkItem(t, db, model.Item{ID: "r3-gen-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Gen", IsFolder: true})
	se := mkItem(t, db, model.Item{ID: "r3-gen-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	ep := mkItem(t, db, model.Item{ID: "r3-gen-e1", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	var meta model.UserResumeState
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	genBefore := meta.Generation
	c, w := r2GinCtx(http.MethodPost, "/Users/"+uid+"/PlayedItems/"+ep.ID, gin.Params{
		{Key: "userId", Value: uid}, {Key: "itemId", Value: ep.ID},
	})
	c.Set(principalCtxKey, p)
	h.SetPlayed(true)(c)
	c.Writer.WriteHeaderNow()
	if w.Code != http.StatusOK {
		t.Fatalf("SetPlayed status=%d body=%s", w.Code, w.Body.String())
	}
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if meta.Generation != genBefore+1 {
		t.Fatalf("single write advanced generation by %d, want 1", meta.Generation-genBefore)
	}
	var dirty int64
	if err := db.Gorm.Model(&model.UserProgressDirty{}).Where("user_id = ?", uid).Count(&dirty).Error; err != nil {
		t.Fatal(err)
	}
	if dirty != 0 {
		t.Fatalf("dirty queue not consumed after single-series recompute: %d", dirty)
	}
	var row model.UserSeriesProgress
	if err := db.Gorm.Where("user_id = ? AND series_id = ?", uid, ser.ID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RuleVersion == "dirty" {
		t.Fatalf("progress row still dirty: %+v", row)
	}
}

func TestP101DurationBackfillEvictsTwoUserCachedCards(t *testing.T) {
	h, db, p1, lib1, _ := setupProgressTestHandler(t)
	u2 := model.User{ID: "r3-dur-u2", Username: "r3dur2", PasswordHash: "x", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := db.Gorm.Create(&u2).Error; err != nil {
		t.Fatal(err)
	}
	p2 := &auth.Principal{User: &u2, Policy: auth.EffectivePolicy{AllowPlayback: true, CanViewHidden: true}}
	movie := mkItem(t, db, model.Item{ID: "r3-dur-mov", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Dur", RuntimeTicks: 0})
	if err := db.Gorm.Create(&model.MediaSource{ID: "r3-dur-src", ItemID: movie.ID, SourceType: "local", Path: "/x/dur.mkv", DurationSecs: 0}).Error; err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-10 * time.Minute)
	mkUD(t, db, p1.User.ID, movie.ID, false, 65*1e7, &base, base, false)
	mkUD(t, db, u2.ID, movie.ID, false, 65*1e7, &base, base, false)

	mask := dtoFieldsBasic()
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	opts := resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true}
	build := func(ctx context.Context) (any, error) {
		return h.buildResumePayload(req.WithContext(ctx), p1, []string{lib1}, opts, false)
	}
	ctx1, _, err := h.captureCacheSnapshot(context.Background(), p1, p1.User.ID)
	if err != nil {
		t.Fatal(err)
	}
	key1, err := h.resumeCacheKey(ctx1, p1, p1.User.ID, []string{lib1}, "", 0, 20, "", "", "", "", mask, false, "")
	if err != nil {
		t.Fatal(err)
	}
	raw1, _, err := h.getOrBuildRaw(ctx1, key1, 5*time.Minute, build)
	if err != nil || !strings.Contains(string(raw1), movie.ID) {
		t.Fatalf("user1 warm card missing: err=%v raw=%s", err, raw1)
	}
	build2 := func(ctx context.Context) (any, error) {
		return h.buildResumePayload(req.WithContext(ctx), p2, []string{lib1}, opts, false)
	}
	ctx2, _, err := h.captureCacheSnapshot(context.Background(), p2, u2.ID)
	if err != nil {
		t.Fatal(err)
	}
	key2, err := h.resumeCacheKey(ctx2, p2, u2.ID, []string{lib1}, "", 0, 20, "", "", "", "", mask, false, "")
	if err != nil {
		t.Fatal(err)
	}
	raw2, _, err := h.getOrBuildRaw(ctx2, key2, 5*time.Minute, build2)
	if err != nil || !strings.Contains(string(raw2), movie.ID) {
		t.Fatalf("user2 warm card missing: err=%v raw=%s", err, raw2)
	}
	if err := db.Gorm.Model(&model.MediaSource{}).Where("id = ?", "r3-dur-src").Update("duration_secs", 3600).Error; err != nil {
		t.Fatal(err)
	}
	oldRev := h.db.GetLibraryRevision()
	rt, rtErr := h.resolvePlaybackRuntimeTicks(&movie, playbackEventBody{MediaSourceID: "r3-dur-src"})
	if rtErr != nil || rt != int64(3600*1e7) {
		t.Fatalf("backfill rt=%d err=%v", rt, rtErr)
	}
	if h.db.GetLibraryRevision() == oldRev {
		t.Fatal("duration backfill did not bump library revision")
	}
	ctx1b, _, _ := h.captureCacheSnapshot(context.Background(), p1, p1.User.ID)
	key1b, _ := h.resumeCacheKey(ctx1b, p1, p1.User.ID, []string{lib1}, "", 0, 20, "", "", "", "", mask, false, "")
	if key1b == key1 {
		t.Fatal("library revision bump did not change user1 resume cache key")
	}
	ctx2b, _, _ := h.captureCacheSnapshot(context.Background(), p2, u2.ID)
	key2b, _ := h.resumeCacheKey(ctx2b, p2, u2.ID, []string{lib1}, "", 0, 20, "", "", "", "", mask, false, "")
	if key2b == key2 {
		t.Fatal("library revision bump did not change user2 resume cache key")
	}
	raw1b, _, err := h.getOrBuildRaw(ctx1b, key1b, 5*time.Minute, build)
	if err != nil || strings.Contains(string(raw1b), movie.ID) {
		t.Fatalf("user1 card not evicted after duration backfill: err=%v raw=%s", err, raw1b)
	}
	raw2b, _, err := h.getOrBuildRaw(ctx2b, key2b, 5*time.Minute, build2)
	if err != nil || strings.Contains(string(raw2b), movie.ID) {
		t.Fatalf("user2 card not evicted after duration backfill: err=%v raw=%s", err, raw2b)
	}
}

func TestP002ResumeCandidateRealOwnershipAndSeasonFallback(t *testing.T) {
	t.Run("cross-library move", func(t *testing.T) {
		h, db, p, lib1, lib2 := setupProgressTestHandler(t)
		uid := p.User.ID
		base := time.Now().UTC().Add(-time.Hour)
		ser := mkItem(t, db, model.Item{ID: "r3-mv-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Move", IsFolder: true})
		se := mkItem(t, db, model.Item{ID: "r3-mv-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
		e1 := mkItem(t, db, model.Item{ID: "r3-mv-e1", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
		e2 := mkItem(t, db, model.Item{ID: "r3-mv-e2", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
		mkUD(t, db, uid, e1.ID, true, 0, &base, base, false)
		if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
			t.Fatal(err)
		}
		if err := db.Gorm.Model(&model.Item{}).Where("id = ?", e2.ID).Update("library_id", lib2).Error; err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		mask := dtoFieldsBasic()
		out, total, err := h.buildResumeDTOsMergedE(req, p, []string{lib1, lib2}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
		if err != nil {
			t.Fatal(err)
		}
		if total != 1 || len(out) != 1 || out[0]["Id"] != e2.ID {
			t.Fatalf("moved candidate mismatch: total=%d out=%v", total, out)
		}
		var row model.UserSeriesProgress
		if err := db.Gorm.Where("user_id = ? AND series_id = ?", uid, ser.ID).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.NextUpLibraryID != lib2 {
			t.Fatalf("materialized nextup library=%q want %q", row.NextUpLibraryID, lib2)
		}
	})

	t.Run("empty series id resolves current season", func(t *testing.T) {
		h, db, p, lib1, _ := setupProgressTestHandler(t)
		uid := p.User.ID
		base := time.Now().UTC().Add(-time.Hour)
		ser := mkItem(t, db, model.Item{ID: "r3-sf-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Fallback", IsFolder: true})
		se := mkItem(t, db, model.Item{ID: "r3-sf-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
		e1 := mkItem(t, db, model.Item{ID: "r3-sf-e1", LibraryID: lib1, ParentID: se.ID, SeriesID: "", SeasonID: se.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
		e2 := mkItem(t, db, model.Item{ID: "r3-sf-e2", LibraryID: lib1, ParentID: se.ID, SeriesID: "", SeasonID: se.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
		mkUD(t, db, uid, e1.ID, true, 0, &base, base, false)
		if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
			t.Fatal(err)
		}
		ser2 := mkItem(t, db, model.Item{ID: "r3-sf-s2", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Fallback2", IsFolder: true})
		if err := db.Gorm.Model(&model.Item{}).Where("id = ?", se.ID).Update("series_id", ser2.ID).Error; err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		mask := dtoFieldsBasic()
		out, total, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
		if err != nil {
			t.Fatal(err)
		}
		if total != 1 || len(out) != 1 || out[0]["Id"] != e2.ID {
			t.Fatalf("season fallback mismatch: total=%d out=%v", total, out)
		}
		var row model.UserSeriesProgress
		if err := db.Gorm.Where("user_id = ? AND series_id = ?", uid, ser2.ID).First(&row).Error; err != nil {
			t.Fatal(err)
		}
		if row.ResumeItemID != e2.ID {
			t.Fatalf("fallback row resume=%q want %q", row.ResumeItemID, e2.ID)
		}
	})

	t.Run("same item dual ownership does not overwrite expected key", func(t *testing.T) {
		h, db, p, lib1, _ := setupProgressTestHandler(t)
		uid := p.User.ID
		base := time.Now().UTC().Add(-time.Hour)
		ser := mkItem(t, db, model.Item{ID: "r3-dup-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Dup", IsFolder: true})
		se := mkItem(t, db, model.Item{ID: "r3-dup-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
		e1 := mkItem(t, db, model.Item{ID: "r3-dup-e1", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
		e2 := mkItem(t, db, model.Item{ID: "r3-dup-e2", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
		mkUD(t, db, uid, e1.ID, true, 0, &base, base, false)
		if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
			t.Fatal(err)
		}
		at := base.Add(5 * time.Minute)
		for _, key := range []string{"ghost-a", "ghost-b"} {
			row := model.UserSeriesProgress{
				UserID: uid, SeriesID: key, LibraryID: lib1, ResumeItemID: e2.ID, ResumeKind: "next_up",
				ResumeActivityAt: &at, NextUpItemID: e2.ID, RuleVersion: progress.RuleVersion(db), UpdatedAt: at,
			}
			if err := db.Gorm.Create(&row).Error; err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		mask := dtoFieldsBasic()
		out, total, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
		if err != nil {
			t.Fatal(err)
		}
		if total != 1 || len(out) != 1 || out[0]["Id"] != e2.ID {
			t.Fatalf("dual ownership mismatch: total=%d out=%v", total, out)
		}
		var ghost int64
		_ = db.Gorm.Model(&model.UserSeriesProgress{}).Where("user_id = ? AND series_id IN ?", uid, []string{"ghost-a", "ghost-b"}).Count(&ghost).Error
		if ghost != 0 {
			t.Fatalf("ghost rows were not cleaned up: %d", ghost)
		}
	})
}

func TestP103RuleSnapshotKeysAndThresholds(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	ctx1, _, err := h.captureCacheSnapshot(context.Background(), p, uid)
	if err != nil {
		t.Fatal(err)
	}
	mask := dtoFieldsBasic()
	rk1, err := h.resumeCacheKey(ctx1, p, uid, []string{lib1}, "", 0, 20, "", "", "", "", mask, false, "")
	if err != nil {
		t.Fatal(err)
	}
	nk1, err := h.nextUpCacheKey(ctx1, p, uid, []string{lib1}, "", "", 0, 20, mask, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SetSetting("min_resume_pct", "10", false); err != nil {
		t.Fatal(err)
	}
	ctx2, _, err := h.captureCacheSnapshot(context.Background(), p, uid)
	if err != nil {
		t.Fatal(err)
	}
	rk2, err := h.resumeCacheKey(ctx2, p, uid, []string{lib1}, "", 0, 20, "", "", "", "", mask, false, "")
	if err != nil {
		t.Fatal(err)
	}
	nk2, err := h.nextUpCacheKey(ctx2, p, uid, []string{lib1}, "", "", 0, 20, mask, "")
	if err != nil {
		t.Fatal(err)
	}
	if rk1 == rk2 || nk1 == nk2 {
		t.Fatalf("rule version missing from resume/nextup cache keys: r=%v n=%v", rk1 == rk2, nk1 == nk2)
	}
	custom := progress.Rule{MinResumePct: 30, MaxResumePct: 80, MinResumeDurationSeconds: 120, MinResumeUnknownSeconds: 30, Version: "custom-v"}
	ctx3 := progress.WithRuleSnapshot(context.Background(), custom)
	if th := h.resumeThresholdsCtx(ctx3); th.MinResumePct != 30 || th.MaxResumePct != 80 {
		t.Fatalf("rule snapshot not honored by thresholds: %+v", th)
	}
}

func TestP104BuildCancellationReleasesSlot(t *testing.T) {
	h := &Handler{cache: nil, cacheFlights: make(map[string]*jsonFlightCall), cacheBuildSem: make(chan struct{}, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, _, err := h.getOrBuildRaw(ctx, "cancel:key", time.Minute, func(bctx context.Context) (any, error) {
			close(started)
			<-bctx.Done()
			return nil, bctx.Err()
		})
		done <- err
	}()
	<-started
	cancel()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("expected canceled build error")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled build did not return")
	}
	var calls int32
	raw, _, err := h.getOrBuildRaw(context.Background(), "cancel:key", time.Minute, func(context.Context) (any, error) {
		atomic.AddInt32(&calls, 1)
		return gin.H{"ok": true}, nil
	})
	if err != nil || !strings.Contains(string(raw), `"ok":true`) || atomic.LoadInt32(&calls) != 1 {
		t.Fatalf("build slot not released after cancellation: raw=%s err=%v calls=%d", raw, err, calls)
	}
}

var _ = gorm.ErrRecordNotFound
