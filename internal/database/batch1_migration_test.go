package database

import (
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/model"
)

func TestProgressSchemaMigrationIdempotentAndLongSeriesKey(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "migrate.db")
	cfg.Storage.DataDir = tmp
	db, err := Open(cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	if err := db.Gorm.Exec("DROP TABLE user_series_progress").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Exec(`CREATE TABLE user_series_progress (
		user_id varchar(64) NOT NULL,
		series_id varchar(64) NOT NULL,
		library_id varchar(64), next_up_library_id varchar(64),
		series_libraries_json text,
		resume_item_id varchar(64), resume_kind varchar(16),
		resume_activity_at datetime, resume_order_activity_at datetime, resume_updated_at datetime,
		resume_season_num integer, resume_episode_num integer, resume_order_item_id varchar(64),
		next_up_item_id varchar(64), next_up_activity_at datetime, next_up_updated_at datetime,
		hide_from_resume numeric DEFAULT false NOT NULL,
		rule_version varchar(64) NOT NULL,
		updated_at datetime,
		PRIMARY KEY (user_id, series_id)
	)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("first migrate: %v", err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	longKey := "season:" + "1234567890123456789012345678901234567890123456789012345678901234"
	if len(longKey) <= 64 {
		t.Fatalf("test key length=%d must exceed old varchar(64)", len(longKey))
	}
	row := model.UserSeriesProgress{
		UserID: "u1", SeriesID: longKey, RuleVersion: "v2:5:90:300:60", UpdatedAt: time.Now().UTC(),
	}
	if err := db.Gorm.Create(&row).Error; err != nil {
		t.Fatalf("insert long series_id: %v", err)
	}
}

func TestMigrateBackfillsUserDataActivity(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "activity.db")
	cfg.Storage.DataDir = tmp
	db, err := Open(cfg)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer db.Close()
	played := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	if err := db.Gorm.Exec(`INSERT INTO user_data (user_id, item_id, played, position_ticks, play_count, is_favorite, hide_from_resume, last_played_at, updated_at)
		VALUES (?, ?, 0, 100, 1, 0, 0, ?, ?)`, "u-old", "i-old", played, played).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Exec("UPDATE user_data SET last_activity_at = NULL WHERE user_id = ? AND item_id = ?", "u-old", "i-old").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Migrate(); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var row model.UserData
	if err := db.Gorm.Where("user_id = ? AND item_id = ?", "u-old", "i-old").First(&row).Error; err != nil {
		t.Fatal(err)
	}
	if row.LastActivityAt == nil || row.LastActivityAt.IsZero() {
		t.Fatal("last_activity_at was not backfilled")
	}
}
