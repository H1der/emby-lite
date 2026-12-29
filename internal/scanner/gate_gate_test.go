package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func openGateTestDB(t *testing.T) *database.DB {
	t.Helper()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(t.TempDir(), "test.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func gateTestMovieLibrary(t *testing.T, db *database.DB, root string) model.Library {
	t.Helper()
	dir := filepath.Join(root, "Interstellar (2014)")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "Interstellar.2014.strm"), []byte("https://example.com/movie.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "movie.nfo"), []byte(`<movie><title>星际穿越</title><year>2014</year></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-gate-" + filepath.Base(root), Name: "电影", Kind: "movies", PathsJSON: string(pathsJSON)}
	if err := db.Gorm.Select("*").Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	return lib
}

func TestPackageGateIsPerScannerInstance(t *testing.T) {
	dbOpen := openGateTestDB(t)
	dbClosed := openGateTestDB(t)
	if err := dbOpen.SetSetting("enhance.config", `{"enable_pinyin_sort_name":true}`, false); err != nil {
		t.Fatal(err)
	}
	if err := dbClosed.SetSetting("enhance.config", `{"enable_pinyin_sort_name":true}`, false); err != nil {
		t.Fatal(err)
	}
	libOpen := gateTestMovieLibrary(t, dbOpen, t.TempDir())
	libClosed := gateTestMovieLibrary(t, dbClosed, t.TempDir())

	svcOpen := NewService(dbOpen, nil)
	svcOpen.SetEnhanceEnabledGate(func() bool { return true })
	svcClosed := NewService(dbClosed, nil)
	svcClosed.SetEnhanceEnabledGate(func() bool { return false })

	// Interleave scans on two independent databases/instances.
	for round := 0; round < 2; round++ {
		if _, err := svcClosed.ScanLibrary(context.Background(), libClosed.ID); err != nil {
			t.Fatalf("closed scan round %d: %v", round, err)
		}
		if _, err := svcOpen.ScanLibrary(context.Background(), libOpen.ID); err != nil {
			t.Fatalf("open scan round %d: %v", round, err)
		}
	}

	var movieOpen, movieClosed model.Item
	if err := dbOpen.Read().Where("library_id = ? AND type = ?", libOpen.ID, "Movie").First(&movieOpen).Error; err != nil {
		t.Fatal(err)
	}
	if err := dbClosed.Read().Where("library_id = ? AND type = ?", libClosed.ID, "Movie").First(&movieClosed).Error; err != nil {
		t.Fatal(err)
	}
	if movieOpen.SortName != "xjcy" {
		t.Fatalf("enabled scanner should apply pinyin sortname, got %q", movieOpen.SortName)
	}
	if movieClosed.SortName != BuildSortName("星际穿越") {
		t.Fatalf("disabled scanner leaked package gate and applied pinyin sortname: %q", movieClosed.SortName)
	}
}

func TestConsolidateServiceGatePassesInstanceState(t *testing.T) {
	// Two folders with the same TMDB ID. With enhance enabled and scope=folder,
	// cross-folder versions must not merge; with enhance disabled, the legacy
	// default merge still applies. Each Service must use its own gate.
	makeCase := func(enabled bool) *ConsolidateStats {
		t.Helper()
		db := openGateTestDB(t)
		libID := "lib-dune-" + map[bool]string{true: "on", false: "off"}[enabled]
		lib := model.Library{ID: libID, Name: "电影", Kind: "movies", PathsJSON: "[]", AutoMergeVersions: true}
		if err := db.Gorm.Select("*").Create(&lib).Error; err != nil {
			t.Fatal(err)
		}
		now := time.Now().UTC()
		for i := 0; i < 2; i++ {
			item := model.Item{
				ID:              libID + "-movie-" + string(rune('a'+i)),
				LibraryID:       libID,
				Type:            "Movie",
				Name:            "沙丘",
				Year:            2021,
				ProviderIDsJSON: `{"Tmdb":"438631"}`,
				DirPath:         filepath.Join(t.TempDir(), map[int]string{0: "a", 1: "b"}[i]),
				ScanKey:         libID + "-scan-" + string(rune('a'+i)),
				SortName:        "沙丘",
				AddedAt:         now,
			}
			if err := db.Gorm.Select("*").Create(&item).Error; err != nil {
				t.Fatal(err)
			}
		}
		_ = db.SetSetting("enhance.config", `{"merge_multi_version":true,"merge_movies_scope":"folder"}`, false)
		svc := NewService(db, nil)
		svc.SetEnhanceEnabledGate(func() bool { return enabled })
		stats, err := svc.consolidateLibrary(libID)
		if err != nil {
			t.Fatal(err)
		}
		return stats
	}

	enabledStats := makeCase(true)
	disabledStats := makeCase(false)
	if enabledStats.MoviesMerged != 0 {
		t.Fatalf("enabled instance with folder scope should not merge cross-folder versions, got %+v", enabledStats)
	}
	if disabledStats.MoviesMerged == 0 {
		t.Fatalf("disabled instance should ignore enhance merge scope, got %+v", disabledStats)
	}
}
