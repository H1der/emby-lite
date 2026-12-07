package mediainfo

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
)

func openTestDB(t *testing.T) *database.DB {
	t.Helper()
	db, err := database.Open(&config.Config{
		Database: config.DatabaseConfig{
			Type:       "sqlite",
			SQLitePath: filepath.Join(t.TempDir(), "test.db"),
		},
	})
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestParseRealMediaInfoKeeperExampleFile(t *testing.T) {
	examplePath := filepath.Join("..", "..", "..", "MediaInfoKeeper", "Docs", "example-疯狂动物城 (2016) - 1080p-mediainfo.json.txt")
	raw, err := os.ReadFile(examplePath)
	if err != nil {
		t.Skipf("MediaInfoKeeper reference example not present at %s: %v", examplePath, err)
	}

	docs, err := ParseDocuments(raw)
	if err != nil {
		t.Fatalf("ParseDocuments failed: %v", err)
	}
	if len(docs) != 1 || docs[0].MediaSourceInfo == nil {
		t.Fatalf("expected 1 MediaSourceInfo doc, got %d", len(docs))
	}

	res := docs[0].ToProbeResult()
	if res == nil {
		t.Fatalf("ToProbeResult returned nil")
	}
	if res.Container != "mkv" || res.Width != 1920 || res.Height != 804 || res.VideoCodec != "hevc" {
		t.Fatalf("unexpected converted result: %+v", res)
	}
	if res.FileSize != 6001850450 {
		t.Fatalf("expected file size 6001850450, got %d", res.FileSize)
	}
	if len(res.Streams) < 3 {
		t.Fatalf("expected >= 3 streams, got %d", len(res.Streams))
	}
	if res.Streams[0].BitDepth != 10 || res.Streams[0].Profile != "Main 10" {
		t.Fatalf("expected preserved rich video fields, got %+v", res.Streams[0])
	}
	if res.Streams[1].ChannelLayout != "5.1" || res.Streams[1].SampleRate != 48000 {
		t.Fatalf("expected preserved audio fields, got %+v", res.Streams[1])
	}
}

func TestPathTemplatesAndReadWriteDelete(t *testing.T) {
	tmp := t.TempDir()
	mediaFile := filepath.Join(tmp, "movies", "Zootopia (2016)", "Zootopia (2016) - 1080p.strm")

	in := PathInput{
		MediaPath: mediaFile,
		ItemType:  "Movie",
		TMDBID:    "269149",
	}

	// Empty template -> beside media file
	beside := ResolvePath(in, "")
	if beside != filepath.Join(filepath.Dir(mediaFile), "Zootopia (2016) - 1080p-mediainfo.json") {
		t.Fatalf("unexpected beside path: %s", beside)
	}

	// Fixed root -> flat under root
	fixedRoot := filepath.Join(tmp, "data", "mediainfo")
	flat := ResolvePath(in, fixedRoot)
	if flat != filepath.Join(fixedRoot, "Zootopia (2016) - 1080p-mediainfo.json") {
		t.Fatalf("unexpected fixed root path: %s", flat)
	}

	// Token template -> expands {type}/{tmdbId}/{fileNameWithoutExtension}
	tmpl := filepath.Join(tmp, "custom", "{type}", "{tmdbId}")
	expanded := ResolvePath(in, tmpl)
	if expanded != filepath.Join(tmp, "custom", "movie", "269149", "Zootopia (2016) - 1080p-mediainfo.json") {
		t.Fatalf("unexpected expanded template path: %s", expanded)
	}

	// Write -> Read round-trip
	doc := FromProbeResult(&model.MediaSource{
		SourceType: "strm",
		Path:       mediaFile,
		FileSize:   123456789,
	}, &nativeprobe.Result{
		Container:    "mkv",
		DurationSecs: 3600,
		Bitrate:      8000000,
		Streams: []nativeprobe.StreamInfo{
			{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160, BitDepth: 10, ExtendedVideoType: "DolbyVision", ExtendedVideoSubType: "DoviProfile81"},
			{Type: "Audio", Codec: "eac3", Channels: 6, ChannelLayout: "5.1", Language: "chi"},
		},
		Chapters: []nativeprobe.ChapterInfo{
			{StartSecs: 0, Title: "OP"},
			{StartSecs: 90, Title: "Main"},
		},
	})

	dataDir := filepath.Join(tmp, "data")
	writtenPath, usedFB, err := WriteDocument(in, doc, tmpl, dataDir)
	if err != nil {
		t.Fatalf("WriteDocument: %v", err)
	}
	if usedFB || writtenPath != expanded {
		t.Fatalf("expected direct write to %s, got %s (fb=%v)", expanded, writtenPath, usedFB)
	}

	loaded, foundPath, err := ReadDocument(in, tmpl, dataDir)
	if err != nil || foundPath != writtenPath {
		t.Fatalf("ReadDocument failed: err=%v path=%s", err, foundPath)
	}
	roundTrip := loaded.ToProbeResult()
	if roundTrip.Width != 3840 || roundTrip.HDRType != "DOVI" || len(roundTrip.Chapters) != 2 {
		t.Fatalf("unexpected round-trip probe result: %+v", roundTrip)
	}

	deleted := DeleteDocument(in, tmpl, dataDir)
	if len(deleted) != 1 {
		t.Fatalf("expected 1 deleted file, got %v", deleted)
	}
}

func TestExportRestoreAndNextEpisodePrefetch(t *testing.T) {
	db := openTestDB(t)
	dataDir := t.TempDir()
	svc := NewService(db, nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: false}), dataDir)
	defer svc.Close()
	svc.SetPrefetchDelayForTesting(50 * time.Millisecond)

	now := time.Now().UTC()
	lib := model.Library{ID: "lib1", Name: "TV", Kind: "tvshows", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	db.Gorm.Create(&lib)

	ep1Path := filepath.Join(dataDir, "media", "S01E01.strm")
	ep2Path := filepath.Join(dataDir, "media", "S01E02.strm")

	ep1 := model.Item{ID: "ep1", LibraryID: "lib1", SeriesID: "ser1", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep1", AddedAt: now}
	ep2 := model.Item{ID: "ep2", LibraryID: "lib1", SeriesID: "ser1", Type: "Episode", Name: "E2", SeasonNum: 1, EpisodeNum: 2, ScanKey: "ep2", AddedAt: now}
	db.Gorm.Create(&ep1)
	db.Gorm.Create(&ep2)

	src1 := model.MediaSource{
		ID: "src1", ItemID: "ep1", SourceType: "strm", Path: ep1Path, Container: "mkv",
		Width: 1920, Height: 1080, VideoCodec: "hevc", DurationSecs: 2400, Bitrate: 5000000,
		ProbeJSON: `[{"Type":"Video","Index":0,"Codec":"hevc","Width":1920,"Height":1080}]`,
	}
	src2 := model.MediaSource{
		ID: "src2", ItemID: "ep2", SourceType: "strm", Path: ep2Path, Container: "mkv",
	}
	db.Gorm.Create(&src1)
	db.Gorm.Create(&src2)

	// Export ep1 to JSON
	expStats, err := svc.ExportLibrary(context.Background(), []string{"lib1"}, nil)
	if err != nil || expStats.Succeeded != 1 {
		t.Fatalf("ExportLibrary failed: stats=%+v err=%v", expStats, err)
	}

	// Pre-populate ep2's -mediainfo.json so prefetch restores it without network!
	ep2Doc := FromProbeResult(&src2, &nativeprobe.Result{
		Container:    "mkv",
		DurationSecs: 2500,
		Bitrate:      6000000,
		Streams: []nativeprobe.StreamInfo{
			{Type: "Video", Codec: "hevc", Width: 3840, Height: 2160},
		},
	})
	if _, _, err := WriteDocument(PathInput{MediaPath: ep2Path, ItemType: "Episode"}, ep2Doc, svc.GetConfig().MediaInfoJsonRootFolder, dataDir); err != nil {
		t.Fatalf("write ep2 json: %v", err)
	}

	// Trigger playback start on ep1 -> should prefetch ep2 within ~50ms
	svc.OnPlaybackStarted("sess-1", &ep1)

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if svc.HasValidMediaInfo("ep2") {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if !svc.HasValidMediaInfo("ep2") {
		t.Fatalf("expected next episode ep2 to be prefetched from -mediainfo.json")
	}

	// Clear ep1 ProbeJSON in DB and restore from exported JSON
	db.Gorm.Model(&model.MediaSource{}).Where("id = ?", "src1").Update("probe_json", "")
	restStats, err := svc.RestoreLibrary(context.Background(), []string{"lib1"}, nil)
	if err != nil || restStats.Succeeded < 1 {
		t.Fatalf("RestoreLibrary failed: stats=%+v err=%v", restStats, err)
	}
	if !svc.HasValidMediaInfo("ep1") {
		t.Fatalf("expected ep1 MediaInfo restored from JSON")
	}

	// DiagnoseItem check
	diag, err := svc.DiagnoseItem("ep1")
	if err != nil || len(diag.Sources) != 1 || diag.Sources[0].ExistingJSON == "" || !strings.HasSuffix(diag.Sources[0].ExistingJSON, "-mediainfo.json") {
		t.Fatalf("unexpected DiagnoseItem report: %+v err=%v", diag, err)
	}
}

func TestEnsurePlaybackMediaInfoProbesCurrentSTRMAndBackfillsRuntime(t *testing.T) {
	db := openTestDB(t)
	dataDir := t.TempDir()
	svc := NewService(db, nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: false}), dataDir)
	defer svc.Close()

	// Disable next-episode prefetch to confirm current-item playback probing still runs.
	cfg := svc.GetConfig()
	cfg.EnableMediaInfoPrefetch = false
	if _, err := svc.SaveConfig(cfg); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	now := time.Now().UTC()
	lib := model.Library{ID: "lib-m", Name: "Movies", Kind: "movies", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	db.Gorm.Create(&lib)

	// 1. Unprobed 45-minute STRM movie (RuntimeTicks=0, empty ProbeJSON), backed by -mediainfo.json.
	strmPath := filepath.Join(dataDir, "media", "TestMovie.strm")
	mov := model.Item{ID: "mov-strm-1", LibraryID: lib.ID, Type: "Movie", Name: "TestMovie", RuntimeTicks: 0, ScanKey: "mov-strm-1", AddedAt: now}
	src := model.MediaSource{ID: "src-mov-1", ItemID: mov.ID, SourceType: "strm", Path: strmPath, Container: "mkv"}
	db.Gorm.Create(&mov)
	db.Gorm.Create(&src)

	doc := FromProbeResult(&src, &nativeprobe.Result{
		Container:    "mkv",
		DurationSecs: 2700, // 45 minutes
		Bitrate:      5000000,
		Streams: []nativeprobe.StreamInfo{
			{Type: "Video", Codec: "hevc", Width: 1920, Height: 1080},
		},
	})
	if _, _, err := WriteDocument(PathInput{MediaPath: strmPath, ItemType: "Movie"}, doc, svc.GetConfig().MediaInfoJsonRootFolder, dataDir); err != nil {
		t.Fatalf("WriteDocument: %v", err)
	}

	svc.OnPlaybackStarted("sess-mov-1", &mov)

	deadline := time.Now().Add(2 * time.Second)
	var updated model.Item
	for time.Now().Before(deadline) {
		_ = db.Read().Where("id = ?", mov.ID).First(&updated).Error
		if updated.RuntimeTicks == 2700*1e7 {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if updated.RuntimeTicks != 2700*1e7 {
		t.Fatalf("expected current STRM movie runtime_ticks=2700s, got %d", updated.RuntimeTicks)
	}

	// 2. Item with RuntimeTicks=0 whose MediaSource already has DurationSecs=2700 + valid streams:
	//    EnsurePlaybackMediaInfo must synchronously backfill items.runtime_ticks without enqueueing.
	mov2 := model.Item{ID: "mov-backfill", LibraryID: lib.ID, Type: "Movie", Name: "BackfillMovie", RuntimeTicks: 0, ScanKey: "mov-backfill", AddedAt: now}
	src2 := model.MediaSource{
		ID: "src-mov-2", ItemID: mov2.ID, SourceType: "strm", Path: filepath.Join(dataDir, "media", "Backfill.strm"),
		DurationSecs: 2700, ProbeJSON: `[{"Type":"Video","Index":0,"Codec":"h264","Width":1920,"Height":1080}]`,
	}
	db.Gorm.Create(&mov2)
	db.Gorm.Create(&src2)

	if enqueued := svc.EnsurePlaybackMediaInfo(&mov2, "playback_info"); enqueued {
		t.Fatalf("expected no remote probe enqueue when duration_secs and streams already exist")
	}
	if mov2.RuntimeTicks != 2700*1e7 {
		t.Fatalf("expected in-memory RuntimeTicks backfilled to 2700s, got %d", mov2.RuntimeTicks)
	}
	var updated2 model.Item
	_ = db.Read().Where("id = ?", mov2.ID).First(&updated2).Error
	if updated2.RuntimeTicks != 2700*1e7 {
		t.Fatalf("expected DB runtime_ticks backfilled to 2700s, got %d", updated2.RuntimeTicks)
	}
}
