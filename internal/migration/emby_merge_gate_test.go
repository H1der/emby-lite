package migration

import (
	"os"
	"path/filepath"
	"testing"

	"emby-lite/internal/database"
	"emby-lite/internal/model"

	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// writeCrossFolderVersionEmby builds an Emby config containing two versions of the
// same movie in different folders (same Tmdb id, title and year). With the default
// library-wide merge scope they must be merged into one item; with folder-only scope
// they must stay separate.
func writeCrossFolderVersionEmby(t *testing.T, dir string, withLibrary bool) string {
	t.Helper()
	embyCfg := filepath.Join(dir, "emby-config")
	if err := os.MkdirAll(filepath.Join(embyCfg, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	if withLibrary {
		libDir := filepath.Join(embyCfg, "root", "default", "电影库")
		if err := os.MkdirAll(libDir, 0o755); err != nil {
			t.Fatal(err)
		}
		options := `<?xml version="1.0"?><LibraryOptions><ContentType>movies</ContentType><PathInfos><MediaPathInfo><Path>/nas/movies</Path></MediaPathInfo></PathInfos></LibraryOptions>`
		if err := os.WriteFile(filepath.Join(libDir, "options.xml"), []byte(options), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	uDB, err := gorm.Open(sqlite.Open(filepath.Join(embyCfg, "data", "users.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := uDB.Exec(`CREATE TABLE LocalUsersv2 (Id TEXT PRIMARY KEY, Name TEXT)`).Error; err != nil {
		t.Fatal(err)
	}
	if err := uDB.Exec(`INSERT INTO LocalUsersv2 (Id, Name) VALUES ('u1', 'alice')`).Error; err != nil {
		t.Fatal(err)
	}
	if sqlDB, err := uDB.DB(); err == nil {
		_ = sqlDB.Close()
	}

	lDB, err := gorm.Open(sqlite.Open(filepath.Join(embyCfg, "data", "library.db")), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	stmts := []string{
		`CREATE TABLE MediaItems (
			Id INTEGER PRIMARY KEY, ParentId INTEGER, TopParentId INTEGER, SeriesId INTEGER, SeasonId INTEGER,
			UserDataKeyId INTEGER, type INTEGER, Name TEXT, OriginalTitle TEXT, Overview TEXT,
			ProductionYear INTEGER, PremiereDate TEXT, CommunityRating REAL, RunTimeTicks INTEGER,
			IndexNumber INTEGER, ParentIndexNumber INTEGER, Path TEXT, ProviderIds TEXT, Genres TEXT
		)`,
		`CREATE TABLE UserDatas (userId TEXT, UserDataKeyId INTEGER, played INTEGER, playbackPositionTicks INTEGER, playCount INTEGER, isFavorite INTEGER)`,
		`INSERT INTO MediaItems VALUES
			(101, 1, 1, NULL, NULL, 1001, 5, '星际穿越', 'Interstellar', '', 2014, '2014-11-07', 8.7, 101400000000, 0, 0, '/nas/movies/Interstellar (2014)/Interstellar (2014) - 4K.mkv', 'Tmdb=157336', '科幻'),
			(102, 1, 1, NULL, NULL, 1002, 5, '星际穿越', 'Interstellar', '', 2014, '2014-11-07', 8.7, 101400000000, 0, 0, '/nas/movies/Interstellar 1080/Interstellar (2014) - 1080p.mkv', 'Tmdb=157336', '科幻')`,
	}
	for _, stmt := range stmts {
		if err := lDB.Exec(stmt).Error; err != nil {
			t.Fatal(err)
		}
	}
	if sqlDB, err := lDB.DB(); err == nil {
		_ = sqlDB.Close()
	}
	return embyCfg
}

func seedDisabledFolderMergeSetting(t *testing.T, db *database.DB) {
	t.Helper()
	if err := db.SetSetting("enhance.config", `{"merge_movies_scope":"folder"}`, false); err != nil {
		t.Fatal(err)
	}
}

func assertCrossFolderVersionsMerged(t *testing.T, db *database.DB, rep *ImportReport) {
	t.Helper()
	if rep.MoviesMerged != 1 {
		t.Fatalf("expected MoviesMerged=1 with disabled plugin, got %+v", rep)
	}
	var movies []model.Item
	if err := db.Read().Where("type = 'Movie' AND soft_deleted_at IS NULL").Find(&movies).Error; err != nil {
		t.Fatal(err)
	}
	if len(movies) != 1 {
		t.Fatalf("expected cross-folder versions merged into 1 movie, got %d", len(movies))
	}
	var sources []model.MediaSource
	if err := db.Read().Where("item_id = ?", movies[0].ID).Find(&sources).Error; err != nil {
		t.Fatal(err)
	}
	if len(sources) != 2 {
		t.Fatalf("expected 2 MediaSources on merged movie, got %d", len(sources))
	}
}

func TestEmbyMigrationDisabledEnhanceIgnoresFolderMergeScopeForExistingLibrary(t *testing.T) {
	tmp := t.TempDir()
	embyCfg := writeCrossFolderVersionEmby(t, tmp, true)
	db := openProbeTarget(t, tmp)
	seedDisabledFolderMergeSetting(t, db)

	existing := model.Library{
		ID:                "lib-existing",
		Name:              "电影库",
		Kind:              "movies",
		PathsJSON:         `["/nas/movies"]`,
		Status:            "idle",
		ShowInMyMedia:     true,
		ShowInResume:      true,
		ShowInNextUp:      true,
		ShowInLatest:      true,
		AutoMergeVersions: true,
	}
	if err := db.Gorm.Create(&existing).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewService(db)
	svc.SetEnhanceEnabledGate(func() bool { return false })
	rep, err := svc.Import(EmbyMigrationRequest{
		EmbyConfigDir:   embyCfg,
		ImportUsers:     ptrBool(false),
		ImportWatch:     ptrBool(false),
		ImportLibraries: ptrBool(true),
		ImportItems:     ptrBool(true),
	})
	if err != nil {
		t.Fatalf("Import failed: %v", err)
	}
	assertCrossFolderVersionsMerged(t, db, rep)
	var libCount int64
	db.Gorm.Model(&model.Library{}).Where("id = ?", existing.ID).Count(&libCount)
	if libCount != 1 {
		t.Fatalf("expected existing library to be reused, count=%d", libCount)
	}
}

func TestEmbyMigrationDisabledEnhanceIgnoresFolderMergeScopeForFallbackLibrary(t *testing.T) {
	tmp := t.TempDir()
	embyCfg := writeCrossFolderVersionEmby(t, tmp, false)
	db := openProbeTarget(t, tmp)
	seedDisabledFolderMergeSetting(t, db)

	svc := NewService(db)
	svc.SetEnhanceEnabledGate(func() bool { return false })
	rep, err := svc.Import(EmbyMigrationRequest{
		EmbyConfigDir:   embyCfg,
		ImportUsers:     ptrBool(false),
		ImportWatch:     ptrBool(false),
		ImportLibraries: ptrBool(false),
		ImportItems:     ptrBool(true),
	})
	if err != nil {
		t.Fatalf("Import failed: %v", err)
	}
	assertCrossFolderVersionsMerged(t, db, rep)
}
