package server_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/model"
	"emby-lite/internal/server"
)

func waitForMovieCount(t *testing.T, srv *server.Server, libID string, want int64, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		var cnt int64
		srv.DB.Read().Model(&model.Item{}).
			Where("library_id = ? AND soft_deleted_at IS NULL AND type = ?", libID, "Movie").
			Count(&cnt)
		if cnt == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	var cnt int64
	srv.DB.Read().Model(&model.Item{}).
		Where("library_id = ? AND soft_deleted_at IS NULL AND type = ?", libID, "Movie").
		Count(&cnt)
	t.Fatalf("timed out waiting for movie count=%d in library %s (got %d)", want, libID, cnt)
}

func TestAutoRefresh_JellyfinCompatAndRealtimeWatchE2E(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	srv.Monitor.SetDelayOverride(120 * time.Millisecond)

	setupRec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "AutoRefresh Server",
	})
	if setupRec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", setupRec.Code, setupRec.Body.String())
	}
	var setupResp struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(setupRec.Body.Bytes(), &setupResp)
	tok := setupResp.AccessToken

	mediaRoot := t.TempDir()

	// 1. Create library with realtime monitor enabled & valid scan_schedule.
	rec := doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name":                    "AutoMovies",
		"kind":                    "movies",
		"paths":                   []string{mediaRoot},
		"enable_realtime_monitor": true,
		"scan_schedule":           "6h",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create library failed: %d %s", rec.Code, rec.Body.String())
	}
	var createdLib struct {
		ID                    string `json:"id"`
		EnableRealtimeMonitor bool   `json:"enable_realtime_monitor"`
		ScanSchedule          string `json:"scan_schedule"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &createdLib)
	if !createdLib.EnableRealtimeMonitor || createdLib.ScanSchedule != "6h" {
		t.Fatalf("unexpected library fields: %+v", createdLib)
	}
	srv.Monitor.WaitReload()

	// 2. Verify GET /emby/Library/PhysicalPaths returns the configured root.
	rec = doJSON(t, h, http.MethodGet, "/emby/Library/PhysicalPaths", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("physical paths failed: %d %s", rec.Code, rec.Body.String())
	}
	var physPaths []string
	_ = json.Unmarshal(rec.Body.Bytes(), &physPaths)
	if len(physPaths) == 0 || physPaths[0] != mediaRoot {
		t.Fatalf("unexpected physical paths: %+v", physPaths)
	}

	// 3. Realtime filesystem write: drop a new movie directory + file onto disk -> automatically ingested!
	m1Dir := filepath.Join(mediaRoot, "Arrival (2016)")
	if err := os.MkdirAll(m1Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	time.Sleep(40 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(m1Dir, "Arrival (2016).strm"), []byte("https://example.com/arrival.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	waitForMovieCount(t, srv, createdLib.ID, 1, 5*time.Second)

	// 4. Disable realtime monitor on this library, drop a second movie, and notify via Jellyfin POST /emby/Library/Media/Updated.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/libraries/"+createdLib.ID, tok, map[string]any{
		"name":                    "AutoMovies",
		"kind":                    "movies",
		"paths":                   []string{mediaRoot},
		"enable_realtime_monitor": false,
		"scan_schedule":           "daily:03:00",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("update library failed: %d %s", rec.Code, rec.Body.String())
	}
	srv.Monitor.WaitReload()
	if st := srv.Monitor.Status(); st.WatchedDirs != 0 {
		t.Fatalf("expected 0 watched dirs after disabling realtime monitor, got %d", st.WatchedDirs)
	}

	m2Dir := filepath.Join(mediaRoot, "Blade Runner 2049 (2017)")
	if err := os.MkdirAll(m2Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	m2File := filepath.Join(m2Dir, "Blade Runner 2049 (2017).strm")
	if err := os.WriteFile(m2File, []byte("https://example.com/br2049.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, h, http.MethodPost, "/emby/Library/Media/Updated", tok, map[string]any{
		"Updates": []map[string]string{
			{"Path": m2File, "UpdateType": "Created"},
		},
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST /emby/Library/Media/Updated failed: %d %s", rec.Code, rec.Body.String())
	}
	waitForMovieCount(t, srv, createdLib.ID, 2, 5*time.Second)

	// 5. Jellyfin ScheduledTasks API: GET list, POST triggers, POST running.
	rec = doJSON(t, h, http.MethodGet, "/emby/ScheduledTasks", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /emby/ScheduledTasks failed: %d %s", rec.Code, rec.Body.String())
	}
	var schedTasks []map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &schedTasks)
	if len(schedTasks) != 2 {
		t.Fatalf("unexpected scheduled tasks: %+v", schedTasks)
	}
	foundRefresh, foundOrganize := false, false
	for _, task := range schedTasks {
		switch task["Id"] {
		case "refresh-library":
			foundRefresh = true
		case "organize-metadata":
			foundOrganize = true
		}
	}
	if !foundRefresh || !foundOrganize {
		t.Fatalf("missing expected scheduled tasks: %+v", schedTasks)
	}

	rec = doJSON(t, h, http.MethodPost, "/emby/ScheduledTasks/refresh-library/Triggers", tok, []map[string]any{
		{"Type": "IntervalTrigger", "IntervalTicks": int64(6 * 3600 * 10_000_000)},
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST Triggers failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodGet, "/emby/ScheduledTasks/refresh-library", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET task failed: %d %s", rec.Code, rec.Body.String())
	}

	// 6. Admin settings update for library_monitor_delay & scheduled_refresh_hours.
	rec = doJSON(t, h, http.MethodPut, "/api/admin/settings", tok, map[string]any{
		"library_monitor_delay":   45,
		"scheduled_refresh_hours": 8,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT settings failed: %d %s", rec.Code, rec.Body.String())
	}
	srv.Monitor.SetDelayOverride(0)
	rec = doJSON(t, h, http.MethodGet, "/api/admin/settings", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET settings failed: %d %s", rec.Code, rec.Body.String())
	}
	var settings map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &settings)
	if settings["library_monitor_delay"] != float64(45) || settings["scheduled_refresh_hours"] != float64(8) {
		t.Fatalf("unexpected updated settings: %+v", settings)
	}

	// 7. POST /emby/Library/Movies/Added & /Series/Added return 204.
	rec = doJSON(t, h, http.MethodPost, "/emby/Library/Movies/Added?tmdbId=329865", tok, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST Movies/Added failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Library/Series/Added?tvdbId=12345", tok, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("POST Series/Added failed: %d %s", rec.Code, rec.Body.String())
	}
}
