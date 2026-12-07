package server_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"emby-lite/internal/model"
)

// TestEmbyCollectionsRail covers the two halves of the 合集 compatibility fix:
// an unscoped BoxSet listing must not leak the global collection list, and item
// details must carry BaseItemDto.Collections (empty array, never null).
func TestEmbyCollectionsRail(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "collect-pass-123",
		"server_name": "EmbyLite Collections",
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
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create movie lib failed: %d %s", rec.Code, rec.Body.String())
	}
	var mvLib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &mvLib)

	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name": "合集", "kind": "boxsets", "paths": []string{},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create boxset lib failed: %d %s", rec.Code, rec.Body.String())
	}
	var bsLib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &bsLib)

	now := time.Now().UTC()
	member := model.Item{
		ID: "col-mov-member", LibraryID: mvLib.ID, ParentID: mvLib.ID, Type: "Movie",
		Name: "碟中谍", SortName: "dietangdie", Year: 1996,
		ScanKey: "col:m1", RandomKey: "r1", AddedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	loose := model.Item{
		ID: "col-mov-loose", LibraryID: mvLib.ID, ParentID: mvLib.ID, Type: "Movie",
		Name: "独立电影", SortName: "dulidianying", Year: 2001,
		ScanKey: "col:m2", RandomKey: "r2", AddedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	boxSet := model.Item{
		ID: "col-bs-1", LibraryID: bsLib.ID, ParentID: bsLib.ID, Type: "BoxSet",
		Name: "碟中谍（系列）", SortName: "dietangdiexilie", IsFolder: true,
		ScanKey: "col:bs1", RandomKey: "r3", AddedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	otherBoxSet := model.Item{
		ID: "col-bs-2", LibraryID: bsLib.ID, ParentID: bsLib.ID, Type: "BoxSet",
		Name: "007（系列）", SortName: "007xilie", IsFolder: true,
		ScanKey: "col:bs2", RandomKey: "r4", AddedAt: now, CreatedAt: now, UpdatedAt: now,
	}
	for _, it := range []*model.Item{&member, &loose, &boxSet, &otherBoxSet} {
		if err := srv.DB.Gorm.Create(it).Error; err != nil {
			t.Fatal(err)
		}
	}
	for _, bs := range []*model.Item{&boxSet, &otherBoxSet} {
		if err := srv.DB.Gorm.Create(&model.BoxSet{
			ID: bs.ID, LibraryID: bsLib.ID, Name: bs.Name, SortName: bs.SortName,
			CreatedAt: now, UpdatedAt: now,
		}).Error; err != nil {
			t.Fatal(err)
		}
	}
	if err := srv.DB.Gorm.Create(&model.BoxSetItem{
		BoxSetID: boxSet.ID, ItemID: member.ID, SortIdx: 0,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// 1. An unscoped BoxSet/Playlist listing (without ListItemIds or ParentId) must be empty.
	for _, path := range []string{
		"/emby/Users/" + uid + "/Items?Recursive=true&IncludeItemTypes=BoxSet&Limit=20",
		"/emby/Items?Recursive=true&IncludeItemTypes=BoxSet&Limit=20",
		"/emby/Users/" + uid + "/Items?ParentId=root&IncludeItemTypes=BoxSet&Limit=20",
		"/emby/Users/" + uid + "/Items?Recursive=true&IncludeItemTypes=Playlist,BoxSet&Limit=20",
		"/emby/Users/" + uid + "/Items?Recursive=true&IncludeItemTypes=BoxSet,Playlist&Limit=20",
	} {
		rec = doJSON(t, h, http.MethodGet, path, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var resp struct {
			Items            []any `json:"Items"`
			TotalRecordCount int   `json:"TotalRecordCount"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s invalid json: %v body=%s", path, err, rec.Body.String())
		}
		if len(resp.Items) != 0 || resp.TotalRecordCount != 0 {
			t.Fatalf("%s leaked global box sets: items=%d total=%d body=%s", path, len(resp.Items), resp.TotalRecordCount, rec.Body.String())
		}
	}

	// 2. Browsing the 合集 library itself still works.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+bsLib.ID+"&Recursive=true&IncludeItemTypes=BoxSet&Limit=20", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("boxset library listing failed: %d %s", rec.Code, rec.Body.String())
	}
	var listResp struct {
		Items            []map[string]any `json:"Items"`
		TotalRecordCount int              `json:"TotalRecordCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("parse boxset listing: %v", err)
	}
	if len(listResp.Items) != 2 || listResp.Items[0]["Name"] != "007（系列）" || listResp.Items[1]["Name"] != "碟中谍（系列）" {
		t.Fatalf("boxset library listing mismatch: %s", rec.Body.String())
	}

	// 3. A member item reports its collections; an unrelated item reports an empty array.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items/"+member.ID, tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("member detail failed: %d %s", rec.Code, rec.Body.String())
	}
	var memberDTO map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &memberDTO); err != nil {
		t.Fatalf("parse member detail: %v", err)
	}
	rawCollections, ok := memberDTO["Collections"]
	if !ok {
		t.Fatalf("member detail missing Collections: %s", rec.Body.String())
	}
	collections, ok := rawCollections.([]any)
	if !ok || len(collections) != 1 {
		t.Fatalf("Collections = %#v, want one entry", rawCollections)
	}
	entry, _ := collections[0].(map[string]any)
	if entry["Name"] != "碟中谍（系列）" {
		t.Fatalf("collection name = %#v", entry["Name"])
	}
	if _, ok := entry["Id"].(float64); !ok {
		t.Fatalf("collection Id must be numeric: %#v", entry["Id"])
	}

	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items/"+loose.ID, tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("loose detail failed: %d %s", rec.Code, rec.Body.String())
	}
	var looseDTO map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &looseDTO); err != nil {
		t.Fatalf("parse loose detail: %v", err)
	}
	emptyCollections, ok := looseDTO["Collections"].([]any)
	if !ok {
		t.Fatalf("Collections must be an array, got %#v", looseDTO["Collections"])
	}
	if len(emptyCollections) != 0 {
		t.Fatalf("Collections = %#v, want empty", emptyCollections)
	}

	// 4. Yamby movie detail page queries ListItemIds=<itemId> with IncludeItemTypes=Playlist,BoxSet.
	// A non-member movie must get 0 items (never leak unrelated collections), even with ParentId set.
	for _, path := range []string{
		"/emby/Users/" + uid + "/Items?Limit=20&IncludeItemTypes=Playlist,BoxSet&ListItemIds=" + loose.ID + "&SortBy=SortName&Recursive=true",
		"/emby/Users/" + uid + "/Items?Limit=20&IncludeItemTypes=BoxSet&ListItemIds=" + loose.ID + "&Recursive=true",
		"/emby/Users/" + uid + "/Items?ParentId=" + bsLib.ID + "&Limit=20&IncludeItemTypes=BoxSet&ListItemIds=" + loose.ID + "&Recursive=true",
	} {
		rec = doJSON(t, h, http.MethodGet, path, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var resp struct {
			Items            []any `json:"Items"`
			TotalRecordCount int   `json:"TotalRecordCount"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s invalid json: %v body=%s", path, err, rec.Body.String())
		}
		if len(resp.Items) != 0 || resp.TotalRecordCount != 0 {
			t.Fatalf("%s leaked collections for non-member: items=%d total=%d body=%s", path, len(resp.Items), resp.TotalRecordCount, rec.Body.String())
		}
	}

	// 5. A member movie queried via ListItemIds must return ONLY the box sets that contain it.
	for _, path := range []string{
		"/emby/Users/" + uid + "/Items?Limit=20&IncludeItemTypes=Playlist,BoxSet&ListItemIds=" + member.ID + "&SortBy=SortName&Recursive=true",
		"/emby/Users/" + uid + "/Items?Limit=20&IncludeItemTypes=BoxSet&ListItemIds=" + member.ID + "&Recursive=true",
	} {
		rec = doJSON(t, h, http.MethodGet, path, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var resp struct {
			Items            []map[string]any `json:"Items"`
			TotalRecordCount int              `json:"TotalRecordCount"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s invalid json: %v body=%s", path, err, rec.Body.String())
		}
		if len(resp.Items) != 1 || resp.TotalRecordCount != 1 || resp.Items[0]["Id"] != boxSet.ID || resp.Items[0]["Name"] != "碟中谍（系列）" {
			t.Fatalf("%s unexpected member boxsets: %s", path, rec.Body.String())
		}
	}
}
