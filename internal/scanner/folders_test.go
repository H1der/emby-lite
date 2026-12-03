package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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
	// Both the library's physical root and the grouping directory are
	// materialized: Emby exposes every configured path as a browsable Folder
	// directly under the library. A directory holding a single video and no
	// sub-directories collapses into that video (Emby's CollapseSingleItemFolders
	// default), so 漫威系列/钢铁侠 (2008) and 盗梦空间 (2010) never become folders of
	// their own.
	if len(folders) != 2 {
		t.Fatalf("expected 2 folders (library root + grouping dir), got %d: %+v", len(folders), folders)
	}
	byDir := map[string]model.Item{}
	for _, f := range folders {
		byDir[f.DirPath] = f
		if !f.IsFolder {
			t.Fatalf("folder item must have IsFolder=true: %+v", f)
		}
	}
	rootFolder, ok := byDir[root]
	if !ok {
		t.Fatalf("library root folder missing: %+v", byDir)
	}
	if rootFolder.ParentID != "" {
		t.Fatalf("library root folder must not have a parent, got %q", rootFolder.ParentID)
	}
	group, ok := byDir[groupDir]
	if !ok {
		t.Fatalf("group folder missing: %+v", byDir)
	}
	if group.ParentID != rootFolder.ID {
		t.Fatalf("group folder should hang off the library root folder, got parent %q", group.ParentID)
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
	if flat.ParentID != rootFolder.ID {
		t.Fatalf("collapsed movie parent = %q, want library root folder %q", flat.ParentID, rootFolder.ID)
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
	if len(again) != 2 {
		t.Fatalf("rescan changed folder count: %d", len(again))
	}
	for _, f := range again {
		if before[f.DirPath] != f.ID {
			t.Fatalf("folder id changed across scans: %q -> %q", before[f.DirPath], f.ID)
		}
	}

	// Removing the group directory must retire its folder and its child folders,
	// leaving only the library's physical root folder.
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
			if r.DirPath != root {
				t.Fatalf("unexpected surviving folder %q", r.DirPath)
			}
		}
		t.Logf("folder row dir=%q deleted=%v scanKey=%q", r.DirPath, r.SoftDeletedAt != nil, r.ScanKey)
	}
	if live != 1 {
		t.Fatalf("expected only the library root folder to survive, got %d", live)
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
	if _, ok := plan.byDir[root]; !ok {
		t.Fatalf("library root must become a Folder: %+v", plan.byDir)
	}
	parentOf := func(dir string) string {
		for _, node := range plan.nodes {
			if node.dir == dir {
				return node.parentDir
			}
		}
		return "<missing>"
	}
	if got := parentOf(groupDir); got != root {
		t.Fatalf("grouping directory should hang under the library root folder %q, got %q", root, got)
	}
	if got := parentOf(root); got != "" {
		t.Fatalf("library root folder should have no parent directory, got %q", got)
	}
	if got := plan.parentItemID(lib, seriesDir); got != plan.byDir[groupDir] {
		t.Fatalf("series should hang under the grouping folder, got %q", got)
	}
}

// TestScanLibraryIgnoresMetadataDirs guards the Emby ignore patterns: a
// "metadata" directory holds scraper artefacts, never media, so it must not be
// materialized as a browsable Folder. Real Emby libraries contain none.
func TestScanLibraryIgnoresMetadataDirs(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)

	root := t.TempDir()
	movieDir := filepath.Join(root, "盗梦空间 (2010)")
	metadataDir := filepath.Join(movieDir, "metadata")
	for _, dir := range []string{movieDir, metadataDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(movieDir, "盗梦空间 (2010).strm"), []byte("https://example.com/inception.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(metadataDir, "poster.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-ignore-metadata", Name: "Movies", Kind: "movies", PathsJSON: string(pathsJSON), Status: "idle"}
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
	for _, f := range folders {
		if strings.EqualFold(filepath.Base(f.DirPath), "metadata") {
			t.Fatalf("metadata directory must be ignored, got folder %+v", f)
		}
	}
	// The library's physical root is browsable, but nothing below it: the
	// single-movie directory collapses into the movie and "metadata" is ignored.
	if len(folders) != 1 {
		t.Fatalf("expected only the library root folder, got %d: %+v", len(folders), folders)
	}
	if filepath.Clean(folders[0].DirPath) != filepath.Clean(root) {
		t.Fatalf("unexpected folder %+v", folders[0])
	}
}

// TestScanReparentsFlattenedSeries reproduces the reported bug: the Emby
// migration attached grouping-folder children (Series) to the library root, so
// opening the grouping folder returned nothing. A rescan must re-attach them
// without re-ingesting the (unchanged) media files.
func TestScanReparentsFlattenedSeries(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)

	root := t.TempDir()
	groupDir := filepath.Join(root, "生活大爆炸")
	s1 := filepath.Join(groupDir, "生活大爆炸S01")
	s2 := filepath.Join(groupDir, "生活大爆炸S02")
	for _, dir := range []string{s1, s2} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	files := map[string]string{
		filepath.Join(s1, "生活大爆炸.S01E01.strm"): "https://example.com/s01e01.mp4\n",
		filepath.Join(s2, "生活大爆炸.S02E01.strm"): "https://example.com/s02e01.mp4\n",
	}
	for path, body := range files {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	pathsJSON, _ := json.Marshal([]string{root})
	// Auto-grouping would merge the two similarly named series; this test is about
	// the parent chain, so keep consolidation out of the way.
	lib := model.Library{ID: "lib-reparent", Name: "TV", Kind: "tvshows", PathsJSON: string(pathsJSON), Status: "idle"}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	// The columns default to true in the schema; turn them off explicitly so the
	// test observes the parent chain instead of series consolidation.
	if err := db.Gorm.Model(&model.Library{}).Where("id = ?", lib.ID).
		UpdateColumns(map[string]any{"auto_merge_versions": false, "auto_group_series": false}).Error; err != nil {
		t.Fatal(err)
	}
	lib.AutoMergeVersions = false
	lib.AutoGroupSeries = false
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("scan: %v", err)
	}

	var group model.Item
	if err := db.Read().Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL AND name = ?", lib.ID, "Folder", "生活大爆炸").First(&group).Error; err != nil {
		t.Fatalf("grouping folder missing: %v", err)
	}
	assertSeriesParent := func(stage string) {
		t.Helper()
		var series []model.Item
		if err := db.Read().Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Series").Find(&series).Error; err != nil {
			t.Fatal(err)
		}
		if len(series) != 2 {
			t.Fatalf("%s: expected 2 series, got %d: %+v", stage, len(series), series)
		}
		for _, s := range series {
			if s.ParentID != group.ID {
				t.Fatalf("%s: series %q should hang under the grouping folder %q, got %q", stage, s.Name, group.ID, s.ParentID)
			}
		}
	}
	assertSeriesParent("after first scan")

	// Simulate the flattened migration: everything points at the library root.
	if err := db.Gorm.Model(&model.Item{}).
		Where("library_id = ? AND type = ?", lib.ID, "Series").
		Update("parent_id", lib.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Model(&model.Item{}).
		Where("library_id = ? AND type = ?", lib.ID, "Season").
		Update("parent_id", lib.ID).Error; err != nil {
		t.Fatal(err)
	}

	// Rescanning unchanged media must repair the parent chain.
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("rescan: %v", err)
	}
	assertSeriesParent("after rescan")
}

// TestCleanupInvalidFoldersRemovesMetadataAndSeasonRows verifies startup cleanup
// retires legacy scraper-artefact folders ("metadata", nested metadata subdirs,
// "Season 2") left over from older versions while keeping the library root and
// genuine grouping folders intact.
func TestCleanupInvalidFoldersRemovesMetadataAndSeasonRows(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)

	root := t.TempDir()
	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-clean-folders", Name: "电视节目", Kind: "tvshows", PathsJSON: string(pathsJSON), Status: "idle"}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	groupDir := filepath.Join(root, "生活大爆炸")
	metaDir := filepath.Join(groupDir, "Season 1", "metadata")
	nestedMetaDir := filepath.Join(metaDir, "thumbs")
	seasonDir := filepath.Join(groupDir, "Season 2")
	extraDir := filepath.Join(groupDir, "extrafanart")

	seed := []model.Item{
		{ID: "f-root", LibraryID: lib.ID, ParentID: "", Type: "Folder", IsFolder: true, Name: filepath.Base(root), DirPath: root, ScanKey: FolderScanKey(lib.ID, root)},
		{ID: "f-group", LibraryID: lib.ID, ParentID: "f-root", Type: "Folder", IsFolder: true, Name: "生活大爆炸", DirPath: groupDir, ScanKey: FolderScanKey(lib.ID, groupDir)},
		{ID: "f-meta", LibraryID: lib.ID, ParentID: lib.ID, Type: "Folder", IsFolder: true, Name: "metadata", DirPath: metaDir, ScanKey: FolderScanKey(lib.ID, metaDir)},
		{ID: "f-meta-sub", LibraryID: lib.ID, ParentID: "f-meta", Type: "Folder", IsFolder: true, Name: "thumbs", DirPath: nestedMetaDir, ScanKey: FolderScanKey(lib.ID, nestedMetaDir)},
		{ID: "f-season", LibraryID: lib.ID, ParentID: lib.ID, Type: "Folder", IsFolder: true, Name: "Season 2", DirPath: seasonDir, ScanKey: FolderScanKey(lib.ID, seasonDir)},
		{ID: "f-extra", LibraryID: lib.ID, ParentID: lib.ID, Type: "Folder", IsFolder: true, Name: "extrafanart", DirPath: extraDir, ScanKey: FolderScanKey(lib.ID, extraDir)},
	}
	for _, it := range seed {
		if err := db.Gorm.Create(&it).Error; err != nil {
			t.Fatal(err)
		}
	}

	removed := svc.CleanupInvalidFolders()
	if removed != 4 {
		t.Fatalf("expected 4 invalid folders removed, got %d", removed)
	}

	var live []model.Item
	if err := db.Read().Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Folder").Find(&live).Error; err != nil {
		t.Fatal(err)
	}
	if len(live) != 2 {
		t.Fatalf("expected root + grouping folder to survive, got %d: %+v", len(live), live)
	}
	seen := map[string]bool{}
	for _, it := range live {
		seen[it.ID] = true
	}
	if !seen["f-root"] || !seen["f-group"] {
		t.Fatalf("unexpected surviving folders: %+v", live)
	}

	// Second call must be a no-op.
	if again := svc.CleanupInvalidFolders(); again != 0 {
		t.Fatalf("expected idempotent cleanup (0 removed), got %d", again)
	}
}

// TestEnsureLibraryRootFoldersBackfillsExistingDatabase reproduces the upgraded
// NAS state (Image 1 -> Image 2): a multi-root library migrated or scanned before
// physical root folders were materialized has no root Folder rows and all Series
// and grouping Folders hang directly off library_id. EnsureLibraryRootFolders must
// create the 3 physical root folders and reparent every item into its root/group
// without requiring a rescan or re-migration.
func TestEnsureLibraryRootFoldersBackfillsExistingDatabase(t *testing.T) {
	db := openScannerTestDB(t)
	svc := NewService(db, nil)

	paths := []string{
		"/my_media/番剧",
		"/my_netdisk/strm-link/Media/动漫",
		"/my_netdisk/Media/动漫",
	}
	pathsJSON, _ := json.Marshal(paths)
	lib := model.Library{
		ID:        "lib-anime-upgrade",
		Name:      "动漫",
		Kind:      "tvshows",
		PathsJSON: string(pathsJSON),
		Status:    "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	// Seed legacy rows: grouping folder + series hanging off lib.ID or "".
	seed := []model.Item{
		{ID: "grp-ova", LibraryID: lib.ID, ParentID: lib.ID, Type: "Folder", IsFolder: true, Name: "剧场版", DirPath: "/my_media/番剧/剧场版", ScanKey: FolderScanKey(lib.ID, "/my_media/番剧/剧场版")},
		{ID: "s-bangumi", LibraryID: lib.ID, ParentID: lib.ID, Type: "Series", IsFolder: true, Name: "白圣女与黑牧师", DirPath: "/my_media/番剧/白圣女与黑牧师", ScanKey: "series:lib-anime-upgrade:/my_media/番剧/白圣女与黑牧师"},
		{ID: "s-ova", LibraryID: lib.ID, ParentID: lib.ID, Type: "Series", IsFolder: true, Name: "剧场版1", DirPath: "/my_media/番剧/剧场版/剧场版1", ScanKey: "series:lib-anime-upgrade:/my_media/番剧/剧场版/剧场版1"},
		{ID: "s-strm", LibraryID: lib.ID, ParentID: lib.ID, Type: "Series", IsFolder: true, Name: "七龙珠", DirPath: "/my_netdisk/strm-link/Media/动漫/七龙珠", ScanKey: "series:lib-anime-upgrade:/my_netdisk/strm-link/Media/动漫/七龙珠"},
		{ID: "s-local", LibraryID: lib.ID, ParentID: "", Type: "Series", IsFolder: true, Name: "夏日重现", DirPath: "/my_netdisk/Media/动漫/夏日重现", ScanKey: "series:lib-anime-upgrade:/my_netdisk/Media/动漫/夏日重现"},
	}
	for _, it := range seed {
		if err := db.Gorm.Create(&it).Error; err != nil {
			t.Fatal(err)
		}
	}

	rootsEnsured, reparented := svc.EnsureLibraryRootFolders()
	if rootsEnsured != 3 {
		t.Fatalf("expected 3 root folders ensured, got %d", rootsEnsured)
	}
	if reparented != 5 {
		t.Fatalf("expected 5 items reparented, got %d", reparented)
	}

	var roots []model.Item
	if err := db.Read().
		Where("library_id = ? AND type = ? AND parent_id = '' AND soft_deleted_at IS NULL", lib.ID, "Folder").
		Find(&roots).Error; err != nil {
		t.Fatal(err)
	}
	if len(roots) != 3 {
		t.Fatalf("expected 3 physical root folders, got %d: %+v", len(roots), roots)
	}
	rootByDir := map[string]model.Item{}
	for _, r := range roots {
		rootByDir[r.DirPath] = r
	}
	for _, p := range paths {
		if _, ok := rootByDir[p]; !ok {
			t.Fatalf("missing root folder for %q in %+v", p, roots)
		}
	}

	wantParent := map[string]string{
		"grp-ova":   rootByDir["/my_media/番剧"].ID,
		"s-bangumi": rootByDir["/my_media/番剧"].ID,
		"s-ova":     "grp-ova",
		"s-strm":    rootByDir["/my_netdisk/strm-link/Media/动漫"].ID,
		"s-local":   rootByDir["/my_netdisk/Media/动漫"].ID,
	}
	for id, want := range wantParent {
		var row model.Item
		if err := db.Read().Where("id = ?", id).First(&row).Error; err != nil {
			t.Fatalf("load %s: %v", id, err)
		}
		if row.ParentID != want {
			t.Fatalf("item %s (%s) parent_id = %q, want %q", id, row.Name, row.ParentID, want)
		}
	}

	// Second call must be idempotent.
	if r2, m2 := svc.EnsureLibraryRootFolders(); r2 != 0 || m2 != 0 {
		t.Fatalf("expected idempotent second run (0, 0), got (%d, %d)", r2, m2)
	}
}

func TestBuildFolderPlanNeverCollapsesSingleVideoRoot(t *testing.T) {
	root := filepath.Join(t.TempDir(), "movies-single")
	snapshots := map[string]*dirSnapshot{
		root: {dir: root},
	}
	plan := buildFolderPlan("lib-single-vid", []string{root}, snapshots, map[string]bool{}, map[string]int{root: 1}, nil)
	if _, ok := plan.byDir[filepath.Clean(root)]; !ok {
		t.Fatalf("library physical root must never be collapsed even with 1 video and 0 subdirs")
	}
}
