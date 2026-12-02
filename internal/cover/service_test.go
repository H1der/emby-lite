package cover

import (
	"context"
	stdimg "image"
	"image/color"
	"image/jpeg"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	imgpipe "emby-lite/internal/image"
	"emby-lite/internal/model"
	"emby-lite/internal/scanner"
)

func writeFakeJPEG(t *testing.T, path string, w, h int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	im := stdimg.NewRGBA(stdimg.Rect(0, 0, w, h))
	im.SetRGBA(0, 0, color.RGBA{R: 120, G: 180, B: 220, A: 255})
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create %s: %v", path, err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, im, &jpeg.Options{Quality: 80}); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
}

func TestExtractLibraryCoversPriorityAndPropagation(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "test.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer db.Close()

	now := time.Now().UTC()
	// 0. Default library has embedded/screen_grabber disabled -> ExtractLibraryCovers must reject instead of running on every file.
	defaultLib := model.Library{ID: "lib-default", Name: "Default Movies", Kind: "movies", PathsJSON: `["/media/def"]`, CreatedAt: now, UpdatedAt: now}
	db.Gorm.Create(&defaultLib)

	opts := model.DefaultLibraryMetadataOptions()
	opts.ImageFetchers = []string{model.FetcherLocalImages, model.FetcherTMDB, model.FetcherEmbedded, model.FetcherScreenGrabber}
	lib := model.Library{
		ID:                  "lib-home",
		Name:                "Home Videos",
		Kind:                "mixed",
		PathsJSON:           `["/media"]`,
		MetadataOptionsJSON: model.EncodeMetadataOptions(opts),
		CreatedAt:           now,
		UpdatedAt:           now,
	}
	db.Gorm.Create(&lib)

	// 1. Movie with NO cover (local file) -> should be extracted
	m1Path := filepath.Join(tmp, "m1.mkv")
	_ = os.WriteFile(m1Path, []byte("video"), 0o644)
	m1 := model.Item{ID: "mov-no-cover", LibraryID: lib.ID, Type: "Movie", Name: "Home Clip", ScanKey: "sk-m1", AddedAt: now}
	if err := db.Gorm.Create(&m1).Error; err != nil {
		t.Fatalf("create m1: %v", err)
	}
	db.Gorm.Create(&model.MediaSource{ID: "ms-m1", ItemID: m1.ID, SourceType: "local", Path: m1Path, Container: "mkv", DurationSecs: 120})

	// 2. Movie with existing LOCAL cover -> must be skipped even on force=true
	m2Path := filepath.Join(tmp, "m2.mkv")
	_ = os.WriteFile(m2Path, []byte("video"), 0o644)
	m2 := model.Item{ID: "mov-local", LibraryID: lib.ID, Type: "Movie", Name: "Has Local Poster", ScanKey: "sk-m2", AddedAt: now}
	if err := db.Gorm.Create(&m2).Error; err != nil {
		t.Fatalf("create m2: %v", err)
	}
	db.Gorm.Create(&model.MediaSource{ID: "ms-m2", ItemID: m2.ID, SourceType: "local", Path: m2Path, Container: "mkv"})
	db.Gorm.Create(&model.ItemImage{ID: scanner.StableID("img", m2.ID+"|Primary|0"), ItemID: m2.ID, Kind: "Primary", IndexNum: 0, SourceType: "local", SourceRef: "/media/poster.jpg", Tag: "localtag"})

	// 3. Movie with REMOTE TMDB cover -> must NOT be overwritten
	m3Path := filepath.Join(tmp, "m3.mkv")
	_ = os.WriteFile(m3Path, []byte("video"), 0o644)
	m3 := model.Item{ID: "mov-remote", LibraryID: lib.ID, Type: "Movie", Name: "Has TMDB Poster", ScanKey: "sk-m3", AddedAt: now}
	if err := db.Gorm.Create(&m3).Error; err != nil {
		t.Fatalf("create m3: %v", err)
	}
	db.Gorm.Create(&model.MediaSource{ID: "ms-m3", ItemID: m3.ID, SourceType: "local", Path: m3Path, Container: "mkv"})
	db.Gorm.Create(&model.ItemImage{ID: scanner.StableID("img", m3.ID+"|Primary|0"), ItemID: m3.ID, Kind: "Primary", IndexNum: 0, SourceType: "remote", SourceRef: "https://image.tmdb.org/p.jpg", Tag: "remotetag"})

	// 4. Movie with STRM source -> must be skipped
	m4 := model.Item{ID: "mov-strm", LibraryID: lib.ID, Type: "Movie", Name: "STRM Only", ScanKey: "sk-m4", AddedAt: now}
	if err := db.Gorm.Create(&m4).Error; err != nil {
		t.Fatalf("create m4: %v", err)
	}
	db.Gorm.Create(&model.MediaSource{ID: "ms-m4", ItemID: m4.ID, SourceType: "strm", Path: "/media/a.strm", StrmURL: "https://cdn.example.com/a.mkv"})

	// 5. Unscraped Series -> Season -> Episode (local) -> Episode gets grabbed, Series & Season inherit extracted cover
	ser := model.Item{ID: "ser-1", LibraryID: lib.ID, Type: "Series", Name: "Travel Vlog", IsFolder: true, ScanKey: "sk-ser-1", AddedAt: now}
	sea := model.Item{ID: "sea-1", LibraryID: lib.ID, ParentID: ser.ID, SeriesID: ser.ID, Type: "Season", Name: "Season 1", SeasonNum: 1, IsFolder: true, ScanKey: "sk-sea-1", AddedAt: now}
	ep := model.Item{ID: "ep-1", LibraryID: lib.ID, ParentID: sea.ID, SeriesID: ser.ID, SeasonID: sea.ID, Type: "Episode", Name: "Day 1", SeasonNum: 1, EpisodeNum: 1, ScanKey: "sk-ep-1", AddedAt: now}
	if err := db.Gorm.Create(&ser).Error; err != nil {
		t.Fatalf("create ser: %v", err)
	}
	if err := db.Gorm.Create(&sea).Error; err != nil {
		t.Fatalf("create sea: %v", err)
	}
	if err := db.Gorm.Create(&ep).Error; err != nil {
		t.Fatalf("create ep: %v", err)
	}
	epPath := filepath.Join(tmp, "ep1.mp4")
	_ = os.WriteFile(epPath, []byte("video"), 0o644)
	db.Gorm.Create(&model.MediaSource{ID: "ms-ep1", ItemID: ep.ID, SourceType: "local", Path: epPath, Container: "mp4", DurationSecs: 300})

	svc := NewService(db, nil, tmp, true)
	calledIDs := map[string]int{}
	var seenOrder []string
	svc.extractFn = func(_ context.Context, _ string, outDir, itemID string, _ bool, _ float64, _, _ string, _ map[string]bool, providerOrder []string) ([]imgpipe.ExtractedImage, error) {
		calledIDs[itemID]++
		seenOrder = append([]string(nil), providerOrder...)
		out := filepath.Join(outDir, itemID+"_primary.jpg")
		writeFakeJPEG(t, out, 1280, 720)
		method := "screen_grab"
		if itemID == m1.ID {
			method = "embedded_attachment"
		}
		return []imgpipe.ExtractedImage{{
			Kind:   "Primary",
			Path:   out,
			Ext:    ".jpg",
			Width:  1280,
			Height: 720,
			Method: method,
		}}, nil
	}

	// Library with default options (neither embedded nor screen_grabber enabled) must not run extraction.
	if _, err := svc.ExtractLibraryCovers(context.Background(), defaultLib.ID, false, nil); err == nil {
		t.Fatalf("expected error when library has no cover extractors enabled")
	}

	stats, err := svc.ExtractLibraryCovers(context.Background(), lib.ID, false, nil)
	if err != nil {
		t.Fatalf("ExtractLibraryCovers failed: %v", err)
	}
	if len(seenOrder) != 2 || seenOrder[0] != model.FetcherEmbedded || seenOrder[1] != model.FetcherScreenGrabber {
		t.Fatalf("expected providerOrder [embedded screen_grabber], got %v", seenOrder)
	}
	if stats.Extracted != 2 || stats.Embedded != 1 || stats.Grabbed != 1 || stats.Propagated != 2 || stats.Skipped != 3 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
	if calledIDs[m1.ID] != 1 || calledIDs[ep.ID] != 1 {
		t.Fatalf("expected extraction for m1 and ep, got %+v", calledIDs)
	}
	if calledIDs[m2.ID] != 0 || calledIDs[m3.ID] != 0 || calledIDs[m4.ID] != 0 {
		t.Fatalf("higher-priority or strm items must not be extracted: %+v", calledIDs)
	}

	// Verify DB rows & dimensions & propagation
	for _, id := range []string{m1.ID, ep.ID, ser.ID, sea.ID} {
		var img model.ItemImage
		if err := db.Gorm.Where("item_id = ? AND kind = ?", id, "Primary").First(&img).Error; err != nil {
			t.Fatalf("expected extracted Primary image for %s: %v", id, err)
		}
		if img.SourceType != "extracted" || img.Width != 1280 || img.Height != 720 {
			t.Fatalf("unexpected image row for %s: %+v", id, img)
		}
	}

	// Running again without force should skip everything (idempotent)
	stats2, err := svc.ExtractLibraryCovers(context.Background(), lib.ID, false, nil)
	if err != nil {
		t.Fatalf("second run failed: %v", err)
	}
	if stats2.Candidates != 0 || stats2.Extracted != 0 {
		t.Fatalf("expected 0 candidates on idempotent second run, got %+v", stats2)
	}

	// Running with force=true re-extracts extracted items, still preserves local and remote!
	stats3, err := svc.ExtractLibraryCovers(context.Background(), lib.ID, true, nil)
	if err != nil {
		t.Fatalf("force run failed: %v", err)
	}
	if stats3.Candidates != 2 || calledIDs[m2.ID] != 0 || calledIDs[m3.ID] != 0 {
		t.Fatalf("force run must only re-extract missing/extracted items, got stats=%+v calls=%+v", stats3, calledIDs)
	}
}
