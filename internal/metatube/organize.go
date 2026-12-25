package metatube

import (
	"context"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
	"emby-lite/internal/scraper"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// OrganizeOptions controls a local OrganizeMetadata pass.
type OrganizeOptions struct {
	// WriteNFO writes updated metadata back to local NFO files when true.
	WriteNFO bool `json:"write_nfo,omitempty"`
	// LibraryID optionally restricts the pass to a single library.
	LibraryID string `json:"library_id,omitempty"`
}

// OrganizeStats summarizes a local OrganizeMetadata pass.
type OrganizeStats struct {
	Scanned int      `json:"scanned"`
	Updated int      `json:"updated"`
	Skipped int      `json:"skipped"`
	Failed  int      `json:"failed"`
	Errors  []string `json:"errors,omitempty"`
}

// OrganizeProgress reports progress for long running organize tasks.
type OrganizeProgress func(progress, total int, message string)

// OrganizeMetadata re-applies the latest substitution tables (title, genres,
// actors; "old=" deletes a term) locally for MetaTube-matched movies in
// libraries that enable the metatube fetcher. It never contacts MetaTube or any
// remote metadata service and respects per-item metadata locks.
func (s *Service) OrganizeMetadata(ctx context.Context) (OrganizeStats, error) {
	return s.OrganizeMetadataWithOptions(ctx, OrganizeOptions{}, nil)
}

// OrganizeMetadataWithOptions is OrganizeMetadata with explicit options and a
// progress callback.
func (s *Service) OrganizeMetadataWithOptions(ctx context.Context, opts OrganizeOptions, report OrganizeProgress) (OrganizeStats, error) {
	var stats OrganizeStats
	if s == nil || s.db == nil {
		return stats, errors.New("MetaTube 服务不可用")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	cfg := s.Config()
	libraryIDs, err := s.metatubeLibraryIDs(strings.TrimSpace(opts.LibraryID))
	if err != nil {
		return stats, err
	}
	if len(libraryIDs) == 0 {
		return stats, nil
	}

	var items []model.Item
	if err := s.db.Read().
		Where("library_id IN ? AND type = ? AND soft_deleted_at IS NULL AND provider_ids_json LIKE ?", libraryIDs, "Movie", `%"MetaTube"%`).
		Order("id ASC").
		Find(&items).Error; err != nil {
		return stats, err
	}
	// Filter precisely on the JSON map key (the LIKE above is only a prefilter).
	filtered := make([]model.Item, 0, len(items))
	for _, it := range items {
		if !hasMetaTubeProviderID(it.ProviderIDsJSON) {
			continue
		}
		filtered = append(filtered, it)
	}
	items = filtered
	total := len(items)
	if report != nil {
		report(0, total, "开始本地整理 MetaTube 元数据")
	}

	titleTable := ParseSubstitutionTable(cfg.TitleSubstitutionTable)
	genreTable := ParseSubstitutionTable(cfg.GenreSubstitutionTable)
	actorTable := ParseSubstitutionTable(cfg.ActorSubstitutionTable)
	nfoSvc := (*scraper.Service)(nil)
	if opts.WriteNFO {
		nfoSvc = scraper.NewService(s.db)
	}

	for idx, item := range items {
		if ctx.Err() != nil {
			return stats, ctx.Err()
		}
		stats.Scanned++
		if report != nil {
			report(idx, total, "本地整理："+item.Name)
		}
		if !cfg.EnableSubstitutions {
			stats.Skipped++
			continue
		}
		locks := s.itemLockedFields(item.ID)
		changed, err := s.organizeItem(&item, cfg, titleTable, genreTable, actorTable, locks)
		if err != nil {
			stats.Failed++
			stats.Errors = append(stats.Errors, item.Name+": "+err.Error())
			continue
		}
		if !changed {
			stats.Skipped++
			continue
		}
		stats.Updated++
		if opts.WriteNFO && nfoSvc != nil {
			if err := nfoSvc.WriteItemNFO(&item); err != nil {
				stats.Failed++
				stats.Errors = append(stats.Errors, item.Name+": 写入 NFO 失败: "+err.Error())
			}
		}
	}
	if report != nil {
		report(total, total, fmt.Sprintf("本地整理完成：扫描 %d，更新 %d", stats.Scanned, stats.Updated))
	}
	if stats.Failed > 0 {
		if len(stats.Errors) > 0 {
			return stats, fmt.Errorf("本地整理 %d 项失败: %s", stats.Failed, strings.Join(stats.Errors, "; "))
		}
		return stats, fmt.Errorf("本地整理 %d 项失败", stats.Failed)
	}
	return stats, nil
}

func (s *Service) metatubeLibraryIDs(onlyLibraryID string) ([]string, error) {
	var libs []model.Library
	if err := s.db.Read().Find(&libs).Error; err != nil {
		return nil, err
	}
	ids := make([]string, 0, len(libs))
	for _, lib := range libs {
		if onlyLibraryID != "" && lib.ID != onlyLibraryID {
			continue
		}
		opts := lib.EffectiveMetadataOptions()
		if opts.HasMetadataFetcher(model.FetcherMetaTube) {
			ids = append(ids, lib.ID)
		}
	}
	return ids, nil
}

func hasMetaTubeProviderID(raw string) bool {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return false
	}
	var pids map[string]string
	if err := json.Unmarshal([]byte(raw), &pids); err != nil {
		return false
	}
	for k, v := range pids {
		if strings.EqualFold(strings.TrimSpace(k), "MetaTube") && strings.TrimSpace(v) != "" {
			return true
		}
	}
	return false
}

func (s *Service) itemLockedFields(itemID string) map[string]bool {
	out := make(map[string]bool)
	var lock model.ItemMetadataLock
	if err := s.db.Read().Where("item_id = ?", itemID).First(&lock).Error; err != nil {
		return out
	}
	var fields []string
	if err := json.Unmarshal([]byte(lock.LockedFieldsJSON), &fields); err != nil {
		return out
	}
	for _, f := range fields {
		f = strings.ToLower(strings.TrimSpace(f))
		if f != "" {
			out[f] = true
		}
	}
	return out
}

// organizeItem applies substitutions to one item in a transaction. It returns
// true when the item's persisted metadata changed.
func (s *Service) organizeItem(item *model.Item, cfg Config, titleTable, genreTable, actorTable SubstitutionTable, locks map[string]bool) (bool, error) {
	changed := false

	// Title (stored in Item.Name; Item.OriginalName holds the raw MetaTube title).
	// Apply rules only to the current display title so templates/translations are
	// never overwritten by a rule match against OriginalName.
	if !locks["name"] && !locks["title"] && len(titleTable) > 0 {
		current := strings.TrimSpace(item.Name)
		if current != "" {
			state, hasState, err := scraper.LoadTitleOrganizeState(s.db, item.ID)
			if err != nil {
				return changed, err
			}
			base := current
			if hasState && state.Base != "" && current == state.Applied {
				base = state.Base
			}
			newName := strings.TrimSpace(titleTable.Apply(base))
			if newName == "" {
				newName = current
			}
			ruleHash := titleSubstitutionHash(cfg.EnableSubstitutions, titleTable)
			desired := scraper.TitleOrganizeState{Base: base, Applied: newName, RuleHash: ruleHash}
			titleChanged := newName != current
			stateChanged := !hasState || state != desired
			if titleChanged || stateChanged {
				updates := map[string]any{}
				newSortName := item.SortName
				newPinyinInitials := item.PinyinInitials
				if titleChanged {
					updates["name"] = newName
					if !locks["sort_name"] {
						newSortName = recomputeOrganizeSortName(newName)
						updates["sort_name"] = newSortName
					}
					if !locks["pinyin_initials"] {
						newPinyinInitials = scanner.PinyinInitials(newName + " " + item.OriginalName)
						updates["pinyin_initials"] = newPinyinInitials
					}
				}
				if err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
					if titleChanged {
						if err := tx.Model(&model.Item{}).Where("id = ?", item.ID).Updates(updates).Error; err != nil {
							return err
						}
					}
					if stateChanged {
						if err := scraper.SaveTitleOrganizeStateTx(tx, item.ID, desired); err != nil {
							return err
						}
					}
					return nil
				}); err != nil {
					return changed, err
				}
				if titleChanged {
					item.Name = newName
					if !locks["sort_name"] {
						item.SortName = newSortName
					}
					if !locks["pinyin_initials"] {
						item.PinyinInitials = newPinyinInitials
					}
					changed = true
					s.updateItemFTS(item)
				}
				if stateChanged {
					scraper.SyncTitleOrganizeStateCache(s.db, item.ID, desired)
				}
			}
		}
	}

	// Genres.
	if !locks["genres"] && len(genreTable) > 0 {
		var existing []model.ItemGenre
		if err := s.db.Read().Where("item_id = ?", item.ID).Order("genre ASC").Find(&existing).Error; err != nil {
			return changed, err
		}
		oldGenres := make([]string, 0, len(existing))
		for _, g := range existing {
			oldGenres = append(oldGenres, g.Genre)
		}
		newGenres := make([]string, 0, len(oldGenres))
		seen := make(map[string]bool, len(oldGenres))
		for _, g := range oldGenres {
			name := strings.TrimSpace(genreTable.Apply(strings.TrimSpace(g)))
			if name == "" {
				continue
			}
			key := strings.ToLower(name)
			if seen[key] {
				continue
			}
			seen[key] = true
			newGenres = append(newGenres, name)
		}
		if !equalStringSets(oldGenres, newGenres) {
			err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
				if err := tx.Where("item_id = ?", item.ID).Delete(&model.ItemGenre{}).Error; err != nil {
					return err
				}
				for _, g := range newGenres {
					if err := tx.Create(&model.ItemGenre{ItemID: item.ID, Genre: g}).Error; err != nil {
						return err
					}
				}
				return nil
			})
			if err != nil {
				return changed, err
			}
			changed = true
		}
	}

	// People (actors/directors).
	if !locks["people"] && len(actorTable) > 0 {
		peopleChanged, err := s.organizeItemPeople(item.ID, actorTable)
		if err != nil {
			return changed, err
		}
		if peopleChanged {
			changed = true
		}
	}
	return changed, nil
}

func (s *Service) updateItemFTS(item *model.Item) {
	if s == nil || s.db == nil || !s.db.HasFTS5 || item == nil {
		return
	}
	_ = s.db.Gorm.Exec("DELETE FROM items_fts WHERE item_id = ?", item.ID).Error
	_ = s.db.Gorm.Exec("INSERT INTO items_fts(item_id, name, original_name, pinyin_initials) VALUES (?, ?, ?, ?)",
		item.ID, item.Name, item.OriginalName, item.PinyinInitials)
}

func (s *Service) organizeItemPeople(itemID string, table SubstitutionTable) (bool, error) {
	var links []model.ItemPerson
	if err := s.db.Read().Where("item_id = ?", itemID).Order("sort_idx ASC, role_type ASC, person_id ASC").Find(&links).Error; err != nil {
		return false, err
	}
	if len(links) == 0 {
		return false, nil
	}
	changed := false
	seen := make(map[string]bool, len(links))
	rebuilt := make([]model.ItemPerson, 0, len(links))
	pendingPersons := make(map[string]plannedPerson)
	for _, link := range links {
		role := strings.TrimSpace(link.RoleType)
		personID := link.PersonID
		roleName := link.RoleName
		if strings.EqualFold(role, "Actor") || strings.EqualFold(role, "Director") {
			var person model.Person
			err := s.db.Read().Where("id = ?", link.PersonID).First(&person).Error
			if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
				return false, err
			}
			if err == nil {
				oldName := strings.TrimSpace(person.Name)
				newName := strings.TrimSpace(table.Apply(oldName))
				if newName == "" {
					// "old=" deletes this person from the current item only.
					changed = true
					continue
				}
				if newName != oldName {
					// Never rename/merge/delete the global people row. Re-point only
					// this item's link to an existing row with the new name, or plan
					// a new row to create inside the transaction.
					targetID, planErr := s.findOrPlanPersonID(newName, person, pendingPersons)
					if planErr != nil {
						return false, planErr
					}
					personID = targetID
					if strings.TrimSpace(roleName) == oldName || strings.TrimSpace(roleName) == "" {
						roleName = newName
					}
					changed = true
				}
			}
		}
		dedupKey := personID + "|" + strings.ToLower(role)
		if seen[dedupKey] {
			// Duplicate after substitution: keep the first link only.
			changed = true
			continue
		}
		seen[dedupKey] = true
		rebuilt = append(rebuilt, model.ItemPerson{
			ItemID:   itemID,
			PersonID: personID,
			RoleType: role,
			RoleName: roleName,
			SortIdx:  link.SortIdx,
		})
	}
	if !changed {
		return false, nil
	}
	err := s.db.Gorm.Transaction(func(tx *gorm.DB) error {
		now := time.Now().UTC()
		for pid, planned := range pendingPersons {
			var existing model.Person
			err := tx.Where("id = ?", pid).First(&existing).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				src := planned.Source
				if err := tx.Create(&model.Person{
					ID:                      pid,
					Name:                    planned.Name,
					TMDBID:                  src.TMDBID,
					ThumbPath:               src.ThumbPath,
					Overview:                src.Overview,
					PremiereDate:            src.PremiereDate,
					ProductionLocationsJSON: src.ProductionLocationsJSON,
					ProviderIDsJSON:         src.ProviderIDsJSON,
					MetadataSource:          src.MetadataSource,
					UpdatedAt:               now,
				}).Error; err != nil {
					return err
				}
				continue
			}
			if err != nil {
				return err
			}
		}
		if err := tx.Where("item_id = ?", itemID).Delete(&model.ItemPerson{}).Error; err != nil {
			return err
		}
		for i := range rebuilt {
			if err := tx.Create(&rebuilt[i]).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return true, nil
}

// plannedPerson holds a new people row planned during an organize pass. The
// source person supplies extended profile fields without mutating the shared row.
type plannedPerson struct {
	Name   string
	Source model.Person
}

// findOrPlanPersonID locates an existing people row by exact (case-insensitive)
// name, or reserves a stable ID for creating a new row in the transaction.
func (s *Service) findOrPlanPersonID(name string, source model.Person, pending map[string]plannedPerson) (string, error) {
	trimmed := strings.TrimSpace(name)
	key := strings.ToLower(trimmed)
	for pid, planned := range pending {
		if strings.ToLower(planned.Name) == key {
			return pid, nil
		}
	}
	var existing model.Person
	err := s.db.Read().Where("LOWER(name) = ?", key).First(&existing).Error
	if err == nil && existing.ID != "" {
		return existing.ID, nil
	}
	if err != nil && !errors.Is(err, gorm.ErrRecordNotFound) {
		return "", err
	}
	pid := scanner.StableID("person", key)
	var byID model.Person
	if err := s.db.Read().Where("id = ?", pid).First(&byID).Error; err == nil && byID.ID != "" {
		if strings.EqualFold(strings.TrimSpace(byID.Name), key) {
			return byID.ID, nil
		}
		pid = scanner.StableID("person", key+"|"+byID.ID)
	}
	pending[pid] = plannedPerson{Name: trimmed, Source: source}
	return pid, nil
}

func recomputeOrganizeSortName(name string) string {
	trimmed := strings.TrimSpace(name)
	normalized := scanner.BuildSortName(trimmed)
	if strings.EqualFold(normalized, trimmed) {
		return trimmed
	}
	return normalized
}

func equalStringSets(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, v := range a {
		seen[v]++
	}
	for _, v := range b {
		seen[v]--
		if seen[v] < 0 {
			return false
		}
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}
