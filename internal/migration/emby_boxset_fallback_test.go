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

// TestEmbyMigrationLibraryOffKeepsBoxSetsInBoxSetLibrary covers the re-run flow used to repair
// dates (libraries off, overwrite on): box sets have no path, so without an explicit target
// they fall back to whichever library sorted first and every re-run adds another copy.
func TestEmbyMigrationLibraryOffKeepsBoxSetsInBoxSetLibrary(t *testing.T) {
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
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (10, NULL, 4, '电影库', NULL, 1590000000)`,
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (12, NULL, 4, '合集库', NULL, 1590000000)`,
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (11, 10, 5, '星际穿越', '/media/movie/星际穿越.mkv', 1600000000)`,
		`INSERT INTO MediaItems (Id, ParentId, type, Name, Path, DateCreated) VALUES (13, NULL, 9, '蓝光合集', NULL, 1600000300)`,
		`INSERT INTO ItemLinks2 (ItemId, LinkedId, Type, LinkOrder) VALUES (11, 13, 6, 0)`,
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
	if boxItem.LibraryID != boxLib.ID {
		t.Fatalf("box set library = %q want %q", boxItem.LibraryID, boxLib.ID)
	}
	var boxCount int64
	if err := db.Gorm.Model(&model.Item{}).Where("type = ?", "BoxSet").Count(&boxCount).Error; err != nil {
		t.Fatal(err)
	}
	if boxCount != 1 {
		t.Fatalf("box sets = %d want 1", boxCount)
	}
}
func ptrBool(v bool) *bool { return &v }
