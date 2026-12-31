package scanner

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/model"

	"gorm.io/gorm"
)

func TestP109CountFailurePreservesItemCount(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)
	root := t.TempDir()
	movieDir := filepath.Join(root, "New Movie (2024)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(movieDir, "New.Movie.2024.strm")
	if err := os.WriteFile(file, []byte("https://example.com/new.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-r3-count", Name: "CountFail", Kind: "movies", PathsJSON: string(pathsJSON), Status: "idle", ItemCount: 7}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	if db.ReadGorm == nil {
		t.Fatal("expected file-backed read pool for count failure injection")
	}
	if err := db.ReadGorm.Callback().Query().Before("gorm:query").Register("r3_fail_item_count", func(tx *gorm.DB) {
		if _, ok := tx.Statement.Dest.(*int64); ok && tx.Statement.Table == "items" {
			tx.AddError(errors.New("injected count failure"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	stats, err := svc.ScanPaths(context.Background(), lib.ID, []string{file}, nil)
	if err == nil {
		t.Fatalf("expected count failure to be returned, stats=%+v", stats)
	}
	if stats.ItemsAdded == 0 {
		t.Fatalf("expected new item to be committed before count failure: %+v", stats)
	}
	var got model.Library
	if err := db.Gorm.Where("id = ?", lib.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.ItemCount != 7 {
		t.Fatalf("count failure clobbered item_count: got %d want 7", got.ItemCount)
	}
	var added int64
	if err := db.Gorm.Model(&model.Item{}).Where("library_id = ? AND soft_deleted_at IS NULL", lib.ID).Count(&added).Error; err != nil {
		t.Fatal(err)
	}
	if added == 0 {
		t.Fatal("new item was not persisted")
	}
}

func TestP109EnsureRootFoldersPartialSuccessStillPublishesRevision(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)
	rootA := t.TempDir()
	rootB := t.TempDir()
	now := time.Now().UTC()
	pathsA, _ := json.Marshal([]string{rootA})
	pathsB, _ := json.Marshal([]string{rootB})
	libA := model.Library{ID: "lib-r3-a", Name: "A", Kind: "movies", PathsJSON: string(pathsA), Status: "idle", CreatedAt: now, UpdatedAt: now}
	libB := model.Library{ID: "lib-r3-b", Name: "B", Kind: "movies", PathsJSON: string(pathsB), Status: "idle", CreatedAt: now, UpdatedAt: now}
	if err := db.Gorm.Create(&libA).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&libB).Error; err != nil {
		t.Fatal(err)
	}
	mk := func(it model.Item) {
		it.ScanKey = "sk-" + it.ID
		it.RandomKey = "rk-" + it.ID
		it.AddedAt, it.CreatedAt, it.UpdatedAt = now, now, now
		if err := db.Gorm.Create(&it).Error; err != nil {
			t.Fatal(err)
		}
	}
	mk(model.Item{ID: "r3-f-a-movie", LibraryID: libA.ID, ParentID: libA.ID, Type: "Movie", Name: "A Movie", DirPath: filepath.Join(rootA, "A Movie")})
	mk(model.Item{ID: "r3-f-b-movie", LibraryID: libB.ID, ParentID: libB.ID, Type: "Movie", Name: "B Movie", DirPath: filepath.Join(rootB, "B Movie")})
	if err := db.Gorm.Exec(`CREATE TRIGGER r3_fail_b_reparent
		BEFORE UPDATE ON items
		WHEN OLD.library_id = 'lib-r3-b' AND NEW.parent_id <> ''
		BEGIN
			SELECT RAISE(ABORT, 'simulated library B reparent failure');
		END;`).Error; err != nil {
		t.Fatal(err)
	}
	oldRev := db.GetLibraryRevision()
	roots, reparented := svc.EnsureLibraryRootFolders()
	if roots == 0 && reparented == 0 {
		t.Fatalf("expected partial committed changes, roots=%d reparented=%d", roots, reparented)
	}
	if db.GetLibraryRevision() == oldRev {
		t.Fatal("partial committed root folder changes did not publish library revision")
	}
	if marker := db.GetSetting(libraryRootFoldersMarkerKey, ""); marker != "" {
		t.Fatalf("partial failure wrote completion marker %q", marker)
	}
}
