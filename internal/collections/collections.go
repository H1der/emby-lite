// Package collections implements Jellyfin/Emby style collections (BoxSets):
// manual create/add/remove, and automatic grouping of movies that share a
// collection name (TMDB belongs_to_collection or NFO <set>).
//
// A collection is stored as an Item of Type "BoxSet" (so it can be browsed like
// any other item), a model.BoxSet row and model.BoxSetItem membership rows. All
// collections live in one internal library of kind "boxsets" that has no
// filesystem paths and is created on demand (Jellyfin: <DataPath>/collections).
package collections

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
)

const (
	// LibraryKind is the Library.Kind of the internal library that holds BoxSets.
	LibraryKind = "boxsets"
	// DefaultLibraryName is the display name of the auto-created collections library.
	DefaultLibraryName = "合集"

	itemTypeBoxSet = "BoxSet"
)

var (
	ErrItemNotFound       = errors.New("item not found")
	ErrInvalidItem        = errors.New("item cannot be added to a collection")
	ErrCollectionNotFound = errors.New("collection not found")
)

// CreateOptions describes a new collection.
type CreateOptions struct {
	Name        string
	ItemIDs     []string
	ProviderIDs map[string]string
}

// AutoResult reports what AutoCollect changed.
type AutoResult struct {
	Created   int
	Added     int
	BoxSetIDs []string // collections that were created or received new members
}

func encodeProviderIDs(ids map[string]string) string {
	clean := map[string]string{}
	for k, v := range ids {
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if k != "" && v != "" {
			clean[k] = v
		}
	}
	b, err := json.Marshal(clean)
	if err != nil {
		return "{}"
	}
	return string(b)
}

// EnsureLibrary returns the internal collections library, creating it when no
// library of kind "boxsets" exists yet.
func EnsureLibrary(tx *gorm.DB) (*model.Library, error) {
	var lib model.Library
	err := tx.Where("kind = ?", LibraryKind).Order("sort_order ASC, created_at ASC").First(&lib).Error
	if err == nil {
		return &lib, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}
	var maxOrder int
	_ = tx.Model(&model.Library{}).Select("COALESCE(MAX(sort_order), 0)").Scan(&maxOrder).Error
	lib = model.Library{
		ID:                  strings.ReplaceAll(uuid.NewString(), "-", ""),
		Name:                DefaultLibraryName,
		Kind:                LibraryKind,
		PathsJSON:           "[]",
		ShowInMyMedia:       true,
		ShowInResume:        true,
		ShowInNextUp:        true,
		ShowInSidebar:       true,
		ShowInLatest:        true,
		SortOrder:           maxOrder + 1,
		MetadataOptionsJSON: model.EncodeMetadataOptions(model.DefaultLibraryMetadataOptions()),
		Status:              "idle",
	}
	if err := tx.Create(&lib).Error; err != nil {
		return nil, err
	}
	// Create falls back to the column default (true) for zero values; a collections
	// library must never be monitored, merged or grouped.
	off := map[string]any{
		"enable_realtime_monitor": false,
		"auto_merge_versions":     false,
		"auto_group_series":       false,
	}
	if err := tx.Model(&model.Library{}).Where("id = ?", lib.ID).Updates(off).Error; err != nil {
		return nil, err
	}
	lib.EnableRealtimeMonitor, lib.AutoMergeVersions, lib.AutoGroupSeries = false, false, false
	return &lib, nil
}

// validateMembers de-duplicates ids (keeping order) and checks that each one is a
// live Movie or Series.
func validateMembers(tx *gorm.DB, ids []string) ([]string, error) {
	seen := make(map[string]bool, len(ids))
	ordered := make([]string, 0, len(ids))
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		ordered = append(ordered, id)
	}
	if len(ordered) == 0 {
		return nil, nil
	}
	var rows []model.Item
	if err := tx.Select("id", "type").Where("id IN ? AND soft_deleted_at IS NULL", ordered).Find(&rows).Error; err != nil {
		return nil, err
	}
	types := make(map[string]string, len(rows))
	for _, r := range rows {
		types[r.ID] = r.Type
	}
	for _, id := range ordered {
		t, ok := types[id]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrItemNotFound, id)
		}
		if t != "Movie" && t != "Series" {
			return nil, fmt.Errorf("%w: %s (%s)", ErrInvalidItem, id, t)
		}
	}
	return ordered, nil
}

// Create makes a new collection holding the given items and returns its id.
func Create(db *database.DB, opt CreateOptions) (string, error) {
	name := strings.TrimSpace(opt.Name)
	if name == "" {
		return "", errors.New("collection name is required")
	}
	id := scanner.StableID("boxset", uuid.NewString())
	err := db.Gorm.Transaction(func(tx *gorm.DB) error {
		members, err := validateMembers(tx, opt.ItemIDs)
		if err != nil {
			return err
		}
		lib, err := EnsureLibrary(tx)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		providerJSON := encodeProviderIDs(opt.ProviderIDs)
		sortName := scanner.BuildSortName(name)
		pinyin := scanner.PinyinInitials(name)
		item := model.Item{
			ID:              id,
			LibraryID:       lib.ID,
			ParentID:        lib.ID,
			Type:            itemTypeBoxSet,
			Name:            name,
			SortName:        sortName,
			PinyinInitials:  pinyin,
			IsFolder:        true,
			ProviderIDsJSON: providerJSON,
			ScanKey:         "boxset:" + id,
			RandomKey:       scanner.StableID("rnd", id)[:12],
			AddedAt:         now,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := tx.Create(&item).Error; err != nil {
			return err
		}
		box := model.BoxSet{
			ID:              id,
			LibraryID:       lib.ID,
			Name:            name,
			SortName:        sortName,
			ProviderIDsJSON: providerJSON,
			CreatedAt:       now,
			UpdatedAt:       now,
		}
		if err := tx.Create(&box).Error; err != nil {
			return err
		}
		if len(members) > 0 {
			rows := make([]model.BoxSetItem, 0, len(members))
			for i, m := range members {
				rows = append(rows, model.BoxSetItem{BoxSetID: id, ItemID: m, SortIdx: i})
			}
			if err := tx.Create(&rows).Error; err != nil {
				return err
			}
		}
		if db.HasFTS5 {
			_ = tx.Exec("DELETE FROM items_fts WHERE item_id = ?", id).Error
			_ = tx.Exec("INSERT INTO items_fts(item_id, name, original_name, pinyin_initials) VALUES (?, ?, ?, ?)", id, name, "", pinyin).Error
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	db.BumpLibraryRevision()
	return id, nil
}

func requireBoxSet(tx *gorm.DB, id string) error {
	var n int64
	if err := tx.Model(&model.Item{}).
		Where("id = ? AND type = ? AND soft_deleted_at IS NULL", id, itemTypeBoxSet).
		Count(&n).Error; err != nil {
		return err
	}
	if n == 0 {
		return ErrCollectionNotFound
	}
	return nil
}

// AddItems adds items to a collection, skipping ones that are already members,
// and returns the ids that were actually added.
func AddItems(db *database.DB, collectionID string, itemIDs []string) ([]string, error) {
	var added []string
	err := db.Gorm.Transaction(func(tx *gorm.DB) error {
		if err := requireBoxSet(tx, collectionID); err != nil {
			return err
		}
		ids, err := validateMembers(tx, itemIDs)
		if err != nil {
			return err
		}
		if len(ids) == 0 {
			return nil
		}
		var existing []string
		if err := tx.Model(&model.BoxSetItem{}).
			Where("box_set_id = ? AND item_id IN ?", collectionID, ids).
			Pluck("item_id", &existing).Error; err != nil {
			return err
		}
		have := make(map[string]bool, len(existing))
		for _, id := range existing {
			have[id] = true
		}
		maxIdx := -1
		if err := tx.Model(&model.BoxSetItem{}).
			Where("box_set_id = ?", collectionID).
			Select("COALESCE(MAX(sort_idx), -1)").Scan(&maxIdx).Error; err != nil {
			return err
		}
		rows := make([]model.BoxSetItem, 0, len(ids))
		for _, id := range ids {
			if have[id] {
				continue
			}
			maxIdx++
			rows = append(rows, model.BoxSetItem{BoxSetID: collectionID, ItemID: id, SortIdx: maxIdx})
			added = append(added, id)
		}
		if len(rows) == 0 {
			return nil
		}
		if err := tx.Create(&rows).Error; err != nil {
			return err
		}
		return tx.Model(&model.Item{}).Where("id = ?", collectionID).Update("updated_at", time.Now().UTC()).Error
	})
	if err != nil {
		return nil, err
	}
	if len(added) > 0 {
		db.BumpLibraryRevision()
	}
	return added, nil
}

// RemoveItems removes items from a collection and returns how many memberships were deleted.
func RemoveItems(db *database.DB, collectionID string, itemIDs []string) (int64, error) {
	var removed int64
	err := db.Gorm.Transaction(func(tx *gorm.DB) error {
		if err := requireBoxSet(tx, collectionID); err != nil {
			return err
		}
		var ids []string
		for _, id := range itemIDs {
			if id = strings.TrimSpace(id); id != "" {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			return nil
		}
		res := tx.Where("box_set_id = ? AND item_id IN ?", collectionID, ids).Delete(&model.BoxSetItem{})
		if res.Error != nil {
			return res.Error
		}
		removed = res.RowsAffected
		if removed > 0 {
			return tx.Model(&model.Item{}).Where("id = ?", collectionID).Update("updated_at", time.Now().UTC()).Error
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	if removed > 0 {
		db.BumpLibraryRevision()
	}
	return removed, nil
}

type autoGroup struct {
	ids  []string
	tmdb map[string]int
}

func topKey(counts map[string]int) string {
	best, bestN := "", 0
	for k, n := range counts {
		if n > bestN || (n == bestN && best != "" && k < best) {
			best, bestN = k, n
		}
	}
	return best
}

// AutoCollect mirrors Jellyfin's CollectionPostScanTask: in every movies/mixed
// library that enabled auto_add_to_collection, movies are grouped by their
// collection name (Item.CollectionName, filled from TMDB or the NFO <set>). A
// missing collection is only created when at least two movies share the name;
// an existing collection with the same name just receives the new members.
func AutoCollect(db *database.DB) (*AutoResult, error) {
	res := &AutoResult{}
	var libs []model.Library
	if err := db.Gorm.Where("kind IN ?", []string{"movies", "mixed"}).Find(&libs).Error; err != nil {
		return res, err
	}
	var libIDs []string
	for _, lib := range libs {
		if lib.EffectiveMetadataOptions().AutoAddToCollection {
			libIDs = append(libIDs, lib.ID)
		}
	}
	if len(libIDs) == 0 {
		return res, nil
	}

	var movies []model.Item
	if err := db.Gorm.Select("id", "collection_name", "collection_tmdb_id").
		Where("library_id IN ? AND type = ? AND soft_deleted_at IS NULL AND collection_name <> ''", libIDs, "Movie").
		Order("sort_name ASC").Find(&movies).Error; err != nil {
		return res, err
	}
	groups := map[string]*autoGroup{}
	for i := range movies {
		name := strings.TrimSpace(movies[i].CollectionName)
		if name == "" {
			continue
		}
		g := groups[name]
		if g == nil {
			g = &autoGroup{tmdb: map[string]int{}}
			groups[name] = g
		}
		g.ids = append(g.ids, movies[i].ID)
		if tid := strings.TrimSpace(movies[i].CollectionTmdbID); tid != "" {
			g.tmdb[tid]++
		}
	}
	if len(groups) == 0 {
		return res, nil
	}

	existing := map[string]string{}
	var boxes []model.Item
	if err := db.Gorm.Select("id", "name").
		Where("type = ? AND soft_deleted_at IS NULL", itemTypeBoxSet).
		Order("created_at ASC").Find(&boxes).Error; err != nil {
		return res, err
	}
	for _, b := range boxes {
		if _, ok := existing[b.Name]; !ok {
			existing[b.Name] = b.ID
		}
	}

	names := make([]string, 0, len(groups))
	for name := range groups {
		names = append(names, name)
	}
	sort.Strings(names)

	var firstErr error
	for _, name := range names {
		g := groups[name]
		if boxID, ok := existing[name]; ok {
			added, err := AddItems(db, boxID, g.ids)
			if err != nil {
				if firstErr == nil {
					firstErr = err
				}
				continue
			}
			if len(added) > 0 {
				res.Added += len(added)
				res.BoxSetIDs = append(res.BoxSetIDs, boxID)
			}
			continue
		}
		// Like Jellyfin, do not create a collection for a single movie.
		if len(g.ids) < 2 {
			continue
		}
		pids := map[string]string{}
		if tid := topKey(g.tmdb); tid != "" {
			pids["Tmdb"] = tid
		}
		id, err := Create(db, CreateOptions{Name: name, ItemIDs: g.ids, ProviderIDs: pids})
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		res.Created++
		res.Added += len(g.ids)
		res.BoxSetIDs = append(res.BoxSetIDs, id)
	}
	return res, firstErr
}
