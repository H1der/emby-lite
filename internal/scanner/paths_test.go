package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func openScannerTestDB(t *testing.T) *database.DB {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = tmp
	cfg.Database.SQLitePath = filepath.Join(tmp, "test.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestScanPaths_AddDeleteAndDotIgnore(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)

	root := t.TempDir()
	m1Dir := filepath.Join(root, "Inception (2010)")
	m2Dir := filepath.Join(root, "Interstellar (2014)")
	ignoredDir := filepath.Join(root, "IgnoredMovie (2020)")
	if err := os.MkdirAll(m1Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ignoredDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(m1Dir, "Inception (2010).strm"), []byte("https://example.com/1.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ignoredDir, ".ignore"), []byte(""), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ignoredDir, "IgnoredMovie (2020).strm"), []byte("https://example.com/ign.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{
		ID:                    "lib-movies-paths",
		Name:                  "Movies",
		Kind:                  "movies",
		PathsJSON:             string(pathsJSON),
		EnableRealtimeMonitor: true,
		AutoMergeVersions:     true,
		Status:                "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	// Initial full scan: Inception added, IgnoredMovie skipped due to .ignore.
	stats, err := svc.ScanLibrary(context.Background(), lib.ID)
	if err != nil {
		t.Fatalf("initial scan: %v", err)
	}
	if stats.ItemsAdded != 1 {
		t.Fatalf("expected 1 movie added (ignoring .ignore dir), got %+v", stats)
	}

	// Add second movie and run targeted ScanPaths ONLY for Interstellar.
	if err := os.MkdirAll(m2Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m2File := filepath.Join(m2Dir, "Interstellar (2014).strm")
	if err := os.WriteFile(m2File, []byte("https://example.com/2.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pStats, err := svc.ScanPaths(context.Background(), lib.ID, []string{m2File}, nil)
	if err != nil {
		t.Fatalf("partial scan add: %v", err)
	}
	if pStats.ItemsAdded != 1 || pStats.ItemsRemoved != 0 {
		t.Fatalf("expected 1 added, 0 removed, got %+v", pStats)
	}

	var activeCount int64
	db.Read().Model(&model.Item{}).Where("library_id = ? AND soft_deleted_at IS NULL AND type = ?", lib.ID, "Movie").Count(&activeCount)
	if activeCount != 2 {
		t.Fatalf("expected 2 active movies after partial add, got %d", activeCount)
	}

	// Delete Interstellar directory and run targeted ScanPaths ONLY on m2Dir -> Inception MUST remain untouched!
	if err := os.RemoveAll(m2Dir); err != nil {
		t.Fatal(err)
	}
	dStats, err := svc.ScanPaths(context.Background(), lib.ID, []string{m2Dir}, nil)
	if err != nil {
		t.Fatalf("partial scan delete: %v", err)
	}
	if dStats.ItemsRemoved != 1 {
		t.Fatalf("expected 1 removed, got %+v", dStats)
	}
	db.Read().Model(&model.Item{}).Where("library_id = ? AND soft_deleted_at IS NULL AND type = ?", lib.ID, "Movie").Count(&activeCount)
	if activeCount != 1 {
		t.Fatalf("expected 1 remaining active movie, got %d", activeCount)
	}
}

func TestScanPaths_TVEpisodeAddAndEmptyContainerCleanup(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)

	root := t.TempDir()
	seasonDir := filepath.Join(root, "Severance (2022)", "Season 01")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ep1 := filepath.Join(seasonDir, "Severance.S01E01.strm")
	if err := os.WriteFile(ep1, []byte("https://example.com/s01e01.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{
		ID:                    "lib-tv-paths",
		Name:                  "TV",
		Kind:                  "tvshows",
		PathsJSON:             string(pathsJSON),
		EnableRealtimeMonitor: true,
		AutoGroupSeries:       true,
		Status:                "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	// Partial scan directly on new episode file (even before any full scan).
	stats, err := svc.ScanPaths(context.Background(), lib.ID, []string{ep1}, nil)
	if err != nil {
		t.Fatalf("partial scan tv ep1: %v", err)
	}
	if stats.ItemsAdded != 1 {
		t.Fatalf("expected 1 episode added, got %+v", stats)
	}

	var seriesCnt, epCnt int64
	db.Read().Model(&model.Item{}).Where("library_id = ? AND soft_deleted_at IS NULL AND type = ?", lib.ID, "Series").Count(&seriesCnt)
	db.Read().Model(&model.Item{}).Where("library_id = ? AND soft_deleted_at IS NULL AND type = ?", lib.ID, "Episode").Count(&epCnt)
	if seriesCnt != 1 || epCnt != 1 {
		t.Fatalf("expected 1 series & 1 episode, got series=%d ep=%d", seriesCnt, epCnt)
	}

	// Delete the sole episode -> Episode, Season, and Series should all be soft-deleted.
	if err := os.Remove(ep1); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanPaths(context.Background(), lib.ID, []string{ep1}, nil); err != nil {
		t.Fatalf("partial scan delete ep1: %v", err)
	}
	db.Read().Model(&model.Item{}).Where("library_id = ? AND soft_deleted_at IS NULL AND type = ?", lib.ID, "Series").Count(&seriesCnt)
	db.Read().Model(&model.Item{}).Where("library_id = ? AND soft_deleted_at IS NULL AND type = ?", lib.ID, "Episode").Count(&epCnt)
	if seriesCnt != 0 || epCnt != 0 {
		t.Fatalf("expected empty series/episodes cleaned up, got series=%d ep=%d", seriesCnt, epCnt)
	}
}
