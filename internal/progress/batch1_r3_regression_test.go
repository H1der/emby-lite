package progress

import (
	"context"
	"errors"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestRebuildRejectsStaleLibraryRevisionAndFirstRowCreation(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-r3-rev"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "r3rev", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{ID: "lib-r3-rev", Name: "L", Kind: "tvshows", PathsJSON: `["/tv"]`}).Error; err != nil {
		t.Fatal(err)
	}
	_, e1, _ := seedSeries(t, db, uid, "lib-r3-rev", "ser-r3-rev")
	base := time.Now().UTC().Add(-time.Hour)
	if err := db.Gorm.Create(&model.UserData{UserID: uid, ItemID: e1.ID, Played: true, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	// Remove the metadata row created by the UserData write hook so this test
	// exercises the first-build (no existing state row) insert path.
	if err := db.Gorm.Where("user_id = ?", uid).Delete(&model.UserResumeState{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Where("user_id = ?", uid).Delete(&model.UserProgressDirty{}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	epoch, oldRev, err := svc.captureEpochAndRev(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// Simulate a scan committing a new episode and bumping library revision
	// after the first build captured its source snapshot.
	_, e2, _ := seedSeries(t, db, uid, "lib-r3-rev", "ser-r3-rev-extra")
	_ = e2
	if err := db.BumpLibraryRevisionErr(); err != nil {
		t.Fatal(err)
	}
	err = svc.rebuildAllCASWithEpochRev(ctx, uid, LoadRule(db), 0, epoch, oldRev)
	if !errors.Is(err, errProgressStale) {
		t.Fatalf("stale revision rebuild err=%v want errProgressStale", err)
	}
	var count int64
	if err := db.Gorm.Model(&model.UserResumeState{}).Where("user_id = ?", uid).Count(&count).Error; err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("stale first build must not materialize state row, got %d", count)
	}
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	var meta model.UserResumeState
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	curEpoch, err := svc.currentProgressEpoch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if meta.ProgressEpoch != curEpoch {
		t.Fatalf("state epoch=%d want %d", meta.ProgressEpoch, curEpoch)
	}
}

func TestCleanFastPathRejectsStaleProgressEpoch(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-r3-fast"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "r3fast", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{ID: "lib-r3-fast", Name: "L", Kind: "tvshows", PathsJSON: `["/tv"]`}).Error; err != nil {
		t.Fatal(err)
	}
	ser, e1, e2 := seedSeries(t, db, uid, "lib-r3-fast", "ser-r3-fast")
	base := time.Now().UTC().Add(-time.Hour)
	if err := db.Gorm.Create(&model.UserData{UserID: uid, ItemID: e1.ID, Played: true, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	// Mark meta with a stale epoch but keep it clean; the fast path must still
	// detect the persisted epoch mismatch and rebuild.
	if err := db.Gorm.Model(&model.UserResumeState{}).Where("user_id = ?", uid).
		Updates(map[string]any{"progress_epoch": 0, "dirty": false, "full_dirty": false}).Error; err != nil {
		t.Fatal(err)
	}
	_ = db.Gorm.Where("user_id = ?", uid).Delete(&model.UserProgressDirty{}).Error
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	var meta model.UserResumeState
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	curEpoch, _ := svc.currentProgressEpoch(ctx)
	if meta.ProgressEpoch != curEpoch {
		t.Fatalf("fast path did not rebuild stale epoch: got %d want %d", meta.ProgressEpoch, curEpoch)
	}
	var row model.UserSeriesProgress
	if err := db.Gorm.Where("user_id = ? AND series_id = ?", uid, ser.ID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.NextUpItemID != e2.ID {
		t.Fatalf("rebuilt state missed new episode: next=%q want %q", row.NextUpItemID, e2.ID)
	}
}

func TestRepairRejectsStaleEpochEvenWithNonZeroBuiltAt(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-r3-repair"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "r3repair", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{ID: "lib-r3-repair", Name: "L", Kind: "tvshows", PathsJSON: `["/tv"]`}).Error; err != nil {
		t.Fatal(err)
	}
	ser, e1, _ := seedSeries(t, db, uid, "lib-r3-repair", "ser-r3-repair")
	base := time.Now().UTC().Add(-time.Hour)
	if err := db.Gorm.Create(&model.UserData{UserID: uid, ItemID: e1.ID, Played: true, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	epoch, rev, err := svc.captureEpochAndRev(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var meta model.UserResumeState
	if err := db.Gorm.Where("user_id = ?", uid).First(&meta).Error; err != nil {
		t.Fatal(err)
	}
	if meta.BuiltAt.IsZero() {
		t.Fatal("expected non-zero built_at")
	}
	err = svc.repairDirtyCASWithEpochRev(ctx, uid, LoadRule(db), []string{ser.ID}, meta.Generation, epoch-1, rev)
	if !errors.Is(err, errProgressStale) {
		t.Fatalf("repair with stale epoch err=%v want errProgressStale", err)
	}
}

func TestSingleSeriesRecomputeConsumesDirtyQueueAndRejectsStaleRev(t *testing.T) {
	db := openProgressTestDB(t)
	svc := NewService(db)
	uid := "u-r3-single"
	if err := db.Gorm.Create(&model.User{ID: uid, Username: "r3single", PasswordHash: "x"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.Library{ID: "lib-r3-single", Name: "L", Kind: "tvshows", PathsJSON: `["/tv"]`}).Error; err != nil {
		t.Fatal(err)
	}
	ser, e1, _ := seedSeries(t, db, uid, "lib-r3-single", "ser-r3-single")
	base := time.Now().UTC().Add(-time.Hour)
	if err := db.Gorm.Create(&model.UserData{UserID: uid, ItemID: e1.ID, Played: true, LastPlayedAt: &base, UpdatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := svc.EnsureUserState(ctx, uid); err != nil {
		t.Fatal(err)
	}
	if err := model.BumpUserGenerationDirtyItem(db.Gorm, uid, e1.ID); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecomputeUserSeriesProgress(ctx, uid, ser.ID); err != nil {
		t.Fatal(err)
	}
	var dirty int64
	if err := db.Gorm.Model(&model.UserProgressDirty{}).Where("user_id = ?", uid).Count(&dirty).Error; err != nil {
		t.Fatal(err)
	}
	if dirty != 0 {
		t.Fatalf("single-series recompute left dirty queue rows=%d", dirty)
	}
	var row model.UserSeriesProgress
	if err := db.Gorm.Where("user_id = ? AND series_id = ?", uid, ser.ID).First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.RuleVersion == "dirty" {
		t.Fatalf("row still marked dirty after recompute: %+v", row)
	}
}
