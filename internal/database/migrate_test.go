package database

import (
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMigratePeopleColumnsOnLegacyDatabase(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "legacy.db")

	legacy, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open legacy sqlite: %v", err)
	}
	if err := legacy.Exec(`CREATE TABLE people (
		id text PRIMARY KEY,
		name text NOT NULL,
		tmdb_id text,
		thumb_path text,
		updated_at datetime
	)`).Error; err != nil {
		t.Fatalf("create legacy people table: %v", err)
	}
	if err := legacy.Exec(`INSERT INTO people (id, name, tmdb_id, thumb_path) VALUES (?, ?, ?, ?)`,
		"p1", "Legacy Actor", "12345", "/legacy/thumb.jpg").Error; err != nil {
		t.Fatalf("insert legacy person: %v", err)
	}
	sqlDB, err := legacy.DB()
	if err != nil {
		t.Fatalf("unwrap legacy db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close legacy db: %v", err)
	}

	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = dbPath
	cfg.Storage.DataDir = t.TempDir()
	db, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open legacy database: %v", err)
	}
	defer func() { _ = db.Close() }()

	columns := []string{"overview", "premiere_date", "production_locations_json", "provider_ids_json", "metadata_source"}
	for _, col := range columns {
		if !db.Gorm.Migrator().HasColumn(&model.Person{}, col) {
			t.Fatalf("expected people.%s column after migration", col)
		}
	}

	var p model.Person
	if err := db.Gorm.First(&p, "id = ?", "p1").Error; err != nil {
		t.Fatalf("load migrated legacy row: %v", err)
	}
	if p.Name != "Legacy Actor" || p.TMDBID != "12345" || p.ThumbPath != "/legacy/thumb.jpg" {
		t.Fatalf("legacy row data was altered: %+v", p)
	}
	if p.Overview != "" || p.PremiereDate != "" || p.ProductionLocationsJSON != "" || p.ProviderIDsJSON != "" || p.MetadataSource != "" {
		t.Fatalf("expected new columns to default empty: %+v", p)
	}

	p.Overview = "Legacy bio"
	p.PremiereDate = "1990-01-01"
	p.ProductionLocationsJSON = `["Japan"]`
	p.ProviderIDsJSON = `{"metatube":"a1"}`
	p.MetadataSource = "metatube"
	if err := db.Gorm.Save(&p).Error; err != nil {
		t.Fatalf("save enriched person: %v", err)
	}

	// Running migrations again must be idempotent and preserve data.
	if err := db.Migrate(); err != nil {
		t.Fatalf("second Migrate: %v", err)
	}
	var reloaded model.Person
	if err := db.Gorm.First(&reloaded, "id = ?", "p1").Error; err != nil {
		t.Fatalf("reload enriched row: %v", err)
	}
	if reloaded.Overview != "Legacy bio" || reloaded.PremiereDate != "1990-01-01" ||
		reloaded.ProductionLocationsJSON != `["Japan"]` || reloaded.ProviderIDsJSON != `{"metatube":"a1"}` ||
		reloaded.MetadataSource != "metatube" || reloaded.TMDBID != "12345" {
		t.Fatalf("enriched row not preserved after second migration: %+v", reloaded)
	}

	// A fresh database should also have the new columns and work cleanly.
	freshCfg := config.Default()
	freshCfg.Database.Type = "sqlite"
	freshCfg.Database.SQLitePath = filepath.Join(t.TempDir(), "fresh.db")
	freshCfg.Storage.DataDir = t.TempDir()
	fresh, err := Open(freshCfg)
	if err != nil {
		t.Fatalf("Open fresh database: %v", err)
	}
	defer func() { _ = fresh.Close() }()
	for _, col := range columns {
		if !fresh.Gorm.Migrator().HasColumn(&model.Person{}, col) {
			t.Fatalf("expected fresh people.%s column", col)
		}
	}
}

func TestMigrateSeriesAddedAtRepairsLegacyScanTimeAndPreservesEarlier(t *testing.T) {
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "series_added.db")
	cfg.Storage.DataDir = t.TempDir()

	db, err := Open(cfg)
	if err != nil {
		t.Fatalf("Open db: %v", err)
	}
	defer func() { _ = db.Close() }()

	scanTime := time.Date(2026, 12, 31, 10, 0, 0, 0, time.UTC)
	ep1Time := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	ep2Time := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	migratedTime := time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

	seed := []model.Item{
		// Legacy scanned series/season with scan-time AddedAt > episodes.
		{ID: "ser-legacy", LibraryID: "lib1", Type: "Series", Name: "Legacy Show", IsFolder: true, ScanKey: "s:legacy", RandomKey: "r1", AddedAt: scanTime, CreatedAt: scanTime, UpdatedAt: scanTime},
		{ID: "sea-legacy", LibraryID: "lib1", ParentID: "ser-legacy", SeriesID: "ser-legacy", Type: "Season", Name: "Season 1", SeasonNum: 1, IsFolder: true, ScanKey: "sea:legacy", RandomKey: "r2", AddedAt: scanTime, CreatedAt: scanTime, UpdatedAt: scanTime},
		{ID: "ep-legacy-1", LibraryID: "lib1", ParentID: "sea-legacy", SeriesID: "ser-legacy", SeasonID: "sea-legacy", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep:l1", RandomKey: "r3", AddedAt: ep1Time, CreatedAt: scanTime, UpdatedAt: scanTime},
		{ID: "ep-legacy-2", LibraryID: "lib1", ParentID: "sea-legacy", SeriesID: "ser-legacy", SeasonID: "sea-legacy", Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, ScanKey: "ep:l2", RandomKey: "r4", AddedAt: ep2Time, CreatedAt: scanTime, UpdatedAt: scanTime},
		// Migrated series whose DateCreated is already earlier than its episodes -> must be preserved.
		{ID: "ser-migrated", LibraryID: "lib1", Type: "Series", Name: "Migrated Show", IsFolder: true, ScanKey: "s:mig", RandomKey: "r5", AddedAt: migratedTime, CreatedAt: migratedTime, UpdatedAt: scanTime},
		{ID: "ep-mig-1", LibraryID: "lib1", ParentID: "ser-migrated", SeriesID: "ser-migrated", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep:m1", RandomKey: "r6", AddedAt: ep2Time, CreatedAt: scanTime, UpdatedAt: scanTime},
	}
	for i := range seed {
		if err := db.Gorm.Create(&seed[i]).Error; err != nil {
			t.Fatalf("seed item %s: %v", seed[i].ID, err)
		}
	}

	// Clear the one-time guard and run with batchSize=1 so FindInBatches MUST paginate
	// across multiple batches (regression test for ErrPrimaryKeyRequired on >=5000 episodes).
	if err := db.Gorm.Where("key = ?", "migration.series_added_at_v1").Delete(&model.Setting{}).Error; err != nil {
		t.Fatalf("clear migration flag: %v", err)
	}
	db.settingsMu.Lock()
	delete(db.settingsCache, "migration.series_added_at_v1")
	delete(db.settingsExp, "migration.series_added_at_v1")
	db.settingsMu.Unlock()

	if err := db.migrateSeriesAddedAtWithBatchSize(1); err != nil {
		t.Fatalf("migrateSeriesAddedAtWithBatchSize(1) failed: %v", err)
	}
	// Running full Migrate afterwards must be idempotent.
	if err := db.Migrate(); err != nil {
		t.Fatalf("Migrate failed: %v", err)
	}

	var legacySer, legacySea, migratedSer model.Item
	if err := db.Gorm.First(&legacySer, "id = ?", "ser-legacy").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.First(&legacySea, "id = ?", "sea-legacy").Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.First(&migratedSer, "id = ?", "ser-migrated").Error; err != nil {
		t.Fatal(err)
	}

	if !legacySer.AddedAt.UTC().Equal(ep1Time) {
		t.Fatalf("ser-legacy AddedAt = %v, want %v", legacySer.AddedAt, ep1Time)
	}
	if !legacySea.AddedAt.UTC().Equal(ep1Time) {
		t.Fatalf("sea-legacy AddedAt = %v, want %v", legacySea.AddedAt, ep1Time)
	}
	if !migratedSer.AddedAt.UTC().Equal(migratedTime) {
		t.Fatalf("ser-migrated AddedAt = %v, want preserved %v", migratedSer.AddedAt, migratedTime)
	}
	if db.GetSetting("migration.series_added_at_v1", "") != "1" {
		t.Fatalf("expected migration.series_added_at_v1 flag to be set")
	}
}
