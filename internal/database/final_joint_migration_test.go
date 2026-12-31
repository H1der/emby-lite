package database

import (
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/model"
)

func TestFinalMigrateRepairsNonnullActivityDivergence(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "activity-fix.db")
	cfg.Storage.DataDir = tmp
	db, err := Open(cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	base := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	rows := []model.UserData{
		{UserID: "u-fix", ItemID: "i-nil-last", Played: true, LastPlayedAt: nil, UpdatedAt: base},
		{UserID: "u-fix", ItemID: "i-has-last", Played: true, LastPlayedAt: &base, UpdatedAt: base.Add(2 * time.Hour)},
	}
	if err := db.Gorm.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	// Simulate non-null stale values written by older builds / map updates.
	if err := db.Gorm.Exec("UPDATE user_data SET last_activity_at = ? WHERE user_id = ? AND item_id = ?", base.Add(-48*time.Hour), "u-fix", "i-nil-last").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Exec("UPDATE user_data SET last_activity_at = ? WHERE user_id = ? AND item_id = ?", base.Add(-48*time.Hour), "u-fix", "i-has-last").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.migrateUserDataActivity(); err != nil {
		t.Fatalf("migrateUserDataActivity: %v", err)
	}
	var nilRow, lastRow model.UserData
	if err := db.Gorm.Where("user_id = ? AND item_id = ?", "u-fix", "i-nil-last").First(&nilRow).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Where("user_id = ? AND item_id = ?", "u-fix", "i-has-last").First(&lastRow).Error; err != nil {
		t.Fatal(err)
	}
	if nilRow.LastActivityAt == nil || !nilRow.LastActivityAt.Equal(nilRow.UpdatedAt) {
		t.Fatalf("nil-last row not repaired to updated_at: activity=%v updated=%v", nilRow.LastActivityAt, nilRow.UpdatedAt)
	}
	if lastRow.LastActivityAt == nil || !lastRow.LastActivityAt.Equal(base) {
		t.Fatalf("last_played row not repaired to last_played_at: activity=%v want=%v", lastRow.LastActivityAt, base)
	}
}

func TestFinalMigrateDoubleNullConvergesAndIdempotent(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "activity-dual.db")
	cfg.Storage.DataDir = tmp
	db, err := Open(cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	checkActivityMigrationBatches(t, db)
}

func checkActivityMigrationBatches(t *testing.T, db *DB) {
	t.Helper()
	base := time.Date(2025, 1, 2, 3, 4, 5, 0, time.UTC)
	const dualRows = 5001
	rows := []model.UserData{
		{UserID: "u-dual", ItemID: "i-stale-nonnull", Played: true, LastPlayedAt: &base, UpdatedAt: base.Add(2 * time.Hour)},
		{UserID: "u-dual", ItemID: "i-nil-last", Played: true, UpdatedAt: base.Add(3 * time.Hour)},
	}
	// Raw inserts preserve NULL timestamps and avoid per-row progress hooks.
	if err := db.Gorm.Exec(`WITH RECURSIVE ids(i) AS (
		SELECT 1 UNION ALL SELECT i + 1 FROM ids WHERE i < ?
	) INSERT INTO user_data (user_id, item_id, last_played_at, updated_at, last_activity_at)
	SELECT 'u-dual', 'i-dual-' || i, NULL, NULL, NULL FROM ids`, dualRows).Error; err != nil {
		t.Fatalf("seed double NULLs: %v", err)
	}
	if err := db.Gorm.Exec(`UPDATE user_data SET last_activity_at = ? WHERE user_id = 'u-dual' AND item_id = 'i-dual-1'`, base).Error; err != nil {
		t.Fatal(err)
	}
	// Cross the batch boundary in phase two as well, with stale derived values.
	if err := db.Gorm.Exec(`INSERT INTO user_data (user_id, item_id, updated_at, last_activity_at)
		SELECT 'u-stale', item_id, ?, ? FROM user_data WHERE user_id = 'u-dual'`, base, base.Add(time.Hour)).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Exec("UPDATE user_data SET last_activity_at = ? WHERE user_id = ? AND item_id = ?", base.Add(-48*time.Hour), "u-dual", "i-stale-nonnull").Error; err != nil {
		t.Fatalf("stale nonnull row: %v", err)
	}
	written1, err := db.migrateUserDataActivityRows()
	if err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	if want := int64(2*dualRows + 1); written1 != want {
		t.Fatalf("first migrate rows=%d want %d", written1, want)
	}
	var repaired int64
	if err := db.Gorm.Raw(`SELECT COUNT(*) FROM user_data WHERE user_id = 'u-stale' AND last_activity_at = updated_at AND updated_at = ?`, base).Row().Scan(&repaired); err != nil || repaired != dualRows {
		t.Fatalf("repaired stale rows=%d want %d, err=%v", repaired, dualRows, err)
	}
	var dualCount, distinctUpdated, distinctActivity, nullActivity, mismatched int64
	if err := db.Gorm.Raw(`SELECT COUNT(*), COUNT(DISTINCT updated_at), COUNT(DISTINCT last_activity_at),
		COALESCE(SUM(CASE WHEN last_activity_at IS NULL THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN updated_at <> last_activity_at THEN 1 ELSE 0 END), 0)
		FROM user_data WHERE user_id = ? AND item_id LIKE 'i-dual-%'`, "u-dual").Row().Scan(&dualCount, &distinctUpdated, &distinctActivity, &nullActivity, &mismatched); err != nil {
		t.Fatalf("verify dual rows: %v", err)
	}
	if dualCount != dualRows || distinctUpdated != 1 || distinctActivity != 1 || nullActivity != 0 || mismatched != 0 {
		t.Fatalf("dual convergence failed count=%d distinctUpdated=%d distinctActivity=%d nullActivity=%d mismatched=%d", dualCount, distinctUpdated, distinctActivity, nullActivity, mismatched)
	}
	var staleRow, nilLastRow model.UserData
	if err := db.Gorm.Where("user_id = ? AND item_id = ?", "u-dual", "i-stale-nonnull").First(&staleRow).Error; err != nil {
		t.Fatal(err)
	}
	if staleRow.LastActivityAt == nil || !staleRow.LastActivityAt.Equal(base) {
		t.Fatalf("stale nonnull activity=%v want %v", staleRow.LastActivityAt, base)
	}
	if err := db.Gorm.Where("user_id = ? AND item_id = ?", "u-dual", "i-nil-last").First(&nilLastRow).Error; err != nil {
		t.Fatal(err)
	}
	if nilLastRow.LastActivityAt == nil || !nilLastRow.LastActivityAt.Equal(base.Add(3*time.Hour)) {
		t.Fatalf("nil-last activity=%v want updated_at %v", nilLastRow.LastActivityAt, base.Add(3*time.Hour))
	}
	// A normal Save (e.g. changing a favorite) must not cause more work at
	// the next startup. GORM runs automatic timestamps after BeforeSave.
	nilLastRow.IsFavorite = true
	nilLastRow.UpdatedAt = base.Add(4 * time.Hour)
	if err := db.Gorm.Save(&nilLastRow).Error; err != nil {
		t.Fatal(err)
	}
	written2, err := db.migrateUserDataActivityRows()
	if err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if written2 != 0 {
		t.Fatalf("second migrate rows=%d want 0", written2)
	}
	t.Logf("%s rows written on first and second migration: %d, %d", db.Dialect, written1, written2)
}
