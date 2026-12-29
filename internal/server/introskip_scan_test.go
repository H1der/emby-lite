package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestIntroSkipScanDefaultAllLibrariesAndSingleLibrary(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	tok := loginAdmin(t, h)

	// No TV libraries yet: explicit 400 instead of enqueueing an empty scan.
	rec := doJSON(t, h, http.MethodPost, "/api/admin/introskip/scan", tok, map[string]any{})
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "没有可扫描的剧集媒体库") {
		t.Fatalf("empty default scan: want 400 with no-library message, got %d %s", rec.Code, rec.Body.String())
	}

	now := time.Now().UTC()
	if err := srv.DB.Gorm.Create(&model.Library{
		ID: "lib-tv-scan", Name: "剧集", Kind: "tvshows", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("create tv library: %v", err)
	}
	if err := srv.DB.Gorm.Create(&model.Library{
		ID: "lib-movies-scan", Name: "电影", Kind: "movies", PathsJSON: "[]", CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatalf("create movie library: %v", err)
	}

	enqueue := func(body map[string]any) model.BackgroundTask {
		t.Helper()
		rec := doJSON(t, h, http.MethodPost, "/api/admin/introskip/scan", tok, body)
		if rec.Code != http.StatusAccepted {
			t.Fatalf("scan %v: want 202, got %d %s", body, rec.Code, rec.Body.String())
		}
		var resp struct {
			TaskID string `json:"task_id"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || resp.TaskID == "" {
			t.Fatalf("scan response missing task_id: %s err=%v", rec.Body.String(), err)
		}
		return *waitTaskFinished(t, srv.Tasks, resp.TaskID)
	}

	defaultTask := enqueue(map[string]any{})
	if defaultTask.Status != "completed" {
		t.Fatalf("default all-libraries scan task failed: status=%s err=%q", defaultTask.Status, defaultTask.Error)
	}
	var defaultPayload struct {
		LibraryIDs []string `json:"library_ids"`
	}
	if err := json.Unmarshal([]byte(defaultTask.PayloadJSON), &defaultPayload); err != nil {
		t.Fatalf("decode default scan payload %q: %v", defaultTask.PayloadJSON, err)
	}
	if len(defaultPayload.LibraryIDs) != 1 || defaultPayload.LibraryIDs[0] != "lib-tv-scan" {
		t.Fatalf("default scan should target all tvshows/mixed libraries only, got %+v", defaultPayload.LibraryIDs)
	}

	singleTask := enqueue(map[string]any{"library_id": "lib-tv-scan"})
	if singleTask.Status != "completed" {
		t.Fatalf("single-library scan task failed: status=%s err=%q", singleTask.Status, singleTask.Error)
	}
	var singlePayload struct {
		LibraryIDs []string `json:"library_ids"`
		LibraryID  string   `json:"library_id"`
	}
	if err := json.Unmarshal([]byte(singleTask.PayloadJSON), &singlePayload); err != nil {
		t.Fatalf("decode single scan payload %q: %v", singleTask.PayloadJSON, err)
	}
	if singlePayload.LibraryID != "lib-tv-scan" && (len(singlePayload.LibraryIDs) != 1 || singlePayload.LibraryIDs[0] != "lib-tv-scan") {
		t.Fatalf("single-library scan payload mismatch: id=%q ids=%+v", singlePayload.LibraryID, singlePayload.LibraryIDs)
	}
}
