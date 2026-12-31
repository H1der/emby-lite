package emby

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/cache"
	"emby-lite/internal/database"
	"emby-lite/internal/enhance"
	"emby-lite/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func finalUserDataActivityEqual(ud model.UserData) bool {
	if ud.LastActivityAt == nil {
		return false
	}
	if ud.LastPlayedAt != nil && !ud.LastPlayedAt.IsZero() {
		return ud.LastActivityAt.Equal(*ud.LastPlayedAt)
	}
	return ud.LastActivityAt.Equal(ud.UpdatedAt)
}

func TestFinalResumeTiePaginationMatchesLegacy(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Date(2025, 3, 1, 12, 0, 0, 0, time.UTC)
	for i := 1; i <= 41; i++ {
		sid := fmt.Sprintf("final-tie-s%02d", i)
		eid := fmt.Sprintf("final-tie-e%02d", i)
		mkItem(t, db, model.Item{ID: sid, LibraryID: lib1, ParentID: lib1, Type: "Series", Name: sid, IsFolder: true})
		mkItem(t, db, model.Item{ID: eid, LibraryID: lib1, ParentID: sid, SeriesID: sid, Type: "Episode", Name: eid, SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
		at := base
		mkUD(t, db, uid, eid, false, 1200*1e7, &at, base.Add(time.Duration(i)*time.Minute), false)
	}
	movie := mkItem(t, db, model.Item{ID: "final-tie-movie", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Movie", RuntimeTicks: 3000 * 1e7})
	at := base
	mkUD(t, db, uid, movie.ID, false, 1200*1e7, &at, base.Add(25*time.Minute), false)
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	mask := dtoFieldsBasic()
	var allIDs []string
	seen := map[string]bool{}
	for _, start := range []int{0, 20, 40} {
		opts := resumeQueryOpts{StartIndex: start, Limit: 20, Mask: mask, HasMask: true}
		newOut, newTotal, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, opts)
		if err != nil {
			t.Fatalf("new start=%d: %v", start, err)
		}
		oldOut, oldTotal, err := h.buildResumeDTOsMergedLegacyE(req, p, []string{lib1}, opts)
		if err != nil {
			t.Fatalf("legacy start=%d: %v", start, err)
		}
		if newTotal != oldTotal || newTotal != int64(42) {
			t.Fatalf("start=%d total new=%d old=%d want=42", start, newTotal, oldTotal)
		}
		nb, _ := json.Marshal(newOut)
		ob, _ := json.Marshal(oldOut)
		if string(nb) != string(ob) {
			t.Fatalf("start=%d new/legacy mismatch:\nnew=%s\nold=%s", start, nb, ob)
		}
		for _, it := range newOut {
			id := it["Id"].(string)
			if seen[id] {
				t.Fatalf("duplicate item across pages: %s", id)
			}
			seen[id] = true
			allIDs = append(allIDs, id)
		}
	}
	if len(allIDs) != 42 || len(seen) != 42 {
		t.Fatalf("paged unique ids=%d total=%d want 42", len(seen), len(allIDs))
	}
	if allIDs[0] != "final-tie-e41" {
		t.Fatalf("first item=%s want newest tie-winner final-tie-e41", allIDs[0])
	}
}

func TestFinalResumeSoftDeletedTailExcludedFromTotal(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-time.Hour)
	var firstEpisode string
	for i := 1; i <= 41; i++ {
		sid := fmt.Sprintf("final-sd-s%02d", i)
		eid := fmt.Sprintf("final-sd-e%02d", i)
		mkItem(t, db, model.Item{ID: sid, LibraryID: lib1, ParentID: lib1, Type: "Series", Name: sid, IsFolder: true})
		mkItem(t, db, model.Item{ID: eid, LibraryID: lib1, ParentID: sid, SeriesID: sid, Type: "Episode", Name: eid, SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
		at := base
		mkUD(t, db, uid, eid, false, 1200*1e7, &at, base.Add(time.Duration(i)*time.Minute), false)
		if i == 1 {
			firstEpisode = eid
		}
	}
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	// Read the first page before invalidating a candidate outside its window.
	warmReq := httptest.NewRequest(http.MethodGet, "/", nil)
	warmMask := dtoFieldsBasic()
	if out, total, err := h.buildResumeDTOsMergedE(warmReq, p, []string{lib1}, resumeQueryOpts{Limit: 20, Mask: warmMask, HasMask: true}); err != nil || total != 41 || len(out) != 20 {
		t.Fatalf("pre-delete warm cache total=%d len=%d err=%v want total=41 len=20", total, len(out), err)
	}
	if err := db.Gorm.Model(&model.Item{}).Where("id = ?", firstEpisode).Update("soft_deleted_at", time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	mask := dtoFieldsBasic()
	var ids []string
	for _, start := range []int{0, 20} {
		out, total, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, resumeQueryOpts{StartIndex: start, Limit: 20, Mask: mask, HasMask: true})
		if err != nil {
			t.Fatal(err)
		}
		if total != 40 {
			t.Fatalf("start=%d total=%d want 40 (soft-deleted tail must not inflate total)", start, total)
		}
		if start == 0 && len(out) != 20 {
			t.Fatalf("start0 len=%d want20", len(out))
		}
		if start == 20 && len(out) != 20 {
			t.Fatalf("start20 len=%d want20 total40", len(out))
		}
		for _, it := range out {
			id := it["Id"].(string)
			if id == firstEpisode {
				t.Fatalf("soft-deleted episode returned")
			}
			ids = append(ids, id)
		}
	}
	if len(ids) != 40 {
		t.Fatalf("unique page ids=%d want 40", len(ids))
	}
}

func TestFinalNextUpInvalidSecondCandidateExcluded(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-2 * time.Hour)
	makeSeries := func(tag string, at time.Time) (string, string) {
		sid := "final-nu-s-" + tag
		se := "final-nu-se-" + tag
		e1 := "final-nu-e1-" + tag
		e2 := "final-nu-e2-" + tag
		mkItem(t, db, model.Item{ID: sid, LibraryID: lib1, ParentID: lib1, Type: "Series", Name: sid, IsFolder: true})
		mkItem(t, db, model.Item{ID: se, LibraryID: lib1, ParentID: sid, SeriesID: sid, Type: "Season", Name: se, SeasonNum: 1, IsFolder: true})
		mkItem(t, db, model.Item{ID: e1, LibraryID: lib1, ParentID: se, SeriesID: sid, SeasonID: se, Type: "Episode", Name: e1, SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
		mkItem(t, db, model.Item{ID: e2, LibraryID: lib1, ParentID: se, SeriesID: sid, SeasonID: se, Type: "Episode", Name: e2, SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
		mkUD(t, db, uid, e1, true, 0, &at, at, false)
		return e1, e2
	}
	_, e2a := makeSeries("a", base.Add(30*time.Minute))
	_, e2b := makeSeries("b", base)
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Model(&model.Item{}).Where("id = ?", e2b).Update("soft_deleted_at", time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	out, total, err := h.buildNextUpDTOsPagedMaskE(req, p, []string{lib1}, "", "", 0, 1, dtoFieldsBasic())
	if err != nil {
		t.Fatal(err)
	}
	if total != 1 || len(out) != 1 || out[0]["Id"] != e2a {
		t.Fatalf("nextup total=%d len=%d out=%v want total1 first=%s (invalid second excluded)", total, len(out), out, e2a)
	}
}

func TestFinalUserDataActivitySyncClearResumeAnd201Window(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-5 * time.Hour)
	ser := mkItem(t, db, model.Item{ID: "final-201-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Final201", IsFolder: true})
	season := mkItem(t, db, model.Item{ID: "final-201-se", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	for i := 1; i <= 201; i++ {
		id := fmt.Sprintf("final-201-e%03d", i)
		mkItem(t, db, model.Item{ID: id, LibraryID: lib1, ParentID: season.ID, SeriesID: ser.ID, SeasonID: season.ID, Type: "Episode", Name: id, SeasonNum: 1, EpisodeNum: i, RuntimeTicks: 3000 * 1e7, AddedAt: base})
		ud := model.UserData{
			UserID:    uid,
			ItemID:    id,
			Played:    true,
			UpdatedAt: base.Add(time.Duration(i) * time.Minute),
		}
		// Every odd record intentionally has no LastPlayedAt (imported history shape).
		if i%2 == 0 {
			tm := base.Add(time.Duration(i) * time.Minute)
			ud.LastPlayedAt = &tm
		}
		if err := db.Gorm.Create(&ud).Error; err != nil {
			t.Fatal(err)
		}
		var stored model.UserData
		if err := db.Gorm.Where("user_id = ? AND item_id = ?", uid, id).First(&stored).Error; err != nil {
			t.Fatal(err)
		}
		if !finalUserDataActivityEqual(stored) {
			t.Fatalf("ORM create did not sync last_activity_at for %s: %+v", id, stored)
		}
	}
	nextID := "final-201-e202"
	mkItem(t, db, model.Item{ID: nextID, LibraryID: lib1, ParentID: season.ID, SeriesID: ser.ID, SeasonID: season.ID, Type: "Episode", Name: nextID, SeasonNum: 1, EpisodeNum: 202, RuntimeTicks: 3000 * 1e7, AddedAt: base})
	// Old series outside 200-row window.
	serB := mkItem(t, db, model.Item{ID: "final-201-sb", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "B", IsFolder: true})
	seB := mkItem(t, db, model.Item{ID: "final-201-seb", LibraryID: lib1, ParentID: serB.ID, SeriesID: serB.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	eB1 := mkItem(t, db, model.Item{ID: "final-201-eb1", LibraryID: lib1, ParentID: seB.ID, SeriesID: serB.ID, SeasonID: seB.ID, Type: "Episode", Name: "B1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7, AddedAt: base})
	mkItem(t, db, model.Item{ID: "final-201-eb2", LibraryID: lib1, ParentID: seB.ID, SeriesID: serB.ID, SeasonID: seB.ID, Type: "Episode", Name: "B2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7, AddedAt: base})
	old := base.Add(-time.Hour)
	mkUD(t, db, uid, eB1.ID, true, 0, &old, old, false)
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	newOut, newTotal, err := h.buildNextUpDTOsPagedMaskE(req, p, []string{lib1}, "", "", 0, 20, dtoFieldsBasic())
	if err != nil {
		t.Fatal(err)
	}
	oldOut, oldTotal, err := h.buildNextUpDTOsPagedMaskLegacyE(req, p, []string{lib1}, "", "", 0, 20, dtoFieldsBasic())
	if err != nil {
		t.Fatal(err)
	}
	if newTotal != oldTotal || newTotal != 1 || len(newOut) != 1 || newOut[0]["Id"] != oldOut[0]["Id"] {
		nb, _ := json.Marshal(newOut)
		ob, _ := json.Marshal(oldOut)
		t.Fatalf("201-window mismatch newTotal=%d oldTotal=%d new=%s old=%s", newTotal, oldTotal, nb, ob)
	}
	if newOut[0]["Id"] != nextID {
		t.Fatalf("201-window next id=%v want %s", newOut[0]["Id"], nextID)
	}

	// ClearResume map-update path must explicitly sync last_activity_at.
	movieNil := mkItem(t, db, model.Item{ID: "final-clear-nil", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "ClearNil", RuntimeTicks: 3000 * 1e7})
	oldTime := base.Add(-2 * time.Hour)
	udNil := model.UserData{UserID: uid, ItemID: movieNil.ID, Played: true, UpdatedAt: oldTime}
	if err := db.Gorm.Create(&udNil).Error; err != nil {
		t.Fatal(err)
	}
	movieHL := mkItem(t, db, model.Item{ID: "final-clear-hl", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "ClearHL", RuntimeTicks: 3000 * 1e7})
	last := base.Add(-3 * time.Hour)
	udHL := model.UserData{UserID: uid, ItemID: movieHL.ID, Played: true, LastPlayedAt: &last, UpdatedAt: oldTime}
	if err := db.Gorm.Create(&udHL).Error; err != nil {
		t.Fatal(err)
	}
	for _, itemID := range []string{movieNil.ID, movieHL.ID} {
		c, w := r2GinCtx(http.MethodDelete, "/Users/"+uid+"/Items/"+itemID+"/Resume", nil)
		c.Params = append(c.Params, gin.Param{Key: "userId", Value: uid}, gin.Param{Key: "itemId", Value: itemID})
		c.Set(principalCtxKey, p)
		h.ClearResume(c)
		c.Writer.WriteHeaderNow()
		if w.Code != http.StatusNoContent {
			t.Fatalf("ClearResume %s status=%d", itemID, w.Code)
		}
	}
	var afterNil, afterHL model.UserData
	_ = db.Gorm.Where("user_id = ? AND item_id = ?", uid, movieNil.ID).First(&afterNil).Error
	_ = db.Gorm.Where("user_id = ? AND item_id = ?", uid, movieHL.ID).First(&afterHL).Error
	if !finalUserDataActivityEqual(afterNil) {
		t.Fatalf("ClearResume(nil last_played) diverged: %+v", afterNil)
	}
	if !finalUserDataActivityEqual(afterHL) || afterHL.LastActivityAt == nil || !afterHL.LastActivityAt.Equal(last) {
		t.Fatalf("ClearResume(last_played) diverged: %+v want last_activity=%v", afterHL, last)
	}
}

func TestFinalViewsConfigSnapshotAtomicityAndErrors(t *testing.T) {
	h, db, p, lib1, lib2 := setupProgressTestHandler(t)
	uid := p.User.ID
	ctx := context.Background()
	cfg := defaultUserConfig()
	cfg.OrderedViews = []string{lib2, lib1}
	if err := h.saveUserConfig(uid, cfg); err != nil {
		t.Fatal(err)
	}
	snapA, err := h.buildViewsConfigSnapshot(ctx, p, uid, []string{lib1, lib2})
	if err != nil {
		t.Fatal(err)
	}
	keyA, err := h.viewsCacheKeyWithSnapshot(ctx, p, uid, []string{lib1, lib2}, false, false, snapA)
	if err != nil {
		t.Fatal(err)
	}
	payloadA, err := h.buildUserViewsItemsWithSnapshot(ctx, p, []string{lib1, lib2}, false, false, snapA)
	if err != nil {
		t.Fatal(err)
	}
	if len(payloadA) != 2 || payloadA[0]["Id"] != lib2 || payloadA[1]["Id"] != lib1 {
		t.Fatalf("snapshot A order=%v", payloadA)
	}
	cfg.OrderedViews = []string{lib1, lib2}
	if err := h.saveUserConfig(uid, cfg); err != nil {
		t.Fatal(err)
	}
	snapB, err := h.buildViewsConfigSnapshot(ctx, p, uid, []string{lib1, lib2})
	if err != nil {
		t.Fatal(err)
	}
	keyB, _ := h.viewsCacheKeyWithSnapshot(ctx, p, uid, []string{lib1, lib2}, false, false, snapB)
	if keyB == keyA {
		t.Fatal("config change did not rotate views cache key")
	}
	// Simulate an in-flight request started under A: its build must still use A's snapshot even after B was saved.
	payloadA2, err := h.buildUserViewsItemsWithSnapshot(ctx, p, []string{lib1, lib2}, false, false, snapA)
	if err != nil {
		t.Fatal(err)
	}
	if payloadA2[0]["Id"] != lib2 || payloadA2[1]["Id"] != lib1 {
		t.Fatalf("in-flight snapshot A polluted by config B: %v", payloadA2)
	}
	// Switch back to A: same key and same payload identity.
	cfg.OrderedViews = []string{lib2, lib1}
	if err := h.saveUserConfig(uid, cfg); err != nil {
		t.Fatal(err)
	}
	snapA2, err := h.buildViewsConfigSnapshot(ctx, p, uid, []string{lib1, lib2})
	if err != nil {
		t.Fatal(err)
	}
	keyA2, _ := h.viewsCacheKeyWithSnapshot(ctx, p, uid, []string{lib1, lib2}, false, false, snapA2)
	if keyA2 != keyA {
		t.Fatalf("A->B->A key changed: %s vs %s", keyA2, keyA)
	}
	// Favorite/userRev change must keep Views key hot.
	h.bumpUserDataRev(ctx, uid)
	snapHot, _ := h.buildViewsConfigSnapshot(ctx, p, uid, []string{lib1, lib2})
	keyHot, _ := h.viewsCacheKeyWithSnapshot(ctx, p, uid, []string{lib1, lib2}, false, false, snapHot)
	if keyHot != keyA {
		t.Fatalf("favorite/userRev change busted Views key: %s vs %s", keyHot, keyA)
	}
	// Enforced admin ordering must be included without allowing personal fallback.
	other := model.User{ID: "u-final-ord", Username: "final-ord", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC()}
	if err := db.Gorm.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	pOther := &auth.Principal{User: &other, Policy: auth.EffectivePolicy{AllowPlayback: true, CanViewHidden: true}}
	personal := defaultUserConfig()
	personal.OrderedViews = []string{lib2, lib1}
	if err := h.saveUserConfig(other.ID, personal); err != nil {
		t.Fatal(err)
	}
	adminCfg := defaultUserConfig()
	adminCfg.OrderedViews = []string{lib1, lib2}
	if err := h.saveUserConfig(uid, adminCfg); err != nil {
		t.Fatal(err)
	}
	h.enhance = enhance.NewService(db)
	en := h.enhance.GetConfig()
	en.EnforceLibraryOrder = true
	if _, err := h.enhance.SaveConfig(en); err != nil {
		t.Fatal(err)
	}
	enforcedSnap, err := h.buildViewsConfigSnapshot(ctx, pOther, other.ID, []string{lib1, lib2})
	if err != nil {
		t.Fatal(err)
	}
	if len(enforcedSnap.OrderedViews) != 2 || enforcedSnap.OrderedViews[0] != lib1 {
		t.Fatalf("enforced admin order not captured: %v", enforcedSnap.OrderedViews)
	}
	// Invalid config JSON must error out and never fall back to personal order or cache.
	if err := db.Gorm.Model(&model.UserSetting{}).Where("user_id = ? AND key = ?", uid, userConfigSettingKey).Update("value", "{invalid").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := h.buildViewsConfigSnapshot(ctx, pOther, other.ID, []string{lib1, lib2}); err == nil {
		t.Fatal("expected enforced admin config read error to propagate")
	}
	if err := db.Gorm.Model(&model.UserSetting{}).Where("user_id = ? AND key = ?", uid, userConfigSettingKey).Update("value", "{invalid").Error; err != nil {
		t.Fatal(err)
	}
	if _, err := h.buildViewsConfigSnapshot(ctx, p, uid, []string{lib1, lib2}); err == nil {
		t.Fatal("expected invalid personal config error to propagate")
	}
	if key, err := h.viewsCacheKey(ctx, p, uid, []string{lib1, lib2}, false, false); err == nil {
		t.Fatalf("expected viewsCacheKey error, got %q", key)
	}
	if _, err := h.buildViewsPayload(ctx, p, []string{lib1, lib2}, false, false); err == nil {
		t.Fatal("expected buildViewsPayload error")
	}
}

func TestFinalViewsCoverContextCancelNoCacheFill(t *testing.T) {
	h, db, _, lib1, lib2 := setupProgressTestHandler(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	imgs, err := h.firstPrimaryImagesForLibrariesCtx(ctx, []string{lib1, lib2})
	if !errors.Is(err, context.Canceled) || len(imgs) != 0 {
		t.Fatalf("canceled cover batch err=%v imgs=%v", err, imgs)
	}
	if h.libraryCoverKnownEmpty(lib1) || h.libraryCoverKnownEmpty(lib2) {
		t.Fatal("canceled context populated negative cover cache")
	}
	rev := db.GetLibraryRevision()
	if _, ok := h.libraryCoverCached(lib1, rev); ok {
		t.Fatal("canceled context populated positive cover cache")
	}
	// Add a real image and ensure a live context still populates the cache.
	it := mkItem(t, db, model.Item{ID: "final-cover-it", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Cover", AddedAt: time.Now().UTC()})
	if err := db.Gorm.Create(&model.ItemImage{ID: "final-cover-img", ItemID: it.ID, Kind: "Primary", IndexNum: 0, SourceType: "local", SourceRef: "/x.jpg", Tag: "cover-tag"}).Error; err != nil {
		t.Fatal(err)
	}
	got, err := h.firstPrimaryImagesForLibrariesCtx(context.Background(), []string{lib1})
	if err != nil || got[lib1].Tag != "cover-tag" {
		t.Fatalf("live cover fetch got=%v err=%v", got, err)
	}
	if _, ok := h.libraryCoverCached(lib1, rev); !ok {
		t.Fatal("live cover fetch did not populate positive cache")
	}
}

func TestFinalResumeRewatchOldEpisodeAndMovieMixMatchesLegacy(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Date(2025, 4, 1, 8, 0, 0, 0, time.UTC)
	ser := mkItem(t, db, model.Item{ID: "final-rw-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Rewatch", IsFolder: true})
	se := mkItem(t, db, model.Item{ID: "final-rw-se", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	e1 := mkItem(t, db, model.Item{ID: "final-rw-e1", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	e2 := mkItem(t, db, model.Item{ID: "final-rw-e2", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	t1 := base.Add(10 * time.Minute)
	mkUD(t, db, uid, e1.ID, true, 0, &t1, t1, false)
	t2 := base.Add(20 * time.Minute)
	mkUD(t, db, uid, e2.ID, false, 1200*1e7, &t2, t2, false)
	// Rewatch old episode E1 after E2 was played.
	t3 := base.Add(40 * time.Minute)
	if err := db.Gorm.Model(&model.UserData{}).Where("user_id = ? AND item_id = ?", uid, e1.ID).Updates(map[string]any{
		"played": false, "position_ticks": 900 * 1e7, "last_played_at": t3, "updated_at": t3,
	}).Error; err != nil {
		t.Fatal(err)
	}
	movie := mkItem(t, db, model.Item{ID: "final-rw-movie", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "RW Movie", RuntimeTicks: 6000 * 1e7})
	tm := base.Add(30 * time.Minute)
	mkUD(t, db, uid, movie.ID, false, 1200*1e7, &tm, tm, false)
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, start := range []int{0, 1} {
		opts := resumeQueryOpts{StartIndex: start, Limit: 2, Mask: dtoFieldsBasic(), HasMask: true}
		newOut, newTotal, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, opts)
		if err != nil {
			t.Fatal(err)
		}
		oldOut, oldTotal, err := h.buildResumeDTOsMergedLegacyE(req, p, []string{lib1}, opts)
		if err != nil {
			t.Fatal(err)
		}
		if newTotal != oldTotal {
			t.Fatalf("start=%d total new=%d old=%d", start, newTotal, oldTotal)
		}
		nb, _ := json.Marshal(newOut)
		ob, _ := json.Marshal(oldOut)
		if string(nb) != string(ob) {
			t.Fatalf("start=%d rewatch+movie mismatch:\nnew=%s\nold=%s", start, nb, ob)
		}
	}
	first, total, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, resumeQueryOpts{Limit: 10, Mask: dtoFieldsBasic(), HasMask: true})
	if err != nil {
		t.Fatal(err)
	}
	if total != 2 || len(first) != 2 || first[0]["Id"] != e1.ID {
		t.Fatalf("rewatch winner/total mismatch total=%d out=%v", total, first)
	}
}

func TestFinalResumeProbeNoStaleReuseAcrossMutations(t *testing.T) {
	type fixture struct {
		h        *Handler
		db       *database.DB
		p        *auth.Principal
		lib1     string
		lib2     string
		episodes []string
		base     time.Time
	}
	setup := func(t *testing.T) fixture {
		t.Helper()
		h, db, p, lib1, lib2 := setupProgressTestHandler(t)
		uid := p.User.ID
		base := time.Now().UTC().Add(-2 * time.Hour)
		episodes := make([]string, 0, 41)
		for i := 1; i <= 41; i++ {
			sid := fmt.Sprintf("final-probe-s%02d", i)
			eid := fmt.Sprintf("final-probe-e%02d", i)
			mkItem(t, db, model.Item{ID: sid, LibraryID: lib1, ParentID: lib1, Type: "Series", Name: sid, IsFolder: true})
			mkItem(t, db, model.Item{ID: eid, LibraryID: lib1, ParentID: sid, SeriesID: sid, Type: "Episode", Name: eid, SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
			at := base.Add(-time.Duration(i) * time.Minute)
			mkUD(t, db, uid, eid, false, 1200*1e7, &at, at, false)
			episodes = append(episodes, eid)
		}
		// Ensure the mutation timestamp used below is strictly below a global
		// item max in another library, reproducing the old MAX-fingerprint
		// collision without relying on a probe cache.
		later := base.Add(48 * time.Hour)
		dummy := mkItem(t, db, model.Item{ID: "final-probe-lib2-newer", LibraryID: lib2, ParentID: lib2, Type: "Movie", Name: "Newer", AddedAt: later})
		if err := db.Gorm.Exec("UPDATE items SET updated_at = ?, soft_deleted_at = ? WHERE id = ?", later, later, dummy.ID).Error; err != nil {
			t.Fatal(err)
		}
		if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
			t.Fatal(err)
		}
		return fixture{h: h, db: db, p: p, lib1: lib1, lib2: lib2, episodes: episodes, base: base}
	}
	warm := func(t *testing.T, f fixture) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		out, total, err := f.h.buildResumeDTOsMergedE(req, f.p, []string{f.lib1}, resumeQueryOpts{Limit: 20, Mask: dtoFieldsBasic(), HasMask: true})
		if err != nil || total != 41 || len(out) != 20 {
			t.Fatalf("pre-mutation total=%d len=%d err=%v want total=41 len=20", total, len(out), err)
		}
		tail, _, err := f.h.buildResumeDTOsMergedE(req, f.p, []string{f.lib1}, resumeQueryOpts{StartIndex: 40, Limit: 1})
		if err != nil || len(tail) != 1 || tail[0]["Id"] != f.episodes[40] {
			t.Fatalf("expected mutation target in position 41, got %v, err=%v", tail, err)
		}
	}
	expectTotal40 := func(t *testing.T, f fixture, goneID string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		out, total, err := f.h.buildResumeDTOsMergedE(req, f.p, []string{f.lib1}, resumeQueryOpts{Limit: 20, Mask: dtoFieldsBasic(), HasMask: true})
		if err != nil {
			t.Fatal(err)
		}
		if total != 40 || len(out) != 20 {
			t.Fatalf("post-mutation total=%d len=%d want total=40 len=20", total, len(out))
		}
		for _, it := range out {
			if it["Id"] == goneID {
				t.Fatalf("invalidated item %s was returned", goneID)
			}
		}
	}
	t.Run("non-max-timestamp-soft-delete", func(t *testing.T) {
		f := setup(t)
		warm(t, f)
		old := f.base.Add(-time.Hour)
		if err := f.db.Gorm.Exec("UPDATE items SET soft_deleted_at = ? WHERE id = ?", old, f.episodes[40]).Error; err != nil {
			t.Fatal(err)
		}
		expectTotal40(t, f, f.episodes[40])
	})
	t.Run("move-library", func(t *testing.T) {
		f := setup(t)
		warm(t, f)
		if err := f.db.Gorm.Exec("UPDATE items SET library_id = ? WHERE id = ?", f.lib2, f.episodes[40]).Error; err != nil {
			t.Fatal(err)
		}
		expectTotal40(t, f, f.episodes[40])
	})
	t.Run("hard-delete-non-max-row", func(t *testing.T) {
		f := setup(t)
		warm(t, f)
		if err := f.db.Gorm.Exec("DELETE FROM items WHERE id = ?", f.episodes[40]).Error; err != nil {
			t.Fatal(err)
		}
		expectTotal40(t, f, f.episodes[40])
	})
	t.Run("writer-commits-between-count-and-window", func(t *testing.T) {
		f := setup(t)
		uid := f.p.User.ID
		ctx, _, err := f.h.captureCacheSnapshot(context.Background(), f.p, uid)
		if err != nil {
			t.Fatal(err)
		}
		// Run a second connection's write after SQLite has established the
		// count snapshot. No sleeps or scheduling assumptions are needed.
		const callback = "test:resume_writer_after_count"
		var counts int
		if err := f.db.Read().Callback().Row().After("gorm:row").Register(callback, func(tx *gorm.DB) {
			query := strings.ToLower(tx.Statement.SQL.String())
			if !strings.Contains(query, "as base_count") || !strings.Contains(query, "as valid_count") {
				return
			}
			counts++
			if counts == 1 {
				if err := f.db.Gorm.Exec("DELETE FROM items WHERE id = ?", f.episodes[0]).Error; err != nil {
					t.Fatal(err)
				}
				if err := f.db.BumpLibraryRevisionErr(); err != nil {
					t.Fatal(err)
				}
			}
		}); err != nil {
			t.Fatal(err)
		}
		defer f.db.Read().Callback().Row().Remove(callback)
		const key = "test:resume:inflight"
		raw, hit, err := f.h.getOrBuildRaw(ctx, key, time.Minute, func(ctx context.Context) (any, error) {
			req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/", nil)
			return f.h.buildResumePayload(req, f.p, []string{f.lib1}, resumeQueryOpts{Limit: 20}, false)
		})
		if err != nil || hit || counts != 1 {
			t.Fatalf("aggregate queries=%d hit=%v err=%v", counts, hit, err)
		}
		var page struct {
			TotalRecordCount int
			Items            []struct{ ID string }
		}
		if err := json.Unmarshal(raw, &page); err != nil || page.TotalRecordCount != 41 || len(page.Items) != 20 || page.Items[0].ID != f.episodes[0] {
			t.Fatalf("inconsistent pre-write page: %+v err=%v", page, err)
		}
		if _, ok := f.h.cache.Get(ctx, key); ok {
			t.Fatal("published page after library revision changed")
		}
		expectTotal40(t, f, f.episodes[0])
	})
}

type viewsCacheRecorder struct {
	cache.Store
	gets, sets int
}

func (s *viewsCacheRecorder) Get(ctx context.Context, key string) ([]byte, bool) {
	s.gets++
	return s.Store.Get(ctx, key)
}

func (s *viewsCacheRecorder) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	s.sets++
	return s.Store.Set(ctx, key, value, ttl)
}

func TestFinalEnforcedViewsOrderPrimaryQueryErrorPropagates(t *testing.T) {
	h, db, p, lib1, lib2 := setupProgressTestHandler(t)
	other := model.User{ID: "u-final-other-admin", Username: "other-admin", PasswordHash: "x", IsAdmin: true, CreatedAt: time.Now().UTC().Add(-time.Hour), UpdatedAt: time.Now().UTC().Add(-time.Hour)}
	if err := db.Gorm.Create(&other).Error; err != nil {
		t.Fatal(err)
	}
	otherCfg := defaultUserConfig()
	otherCfg.OrderedViews = []string{lib2, lib1}
	if err := h.saveUserConfig(other.ID, otherCfg); err != nil {
		t.Fatal(err)
	}
	primaryCfg := defaultUserConfig()
	primaryCfg.OrderedViews = []string{lib1, lib2}
	if err := h.saveUserConfig(p.User.ID, primaryCfg); err != nil {
		t.Fatal(err)
	}
	h.enhance = enhance.NewService(db)
	en := h.enhance.GetConfig()
	en.EnforceLibraryOrder = true
	if _, err := h.enhance.SaveConfig(en); err != nil {
		t.Fatal(err)
	}
	pOther := &auth.Principal{User: &other, Policy: auth.EffectivePolicy{AllowPlayback: true, CanViewHidden: true}}
	type requestKey struct{}
	ctx := context.WithValue(context.Background(), requestKey{}, true)
	recorder := &viewsCacheRecorder{Store: h.cache}
	h.cache = recorder
	request := func() *httptest.ResponseRecorder {
		c, w := r2GinCtx(http.MethodGet, "/Users/"+other.ID+"/Views", gin.Params{{Key: "userId", Value: other.ID}})
		c.Request = c.Request.WithContext(ctx)
		c.Set(principalCtxKey, pOther)
		h.UserViews(c)
		return w
	}
	assertOrder := func(w *httptest.ResponseRecorder, first, second string) {
		t.Helper()
		var got struct{ Items []struct{ ID string } }
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &got) != nil || len(got.Items) != 2 || got.Items[0].ID != first || got.Items[1].ID != second {
			t.Fatalf("want order [%s %s], status=%d body=%s", first, second, w.Code, w.Body.String())
		}
	}
	// Warm the real fallback key while there is no primary admin.
	setPrimary := func(enabled bool) {
		t.Helper()
		if err := db.Gorm.Model(&model.User{}).Where("id = ?", p.User.ID).Update("is_primary_admin", enabled).Error; err != nil {
			t.Fatal(err)
		}
	}
	setPrimary(false)
	assertOrder(request(), lib2, lib1)
	setPrimary(true)
	if recorder.sets != 1 {
		t.Fatalf("expected warm fallback key, writes=%d", recorder.sets)
	}
	recorder.gets, recorder.sets = 0, 0
	const cbName = "test:fail_primary_admin"
	injected := errors.New("injected primary admin lookup failure")
	adminQueries, configQueries := 0, 0
	if err := db.Read().Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
		switch tx.Statement.Dest.(type) {
		case *model.User:
			adminQueries++
			if adminQueries == 1 {
				tx.AddError(injected)
			}
		case *model.UserSetting:
			configQueries++
		default:
			return
		}
		if tx.Statement.Context.Value(requestKey{}) != true {
			t.Error("missing request context on admin or config lookup")
		}
	}); err != nil {
		t.Fatal(err)
	}
	defer db.Read().Callback().Query().Remove(cbName)
	w := request()
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), injected.Error()) || adminQueries != 1 || recorder.gets != 0 || recorder.sets != 0 {
		t.Fatalf("failed lookup: status=%d queries=%d reads=%d writes=%d body=%s", w.Code, adminQueries, recorder.gets, recorder.sets, w.Body.String())
	}
	assertOrder(request(), lib1, lib2)
	if adminQueries != 2 || configQueries != 3 || recorder.sets != 1 {
		t.Fatalf("recovery: admin queries=%d config queries=%d writes=%d", adminQueries, configQueries, recorder.sets)
	}
	assertOrder(request(), lib1, lib2)
	if recorder.sets != 1 {
		t.Fatal("recovered order did not stay cached")
	}
}
