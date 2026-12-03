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
		ID         string `json:"Id"`
		Name       string `json:"Name"`
		Type       string `json:"Type"`
		IsFolder   bool   `json:"IsFolder"`
		ParentID   string `json:"ParentId"`
		ChildCount int    `json:"ChildCount"`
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

// TestEmbyFolderTabSortOrder reproduces the reported client symptom: the client
// opens its "folders" tab with SortBy=IsFolder,Filename,SortName and
// SortOrder=Ascending, and got back series instead of folders. Emby's
// IsFolderComparer ranks containers (IsFolder=true) at 0 so ascending order
// lists them first.
func TestEmbyFolderTabSortOrder(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "{{SECRET_y8ejvbmx}}",
		"server_name": "EmbyLite FolderTab",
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

	// Mirrors the real library layout on the server: a grouping directory that holds
	// one directory per series, plus a scraper "metadata" directory that must never
	// be listed.
	root := filepath.Join(tmp, "tv")
	groupDir := filepath.Join(root, "生活大爆炸")
	s1Dir := filepath.Join(groupDir, "生活大爆炸S01")
	s2Dir := filepath.Join(groupDir, "生活大爆炸S02")
	metadataDir := filepath.Join(s1Dir, "metadata")
	// A series that sits directly at the library root, exactly like the real
	// server where most shows are not wrapped in a grouping directory. This is
	// what used to rank ahead of the folder in the client's folders tab.
	looseSeasonDir := filepath.Join(root, "A计划", "Season 1")
	for _, dir := range []string{s1Dir, s2Dir, metadataDir, looseSeasonDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for path, body := range map[string]string{
		filepath.Join(s1Dir, "生活大爆炸.S01E01.strm"):        "https://example.com/s01e01.mp4\n",
		filepath.Join(s2Dir, "生活大爆炸.S02E01.strm"):        "https://example.com/s02e01.mp4\n",
		filepath.Join(metadataDir, "poster.json"):              "{}",
		filepath.Join(looseSeasonDir, "A计划.S01E01.strm"): "https://example.com/ajh01.mp4\n",
	} {
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name": "电视节目", "kind": "tvshows", "paths": []string{root},
		// Two series that differ only by season would be merged by auto-grouping;
		// this test is about folder listing, so keep consolidation out of the way.
		"auto_group_series": false, "auto_merge_versions": false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create tv lib failed: %d %s", rec.Code, rec.Body.String())
	}
	var tvLib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tvLib)
	if rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries/"+tvLib.ID+"/scan?sync=true", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("scan failed: %d %s", rec.Code, rec.Body.String())
	}

	type item struct {
		ID       string `json:"ID"`
		Name     string `json:"Name"`
		Type     string `json:"Type"`
		IsFolder bool   `json:"IsFolder"`
		ParentID string `json:"ParentId"`
	}
	// The exact request the client sends for its folders tab.
	path := "/emby/Users/" + uid + "/Items?ParentId=" + tvLib.ID +
		"&IncludeItemTypes=Movie,Series,Video,Folder&SortBy=IsFolder,Filename,SortName&SortOrder=Ascending&Limit=30"
	rec = doJSON(t, h, http.MethodGet, path, tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("folder tab query failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Items []item `json:"Items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(resp.Items) == 0 {
		t.Fatalf("folder tab returned nothing")
	}
	// The first entry must be the browsable directory, not a series. A series
	// that lives at the library root (A计划, which sorts before 生活大爆炸 by
	// path) is the case that regressed on the real server: is_folder is true
	// for both Series and Folder, so ranking on is_folder alone let Filename
	// decide and the series came first.
	if resp.Items[0].Type != "Folder" || resp.Items[0].Name != "生活大爆炸" {
		t.Fatalf("folders must sort before series in ascending order, first item was %+v (all: %+v)", resp.Items[0], resp.Items)
	}
	if len(resp.Items) != 2 {
		t.Fatalf("expected the folder plus the root-level series, got %+v", resp.Items)
	}
	if resp.Items[1].Type != "Series" {
		t.Fatalf("the root-level series should follow the folder, got %+v", resp.Items[1])
	}
	// metadata directories are scraper artefacts and must never be listed.
	for _, it := range resp.Items {
		if it.Name == "metadata" {
			t.Fatalf("metadata directory must be ignored: %+v", it)
		}
	}

	// Opening that folder must list its series, not the whole library.
	folderID := resp.Items[0].ID
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+folderID+
		"&IncludeItemTypes=Movie,Series,Video,Folder&SortBy=IsFolder,Filename,SortName&SortOrder=Ascending&Limit=30", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("folder contents failed: %d %s", rec.Code, rec.Body.String())
	}
	var inner struct {
		Items []item `json:"Items"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &inner); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(inner.Items) != 2 {
		t.Fatalf("folder should contain the two series, got %+v", inner.Items)
	}
	for _, it := range inner.Items {
		if it.Type != "Series" {
			t.Fatalf("folder should only contain series, got %+v", it)
		}
		if it.ParentID != folderID {
			t.Fatalf("series should hang under the folder %q, got %q", folderID, it.ParentID)
		}
	}
}

// TestEmbyFolderBrowsingMultiParentItems covers libraries migrated from Emby where
// an item lives in more than one place: Emby's AncestorIds2 lets an episode hang
// under a Season while its file still sits inside a directory that is also a
// browsable folder. emby-lite stores a single parent_id, so the folder used to
// come back empty. Browsing it must fall back to the directory and report the
// child count accordingly.
func TestEmbyFolderBrowsingMultiParentItems(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "{{SECRET_y8ejvbmx}}",
		"server_name": "EmbyLite MultiParent",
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

	root := filepath.Join(tmp, "tv")
	seriesDir := filepath.Join(root, "英雄联盟")
	seasonDir := filepath.Join(seriesDir, "Season 2")
	if err := os.MkdirAll(seasonDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Arcane.S02E01.strm", "Arcane.S02E02.strm"} {
		if err := os.WriteFile(filepath.Join(seasonDir, name), []byte("https://example.com/e.mp4\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name": "电视节目", "kind": "tvshows", "paths": []string{root},
		"auto_group_series": false, "auto_merge_versions": false,
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create tv lib failed: %d %s", rec.Code, rec.Body.String())
	}
	var tvLib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tvLib)
	if rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries/"+tvLib.ID+"/scan?sync=true", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("scan failed: %d %s", rec.Code, rec.Body.String())
	}

	// Simulate the migrated shape: a folder whose directory holds the episodes,
	// while those episodes stay parented to their season.
	var season struct {
		ID      string
		DirPath string
	}
	if err := srv.DB.Gorm.Table("items").
		Select("id, dir_path").
		Where("library_id = ? AND type = ? AND soft_deleted_at IS NULL", tvLib.ID, "Season").
		Scan(&season).Error; err != nil {
		t.Fatalf("load season: %v", err)
	}
	if season.ID == "" {
		t.Fatalf("season item missing")
	}
	folderID := "multi-parent-folder"
	if err := srv.DB.Gorm.Exec(`INSERT INTO items (id, library_id, parent_id, type, name, sort_name, is_folder, dir_path, scan_key, random_key, added_at, created_at, updated_at)
		VALUES (?, ?, ?, 'Folder', ?, ?, ?, ?, ?, ?, datetime('now'), datetime('now'), datetime('now'))`,
		folderID, tvLib.ID, tvLib.ID, "英雄联盟S02", "英雄联盟S02", true, season.DirPath,
		"folder:"+tvLib.ID+":"+season.DirPath, "rnd-multiparent").Error; err != nil {
		t.Fatalf("insert folder: %v", err)
	}

	type item struct {
		ID       string `json:"ID"`
		Name     string `json:"Name"`
		Type     string `json:"Type"`
		ParentID string `json:"ParentId"`
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+folderID+
		"&IncludeItemTypes=Movie,Series,Video,Folder&SortBy=IsFolder,Filename,SortName&SortOrder=Ascending&Limit=30", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("folder browse failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Items            []item `json:"Items"`
		TotalRecordCount int    `json:"TotalRecordCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("parse: %v", err)
	}
	if resp.TotalRecordCount != 2 || len(resp.Items) != 2 {
		t.Fatalf("folder should list the two episodes living in its directory, got total=%d items=%+v", resp.TotalRecordCount, resp.Items)
	}
	for _, it := range resp.Items {
		if it.Type != "Episode" {
			t.Fatalf("expected episodes inside the folder, got %+v", it)
		}
	}

	// The folder card must advertise that content.
	rec = doJSON(t, h, http.MethodGet, "/emby/Items/"+folderID, tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("folder detail failed: %d %s", rec.Code, rec.Body.String())
	}
	var detail struct {
		ChildCount int `json:"ChildCount"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &detail); err != nil {
		t.Fatalf("parse detail: %v", err)
	}
	if detail.ChildCount != 2 {
		t.Fatalf("folder ChildCount should count directory items, got %d", detail.ChildCount)
	}
}

// TestEmbyMultiRootLibraryScopesRootFolders verifies that querying a multi-root
// library non-recursively returns only that library's own physical root folders
// (never leaking roots from sibling libraries), while a recursive media query
// returns the library's series directly without Folder entries.
func TestEmbyMultiRootLibraryScopesRootFolders(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "{{SECRET_y8ejvbmx}}",
		"server_name": "EmbyLite MultiRoot",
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

	tvRootA := filepath.Join(tmp, "tv-a")
	tvRootB := filepath.Join(tmp, "tv-b")
	mvRoot := filepath.Join(tmp, "movies")
	for _, dir := range []string{
		filepath.Join(tvRootA, "剧集A", "Season 1"),
		filepath.Join(tvRootB, "剧集B", "Season 1"),
		filepath.Join(mvRoot, "电影A (2024)"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(tvRootA, "剧集A", "Season 1", "ShowA.S01E01.strm"): "https://example.com/a1.mp4\n",
		filepath.Join(tvRootB, "剧集B", "Season 1", "ShowB.S01E01.strm"): "https://example.com/b1.mp4\n",
		filepath.Join(mvRoot, "电影A (2024)", "电影A (2024).strm"):         "https://example.com/m1.mp4\n",
	} {
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	var tvLib, mvLib struct {
		ID string `json:"id"`
	}
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name": "电视节目", "kind": "tvshows", "paths": []string{tvRootA, tvRootB},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create tv lib: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &tvLib)

	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name": "电影", "kind": "movies", "paths": []string{mvRoot},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create movie lib: %d %s", rec.Code, rec.Body.String())
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &mvLib)

	for _, id := range []string{tvLib.ID, mvLib.ID} {
		if rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries/"+id+"/scan?sync=true", tok, nil); rec.Code != http.StatusOK {
			t.Fatalf("scan %s failed: %d %s", id, rec.Code, rec.Body.String())
		}
	}

	type item struct {
		ID   string `json:"Id"`
		Name string `json:"Name"`
		Type string `json:"Type"`
	}
	// Non-recursive folder tab on multi-root TV library must return ONLY its 2 roots (not movies root).
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+tvLib.ID+"&IncludeItemTypes=Movie,Series,Video,Folder&Limit=50", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("multi-root folder tab failed: %d %s", rec.Code, rec.Body.String())
	}
	var folderResp struct {
		Items []item `json:"Items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &folderResp)
	if len(folderResp.Items) != 2 {
		t.Fatalf("expected 2 root folders for TV library, got %d: %+v", len(folderResp.Items), folderResp.Items)
	}
	for _, it := range folderResp.Items {
		if it.Type != "Folder" || it.Name == "movies" {
			t.Fatalf("unexpected item in TV root folder listing: %+v", it)
		}
	}

	// Recursive Web/client media query on multi-root TV library returns the 2 Series and no Folders.
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+uid+"/Items?ParentId="+tvLib.ID+"&Recursive=true&IncludeItemTypes=Series&Limit=50", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("recursive tv query failed: %d %s", rec.Code, rec.Body.String())
	}
	var mediaResp struct {
		Items []item `json:"Items"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &mediaResp)
	if len(mediaResp.Items) != 2 {
		t.Fatalf("expected 2 series from recursive TV query, got %d: %+v", len(mediaResp.Items), mediaResp.Items)
	}
	for _, it := range mediaResp.Items {
		if it.Type != "Series" {
			t.Fatalf("expected only Series items, got %+v", it)
		}
	}
}
