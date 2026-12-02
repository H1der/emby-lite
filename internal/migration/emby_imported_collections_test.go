package migration

import (
	"os"
	"path/filepath"
	"testing"

	"emby-lite/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// TestEmbyMigrationMergesImportedCollections covers Emby's ImportedCollections table: it records
// the collections an item belongs to (the data behind BaseItemDto.Collections) and is the only
// source of membership for items Emby never linked through ItemLinks2.Type=6.
func TestEmbyMigrationMergesImportedCollections(t *testing.T) {
	tmp := t.TempDir()
	embyCfg := filepath.Join(tmp, "emby-config")
	dataDir := filepath.Join(embyCfg, "data")
	if err := os.MkdirAll(dataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	moviesDir := filepath.Join(embyCfg, "root", "default", "电影库")
	boxDir := filepath.Join(embyCfg, "root", "default", "合集库")
	for _, dir := range []string{moviesDir, boxDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	movieOpts := `<?xml version="1.0"?><LibraryOptions><ContentType>movies</ContentType><PathInfos><MediaPathInfo><Path>/media/movie</Path></MediaPathInfo></PathInfos></LibraryOptions>`
	boxOpts := `<?xml version="1.0"?><LibraryOptions><ContentType>boxsets</ContentType></LibraryOptions>`
	if err := os.WriteFile(filepath.Join(moviesDir, "options.xml"), []byte(movieOpts), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(boxDir, "options.xml"), []byte(boxOpts), 0o644); err != nil {
		t.Fatal(err)
	}

	lDB, err := gorm.Open(sqlite.Open(filepath.Join(dataDir, "library.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE MediaItems (Id INTEGER PRIMARY KEY, ParentId INTEGER, type INTEGER, Name TEXT, Path TEXT, DateCreated INTEGER)`,
		`CREATE TABLE ItemLinks2 (ItemId INTEGER, LinkedId INTEGER, Type INTEGER, LinkOrder INTEGER)`,
		`CREATE TABLE ImportedCollections (ItemId INTEGER, Name TEXT NOT NULL COLLATE NOCASE, ProviderIds TEXT)`,
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (10, NULL, 4, '电影库', NULL, 1590000000)`,
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (12, NULL, 4, '合集库', NULL, 1590000000)`,
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (11, 10, 5, '星际穿越', '/media/movie/星际穿越.mkv', 1600000000)`,
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (14, 10, 5, '盗梦空间', '/media/movie/盗梦空间.mkv', 1600000100)`,
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (13, NULL, 9, '诺兰合集', NULL, 1600000300)`,
		`INSERT INTO ItemLinks2 (ItemId, LinkedId, Type, LinkOrder) VALUES (11, 13, 6, 0)`,
		`INSERT INTO ImportedCollections (ItemId, Name, ProviderIds) VALUES (11, '诺兰合集', '')`,
		`INSERT INTO ImportedCollections (ItemId, Name, ProviderIds) VALUES (14, '诺兰合集', '')`,
	}
	for _, stmt := range stmts {
		if err := lDB.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := lDB.DB(); err == nil {
		_ = raw.Close()
	}

	db := openProbeTarget(t, tmp)
	moviesLib := model.Library{ID: "lib-movies", Name: "电影", Kind: "movies", PathsJSON: `["/media/movie"]`, Status: "idle"}
	boxLib := model.Library{ID: "lib-boxsets", Name: "合集", Kind: "boxsets", PathsJSON: `[]`, Status: "idle"}
	for _, lib := range []model.Library{moviesLib, boxLib} {
		if err := db.Gorm.Create(&lib).Error; err != nil {
			t.Fatal(err)
		}
	}

	svc := NewService(db)
	rep, err := svc.Import(EmbyMigrationRequest{
		EmbyConfigDir:   embyCfg,
		ImportLibraries: ptrBool(false),
		ImportItems:     ptrBool(true),
		ImportUsers:     ptrBool(false),
		ImportWatch:     ptrBool(false),
		Overwrite:       true,
	})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	if rep.ItemsFailed != 0 {
		t.Fatalf("failed writes: %d (%v)", rep.ItemsFailed, rep.Warnings)
	}

	var boxItem model.Item
	if err := db.Gorm.Where("type = ?", "BoxSet").First(&boxItem).Error; err != nil {
		t.Fatalf("box set missing: %v", err)
	}
	var members []model.BoxSetItem
	if err := db.Gorm.Where("box_set_id = ?", boxItem.ID).Order("sort_idx ASC").Find(&members).Error; err != nil {
		t.Fatal(err)
	}
	if len(members) != 2 {
		t.Fatalf("box set members = %d want 2: %#v", len(members), members)
	}
	var movie model.Item
	if err := db.Gorm.Where("name = ?", "盗梦空间").First(&movie).Error; err != nil {
		t.Fatalf("movie missing: %v", err)
	}
	found := false
	for _, m := range members {
		if m.ItemID == movie.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("ImportedCollections membership not merged: %#v", members)
	}
}
