package scraper

import (
	"context"
	"errors"
	"sort"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/model"

	"gorm.io/gorm"
)

func seedP1DItem(t *testing.T, svc *Service, itemID string) model.Item {
	t.Helper()
	db := svc.db
	now := time.Now().UTC()
	lib := model.Library{ID: "lib-p1d", Name: "P1D Movies", Kind: "movies", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	if err := db.Gorm.Where("id = ?", lib.ID).FirstOrCreate(&lib).Error; err != nil {
		t.Fatalf("create library: %v", err)
	}
	item := createStage2AMovie(t, db, model.Item{
		ID:           itemID,
		LibraryID:    lib.ID,
		Name:         "Before",
		OriginalName: "Before",
	})
	for _, g := range []string{"old1", "old2"} {
		if err := db.Gorm.Create(&model.ItemGenre{ItemID: item.ID, Genre: g}).Error; err != nil {
			t.Fatalf("seed genre %s: %v", g, err)
		}
	}
	if err := db.Gorm.Create(&model.Person{ID: "old-person", Name: "Old Actor", UpdatedAt: now}).Error; err != nil {
		t.Fatalf("seed person: %v", err)
	}
	if err := db.Gorm.Create(&model.ItemPerson{ItemID: item.ID, PersonID: "old-person", RoleType: "Actor", RoleName: "Old Role"}).Error; err != nil {
		t.Fatalf("seed item person: %v", err)
	}
	return item
}

func installP1DCancelCallback(t *testing.T, svc *Service, mode string, cancel context.CancelFunc) {
	t.Helper()
	switch mode {
	case "after_delete":
		name := "p1d_cancel_after_genre_delete"
		if err := svc.db.Gorm.Callback().Delete().After("gorm:delete").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "item_genres" {
				cancel()
			}
		}); err != nil {
			t.Fatalf("register delete callback: %v", err)
		}
	case "mid_rebuild":
		name := "p1d_cancel_mid_genre_create"
		creates := 0
		if err := svc.db.Gorm.Callback().Create().Before("gorm:create").Register(name, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "item_genres" {
				creates++
				if creates == 2 {
					cancel()
				}
			}
		}); err != nil {
			t.Fatalf("register create callback: %v", err)
		}
	default:
		t.Fatalf("unknown cancel mode %q", mode)
	}
}

func assertP1DRolledBack(t *testing.T, svc *Service, itemID string, err error) {
	t.Helper()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	db := svc.db
	var got model.Item
	if err := db.Gorm.Where("id = ?", itemID).First(&got).Error; err != nil {
		t.Fatalf("reload item: %v", err)
	}
	if got.Name != "Before" {
		t.Fatalf("title changed despite rollback: got %q want Before", got.Name)
	}
	var genres []string
	if err := db.Gorm.Model(&model.ItemGenre{}).Where("item_id = ?", itemID).Pluck("genre", &genres).Error; err != nil {
		t.Fatalf("reload genres: %v", err)
	}
	sort.Strings(genres)
	if strings.Join(genres, ",") != "old1,old2" {
		t.Fatalf("genres not fully rolled back: got %v want [old1 old2]", genres)
	}
	var links []model.ItemPerson
	if err := db.Gorm.Where("item_id = ?", itemID).Find(&links).Error; err != nil {
		t.Fatalf("reload item people: %v", err)
	}
	if len(links) != 1 || links[0].PersonID != "old-person" || links[0].RoleName != "Old Role" {
		t.Fatalf("people not fully rolled back: %+v", links)
	}
}

func TestP1DTMDBDetailAtomicOnCancel(t *testing.T) {
	for _, mode := range []string{"after_delete", "mid_rebuild"} {
		t.Run(mode, func(t *testing.T) {
			db := openPhase3TestDB(t)
			svc := NewService(db)
			svc.SetDataDir(t.TempDir())
			item := seedP1DItem(t, svc, "p1d-tmdb-"+mode)
			detail := parseTestTMDBDetail(t, `{
				"id": 777,
				"title": "After",
				"original_title": "After",
				"overview": "new overview",
				"genres": [{"id": 1, "name": "new1"}, {"id": 2, "name": "new2"}],
				"credits": {"cast": [{"id": 9, "name": "New Actor", "character": "New Role"}]}
			}`)
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			installP1DCancelCallback(t, svc, mode, cancel)
			err := svc.applyTMDBDetail(ctx, &item, "movie", 777, &detail)
			assertP1DRolledBack(t, svc, item.ID, err)
		})
	}
}

func TestP1DProviderMetadataResultAtomicOnCancel(t *testing.T) {
	for _, mode := range []string{"after_delete", "mid_rebuild"} {
		t.Run(mode, func(t *testing.T) {
			db := openPhase3TestDB(t)
			svc := NewService(db)
			svc.SetDataDir(t.TempDir())
			item := seedP1DItem(t, svc, "p1d-provider-"+mode)
			result := &MetadataResult{
				Provider:       model.FetcherTMDB,
				ProviderItemID: "777",
				Title:          "After",
				OriginalTitle:  "After",
				Overview:       "new overview",
				Genres:         []string{"new1", "new2"},
				People:         []MetadataPerson{{Name: "New Actor", RoleType: "Actor", RoleName: "New Role"}},
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			installP1DCancelCallback(t, svc, mode, cancel)
			err := svc.applyMetadataResult(ctx, &item, model.FetcherTMDB, result, nil, false)
			assertP1DRolledBack(t, svc, item.ID, err)
		})
	}
}

func assertP1EGenresAndPeople(t *testing.T, svc *Service, itemID string) {
	t.Helper()
	var genres []string
	if err := svc.db.Gorm.Model(&model.ItemGenre{}).Where("item_id = ?", itemID).Pluck("genre", &genres).Error; err != nil {
		t.Fatalf("reload genres: %v", err)
	}
	sort.Strings(genres)
	if strings.Join(genres, ",") != "Action,Drama" {
		t.Fatalf("genres should be trimmed and deduped: got %v want [Action Drama]", genres)
	}
	var links []model.ItemPerson
	if err := svc.db.Gorm.Where("item_id = ?", itemID).Find(&links).Error; err != nil {
		t.Fatalf("reload item people: %v", err)
	}
	if len(links) != 2 {
		t.Fatalf("expected 2 unique person/role_type links, got %d: %+v", len(links), links)
	}
	byRole := map[string]model.ItemPerson{}
	for _, link := range links {
		byRole[link.RoleType] = link
	}
	actor, ok := byRole["Actor"]
	if !ok {
		t.Fatalf("missing Actor link: %+v", links)
	}
	director, ok := byRole["Director"]
	if !ok {
		t.Fatalf("missing Director link: %+v", links)
	}
	if actor.PersonID != director.PersonID {
		t.Fatalf("same person should share person_id across roles: actor=%s director=%s", actor.PersonID, director.PersonID)
	}
	if actor.RoleName != "A / B" {
		t.Fatalf("duplicate Actor roles should merge in order: got %q want %q", actor.RoleName, "A / B")
	}
	if director.RoleName != "" {
		t.Fatalf("Director role should stay empty: got %q", director.RoleName)
	}
	if actor.SortIdx != 0 || director.SortIdx != 3 {
		t.Fatalf("first occurrence sort order should be preserved: actor=%d director=%d", actor.SortIdx, director.SortIdx)
	}
}

func TestP1ETMDBDetailDedupesGenresAndPeople(t *testing.T) {
	db := openPhase3TestDB(t)
	svc := NewService(db)
	svc.SetDataDir(t.TempDir())
	item := seedP1DItem(t, svc, "p1e-tmdb")
	detail := parseTestTMDBDetail(t, `{
		"id": 777,
		"title": "After",
		"original_title": "After",
		"genres": [{"id": 1, "name": " Drama "}, {"id": 2, "name": "Drama"}, {"id": 3, "name": "Action"}, {"id": 4, "name": "   "}],
		"credits": {
			"cast": [
				{"id": 9, "name": "Tom Hanks", "character": "A"},
				{"id": 9, "name": "Tom Hanks", "character": ""},
				{"id": 9, "name": "Tom Hanks", "character": "B"}
			],
			"crew": [
				{"id": 9, "name": "Tom Hanks", "job": "Director"}
			]
		}
	}`)
	if err := svc.applyTMDBDetail(context.Background(), &item, "movie", 777, &detail); err != nil {
		t.Fatalf("applyTMDBDetail: %v", err)
	}
	if item.Name != "After" {
		t.Fatalf("title = %q, want After", item.Name)
	}
	assertP1EGenresAndPeople(t, svc, item.ID)
}

func TestP1EProviderMetadataResultDedupesGenresAndPeople(t *testing.T) {
	db := openPhase3TestDB(t)
	svc := NewService(db)
	svc.SetDataDir(t.TempDir())
	item := seedP1DItem(t, svc, "p1e-provider")
	result := &MetadataResult{
		Provider:       model.FetcherTMDB,
		ProviderItemID: "777",
		Title:          "After",
		OriginalTitle:  "After",
		Genres:         []string{" Drama ", "Drama", "Action", "   "},
		People: []MetadataPerson{
			{Name: "Tom Hanks", RoleType: "Actor", RoleName: "A"},
			{Name: "Tom Hanks", RoleType: "Actor", RoleName: ""},
			{Name: "Tom Hanks", RoleType: "Actor", RoleName: "B"},
			{Name: "Tom Hanks", RoleType: "Director", RoleName: ""},
		},
	}
	if err := svc.applyMetadataResult(context.Background(), &item, model.FetcherTMDB, result, nil, false); err != nil {
		t.Fatalf("applyMetadataResult: %v", err)
	}
	if item.Name != "After" {
		t.Fatalf("title = %q, want After", item.Name)
	}
	assertP1EGenresAndPeople(t, svc, item.ID)
}
