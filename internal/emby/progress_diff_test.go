package emby

import (
	"encoding/json"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/cache"
	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func setupProgressTestHandler(t *testing.T) (*Handler, *database.DB, *auth.Principal, string, string) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "progress.db")
	cfg.Storage.DataDir = tmp
	cfg.Storage.CacheDir = filepath.Join(tmp, "cache")
	cfg.Storage.BackupDir = filepath.Join(tmp, "backups")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cs := cache.NewMemoryStore(256)
	t.Cleanup(func() { _ = cs.Close() })
	authSvc := auth.NewService(db, cs, cfg)
	h := NewHandler(db, cs, cfg, authSvc, nil, nil, nil, nil)

	now := time.Now().UTC()
	user := model.User{ID: "u-diff", Username: "diff", IsAdmin: true, IsPrimaryAdmin: true, CreatedAt: now, UpdatedAt: now}
	if err := db.Gorm.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	lib1 := model.Library{ID: "lib-diff-1", Name: "Diff1", Kind: "mixed", PathsJSON: `["/media/1"]`,
		ShowInMyMedia: true, ShowInResume: true, ShowInNextUp: true, ShowInSidebar: true, ShowInLatest: true}
	lib2 := model.Library{ID: "lib-diff-2", Name: "Diff2", Kind: "movies", PathsJSON: `["/media/2"]`,
		ShowInMyMedia: true, ShowInResume: true, ShowInNextUp: true, ShowInSidebar: true, ShowInLatest: true}
	if err := db.Gorm.Create(&lib1).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&lib2).Error; err != nil {
		t.Fatal(err)
	}
	p := &auth.Principal{User: &user, Policy: auth.EffectivePolicy{AllowPlayback: true, CanViewHidden: true}}
	return h, db, p, lib1.ID, lib2.ID
}

func mkItem(t *testing.T, db *database.DB, it model.Item) model.Item {
	t.Helper()
	if it.ScanKey == "" {
		it.ScanKey = "scan:" + it.ID
	}
	if it.RandomKey == "" {
		it.RandomKey = it.ID
	}
	if it.AddedAt.IsZero() {
		it.AddedAt = time.Now().UTC()
	}
	if it.CreatedAt.IsZero() {
		it.CreatedAt = it.AddedAt
	}
	if it.UpdatedAt.IsZero() {
		it.UpdatedAt = it.AddedAt
	}
	if err := db.Gorm.Create(&it).Error; err != nil {
		t.Fatalf("create item %s: %v", it.ID, err)
	}
	return it
}

func mkUD(t *testing.T, db *database.DB, uid, itemID string, played bool, pos int64, last *time.Time, updated time.Time, hide bool) {
	t.Helper()
	row := model.UserData{
		UserID: uid, ItemID: itemID, Played: played, PositionTicks: pos,
		LastPlayedAt: last, UpdatedAt: updated, HideFromResume: hide,
	}
	if err := db.Gorm.Create(&row).Error; err != nil {
		t.Fatalf("create user_data %s: %v", itemID, err)
	}
}

func TestResumeStateDiffMatchesLegacy(t *testing.T) {
	h, db, p, lib1, lib2 := setupProgressTestHandler(t)
	base := time.Now().UTC().Add(-time.Hour)
	tm := func(sec int) *time.Time {
		v := base.Add(time.Duration(sec) * time.Minute)
		return &v
	}
	// Series A: in-progress episode plus played baseline, Season 0 ignored.
	sa := mkItem(t, db, model.Item{ID: "sa", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Series A", IsFolder: true})
	sa1 := mkItem(t, db, model.Item{ID: "sa-s1", LibraryID: lib1, ParentID: sa.ID, SeriesID: sa.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	sa2 := mkItem(t, db, model.Item{ID: "sa-s2", LibraryID: lib1, ParentID: sa.ID, SeriesID: sa.ID, Type: "Season", Name: "S2", SeasonNum: 2, IsFolder: true})
	sa0 := mkItem(t, db, model.Item{ID: "sa-s0", LibraryID: lib1, ParentID: sa.ID, SeriesID: sa.ID, Type: "Season", Name: "S0", SeasonNum: 0, IsFolder: true})
	saE1 := mkItem(t, db, model.Item{ID: "sa-e1", LibraryID: lib1, ParentID: sa1.ID, SeriesID: sa.ID, SeasonID: sa1.ID, Type: "Episode", Name: "A E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	saE2 := mkItem(t, db, model.Item{ID: "sa-e2", LibraryID: lib1, ParentID: sa1.ID, SeriesID: sa.ID, SeasonID: sa1.ID, Type: "Episode", Name: "A E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	saE3 := mkItem(t, db, model.Item{ID: "sa-e3", LibraryID: lib1, ParentID: sa1.ID, SeriesID: sa.ID, SeasonID: sa1.ID, Type: "Episode", Name: "A E3", SeasonNum: 1, EpisodeNum: 3, RuntimeTicks: 3000 * 1e7})
	_ = sa2
	_ = saE3
	special := mkItem(t, db, model.Item{ID: "sa-e0", LibraryID: lib1, ParentID: sa0.ID, SeriesID: sa.ID, SeasonID: sa0.ID, Type: "Episode", Name: "A Special", SeasonNum: 0, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})

	// Series B: last episode of season 1 played -> next up season 2 episode 1.
	sb := mkItem(t, db, model.Item{ID: "sb", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Series B", IsFolder: true})
	sb1 := mkItem(t, db, model.Item{ID: "sb-s1", LibraryID: lib1, ParentID: sb.ID, SeriesID: sb.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	sb2 := mkItem(t, db, model.Item{ID: "sb-s2", LibraryID: lib1, ParentID: sb.ID, SeriesID: sb.ID, Type: "Season", Name: "S2", SeasonNum: 2, IsFolder: true})
	sbE1 := mkItem(t, db, model.Item{ID: "sb-e1", LibraryID: lib1, ParentID: sb1.ID, SeriesID: sb.ID, SeasonID: sb1.ID, Type: "Episode", Name: "B E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	sbE2 := mkItem(t, db, model.Item{ID: "sb-e2", LibraryID: lib1, ParentID: sb1.ID, SeriesID: sb.ID, SeasonID: sb1.ID, Type: "Episode", Name: "B E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	sbS2E1 := mkItem(t, db, model.Item{ID: "sb-s2e1", LibraryID: lib1, ParentID: sb2.ID, SeriesID: sb.ID, SeasonID: sb2.ID, Type: "Episode", Name: "B S2E1", SeasonNum: 2, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	_ = sbS2E1

	// Series C: missing series_id linked only via Season row.
	sc := mkItem(t, db, model.Item{ID: "sc", LibraryID: lib1, ParentID: lib1, Type: "Series", Name: "Series C", IsFolder: true})
	scS1 := mkItem(t, db, model.Item{ID: "sc-s1", LibraryID: lib1, ParentID: sc.ID, SeriesID: sc.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	scE1 := mkItem(t, db, model.Item{ID: "sc-e1", LibraryID: lib1, ParentID: scS1.ID, SeriesID: "", SeasonID: scS1.ID, Type: "Episode", Name: "C E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	scE2 := mkItem(t, db, model.Item{ID: "sc-e2", LibraryID: lib1, ParentID: scS1.ID, SeriesID: "", SeasonID: scS1.ID, Type: "Episode", Name: "C E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	_ = scE2

	// Season-only fallback + dangling series tie (E22 over E09).
	orphanSeason := mkItem(t, db, model.Item{ID: "sea-orphan", LibraryID: lib1, ParentID: lib1, SeriesID: "", Type: "Season", Name: "Orphan", SeasonNum: 1, IsFolder: true})
	orphanEp := mkItem(t, db, model.Item{ID: "ep-orphan", LibraryID: lib1, ParentID: orphanSeason.ID, SeriesID: "", SeasonID: orphanSeason.ID, Type: "Episode", Name: "Orphan E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	epTieOld := mkItem(t, db, model.Item{ID: "ep-tie-old", LibraryID: lib1, ParentID: lib1, SeriesID: "missing-series", Type: "Episode", Name: "Tie 9", SeasonNum: 1, EpisodeNum: 9, RuntimeTicks: 2700 * 1e7})
	epTieNew := mkItem(t, db, model.Item{ID: "ep-tie-new", LibraryID: lib1, ParentID: lib1, SeriesID: "missing-series", Type: "Episode", Name: "Tie 22", SeasonNum: 1, EpisodeNum: 22, RuntimeTicks: 2700 * 1e7})

	// Movies across libraries, thresholds, hide flag.
	movIn := mkItem(t, db, model.Item{ID: "mov-in", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Movie In", RuntimeTicks: 6000 * 1e7})
	mov2pct := mkItem(t, db, model.Item{ID: "mov-2pct", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Movie 2pct", RuntimeTicks: 6000 * 1e7})
	mov95 := mkItem(t, db, model.Item{ID: "mov-95", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Movie 95", RuntimeTicks: 6000 * 1e7})
	movUnknownShort := mkItem(t, db, model.Item{ID: "mov-unkshort", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Movie Unk Short", RuntimeTicks: 0})
	movUnknownOK := mkItem(t, db, model.Item{ID: "mov-unkok", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Movie Unk OK", RuntimeTicks: 0})
	movHidden := mkItem(t, db, model.Item{ID: "mov-hidden", LibraryID: lib1, ParentID: lib1, Type: "Movie", Name: "Movie Hidden", RuntimeTicks: 6000 * 1e7})
	movLib2 := mkItem(t, db, model.Item{ID: "mov-lib2", LibraryID: lib2, ParentID: lib2, Type: "Movie", Name: "Movie Lib2", RuntimeTicks: 6000 * 1e7})

	uid := p.User.ID
	mkUD(t, db, uid, saE1.ID, true, 0, tm(10), base.Add(10*time.Minute), false)
	mkUD(t, db, uid, saE2.ID, false, 1500*1e7, tm(40), base.Add(40*time.Minute), false)
	mkUD(t, db, uid, special.ID, true, 0, tm(50), base.Add(50*time.Minute), false)
	mkUD(t, db, uid, sbE1.ID, true, 0, tm(20), base.Add(20*time.Minute), false)
	mkUD(t, db, uid, sbE2.ID, true, 0, tm(30), base.Add(30*time.Minute), false)
	mkUD(t, db, uid, scE1.ID, true, 0, tm(5), base.Add(5*time.Minute), false)
	mkUD(t, db, uid, orphanEp.ID, false, 1200*1e7, tm(60), base.Add(60*time.Minute), false)
	mkUD(t, db, uid, epTieOld.ID, false, 800*1e7, tm(70), base.Add(70*time.Minute), false)
	mkUD(t, db, uid, epTieNew.ID, false, 800*1e7, tm(70), base.Add(70*time.Minute), false)
	mkUD(t, db, uid, movIn.ID, false, 1200*1e7, tm(25), base.Add(25*time.Minute), false)
	mkUD(t, db, uid, mov2pct.ID, false, 120*1e7, tm(15), base.Add(15*time.Minute), false)
	mkUD(t, db, uid, mov95.ID, false, 5700*1e7, tm(16), base.Add(16*time.Minute), false)
	mkUD(t, db, uid, movUnknownShort.ID, false, 30*1e7, tm(17), base.Add(17*time.Minute), false)
	mkUD(t, db, uid, movUnknownOK.ID, false, 65*1e7, tm(18), base.Add(18*time.Minute), false)
	mkUD(t, db, uid, movHidden.ID, false, 1200*1e7, tm(19), base.Add(19*time.Minute), true)
	mkUD(t, db, uid, movLib2.ID, false, 1200*1e7, tm(22), base.Add(22*time.Minute), false)

	visible := []string{lib1, lib2}
	r := httptest.NewRequest("GET", "/", nil)
	compare := func(name string, visibleIDs []string, opts resumeQueryOpts) {
		t.Helper()
		got, gotTotal := h.buildResumeDTOsMerged(r, p, visibleIDs, opts)
		want, wantTotal := h.buildResumeDTOsMergedLegacy(r, p, visibleIDs, opts)
		if gotTotal != wantTotal {
			t.Fatalf("%s total mismatch: new=%d legacy=%d", name, gotTotal, wantTotal)
		}
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		if string(gb) != string(wb) {
			t.Fatalf("%s output mismatch:\nnew=%s\nlegacy=%s", name, gb, wb)
		}
	}
	mask := dtoFieldsBasic()
	compare("default", visible, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	compare("paged", visible, resumeQueryOpts{StartIndex: 1, Limit: 2, Mask: mask, HasMask: true})
	compare("episodes-only", visible, resumeQueryOpts{IncludeTypes: []string{"Episode"}, Limit: 20, Mask: mask, HasMask: true})
	compare("exclude-movies", visible, resumeQueryOpts{ExcludeTypes: []string{"Movie"}, Limit: 20, Mask: mask, HasMask: true})
	compare("media-video", visible, resumeQueryOpts{MediaTypes: []string{"Video"}, Limit: 20, Mask: mask, HasMask: true})
	compare("lib1-only-visibility", []string{lib1}, resumeQueryOpts{Limit: 20, Mask: mask, HasMask: true})
	compare("scoped-parent-vlib-fallback", visible, resumeQueryOpts{ParentID: "vlib-demo", Limit: 20, Mask: mask, HasMask: true})

	// Verify state table actually materialized (fast path did not silently fall back).
	var stateCount, metaCount int64
	_ = db.Gorm.Model(&model.UserSeriesProgress{}).Where("user_id = ?", uid).Count(&stateCount).Error
	_ = db.Gorm.Model(&model.UserResumeState{}).Where("user_id = ?", uid).Count(&metaCount).Error
	if stateCount == 0 || metaCount == 0 {
		t.Fatalf("expected materialized progress state, got rows=%d meta=%d", stateCount, metaCount)
	}

	// NextUp new vs legacy diff.
	cmpNext := func(name, parentID, seriesID string, start, limit int) {
		t.Helper()
		got, gotTotal := h.buildNextUpDTOsPagedMask(r, p, visible, parentID, seriesID, start, limit, mask)
		want, wantTotal := h.buildNextUpDTOsPagedMaskLegacy(r, p, visible, parentID, seriesID, start, limit, mask)
		if gotTotal != wantTotal {
			t.Fatalf("nextup %s total mismatch: new=%d legacy=%d", name, gotTotal, wantTotal)
		}
		gb, _ := json.Marshal(got)
		wb, _ := json.Marshal(want)
		if string(gb) != string(wb) {
			t.Fatalf("nextup %s output mismatch:\nnew=%s\nlegacy=%s", name, gb, wb)
		}
	}
	cmpNext("default", "", "", 0, 20)
	cmpNext("paged", "", "", 1, 1)
	cmpNext("parent-library", lib1, "", 0, 20)
	cmpNext("series-scope", "", sb.ID, 0, 20)
	_ = movLib2
}
