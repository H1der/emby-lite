package emby

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"emby-lite/internal/model"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func r2GinCtx(method, path string, params gin.Params) (*gin.Context, *httptest.ResponseRecorder) {
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(method, path, nil)
	c.Params = params
	return c, w
}

func TestClearResumeSingleItemInvalidatesMaterializedState(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	now := time.Now().UTC().Add(-5 * time.Minute)
	ser := mkItem(t, db, model.Item{ID: "clr-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Clr", IsFolder: true})
	se := mkItem(t, db, model.Item{ID: "clr-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	e1 := mkItem(t, db, model.Item{ID: "clr-e1", LibraryID: lib1, ParentID: se.ID, SeriesID: ser.ID, SeasonID: se.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	mkUD(t, db, uid, e1.ID, false, 1200*1e7, &now, now, false)
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	c, w := r2GinCtx(http.MethodDelete, "/Users/"+uid+"/Items/"+e1.ID+"/Resume", gin.Params{
		{Key: "userId", Value: uid}, {Key: "itemId", Value: e1.ID},
	})
	c.Set(principalCtxKey, p)
	h.ClearResume(c)
	c.Writer.WriteHeaderNow()
	if w.Code != http.StatusNoContent {
		t.Fatalf("ClearResume status=%d body=%s", w.Code, w.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	_, total, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, resumeQueryOpts{Limit: 20, Mask: dtoFieldsBasic(), HasMask: true})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		var row model.UserSeriesProgress
		_ = db.Gorm.Where("user_id = ? AND series_id = ?", uid, ser.ID).First(&row).Error
		t.Fatalf("single-item ClearResume left stale candidate: total=%d row=%+v", total, row)
	}
}

func TestEmptyGlobalWinnerStillSurfacesVisibleLibraryCandidate(t *testing.T) {
	h, db, p, lib1, lib2 := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-time.Hour)
	ser := mkItem(t, db, model.Item{ID: "empty-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Empty", IsFolder: true})
	s1 := mkItem(t, db, model.Item{ID: "empty-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	e1 := mkItem(t, db, model.Item{ID: "empty-e1", LibraryID: lib1, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	e2 := mkItem(t, db, model.Item{ID: "empty-e2", LibraryID: lib1, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	e3 := mkItem(t, db, model.Item{ID: "empty-e3", LibraryID: lib2, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E3", SeasonNum: 1, EpisodeNum: 3, RuntimeTicks: 3000 * 1e7})
	older := base
	newer := base.Add(30 * time.Minute)
	mkUD(t, db, uid, e1.ID, true, 0, &older, older, false)
	mkUD(t, db, uid, e3.ID, true, 0, &newer, newer, false)
	_ = e2
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	mask := dtoFieldsBasic()
	got, gotTotal, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	if err != nil {
		t.Fatal(err)
	}
	want, wantTotal, err := h.buildResumeDTOsMergedLegacyE(req, p, []string{lib1}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	if err != nil {
		t.Fatal(err)
	}
	if gotTotal != wantTotal {
		t.Fatalf("empty-winner scope total mismatch new=%d legacy=%d", gotTotal, wantTotal)
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Fatalf("empty-winner scope mismatch:\nnew=%s\nlegacy=%s", gb, wb)
	}
	if gotTotal != 1 || got[0]["Id"] != e2.ID {
		t.Fatalf("expected visible candidate %s, got total=%d out=%v", e2.ID, gotTotal, got)
	}
}

func TestNextUpTieCursorIDDescUnified(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-time.Hour)
	ser := mkItem(t, db, model.Item{ID: "tie-s", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Tie", IsFolder: true})
	s1 := mkItem(t, db, model.Item{ID: "tie-s1", LibraryID: lib1, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	e1 := mkItem(t, db, model.Item{ID: "tie-e1", LibraryID: lib1, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	e2 := mkItem(t, db, model.Item{ID: "tie-e2", LibraryID: lib1, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	e3 := mkItem(t, db, model.Item{ID: "tie-e3", LibraryID: lib1, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E3", SeasonNum: 1, EpisodeNum: 3, RuntimeTicks: 3000 * 1e7})
	e4 := mkItem(t, db, model.Item{ID: "tie-e4", LibraryID: lib1, ParentID: s1.ID, SeriesID: ser.ID, SeasonID: s1.ID, Type: "Episode", Name: "E4", SeasonNum: 1, EpisodeNum: 4, RuntimeTicks: 3000 * 1e7})
	mkUD(t, db, uid, e1.ID, true, 0, &base, base, false)
	mkUD(t, db, uid, e3.ID, true, 0, &base, base, false)
	_ = e2
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	mask := dtoFieldsBasic()
	got, gotTotal, err := h.buildNextUpDTOsPagedMaskE(req, p, []string{lib1}, "", "", 0, 20, mask)
	if err != nil {
		t.Fatal(err)
	}
	want, wantTotal, err := h.buildNextUpDTOsPagedMaskLegacyE(req, p, []string{lib1}, "", "", 0, 20, mask)
	if err != nil {
		t.Fatal(err)
	}
	if gotTotal != wantTotal || len(got) != len(want) {
		t.Fatalf("tie nextup total mismatch new=%d legacy=%d", gotTotal, wantTotal)
	}
	gb, _ := json.Marshal(got)
	wb, _ := json.Marshal(want)
	if string(gb) != string(wb) {
		t.Fatalf("tie nextup mismatch:\nnew=%s\nlegacy=%s", gb, wb)
	}
	if gotTotal != 1 || got[0]["Id"] != e4.ID {
		t.Fatalf("expected ID-desc cursor to select %s, got total=%d out=%v", e4.ID, gotTotal, got)
	}
}

func TestDTOPreloadFailureReturnsErrorAndSkipsCache(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	now := time.Now().UTC()
	it := mkItem(t, db, model.Item{ID: "dto-e", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "DTO Err", AddedAt: now})
	_ = it
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	if err := db.Gorm.Exec("DROP TABLE item_genres").Error; err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = db.Gorm.AutoMigrate(&model.ItemGenre{})
	}()
	if _, err := h.itemsToDTOsWithMaskErr(req, p, []model.Item{it}, dtoFieldsFull()); err == nil {
		t.Fatal("expected DTO preload error when item_genres is missing")
	}
	items, err := h.buildLatestDTOsWithMaskE(req, p, []string{lib1}, "", 10, nil, "", dtoFieldsFull())
	if err == nil {
		t.Fatalf("expected latest DTO builder error, got items=%v", items)
	}
	// Cache build must also fail and leave no stale/partial entry behind.
	key := "dto:err:key"
	if _, _, err := h.getOrBuildRaw(req.Context(), key, time.Minute, func(ctx context.Context) (any, error) {
		return h.buildLatestDTOsWithMaskE(req.WithContext(ctx), p, []string{lib1}, "", 10, nil, "", dtoFieldsFull())
	}); err == nil {
		t.Fatal("expected cached latest build to fail")
	}
	if _, ok := h.cache.Get(req.Context(), key); ok {
		t.Fatal("failed DTO component must not be cached")
	}
	_ = gorm.ErrRecordNotFound
}

func TestPlaybackDurationBackfillInvalidatesProgress(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	uid := p.User.ID
	base := time.Now().UTC().Add(-10 * time.Minute)
	it := mkItem(t, db, model.Item{ID: "dur-mov", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Dur", RuntimeTicks: 0})
	if err := db.Gorm.Create(&model.MediaSource{ID: "dur-src", ItemID: it.ID, SourceType: "local", Path: "/x/dur.mkv", DurationSecs: 3600}).Error; err != nil {
		t.Fatal(err)
	}
	mkUD(t, db, uid, it.ID, false, 65*1e7, &base, base, false)
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	rt, rtErr := h.resolvePlaybackRuntimeTicks(&it, playbackEventBody{MediaSourceID: "dur-src"})
	if rtErr != nil {
		t.Fatal(rtErr)
	}
	if rt != int64(3600*1e7) {
		t.Fatalf("runtime ticks=%d want 3600s", rt)
	}
	var stored model.Item
	if err := db.Gorm.Where("id = ?", it.ID).First(&stored).Error; err != nil {
		t.Fatal(err)
	}
	if stored.RuntimeTicks <= 0 {
		t.Fatalf("runtime ticks not persisted: %+v", stored)
	}
	if err := h.progress.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	_, total, err := h.buildResumeDTOsMergedE(req, p, []string{lib1}, resumeQueryOpts{Limit: 20, Mask: dtoFieldsBasic(), HasMask: true})
	if err != nil {
		t.Fatal(err)
	}
	if total != 0 {
		t.Fatalf("65s of known 3600s runtime should be below resume threshold, total=%d", total)
	}
}
