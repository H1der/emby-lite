package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"emby-lite/internal/model"
)

func TestZeroChangeScanDoesNotBumpLibraryRevision(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)
	root := t.TempDir()
	movieDir := filepath.Join(root, "Movie One (2024)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(movieDir, "Movie.One.2024.strm")
	if err := os.WriteFile(file, []byte("https://example.com/movie.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := model.Library{ID: "lib-zero-change", Name: "Zero", Kind: "movies", PathsJSON: `["` + filepath.ToSlash(root) + `"]`, Status: "idle"}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	if stats, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil || stats.ItemsAdded != 1 {
		t.Fatalf("initial scan stats=%+v err=%v", stats, err)
	}
	rev1 := db.GetLibraryRevision()
	// Full rescan with no changes must not bump the library revision.
	if stats, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil || stats.ItemsAdded != 0 || stats.ItemsUpdated != 0 || stats.ItemsMoved != 0 || stats.ItemsRemoved != 0 {
		t.Fatalf("second scan stats=%+v err=%v", stats, err)
	}
	if rev2 := db.GetLibraryRevision(); rev2 != rev1 {
		t.Fatalf("zero-change full scan bumped library revision: %s -> %s", rev1, rev2)
	}
	// Targeted partial refresh with no changes must also keep the revision stable.
	if stats, err := svc.ScanPaths(context.Background(), lib.ID, []string{file}, nil); err != nil || stats.ItemsAdded != 0 || stats.ItemsUpdated != 0 || stats.ItemsMoved != 0 || stats.ItemsRemoved != 0 {
		t.Fatalf("partial scan stats=%+v err=%v", stats, err)
	}
	if rev3 := db.GetLibraryRevision(); rev3 != rev1 {
		t.Fatalf("zero-change partial scan bumped library revision: %s -> %s", rev1, rev3)
	}
	// Root foldering startup marker is fingerprint-idempotent and skips repeat scans.
	_, _ = svc.EnsureLibraryRootFolders()
	if db.GetSetting(libraryRootFoldersMarkerKey, "") == "" {
		t.Fatal("expected root folders fingerprint marker to be stored")
	}
	if r2, m2 := svc.EnsureLibraryRootFolders(); r2 != 0 || m2 != 0 {
		t.Fatalf("second EnsureLibraryRootFolders=(%d,%d), want (0,0)", r2, m2)
	}
	if r2, m2 := svc.EnsureLibraryRootFolders(); r2 != 0 || m2 != 0 {
		t.Fatalf("second EnsureLibraryRootFolders=(%d,%d), want (0,0)", r2, m2)
	}
	_ = svc.CleanupInvalidFolders()
	if again := svc.CleanupInvalidFolders(); again != 0 {
		t.Fatalf("second CleanupInvalidFolders=%d, want 0", again)
	}
}
