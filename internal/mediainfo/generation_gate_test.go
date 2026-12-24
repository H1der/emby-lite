package mediainfo

import (
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/model"
	"emby-lite/internal/nativeprobe"
)

// TestQueuedJobFromRetiredGenerationDoesNotReviveAfterToggle parks a job on
// the concurrency gate, flips the plugin off and on again, releases the slot
// and asserts the retired job never runs. A job enqueued afterwards must still
// complete, which proves the queue itself stayed healthy.
func TestQueuedJobFromRetiredGenerationDoesNotReviveAfterToggle(t *testing.T) {
	db := openTestDB(t)
	dataDir := t.TempDir()
	svc := NewService(db, nativeprobe.New(nativeprobe.Options{EnableFFprobeFallback: false}), dataDir)
	t.Cleanup(svc.Close)

	cfg := svc.GetConfig()
	cfg.Enabled = true
	cfg.MaxConcurrentCount = 1
	cfg.EnableMediaInfoPrefetch = false
	if _, err := svc.SaveConfig(cfg); err != nil {
		t.Fatalf("seed config: %v", err)
	}
	if got := svc.GetConfig(); !got.Enabled || got.MaxConcurrentCount != 1 {
		t.Fatalf("seed config not applied: %+v", got)
	}

	now := time.Now().UTC()
	lib := model.Library{ID: "lib-gen", Name: "GEN", Kind: "tvshows", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatalf("create library: %v", err)
	}
	item := model.Item{ID: "ep-gen", LibraryID: lib.ID, SeriesID: "ser-gen", Type: "Episode", Name: "E1", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep-gen", AddedAt: now}
	if err := db.Gorm.Create(&item).Error; err != nil {
		t.Fatalf("create item: %v", err)
	}
	strmPath := filepath.Join(dataDir, "media", "gen.strm")
	src := model.MediaSource{ID: "src-gen", ItemID: item.ID, SourceType: "strm", Path: strmPath, Container: "mkv"}
	if err := db.Gorm.Create(&src).Error; err != nil {
		t.Fatalf("create source: %v", err)
	}
	if svc.HasValidMediaInfo(item.ID) {
		t.Fatal("fixture item must start without valid mediainfo")
	}

	// Pre-populate the sidecar JSON so a worker that actually runs can restore it.
	doc := FromProbeResult(&src, &nativeprobe.Result{
		Container:    "mkv",
		DurationSecs: 1200,
		Bitrate:      4_000_000,
		Streams:      []nativeprobe.StreamInfo{{Type: "Video", Codec: "hevc", Width: 1920, Height: 1080}},
	})
	if _, _, err := WriteDocument(PathInput{MediaPath: strmPath, ItemType: "Episode"}, doc, cfg.MediaInfoJsonRootFolder, dataDir); err != nil {
		t.Fatalf("write mediainfo json: %v", err)
	}

	// Occupy the only slot so the enqueued job blocks in acquireSlot.
	svc.gateMu.Lock()
	svc.gateUsed = 1
	svc.gateMu.Unlock()

	if !svc.EnqueueExtractItem(item.ID, "test", false) {
		t.Fatal("enqueue in active generation must succeed")
	}

	// Wait until the dispatcher popped the job and is parked waiting for a slot.
	deadline := time.Now().Add(2 * time.Second)
	for {
		svc.queueMu.Lock()
		queued := len(svc.queue)
		svc.queueMu.Unlock()
		if queued == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("enqueued job was not picked up by the dispatcher")
		}
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(20 * time.Millisecond)

	// Retire the generation while the job is parked, then quickly re-enable.
	if err := svc.SetEnabled(false); err != nil {
		t.Fatalf("disable: %v", err)
	}
	if err := svc.SetEnabled(true); err != nil {
		t.Fatalf("re-enable: %v", err)
	}

	svc.gateMu.Lock()
	svc.gateUsed--
	svc.gateCond.Broadcast()
	svc.gateMu.Unlock()

	// Wait for the parked job to be dropped and its generation-tagged mark forgotten.
	deadline = time.Now().Add(2 * time.Second)
	for {
		svc.queueMu.Lock()
		_, tracked := svc.inFlight[item.ID]
		svc.queueMu.Unlock()
		if !tracked {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("parked job was not dropped after the generation retired")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if svc.HasValidMediaInfo(item.ID) {
		t.Fatal("job from the retired generation must not run after disable/enable")
	}

	// A fresh job in the new generation still runs to completion.
	if !svc.EnqueueExtractItem(item.ID, "test", false) {
		t.Fatal("enqueue in new generation must succeed")
	}
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && !svc.HasValidMediaInfo(item.ID) {
		time.Sleep(10 * time.Millisecond)
	}
	if !svc.HasValidMediaInfo(item.ID) {
		t.Fatal("new-generation job must complete and restore mediainfo")
	}
}
