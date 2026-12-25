package database

import (
	"path/filepath"
	"testing"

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
