package enhance

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"emby-lite/internal/featuregate"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// MaintenanceReport summarizes the results of a one-click database maintenance run.
type MaintenanceReport struct {
	FTSRebuilt             bool  `json:"fts_rebuilt"`
	ItemsProcessed         int   `json:"items_processed"`
	SortNamesUpdated       int   `json:"sort_names_updated"`
	BrokenImagesRemoved    int   `json:"broken_images_removed"`
	DuplicatePeopleGroups  int   `json:"duplicate_people_groups"`
	DuplicatePeopleRemoved int   `json:"duplicate_people_removed"`
	DurationMs             int64 `json:"duration_ms"`
}

// ComputeSortName returns the SortName for an item according to the EnablePinyinSortName policy.
func ComputeSortName(itemType, name string, seasonNum, episodeNum int, enablePinyin bool) string {
	base := scanner.BuildSortName(name)
	if enablePinyin {
		if py := scanner.PinyinInitials(name); py != "" {
			base = py
		}
	}
	if itemType == "Episode" {
		return scanner.TruncateRunes(fmt.Sprintf("%03d-%04d-%s", seasonNum, episodeNum, base), 512)
	}
	return scanner.TruncateRunes(base, 512)
}

// MaintainDatabase performs one-click database maintenance:
// 1. Recomputes SortName (honoring EnablePinyinSortName) and PinyinInitials in 500-row batches.
// 2. Rebuilds SQLite FTS5 items_fts index when enabled.
// 3. Removes broken local ItemImage rows whose backing files no longer exist.
// 4. Merges duplicate Person records sharing the same non-empty TMDBID.
func (s *Service) MaintainDatabase(ctx context.Context, progressFn func(progress, total int, msg string)) (*MaintenanceReport, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("enhance service unavailable")
	}
	if !s.Enabled() {
		return nil, featuregate.ErrDisabled
	}
	started := time.Now()
	report := &MaintenanceReport{}
	enablePinyin := s.EffectiveConfig().EnablePinyinSortName

	var totalItems int64
	_ = s.db.Gorm.WithContext(ctx).Model(&model.Item{}).Where("soft_deleted_at IS NULL").Count(&totalItems).Error
	totalSteps := int(totalItems) + 3
	if totalSteps < 4 {
		totalSteps = 4
	}
	emit := func(p int, msg string) {
		if progressFn != nil {
			progressFn(p, totalSteps, msg)
		}
	}

	// Step 1: Recompute SortName + PinyinInitials in 500-row batches.
	emit(0, "正在重算排序名与拼音索引...")
	const batchSize = 500
	offset := 0
	for {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		if !s.Enabled() {
			return report, featuregate.ErrDisabled
		}
		var batch []model.Item
		if err := s.db.Gorm.WithContext(ctx).
			Select("id", "type", "name", "original_name", "sort_name", "pinyin_initials", "season_num", "episode_num").
			Where("soft_deleted_at IS NULL").
			Order("id ASC").
			Limit(batchSize).Offset(offset).
			Find(&batch).Error; err != nil {
			return report, err
		}
		if len(batch) == 0 {
			break
		}
		offset += len(batch)

		type updateRow struct {
			id       string
			sortName string
			pinyin   string
		}
		var dirty []updateRow
		for _, it := range batch {
			newSort := ComputeSortName(it.Type, it.Name, it.SeasonNum, it.EpisodeNum, enablePinyin)
			newPinyin := scanner.PinyinInitials(it.Name + " " + it.OriginalName)
			if newSort != it.SortName || newPinyin != it.PinyinInitials {
				dirty = append(dirty, updateRow{id: it.ID, sortName: newSort, pinyin: newPinyin})
			}
		}
		if len(dirty) > 0 {
			err := s.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
				for _, u := range dirty {
					if err := tx.Model(&model.Item{}).Where("id = ?", u.id).Updates(map[string]any{
						"sort_name":       u.sortName,
						"pinyin_initials": u.pinyin,
					}).Error; err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return report, err
			}
			report.SortNamesUpdated += len(dirty)
		}
		report.ItemsProcessed += len(batch)
		emit(report.ItemsProcessed, fmt.Sprintf("已处理 %d/%d 个条目", report.ItemsProcessed, totalItems))
	}

	// Step 2: Rebuild SQLite FTS5 index when available.
	if s.db.HasFTS5 {
		emit(report.ItemsProcessed+1, "正在重建 FTS5 全文搜索索引...")
		if err := s.rebuildFTS5(ctx); err != nil {
			return report, err
		}
		report.FTSRebuilt = true
	}

	// Step 3: Clean broken local ItemImage records.
	emit(report.ItemsProcessed+2, "正在清理失效的本地图片记录...")
	brokenRemoved, err := s.cleanBrokenLocalImages(ctx)
	if err != nil {
		return report, err
	}
	report.BrokenImagesRemoved = brokenRemoved

	// Step 4: Merge duplicate Person rows by TMDBID.
	emit(report.ItemsProcessed+3, "正在合并重复演职员记录...")
	groups, removed, err := s.mergeDuplicatePeople(ctx)
	if err != nil {
		return report, err
	}
	report.DuplicatePeopleGroups = groups
	report.DuplicatePeopleRemoved = removed

	s.db.BumpLibraryRevision()
	report.DurationMs = time.Since(started).Milliseconds()
	emit(totalSteps, fmt.Sprintf("维护完成：更新排序 %d，清理失效图片 %d，合并重复演职员 %d",
		report.SortNamesUpdated, report.BrokenImagesRemoved, report.DuplicatePeopleRemoved))
	return report, nil
}

func (s *Service) rebuildFTS5(ctx context.Context) error {
	return s.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Exec("DELETE FROM items_fts").Error; err != nil {
			return err
		}
		const batchSize = 500
		offset := 0
		for {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			var batch []model.Item
			if err := tx.Select("id", "name", "original_name", "pinyin_initials").
				Where("soft_deleted_at IS NULL").
				Order("id ASC").
				Limit(batchSize).Offset(offset).
				Find(&batch).Error; err != nil {
				return err
			}
			if len(batch) == 0 {
				break
			}
			offset += len(batch)

			var sb strings.Builder
			sb.WriteString("INSERT INTO items_fts(item_id, name, original_name, pinyin_initials) VALUES ")
			args := make([]any, 0, len(batch)*4)
			for i, it := range batch {
				if i > 0 {
					sb.WriteByte(',')
				}
				sb.WriteString("(?, ?, ?, ?)")
				args = append(args, it.ID, it.Name, it.OriginalName, it.PinyinInitials)
			}
			if err := tx.Exec(sb.String(), args...).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) cleanBrokenLocalImages(ctx context.Context) (int, error) {
	var localImgs []model.ItemImage
	if err := s.db.Gorm.WithContext(ctx).
		Select("id", "source_ref").
		Where("source_type = ?", "local").
		Find(&localImgs).Error; err != nil {
		return 0, err
	}
	brokenIDs := make([]string, 0)
	for _, img := range localImgs {
		if ctx.Err() != nil {
			return 0, ctx.Err()
		}
		ref := strings.TrimSpace(img.SourceRef)
		if ref == "" {
			brokenIDs = append(brokenIDs, img.ID)
			continue
		}
		if _, err := os.Stat(ref); os.IsNotExist(err) {
			brokenIDs = append(brokenIDs, img.ID)
		}
	}
	if len(brokenIDs) == 0 {
		return 0, nil
	}
	const chunk = 200
	for i := 0; i < len(brokenIDs); i += chunk {
		end := i + chunk
		if end > len(brokenIDs) {
			end = len(brokenIDs)
		}
		if err := s.db.Gorm.WithContext(ctx).Where("id IN ?", brokenIDs[i:end]).Delete(&model.ItemImage{}).Error; err != nil {
			return 0, err
		}
	}
	return len(brokenIDs), nil
}

func (s *Service) mergeDuplicatePeople(ctx context.Context) (groups int, removed int, err error) {
	var dupTMDBIDs []string
	if err := s.db.Gorm.WithContext(ctx).
		Model(&model.Person{}).
		Select("tmdb_id").
		Where("tmdb_id <> ''").
		Group("tmdb_id").
		Having("COUNT(*) > 1").
		Pluck("tmdb_id", &dupTMDBIDs).Error; err != nil {
		return 0, 0, err
	}

	for _, tmdbID := range dupTMDBIDs {
		if ctx.Err() != nil {
			return groups, removed, ctx.Err()
		}
		var people []model.Person
		if err := s.db.Gorm.WithContext(ctx).Where("tmdb_id = ?", tmdbID).Find(&people).Error; err != nil {
			return groups, removed, err
		}
		if len(people) < 2 {
			continue
		}
		// Pick primary: prefer non-empty ThumbPath, then earliest/lowest ID.
		sort.Slice(people, func(i, j int) bool {
			hi := strings.TrimSpace(people[i].ThumbPath) != ""
			hj := strings.TrimSpace(people[j].ThumbPath) != ""
			if hi != hj {
				return hi
			}
			return people[i].ID < people[j].ID
		})
		primary := people[0]
		dups := people[1:]

		err := s.db.Gorm.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			for _, dup := range dups {
				var links []model.ItemPerson
				if err := tx.Where("person_id = ?", dup.ID).Find(&links).Error; err != nil {
					return err
				}
				for _, l := range links {
					l.PersonID = primary.ID
					if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&l).Error; err != nil {
						return err
					}
				}
				if err := tx.Where("person_id = ?", dup.ID).Delete(&model.ItemPerson{}).Error; err != nil {
					return err
				}
				if err := tx.Where("id = ?", dup.ID).Delete(&model.Person{}).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			return groups, removed, err
		}
		groups++
		removed += len(dups)
	}
	return groups, removed, nil
}
