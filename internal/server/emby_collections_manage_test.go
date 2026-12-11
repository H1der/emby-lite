package server_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/collections"
	"emby-lite/internal/model"
)

type collectionListResp struct {
	Items []struct {
		ID   string `json:"Id"`
		Name string `json:"Name"`
		Type string `json:"Type"`
	} `json:"Items"`
	TotalRecordCount int `json:"TotalRecordCount"`
}

// TestEmbyManualAndAutoCollections covers POST /Collections, add/remove members,
// auto_add_to_collection grouping and CollapseBoxSetItems.
func TestEmbyManualAndAutoCollections(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "collect-pass-123",
		"server_name": "EmbyLite Collections Manage",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	var setupResp struct {
		AccessToken string `json:"access_token"`
		User        struct {
			ID string `json:"id"`
		} `json:"user"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &setupResp); err != nil {
		t.Fatalf("parse setup: %v", err)
	}
	tok, uid := setupResp.AccessToken, setupResp.User.ID

	mvDir := filepath.Join(tmp, "movies")
	if err := os.MkdirAll(mvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name": "电影", "kind": "movies", "paths": []string{mvDir},
		"metadata_options": map[string]any{
			"metadata_fetchers":      []string{"local_nfo"},
			"image_fetchers":         []string{"local_images"},
			"auto_add_to_collection": true,
		},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create movie lib failed: %d %s", rec.Code, rec.Body.String())
	}
	var mvLib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &mvLib)

	now := time.Now().UTC()
	seed := func(id, name, collection string) {
		it := model.Item{
			ID: id, LibraryID: mvLib.ID, ParentID: mvLib.ID, Type: "Movie",
			Name: name, SortName: name, Year: 2000,
			CollectionName: collection,
			ScanKey:        "mc:" + id, RandomKey: id, AddedAt: now, CreatedAt: now, UpdatedAt: now,
		}
		if err := srv.DB.Gorm.Create(&it).Error; err != nil {
			t.Fatal(err)
		}
	}
	seed("mc-1", "Alpha 1", "Alpha Series")
	seed("mc-2", "Alpha 2", "Alpha Series")
	seed("mc-3", "Loose", "")
	seed("mc-4", "Lonely Sequel", "Single Series")

	members := func(collectionID string) []string {
		rec := doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+collectionID, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("list members: %d %s", rec.Code, rec.Body.String())
		}
		var resp collectionListResp
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(resp.Items))
		for _, it := range resp.Items {
			out = append(out, it.ID)
		}
		return out
	}

	// Validation errors.
	if rec = doJSON(t, h, http.MethodPost, "/emby/Collections?Ids=mc-3", tok, nil); rec.Code != http.StatusBadRequest {
		t.Fatalf("missing Name should be 400, got %d %s", rec.Code, rec.Body.String())
	}
	if rec = doJSON(t, h, http.MethodPost, "/emby/Collections?Name=Bad&Ids=does-not-exist", tok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown item should be 404, got %d %s", rec.Code, rec.Body.String())
	}

	// Create; the boxsets library is created on demand.
	rec = doJSON(t, h, http.MethodPost, "/emby/Collections?Name=Manual&Ids=mc-3,mc-1", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("create collection: %d %s", rec.Code, rec.Body.String())
	}
	var created struct {
		ID string `json:"Id"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("bad create response: %s", rec.Body.String())
	}
	var boxLibs int64
	srv.DB.Gorm.Model(&model.Library{}).Where("kind = ?", "boxsets").Count(&boxLibs)
	if boxLibs != 1 {
		t.Fatalf("expected exactly one boxsets library, got %d", boxLibs)
	}
	if got := members(created.ID); len(got) != 2 {
		t.Fatalf("expected 2 members after create, got %v", got)
	}

	// Add is idempotent; remove drops the membership.
	path := "/emby/Collections/" + created.ID + "/Items?Ids=mc-1,mc-2"
	for i := 0; i < 2; i++ {
		if rec = doJSON(t, h, http.MethodPost, path, tok, nil); rec.Code != http.StatusNoContent {
			t.Fatalf("add to collection: %d %s", rec.Code, rec.Body.String())
		}
	}
	if got := members(created.ID); len(got) != 3 {
		t.Fatalf("expected 3 members after add, got %v", got)
	}
	if rec = doJSON(t, h, http.MethodDelete, "/emby/Collections/"+created.ID+"/Items?Ids=mc-1,mc-2", tok, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("remove from collection: %d %s", rec.Code, rec.Body.String())
	}
	if got := members(created.ID); len(got) != 1 || got[0] != "mc-3" {
		t.Fatalf("expected only mc-3 after remove, got %v", got)
	}
	if rec = doJSON(t, h, http.MethodPost, "/emby/Collections/nope/Items?Ids=mc-1", tok, nil); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown collection should be 404, got %d", rec.Code)
	}

	// Auto collection: two movies share a name -> created; the single one is not.
	res, err := collections.AutoCollect(srv.DB)
	if err != nil {
		t.Fatalf("AutoCollect: %v", err)
	}
	if res.Created != 1 || res.Added != 2 {
		t.Fatalf("AutoCollect result = %+v, want 1 created / 2 added", res)
	}
	res, err = collections.AutoCollect(srv.DB)
	if err != nil || res.Created != 0 || res.Added != 0 {
		t.Fatalf("second AutoCollect should be a no-op, got %+v err=%v", res, err)
	}
	var single int64
	srv.DB.Gorm.Model(&model.Item{}).Where("type = ? AND name = ?", "BoxSet", "Single Series").Count(&single)
	if single != 0 {
		t.Fatal("a collection must not be created for a single movie")
	}

	// CollapseBoxSetItems: members are replaced by their collections.
	base := "/emby/Users/" + uid + "/Items?ParentId=" + mvLib.ID + "&Recursive=true&IncludeItemTypes=Movie"
	rec = doJSON(t, h, http.MethodGet, base, tok, nil)
	var flat collectionListResp
	_ = json.Unmarshal(rec.Body.Bytes(), &flat)
	if flat.TotalRecordCount != 4 {
		t.Fatalf("flat listing should have 4 movies, got %d: %s", flat.TotalRecordCount, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodGet, base+"&CollapseBoxSetItems=true", tok, nil)
	var collapsed collectionListResp
	_ = json.Unmarshal(rec.Body.Bytes(), &collapsed)
	boxes, movies := 0, 0
	for _, it := range collapsed.Items {
		if it.Type == "BoxSet" {
			boxes++
		} else {
			movies++
		}
	}
	// Manual (mc-3) and Alpha Series (mc-1, mc-2) collections, plus the lonely movie.
	if boxes != 2 || movies != 1 || collapsed.TotalRecordCount != 3 {
		t.Fatalf("collapsed listing = %d boxsets / %d movies / total %d: %s", boxes, movies, collapsed.TotalRecordCount, rec.Body.String())
	}
}
