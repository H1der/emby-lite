package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestWebHomeSectionsAndServerTiming(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Sections",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{"Username": "admin", "Pw": "SecretPass123!"})
	var login struct {
		AccessToken string `json:"AccessToken"`
		User        struct {
			ID string `json:"Id"`
		} `json:"User"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &login)
	tok, uid := login.AccessToken, login.User.ID

	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{"name": "电影", "kind": "movies", "paths": []string{"/media/movies"}})
	var lib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &lib)
	now := time.Now().UTC()
	if err := srv.DB.Gorm.Create(&model.Item{
		ID: "home-mov", LibraryID: lib.ID, ParentID: lib.ID, Type: "Movie", Name: "Home Movie",
		SortName: "home movie", Overview: "Overview", RuntimeTicks: 7200 * 1e7,
		ScanKey: "home-mov", RandomKey: "r-home", AddedAt: now, CreatedAt: now, UpdatedAt: now,
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := srv.DB.Gorm.Create(&model.ItemImage{
		ID: "home-mov-img", ItemID: "home-mov", Kind: "Backdrop", IndexNum: 0, SourceType: "local",
		SourceRef: "/tmp/home.jpg", Tag: "home-tag",
	}).Error; err != nil {
		t.Fatal(err)
	}

	// Full legacy response remains intact and carries timing.
	rec = doJSON(t, h, http.MethodGet, "/api/web/home", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("full webhome status=%d body=%s", rec.Code, rec.Body.String())
	}
	var full map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &full)
	for _, key := range []string{"views", "resume", "next_up", "latest", "featured", "counts"} {
		if _, ok := full[key]; !ok {
			t.Fatalf("full webhome missing %q: %s", key, rec.Body.String())
		}
	}
	if st := rec.Header().Get("Server-Timing"); !strings.Contains(st, "webhome;dur=") || !strings.Contains(st, "views;dur=") {
		t.Fatalf("missing Server-Timing on webhome: %q", st)
	}

	// Partial sections: only requested keys and no redundant component work.
	rec = doJSON(t, h, http.MethodGet, "/api/web/home?sections=views,latest,featured", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("partial webhome status=%d body=%s", rec.Code, rec.Body.String())
	}
	var partial map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &partial)
	if len(partial) != 3 || partial["views"] == nil || partial["latest"] == nil || partial["featured"] == nil {
		t.Fatalf("unexpected partial payload keys: %v body=%s", keysOf(partial), rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, "/api/web/home?sections=resume,counts,next_up", tok, nil)
	var partial2 map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &partial2)
	if len(partial2) != 3 || partial2["resume"] == nil || partial2["counts"] == nil || partial2["next_up"] == nil {
		t.Fatalf("unexpected partial2 payload keys: %v body=%s", keysOf(partial2), rec.Body.String())
	}
	// Empty sections parameter behaves like the full package.
	rec = doJSON(t, h, http.MethodGet, "/api/web/home?sections=", tok, nil)
	var full2 map[string]json.RawMessage
	_ = json.Unmarshal(rec.Body.Bytes(), &full2)
	if len(full2) != 6 {
		t.Fatalf("expected full package for empty sections, got %v", keysOf(full2))
	}
	// Non-whitelisted section is rejected.
	rec = doJSON(t, h, http.MethodGet, "/api/web/home?sections=views,secrets", tok, nil)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid section, got %d body=%s", rec.Code, rec.Body.String())
	}

	// Server-Timing on Views / Resume / Filters endpoints.
	for _, tc := range []struct {
		path string
		name string
	}{
		{"/emby/Users/" + uid + "/Views", "views;dur="},
		{"/emby/Users/" + uid + "/Items/Resume?MediaTypes=Video", "resume;dur="},
		{"/emby/Items/Filters?ParentId=" + lib.ID, "filters;dur="},
	} {
		rec = doJSON(t, h, http.MethodGet, tc.path, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", tc.path, rec.Code, rec.Body.String())
		}
		if st := rec.Header().Get("Server-Timing"); !strings.Contains(st, tc.name) {
			t.Fatalf("%s missing %q in Server-Timing: %q", tc.path, tc.name, st)
		}
	}
}

func keysOf(m map[string]json.RawMessage) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}
