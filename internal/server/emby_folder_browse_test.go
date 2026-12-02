package server_test

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestEmbyFolderBrowsing reproduces the reported bug: clicking a folder inside a
// media library returned movies instead of the folder's contents.
//
// A movies library holding
//
//	媒体库/
//	  漫威系列/          <- grouping directory, must be browsable
//	    钢铁侠 (2008)/   <- single movie directory (collapses into the movie)
//	      *.strm
//	  盗梦空间 (2010)/   <- single movie directory at the library root
//	    *.strm
//
// must list the folder 漫威系列 plus the movie 盗梦空间 at library level, and
// browsing 漫威系列 must return 钢铁侠 (not the library listing).
func TestEmbyFolderBrowsing(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "{{SECRET_y8ejvbmx}}",
		"server_name": "EmbyLite Folders",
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

	root := filepath.Join(tmp, "library")
	groupDir := filepath.Join(root, "漫威系列")
	ironDir := filepath.Join(groupDir, "钢铁侠 (2008)")
	inceptionDir := filepath.Join(root, "盗梦空间 (2010)")
	for _, dir := range []string{ironDir, inceptionDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(ironDir, "钢铁侠 (2008).strm"), []byte("https://example.com/ironman.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inceptionDir, "盗梦空间 (2010).strm"), []byte("https://example.com/inception.mp4\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name": "电影", "kind": "movies", "paths": []string{root},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create movie lib failed: %d %s", rec.Code, rec.Body.String())
	}
	var mvLib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &mvLib)
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries/"+mvLib.ID+"/scan?sync=true", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("scan failed: %d %s", rec.Code, rec.Body.String())
	}

	type item struct {
		ID       string `json:"Id"`
		Name     string `json:"Name"`
		Type     string `json:"Type"`
		IsFolder bool   `json:"IsFolder"`
		ParentID string `json:"ParentId"`
		ChildCount int  `json:"ChildCount"`
	}
	listItems := func(path string) []item {
		t.Helper()
		rec := doJSON(t, h, http.MethodGet, path, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s", path, rec.Code, rec.Body.String())
		}
		var resp struct {
			Items            []item `json:"Items"`
			TotalRecordCount int    `json:"TotalRecordCount"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%s invalid json: %v body=%s", path, err, rec.Body.String())
		}
		return resp.Items
	}

	// 1. Library listing: the grouping folder and the flat movie, both present.
	items := listItems("/emby/Users/" + uid + "/Items?ParentId=" + mvLib.ID + "&Limit=50")
	var folderID string
	var movieSeen bool
	for _, it := range items {
		switch it.Name {
		case "漫威系列":
			if it.Type != "Folder" || !it.IsFolder {
				t.Fatalf("grouping directory should be a Folder item: %+v", it)
			}
			folderID = it.ID
			if it.ChildCount == 0 {
				t.Fatalf("folder should report a ChildCount: %+v", it)
			}
		case "盗梦空间":
			movieSeen = true
		}
	}
	if folderID == "" {
		t.Fatalf("library listing did not return the folder: %+v", items)
	}
	if !movieSeen {
		t.Fatalf("library listing lost the flat movie: %+v", items)
	}

	// 2. What an Emby client sends when opening a folder in folder mode. Before the
	// fix this returned the library's movies instead of the folder contents.
	folderItems := listItems("/emby/Users/" + uid + "/Items?ParentId=" + folderID +
		"&IncludeItemTypes=Movie,Series,Video,Folder&SortBy=IsFolder,Filename,SortName&SortOrder=Ascending&Limit=50")
	if len(folderItems) != 1 {
		t.Fatalf("expected 1 item inside the folder, got %d: %+v", len(folderItems), folderItems)
	}
	if folderItems[0].Name != "钢铁侠" || folderItems[0].Type != "Movie" {
		t.Fatalf("folder contents mismatch: %+v", folderItems[0])
	}
	if folderItems[0].ParentID != folderID {
		t.Fatalf("folder child should hang under the folder, got %q", folderItems[0].ParentID)
	}

	// 3. /Items/<folder>/Children (used by Emby clients) must agree.
	children := listItems("/emby/Items/" + folderID + "/Children?Limit=50")
	if len(children) != 1 || children[0].Name != "钢铁侠" {
		t.Fatalf("children endpoint mismatch: %+v", children)
	}

	// 4. Folder detail must be resolvable and describe itself as a Folder.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items/"+folderID, tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("folder detail failed: %d %s", rec.Code, rec.Body.String())
	}
	var detail item
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("parse folder detail: %v", err)
	}
	if detail.Type != "Folder" || !detail.IsFolder || detail.Name != "漫威系列" {
		t.Fatalf("folder detail mismatch: %+v", detail)
	}

	// 5. Filters scoped to a folder must not be empty just because the ParentId is
	// not a library id.
	rec = doJSON(t, h, http.MethodGet, "/emby/Items/Filters?ParentId="+folderID, tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("filters failed: %d %s", rec.Code, rec.Body.String())
	}
}
