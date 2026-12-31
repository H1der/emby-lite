package progress

import (
	"context"
	"errors"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestMovieWriteDoesNotDirtyUserProgress(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-movie"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "movie", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	movie := model.Item{ID: "mov-1", LibraryID: "lib-mov", Type: "Movie", Name: "M", ScanKey: "scan:mov-1", RandomKey: "mov-1", AddedAt: time.Now().UTC()}
	if err := db.Gorm.Create(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureUserState(context.Background(), uid); err != nil {
		t.Fatal(err)
	}
	if err := model.BumpUserGenerationDirtyItem(db.Gorm, uid, movie.ID); err != nil {
		t.Fatal(err)
	}
	var meta model.UserResumeState
	err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error
	if err == nil && (meta.Dirty || meta.FullDirty) {
		t.Fatalf("movie write must not dirty user episode progress: %+v", meta)
	}
	var dirtyCount int64
	_ = db.Gorm.Model(&model.UserProgressDirty{}).Where("user_id = ?", uid).Count(&dirtyCount).Error
	if dirtyCount != 0 {
		t.Fatalf("movie write created dirty series keys: %d", dirtyCount)
	}
}

func TestMixedDirtySetRepairsBothExistingAndNewSeries(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-mixed"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "mixed", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{ID: "lib-mix", Name: "L", Kind: "tvshows", PathsJSON: `["/tv"]`}).Error; err != nil {
		t.Fatal(err)
	}
	_, aE1, _ := seedSeries(t, db, uid, "lib-mix", "ser-mix-a")
	_, bE1, _ := seedSeries(t, db, uid, "lib-mix", "ser-mix-b")
	base := time.Now().UTC().Add(-time.Hour)
	if err := db.Gorm.Create(&model.UserData{UserID: uid, ItemID: aE1.ID, Played: true, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	// Now dirty existing series A and add brand-new series B in the same user.
	if err := model.BumpUserGenerationDirtyItem(db.Gorm, uid, aE1.ID); err != nil {
		t.Fatal(err)
	}
	now := base.Add(10 * time.Minute)
	if err := db.Gorm.Create(&model.UserData{UserID: uid, ItemID: bE1.ID, Played: true, LastPlayedAt: &now, UpdatedAt: now}).Error; err != nil {
		t.Fatal(err)
	}
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	var rows []model.UserSeriesProgress
	if err := db.Gorm.Where("user_id = ?", uid).Find(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected both series materialized, got %d: %+v", len(rows), rows)
	}
	var meta model.UserResumeState
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if meta.Dirty || meta.FullDirty {
		t.Fatalf("meta should be clean after repair: %+v", meta)
	}
	var dirtyCount int64
	_ = db.Gorm.Model(&model.UserProgressDirty{}).Where("user_id = ?", uid).Count(&dirtyCount).Error
	if dirtyCount != 0 {
		t.Fatalf("dirty keys not cleared: %d", dirtyCount)
	}
}

func TestResetAllEpochRejectsStaleRebuild(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-epoch"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "epoch", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{ID: "lib-ep", Name: "L", Kind: "tvshows", PathsJSON: `["/tv"]`}).Error; err != nil {
		t.Fatal(err)
	}
	_, e1, _ := seedSeries(t, db, uid, "lib-ep", "ser-ep")
	base := time.Now().UTC().Add(-time.Hour)
	if err := db.Gorm.Create(&model.UserData{UserID: uid, ItemID: e1.ID, Played: true, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	oldEpoch := db.GetProgressEpoch()
	if err := ResetAll(db); err != nil {
		t.Fatal(err)
	}
	if db.GetProgressEpoch() <= oldEpoch {
		t.Fatalf("ResetAll did not bump epoch: old=%d new=%d", oldEpoch, db.GetProgressEpoch())
	}
	err := svc.rebuildAllCASWithEpoch(ctx, uid, LoadRule(db), 0, oldEpoch)
	if !errors.Is(err, errProgressStale) {
		t.Fatalf("stale rebuild after ResetAll err=%v, want errProgressStale", err)
	}
}
