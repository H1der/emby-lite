package server_test

import (
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/cache"
	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/mediainfo"
	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
	"emby-lite/internal/server"
	"emby-lite/internal/task"
)

func newTaskTestEnv(t *testing.T) (*config.Config, *database.DB, string) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "test.db")
	cfg.Storage.DataDir = tmp
	cfg.Storage.CacheDir = filepath.Join(tmp, "cache")
	cfg.Storage.BackupDir = filepath.Join(tmp, "backups")

	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return cfg, db, tmp
}

func waitRecoveredTask(t *testing.T, db *database.DB, id string, timeout time.Duration) model.BackgroundTask {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		var got model.BackgroundTask
		err := db.Gorm.Where("id = ?", id).First(&got).Error
		if err == nil && (got.Status == task.StatusCompleted || got.Status == task.StatusFailed || got.Status == task.StatusCancelled) {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("task %s did not reach a terminal status: err=%v last=%+v", id, err, got)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func waitHTTPTask(t *testing.T, handler http.Handler, token, id string, timeout time.Duration) map[string]any {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for {
		rec := doJSON(t, handler, http.MethodGet, "/api/admin/tasks/"+id, token, nil)
		if rec.Code == http.StatusOK {
			obj := decodeObject(t, rec.Body.Bytes())
			if status, _ := obj["status"].(string); status == task.StatusCompleted || status == task.StatusFailed || status == task.StatusCancelled {
				return obj
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("HTTP task %s did not reach a terminal status", id)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

// TestRecoveredMediaInfoTasksRunAfterServerBoot seeds pending/running task rows
// before server.New so the boot recovery path must hand them to handlers that
// are registered before workers start.
func TestRecoveredMediaInfoTasksRunAfterServerBoot(t *testing.T) {
	cfg, db, tmp := newTaskTestEnv(t)
	cs := cache.NewMemoryStore(512)
	t.Cleanup(func() { _ = cs.Close() })
	now := time.Now().UTC()
	root := filepath.Join(tmp, "mediainfo")

	// Restore fixture: DB metadata is empty, the sidecar JSON carries the payload.
	restoreLib := model.Library{ID: "lib-restore", Name: "Restore", Kind: "movies", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	if err := db.Gorm.Create(&restoreLib).Error; err != nil {
		t.Fatalf("create restore library: %v", err)
	}
	restoreItem := model.Item{ID: "item-restore", LibraryID: restoreLib.ID, Type: "Movie", Name: "Restore Movie", ScanKey: "item-restore", AddedAt: now}
	if err := db.Gorm.Create(&restoreItem).Error; err != nil {
		t.Fatalf("create restore item: %v", err)
	}
	restorePath := filepath.Join(tmp, "media", "restore", "restore-sample.mkv")
	restoreSrc := model.MediaSource{ID: "src-restore", ItemID: restoreItem.ID, SourceType: "local", Path: restorePath, Container: "mkv"}
	if err := db.Gorm.Create(&restoreSrc).Error; err != nil {
		t.Fatalf("create restore source: %v", err)
	}
	doc := mediainfo.FromProbeResult(&restoreSrc, &nativeprobe.Result{
		Container:    "mkv",
		DurationSecs: 1800,
		Bitrate:      5_000_000,
		Streams:      []nativeprobe.StreamInfo{{Type: "Video", Codec: "hevc", Width: 1920, Height: 1080}},
	})
	if _, _, err := mediainfo.WriteDocument(mediainfo.PathInput{MediaPath: restorePath, ItemType: "Movie"}, doc, root, tmp); err != nil {
		t.Fatalf("write restore sidecar JSON: %v", err)
	}

	// Export fixture: DB metadata exists, no sidecar JSON yet.
	exportLib := model.Library{ID: "lib-export", Name: "Export", Kind: "movies", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	if err := db.Gorm.Create(&exportLib).Error; err != nil {
		t.Fatalf("create export library: %v", err)
	}
	exportItem := model.Item{ID: "item-export", LibraryID: exportLib.ID, Type: "Movie", Name: "Export Movie", ScanKey: "item-export", AddedAt: now}
	if err := db.Gorm.Create(&exportItem).Error; err != nil {
		t.Fatalf("create export item: %v", err)
	}
	exportPath := filepath.Join(tmp, "media", "export", "export-sample.mkv")
	exportSrc := model.MediaSource{
		ID: "src-export", ItemID: exportItem.ID, SourceType: "local", Path: exportPath, Container: "mkv",
		Width: 1920, Height: 1080, VideoCodec: "hevc", DurationSecs: 1200, Bitrate: 4_000_000,
		ProbeJSON: `[{"Type":"Video","Index":0,"Codec":"hevc","Width":1920,"Height":1080}]`,
	}
	if err := db.Gorm.Create(&exportSrc).Error; err != nil {
		t.Fatalf("create export source: %v", err)
	}

	// Recovered "running" export + pending restore created before the server exists.
	tasks := []model.BackgroundTask{
		{ID: "pre-export", Type: "export_mediainfo", Status: task.StatusRunning, Priority: 10, PayloadJSON: `{"library_ids":["lib-export"]}`, Message: "旧进程中断", CreatedAt: now},
		{ID: "pre-restore", Type: "restore_mediainfo", Status: task.StatusPending, Priority: 10, PayloadJSON: `{"library_ids":["lib-restore"]}`, Message: "等待恢复", CreatedAt: now.Add(time.Second)},
	}
	if err := db.Gorm.Create(&tasks).Error; err != nil {
		t.Fatalf("seed background tasks: %v", err)
	}

	exportJSON := mediainfo.ResolvePath(mediainfo.PathInput{MediaPath: exportPath, ItemType: "Movie"}, root)
	if _, err := os.Stat(exportJSON); !os.IsNotExist(err) {
		t.Fatalf("export target %s must not exist before the task runs (err=%v)", exportJSON, err)
	}

	srv := server.New(cfg, db, cs)
	t.Cleanup(srv.Close)

	for _, id := range []string{"pre-export", "pre-restore"} {
		got := waitRecoveredTask(t, db, id, 10*time.Second)
		if got.Status != task.StatusCompleted {
			t.Fatalf("recovered task %s ended as %s: error=%q message=%q", id, got.Status, got.Error, got.Message)
		}
	}

	if _, err := os.Stat(exportJSON); err != nil {
		t.Fatalf("export task did not write %s: %v", exportJSON, err)
	}
	rawExport, err := os.ReadFile(exportJSON)
	if err != nil {
		t.Fatalf("read exported JSON %s: %v", exportJSON, err)
	}
	docs, err := mediainfo.ParseDocuments(rawExport)
	if err != nil || len(docs) == 0 || docs[0].MediaSourceInfo == nil {
		t.Fatalf("exported JSON %s is not a valid document: docs=%d err=%v", exportJSON, len(docs), err)
	}
	if got := docs[0].MediaSourceInfo.RunTimeTicks; got != int64(1200*1e7) {
		t.Fatalf("exported document duration ticks = %d, want 1200s (%d)", got, int64(1200*1e7))
	}
	var restoredSrc model.MediaSource
	if err := db.Gorm.Where("id = ?", "src-restore").First(&restoredSrc).Error; err != nil {
		t.Fatalf("reload restored source: %v", err)
	}
	if restoredSrc.VideoCodec != "hevc" || restoredSrc.Width != 1920 || restoredSrc.DurationSecs != 1800 {
		t.Fatalf("restore task did not populate DB metadata (want duration 1800): %+v", restoredSrc)
	}
}

// TestMediaInfoExportAndRestoreTasksEndToEnd drives both tasks through the
// admin HTTP API, verifies the exported sidecar and restores after DB data was
// cleared.
func TestMediaInfoExportAndRestoreTasksEndToEnd(t *testing.T) {
	cfg, db, tmp := newTaskTestEnv(t)
	cs := cache.NewMemoryStore(512)
	t.Cleanup(func() { _ = cs.Close() })
	srv := server.New(cfg, db, cs)
	t.Cleanup(srv.Close)
	h := srv.Handler
	token := loginAdmin(t, h)

	now := time.Now().UTC()
	root := filepath.Join(tmp, "mediainfo")
	lib := model.Library{ID: "lib-http", Name: "Task E2E", Kind: "movies", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatalf("create library: %v", err)
	}
	item := model.Item{ID: "item-http", LibraryID: lib.ID, Type: "Movie", Name: "Task Movie", ScanKey: "item-http", AddedAt: now}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatalf("create item: %v", err)
	}
	mediaPath := filepath.Join(tmp, "media", "http", "http-sample.mkv")
	src := model.MediaSource{
		ID: "src-http", ItemID: item.ID, SourceType: "local", Path: mediaPath, Container: "mkv",
		Width: 1920, Height: 1080, VideoCodec: "hevc", DurationSecs: 1200, Bitrate: 4_000_000,
		ProbeJSON: `[{"Type":"Video","Index":0,"Codec":"hevc","Width":1920,"Height":1080}]`,
	}
	if err := db.Gorm.Create(&src).Error; err != nil {
		t.Fatalf("create source: %v", err)
	}

	httpExportJSON := mediainfo.ResolvePath(mediainfo.PathInput{MediaPath: mediaPath, ItemType: "Movie"}, root)
	if _, err := os.Stat(httpExportJSON); !os.IsNotExist(err) {
		t.Fatalf("HTTP export target %s must not exist before the task runs (err=%v)", httpExportJSON, err)
	}

	rec := doJSON(t, h, http.MethodPost, "/api/admin/mediainfo/export", token, map[string]any{"library_ids": []string{lib.ID}})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("export enqueue failed: %d %s", rec.Code, rec.Body.String())
	}
	expTaskID, _ := decodeObject(t, rec.Body.Bytes())["task_id"].(string)
	expTask := waitHTTPTask(t, h, token, expTaskID, 10*time.Second)
	if expTask["status"] != task.StatusCompleted {
		t.Fatalf("export task failed: %+v", expTask)
	}
	exportJSON := mediainfo.ResolvePath(mediainfo.PathInput{MediaPath: mediaPath, ItemType: "Movie"}, root)
	if _, err := os.Stat(exportJSON); err != nil {
		t.Fatalf("export did not write %s: %v", exportJSON, err)
	}
	rawHTTPExport, err := os.ReadFile(exportJSON)
	if err != nil {
		t.Fatalf("read exported JSON %s: %v", exportJSON, err)
	}
	httpDocs, err := mediainfo.ParseDocuments(rawHTTPExport)
	if err != nil || len(httpDocs) == 0 || httpDocs[0].MediaSourceInfo == nil {
		t.Fatalf("HTTP exported JSON is not a valid document: docs=%d err=%v", len(httpDocs), err)
	}
	if got := httpDocs[0].MediaSourceInfo.RunTimeTicks; got != int64(1200*1e7) {
		t.Fatalf("HTTP exported duration ticks = %d, want 1200s", got)
	}

	// Clear the DB media info, then restore it from the exported JSON.
	if err := db.Gorm.Model(&model.MediaSource{}).Where("id = ?", src.ID).Updates(map[string]any{
		"probe_json": "", "width": 0, "height": 0, "video_codec": "", "duration_secs": 0, "bitrate": 0, "probed_at": nil,
	}).Error; err != nil {
		t.Fatalf("clear media source: %v", err)
	}
	var cleared model.MediaSource
	if err := db.Gorm.Where("id = ?", src.ID).First(&cleared).Error; err != nil {
		t.Fatalf("reload cleared source: %v", err)
	}
	if cleared.ProbeJSON != "" || cleared.VideoCodec != "" || cleared.Width != 0 {
		t.Fatalf("source was not cleared: %+v", cleared)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/mediainfo/restore", token, map[string]any{"library_ids": []string{lib.ID}})
	if rec.Code != http.StatusAccepted {
		t.Fatalf("restore enqueue failed: %d %s", rec.Code, rec.Body.String())
	}
	restoreTaskID, _ := decodeObject(t, rec.Body.Bytes())["task_id"].(string)
	restoreTask := waitHTTPTask(t, h, token, restoreTaskID, 10*time.Second)
	if restoreTask["status"] != task.StatusCompleted {
		t.Fatalf("restore task failed: %+v", restoreTask)
	}

	var restored model.MediaSource
	if err := db.Gorm.Where("id = ?", src.ID).First(&restored).Error; err != nil {
		t.Fatalf("reload restored source: %v", err)
	}
	if restored.VideoCodec != "hevc" || restored.Width != 1920 || restored.ProbeJSON == "" || restored.DurationSecs != 1200 {
		t.Fatalf("restore did not restore DB metadata: %+v", restored)
	}
}
