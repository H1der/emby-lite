package scanner

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"emby-lite/internal/model"
)

// Emby models directories as browsable Folder items (type=3). Clients rely on
// that: browsing a library in "folder" mode sends
// `ParentId=<folder>&IncludeItemTypes=Movie,Series,Video,Folder` and expects the
// folder's own children back. Without real Folder rows such a lookup falls back
// to the library-wide media listing, which is why clicking a folder used to show
// movies instead of the folder contents.
//
// Like Emby's default `CollapseSingleItemFolders` behaviour, a directory that
// holds exactly one video and no subdirectories is not materialized: its single
// media item takes the folder's place so flat "one folder per movie" libraries
// keep showing movies directly.

// FolderScanKey is the scan key used for scanner-managed Folder items. The Emby
// migration reuses it so imported folders are adopted (not duplicated) by later
// scans.
func FolderScanKey(libID, dir string) string {
	return fmt.Sprintf("folder:%s:%s", libID, filepath.Clean(dir))
}

// FolderItemID derives the deterministic item id for a directory.
func FolderItemID(libID, dir string) string {
	return StableID("item", FolderScanKey(libID, dir))
}

// folderNode is one directory that must be materialized as a Folder item.
type folderNode struct {
	dir       string
	parentDir string // empty means "directly under the library root"
	name      string
	snap      *dirSnapshot
}

// folderPlan is the deterministic set of Folder items for one scan run.
type folderPlan struct {
	nodes   []folderNode      // parents always precede their children
	byDir   map[string]string // absolute directory -> Folder item id
	known   map[string]string // every pre-existing Folder item (dir -> item id)
	roots   map[string]bool   // absolute library roots
	scanned []string          // directories actually walked in this run
}

// inScannedScope reports whether dir was covered by this scan run.
func (plan *folderPlan) inScannedScope(dir string) bool {
	if plan == nil {
		return false
	}
	clean := filepath.Clean(dir)
	for _, root := range plan.scanned {
		if clean == root || isSubPath(root, clean) {
			return true
		}
	}
	return false
}

func pathDepth(p string) int {
	return strings.Count(filepath.Clean(p), string(filepath.Separator))
}

func isUnderAnyRoot(dir string, roots map[string]bool) bool {
	for root := range roots {
		if isSubPath(root, dir) {
			return true
		}
	}
	return false
}

// hasSkippedAncestor reports whether dir sits below a directory that is already
// represented by a richer item type (Series / Season), below an ignored name
// (metadata, subs, extrafanart...), or is itself an ignored name. Emby never
// materializes those: a Season directory's "metadata" sub-directory is not a
// browsable Folder, so the whole subtree is pruned instead of only the directory
// itself.
func hasSkippedAncestor(dir string, roots, skip map[string]bool) bool {
	if isIgnoredDirName(filepath.Base(dir)) {
		return true
	}
	if roots[dir] {
		return false
	}
	for p := filepath.Dir(dir); ; p = filepath.Dir(p) {
		if roots[p] {
			return false
		}
		if skip[p] || isIgnoredDirName(filepath.Base(p)) {
			return true
		}
		if filepath.Dir(p) == p {
			return false
		}
	}
}

// buildFolderPlan derives the Folder tree from the directory snapshots collected
// during the walk.
//
//   - `skip` holds directories already represented by a richer item type
//     (Series / Season): those are browsable items themselves.
//   - `videoCounts` counts the video files directly inside each directory.
//   - `existing` maps already materialized Folder directories (scanner or
//     migration managed) to their item id: those are always kept, never collapsed.
func buildFolderPlan(libID string, roots []string, snapshots map[string]*dirSnapshot, skip map[string]bool, videoCounts map[string]int, existing map[string]string) *folderPlan {
	return buildFolderPlanScoped(libID, roots, roots, snapshots, skip, videoCounts, existing)
}

// buildFolderPlanScoped is buildFolderPlan with an explicit scan scope list, so
// partial (path-level) scans only ever prune folders they actually walked.
func buildFolderPlanScoped(libID string, roots, scanned []string, snapshots map[string]*dirSnapshot, skip map[string]bool, videoCounts map[string]int, existing map[string]string) *folderPlan {
	plan := &folderPlan{
		byDir:   make(map[string]string, len(snapshots)),
		known:   make(map[string]string, len(existing)),
		roots:   make(map[string]bool, len(roots)),
		scanned: make([]string, 0, len(scanned)),
	}
	for _, dir := range scanned {
		plan.scanned = append(plan.scanned, filepath.Clean(dir))
	}
	rootSet := make(map[string]bool, len(roots))
	for _, root := range roots {
		clean := filepath.Clean(root)
		rootSet[clean] = true
		plan.roots[clean] = true
	}
	for dir, id := range existing {
		plan.known[filepath.Clean(dir)] = id
	}

	// Count child directories so a directory with sub-directories is never collapsed.
	childCount := make(map[string]int, len(snapshots))
	for dir := range snapshots {
		clean := filepath.Clean(dir)
		parent := filepath.Dir(clean)
		if parent == clean {
			continue
		}
		childCount[parent]++
	}

	dirs := make([]string, 0, len(snapshots))
	for dir := range snapshots {
		clean := filepath.Clean(dir)
		if !rootSet[clean] {
			// Only directories below a configured library root are browsable, and a
			// directory that Emby represents with a richer item type (Series, Season)
			// or that lives inside an ignored container (metadata, subs, ...) is never
			// turned into a Folder.
			if skip[clean] || !isUnderAnyRoot(clean, rootSet) || hasSkippedAncestor(clean, rootSet, skip) {
				continue
			}
			// A season directory is represented by a Season item, never by a Folder.
			// Checked unconditionally (even for pre-existing Folder rows from older
			// versions) so stale "Season 2" Folder rows are cleaned up on rescan.
			if ParseSeasonDir(filepath.Base(clean)) >= 0 {
				continue
			}
		}
		if _, keep := plan.known[clean]; !keep {
			// Emby's CollapseSingleItemFolders: a directory with a single video and
			// no sub-directories is represented by that video itself.
			if childCount[clean] == 0 && videoCounts[clean] == 1 {
				continue
			}
		}
		dirs = append(dirs, clean)
	}
	sort.Slice(dirs, func(i, j int) bool {
		di, dj := pathDepth(dirs[i]), pathDepth(dirs[j])
		if di != dj {
			return di < dj
		}
		return dirs[i] < dirs[j]
	})

	inPlan := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		inPlan[dir] = true
	}

	for _, dir := range dirs {
		parentDir := ""
		for p := filepath.Dir(dir); p != dir; p = filepath.Dir(p) {
			if rootSet[p] {
				// A library root is itself a Folder now, so its direct children hang
				// under it exactly like Emby's physical root folders.
				parentDir = p
				break
			}
			if inPlan[p] {
				parentDir = p
				break
			}
			if filepath.Dir(p) == p {
				break
			}
		}
		id, ok := plan.known[dir]
		if !ok {
			id = FolderItemID(libID, dir)
		}
		plan.nodes = append(plan.nodes, folderNode{
			dir:       dir,
			parentDir: parentDir,
			name:      filepath.Base(dir),
			snap:      snapshots[dir],
		})
		plan.byDir[dir] = id
	}
	return plan
}

// parentItemID resolves the item a path should hang under: the Folder item of
// the directory itself (when materialized), else its closest materialized
// ancestor directory, else the library itself.
func (plan *folderPlan) parentItemID(lib *model.Library, dir string) string {
	if plan == nil {
		return lib.ID
	}
	clean := filepath.Clean(dir)
	if id, ok := plan.byDir[clean]; ok {
		return id
	}
	if plan.roots[clean] {
		return lib.ID
	}
	for p := filepath.Dir(clean); p != clean; p = filepath.Dir(p) {
		if id, ok := plan.byDir[p]; ok {
			return id
		}
		if id, ok := plan.known[p]; ok {
			return id
		}
		if plan.roots[p] {
			return lib.ID
		}
		if filepath.Dir(p) == p {
			break
		}
	}
	return lib.ID
}

// itemParentID returns the item id a media file in mediaDir should hang under.
func (plan *folderPlan) itemParentID(lib *model.Library, mediaDir string) string {
	return plan.parentItemID(lib, filepath.Clean(mediaDir))
}

// loadExistingFolders returns the library's live Folder items keyed by directory.
func (s *Service) loadExistingFolders(libID string) map[string]string {
	var rows []model.Item
	out := make(map[string]string)
	if err := s.db.Read().
		Select("id, dir_path").
		Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", libID, "Folder").
		Find(&rows).Error; err != nil {
		return out
	}
	for _, row := range rows {
		if row.DirPath == "" {
			continue
		}
		out[filepath.Clean(row.DirPath)] = row.ID
	}
	return out
}

// tvContainerDirs returns the directories that are represented by Series or
// Season items instead of Folders. It mirrors prepareCandidate's isTV decision
// without touching the filesystem so the folder plan can be built up front.
func tvContainerDirs(lib *model.Library, candidates []scanCandidate) map[string]bool {
	skip := make(map[string]bool, 32)
	if lib.Kind != "tvshows" && lib.Kind != "mixed" {
		return skip
	}
	for _, cand := range candidates {
		fileName := cand.name
		parentName := filepath.Base(cand.dir)
		isTV := lib.Kind == "tvshows"
		if !isTV {
			isTV = ParseEpisodeName(fileName, parentName).Found || ParseSeasonDir(parentName) >= 0
		}
		if !isTV {
			continue
		}
		seasonDir := cand.dir
		seriesDir := cand.dir
		if ParseSeasonDir(parentName) >= 0 {
			seriesDir = filepath.Dir(cand.dir)
		}
		if !isSubPath(cand.root, seriesDir) || filepath.Clean(seriesDir) == filepath.Clean(cand.root) {
			seriesDir = cand.dir
			seasonDir = cand.dir
		}
		skip[filepath.Clean(seriesDir)] = true
		skip[filepath.Clean(seasonDir)] = true
	}
	return skip
}

// ensureFoldersTx upserts every planned Folder item so children can reference
// their parent ids immediately afterwards.
func (s *Service) ensureFoldersTx(tx *gorm.DB, lib *model.Library, plan *folderPlan, readImages bool, now time.Time) error {
	for _, node := range plan.nodes {
		scanKey := FolderScanKey(lib.ID, node.dir)
		id := plan.byDir[node.dir]
		// A library's physical root directories are the top of the Folder tree:
		// Emby keeps them outside any parent item, so they carry no parent id.
		parentID := ""
		if node.parentDir != "" {
			if pid, ok := plan.byDir[node.parentDir]; ok {
				parentID = pid
			}
		}

		var existing model.Item
		err := tx.Where("scan_key = ?", scanKey).First(&existing).Error
		item := model.Item{
			ID:             id,
			LibraryID:      lib.ID,
			ParentID:       parentID,
			Type:           "Folder",
			IsFolder:       true,
			Name:           node.name,
			SortName:       BuildSortName(node.name),
			PinyinInitials: PinyinInitials(node.name),
			DirPath:        node.dir,
			ScanKey:        scanKey,
			RandomKey:      StableID("rnd", scanKey)[:12],
			AddedAt:        now,
		}
		if err == nil {
			item.ID = existing.ID
			item.AddedAt = existing.AddedAt
			item.CreatedAt = existing.CreatedAt
			item.RandomKey = existing.RandomKey
			s.applyLockedFieldsTx(tx, &item, &existing)
		} else {
			item.CreatedAt = now
		}
		if saveErr := tx.Save(&item).Error; saveErr != nil {
			return saveErr
		}
		s.syncFTSTx(tx, &item)
		if readImages && node.snap != nil {
			if imgs := node.snap.discoverImages(""); len(imgs) > 0 {
				if imgErr := s.syncImagesTx(tx, item.ID, imgs); imgErr != nil {
					return imgErr
				}
			}
		}
		plan.byDir[node.dir] = item.ID
		plan.known[node.dir] = item.ID
	}
	return nil
}

// cleanupStaleFolders soft-deletes scanner-managed Folder items whose directory
// disappeared. Folders created by the Emby migration are left untouched.
func (s *Service) cleanupStaleFolders(lib *model.Library, plan *folderPlan, seenItems map[string]bool) int {
	var rows []model.Item
	if err := s.db.Read().
		Select("id, dir_path, scan_key").
		Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Folder").
		Find(&rows).Error; err != nil {
		return 0
	}
	prefix := fmt.Sprintf("folder:%s:", lib.ID)
	now := time.Now().UTC()
	removed := 0
	for _, row := range rows {
		if !strings.HasPrefix(row.ScanKey, prefix) {
			continue
		}
		if _, ok := plan.byDir[filepath.Clean(row.DirPath)]; ok {
			seenItems[row.ID] = true
			continue
		}
		if !plan.inScannedScope(row.DirPath) {
			seenItems[row.ID] = true
			continue
		}
		if err := s.db.Gorm.Model(&model.Item{}).Where("id = ?", row.ID).Update("soft_deleted_at", now).Error; err == nil {
			removed++
		}
	}
	return removed
}

// reparentExistingItems fixes the parent_id of items that already exist but are
// attached to the wrong container. The Emby migration flattened "directory
// grouping folder -> Series/Movie" hierarchies onto the library root, and
// incremental scans skip unchanged files, so without this pass those items would
// keep pointing at the library and a folder would stay an empty shell.
//
// Only items whose directory is covered by this scan run are considered, so a
// partial scan never rewrites rows outside its scope.
func (s *Service) reparentExistingItems(lib *model.Library, plan *folderPlan, seenItems map[string]bool) int {
	if plan == nil || len(plan.byDir) == 0 {
		return 0
	}
	var rows []model.Item
	if err := s.db.Read().
		Select("id, parent_id, type, dir_path").
		Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", lib.ID, []string{"Series", "Movie"}).
		Find(&rows).Error; err != nil {
		return 0
	}
	moved := 0
	for _, row := range rows {
		if row.DirPath == "" || !plan.inScannedScope(row.DirPath) {
			continue
		}
		want := plan.parentItemID(lib, row.DirPath)
		if want == "" || want == row.ParentID {
			continue
		}
		if err := s.db.Gorm.Model(&model.Item{}).
			Where("id = ?", row.ID).
			Update("parent_id", want).Error; err == nil {
			moved++
			seenItems[want] = true
		}
	}
	return moved
}

// CleanupInvalidFolders soft-deletes lingering non-root Folder items that should
// never have been materialized (scraper artefacts like "metadata", ignored
// directories, and "Season N" containers written by earlier versions before
// those filters existed). Running this once at startup cleans upgraded databases
// immediately without forcing users to run a full rescan on every library.
func (s *Service) CleanupInvalidFolders() int {
	var libs []model.Library
	if err := s.db.Read().Select("id, paths_json").Find(&libs).Error; err != nil {
		return 0
	}
	rootsByLib := make(map[string][]string, len(libs))
	rootSetByLib := make(map[string]map[string]bool, len(libs))
	for _, lib := range libs {
		var rawRoots []string
		_ = json.Unmarshal([]byte(lib.PathsJSON), &rawRoots)
		cleanRoots := make([]string, 0, len(rawRoots))
		rset := make(map[string]bool, len(rawRoots))
		for _, r := range rawRoots {
			r = strings.TrimSpace(r)
			if r == "" {
				continue
			}
			clean := filepath.Clean(r)
			cleanRoots = append(cleanRoots, clean)
			rset[clean] = true
		}
		rootsByLib[lib.ID] = cleanRoots
		rootSetByLib[lib.ID] = rset
	}

	var rows []model.Item
	if err := s.db.Read().
		Select("id, library_id, parent_id, name, dir_path").
		Where("type = ? AND soft_deleted_at IS NULL", "Folder").
		Find(&rows).Error; err != nil || len(rows) == 0 {
		return 0
	}

	var badIDs []string
	for _, row := range rows {
		cleanDir := ""
		if strings.TrimSpace(row.DirPath) != "" {
			cleanDir = filepath.Clean(row.DirPath)
		}
		// Never touch a library's own configured physical root folder.
		if cleanDir != "" && rootSetByLib[row.LibraryID][cleanDir] {
			continue
		}
		if IsIgnoredDirName(row.Name) ||
			HasIgnoredDirSegment(cleanDir, rootsByLib[row.LibraryID]) ||
			ParseSeasonDir(row.Name) >= 0 ||
			(cleanDir != "" && ParseSeasonDir(filepath.Base(cleanDir)) >= 0) {
			badIDs = append(badIDs, row.ID)
		}
	}
	if len(badIDs) == 0 {
		return 0
	}

	now := time.Now().UTC()
	removed := 0
	const batchSize = 500
	for i := 0; i < len(badIDs); i += batchSize {
		end := i + batchSize
		if end > len(badIDs) {
			end = len(badIDs)
		}
		res := s.db.Gorm.Model(&model.Item{}).
			Where("id IN ? AND soft_deleted_at IS NULL", badIDs[i:end]).
			Update("soft_deleted_at", now)
		if res.Error == nil {
			removed += int(res.RowsAffected)
		}
	}
	if removed > 0 {
		s.db.BumpLibraryRevision()
		slog.Info("cleaned up invalid folder items on startup", "removed", removed)
	}
	return removed
}
