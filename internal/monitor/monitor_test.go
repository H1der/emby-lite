package monitor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func openMonitorTestDB(t *testing.T) *database.DB {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Storage.DataDir = tmp
	cfg.Database.SQLitePath = filepath.Join(tmp, "monitor.db")
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestShouldIgnorePath(t *testing.T) {
	ignored := []string{
		"/media/movies/Inception/sample.mkv",
		"/media/movies/Inception/Inception.sample.mp4",
		"/media/movies/Inception/minta.mkv",
		"/media/movies/@eaDir/Inception.mkv",
		"/media/movies/#recycle/foo.mkv",
		"/media/movies/Inception/movie.mkv.part",
		"/media/movies/Inception/movie.mkv.!qB",
		"/media/movies/Inception/thumbs.db",
		"/media/movies/Inception/.DS_Store",
		"/media/movies/Inception/extrafanart/1.jpg",
		"/media/movies/Inception/movie.trickplay/1.jpg",
	}
	for _, p := range ignored {
		if !ShouldIgnorePath(p) {
			t.Errorf("expected path to be ignored: %s", p)
		}
	}

	allowed := []string{
		"/media/movies/Inception (2010)/Inception (2010).mkv",
		"/media/movies/Inception (2010)/Inception (2010).nfo",
		"/media/movies/Inception (2010)/poster.jpg",
		"/media/tv/Show/Season 01/Show.S01E01.strm",
	}
	for _, p := range allowed {
		if ShouldIgnorePath(p) {
			t.Errorf("expected path NOT to be ignored: %s", p)
		}
	}
}

func TestLibraryMonitor_RealtimeDebounceCoalesceAndSuppress(t *testing.T) {
	db := openMonitorTestDB(t)
	root := t.TempDir()
	disabledRoot := t.TempDir()

	p1, _ := json.Marshal([]string{root})
	p2, _ := json.Marshal([]string{disabledRoot})
	if err := db.Gorm.Create(&model.Library{
		ID:                    "lib-rt",
		Name:                  "RealtimeMovies",
		Kind:                  "movies",
		PathsJSON:             string(p1),
		EnableRealtimeMonitor: true,
		Status:                "idle",
	}).Error; err != nil {
		t.Fatal(err)
	}
	disabledLib := model.Library{
		ID:                    "lib-no-rt",
		Name:                  "ManualMovies",
		Kind:                  "movies",
		PathsJSON:             string(p2),
		EnableRealtimeMonitor: false,
		Status:                "idle",
	}
	if err := db.Gorm.Create(&disabledLib).Error; err != nil {
		t.Fatal(err)
	}
	_ = db.Gorm.Model(&model.Library{}).Where("id = ?", "lib-no-rt").Update("enable_realtime_monitor", false).Error

	type flushEvent struct {
		libID string
		paths []string
	}
	var mu sync.Mutex
	var flushes []flushEvent
	flushCh := make(chan flushEvent, 16)

	mon := New(db, 60, func(libID string, paths []string) {
		ev := flushEvent{libID: libID, paths: paths}
		mu.Lock()
		flushes = append(flushes, ev)
		mu.Unlock()
		flushCh <- ev
	})
	mon.SetDelayOverride(150 * time.Millisecond)
	if err := mon.Start(); err != nil {
		t.Fatalf("start monitor: %v", err)
	}
	defer mon.Stop()

	// 1. Create a brand new movie folder + 2 files inside -> should coalesce into a single flush.
	movieDir := filepath.Join(root, "Dune (2021)")
	if err := os.MkdirAll(movieDir, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(movieDir, "Dune (2021).strm"), []byte("https://example.com/dune.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(movieDir, "Dune (2021).nfo"), []byte("<movie><title>Dune</title></movie>"), 0o644); err != nil {
		t.Fatal(err)
	}

	select {
	case ev := <-flushCh:
		if ev.libID != "lib-rt" {
			t.Fatalf("unexpected libID: %s", ev.libID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for realtime monitor flush")
	}

	// 2. Self-suppressed write should NOT trigger a flush.
	suppressedPath := filepath.Join(movieDir, "movie.nfo")
	mon.ReportFileSystemChangeBeginning(suppressedPath)
	if err := os.WriteFile(suppressedPath, []byte("<movie><title>Dune</title></movie>"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case ev := <-flushCh:
		t.Fatalf("expected suppressed write not to trigger flush, got %+v", ev)
	case <-time.After(350 * time.Millisecond):
	}

	// 3. External webhook ReportFileSystemChanged should still work even on a library with realtime disabled.
	manualMovie := filepath.Join(disabledRoot, "Tenet (2020)", "Tenet (2020).strm")
	mon.ReportFileSystemChanged(manualMovie)
	select {
	case ev := <-flushCh:
		if ev.libID != "lib-no-rt" {
			t.Fatalf("expected webhook flush for lib-no-rt, got %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for webhook-reported flush")
	}
}

func TestLibraryMonitor_ReloadAsyncCoalescesAndAppliesLatestState(t *testing.T) {
	db := openMonitorTestDB(t)
	root1 := t.TempDir()
	root2 := t.TempDir()
	subDir := filepath.Join(root2, "SubFolder")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mon := New(db, 60, nil)
	if err := mon.Start(); err != nil {
		t.Fatalf("start monitor: %v", err)
	}
	defer mon.Stop()

	if st := mon.Status(); st.WatchedDirs != 0 {
		t.Fatalf("expected 0 initial watched dirs, got %d", st.WatchedDirs)
	}

	p1, _ := json.Marshal([]string{root1})
	if err := db.Gorm.Create(&model.Library{
		ID:                    "lib-async-1",
		Name:                  "Async1",
		Kind:                  "movies",
		PathsJSON:             string(p1),
		EnableRealtimeMonitor: true,
		Status:                "idle",
	}).Error; err != nil {
		t.Fatal(err)
	}
	mon.ReloadAsync()

	// Update to root2 with a subdirectory while the first reload may still be running.
	p2, _ := json.Marshal([]string{root2})
	if err := db.Gorm.Model(&model.Library{}).Where("id = ?", "lib-async-1").Update("paths_json", string(p2)).Error; err != nil {
		t.Fatal(err)
	}
	mon.ReloadAsync()
	mon.ReloadAsync()
	mon.WaitReload()

	st := mon.Status()
	if st.WatchedDirs != 2 {
		t.Fatalf("expected 2 watched dirs (root2 + SubFolder), got %d (roots=%v)", st.WatchedDirs, st.WatchedRoots)
	}
	if len(st.WatchedRoots) != 1 || st.WatchedRoots[0] != root2 {
		t.Fatalf("expected watched root %q, got %v", root2, st.WatchedRoots)
	}
}
