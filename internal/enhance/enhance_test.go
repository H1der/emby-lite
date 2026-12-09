package enhance_test

import (
	"context"
	"encoding/json"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/discovery"
	"emby-lite/internal/enhance"
	"emby-lite/internal/logging"
	"emby-lite/internal/model"
)

func openTestDB(t *testing.T) *database.DB {
	t.Helper()
	dir := t.TempDir()
	db, err := database.Open(&config.Config{
		Database: config.DatabaseConfig{
			Type:       "sqlite",
			SQLitePath: filepath.Join(dir, "test.db"),
		},
	})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestConfigNormalizeAndHelpers(t *testing.T) {
	db := openTestDB(t)
	svc := enhance.NewService(db)
	cfg := svc.GetConfig()
	if cfg.EnableDeepDelete {
		t.Fatal("EnableDeepDelete must default to false")
	}

	saved, err := svc.SaveConfig(enhance.Config{
		HidePersonNoImage:      true,
		HidePersonPreference:   []string{"actor_only", "invalid", "no_image"},
		SearchScope:            []string{"movie", "collection", "invalid"},
		MergeMoviesScope:       "FolderScope",
		MergeSeriesScope:       "GlobalScope",
		DeepDeleteAllowedPaths: []string{" /a/b ", "/a/b", ""},
	})
	if err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}
	if !saved.HideNoImage() || !saved.HideNonActors() {
		t.Fatalf("expected both HideNoImage and HideNonActors true")
	}
	if saved.MergeMoviesScope != "folder" || saved.MergeSeriesScope != "global" {
		t.Fatalf("unexpected merge scopes: %+v", saved)
	}
	if len(saved.SearchScope) != 2 || saved.SearchScope[0] != "Movie" || saved.SearchScope[1] != "BoxSet" {
		t.Fatalf("unexpected SearchScope: %v", saved.SearchScope)
	}
	if len(saved.DeepDeleteAllowedPaths) != 1 || saved.DeepDeleteAllowedPaths[0] != "/a/b" {
		t.Fatalf("unexpected DeepDeleteAllowedPaths: %v", saved.DeepDeleteAllowedPaths)
	}
}

func TestDeepDeleteWhitelistAndEscapeProtection(t *testing.T) {
	db := openTestDB(t)
	svc := enhance.NewService(db)

	libRoot := filepath.Join(t.TempDir(), "movies")
	outsideDir := filepath.Join(t.TempDir(), "outside")
	movieDir := filepath.Join(libRoot, "Inception (2010)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mediaFile := filepath.Join(movieDir, "Inception.mkv")
	nfoFile := filepath.Join(movieDir, "Inception.nfo")
	miFile := filepath.Join(movieDir, "Inception-mediainfo.json")
	outsideSecret := filepath.Join(outsideDir, "secret.mkv")
	for _, p := range []string{mediaFile, nfoFile, miFile, outsideSecret} {
		if err := os.WriteFile(p, []byte("data"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Create a .strm inside movieDir pointing to outsideSecret (must NOT delete outsideSecret!)
	strmFile := filepath.Join(movieDir, "Inception.strm")
	if err := os.WriteFile(strmFile, []byte(outsideSecret+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{libRoot})
	db.Gorm.Create(&model.Library{ID: "lib1", Name: "Movies", Kind: "movies", PathsJSON: string(pathsJSON)})
	db.Gorm.Create(&model.Item{ID: "m1", LibraryID: "lib1", Type: "Movie", Name: "Inception", DirPath: movieDir, ScanKey: "sk1", AddedAt: time.Now()})
	db.Gorm.Create(&model.MediaSource{ID: "ms1", ItemID: "m1", SourceType: "local", Path: mediaFile})
	db.Gorm.Create(&model.MediaSource{ID: "ms2", ItemID: "m1", SourceType: "strm", Path: strmFile, StrmURL: outsideSecret})

	// Must fail when disabled.
	if _, err := svc.DeepDeleteItem(context.Background(), "m1", true); err != enhance.ErrDeepDeleteDisabled {
		t.Fatalf("expected ErrDeepDeleteDisabled, got %v", err)
	}

	// Enable DeepDelete and run.
	cfg := svc.GetConfig()
	cfg.EnableDeepDelete = true
	if _, err := svc.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}
	rep, err := svc.DeepDeleteItem(context.Background(), "m1", true)
	if err != nil {
		t.Fatalf("DeepDeleteItem: %v", err)
	}
	if rep.SoftDeletedItems != 1 {
		t.Fatalf("expected 1 soft-deleted item, got %d", rep.SoftDeletedItems)
	}
	// Approved files deleted, empty movieDir pruned, libRoot preserved, outsideSecret preserved & rejected.
	for _, gone := range []string{mediaFile, nfoFile, miFile, strmFile, movieDir} {
		if _, err := os.Stat(gone); !os.IsNotExist(err) {
			t.Fatalf("expected %s to be deleted", gone)
		}
	}
	if _, err := os.Stat(libRoot); err != nil {
		t.Fatalf("library root must NOT be deleted: %v", err)
	}
	if _, err := os.Stat(outsideSecret); err != nil {
		t.Fatalf("outside file must NOT be deleted: %v", err)
	}
	if len(rep.RejectedPaths) == 0 {
		t.Fatalf("expected outside path in RejectedPaths, got %+v", rep)
	}
}

func TestMaintainDatabase(t *testing.T) {
	db := openTestDB(t)
	svc := enhance.NewService(db)
	cfg := svc.GetConfig()
	cfg.EnablePinyinSortName = true
	if _, err := svc.SaveConfig(cfg); err != nil {
		t.Fatal(err)
	}

	validImg := filepath.Join(t.TempDir(), "poster.jpg")
	if err := os.WriteFile(validImg, []byte("jpg"), 0o644); err != nil {
		t.Fatal(err)
	}
	missingImg := filepath.Join(t.TempDir(), "gone.jpg")

	db.Gorm.Create(&model.Library{ID: "lib1", Name: "Movies", Kind: "movies", PathsJSON: "[]"})
	db.Gorm.Create(&model.Item{
		ID:        "i1",
		LibraryID: "lib1",
		Type:      "Movie",
		Name:      "星际穿越",
		SortName:  "星际穿越",
		ScanKey:   "sk-i1",
		AddedAt:   time.Now(),
	})
	db.Gorm.Create(&model.ItemImage{ID: "img-ok", ItemID: "i1", Kind: "Primary", SourceType: "local", SourceRef: validImg, Tag: "t1"})
	db.Gorm.Create(&model.ItemImage{ID: "img-bad", ItemID: "i1", Kind: "Backdrop", SourceType: "local", SourceRef: missingImg, Tag: "t2"})

	// Two duplicate Person rows with same TMDBID
	db.Gorm.Create(&model.Person{ID: "p-no-thumb", Name: "Nolan", TMDBID: "525", ThumbPath: ""})
	db.Gorm.Create(&model.Person{ID: "p-with-thumb", Name: "Christopher Nolan", TMDBID: "525", ThumbPath: "/thumb.jpg"})
	db.Gorm.Create(&model.ItemPerson{ItemID: "i1", PersonID: "p-no-thumb", RoleType: "Director"})

	rep, err := svc.MaintainDatabase(context.Background(), nil)
	if err != nil {
		t.Fatalf("MaintainDatabase: %v", err)
	}
	if rep.SortNamesUpdated != 1 {
		t.Fatalf("expected 1 sort name updated, got %+v", rep)
	}
	if rep.BrokenImagesRemoved != 1 {
		t.Fatalf("expected 1 broken image removed, got %+v", rep)
	}
	if rep.DuplicatePeopleGroups != 1 || rep.DuplicatePeopleRemoved != 1 {
		t.Fatalf("expected 1 duplicate person group merged, got %+v", rep)
	}

	var it model.Item
	db.Gorm.First(&it, "id = ?", "i1")
	if it.SortName != "xjcy" {
		t.Fatalf("expected pinyin SortName 'xjcy', got %q", it.SortName)
	}

	var links []model.ItemPerson
	db.Gorm.Where("item_id = ?", "i1").Find(&links)
	if len(links) != 1 || links[0].PersonID != "p-with-thumb" {
		t.Fatalf("expected ItemPerson reparented to primary p-with-thumb, got %+v", links)
	}
}

func TestCrossLibraryPeerIsolationAndDisplayHelpers(t *testing.T) {
	db := openTestDB(t)
	db.Gorm.Create(&model.Library{ID: "libA", Name: "4K", Kind: "movies", PathsJSON: "[]"})
	db.Gorm.Create(&model.Library{ID: "libB", Name: "1080p", Kind: "movies", PathsJSON: "[]"})
	db.Gorm.Create(&model.Library{ID: "libSecret", Name: "Private", Kind: "movies", PathsJSON: "[]"})

	mA := model.Item{ID: "mA", LibraryID: "libA", Type: "Movie", Name: "Dune", ProviderIDsJSON: `{"Tmdb":"438631"}`, ScanKey: "a", AddedAt: time.Now()}
	mB := model.Item{ID: "mB", LibraryID: "libB", Type: "Movie", Name: "Dune", ProviderIDsJSON: `{"Tmdb":"438631"}`, ScanKey: "b", AddedAt: time.Now()}
	mSecret := model.Item{ID: "mS", LibraryID: "libSecret", Type: "Movie", Name: "Dune", ProviderIDsJSON: `{"Tmdb":"438631"}`, ScanKey: "s", AddedAt: time.Now()}
	db.Gorm.Create(&mA)
	db.Gorm.Create(&mB)
	db.Gorm.Create(&mSecret)

	// User with access to libA + libB only: must see mB, must NOT see mSecret.
	peers := enhance.FindCrossLibraryPeerIDs(db, []string{"libA", "libB"}, &mA)
	if len(peers) != 1 || peers[0] != "mB" {
		t.Fatalf("expected only [mB], got %v", peers)
	}
	// Restricted user with libA only: must see NO peers.
	peersRestricted := enhance.FindCrossLibraryPeerIDs(db, []string{"libA"}, &mA)
	if len(peersRestricted) != 0 {
		t.Fatalf("restricted user leaked cross-library peer: %v", peersRestricted)
	}

	// Beautify MediaSource Name
	ms := map[string]any{
		"Name":         "Dune.2021.mkv",
		"Bitrate":      int64(82_400_000),
		"RunTimeTicks": int64(3600 * 10_000_000),
		"MediaStreams": []map[string]any{
			{
				"Type":                 "Video",
				"Width":                3840,
				"Height":               2160,
				"ExtendedVideoType":    "DolbyVision",
				"ExtendedVideoSubType": "DoviProfile76",
			},
			{"Type": "Subtitle", "Index": 2},
			{"Type": "Audio", "Index": 1},
		},
	}
	if got := enhance.FormatBeautifiedMediaSourceName(ms); got != "4K DV P7 - 82 Mbps" {
		t.Fatalf("unexpected beautified name: %q", got)
	}

	// Append Intro Marker Cards
	enhance.AppendIntroMarkerCards(ms, &model.IntroMarker{
		IntroStartTicks:   30 * 10_000_000,
		IntroEndTicks:     120 * 10_000_000,
		CreditsStartTicks: 3400 * 10_000_000,
	}, 0)
	streams := ms["MediaStreams"].([]map[string]any)
	if len(streams) != 5 {
		t.Fatalf("expected 5 streams after intro/credits cards, got %d", len(streams))
	}
	// Check display order: Video -> Audio -> Attachment(片头) -> Attachment(片尾) -> Subtitle
	if streams[0]["Type"] != "Video" || streams[1]["Type"] != "Audio" ||
		streams[2]["DisplayTitle"] != "片头" || streams[3]["DisplayTitle"] != "片尾" ||
		streams[4]["Type"] != "Subtitle" {
		t.Fatalf("unexpected stream order: %+v", streams)
	}
	if streams[2]["Title"] != "00:00:30 - 00:02:00" {
		t.Fatalf("unexpected intro range: %v", streams[2]["Title"])
	}
	for _, cardIdx := range []int{2, 3} {
		card := streams[cardIdx]
		if card["Index"] != -1 {
			t.Fatalf("card[%d] Index = %v, want -1", cardIdx, card["Index"])
		}
		if card["Protocol"] != "File" {
			t.Fatalf("card[%d] Protocol = %v, want File", cardIdx, card["Protocol"])
		}
		for _, flag := range []string{
			"IsDefault",
			"IsForced",
			"IsExternal",
			"IsExternalUrl",
			"IsInterlaced",
			"IsHearingImpaired",
			"IsTextSubtitleStream",
			"SupportsExternalStream",
		} {
			v, ok := card[flag].(bool)
			if !ok || v {
				t.Fatalf("card[%d] %s = %#v, want bool false", cardIdx, flag, card[flag])
			}
		}
	}
}

func TestLoggingRingBufferAndDiscovery(t *testing.T) {
	db := openTestDB(t)
	mgr := logging.NewManager(db)
	logger := slog.New(mgr.WrapHandler(nil))

	logger.Info("ignored http", "source", "HttpClient")
	logger.Info("ignored session", "source", "SessionsService-123")
	logger.Info("first kept", "source", "Scanner")
	logger.Info("second kept", "source", "Scanner")

	entries := mgr.Entries(nil, 100)
	if len(entries) != 2 || entries[0].Message != "first kept" || entries[1].Message != "second kept" {
		t.Fatalf("unexpected log entries: %+v", entries)
	}
	rev := true
	text := mgr.RenderText(&rev, 100)
	if !strings.HasPrefix(strings.Split(text, "\n")[0], entries[1].Timestamp) || !strings.Contains(strings.Split(text, "\n")[0], "second kept") {
		t.Fatalf("expected newest-first reversed log text, got:\n%s", text)
	}

	// UDP Discovery test on ephemeral port
	customAddr := "http://192.168.1.99:8096"
	resp := discovery.NewResponder("127.0.0.1:0", "8096", func() (string, string, string) {
		return "srv-123", "MyEmby", customAddr
	})
	if err := resp.Start(); err != nil {
		t.Fatalf("discovery start: %v", err)
	}
	defer resp.Stop()

	conn, err := net.Dial("udp4", resp.LocalAddr())
	if err != nil {
		t.Fatalf("dial udp: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := conn.Write([]byte(discovery.EmbyProbeMessage)); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 1024)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("read discovery reply: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal(buf[:n], &payload); err != nil {
		t.Fatalf("unmarshal reply: %v", err)
	}
	if payload["Address"] != customAddr || payload["Id"] != "srv-123" || payload["Name"] != "MyEmby" {
		t.Fatalf("unexpected discovery payload: %+v", payload)
	}

	// BLOCKED mode
	customAddr = "BLOCKED"
	if _, ok := resp.BuildResponse(); ok {
		t.Fatal("expected BLOCKED discovery to suppress response")
	}
}
