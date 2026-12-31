package migration

import (
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func TestFinalMigrationBatchSyncsLastActivityAt(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "migration-activity.db")
	cfg.Storage.DataDir = tmp
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	base := time.Date(2025, 2, 3, 4, 5, 6, 0, time.UTC)
	batch := newUserDataBatch(db.Gorm)
	batch.add(model.UserData{UserID: "u-imp", ItemID: "i-no-last", Played: true, UpdatedAt: base})
	batch.add(model.UserData{UserID: "u-imp", ItemID: "i-with-last", Played: true, LastPlayedAt: &base, UpdatedAt: base.Add(3 * time.Hour)})
	if failed := batch.flush(); failed != 0 {
		t.Fatalf("flush failed=%d", failed)
	}
	var noLast, withLast model.UserData
	if err := db.Gorm.Where("user_id = ? AND item_id = ?", "u-imp", "i-no-last").First(&noLast).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Where("user_id = ? AND item_id = ?", "u-imp", "i-with-last").First(&withLast).Error; err != nil {
		t.Fatal(err)
	}
	if noLast.LastActivityAt == nil || !noLast.LastActivityAt.Equal(base) {
		t.Fatalf("batch no-last activity=%v want=%v", noLast.LastActivityAt, base)
	}
	if withLast.LastActivityAt == nil || !withLast.LastActivityAt.Equal(base) {
		t.Fatalf("batch with-last activity=%v want=%v", withLast.LastActivityAt, base)
	}
}
