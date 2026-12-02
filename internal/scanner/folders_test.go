package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"emby-lite/internal/model"
)

func TestScanLibraryMaterializesFolderHierarchy(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)

	root := t.TempDir()
	// 分类/ → 分类/漫威/ → movie file; plus a flat single-movie directory that must
	// stay collapsed (Emby's CollapseSingleItemFolders behaviour).
	groupDir := filepath.Join(root, "漫威系列")
	subDir := filepath.Join(groupDir, "钢铁侠 (2008)")
	singleDir := filepath.Join(root, "盗梦空间 (2010)")
	for _, dir := range []string{subDir, singleDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(subDir, "钢铁侠 (2008).strm"), []byte("https://example.com/ironman.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(singleDir, "盗梦空间 (2010).strm"), []byte("https://example.com/inception.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{
		ID:        "lib-folder-plan",
		Name:      "Movies",
		Kind:      "movies",
		PathsJSON: string(pathsJSON),
		Status:    "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("scan: %v", err)
	}

	var folders []model.Item
	if err := db.Read().Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Folder").Find(&folders).Error; err != nil {
		t.Fatal(err)
	}
	// Only the grouping directory is materialized: a directory holding a single
	// video and no sub-directories collapses into that video (Emby's
	// CollapseSingleItemFolders default), so 漫威系列/钢铁侠 (2008) and
	// 盗梦空间 (2010) never become folders of their own.
	if len(folders) != 1 {
		t.Fatalf("expected 1 folder, got %d: %+v", len(folders), folders)
	}
	byDir := map[string]model.Item{}
	for _, f := range folders {
		byDir[f.DirPath] = f
		if !f.IsFolder {
			t.Fatalf("folder item must have IsFolder=true: %+v", f)
		}
	}
	group, ok := byDir[groupDir]
	if !ok {
		t.Fatalf("group folder missing: %+v", byDir)
	}
	if group.ParentID != lib.ID {
		t.Fatalf("group folder should hang off the library, got parent %q", group.ParentID)
	}
	if _, ok := byDir[subDir]; ok {
		t.Fatalf("single-video directory must collapse into its movie: %+v", byDir)
	}

	var movie model.Item
	if err := db.Read().Where("library_id = ? AND type = ? AND name = ?", lib.ID, "Movie", "钢铁侠").First(&movie).Error; err != nil {
		t.Fatalf("movie missing: %v", err)
	}
	if movie.ParentID != group.ID {
		t.Fatalf("movie parent = %q, want folder %q", movie.ParentID, group.ID)
	}
	var flat model.Item
	if err := db.Read().Where("library_id = ? AND type = ? AND name = ?", lib.ID, "Movie", "盗梦空间").First(&flat).Error; err != nil {
		t.Fatalf("flat movie missing: %v", err)
	}
	if flat.ParentID != lib.ID {
		t.Fatalf("collapsed movie parent = %q, want library %q", flat.ParentID, lib.ID)
	}

	// A rescan must be idempotent: same folder ids, nothing soft-deleted.
	before := map[string]string{}
	for _, f := range folders {
		before[f.DirPath] = f.ID
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	var again []model.Item
	_ = db.Read().Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Folder").Find(&again).Error
	if len(again) != 1 {
		t.Fatalf("rescan changed folder count: %d", len(again))
	}
	for _, f := range again {
		if before[f.DirPath] != f.ID {
			t.Fatalf("folder id changed across scans: %q -> %q", before[f.DirPath], f.ID)
		}
	}

	// Removing the group directory must retire both folders.
	if err := os.RemoveAll(groupDir); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("scan after removal: %v", err)
	}
	var rows []model.Item
	_ = db.Read().Unscoped().Where("library_id = ? AND type = ?", lib.ID, "Folder").Find(&rows).Error
	live := 0
	for _, r := range rows {
		if r.SoftDeletedAt == nil {
			live++
		}
		t.Logf("folder row dir=%q deleted=%v scanKey=%q", r.DirPath, r.SoftDeletedAt != nil, r.ScanKey)
	}
	if live != 0 {
		t.Fatalf("expected folders cleaned up, got %d", live)
	}
}

func TestBuildFolderPlanSkipsSeriesDirs(t *testing.T) {
	root := filepath.Clean("/media/tv")
	groupDir := filepath.Join(root, "科幻剧")
	seriesDir := filepath.Join(groupDir, "Severance (2022)")
	seasonDir := filepath.Join(seriesDir, "Season 01")

	lib := &model.Library{ID: "lib1", Kind: "tvshows", PathsJSON: "[]"}
	snapshots := map[string]*dirSnapshot{
		root:      {dir: root},
		groupDir:  {dir: groupDir},
		seriesDir: {dir: seriesDir},
		seasonDir: {dir: seasonDir},
	}
	candidates := []scanCandidate{
		{root: root, path: filepath.Join(seasonDir, "Severance.S01E01.mkv"), dir: seasonDir, name: "Severance.S01E01.mkv"},
	}
	skip := tvContainerDirs(lib, candidates)
	if !skip[seriesDir] || !skip[seasonDir] {
		t.Fatalf("series/season dirs must be skipped: %+v", skip)
	}
	plan := buildFolderPlan(lib.ID, []string{root}, snapshots, skip, map[string]int{seasonDir: 1}, nil)
	if _, ok := plan.byDir[seriesDir]; ok {
		t.Fatalf("series directory must not become a Folder")
	}
	if _, ok := plan.byDir[seasonDir]; ok {
		t.Fatalf("season directory must not become a Folder")
	}
	if _, ok := plan.byDir[groupDir]; !ok {
		t.Fatalf("plain grouping directory should become a Folder: %+v", plan.byDir)
	}
	if _, ok := plan.byDir[root]; ok {
		t.Fatalf("library root must not become a Folder")
	}
	if got := plan.parentItemID(lib, seriesDir); got != plan.byDir[groupDir] {
		t.Fatalf("series should hang under the grouping folder, got %q", got)
	}
}
