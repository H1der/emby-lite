package webhook_test

import (
	"context"
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
	"emby-lite/internal/webhook"
)

type capturedRequest struct {
	ContentType string
	Payload     webhook.Payload
}

func newTestDB(t *testing.T) (*database.DB, *config.Config) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "test.db")
	cfg.Storage.DataDir = tmp
	cfg.Storage.CacheDir = filepath.Join(tmp, "cache")
	cfg.Storage.BackupDir = filepath.Join(tmp, "backups")
	cfg.Server.ServerName = "Test EmbyLite"

	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db, cfg
}

func startCaptureServer(t *testing.T) (*httptest.Server, *sync.Mutex, *[]capturedRequest) {
	t.Helper()
	var mu sync.Mutex
	var reqs []capturedRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ct := r.Header.Get("Content-Type")
		mediaType, _, _ := mime.ParseMediaType(ct)
		var raw []byte
		if strings.EqualFold(mediaType, "multipart/form-data") {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			raw = []byte(r.FormValue("data"))
		} else {
			var err error
			raw, err = io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		var payload webhook.Payload
		if err := json.Unmarshal(raw, &payload); err != nil {
			http.Error(w, "bad json: "+err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		reqs = append(reqs, capturedRequest{ContentType: mediaType, Payload: payload})
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"success":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv, &mu, &reqs
}

func waitForCount(t *testing.T, mu *sync.Mutex, reqs *[]capturedRequest, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(*reqs)
		mu.Unlock()
		if n >= want {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	mu.Lock()
	got := len(*reqs)
	mu.Unlock()
	t.Fatalf("timed out waiting for %d webhook requests, got %d", want, got)
}

func TestMultipartAndJSONDelivery(t *testing.T) {
	db, cfg := newTestDB(t)
	srv, mu, reqs := startCaptureServer(t)

	disp := webhook.NewDispatcher(db, cfg)
	defer disp.Close()

	resMultipart := disp.SendTest(context.Background(), srv.URL+"?token=abc&source=emby", webhook.ContentTypeMultipart)
	if !resMultipart.Success || resMultipart.StatusCode != 200 {
		t.Fatalf("multipart test failed: %+v", resMultipart)
	}
	resJSON := disp.SendTest(context.Background(), srv.URL, webhook.ContentTypeJSON)
	if !resJSON.Success || resJSON.StatusCode != 200 {
		t.Fatalf("json test failed: %+v", resJSON)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(*reqs) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(*reqs))
	}
	if (*reqs)[0].ContentType != "multipart/form-data" || (*reqs)[0].Payload.Event != webhook.WireEventNotificationTest {
		t.Fatalf("unexpected multipart capture: %+v", (*reqs)[0])
	}
	if (*reqs)[1].ContentType != "application/json" || (*reqs)[1].Payload.Event != webhook.WireEventNotificationTest {
		t.Fatalf("unexpected json capture: %+v", (*reqs)[1])
	}
}

func TestLibraryGroupingAndSingleEpisode(t *testing.T) {
	db, cfg := newTestDB(t)
	groupedSrv, gMu, gReqs := startCaptureServer(t)
	flatSrv, fMu, fReqs := startCaptureServer(t)

	// Seed series + 3 episodes.
	now := time.Now().UTC()
	series := model.Item{
		ID: "series-1", LibraryID: "lib-tv", Type: "Series", Name: "Breaking Bad",
		ProviderIDsJSON: `{"tmdb":"1396"}`, Overview: "Chemistry teacher", ScanKey: "series-1", AddedAt: now,
	}
	ep1 := model.Item{
		ID: "ep-1", LibraryID: "lib-tv", SeriesID: "series-1", Type: "Episode",
		Name: "Pilot", SeasonNum: 1, EpisodeNum: 1, ScanKey: "ep-1", AddedAt: now,
	}
	ep2 := model.Item{
		ID: "ep-2", LibraryID: "lib-tv", SeriesID: "series-1", Type: "Episode",
		Name: "Cat's in the Bag", SeasonNum: 1, EpisodeNum: 2, ScanKey: "ep-2", AddedAt: now,
	}
	ep3 := model.Item{
		ID: "ep-3", LibraryID: "lib-tv", SeriesID: "series-1", Type: "Episode",
		Name: "And the Bag's in the River", SeasonNum: 1, EpisodeNum: 3, ScanKey: "ep-3", AddedAt: now,
	}
	for _, it := range []model.Item{series, ep1, ep2, ep3} {
		if err := db.Gorm.Create(&it).Error; err != nil {
			t.Fatalf("seed item %s: %v", it.ID, err)
		}
	}

	// Rule 1: grouped by series.
	db.Gorm.Create(&model.NotificationWebhook{
		ID:             "wh-grouped",
		Name:           "Grouped",
		URL:            groupedSrv.URL,
		ContentType:    webhook.ContentTypeMultipart,
		Enabled:        true,
		EventsJSON:     `["library.new"]`,
		GroupBySeries:  true,
		UserIDsJSON:    `[]`,
		LibraryIDsJSON: `[]`,
		DeviceIDsJSON:  `[]`,
	})
	// Rule 2: ungrouped.
	db.Gorm.Create(&model.NotificationWebhook{
		ID:             "wh-flat",
		Name:           "Flat",
		URL:            flatSrv.URL,
		ContentType:    webhook.ContentTypeJSON,
		Enabled:        true,
		EventsJSON:     `["library.new"]`,
		GroupBySeries:  false,
		UserIDsJSON:    `[]`,
		LibraryIDsJSON: `[]`,
		DeviceIDsJSON:  `[]`,
	})

	disp := webhook.NewDispatcher(db, cfg)
	defer disp.Close()

	// Case A: Single episode -> grouped rule STILL sends Episode for MoviePilot precision.
	disp.EmitLibraryAdded("lib-tv", []string{"ep-1"})
	waitForCount(t, gMu, gReqs, 1)
	waitForCount(t, fMu, fReqs, 1)

	gMu.Lock()
	if (*gReqs)[0].Payload.Item == nil || (*gReqs)[0].Payload.Item.Type != "Episode" || (*gReqs)[0].Payload.Item.SeriesId != "series-1" {
		t.Fatalf("single episode should emit Episode payload, got %+v", (*gReqs)[0].Payload.Item)
	}
	gMu.Unlock()

	// Case B: 3 episodes -> grouped rule collapses into 1 Series notification, flat sends 3 Episodes.
	disp.EmitLibraryAdded("lib-tv", []string{"ep-1", "ep-2", "ep-3"})
	waitForCount(t, gMu, gReqs, 2)
	waitForCount(t, fMu, fReqs, 4)

	gMu.Lock()
	groupedPayload := (*gReqs)[1].Payload
	gMu.Unlock()
	if groupedPayload.Item == nil || groupedPayload.Item.Type != "Series" {
		t.Fatalf("expected grouped Series payload, got %+v", groupedPayload.Item)
	}
	if groupedPayload.Item.SeriesId != "series-1" || groupedPayload.Item.ProviderIds["Tmdb"] != "1396" {
		t.Fatalf("expected SeriesId and Tmdb provider ID, got %+v", groupedPayload.Item)
	}
	if !strings.Contains(groupedPayload.Description, "S01E01") || !strings.Contains(groupedPayload.Description, "S01E03") {
		t.Fatalf("expected episode range in Description, got %q", groupedPayload.Description)
	}
}

func TestScopeFiltering(t *testing.T) {
	db, cfg := newTestDB(t)
	srv, mu, reqs := startCaptureServer(t)

	db.Gorm.Create(&model.NotificationWebhook{
		ID:             "wh-scoped",
		Name:           "Scoped",
		URL:            srv.URL,
		ContentType:    webhook.ContentTypeJSON,
		Enabled:        true,
		EventsJSON:     `["playback.start","library.new","system.serverstartup"]`,
		GroupBySeries:  true,
		UserIDsJSON:    `["u-allowed"]`,
		LibraryIDsJSON: `["lib-allowed"]`,
		DeviceIDsJSON:  `["dev-allowed"]`,
	})

	disp := webhook.NewDispatcher(db, cfg)
	defer disp.Close()

	uAllowed := &model.User{ID: "u-allowed", Username: "alice"}
	uOther := &model.User{ID: "u-other", Username: "bob"}
	itemAllowed := &model.Item{ID: "m-1", LibraryID: "lib-allowed", Type: "Movie", Name: "Allowed Movie"}
	itemBlockedLib := &model.Item{ID: "m-2", LibraryID: "lib-private", Type: "Movie", Name: "Private Movie"}

	// Should be filtered out by user, library, and device respectively:
	disp.EmitPlayback(webhook.EventPlaybackStart, uOther, itemAllowed, webhook.SessionInput{DeviceID: "dev-allowed"}, webhook.PlaybackInput{})
	disp.EmitPlayback(webhook.EventPlaybackStart, uAllowed, itemBlockedLib, webhook.SessionInput{DeviceID: "dev-allowed"}, webhook.PlaybackInput{})
	disp.EmitPlayback(webhook.EventPlaybackStart, uAllowed, itemAllowed, webhook.SessionInput{DeviceID: "dev-other"}, webhook.PlaybackInput{})

	// Should pass all 3 filters:
	disp.EmitPlayback(webhook.EventPlaybackStart, uAllowed, itemAllowed, webhook.SessionInput{DeviceID: "dev-allowed", DeviceName: "Apple TV"}, webhook.PlaybackInput{})
	// Pure server event should NOT be blocked by user/library/device filters:
	disp.EmitServerStartup()

	waitForCount(t, mu, reqs, 2)
	// Give any erroneously queued events a brief moment to arrive.
	time.Sleep(100 * time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(*reqs) != 2 {
		t.Fatalf("expected exactly 2 matching events, got %d: %+v", len(*reqs), *reqs)
	}
	events := map[string]bool{}
	for _, r := range *reqs {
		events[r.Payload.Event] = true
	}
	if !events[webhook.EventPlaybackStart] || !events[webhook.EventServerStartup] {
		t.Fatalf("unexpected delivered events: %+v", events)
	}
}
