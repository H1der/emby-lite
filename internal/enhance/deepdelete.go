package enhance

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"emby-lite/internal/featuregate"
	"emby-lite/internal/model"
	"emby-lite/internal/progress"
)

var ErrDeepDeleteDisabled = errors.New("deep delete is disabled in enhancement config")

// DeepDeleteReport summarizes the physical files/directories and DB items deleted or rejected.
type DeepDeleteReport struct {
	ItemID           string   `json:"item_id"`
	ItemName         string   `json:"item_name"`
	ItemType         string   `json:"item_type"`
	Deep             bool     `json:"deep"`
	SoftDeletedItems int      `json:"soft_deleted_items"`
	DeletedFiles     []string `json:"deleted_files"`
	DeletedDirs      []string `json:"deleted_dirs"`
	RejectedPaths    []string `json:"rejected_paths"`
	Errors           []string `json:"errors"`
}

// DeepDeleteItem removes an item (and descendants for Series/Season/Folder) from the database.
// When deep=true and EnableDeepDelete is enabled, it also removes physical media files,
// same-stem sidecars (.nfo, images, subtitles, -mediainfo.json), local .strm targets, and
// symlinks strictly within (libraryRoots ∪ DeepDeleteAllowedPaths), pruning empty parent dirs
// without ever deleting any root directory.
func (s *Service) DeepDeleteItem(ctx context.Context, itemID string, deep bool) (*DeepDeleteReport, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("enhance service unavailable")
	}
	if deep && !s.Enabled() {
		return nil, featuregate.ErrDisabled
	}
	cfg := s.EffectiveConfig()
	if deep && !cfg.EnableDeepDelete {
		return nil, ErrDeepDeleteDisabled
	}

	var target model.Item
	if err := s.db.Gorm.WithContext(ctx).
		Where("id = ? AND soft_deleted_at IS NULL", itemID).
		First(&target).Error; err != nil {
		return nil, err
	}

	report := &DeepDeleteReport{
		ItemID:        target.ID,
		ItemName:      target.Name,
		ItemType:      target.Type,
		Deep:          deep,
		DeletedFiles:  []string{},
		DeletedDirs:   []string{},
		RejectedPaths: []string{},
		Errors:        []string{},
	}

	items, err := s.collectTargetItems(ctx, &target)
	if err != nil {
		return nil, err
	}
	itemIDs := make([]string, 0, len(items))
	libSet := make(map[string]bool)
	for _, it := range items {
		itemIDs = append(itemIDs, it.ID)
		if it.LibraryID != "" {
			libSet[it.LibraryID] = true
		}
	}

	if deep {
		allowedRoots := s.resolveAllowedRoots(ctx, cfg.DeepDeleteAllowedPaths)
		candidates := s.collectPhysicalPaths(ctx, itemIDs)
		dirSet := make(map[string]bool)

		for _, cand := range candidates {
			if ctx.Err() != nil {
				return report, ctx.Err()
			}
			// Check symlink first so a symlink pointing outside whitelist cannot escape.
			info, lstatErr := os.Lstat(cand)
			if lstatErr != nil {
				if os.IsNotExist(lstatErr) {
					continue
				}
				report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", cand, lstatErr))
				continue
			}

			if info.Mode()&os.ModeSymlink != 0 {
				// First validate symlink path itself is inside allowed roots.
				if !isPathInsideRoots(cand, allowedRoots, false) {
					report.RejectedPaths = append(report.RejectedPaths, cand)
					continue
				}
				// Inspect resolved target. Only delete target if it is ALSO inside allowed roots.
				if resolved, rErr := filepath.EvalSymlinks(cand); rErr == nil {
					if isPathInsideRoots(resolved, allowedRoots, true) {
						if rmErr := os.Remove(resolved); rmErr != nil && !os.IsNotExist(rmErr) {
							report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", resolved, rmErr))
						} else if rmErr == nil {
							report.DeletedFiles = append(report.DeletedFiles, resolved)
							dirSet[filepath.Dir(resolved)] = true
						}
					} else {
						report.RejectedPaths = append(report.RejectedPaths, resolved)
					}
				}
				// Remove the symlink itself (which is inside allowed roots).
				if rmErr := os.Remove(cand); rmErr != nil && !os.IsNotExist(rmErr) {
					report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", cand, rmErr))
				} else if rmErr == nil {
					report.DeletedFiles = append(report.DeletedFiles, cand)
					dirSet[filepath.Dir(cand)] = true
				}
				continue
			}

			if info.IsDir() {
				continue
			}

			if !isPathInsideRoots(cand, allowedRoots, true) {
				report.RejectedPaths = append(report.RejectedPaths, cand)
				continue
			}
			if rmErr := os.Remove(cand); rmErr != nil && !os.IsNotExist(rmErr) {
				report.Errors = append(report.Errors, fmt.Sprintf("%s: %v", cand, rmErr))
			} else if rmErr == nil {
				report.DeletedFiles = append(report.DeletedFiles, cand)
				dirSet[filepath.Dir(cand)] = true
			}
		}

		// Prune empty parent directories (deepest first), never deleting any allowed root.
		dirs := make([]string, 0, len(dirSet))
		for d := range dirSet {
			dirs = append(dirs, d)
		}
		sort.Slice(dirs, func(i, j int) bool {
			return len(dirs[i]) > len(dirs[j])
		})
		pruned := make(map[string]bool)
		for _, startDir := range dirs {
			cur := startDir
			for cur != "" && !pruned[cur] {
				if !isPathInsideRoots(cur, allowedRoots, true) {
					break
				}
				entries, readErr := os.ReadDir(cur)
				if readErr != nil || len(entries) > 0 {
					break
				}
				if rmErr := os.Remove(cur); rmErr != nil {
					break
				}
				pruned[cur] = true
				report.DeletedDirs = append(report.DeletedDirs, cur)
				parent := filepath.Dir(cur)
				if parent == cur {
					break
				}
				cur = parent
			}
		}
	}

	// Soft-delete database items and clean FTS/ScanFile entries.
	now := time.Now().UTC()
	tx := s.db.Gorm.WithContext(ctx).Begin()
	if err := tx.Model(&model.Item{}).
		Where("id IN ? AND soft_deleted_at IS NULL", itemIDs).
		Updates(map[string]any{"soft_deleted_at": now, "updated_at": now}).Error; err != nil {
		tx.Rollback()
		return report, err
	}
	_ = tx.Where("item_id IN ?", itemIDs).Delete(&model.ScanFile{}).Error
	if s.db.HasFTS5 {
		_ = tx.Exec("DELETE FROM items_fts WHERE item_id IN ?", itemIDs).Error
	}
	for libID := range libSet {
		var count int64
		tx.Model(&model.Item{}).
			Where("library_id = ? AND soft_deleted_at IS NULL AND type IN ?", libID, []string{"Movie", "Series"}).
			Count(&count)
		_ = tx.Model(&model.Library{}).Where("id = ?", libID).Update("item_count", count).Error
	}
	if err := tx.Commit().Error; err != nil {
		return report, err
	}
	report.SoftDeletedItems = len(itemIDs)
	if err := progress.InvalidateForItemIDs(s.db, itemIDs...); err != nil {
		return report, err
	}
	s.db.BumpLibraryRevision()
	return report, nil
}

func (s *Service) collectTargetItems(ctx context.Context, target *model.Item) ([]model.Item, error) {
	items := []model.Item{*target}
	seen := map[string]bool{target.ID: true}
	var children []model.Item
	switch target.Type {
	case "Series":
		if err := s.db.Gorm.WithContext(ctx).
			Where("(series_id = ? OR parent_id = ?) AND soft_deleted_at IS NULL", target.ID, target.ID).
			Find(&children).Error; err != nil {
			return nil, err
		}
	case "Season":
		if err := s.db.Gorm.WithContext(ctx).
			Where("(season_id = ? OR parent_id = ?) AND soft_deleted_at IS NULL", target.ID, target.ID).
			Find(&children).Error; err != nil {
			return nil, err
		}
	case "Folder":
		queue := []string{target.ID}
		for len(queue) > 0 {
			parentID := queue[0]
			queue = queue[1:]
			var sub []model.Item
			if err := s.db.Gorm.WithContext(ctx).
				Where("parent_id = ? AND soft_deleted_at IS NULL", parentID).
				Find(&sub).Error; err != nil {
				return nil, err
			}
			for _, it := range sub {
				if seen[it.ID] {
					continue
				}
				seen[it.ID] = true
				items = append(items, it)
				if it.IsFolder || it.Type == "Folder" || it.Type == "Series" || it.Type == "Season" {
					queue = append(queue, it.ID)
				}
			}
		}
		return items, nil
	}
	for _, it := range children {
		if !seen[it.ID] {
			seen[it.ID] = true
			items = append(items, it)
		}
	}
	return items, nil
}

func (s *Service) resolveAllowedRoots(ctx context.Context, extraAllowed []string) []string {
	rawRoots := make([]string, 0, len(extraAllowed)+4)
	var libs []model.Library
	if err := s.db.Gorm.WithContext(ctx).Find(&libs).Error; err == nil {
		for _, lib := range libs {
			var paths []string
			if json.Unmarshal([]byte(lib.PathsJSON), &paths) == nil {
				rawRoots = append(rawRoots, paths...)
			}
		}
	}
	rawRoots = append(rawRoots, extraAllowed...)

	seen := make(map[string]bool)
	roots := make([]string, 0, len(rawRoots)*2)
	addRoot := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		abs = filepath.Clean(abs)
		key := normPathKey(abs)
		if !seen[key] {
			seen[key] = true
			roots = append(roots, abs)
		}
		if eval, err := filepath.EvalSymlinks(abs); err == nil {
			eval = filepath.Clean(eval)
			ekey := normPathKey(eval)
			if !seen[ekey] {
				seen[ekey] = true
				roots = append(roots, eval)
			}
		}
	}
	for _, r := range rawRoots {
		addRoot(r)
	}
	return roots
}

func (s *Service) collectPhysicalPaths(ctx context.Context, itemIDs []string) []string {
	seen := make(map[string]bool)
	out := make([]string, 0, 16)
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || isRemoteURL(p) {
			return
		}
		abs, err := filepath.Abs(p)
		if err != nil {
			return
		}
		abs = filepath.Clean(abs)
		k := normPathKey(abs)
		if !seen[k] {
			seen[k] = true
			out = append(out, abs)
		}
	}

	var sources []model.MediaSource
	_ = s.db.Gorm.WithContext(ctx).Where("item_id IN ?", itemIDs).Find(&sources).Error
	for _, src := range sources {
		if src.Path == "" {
			continue
		}
		add(src.Path)
		collectSidecars(src.Path, add)

		// If .strm points to a local file path, include it (still validated against allowed roots).
		if src.SourceType == "strm" || strings.EqualFold(filepath.Ext(src.Path), ".strm") {
			target := strings.TrimSpace(src.StrmURL)
			if target == "" {
				if data, err := os.ReadFile(src.Path); err == nil {
					for _, line := range strings.Split(string(data), "\n") {
						line = strings.TrimSpace(line)
						if line != "" && !strings.HasPrefix(line, "#") {
							target = line
							break
						}
					}
				}
			}
			if target != "" && !isRemoteURL(target) {
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(src.Path), target)
				}
				add(target)
			}
		}
	}

	var subs []model.MediaSubtitle
	_ = s.db.Gorm.WithContext(ctx).Where("item_id IN ? AND is_external = ?", itemIDs, true).Find(&subs).Error
	for _, sub := range subs {
		add(sub.Path)
	}

	var imgs []model.ItemImage
	_ = s.db.Gorm.WithContext(ctx).Where("item_id IN ? AND source_type = ?", itemIDs, "local").Find(&imgs).Error
	for _, img := range imgs {
		add(img.SourceRef)
	}

	return out
}

func collectSidecars(mediaPath string, add func(string)) {
	dir := filepath.Dir(mediaPath)
	base := filepath.Base(mediaPath)
	ext := filepath.Ext(base)
	stem := strings.TrimSuffix(base, ext)
	if stem == "" {
		return
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	stemLower := strings.ToLower(stem)
	sidecarExts := map[string]bool{
		".nfo": true, ".json": true, ".jpg": true, ".jpeg": true, ".png": true,
		".webp": true, ".tbn": true, ".srt": true, ".ass": true, ".ssa": true,
		".vtt": true, ".sub": true, ".idx": true, ".sup": true, ".bif": true,
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		lower := strings.ToLower(name)
		if lower == strings.ToLower(base) {
			continue
		}
		fext := strings.ToLower(filepath.Ext(name))
		if !sidecarExts[fext] {
			continue
		}
		if lower == stemLower+".nfo" ||
			lower == stemLower+"-mediainfo.json" ||
			strings.HasPrefix(lower, stemLower+".") ||
			strings.HasPrefix(lower, stemLower+"-") {
			add(filepath.Join(dir, name))
		}
	}
}

// isPathInsideRoots verifies that candidate is strictly beneath at least one allowed root
// (never equal to a root itself). When resolveSymlinks is true, filepath.EvalSymlinks is applied
// to the candidate (or its parent directory if the leaf does not exist) so symlinks cannot escape.
func isPathInsideRoots(candidate string, allowedRoots []string, resolveSymlinks bool) bool {
	if len(allowedRoots) == 0 || strings.TrimSpace(candidate) == "" {
		return false
	}
	abs, err := filepath.Abs(candidate)
	if err != nil {
		return false
	}
	target := filepath.Clean(abs)
	if resolveSymlinks {
		if eval, err := filepath.EvalSymlinks(target); err == nil {
			target = filepath.Clean(eval)
		} else if parentEval, pErr := filepath.EvalSymlinks(filepath.Dir(target)); pErr == nil {
			target = filepath.Join(filepath.Clean(parentEval), filepath.Base(target))
		} else {
			return false
		}
	} else {
		// Even when checking symlink path itself, resolve parent directories so parent symlinks cannot escape.
		if parentEval, pErr := filepath.EvalSymlinks(filepath.Dir(target)); pErr == nil {
			target = filepath.Join(filepath.Clean(parentEval), filepath.Base(target))
		}
	}

	tNorm := normPathKey(target)
	for _, root := range allowedRoots {
		rNorm := normPathKey(root)
		if rNorm == "" || tNorm == rNorm {
			continue // Never allow deleting a root directory itself.
		}
		rel, err := filepath.Rel(rNorm, tNorm)
		if err != nil {
			continue
		}
		if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
			continue
		}
		return true
	}
	return false
}

func normPathKey(p string) string {
	p = filepath.Clean(p)
	if runtime.GOOS == "windows" {
		return strings.ToLower(p)
	}
	return p
}

func isRemoteURL(s string) bool {
	ls := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(ls, "http://") || strings.HasPrefix(ls, "https://") ||
		strings.HasPrefix(ls, "rtsp://") || strings.HasPrefix(ls, "rtmp://")
}
