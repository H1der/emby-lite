package scanner

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"emby-lite/internal/model"
	"emby-lite/internal/progress"
)

const (
	foldersCleanupMarkerKey     = "migration:folders_cleanup_v1"
	libraryRootFoldersMarkerKey = "migration:library_root_folders_v2"
)

func folderRootsFingerprint(libs []model.Library, rev string) string {
	cp := append([]model.Library(nil), libs...)
	sort.Slice(cp, func(i, j int) bool { return cp[i].ID < cp[j].ID })
	var sb strings.Builder
	sb.WriteString("v3|")
	sb.WriteString(rev)
	sb.WriteByte('|')
	for _, l := range cp {
		sb.WriteString(l.ID)
		sb.WriteByte('|')
		sb.WriteString(l.Kind)
		sb.WriteByte('|')
		sb.WriteString(l.PathsJSON)
		sb.WriteByte(';')
	}
	sum := sha256.Sum256([]byte(sb.String()))
	return "v3:" + hex.EncodeToString(sum[:8])
}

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
			if _, keep := plan.known[clean]; !keep {
				// Emby's CollapseSingleItemFolders: a directory with a single video and
				// no sub-directories is represented by that video itself. Configured
				// physical library roots are never collapsed.
				if childCount[clean] == 0 && videoCounts[clean] == 1 {
					continue
				}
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
		if !rootSet[dir] {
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
	if id, ok := plan.known[clean]; ok {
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
		Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", lib.ID, []string{"Folder", "Series", "Movie"}).
		Find(&rows).Error; err != nil {
		return 0
	}
	moved := 0
	for _, row := range rows {
		if row.DirPath == "" || !plan.inScannedScope(row.DirPath) {
			continue
		}
		clean := filepath.Clean(row.DirPath)
		var want string
		switch row.Type {
		case "Folder":
			if plan.roots[clean] {
				want = ""
			} else {
				want = plan.parentItemID(lib, filepath.Dir(clean))
			}
		case "Series":
			if plan.roots[clean] {
				want = plan.parentItemID(lib, clean)
			} else {
				want = plan.parentItemID(lib, filepath.Dir(clean))
			}
		default:
			want = plan.parentItemID(lib, clean)
		}
		if row.Type != "Folder" && want == "" {
			continue
		}
		if want == row.ID || want == row.ParentID {
			continue
		}
		if err := s.db.Gorm.Model(&model.Item{}).
			Where("id = ?", row.ID).
			Update("parent_id", want).Error; err == nil {
			moved++
			if want != "" {
				seenItems[want] = true
			}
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
	if err := s.db.Read().Select("id, paths_json").Order("id ASC").Find(&libs).Error; err != nil {
		return 0
	}
	fp := folderRootsFingerprint(libs, s.db.GetLibraryRevision())
	if s.db.GetSetting(foldersCleanupMarkerKey, "") == fp {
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
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return 0
	}
	if len(rows) == 0 {
		_ = s.db.SetSetting(foldersCleanupMarkerKey, fp, false)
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
		_ = s.db.SetSetting(foldersCleanupMarkerKey, fp, false)
		return 0
	}

	now := time.Now().UTC()
	removed := 0
	const batchSize = 500
	failed := false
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
		} else {
			failed = true
		}
	}
	if failed {
		if removed > 0 {
			s.db.BumpLibraryRevision()
		}
		return removed
	}
	if removed > 0 {
		s.db.BumpLibraryRevision()
		slog.Info("cleaned up invalid folder items on startup", "removed", removed)
	}
	_ = s.db.SetSetting(foldersCleanupMarkerKey, fp, false)
	return removed
}

func normFolderPathKey(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	s = strings.ReplaceAll(s, "\\", "/")
	for strings.Contains(s, "//") {
		s = strings.ReplaceAll(s, "//", "/")
	}
	if len(s) > 1 && !(len(s) == 3 && s[1] == ':' && s[2] == '/') {
		s = strings.TrimRight(s, "/")
	}
	return strings.ToLower(s)
}

func cleanStoredDirPath(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "/") && !strings.Contains(s, "\\") {
		for strings.Contains(s, "//") {
			s = strings.ReplaceAll(s, "//", "/")
		}
		if len(s) > 1 {
			s = strings.TrimRight(s, "/")
		}
		return s
	}
	return filepath.Clean(s)
}

func folderParentKey(normKey string) string {
	if normKey == "" || normKey == "/" {
		return ""
	}
	idx := strings.LastIndexByte(normKey, '/')
	if idx < 0 {
		return ""
	}
	if idx == 0 {
		return "/"
	}
	if idx == 2 && len(normKey) >= 3 && normKey[1] == ':' {
		return normKey[:3]
	}
	return normKey[:idx]
}

func folderBaseName(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.ReplaceAll(s, "\\", "/")
	s = strings.TrimRight(s, "/")
	if s == "" {
		return raw
	}
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

// EnsureLibraryRootFolders materializes a physical root Folder item (parent_id=”)
// for every configured path of every non-boxset library, and reparents existing
// top-level Folder/Series/Movie rows under their matching physical root folder.
//
// Running this on startup upgrades databases created or migrated by earlier
// versions immediately—without forcing a full rescan or re-migration—so clients
// opening a library's Folders tab start at the library's top-level directories
// just like Emby.
func (s *Service) EnsureLibraryRootFolders() (rootsEnsured int, reparented int) {
	var libs []model.Library
	if err := s.db.Read().Select("id, name, kind, paths_json").Order("id ASC").Find(&libs).Error; err != nil {
		return 0, 0
	}
	fp := folderRootsFingerprint(libs, s.db.GetLibraryRevision())
	if s.db.GetSetting(libraryRootFoldersMarkerKey, "") == fp {
		return 0, 0
	}
	failed := false
	for i := range libs {
		r, m, err := s.ensureLibraryRootFoldersOne(&libs[i])
		// Accumulate any already-committed roots/reparents before checking
		// the error, so a later library's failure doesn't swallow an
		// earlier library's successfully committed changes (the revision
		// bump/log below still needs to reflect them).
		rootsEnsured += r
		reparented += m
		if err != nil {
			slog.Warn("ensure library root folders failed", "library", libs[i].ID, "err", err)
			failed = true
			continue
		}
	}
	if rootsEnsured > 0 || reparented > 0 {
		if bumpErr := progress.BumpLibraryRevision(s.db); bumpErr != nil {
			slog.Warn("ensure library root folders revision bump failed", "err", bumpErr)
			failed = true
		} else {
			slog.Info("ensured library physical root folders", "roots_ensured", rootsEnsured, "items_reparented", reparented)
			fp = folderRootsFingerprint(libs, s.db.GetLibraryRevision())
		}
	}
	if failed {
		// Publish any already-committed library changes but leave the
		// completion marker unset so the next startup retries failed libraries.
		return rootsEnsured, reparented
	}
	_ = s.db.SetSetting(libraryRootFoldersMarkerKey, fp, false)
	return rootsEnsured, reparented
}

// EnsureLibraryRootFoldersFor runs physical root folder synchronization for a
// single library (e.g. immediately after creating or editing library paths).
func (s *Service) EnsureLibraryRootFoldersFor(libID string) (rootsEnsured int, reparented int) {
	if strings.TrimSpace(libID) == "" {
		return 0, 0
	}
	var lib model.Library
	if err := s.db.Read().Select("id, name, kind, paths_json").Where("id = ?", libID).First(&lib).Error; err != nil {
		return 0, 0
	}
	var err error
	rootsEnsured, reparented, err = s.ensureLibraryRootFoldersOne(&lib)
	if err != nil {
		slog.Warn("ensure library root folders failed", "library", lib.ID, "err", err)
		if rootsEnsured > 0 || reparented > 0 {
			if bumpErr := progress.BumpLibraryRevision(s.db); bumpErr != nil {
				slog.Warn("ensure library root folders revision bump failed", "library", lib.ID, "err", bumpErr)
			}
		}
		return rootsEnsured, reparented
	}
	if rootsEnsured > 0 || reparented > 0 {
		if bumpErr := progress.BumpLibraryRevision(s.db); bumpErr != nil {
			slog.Warn("ensure library root folders revision bump failed", "library", lib.ID, "err", bumpErr)
		}
	}
	return rootsEnsured, reparented
}

func (s *Service) ensureLibraryRootFoldersOne(lib *model.Library) (rootsEnsured int, reparented int, retErr error) {
	if lib == nil || lib.ID == "" || lib.Kind == "boxsets" {
		return 0, 0, nil
	}
	var rawPaths []string
	_ = json.Unmarshal([]byte(lib.PathsJSON), &rawPaths)
	type rootSpec struct {
		raw     string
		stored  string
		normKey string
		name    string
	}
	roots := make([]rootSpec, 0, len(rawPaths))
	seenNorm := make(map[string]bool, len(rawPaths))
	for _, rp := range rawPaths {
		stored := cleanStoredDirPath(rp)
		nk := normFolderPathKey(stored)
		if nk == "" || seenNorm[nk] {
			continue
		}
		seenNorm[nk] = true
		roots = append(roots, rootSpec{
			raw:     rp,
			stored:  stored,
			normKey: nk,
			name:    folderBaseName(stored),
		})
	}
	if len(roots) == 0 {
		return 0, 0, nil
	}

	var existingFolders []model.Item
	if err := s.db.Read().
		Select("id, parent_id, is_folder, dir_path, scan_key").
		Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Folder").
		Find(&existingFolders).Error; err != nil {
		return 0, 0, err
	}

	liveFolderByNorm := make(map[string]model.Item, len(existingFolders)+len(roots))
	liveFolderIDs := make(map[string]bool, len(existingFolders)+len(roots))
	for _, f := range existingFolders {
		liveFolderIDs[f.ID] = true
		if nk := normFolderPathKey(f.DirPath); nk != "" {
			if _, exists := liveFolderByNorm[nk]; !exists {
				liveFolderByNorm[nk] = f
			}
		}
	}

	rootIDByNorm := make(map[string]string, len(roots))
	rootIDSet := make(map[string]bool, len(roots))
	now := time.Now().UTC()

	for _, r := range roots {
		if existing, ok := liveFolderByNorm[r.normKey]; ok {
			if existing.ParentID != "" || !existing.IsFolder {
				if err := s.db.Gorm.Model(&model.Item{}).
					Where("id = ?", existing.ID).
					Updates(map[string]any{"parent_id": "", "is_folder": true}).Error; err == nil {
					existing.ParentID = ""
					existing.IsFolder = true
					liveFolderByNorm[r.normKey] = existing
					rootsEnsured++
				} else if retErr == nil {
					retErr = err
				}
			}
			rootIDByNorm[r.normKey] = existing.ID
			rootIDSet[existing.ID] = true
			continue
		}

		scanKey := FolderScanKey(lib.ID, r.stored)
		var byKey model.Item
		if err := s.db.Gorm.Where("scan_key = ?", scanKey).First(&byKey).Error; err == nil {
			byKey.LibraryID = lib.ID
			byKey.ParentID = ""
			byKey.Type = "Folder"
			byKey.IsFolder = true
			byKey.Name = r.name
			byKey.SortName = BuildSortName(r.name)
			byKey.PinyinInitials = PinyinInitials(r.name)
			byKey.DirPath = r.stored
			byKey.SoftDeletedAt = nil
			byKey.UpdatedAt = now
			if saveErr := s.db.Gorm.Save(&byKey).Error; saveErr == nil {
				liveFolderByNorm[r.normKey] = byKey
				liveFolderIDs[byKey.ID] = true
				rootIDByNorm[r.normKey] = byKey.ID
				rootIDSet[byKey.ID] = true
				rootsEnsured++
			} else if retErr == nil {
				retErr = saveErr
			}
			continue
		}

		id := FolderItemID(lib.ID, r.stored)
		item := model.Item{
			ID:             id,
			LibraryID:      lib.ID,
			ParentID:       "",
			Type:           "Folder",
			IsFolder:       true,
			Name:           r.name,
			SortName:       BuildSortName(r.name),
			PinyinInitials: PinyinInitials(r.name),
			DirPath:        r.stored,
			ScanKey:        scanKey,
			RandomKey:      StableID("rnd", scanKey)[:12],
			AddedAt:        now,
			CreatedAt:      now,
			UpdatedAt:      now,
		}
		if err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&item).Error; err != nil {
				return err
			}
			s.syncFTSTx(tx, &item)
			return nil
		}); err == nil {
			liveFolderByNorm[r.normKey] = item
			liveFolderIDs[item.ID] = true
			rootIDByNorm[r.normKey] = item.ID
			rootIDSet[item.ID] = true
			rootsEnsured++
		} else if retErr == nil {
			retErr = err
		}
	}

	if len(rootIDByNorm) == 0 {
		return rootsEnsured, 0, retErr
	}

	// Resolve the nearest live Folder ancestor for any Folder/Series/Movie item
	// that still hangs off the library itself, has an empty/dangling parent_id,
	// or sits inside a deeper sub-folder.
	findAncestorFolder := func(startKey string, excludeID string) string {
		for p := startKey; p != ""; {
			if f, ok := liveFolderByNorm[p]; ok && f.ID != excludeID {
				return f.ID
			}
			next := folderParentKey(p)
			if next == p {
				break
			}
			p = next
		}
		return ""
	}

	var rows []model.Item
	if err := s.db.Read().
		Select("id, parent_id, type, dir_path").
		Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", lib.ID, []string{"Folder", "Series", "Movie"}).
		Order("id ASC").
		Find(&rows).Error; err != nil {
		return rootsEnsured, 0, err
	}
	if len(rows) == 0 {
		return rootsEnsured, 0, retErr
	}

	byTarget := make(map[string][]string)
	for _, row := range rows {
		nk := normFolderPathKey(row.DirPath)
		if nk == "" {
			continue
		}
		var want string
		switch row.Type {
		case "Folder":
			if rootIDSet[row.ID] || rootIDByNorm[nk] != "" {
				continue
			}
			want = findAncestorFolder(folderParentKey(nk), row.ID)
			if want == "" && row.ParentID == "" {
				// Prevent stray non-root folders from keeping parent_id='' and being
				// mistaken for configured physical root folders.
				want = lib.ID
			}
		case "Series":
			if row.ParentID != "" && row.ParentID != lib.ID && liveFolderIDs[row.ParentID] && !rootIDSet[row.ParentID] {
				continue
			}
			if rid := rootIDByNorm[nk]; rid != "" {
				want = rid
			} else {
				want = findAncestorFolder(folderParentKey(nk), row.ID)
			}
		case "Movie":
			if row.ParentID != "" && row.ParentID != lib.ID && liveFolderIDs[row.ParentID] && !rootIDSet[row.ParentID] {
				continue
			}
			want = findAncestorFolder(nk, row.ID)
		}
		if want == "" || want == row.ID || want == row.ParentID {
			continue
		}
		byTarget[want] = append(byTarget[want], row.ID)
	}
	if len(byTarget) == 0 {
		return rootsEnsured, 0, retErr
	}

	const batchSize = 500
	committedReparented := 0
	txErr := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
		batchReparented := 0
		for targetID, ids := range byTarget {
			for i := 0; i < len(ids); i += batchSize {
				end := i + batchSize
				if end > len(ids) {
					end = len(ids)
				}
				res := tx.Model(&model.Item{}).
					Where("id IN ? AND soft_deleted_at IS NULL", ids[i:end]).
					Update("parent_id", targetID)
				if res.Error != nil {
					return res.Error
				}
				batchReparented += int(res.RowsAffected)
			}
		}
		// Only count rows as reparented once this transaction is known to
		// commit; a rollback must not leave rows touched by in-flight,
		// never-committed batches counted in the function's return value.
		committedReparented = batchReparented
		return nil
	})
	if txErr != nil && retErr == nil {
		retErr = txErr
	}
	reparented += committedReparented
	return rootsEnsured, reparented, retErr
}
