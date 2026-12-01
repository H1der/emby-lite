package scanner

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestRescanRefreshesAddedAtWhenVideoChanges(t *testing.T) {
	db := openTestScannerDB(t)
	root := filepath.Join(t.TempDir(), "movies")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}

	video := filepath.Join(root, "Inception (2010).strm")
	if err := os.WriteFile(video, []byte("https://example.com/inception.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1600000000, 0).UTC()
	if err := os.Chtimes(video, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-added-at", Name: "电影", Kind: "movies", PathsJSON: string(pathsJSON)}
	if err := db.Gorm.Select("*").Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewService(db, nil)
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("initial scan failed: %v", err)
	}

	var movie model.Item
	if err := db.Read().Where("library_id = ? AND type = 'Movie'", lib.ID).First(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if !movie.AddedAt.Equal(oldTime) {
		t.Fatalf("initial AddedAt = %v, want %v", movie.AddedAt, oldTime)
	}

	// A sidecar-only change must not rewrite the video's AddedAt.
	nfo := filepath.Join(root, "movie.nfo")
	if err := os.WriteFile(nfo, []byte(`<movie><title>盗梦空间</title></movie>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("NFO rescan failed: %v", err)
	}
	if err := db.Read().Where("id = ?", movie.ID).First(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if !movie.AddedAt.Equal(oldTime) {
		t.Fatalf("AddedAt changed after NFO-only update: got %v, want %v", movie.AddedAt, oldTime)
	}

	// Replacing/changing the video file should refresh AddedAt to its new mtime.
	newTime := oldTime.Add(24 * time.Hour)
	if err := os.Chtimes(video, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("video rescan failed: %v", err)
	}
	if err := db.Read().Where("id = ?", movie.ID).First(&movie).Error; err != nil {
		t.Fatal(err)
	}
	if !movie.AddedAt.Equal(newTime) {
		t.Fatalf("AddedAt after video change = %v, want %v", movie.AddedAt, newTime)
	}
}

func TestRescanRefreshesEpisodeAddedAtWhenVideoChanges(t *testing.T) {
	db := openTestScannerDB(t)
	root := filepath.Join(t.TempDir(), "tv")
	seriesDir := filepath.Join(root, "三体")
	seasonDir := filepath.Join(seriesDir, "Season 01")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "tvshow.nfo"), []byte(`<tvshow><title>三体</title><year>2023</year></tvshow>`), 0o644); err != nil {
		t.Fatal(err)
	}

	video := filepath.Join(seasonDir, "ThreeBody.S01E01.strm")
	if err := os.WriteFile(video, []byte("https://example.com/s01e01.mkv\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Unix(1600000000, 0).UTC()
	if err := os.Chtimes(video, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	pathsJSON, _ := json.Marshal([]string{root})
	lib := model.Library{ID: "lib-episode-added-at", Name: "剧集", Kind: "tvshows", PathsJSON: string(pathsJSON)}
	if err := db.Gorm.Select("*").Create(&lib).Error; err != nil {
		t.Fatal(err)
	}

	svc := NewService(db, nil)
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("initial scan failed: %v", err)
	}

	var episode model.Item
	if err := db.Read().Where("library_id = ? AND type = 'Episode'", lib.ID).First(&episode).Error; err != nil {
		t.Fatal(err)
	}
	if !episode.AddedAt.Equal(oldTime) {
		t.Fatalf("initial AddedAt = %v, want %v", episode.AddedAt, oldTime)
	}

	newTime := oldTime.Add(24 * time.Hour)
	if err := os.Chtimes(video, newTime, newTime); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.ScanLibrary(context.Background(), lib.ID); err != nil {
		t.Fatalf("video rescan failed: %v", err)
	}
	if err := db.Read().Where("id = ?", episode.ID).First(&episode).Error; err != nil {
		t.Fatal(err)
	}
	if !episode.AddedAt.Equal(newTime) {
		t.Fatalf("AddedAt after video change = %v, want %v", episode.AddedAt, newTime)
	}
}
