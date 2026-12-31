package progress

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func openProgressTestDB(t *testing.T) *database.DB {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "progress.db")
	cfg.Storage.DataDir = tmp
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func seedSeries(t *testing.T, db *database.DB, uid, libID, seriesID string) (model.Item, model.Item, model.Item) {
	t.Helper()
	now := time.Now().UTC()
	mk := func(it model.Item) model.Item {
		if it.ScanKey == "" {
			it.ScanKey = "scan:" + it.ID
		}
		if it.RandomKey == "" {
			it.RandomKey = it.ID
		}
		it.AddedAt, it.CreatedAt, it.UpdatedAt = now, now, now
		if err := db.Gorm.Create(&it).Error; err != nil {
			t.Fatalf("create item %s: %v", it.ID, err)
		}
		return it
	}
	ser := mk(model.Item{ID: seriesID, LibraryID: libID, ParentID: libID, Type: "Series", Name: seriesID, IsFolder: true})
	season := mk(model.Item{ID: seriesID + "-s1", LibraryID: libID, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "S1", SeasonNum: 1, IsFolder: true})
	e1 := mk(model.Item{ID: seriesID + "-e1", LibraryID: libID, ParentID: season.ID, SeriesID: ser.ID, SeasonID: season.ID, Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, RuntimeTicks: 3000 * 1e7})
	e2 := mk(model.Item{ID: seriesID + "-e2", LibraryID: libID, ParentID: season.ID, SeriesID: ser.ID, SeasonID: season.ID, Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, RuntimeTicks: 3000 * 1e7})
	return ser, e1, e2
}

func TestEnsureUserStateCASAndFailureKeepsDirty(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-cas"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "cas", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{ID: "lib-cas", Name: "L", Kind: "tvshows", PathsJSON: `["/tv"]`}).Error; err != nil {
		t.Fatal(err)
	}
	_, e1, _ := seedSeries(t, db, uid, "lib-cas", "ser-cas")
	base := time.Now().UTC().Add(-time.Hour)
	played := true
	if err := db.Gorm.Create(&model.UserData{
		UserID: uid, ItemID: e1.ID, Played: played, PositionTicks: 0,
		LastPlayedAt: &base, UpdatedAt: base,
	}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	var meta model.UserResumeState
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if meta.Dirty {
		t.Fatal("expected clean meta after build")
	}
	rule := LoadRule(db)
	if err := svc.rebuildAllCAS(ctx, uid, rule, meta.Generation-1); !errors.Is(err, errProgressStale) {
		t.Fatalf("stale rebuild err=%v, want errProgressStale", err)
	}
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if meta.Generation == 0 || meta.Dirty {
		t.Fatalf("stale rebuild changed meta: %+v", meta)
	}

	if err := model.BumpUserGenerationDirty(db.Gorm, uid); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := svc.EnsureUserState(canceled, uid); err == nil {
		t.Fatal("expected canceled ensure to fail")
	}
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if !meta.Dirty {
		t.Fatal("failed build must keep dirty flag")
	}
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatalf("repair after failure: %v", err)
	}
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if meta.Dirty {
		t.Fatal("expected clean meta after successful repair")
	}
}

func TestEnsureUserStateConcurrentWritesAndRebuildConsistency(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-race"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "race", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{ID: "lib-race", Name: "L", Kind: "tvshows", PathsJSON: `["/tv"]`}).Error; err != nil {
		t.Fatal(err)
	}
	_, e1, e2 := seedSeries(t, db, uid, "lib-race", "ser-race")
	base := time.Now().UTC().Add(-time.Hour)
	if err := db.Gorm.Create(&model.UserData{UserID: uid, ItemID: e1.ID, Played: true, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := 0; i < 6; i++ {
			if err := svc.EnsureUserState(ctx, uid); err != nil {
				errCh <- err
				return
			}
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 6; i++ {
			var ud model.UserData
			if err := db.Gorm.Where("user_id = ? AND item_id = ?", uid, e2.ID).First(&ud).Error; err != nil {
				ud = model.UserData{UserID: uid, ItemID: e2.ID}
			}
			now := time.Now().UTC().Add(time.Duration(i) * time.Second)
			ud.PositionTicks = 1200 * 1e7
			ud.Played = false
			ud.LastPlayedAt = &now
			ud.UpdatedAt = now
			if err := db.Gorm.Save(&ud).Error; err != nil {
				errCh <- err
				return
			}
		}
	}()
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent err: %v", err)
	}
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	var meta model.UserResumeState
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if meta.Dirty || meta.RuleVersion != LoadRule(db).Version {
		t.Fatalf("meta not clean/current: %+v", meta)
	}
	var row model.UserSeriesProgress
	if err := db.Gorm.Where("user_id = ? AND series_id = ?", uid, "ser-race").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.ResumeItemID != e2.ID || row.ResumeKind != "in_progress" {
		t.Fatalf("materialized row stale: %+v", row)
	}
}

func TestSingleflightRecoversPanicAndAllowsRetry(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make([]error, 4)
	for i := range errs {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			errs[idx] = svc.singleflight(ctx, "panic-key", func() error {
				time.Sleep(5 * time.Millisecond)
				panic("boom")
			})
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err == nil {
			t.Fatalf("waiter %d expected panic error", i)
		}
	}
	if err := svc.singleflight(ctx, "panic-key", func() error { return nil }); err != nil {
		t.Fatalf("retry after panic failed: %v", err)
	}
}
