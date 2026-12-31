package scanner

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"emby-lite/internal/model"
)

func TestScanPathsDetectsItemCountMismatchAndBumps(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)
	root := t.TempDir()
	movieDir := filepath.Join(root, "Movie Count (2024)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(movieDir, "Movie.Count.2024.strm")
	if err := os.WriteFile(file, []byte("https://example.com/movie.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	lib := model.Library{ID: "lib-count", Name: "Count", Kind: "movies", PathsJSON: `["` + filepath.ToSlash(root) + `"]`, Status: "idle"}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Exec("UPDATE libraries SET item_count = 99 WHERE id = ?", lib.ID).Error; err != nil {
		t.Fatal(err)
	}
	rev1 := db.GetLibraryRevision()
	if _, err := svc.ScanPaths(context.Background(), lib.ID, []string{file}, nil); err != nil {
		t.Fatal(err)
	}
	var got model.Library
	if err := db.Gorm.Where("id = ?", lib.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.ItemCount != 1 {
		t.Fatalf("item_count=%d, want 1", got.ItemCount)
	}
	if db.GetLibraryRevision() == rev1 {
		t.Fatal("item_count mismatch did not bump library revision")
	}
}

func TestFolderRepairFailureDoesNotMarkComplete(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)
	root := t.TempDir()
	lib := model.Library{ID: "lib-fail", Name: "Fail", Kind: "movies", PathsJSON: `["` + filepath.ToSlash(root) + `"]`, Status: "idle"}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Exec("DROP TABLE items").Error; err != nil {
		t.Fatal(err)
	}
	if got := svc.CleanupInvalidFolders(); got != 0 {
		t.Fatalf("CleanupInvalidFolders=%d, want 0", got)
	}
	if marker := db.GetSetting(foldersCleanupMarkerKey, ""); marker != "" {
		t.Fatalf("cleanup failure wrote completion marker %q", marker)
	}
	if r, m := svc.EnsureLibraryRootFolders(); r != 0 || m != 0 {
		t.Fatalf("EnsureLibraryRootFolders=(%d,%d), want (0,0)", r, m)
	}
	if marker := db.GetSetting(libraryRootFoldersMarkerKey, ""); marker != "" {
		t.Fatalf("ensure root failure wrote completion marker %q", marker)
	}
}

func TestFolderRootsFingerprintStable(t *testing.T) {
	a := []model.Library{
		{ID: "l2", Kind: "movies", PathsJSON: `["/b"]`},
		{ID: "l1", Kind: "tvshows", PathsJSON: `["/a"]`},
	}
	b := []model.Library{a[1], a[0]}
	fp1 := folderRootsFingerprint(a, "rev1")
	fp2 := folderRootsFingerprint(b, "rev1")
	if fp1 != fp2 {
		t.Fatalf("fingerprint depends on query order: %s != %s", fp1, fp2)
	}
	if fp1 == folderRootsFingerprint(a, "rev2") {
		t.Fatal("fingerprint does not reflect library revision/data change")
	}
}
