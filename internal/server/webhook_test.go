package server_test

import (
	"encoding/json"
	"io"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"emby-lite/internal/webhook"
)

func TestWebhooksEndToEnd(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	// Mock MoviePilot receiver accepting both multipart/form-data (data field) and application/json.
	var mu sync.Mutex
	var received []webhook.Payload
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
		var raw []byte
		if strings.EqualFold(mediaType, "multipart/form-data") {
			if err := r.ParseMultipartForm(4 << 20); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			raw = []byte(r.FormValue("data"))
		} else {
			raw, _ = io.ReadAll(r.Body)
		}
		var p webhook.Payload
		if err := json.Unmarshal(raw, &p); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		received = append(received, p)
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer receiver.Close()

	waitEvent := func(wantEvent string, check func(webhook.Payload) bool) webhook.Payload {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			mu.Lock()
			for _, p := range received {
				if p.Event == wantEvent && (check == nil || check(p)) {
					mu.Unlock()
					return p
				}
			}
			mu.Unlock()
			time.Sleep(25 * time.Millisecond)
		}
		mu.Lock()
		got := make([]string, len(received))
		for i, p := range received {
			got[i] = p.Event + ":" + p.Title
		}
		mu.Unlock()
		t.Fatalf("timed out waiting for webhook event %q; received=%v", wantEvent, got)
		return webhook.Payload{}
	}

	// 1. Setup admin & login.
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Webhook Test",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}

	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "SecretPass123!",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", rec.Code, rec.Body.String())
	}
	login := decodeObject(t, rec.Body.Bytes())
	token, _ := login["AccessToken"].(string)
	adminUserID := login["User"].(map[string]any)["Id"].(string)

	// 2. Check samples & create webhook covering all events.
	rec = doJSON(t, h, http.MethodGet, "/api/admin/webhooks/samples", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("samples failed: %d %s", rec.Code, rec.Body.String())
	}
	samples := decodeObject(t, rec.Body.Bytes())
	if items, _ := samples["items"].([]any); len(items) == 0 {
		t.Fatalf("expected non-empty webhook samples")
	}

	allEvents := []string{
		webhook.EventServerStartup,
		webhook.EventBackupCompleted,
		webhook.EventBackupFailed,
		webhook.EventLibraryNew,
		webhook.EventLibraryDeleted,
		webhook.EventPlaybackStart,
		webhook.EventPlaybackPause,
		webhook.EventPlaybackUnpause,
		webhook.EventPlaybackStop,
		webhook.EventFavoriteAdd,
		webhook.EventFavoriteRemove,
		webhook.EventMarkPlayed,
		webhook.EventMarkUnplayed,
		webhook.EventUserAuthenticated,
		webhook.EventUserAuthFailed,
		webhook.EventUserLockedOut,
		webhook.EventUserCreated,
		webhook.EventUserDeleted,
		webhook.EventUserPasswordChanged,
		webhook.EventUserPolicyUpdated,
		webhook.EventScheduledTaskCompleted,
		webhook.EventScheduledTaskFailed,
		webhook.EventExternalNotification,
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/webhooks", token, map[string]any{
		"name":            "MoviePilot Mock",
		"url":             receiver.URL + "/api/v1/webhook?token=test&source=emby",
		"content_type":    "multipart/form-data",
		"enabled":         true,
		"events":          allEvents,
		"group_by_series": true,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create webhook failed: %d %s", rec.Code, rec.Body.String())
	}
	createdWH := decodeObject(t, rec.Body.Bytes())
	whID, _ := createdWH["id"].(string)

	// 3. Synchronous test notification.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/webhooks/test", token, map[string]any{
		"id": whID,
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("test webhook failed: %d %s", rec.Code, rec.Body.String())
	}
	testRes := decodeObject(t, rec.Body.Bytes())
	if ok, _ := testRes["success"].(bool); !ok {
		t.Fatalf("expected test webhook success, got %s", rec.Body.String())
	}
	waitEvent(webhook.WireEventNotificationTest, nil)

	// 4. Library initial scan should NOT emit library.new; incremental add & remove SHOULD emit.
	moviesDir := filepath.Join(tmp, "movies")
	if err := os.MkdirAll(moviesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	initMovie := filepath.Join(moviesDir, "Initial Movie (2020).mkv")
	if err := os.WriteFile(initMovie, []byte("fake video 1"), 0o644); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", token, map[string]any{
		"name":                    "Movies",
		"kind":                    "movies",
		"paths":                   []string{moviesDir},
		"enable_realtime_monitor": false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create library failed: %d %s", rec.Code, rec.Body.String())
	}
	libID := decodeObject(t, rec.Body.Bytes())["id"].(string)

	if _, err := srv.Scanner.ScanLibrary(t.Context(), libID); err != nil {
		t.Fatalf("initial scan failed: %v", err)
	}
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	for _, p := range received {
		if p.Event == webhook.EventLibraryNew {
			mu.Unlock()
			t.Fatalf("initial scan must suppress library.new, got %+v", p)
		}
	}
	mu.Unlock()

	// Add second movie and rescan -> should emit library.new.
	addedMovie := filepath.Join(moviesDir, "Dune (2021).mkv")
	if err := os.WriteFile(addedMovie, []byte("fake video 2"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Scanner.ScanLibrary(t.Context(), libID); err != nil {
		t.Fatalf("second scan failed: %v", err)
	}
	addedEv := waitEvent(webhook.EventLibraryNew, func(p webhook.Payload) bool {
		return p.Item != nil && strings.Contains(p.Item.Name, "Dune")
	})
	movieItemID := addedEv.Item.Id

	// Remove initial movie and rescan -> should emit library.deleted.
	if err := os.Remove(initMovie); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Scanner.ScanLibrary(t.Context(), libID); err != nil {
		t.Fatalf("delete scan failed: %v", err)
	}
	waitEvent(webhook.EventLibraryDeleted, func(p webhook.Payload) bool {
		return p.Item != nil && strings.Contains(p.Item.Name, "Initial Movie")
	})

	// 5. Playback lifecycle: start -> pause -> unpause -> stop.
	playSession := "ps-webhook-1"
	doJSON(t, h, http.MethodPost, "/emby/Sessions/Playing", token, map[string]any{
		"ItemId":        movieItemID,
		"PlaySessionId": playSession,
		"PositionTicks": 0,
	})
	waitEvent(webhook.EventPlaybackStart, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.Id == movieItemID
	})

	doJSON(t, h, http.MethodPost, "/emby/Sessions/Playing/Progress", token, map[string]any{
		"ItemId":        movieItemID,
		"PlaySessionId": playSession,
		"PositionTicks": 1200000000,
		"IsPaused":      true,
	})
	waitEvent(webhook.EventPlaybackPause, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.Id == movieItemID
	})

	doJSON(t, h, http.MethodPost, "/emby/Sessions/Playing/Progress", token, map[string]any{
		"ItemId":        movieItemID,
		"PlaySessionId": playSession,
		"PositionTicks": 1250000000,
		"IsPaused":      false,
	})
	waitEvent(webhook.EventPlaybackUnpause, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.Id == movieItemID
	})

	doJSON(t, h, http.MethodPost, "/emby/Sessions/Playing/Stopped", token, map[string]any{
		"ItemId":        movieItemID,
		"PlaySessionId": playSession,
		"PositionTicks": 1300000000,
	})
	waitEvent(webhook.EventPlaybackStop, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.Id == movieItemID && p.PlaybackInfo != nil && p.PlaybackInfo.PositionTicks == 1300000000
	})

	// 6. Favorite add/remove & played/unplayed.
	doJSON(t, h, http.MethodPost, "/emby/Users/"+adminUserID+"/FavoriteItems/"+movieItemID, token, nil)
	waitEvent(webhook.WireEventItemRate, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.UserData != nil && p.Item.UserData.IsFavorite
	})
	doJSON(t, h, http.MethodDelete, "/emby/Users/"+adminUserID+"/FavoriteItems/"+movieItemID, token, nil)
	waitEvent(webhook.WireEventItemRate, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.UserData != nil && !p.Item.UserData.IsFavorite
	})

	doJSON(t, h, http.MethodPost, "/emby/Users/"+adminUserID+"/PlayedItems/"+movieItemID, token, nil)
	waitEvent(webhook.EventMarkPlayed, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.Id == movieItemID
	})
	doJSON(t, h, http.MethodDelete, "/emby/Users/"+adminUserID+"/PlayedItems/"+movieItemID, token, nil)
	waitEvent(webhook.EventMarkUnplayed, func(p webhook.Payload) bool {
		return p.Item != nil && p.Item.Id == movieItemID
	})

	// 7. Auth failed & user admin lifecycle.
	doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "WrongPass!",
	})
	waitEvent(webhook.EventUserAuthFailed, nil)

	rec = doJSON(t, h, http.MethodPost, "/api/admin/users", token, map[string]any{
		"username": "guest1",
		"password": "GuestPassword1!",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create user failed: %d %s", rec.Code, rec.Body.String())
	}
	guestID := decodeObject(t, rec.Body.Bytes())["id"].(string)
	waitEvent(webhook.EventUserCreated, func(p webhook.Payload) bool {
		return p.User != nil && p.User.Id == guestID
	})

	doJSON(t, h, http.MethodPut, "/api/admin/users/"+guestID, token, map[string]any{
		"password": "GuestPassword2!",
		"disabled": true,
	})
	waitEvent(webhook.EventUserPasswordChanged, func(p webhook.Payload) bool {
		return p.User != nil && p.User.Id == guestID
	})
	waitEvent(webhook.EventUserLockedOut, func(p webhook.Payload) bool {
		return p.User != nil && p.User.Id == guestID
	})
	waitEvent(webhook.EventUserPolicyUpdated, func(p webhook.Payload) bool {
		return p.User != nil && p.User.Id == guestID
	})

	doJSON(t, h, http.MethodDelete, "/api/admin/users/"+guestID, token, nil)
	waitEvent(webhook.EventUserDeleted, func(p webhook.Payload) bool {
		return p.User != nil && p.User.Id == guestID
	})

	// 8. Backup completed & external Emby Notifications/Admin API.
	rec = doJSON(t, h, http.MethodPost, "/api/admin/backups", token, map[string]any{
		"format": "portable-zip",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create backup failed: %d %s", rec.Code, rec.Body.String())
	}
	waitEvent(webhook.EventBackupCompleted, nil)

	rec = doJSON(t, h, http.MethodPost, "/emby/Notifications/Admin", token, map[string]any{
		"Name":        "External Alert",
		"Description": "Triggered via Emby API",
		"Level":       "Normal",
	})
	if rec.Code != http.StatusNoContent {
		t.Fatalf("external notification failed: %d %s", rec.Code, rec.Body.String())
	}
	waitEvent(webhook.EventExternalNotification, func(p webhook.Payload) bool {
		return p.Title == "External Alert" && p.Description == "Triggered via Emby API"
	})

	// 9. Delete webhook via Admin API.
	rec = doJSON(t, h, http.MethodDelete, "/api/admin/webhooks/"+whID, token, nil)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("delete webhook failed: %d %s", rec.Code, rec.Body.String())
	}
}
