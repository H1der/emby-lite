package metatube

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
	"emby-lite/internal/scraper"
)

func openMetaTubeTestEnv(t *testing.T) (*Service, *database.DB) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = tmp
	cfg.Database.SQLitePath = filepath.Join(tmp, "metatube.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return NewService(db, tmp), db
}

func TestOrganizeMetadataAppliesSubstitutionsAndRespectsLocks(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)

	cfg := DefaultConfig()
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "ABC-123=XYZ-999"
	cfg.GenreSubstitutionTable = "旧类型=新类型"
	cfg.ActorSubstitutionTable = "旧演员=新演员\n删除我="
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}

	lib := model.Library{
		ID:                  "lib-mt",
		Name:                "Movies",
		Kind:                "movies",
		PathsJSON:           "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"],"metadata_fetcher_order":["metatube"]}`,
		Status:              "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	otherLib := model.Library{
		ID:                  "lib-other",
		Name:                "Other",
		Kind:                "movies",
		PathsJSON:           "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["tmdb"],"metadata_fetcher_order":["tmdb"]}`,
		Status:              "idle",
	}
	if err := db.Gorm.Create(&otherLib).Error; err != nil {
		t.Fatal(err)
	}

	item1 := model.Item{
		ID:              "item-1",
		LibraryID:       "lib-mt",
		Type:            "Movie",
		Name:            "ABC-123 old name",
		OriginalName:    "ABC-123",
		SortName:        "ABC-123 old name",
		ProviderIDsJSON: `{"MetaTube":"javdb:ABC-123"}`,
		ScanKey:         "item-1",
	}
	item2 := model.Item{
		ID:              "item-2",
		LibraryID:       "lib-mt",
		Type:            "Movie",
		Name:            "ABC-123 locked",
		OriginalName:    "ABC-123",
		SortName:        "ABC-123 locked",
		ProviderIDsJSON: `{"MetaTube":"javdb:ABC-124"}`,
		ScanKey:         "item-2",
	}
	itemOther := model.Item{
		ID:              "item-other",
		LibraryID:       "lib-other",
		Type:            "Movie",
		Name:            "ABC-123 other",
		OriginalName:    "ABC-123",
		ProviderIDsJSON: `{"MetaTube":"javdb:ABC-125"}`,
		ScanKey:         "item-other",
	}
	itemNoProvider := model.Item{
		ID:              "item-no-mt",
		LibraryID:       "lib-mt",
		Type:            "Movie",
		Name:            "ABC-123 no provider",
		OriginalName:    "ABC-123",
		ProviderIDsJSON: `{"TMDB":"123"}`,
		ScanKey:         "item-no-mt",
	}
	for _, it := range []*model.Item{&item1, &item2, &itemOther, &itemNoProvider} {
		if err := db.Gorm.Create(it).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Gorm.Create(&model.ItemMetadataLock{
		ItemID:           item2.ID,
		LockedFieldsJSON: `["name","genres","people"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}
	for _, genre := range []string{"旧类型", "保留"} {
		if err := db.Gorm.Create(&model.ItemGenre{ItemID: item1.ID, Genre: genre}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Gorm.Create(&model.ItemGenre{ItemID: item2.ID, Genre: "旧类型"}).Error; err != nil {
		t.Fatal(err)
	}
	pOld := model.Person{
		ID:                      "p-old",
		Name:                    "旧演员",
		TMDBID:                  "tv-42",
		ThumbPath:               "/people/old.jpg",
		Overview:                "旧演员简介",
		PremiereDate:            "1980-01-02",
		ProductionLocationsJSON: `["日本"]`,
		ProviderIDsJSON:         `{"tmdb":"42"}`,
		MetadataSource:          "tmdb",
	}
	pDel := model.Person{ID: "p-del", Name: "删除我"}
	if err := db.Gorm.Create(&pOld).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&pDel).Error; err != nil {
		t.Fatal(err)
	}
	links := []model.ItemPerson{
		{ItemID: item1.ID, PersonID: pOld.ID, RoleType: "Actor", RoleName: "旧演员"},
		{ItemID: item1.ID, PersonID: pDel.ID, RoleType: "Actor", RoleName: "删除我"},
		{ItemID: item2.ID, PersonID: pOld.ID, RoleType: "Actor", RoleName: "旧演员"},
	}
	for i := range links {
		if err := db.Gorm.Create(&links[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	stats, err := svc.OrganizeMetadata(context.Background())
	if err != nil {
		t.Fatalf("OrganizeMetadata: %v", err)
	}
	if stats.Scanned != 2 || stats.Updated != 1 || stats.Skipped != 1 || stats.Failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	var got model.Item
	if err := db.Gorm.Where("id = ?", item1.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "XYZ-999 old name" {
		t.Fatalf("title = %q, want XYZ-999 old name", got.Name)
	}
	if got.SortName != "XYZ-999 old name" {
		t.Fatalf("sort name = %q, want XYZ-999 old name", got.SortName)
	}
	if got.OriginalName != "ABC-123" {
		t.Fatalf("original name must stay raw, got %q", got.OriginalName)
	}
	var genres []model.ItemGenre
	if err := db.Gorm.Where("item_id = ?", item1.ID).Order("genre ASC").Find(&genres).Error; err != nil {
		t.Fatal(err)
	}
	gotGenres := make([]string, 0, len(genres))
	for _, g := range genres {
		gotGenres = append(gotGenres, g.Genre)
	}
	if len(gotGenres) != 2 || gotGenres[0] != "保留" || gotGenres[1] != "新类型" {
		t.Fatalf("genres = %v, want [保留 新类型]", gotGenres)
	}

	var oldPerson model.Person
	if err := db.Gorm.Where("id = ?", pOld.ID).First(&oldPerson).Error; err != nil {
		t.Fatal(err)
	}
	if oldPerson.Name != "旧演员" {
		t.Fatalf("global person name = %q, want unchanged 旧演员", oldPerson.Name)
	}
	if oldPerson.TMDBID != "tv-42" || oldPerson.ThumbPath != "/people/old.jpg" || oldPerson.Overview != "旧演员简介" ||
		oldPerson.PremiereDate != "1980-01-02" || oldPerson.ProductionLocationsJSON != `["日本"]` ||
		oldPerson.ProviderIDsJSON != `{"tmdb":"42"}` || oldPerson.MetadataSource != "tmdb" {
		t.Fatalf("shared source person must stay untouched: %+v", oldPerson)
	}
	var renamed model.Person
	if err := db.Gorm.Where("name = ?", "新演员").First(&renamed).Error; err != nil {
		t.Fatalf("new substituted person not created: %v", err)
	}
	if renamed.TMDBID != "tv-42" || renamed.ThumbPath != "/people/old.jpg" || renamed.Overview != "旧演员简介" ||
		renamed.PremiereDate != "1980-01-02" || renamed.ProductionLocationsJSON != `["日本"]` ||
		renamed.ProviderIDsJSON != `{"tmdb":"42"}` || renamed.MetadataSource != "tmdb" {
		t.Fatalf("renamed person did not copy extended profile fields: %+v", renamed)
	}
	var oldLinkCount int64
	if err := db.Gorm.Model(&model.ItemPerson{}).
		Where("item_id = ? AND person_id = ?", item1.ID, pDel.ID).Count(&oldLinkCount).Error; err != nil {
		t.Fatal(err)
	}
	if oldLinkCount != 0 {
		t.Fatalf("deleted actor link still exists")
	}
	var item1OldRefs int64
	if err := db.Gorm.Model(&model.ItemPerson{}).
		Where("item_id = ? AND person_id = ?", item1.ID, pOld.ID).Count(&item1OldRefs).Error; err != nil {
		t.Fatal(err)
	}
	if item1OldRefs != 0 {
		t.Fatalf("item1 still points at globally-renamed target pOld")
	}
	var roleName string
	if err := db.Gorm.Model(&model.ItemPerson{}).
		Where("item_id = ? AND person_id = ? AND role_type = ?", item1.ID, renamed.ID, "Actor").
		Pluck("role_name", &roleName).Error; err != nil {
		t.Fatal(err)
	}
	if roleName != "新演员" {
		t.Fatalf("role_name = %q, want 新演员", roleName)
	}
	var lockedSharedCount int64
	if err := db.Gorm.Model(&model.ItemPerson{}).
		Where("item_id = ? AND person_id = ?", item2.ID, pOld.ID).Count(&lockedSharedCount).Error; err != nil {
		t.Fatal(err)
	}
	if lockedSharedCount != 1 {
		t.Fatalf("locked item's shared link changed: count=%d", lockedSharedCount)
	}
	// Locked item must remain untouched.
	var locked model.Item
	if err := db.Gorm.Where("id = ?", item2.ID).First(&locked).Error; err != nil {
		t.Fatal(err)
	}
	if locked.Name != "ABC-123 locked" {
		t.Fatalf("locked item name changed to %q", locked.Name)
	}
	var lockedGenres []model.ItemGenre
	_ = db.Gorm.Where("item_id = ?", item2.ID).Find(&lockedGenres).Error
	if len(lockedGenres) != 1 || lockedGenres[0].Genre != "旧类型" {
		t.Fatalf("locked genres changed: %+v", lockedGenres)
	}

	// Items outside MetaTube-enabled libraries are never scanned.
	var other model.Item
	_ = db.Gorm.Where("id = ?", itemOther.ID).First(&other).Error
	if other.Name != "ABC-123 other" {
		t.Fatalf("non-metatube library item changed: %q", other.Name)
	}
}

func TestOrganizeMetadataSkipsWhenSubstitutionsDisabled(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.EnableSubstitutions = false
	cfg.TitleSubstitutionTable = "ABC-123=XYZ-999"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	lib := model.Library{
		ID: "lib-mt", Name: "Movies", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"]}`, Status: "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "item-1", LibraryID: "lib-mt", Type: "Movie", Name: "ABC-123",
		OriginalName: "ABC-123", ProviderIDsJSON: `{"MetaTube":"javdb:ABC-123"}`, ScanKey: "item-1",
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	stats, err := svc.OrganizeMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Scanned != 1 || stats.Updated != 0 || stats.Skipped != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestOrganizeMetadataPreservesSharedPeopleAndOnlyRewritesMatchedTitles(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "ABC-123=XYZ-999"
	cfg.ActorSubstitutionTable = "A=B"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	libs := []model.Library{
		{ID: "lib-mt", Name: "MT", Kind: "movies", PathsJSON: "[]", MetadataOptionsJSON: `{"metadata_fetchers":["metatube"]}`, Status: "idle"},
		{ID: "lib-tmdb", Name: "TMDB", Kind: "movies", PathsJSON: "[]", MetadataOptionsJSON: `{"metadata_fetchers":["tmdb"]}`, Status: "idle"},
	}
	for i := range libs {
		if err := db.Gorm.Create(&libs[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	items := []model.Item{
		{ID: "dup", LibraryID: "lib-mt", Type: "Movie", Name: "ABC-123 dup", OriginalName: "ABC-123", SortName: "ABC-123 dup", ProviderIDsJSON: `{"MetaTube":"javdb:ABC-123"}`, ScanKey: "dup"},
		{ID: "nomatch", LibraryID: "lib-mt", Type: "Movie", Name: "已翻译标题", OriginalName: "ABC-999", SortName: "已翻译标题", ProviderIDsJSON: `{"MetaTube":"javdb:ABC-999"}`, ScanKey: "nomatch"},
		{ID: "titlelock", LibraryID: "lib-mt", Type: "Movie", Name: "锁定标题", OriginalName: "ABC-123", SortName: "锁定标题", ProviderIDsJSON: `{"MetaTube":"javdb:ABC-124"}`, ScanKey: "titlelock"},
		{ID: "sortlock", LibraryID: "lib-mt", Type: "Movie", Name: "ABC-123 旧标题", OriginalName: "ABC-123", SortName: "锁定排序", ProviderIDsJSON: `{"MetaTube":"javdb:ABC-125"}`, ScanKey: "sortlock"},
		{ID: "tmdb", LibraryID: "lib-tmdb", Type: "Movie", Name: "TMDB 条目", OriginalName: "ABC-123", SortName: "TMDB 条目", ProviderIDsJSON: `{"TMDB":"123"}`, ScanKey: "tmdb"},
	}
	for i := range items {
		if err := db.Gorm.Create(&items[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	locks := []model.ItemMetadataLock{
		{ItemID: "titlelock", LockedFieldsJSON: `["title","people"]`},
		{ItemID: "sortlock", LockedFieldsJSON: `["sort_name"]`},
	}
	for i := range locks {
		if err := db.Gorm.Create(&locks[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	pA := model.Person{ID: "p-a", Name: "A"}
	pB := model.Person{ID: "p-b", Name: "B"}
	for _, p := range []*model.Person{&pA, &pB} {
		if err := db.Gorm.Create(p).Error; err != nil {
			t.Fatal(err)
		}
	}
	links := []model.ItemPerson{
		{ItemID: "dup", PersonID: "p-a", RoleType: "Actor", RoleName: "A"},
		{ItemID: "dup", PersonID: "p-b", RoleType: "Actor", RoleName: "B"},
		{ItemID: "nomatch", PersonID: "p-a", RoleType: "Actor", RoleName: "A"},
		{ItemID: "titlelock", PersonID: "p-a", RoleType: "Actor", RoleName: "A"},
		{ItemID: "sortlock", PersonID: "p-a", RoleType: "Actor", RoleName: "A"},
		{ItemID: "tmdb", PersonID: "p-a", RoleType: "Actor", RoleName: "A"},
	}
	for i := range links {
		if err := db.Gorm.Create(&links[i]).Error; err != nil {
			t.Fatal(err)
		}
	}

	stats, err := svc.OrganizeMetadata(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Failed != 0 || stats.Scanned != 4 || stats.Updated != 3 || stats.Skipped != 1 {
		t.Fatalf("unexpected stats: %+v", stats)
	}

	// A->B with an existing B link keeps exactly one B link; global people untouched.
	var dupLinks []model.ItemPerson
	if err := db.Gorm.Where("item_id = ?", "dup").Find(&dupLinks).Error; err != nil {
		t.Fatal(err)
	}
	if len(dupLinks) != 1 || dupLinks[0].PersonID != "p-b" || dupLinks[0].RoleName != "B" {
		t.Fatalf("dup links = %+v, want single p-b/B link", dupLinks)
	}
	for id, want := range map[string]string{"p-a": "A", "p-b": "B"} {
		var p model.Person
		if err := db.Gorm.Where("id = ?", id).First(&p).Error; err != nil {
			t.Fatalf("global person %s missing: %v", id, err)
		}
		if p.Name != want {
			t.Fatalf("global person %s name = %q, want %q", id, p.Name, want)
		}
	}
	var tmdbLinkCount int64
	if err := db.Gorm.Model(&model.ItemPerson{}).Where("item_id = ? AND person_id = ?", "tmdb", "p-a").Count(&tmdbLinkCount).Error; err != nil {
		t.Fatal(err)
	}
	if tmdbLinkCount != 1 {
		t.Fatalf("TMDB item link was disturbed: count=%d", tmdbLinkCount)
	}
	var lockedLinkCount int64
	if err := db.Gorm.Model(&model.ItemPerson{}).Where("item_id = ? AND person_id = ?", "titlelock", "p-a").Count(&lockedLinkCount).Error; err != nil {
		t.Fatal(err)
	}
	if lockedLinkCount != 1 {
		t.Fatalf("people-locked item link was disturbed: count=%d", lockedLinkCount)
	}

	var nomatch model.Item
	if err := db.Gorm.First(&nomatch, "id = ?", "nomatch").Error; err != nil {
		t.Fatal(err)
	}
	if nomatch.Name != "已翻译标题" || nomatch.SortName != "已翻译标题" {
		t.Fatalf("unmatched title rewritten: name=%q sort=%q", nomatch.Name, nomatch.SortName)
	}
	var titlelock model.Item
	if err := db.Gorm.First(&titlelock, "id = ?", "titlelock").Error; err != nil {
		t.Fatal(err)
	}
	if titlelock.Name != "锁定标题" {
		t.Fatalf("title-locked item rewritten: %q", titlelock.Name)
	}
	var sortlock model.Item
	if err := db.Gorm.First(&sortlock, "id = ?", "sortlock").Error; err != nil {
		t.Fatal(err)
	}
	if sortlock.Name != "XYZ-999 旧标题" || sortlock.SortName != "锁定排序" {
		t.Fatalf("sort-locked item = name:%q sort:%q", sortlock.Name, sortlock.SortName)
	}
	if want := scanner.PinyinInitials(sortlock.Name + " " + sortlock.OriginalName); sortlock.PinyinInitials != want {
		t.Fatalf("sort-locked item pinyin = %q, want %q", sortlock.PinyinInitials, want)
	}
	var tmdb model.Item
	if err := db.Gorm.First(&tmdb, "id = ?", "tmdb").Error; err != nil {
		t.Fatal(err)
	}
	if tmdb.Name != "TMDB 条目" {
		t.Fatalf("TMDB item title changed to %q", tmdb.Name)
	}
}

func TestOrganizeMetadataPreservesTemplateAndTranslationTitle(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "ABC-123=XYZ-999"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	lib := model.Library{
		ID: "lib-mt", Name: "MT", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"]}`, Status: "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "template", LibraryID: "lib-mt", Type: "Movie",
		Name: "[ABC-123] 译名", OriginalName: "ABC-123", SortName: "[ABC-123] 译名",
		ProviderIDsJSON: `{"MetaTube":"javdb:ABC-123"}`, ScanKey: "template",
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	stats, err := svc.OrganizeMetadata(context.Background())
	if err != nil {
		t.Fatalf("OrganizeMetadata: %v", err)
	}
	if stats.Updated != 1 || stats.Failed != 0 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	var got model.Item
	if err := db.Gorm.First(&got, "id = ?", "template").Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "[XYZ-999] 译名" {
		t.Fatalf("template/translation title = %q, want [XYZ-999] 译名", got.Name)
	}
	if want := recomputeOrganizeSortName(got.Name); got.SortName != want {
		t.Fatalf("sort name = %q, want %q", got.SortName, want)
	}
	if got.OriginalName != "ABC-123" {
		t.Fatalf("original name changed: %q", got.OriginalName)
	}
}

func TestOrganizeMetadataReturnsErrorWhenANItemFails(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "ABC-123=XYZ-999"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	lib := model.Library{
		ID: "lib-mt", Name: "MT", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"]}`, Status: "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	badDir := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(badDir, []byte("file"), 0o644); err != nil {
		t.Fatal(err)
	}
	goodDir := t.TempDir()
	items := []model.Item{
		{ID: "fail", LibraryID: "lib-mt", Type: "Movie", Name: "ABC-123 fail", OriginalName: "ABC-123", SortName: "ABC-123 fail", DirPath: badDir, ProviderIDsJSON: `{"MetaTube":"javdb:ABC-124"}`, ScanKey: "fail"},
		{ID: "ok", LibraryID: "lib-mt", Type: "Movie", Name: "ABC-123 ok", OriginalName: "ABC-123", SortName: "ABC-123 ok", DirPath: goodDir, ProviderIDsJSON: `{"MetaTube":"javdb:ABC-125"}`, ScanKey: "ok"},
	}
	for i := range items {
		if err := db.Gorm.Create(&items[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	stats, err := svc.OrganizeMetadataWithOptions(context.Background(), OrganizeOptions{WriteNFO: true}, nil)
	if err == nil {
		t.Fatalf("expected error when NFO write fails, stats=%+v", stats)
	}
	if stats.Scanned != 2 || stats.Updated != 2 || stats.Failed != 1 || len(stats.Errors) != 1 {
		t.Fatalf("unexpected failure stats: %+v", stats)
	}
	if !strings.Contains(err.Error(), "本地整理 1 项失败") || !strings.Contains(err.Error(), "写入 NFO 失败") {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(stats.Errors[0], "写入 NFO 失败") {
		t.Fatalf("unexpected stats errors: %v", stats.Errors)
	}
}

func TestOrganizeMetadataTitleSubstitutionIsIdempotentAndUsesStableBase(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "HD=HD版"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	lib := model.Library{
		ID: "lib-mt", Name: "Movies", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"]}`, Status: "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "idempotent-title", LibraryID: "lib-mt", Type: "Movie",
		Name: "Movie HD", OriginalName: "Movie HD", SortName: "Movie HD",
		ProviderIDsJSON: `{"MetaTube":"javbus:HD-001"}`, ScanKey: "idempotent-title",
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatal(err)
	}

	stats, err := svc.OrganizeMetadata(context.Background())
	if err != nil {
		t.Fatalf("first OrganizeMetadata: %v", err)
	}
	if stats.Scanned != 1 || stats.Updated != 1 || stats.Skipped != 0 {
		t.Fatalf("first stats = %+v", stats)
	}
	readName := func() string {
		t.Helper()
		var got model.Item
		if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
			t.Fatal(err)
		}
		return got.Name
	}
	if got := readName(); got != "Movie HD版" {
		t.Fatalf("first title = %q, want Movie HD版", got)
	}

	stats, err = svc.OrganizeMetadata(context.Background())
	if err != nil {
		t.Fatalf("second OrganizeMetadata: %v", err)
	}
	if stats.Scanned != 1 || stats.Updated != 0 || stats.Skipped != 1 || stats.Failed != 0 {
		t.Fatalf("second stats = %+v, want idempotent skip", stats)
	}
	if got := readName(); got != "Movie HD版" {
		t.Fatalf("second title = %q, want unchanged Movie HD版", got)
	}

	cfg.TitleSubstitutionTable = "HD=HD重制"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatalf("save updated config: %v", err)
	}
	stats, err = svc.OrganizeMetadata(context.Background())
	if err != nil {
		t.Fatalf("third OrganizeMetadata: %v", err)
	}
	if stats.Updated != 1 || stats.Skipped != 0 || stats.Failed != 0 {
		t.Fatalf("third stats = %+v, want recompute from stable base", stats)
	}
	if got := readName(); got != "Movie HD重制" {
		t.Fatalf("third title = %q, want Movie HD重制 from stable base", got)
	}
	stats, err = svc.OrganizeMetadata(context.Background())
	if err != nil || stats.Updated != 0 || stats.Skipped != 1 || stats.Failed != 0 {
		t.Fatalf("fourth stats = %+v err=%v, want idempotent skip", stats, err)
	}
	if got := readName(); got != "Movie HD重制" {
		t.Fatalf("fourth title = %q, want unchanged Movie HD重制", got)
	}
}

func TestFirstScrapeThenOrganizeMetadataDoesNotReapplyTitleSubstitution(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	metaTubeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/movies/javbus/ABC-123" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"provider":"javbus","id":"ABC-123","number":"ABC-123","title":"Movie HD","summary":"summary"}}`))
	}))
	defer metaTubeServer.Close()

	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServerURL = metaTubeServer.URL
	cfg.TranslationMode = TranslationModeDisabled
	cfg.EnableTemplate = false
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "HD=HD版"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	lib := model.Library{
		ID: "lib-mt", Name: "Movies", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"],"metadata_fetcher_order":["metatube"],"image_fetchers":[],"image_fetcher_order":[]}`,
		Status:              "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "scraped-title", LibraryID: "lib-mt", Type: "Movie",
		Name: "Movie HD", OriginalName: "Movie HD", SortName: "Movie HD",
		ProviderIDsJSON: `{"MetaTube":"javbus:ABC-123"}`, ScanKey: "scraped-title",
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	scrapeSvc := scraper.NewService(db)
	if err := scrapeSvc.RegisterMetadataProvider(NewProvider(svc)); err != nil {
		t.Fatal(err)
	}
	outcome, err := scrapeSvc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("ScrapeItem outcome=%q err=%v", outcome, err)
	}
	readTitle := func() string {
		t.Helper()
		var got model.Item
		if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
			t.Fatal(err)
		}
		return got.Name
	}
	if got := readTitle(); got != "Movie HD版" {
		t.Fatalf("scraped title = %q, want Movie HD版", got)
	}

	for run := 1; run <= 2; run++ {
		stats, err := svc.OrganizeMetadata(context.Background())
		if err != nil {
			t.Fatalf("OrganizeMetadata run %d: %v", run, err)
		}
		if stats.Scanned != 1 || stats.Updated != 0 || stats.Skipped != 1 || stats.Failed != 0 {
			t.Fatalf("OrganizeMetadata run %d stats = %+v, want no-op after scrape", run, stats)
		}
		if got := readTitle(); got != "Movie HD版" {
			t.Fatalf("title after OrganizeMetadata run %d = %q, want Movie HD版", run, got)
		}
	}
}

func blockTitleOrganizeStateWrites(t *testing.T, db *database.DB, itemID string) func() {
	t.Helper()
	key := scraper.TitleOrganizeStateKey(itemID)
	if strings.ContainsAny(key, "'\"") {
		t.Fatalf("unexpected quote in title organize state key %q", key)
	}
	suffix := key[strings.LastIndex(key, ".")+1:]
	prefix := fmt.Sprintf("block_title_state_%s", suffix)
	cleanup := func() {
		_ = db.Gorm.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s_insert", prefix)).Error
		_ = db.Gorm.Exec(fmt.Sprintf("DROP TRIGGER IF EXISTS %s_update", prefix)).Error
	}
	for _, stmt := range []string{
		fmt.Sprintf(`CREATE TRIGGER %s_insert BEFORE INSERT ON settings WHEN NEW.key = '%s' BEGIN SELECT RAISE(ABORT, 'forced title state write failure'); END`, prefix, key),
		fmt.Sprintf(`CREATE TRIGGER %s_update BEFORE UPDATE ON settings WHEN NEW.key = '%s' BEGIN SELECT RAISE(ABORT, 'forced title state write failure'); END`, prefix, key),
	} {
		if err := db.Gorm.Exec(stmt).Error; err != nil {
			cleanup()
			t.Fatalf("create title state failure trigger: %v", err)
		}
	}
	t.Cleanup(cleanup)
	return cleanup
}

func TestOrganizeMetadataTitleStateWriteFailureRollsBackAndRetriesCleanly(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "HD=HD版"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	lib := model.Library{
		ID: "lib-mt-rollback", Name: "Movies", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"]}`, Status: "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "organize-title-state-rollback", LibraryID: lib.ID, Type: "Movie",
		Name: "Movie HD", OriginalName: "Movie HD", SortName: "Movie HD",
		ProviderIDsJSON: `{"MetaTube":"javbus:HD-ROLLBACK"}`, ScanKey: "organize-title-state-rollback",
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	cleanup := blockTitleOrganizeStateWrites(t, db, item.ID)
	stats, err := svc.OrganizeMetadata(context.Background())
	if err == nil {
		t.Fatalf("expected organize error when title state write fails, stats=%+v", stats)
	}
	if stats.Failed != 1 || stats.Updated != 0 {
		t.Fatalf("failed organize stats = %+v, want failed=1 updated=0", stats)
	}
	var got model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "Movie HD" {
		t.Fatalf("title update was not rolled back: %q", got.Name)
	}
	if _, found, loadErr := scraper.LoadTitleOrganizeState(db, item.ID); loadErr != nil || found {
		t.Fatalf("title state after rollback found=%v err=%v", found, loadErr)
	}

	cleanup()
	stats, err = svc.OrganizeMetadata(context.Background())
	if err != nil {
		t.Fatalf("retry OrganizeMetadata: %v", err)
	}
	if stats.Updated != 1 || stats.Failed != 0 || stats.Skipped != 0 {
		t.Fatalf("retry stats = %+v", stats)
	}
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "Movie HD版" {
		t.Fatalf("retry title = %q, want Movie HD版", got.Name)
	}
	stats, err = svc.OrganizeMetadata(context.Background())
	if err != nil || stats.Updated != 0 || stats.Skipped != 1 || stats.Failed != 0 {
		t.Fatalf("second retry stats = %+v err=%v, want idempotent skip", stats, err)
	}
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "Movie HD版" {
		t.Fatalf("idempotent retry title = %q, want Movie HD版", got.Name)
	}
}

func TestScrapeTitleStateWriteFailureRollsBackAndRetriesCleanly(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	metaTubeServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/v1/movies/javbus/ABC-ROLLBACK" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(`{"data":{"provider":"javbus","id":"ABC-ROLLBACK","number":"ABC-ROLLBACK","title":"Movie HD","summary":"summary"}}`))
	}))
	defer metaTubeServer.Close()
	cfg := DefaultConfig()
	cfg.Enabled = true
	cfg.ServerURL = metaTubeServer.URL
	cfg.TranslationMode = TranslationModeDisabled
	cfg.EnableTemplate = false
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "HD=HD版"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	lib := model.Library{
		ID: "lib-mt-scrape-rollback", Name: "Movies", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"],"metadata_fetcher_order":["metatube"],"image_fetchers":[],"image_fetcher_order":[]}`,
		Status:              "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "scrape-title-state-rollback", LibraryID: lib.ID, Type: "Movie",
		Name: "Movie HD", OriginalName: "Movie HD", SortName: "Movie HD",
		ProviderIDsJSON: `{"MetaTube":"javbus:ABC-ROLLBACK"}`, ScanKey: "scrape-title-state-rollback",
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	scrapeSvc := scraper.NewService(db)
	if err := scrapeSvc.RegisterMetadataProvider(NewProvider(svc)); err != nil {
		t.Fatalf("register provider: %v", err)
	}
	cleanup := blockTitleOrganizeStateWrites(t, db, item.ID)
	if _, err := scrapeSvc.ScrapeItem(context.Background(), item.ID, true); err == nil {
		t.Fatal("expected scrape error when title state write fails")
	}
	var got model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "Movie HD" {
		t.Fatalf("scrape title update was not rolled back: %q", got.Name)
	}
	if _, found, loadErr := scraper.LoadTitleOrganizeState(db, item.ID); loadErr != nil || found {
		t.Fatalf("scrape title state after rollback found=%v err=%v", found, loadErr)
	}

	cleanup()
	outcome, err := scrapeSvc.ScrapeItem(context.Background(), item.ID, true)
	if err != nil || outcome != "matched" {
		t.Fatalf("retry ScrapeItem outcome=%q err=%v", outcome, err)
	}
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "Movie HD版" {
		t.Fatalf("retry scraped title = %q, want Movie HD版", got.Name)
	}
	for run := 1; run <= 2; run++ {
		stats, err := svc.OrganizeMetadata(context.Background())
		if err != nil {
			t.Fatalf("OrganizeMetadata run %d: %v", run, err)
		}
		if stats.Updated != 0 || stats.Skipped != 1 || stats.Failed != 0 {
			t.Fatalf("OrganizeMetadata run %d stats = %+v, want no-op after scrape retry", run, stats)
		}
		if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
			t.Fatal(err)
		}
		if got.Name != "Movie HD版" {
			t.Fatalf("title after OrganizeMetadata run %d = %q, want Movie HD版", run, got.Name)
		}
	}
}

func TestTitleOrganizeStateReadErrorPropagates(t *testing.T) {
	svc, db := openMetaTubeTestEnv(t)
	cfg := DefaultConfig()
	cfg.EnableSubstitutions = true
	cfg.TitleSubstitutionTable = "HD=HD版"
	if _, err := svc.store.SaveConfig(cfg); err != nil {
		t.Fatalf("save config: %v", err)
	}
	lib := model.Library{
		ID: "lib-mt-read-error", Name: "Movies", Kind: "movies", PathsJSON: "[]",
		MetadataOptionsJSON: `{"metadata_fetchers":["metatube"]}`, Status: "idle",
	}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	item := model.Item{
		ID: "organize-title-state-read-error", LibraryID: lib.ID, Type: "Movie",
		Name: "Movie HD", OriginalName: "Movie HD", SortName: "Movie HD",
		ProviderIDsJSON: `{"MetaTube":"javbus:HD-READ-ERR"}`, ScanKey: "organize-title-state-read-error",
	}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatal(err)
	}
	if _, found, err := scraper.LoadTitleOrganizeState(db, item.ID); err != nil || found {
		t.Fatalf("missing state load found=%v err=%v, want found=false err=nil", found, err)
	}
	key := scraper.TitleOrganizeStateKey(item.ID)
	if err := db.SetSetting(key, "{broken", false); err != nil {
		t.Fatalf("seed corrupt state: %v", err)
	}
	if state, found, err := scraper.LoadTitleOrganizeState(db, item.ID); err == nil || found {
		t.Fatalf("corrupt state load state=%+v found=%v err=%v, want error", state, found, err)
	}
	stats, err := svc.OrganizeMetadata(context.Background())
	if err == nil {
		t.Fatalf("expected organize error on corrupt title state, stats=%+v", stats)
	}
	if stats.Failed != 1 || stats.Updated != 0 {
		t.Fatalf("read-error organize stats = %+v, want failed=1 updated=0", stats)
	}
	var got model.Item
	if err := db.Gorm.Where("id = ?", item.ID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "Movie HD" {
		t.Fatalf("corrupt state caused title update: %q", got.Name)
	}
}
