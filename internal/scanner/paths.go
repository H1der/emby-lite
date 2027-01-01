package scanner

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"emby-lite/internal/model"
	"emby-lite/internal/progress"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// scanScope describes a single normalized target inside a library root.
type scanScope struct {
	libRoot string // absolute cleaned library root
	target  string // absolute cleaned directory or deleted path
	shallow bool   // true when target == libRoot but only direct children of libRoot changed
}

// ScanPaths performs a targeted incremental scan for specific changed files or directories
// belonging to libraryID (modeled after Jellyfin's FileRefresher / LibraryMonitor partial refresh).
// If another scan for libraryID is currently active, it waits until that scan completes or ctx is cancelled.
func (s *Service) ScanPaths(ctx context.Context, libraryID string, rawPaths []string, report ProgressFunc) (*ScanStats, error) {
	if len(rawPaths) == 0 {
		return &ScanStats{LibraryID: libraryID, StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC()}, nil
	}
	if err := s.acquireLibraryLockWait(ctx, libraryID); err != nil {
		return nil, err
	}
	defer func() {
		s.mu.Lock()
		delete(s.running, libraryID)
		s.mu.Unlock()
	}()
	return s.scanPathsLocked(ctx, libraryID, rawPaths, report)
}

func (s *Service) acquireLibraryLockWait(ctx context.Context, libraryID string) error {
	for {
		s.mu.Lock()
		if !s.running[libraryID] {
			s.running[libraryID] = true
			s.mu.Unlock()
			return nil
		}
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(150 * time.Millisecond):
		}
	}
}

func (s *Service) scanPathsLocked(ctx context.Context, libraryID string, rawPaths []string, report ProgressFunc) (*ScanStats, error) {
	var lib model.Library
	if err := s.db.Read().Where("id = ?", libraryID).First(&lib).Error; err != nil {
		return nil, err
	}
	if lib.Kind == "boxsets" {
		return &ScanStats{LibraryID: libraryID, StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC()}, nil
	}

	var rawRoots []string
	_ = json.Unmarshal([]byte(lib.PathsJSON), &rawRoots)
	if len(rawRoots) == 0 {
		return nil, errors.New("library has no paths configured")
	}
	roots := make([]string, 0, len(rawRoots))
	for _, r := range rawRoots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if abs, err := filepath.Abs(r); err == nil {
			roots = append(roots, filepath.Clean(abs))
		}
	}
	if len(roots) == 0 {
		return nil, errors.New("library has no valid paths configured")
	}

	// Preload existing ScanFiles for this library once so we can accurately classify deleted paths
	// and restrict cleanupMissing strictly to the affected scopes.
	var allExistingScanFiles []model.ScanFile
	_ = s.db.Read().Where("library_id = ?", lib.ID).Find(&allExistingScanFiles).Error

	scopes, fullScan := resolveScanScopes(roots, rawPaths, allExistingScanFiles)
	if fullScan {
		return s.scanLibraryLocked(ctx, libraryID, report)
	}
	if len(scopes) == 0 {
		return &ScanStats{LibraryID: libraryID, StartedAt: time.Now().UTC(), FinishedAt: time.Now().UTC()}, nil
	}

	runID := strings.ReplaceAll(uuid.NewString(), "-", "")[:16]
	stats := &ScanStats{
		LibraryID: libraryID,
		RunID:     runID,
		StartedAt: time.Now().UTC(),
	}

	if report != nil {
		report(0, 0, fmt.Sprintf("【%s】开始局部增量刷新（%d 处路径变更）", lib.Name, len(scopes)))
	}

	workers := s.Concurrency()
	var candidates []scanCandidate
	allSnapshots := make(map[string]*dirSnapshot, 32)
	seenPaths := make(map[string]bool, 64)
	videoCounts := make(map[string]int, 32)
	scannedDirs := make([]string, 0, len(scopes))
	var scanErr error

	for _, sc := range scopes {
		if ctx.Err() != nil {
			scanErr = ctx.Err()
			break
		}
		fi, err := os.Stat(sc.target)
		if err != nil {
			// Path no longer exists on disk -> no candidates to add, cleanupMissing will remove stale DB rows under this scope.
			continue
		}
		if !fi.IsDir() {
			continue
		}
		scannedDirs = append(scannedDirs, sc.target)
		if sc.shallow {
			cands, snap := scanSingleDirShallow(sc.libRoot, sc.target)
			if snap != nil {
				allSnapshots[sc.target] = snap
			}
			for _, c := range cands {
				videoCounts[c.dir]++
				if !seenPaths[c.path] {
					seenPaths[c.path] = true
					candidates = append(candidates, c)
				}
			}
			continue
		}

		cands, snaps, walkErr := walkSubtreeConcurrent(ctx, sc.libRoot, sc.target, workers)
		if walkErr != nil && scanErr == nil {
			scanErr = walkErr
		}
		for k, v := range snaps {
			allSnapshots[k] = v
		}
		for _, c := range cands {
			videoCounts[c.dir]++
			if !seenPaths[c.path] {
				seenPaths[c.path] = true
				candidates = append(candidates, c)
			}
		}
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].path < candidates[j].path
	})

	// Filter existing ScanFiles strictly to those within the affected scopes.
	var scopedExisting []model.ScanFile
	scanFileByPath := make(map[string]model.ScanFile, len(candidates))
	movedCandidates := make(map[string]model.ScanFile)
	for _, sf := range allExistingScanFiles {
		if !scanFileInScopes(sf, scopes) {
			continue
		}
		scopedExisting = append(scopedExisting, sf)
		scanFileByPath[sf.Path] = sf
		if !seenPaths[sf.Path] && sf.Fingerprint != "" && sf.ItemID != "" {
			movedCandidates[sf.Fingerprint] = sf
		}
	}

	// Build ancestor map for scoped items so unchanged sibling episodes keep their season/series alive.
	type ancestorRow struct {
		ID       string
		ParentID string
		SeriesID string
		SeasonID string
	}
	ancestorsByID := make(map[string]ancestorRow, len(scopedExisting))
	var ancRows []ancestorRow
	_ = s.db.Read().Table("items").
		Select("id, parent_id, series_id, season_id").
		Where("library_id = ? AND soft_deleted_at IS NULL", lib.ID).
		Scan(&ancRows).Error
	for _, ar := range ancRows {
		ancestorsByID[ar.ID] = ar
	}

	markAncestorsMem := func(itemID string, seen map[string]bool) {
		if ar, ok := ancestorsByID[itemID]; ok {
			if ar.ParentID != "" {
				seen[ar.ParentID] = true
			}
			if ar.SeriesID != "" {
				seen[ar.SeriesID] = true
			}
			if ar.SeasonID != "" {
				seen[ar.SeasonID] = true
			}
		}
	}

	stats.FilesFound = len(candidates)
	seenItems := make(map[string]bool, len(candidates))

	type moveJob struct {
		cand    scanCandidate
		oldSF   model.ScanFile
		depHash string
	}
	var toMove []moveJob
	var toIngest []scanCandidate

	for _, cand := range candidates {
		if ctx.Err() != nil {
			scanErr = ctx.Err()
			break
		}
		depHash := ""
		if snap := allSnapshots[cand.dir]; snap != nil {
			depHash = snap.depHash
		}
		if existingScan, ok := scanFileByPath[cand.path]; ok {
			if existingScan.Size == cand.size &&
				existingScan.Mtime == cand.mtime &&
				existingScan.DepHash == depHash &&
				existingScan.ItemID != "" {
				seenItems[existingScan.ItemID] = true
				markAncestorsMem(existingScan.ItemID, seenItems)
				stats.ItemsSkipped++
				continue
			}
		} else {
			fp := Fingerprint(cand.path, cand.size)
			if oldSF, ok := movedCandidates[fp]; ok {
				delete(movedCandidates, fp)
				toMove = append(toMove, moveJob{cand: cand, oldSF: oldSF, depHash: depHash})
				continue
			}
		}
		toIngest = append(toIngest, cand)
	}

	var addedItemIDs []string
	var changedItemIDs []string
	var removedSnaps []RemovedItemSnapshot

	// Relocate moved items within the affected scopes.
	if len(toMove) > 0 && ctx.Err() == nil {
		for _, mj := range toMove {
			relocated := false
			_ = s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				ok, err := s.relocateMovedItemTx(tx, &lib, &mj.oldSF, mj.cand, allSnapshots[mj.cand.dir], mj.depHash, runID)
				if err != nil {
					return err
				}
				relocated = ok
				return nil
			})
			if relocated {
				seenItems[mj.oldSF.ItemID] = true
				markAncestorsMem(mj.oldSF.ItemID, seenItems)
				stats.ItemsMoved++
				changedItemIDs = append(changedItemIDs, mj.oldSF.ItemID)
			} else {
				toIngest = append(toIngest, mj.cand)
			}
		}
	}
	// plan holds the directory entries (Emby Folder items) materialized for this run.
	// It is built for the walked scopes even when no media file changed, so that
	// directory-only changes (a folder added or emptied) are still reflected.
	var plan *folderPlan
	folderChanged := false
	if ctx.Err() == nil {
		metaOpts := lib.EffectiveMetadataOptions()
		readImages := metaOpts.HasImageFetcher(model.FetcherLocalImages)
		skipDirs := tvContainerDirs(&lib, candidates)
		plan = buildFolderPlanScoped(lib.ID, roots, scannedDirs, allSnapshots, skipDirs, videoCounts, s.loadExistingFolders(lib.ID))
		newFolders := 0
		for _, node := range plan.nodes {
			if _, ok := plan.known[node.dir]; !ok {
				newFolders++
			}
		}
		if len(plan.nodes) > 0 {
			folderErr := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				return s.ensureFoldersTx(tx, &lib, plan, readImages, time.Now().UTC())
			})
			if folderErr != nil {
				slog.Warn("failed to write folder items during partial scan", "library", lib.Name, "err", folderErr)
			} else {
				for _, node := range plan.nodes {
					if id, ok := plan.byDir[node.dir]; ok {
						seenItems[id] = true
					}
				}
			}
		}
		if plan != nil {
			if moved := s.reparentExistingItems(&lib, plan, seenItems); moved > 0 {
				slog.Info("reparented items into folder entries during partial scan", "library", lib.Name, "items", moved)
				folderChanged = true
			}
		}
		if newFolders > 0 {
			folderChanged = true
		}
	}

	// Prepare and ingest changed/new items.
	if len(toIngest) > 0 && ctx.Err() == nil {
		prepared := make([]*preparedIngest, len(toIngest))
		seriesDirs := make(map[string]bool)
		seriesMinMtime := make(map[string]int64)
		type seasonKey struct {
			seriesDir string
			seasonDir string
			seasonNum int
		}
		seasonKeys := make(map[seasonKey]bool)
		seasonMinMtime := make(map[seasonKey]int64)
		var metaMu sync.Mutex

		var prepDone atomic.Int64
		jobCh := make(chan int, len(toIngest))
		for i := range toIngest {
			jobCh <- i
		}
		close(jobCh)

		prepWorkers := workers
		if prepWorkers > len(toIngest) {
			prepWorkers = len(toIngest)
		}
		var prepWG sync.WaitGroup
		for w := 0; w < prepWorkers; w++ {
			prepWG.Add(1)
			go func() {
				defer prepWG.Done()
				for idx := range jobCh {
					if ctx.Err() != nil {
						return
					}
					cand := toIngest[idx]
					snap := allSnapshots[cand.dir]
					p := s.prepareCandidate(ctx, &lib, cand, snap)
					prepared[idx] = p
					if p.isTV {
						sk := seasonKey{seriesDir: p.seriesDir, seasonDir: p.seasonDir, seasonNum: p.seasonNum}
						metaMu.Lock()
						seriesDirs[p.seriesDir] = true
						seasonKeys[sk] = true
						if cand.mtime > 0 {
							if cur, ok := seriesMinMtime[p.seriesDir]; !ok || cand.mtime < cur {
								seriesMinMtime[p.seriesDir] = cand.mtime
							}
							if cur, ok := seasonMinMtime[sk]; !ok || cand.mtime < cur {
								seasonMinMtime[sk] = cand.mtime
							}
						}
						metaMu.Unlock()
					}
					done := int(prepDone.Add(1))
					if report != nil && (done == 1 || done%10 == 0 || done == len(toIngest)) {
						overall := stats.ItemsSkipped + stats.ItemsMoved + done/2
						report(overall, len(candidates), fmt.Sprintf("【%s】局部解析 (%d/%d)", lib.Name, done, len(toIngest)))
					}
				}
			}()
		}
		prepWG.Wait()

		metaOpts := lib.EffectiveMetadataOptions()
		readNFO := metaOpts.HasMetadataFetcher(model.FetcherLocalNFO)
		readImages := metaOpts.HasImageFetcher(model.FetcherLocalImages)
		sortedSeriesDirs := make([]string, 0, len(seriesDirs))
		for sdir := range seriesDirs {
			sortedSeriesDirs = append(sortedSeriesDirs, sdir)
		}
		sort.Strings(sortedSeriesDirs)
		preparedSeriesMap := make(map[string]*preparedSeries, len(sortedSeriesDirs))
		for _, sdir := range sortedSeriesDirs {
			snap := allSnapshots[sdir]
			if snap == nil {
				snap = snapshotSingleDir(sdir)
				allSnapshots[sdir] = snap
			}
			ps := prepareSeriesData(sdir, snap, readNFO, readImages)
			ps.addedAt = earliestMtimeTime(seriesMinMtime[sdir], sdir)
			preparedSeriesMap[sdir] = ps
		}
		sortedSeasonKeys := make([]seasonKey, 0, len(seasonKeys))
		for sk := range seasonKeys {
			sortedSeasonKeys = append(sortedSeasonKeys, sk)
		}
		sort.Slice(sortedSeasonKeys, func(i, j int) bool {
			if sortedSeasonKeys[i].seriesDir != sortedSeasonKeys[j].seriesDir {
				return sortedSeasonKeys[i].seriesDir < sortedSeasonKeys[j].seriesDir
			}
			if sortedSeasonKeys[i].seasonNum != sortedSeasonKeys[j].seasonNum {
				return sortedSeasonKeys[i].seasonNum < sortedSeasonKeys[j].seasonNum
			}
			return sortedSeasonKeys[i].seasonDir < sortedSeasonKeys[j].seasonDir
		})
		preparedSeasonMap := make(map[seasonKey]*preparedSeason, len(sortedSeasonKeys))
		for _, sk := range sortedSeasonKeys {
			seasonSnap := allSnapshots[sk.seasonDir]
			seriesSnap := allSnapshots[sk.seriesDir]
			pSeas := prepareSeasonData(sk.seriesDir, sk.seasonDir, sk.seasonNum, seasonSnap, seriesSnap, readNFO, readImages)
			pSeas.addedAt = earliestMtimeTime(seasonMinMtime[sk], sk.seasonDir)
			preparedSeasonMap[sk] = pSeas
		}

		ensuredSeries := make(map[string]*model.Item, len(sortedSeriesDirs))
		ensuredSeasons := make(map[seasonKey]*model.Item, len(sortedSeasonKeys))
		personCache := make(map[string]string, 64)

		for _, sdir := range sortedSeriesDirs {
			ps := preparedSeriesMap[sdir]
			itemPeople := cloneStringMap(personCache)
			var seriesItem *model.Item
			err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				var txErr error
				seriesItem, txErr = s.ensureSeriesTx(tx, &lib, ps, itemPeople, plan)
				return txErr
			})
			if err != nil {
				slog.Warn("failed to ensure series during partial scan", "dir", sdir, "err", err)
				continue
			}
			if seriesItem != nil {
				ensuredSeries[sdir] = seriesItem
				seenItems[seriesItem.ID] = true
				personCache = itemPeople
			}
		}
		for _, sk := range sortedSeasonKeys {
			pSeas := preparedSeasonMap[sk]
			seriesItem := ensuredSeries[sk.seriesDir]
			if seriesItem == nil {
				continue
			}
			var seasonItem *model.Item
			err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				var txErr error
				seasonItem, txErr = s.ensureSeasonTx(tx, &lib, seriesItem, pSeas)
				return txErr
			})
			if err != nil {
				slog.Warn("failed to ensure season during partial scan", "dir", sk.seasonDir, "season", sk.seasonNum, "err", err)
				continue
			}
			if seasonItem != nil {
				ensuredSeasons[sk] = seasonItem
				seenItems[seasonItem.ID] = true
			}
		}

		for _, p := range prepared {
			if p == nil {
				continue
			}
			if ctx.Err() != nil {
				scanErr = ctx.Err()
				break
			}
			itemPeople := cloneStringMap(personCache)
			var itemID string
			var added bool
			err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				var txErr error
				if p.isTV {
					seriesItem := ensuredSeries[p.seriesDir]
					seasonItem := ensuredSeasons[seasonKey{seriesDir: p.seriesDir, seasonDir: p.seasonDir, seasonNum: p.seasonNum}]
					if seriesItem == nil || seasonItem == nil {
						return nil
					}
					itemID, added, txErr = s.writeEpisodeTx(tx, &lib, seriesItem, seasonItem, p, runID)
				} else {
					itemID, added, txErr = s.writeMovieTx(tx, &lib, p, runID, itemPeople, plan)
				}
				return txErr
			})
			if err != nil {
				slog.Warn("failed to ingest media file during partial scan", "path", p.cand.path, "err", err)
				continue
			}
			if itemID == "" {
				continue
			}
			changedItemIDs = append(changedItemIDs, itemID)
			if added {
				stats.ItemsAdded++
				addedItemIDs = append(addedItemIDs, itemID)
			} else {
				stats.ItemsUpdated++
			}
			seenItems[itemID] = true
			personCache = itemPeople
		}
	}

	// Clean up files that vanished strictly inside the scanned scopes.
	if scanErr == nil {
		removed, snaps := s.cleanupMissing(&lib, scopedExisting, seenPaths, seenItems)
		stats.ItemsRemoved = removed
		removedSnaps = snaps
		if plan != nil {
			stats.ItemsRemoved += s.cleanupStaleFolders(&lib, plan, seenItems)
		}
		if removed > 0 {
			s.cleanupEmptyTVContainers(&lib)
		}
	}

	// Also refresh Series metadata if tvshow.nfo / poster inside a series directory changed while episodes stayed untouched.
	if scanErr == nil && (lib.Kind == "tvshows" || lib.Kind == "mixed") {
		stats.ItemsUpdated += s.refreshTouchedSeriesMetadata(&lib, scopes, allSnapshots)
	}

	mergedTotal := 0
	if scanErr == nil && (lib.AutoMergeVersions || lib.AutoGroupSeries) && (stats.ItemsAdded > 0 || stats.ItemsUpdated > 0 || stats.ItemsMoved > 0 || stats.ItemsRemoved > 0 || folderChanged) {
		if cStats, cErr := s.consolidateLibrary(lib.ID); cErr != nil {
			slog.Warn("partial scan consolidation warning", "library", lib.Name, "err", cErr)
		} else if cStats != nil {
			stats.SeriesMerged = cStats.SeriesMerged
			stats.SeasonsMerged = cStats.SeasonsMerged
			stats.MoviesMerged = cStats.MoviesMerged
			stats.EpisodesMerged = cStats.EpisodesMerged
			mergedTotal = cStats.TotalMerged()
		}
	}

	var totalCount int64
	countErr := s.db.Read().Model(&model.Item{}).
		Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", lib.ID, []string{"Movie", "Series"}).
		Count(&totalCount).Error
	if countErr != nil && scanErr == nil {
		scanErr = countErr
	}
	countChanged := countErr == nil && totalCount != int64(lib.ItemCount)
	changed := stats.ItemsAdded > 0 || stats.ItemsUpdated > 0 || stats.ItemsMoved > 0 || stats.ItemsRemoved > 0 || mergedTotal > 0 || countChanged || folderChanged
	now := time.Now().UTC()
	stats.FinishedAt = now
	stats.DurationMs = now.Sub(stats.StartedAt).Milliseconds()
	if changed && countErr == nil {
		if err := s.db.Gorm.Model(&lib).Updates(map[string]any{
			"item_count": totalCount,
		}).Error; err != nil && scanErr == nil {
			scanErr = err
		}
	}

	if stats.ItemsAdded > 0 || stats.ItemsUpdated > 0 || stats.ItemsMoved > 0 || stats.ItemsRemoved > 0 || mergedTotal > 0 || countChanged || folderChanged {
		invErr := error(nil)
		invoked := false
		if len(changedItemIDs) > 0 {
			invoked = true
			invErr = progress.InvalidateForItemIDs(s.db, changedItemIDs...)
		}
		if invErr == nil && len(removedSnaps) > 0 {
			invoked = true
			removedItems := make([]model.Item, 0, len(removedSnaps))
			for _, r := range removedSnaps {
				removedItems = append(removedItems, r.Item)
			}
			invErr = progress.InvalidateForItems(s.db, removedItems)
		}
		if invErr != nil {
			slog.Warn("partial scan progress invalidation failed", "library", lib.Name, "err", invErr)
			if scanErr == nil {
				scanErr = invErr
			}
		} else if !invoked {
			// No item-level invalidation ran (pure folder/count change): the
			// invalidation path above didn't run, so it never published a new
			// library revision either. Bump it here instead.
			if bumpErr := progress.BumpLibraryRevision(s.db); bumpErr != nil {
				slog.Warn("partial scan library revision bump failed", "library", lib.Name, "err", bumpErr)
				if scanErr == nil {
					scanErr = bumpErr
				}
			}
		}
		// When invoked is true and invErr == nil, InvalidateForItemIDs/
		// InvalidateForItems already published the new library revision in the
		// same transaction as the dirty-marking (see progress.InvalidateSeries),
		// closing the window between invalidation and the revision bump.
	}

	if report != nil {
		msg := fmt.Sprintf("【%s】局部刷新完成（耗时 %s）：新增 %d，移动 %d，更新 %d，跳过 %d，移除 %d",
			lib.Name, FormatDuration(time.Duration(stats.DurationMs)*time.Millisecond),
			stats.ItemsAdded, stats.ItemsMoved, stats.ItemsUpdated, stats.ItemsSkipped, stats.ItemsRemoved)
		if mergedTotal > 0 {
			msg += fmt.Sprintf("，自动合并 %d", mergedTotal)
		}
		report(len(candidates), len(candidates), msg)
	}

	if scanErr == nil {
		// Targeted partial scans (realtime monitor or external /Library/Media/Updated)
		// represent incremental media arrivals and must emit library.new even if a full
		// initial scan has not yet stamped last_scanned_at (e.g. migrated libraries or
		// realtime drops). Full-root scans delegate to scanLibraryLocked above.
		s.emitLibraryChange(lib.ID, addedItemIDs, removedSnaps)
	}

	slog.Info("partial library scan finished",
		"library", lib.Name,
		"scopes", len(scopes),
		"added", stats.ItemsAdded,
		"moved", stats.ItemsMoved,
		"updated", stats.ItemsUpdated,
		"skipped", stats.ItemsSkipped,
		"removed", stats.ItemsRemoved,
		"ms", stats.DurationMs,
	)
	return stats, scanErr
}

// refreshTouchedSeriesMetadata refreshes existing Series items whose directory was directly targeted
// (e.g. tvshow.nfo or poster.jpg edited) even if no episode file changed.
func (s *Service) refreshTouchedSeriesMetadata(lib *model.Library, scopes []scanScope, snaps map[string]*dirSnapshot) int {
	updated := 0
	var seriesList []model.Item
	if err := s.db.Read().Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Series").Find(&seriesList).Error; err != nil {
		return 0
	}
	personCache := make(map[string]string, 32)
	for _, ser := range seriesList {
		if ser.DirPath == "" {
			continue
		}
		matched := false
		for _, sc := range scopes {
			if sc.shallow {
				continue
			}
			if samePath(sc.target, ser.DirPath) {
				matched = true
				break
			}
		}
		if !matched {
			continue
		}
		snap := snaps[ser.DirPath]
		if snap == nil {
			snap = snapshotSingleDir(ser.DirPath)
		}
		if !snap.hasSeriesSidecars() {
			continue
		}
		metaOpts := lib.EffectiveMetadataOptions()
		ps := prepareSeriesData(ser.DirPath, snap, metaOpts.HasMetadataFetcher(model.FetcherLocalNFO), metaOpts.HasImageFetcher(model.FetcherLocalImages))
		err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
			_, txErr := s.ensureSeriesTx(tx, lib, ps, personCache, nil)
			return txErr
		})
		if err == nil {
			updated++
		}
	}
	return updated
}

func (snap *dirSnapshot) hasSeriesSidecars() bool {
	if snap == nil {
		return false
	}
	if _, ok := snap.nfosByLower["tvshow.nfo"]; ok {
		return true
	}
	return len(snap.imagesByLower) > 0
}

// cleanupEmptyTVContainers soft-deletes Seasons without active Episodes and Series without active Episodes/Seasons.
func (s *Service) cleanupEmptyTVContainers(lib *model.Library) {
	now := time.Now().UTC()
	var invalidatedIDs []string
	_ = s.db.Gorm.Transaction(func(tx *gorm.DB) error {
		var seasons []model.Item
		if err := tx.Select("id").Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Season").Find(&seasons).Error; err == nil {
			for _, se := range seasons {
				var epCnt int64
				tx.Model(&model.Item{}).Where("season_id = ? AND type = ? AND soft_deleted_at IS NULL", se.ID, "Episode").Count(&epCnt)
				if epCnt == 0 {
					_ = tx.Model(&model.Item{}).Where("id = ?", se.ID).Update("soft_deleted_at", now).Error
					invalidatedIDs = append(invalidatedIDs, se.ID)
				}
			}
		}
		var seriesList []model.Item
		if err := tx.Select("id").Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", lib.ID, "Series").Find(&seriesList).Error; err == nil {
			for _, ser := range seriesList {
				var epCnt int64
				tx.Model(&model.Item{}).Where("series_id = ? AND type = ? AND soft_deleted_at IS NULL", ser.ID, "Episode").Count(&epCnt)
				if epCnt == 0 {
					_ = tx.Model(&model.Item{}).Where("id = ?", ser.ID).Update("soft_deleted_at", now).Error
					invalidatedIDs = append(invalidatedIDs, ser.ID)
				}
			}
		}
		return nil
	})
	if len(invalidatedIDs) > 0 {
		_ = progress.InvalidateForItemIDs(s.db, invalidatedIDs...)
	}
}

func scanSingleDirShallow(libRoot, dir string) ([]scanCandidate, *dirSnapshot) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(e.Name(), ".ignore") {
			return nil, nil
		}
	}
	snap := &dirSnapshot{
		dir:           dir,
		imagesByLower: make(map[string]fileMeta),
		nfosByLower:   make(map[string]string),
	}
	var depLines []string
	var cands []scanCandidate
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			if strings.EqualFold(name, ".actors") {
				if aEntries, aErr := os.ReadDir(filepath.Join(dir, ".actors")); aErr == nil {
					snap.actorsByLower = make(map[string]string, len(aEntries))
					for _, ae := range aEntries {
						if !ae.IsDir() && IsImageFile(ae.Name()) {
							snap.actorsByLower[strings.ToLower(ae.Name())] = filepath.Join(dir, ".actors", ae.Name())
						}
					}
				}
			}
			continue
		}
		fullPath := filepath.Join(dir, name)
		ext := strings.ToLower(filepath.Ext(name))
		isVid := videoExts[ext]
		isNFO := ext == ".nfo"
		isImg := imageExts[ext]
		_, isSub := subtitleExts[ext]
		if !isVid && !isNFO && !isImg && !isSub {
			continue
		}
		fi, statErr := e.Info()
		if statErr != nil {
			continue
		}
		sz := fi.Size()
		mt := fi.ModTime().Unix()
		if isVid {
			cands = append(cands, scanCandidate{
				root:  libRoot,
				path:  fullPath,
				dir:   dir,
				name:  name,
				size:  sz,
				mtime: mt,
			})
			continue
		}
		lower := strings.ToLower(name)
		if isNFO {
			snap.nfosByLower[lower] = fullPath
		} else if isImg {
			snap.imagesByLower[lower] = fileMeta{name: name, path: fullPath, size: sz, mtime: mt}
		} else if isSub {
			snap.subtitles = append(snap.subtitles, fileMeta{name: name, path: fullPath, size: sz, mtime: mt})
		}
		depLines = append(depLines, fmt.Sprintf("%s|%d|%d\n", name, sz, mt))
	}
	if len(depLines) > 0 {
		sort.Strings(depLines)
		h := sha256.New()
		for _, line := range depLines {
			_, _ = h.Write([]byte(line))
		}
		snap.depHash = hex.EncodeToString(h.Sum(nil))[:16]
	}
	return cands, snap
}

func resolveScanScopes(roots []string, rawPaths []string, existing []model.ScanFile) ([]scanScope, bool) {
	var scopes []scanScope
	for _, rp := range rawPaths {
		rp = strings.TrimSpace(rp)
		if rp == "" {
			continue
		}
		abs, err := filepath.Abs(rp)
		if err != nil {
			continue
		}
		abs = filepath.Clean(abs)
		libRoot := findOwningRoot(roots, abs)
		if libRoot == "" {
			continue
		}

		// Direct change to library root itself: if a directory was created/removed at root or root itself was reported.
		if samePath(abs, libRoot) {
			return nil, true
		}

		fi, statErr := os.Stat(abs)
		if statErr == nil {
			if fi.IsDir() {
				scopes = append(scopes, scanScope{libRoot: libRoot, target: abs, shallow: false})
			} else {
				parent := filepath.Dir(abs)
				if samePath(parent, libRoot) {
					scopes = append(scopes, scanScope{libRoot: libRoot, target: libRoot, shallow: true})
				} else {
					scopes = append(scopes, scanScope{libRoot: libRoot, target: parent, shallow: false})
				}
			}
			continue
		}

		// Path does not exist anymore (deleted file or deleted directory).
		// Check whether existing ScanFiles sit inside abs as a directory subtree.
		hasSubtreeFiles := false
		for _, sf := range existing {
			if isSubPathFold(abs, sf.Path) && !samePath(abs, sf.Path) {
				hasSubtreeFiles = true
				break
			}
		}
		if hasSubtreeFiles {
			scopes = append(scopes, scanScope{libRoot: libRoot, target: abs, shallow: false})
			continue
		}
		parent := filepath.Dir(abs)
		if samePath(parent, libRoot) {
			// Either a root-level media file or an empty/single-dir under root was deleted.
			scopes = append(scopes, scanScope{libRoot: libRoot, target: abs, shallow: false})
			scopes = append(scopes, scanScope{libRoot: libRoot, target: libRoot, shallow: true})
		} else if isSubPathFold(libRoot, parent) {
			scopes = append(scopes, scanScope{libRoot: libRoot, target: parent, shallow: false})
		} else {
			scopes = append(scopes, scanScope{libRoot: libRoot, target: abs, shallow: false})
		}
	}

	// Deduplicate and collapse nested scopes.
	sort.Slice(scopes, func(i, j int) bool {
		if len(scopes[i].target) != len(scopes[j].target) {
			return len(scopes[i].target) < len(scopes[j].target)
		}
		return scopes[i].target < scopes[j].target
	})
	var deduped []scanScope
	for _, sc := range scopes {
		covered := false
		for _, kept := range deduped {
			if kept.shallow {
				if sc.shallow && samePath(kept.target, sc.target) {
					covered = true
					break
				}
				continue
			}
			if samePath(kept.target, sc.target) || (!sc.shallow && isSubPathFold(kept.target, sc.target)) {
				covered = true
				break
			}
		}
		if !covered {
			deduped = append(deduped, sc)
		}
	}
	return deduped, false
}

func scanFileInScopes(sf model.ScanFile, scopes []scanScope) bool {
	for _, sc := range scopes {
		if sc.shallow {
			if samePath(sf.DirPath, sc.target) {
				return true
			}
			continue
		}
		if samePath(sf.Path, sc.target) || isSubPathFold(sc.target, sf.Path) {
			return true
		}
	}
	return false
}

func findOwningRoot(roots []string, absPath string) string {
	best := ""
	for _, r := range roots {
		if samePath(r, absPath) || isSubPathFold(r, absPath) {
			if len(r) > len(best) {
				best = r
			}
		}
	}
	return best
}

// IsSubPath reports whether target is equal to or inside root (case-insensitive on Windows).
func IsSubPath(root, target string) bool {
	return isSubPathFold(root, target)
}

func samePath(a, b string) bool {
	ca := filepath.Clean(a)
	cb := filepath.Clean(b)
	if runtime.GOOS == "windows" {
		return strings.EqualFold(ca, cb)
	}
	return ca == cb
}

func isSubPathFold(root, target string) bool {
	cr := filepath.Clean(root)
	ct := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		lr := strings.ToLower(cr)
		lt := strings.ToLower(ct)
		if lr == lt {
			return true
		}
		rel, err := filepath.Rel(lr, lt)
		if err != nil {
			return false
		}
		return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	return isSubPath(cr, ct)
}
