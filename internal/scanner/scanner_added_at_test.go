package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestRescanRefreshesAddedAtWhenVideoChanges(t *testing.T) {
	db := openTestScannerDB(t)
	root := filepath.Join(t.TempDir(), "movies")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	video := filepath.Join(root, "Inception (2010).strm")
	if err := os.WriteFile(video, []byte("https://example.com/inception.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1600000000, 0).UTC()
	if err := os.Chtimes(video, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-added-at", Name: "电影", Kind: "movies", PathsJSON: string(pathsJSON)}
	if err := db.Gorm.Select("*").Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewService(db, nil)
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("initial scan failed: %v", err)
	}

	var movie model.Item
	if err := db.Read().Where("library_id = ? AND type = 'Movie'", lib.ID).First(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if !movie.AddedAt.Equal(oldTime) {
		t.Fatalf("initial AddedAt = %v, want %v", movie.AddedAt, oldTime)
	}

	// A sidecar-only change must not rewrite the video's AddedAt.
	nfo := filepath.Join(root, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(`<movie><title>盗梦空间</title></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("NFO rescan failed: %v", err)
	}
	if err := db.Read().Where("id = ?", movie.ID).First(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if !movie.AddedAt.Equal(oldTime) {
		t.Fatalf("AddedAt changed after NFO-only update: got %v, want %v", movie.AddedAt, oldTime)
	}

	// Replacing/changing the video file should refresh AddedAt to its new mtime.
	newTime := oldTime.Add(24 * time.Hour)
	if err := os.Chtimes(video, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("video rescan failed: %v", err)
	}
	if err := db.Read().Where("id = ?", movie.ID).First(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if !movie.AddedAt.Equal(newTime) {
		t.Fatalf("AddedAt after video change = %v, want %v", movie.AddedAt, newTime)
	}
}

func TestRescanRefreshesEpisodeAddedAtWhenVideoChanges(t *testing.T) {
	db := openTestScannerDB(t)
	root := filepath.Join(t.TempDir(), "tv")
	seriesDir := filepath.Join(root, "三体")
	seasonDir := filepath.Join(seriesDir, "Season 01")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "tvshow.nfo"), []byte(`<tvshow><title>三体</title><year>2023</year></tvshow>`), 0o644); err != nil {
		t.Fatal(err)
	}

	video := filepath.Join(seasonDir, "ThreeBody.S01E01.strm")
	if err := os.WriteFile(video, []byte("https://example.com/s01e01.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1600000000, 0).UTC()
	if err := os.Chtimes(video, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-episode-added-at", Name: "剧集", Kind: "tvshows", PathsJSON: string(pathsJSON)}
	if err := db.Gorm.Select("*").Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewService(db, nil)
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("initial scan failed: %v", err)
	}

	var episode model.Item
	if err := db.Read().Where("library_id = ? AND type = 'Episode'", lib.ID).First(&episode).Error; err != nil {
		t.Fatal(err)
	}
	if !episode.AddedAt.Equal(oldTime) {
		t.Fatalf("initial AddedAt = %v, want %v", episode.AddedAt, oldTime)
	}

	newTime := oldTime.Add(24 * time.Hour)
	if err := os.Chtimes(video, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("video rescan failed: %v", err)
	}
	if err := db.Read().Where("id = ?", episode.ID).First(&episode).Error; err != nil {
		t.Fatal(err)
	}
	if !episode.AddedAt.Equal(newTime) {
		t.Fatalf("AddedAt after video change = %v, want %v", episode.AddedAt, newTime)
	}
}

func TestSeriesAndSeasonAddedAtUsesEarliestEpisodeMtime(t *testing.T) {
	db := openTestScannerDB(t)
	root := filepath.Join(t.TempDir(), "tv")

	showOldDir := filepath.Join(root, "Z_OldShow", "Season 01")
	showNewDir := filepath.Join(root, "A_NewShow", "Season 01")
	if err := os.MkdirAll(showOldDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(showNewDir, 0o755); err != nil {
		t.Fatal(err)
	}

	epOld1 := filepath.Join(showOldDir, "OldShow.S01E01.strm")
	epOld2 := filepath.Join(showOldDir, "OldShow.S01E02.strm")
	epNew1 := filepath.Join(showNewDir, "NewShow.S01E01.strm")
	for _, f := range []string{epOld1, epOld2, epNew1} {
		if err := os.WriteFile(f, []byte("https://example.com/ep.mkv\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	tOld1 := time.Unix(1700000000, 0).UTC()
	tOld2 := time.Unix(1700100000, 0).UTC()
	tNew1 := time.Unix(1710000000, 0).UTC()
	if err := os.Chtimes(epOld1, tOld1, tOld1); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(epOld2, tOld2, tOld2); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(epNew1, tNew1, tNew1); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-series-added-at", Name: "剧集", Kind: "tvshows", PathsJSON: string(pathsJSON)}
	if err := db.Gorm.Select("*").Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewService(db, nil)
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("initial scan failed: %v", err)
	}

	var seriesList []model.Item
	if err := db.Read().Where("library_id = ? AND type = 'Series' AND soft_deleted_at IS NULL", lib.ID).
		Order("added_at DESC").Find(&seriesList).Error; err != nil {
		t.Fatal(err)
	}
	if len(seriesList) != 2 {
		t.Fatalf("expected 2 series, got %d", len(seriesList))
	}
	if seriesList[0].Name != "A NewShow" || !seriesList[0].AddedAt.Equal(tNew1) {
		t.Fatalf("newest series = %q (%v), want A NewShow (%v)", seriesList[0].Name, seriesList[0].AddedAt, tNew1)
	}
	if seriesList[1].Name != "Z OldShow" || !seriesList[1].AddedAt.Equal(tOld1) {
		t.Fatalf("older series = %q (%v), want Z OldShow (%v)", seriesList[1].Name, seriesList[1].AddedAt, tOld1)
	}

	var oldSeason model.Item
	if err := db.Read().Where("series_id = ? AND type = 'Season' AND soft_deleted_at IS NULL", seriesList[1].ID).First(&oldSeason).Error; err != nil {
		t.Fatal(err)
	}
	if !oldSeason.AddedAt.Equal(tOld1) {
		t.Fatalf("season AddedAt = %v, want %v", oldSeason.AddedAt, tOld1)
	}

	// Adding a newer episode to Z_OldShow must keep Z_OldShow.AddedAt at tOld1 (join date),
	// while the new episode gets tOld3 (driving DateLastContentAdded).
	epOld3 := filepath.Join(showOldDir, "OldShow.S01E03.strm")
	if err := os.WriteFile(epOld3, []byte("https://example.com/ep3.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	tOld3 := time.Unix(1720000000, 0).UTC()
	if err := os.Chtimes(epOld3, tOld3, tOld3); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanPaths(context.Background(), lib.ID, []string{epOld3}, nil); err != nil {
		t.Fatalf("partial scan failed: %v", err)
	}
	var refreshedOld model.Item
	if err := db.Read().Where("id = ?", seriesList[1].ID).First(&refreshedOld).Error; err != nil {
		t.Fatal(err)
	}
	if !refreshedOld.AddedAt.Equal(tOld1) {
		t.Fatalf("series AddedAt after new episode = %v, want %v", refreshedOld.AddedAt, tOld1)
	}
}

func TestScanPathsEmitsLibraryAddedWithoutPriorFullScanAndOnReadd(t *testing.T) {
	db := openTestScannerDB(t)
	root := filepath.Join(t.TempDir(), "movies")
	subDir := filepath.Join(root, "Interstellar (2014)")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	// Library has LastScannedAt == nil (e.g. migrated or realtime-only library).
	lib := model.Library{ID: "lib-partial-notify", Name: "电影", Kind: "movies", PathsJSON: string(pathsJSON)}
	if err := db.Gorm.Select("*").Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewService(db, nil)
	var emitted [][]string
	svc.SetLibraryChangeHook(func(libraryID string, addedItemIDs []string, removed []RemovedItemSnapshot) {
		if len(addedItemIDs) > 0 {
			cp := append([]string(nil), addedItemIDs...)
			emitted = append(emitted, cp)
		}
	})

	movieFile := filepath.Join(subDir, "Interstellar (2014).strm")
	if err := os.WriteFile(movieFile, []byte("https://example.com/interstellar.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanPaths(context.Background(), lib.ID, []string{movieFile}, nil); err != nil {
		t.Fatalf("ScanPaths add failed: %v", err)
	}
	if len(emitted) != 1 || len(emitted[0]) != 1 {
		t.Fatalf("expected ScanPaths to emit 1 added item even when LastScannedAt is nil, got %+v", emitted)
	}

	// Delete file and run ScanPaths to soft-delete it.
	if err := os.Remove(movieFile); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanPaths(context.Background(), lib.ID, []string{movieFile}, nil); err != nil {
		t.Fatalf("ScanPaths remove failed: %v", err)
	}

	// Re-add file at the exact same path -> must treat as newly added and emit library.new again.
	readdTime := time.Unix(1730000000, 0).UTC()
	if err := os.WriteFile(movieFile, []byte("https://example.com/interstellar-v2.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(movieFile, readdTime, readdTime); err != nil {
		t.Fatal(err)
	}
	stats, err := svc.ScanPaths(context.Background(), lib.ID, []string{movieFile}, nil)
	if err != nil {
		t.Fatalf("ScanPaths re-add failed: %v", err)
	}
	if stats.ItemsAdded != 1 {
		t.Fatalf("expected ItemsAdded=1 on re-add of soft-deleted file, got %d", stats.ItemsAdded)
	}
	if len(emitted) != 2 || len(emitted[1]) != 1 {
		t.Fatalf("expected library.new emission on re-add, got %+v", emitted)
	}
	var movie model.Item
	if err := db.Read().Where("id = ?", emitted[1][0]).First(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if !movie.AddedAt.Equal(readdTime) {
		t.Fatalf("re-added movie AddedAt = %v, want %v", movie.AddedAt, readdTime)
	}
}
