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

// TestEmbyUpgradedMultiRootLibraryFolderTabMatchesOriginalEmby reproduces the exact
// client screenshot mismatch: an upgraded multi-root library ("动漫" with 3 paths:
// 番剧, 动漫, 动漫) used to list all 220 series directly when upgraded without rescan,
// lacked inherited folder posters, sorted Filename by full path instead of base name,
// and bypassed root folders when Episode was included in IncludeItemTypes.
func TestEmbyUpgradedMultiRootLibraryFolderTabMatchesOriginalEmby(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "{{SECRET_y8ejvbmx}}",
		"server_name": "EmbyLite AnimeRoots",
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

	// Mirror the exact 3 roots of the user's 动漫 library:
	// /my_media/番剧, /my_netdisk/strm-link/Media/动漫, /my_netdisk/Media/动漫.
	// Note that "a_media/番剧" sorts before "z_netdisk/.../动漫" by full path,
	// so Filename ascending MUST still put 动漫, 动漫, 番剧 (matching Emby).
	rootBangumi := filepath.Join(tmp, "a_media", "番剧")
	rootAnime1 := filepath.Join(tmp, "z_netdisk", "strm-link", "Media", "动漫")
	rootAnime2 := filepath.Join(tmp, "z_netdisk", "Media", "动漫")

	showBangumi := filepath.Join(rootBangumi, "白圣女与黑牧师")
	showAnime1 := filepath.Join(rootAnime1, "七龙珠")
	showAnime2 := filepath.Join(rootAnime2, "夏日重现")

	// Minimal valid 1x1 PNG bytes for local poster.png so image endpoint can serve 200.
	tinyPNG := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d,
		0x49, 0x48, 0x44, 0x52, 0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4, 0x89, 0x00, 0x00, 0x00,
		0x0a, 0x49, 0x44, 0x41, 0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00, 0x00, 0x00, 0x00, 0x49,
		0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
	}

	for _, dir := range []string{
		filepath.Join(showBangumi, "Season 1"),
		filepath.Join(showAnime1, "Season 1"),
		filepath.Join(showAnime2, "Season 1"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string][]byte{
		filepath.Join(showBangumi, "Season 1", "S01E01.strm"): []byte("https://example.com/b1.mp4\n"),
		filepath.Join(showAnime1, "Season 1", "S01E01.strm"):  []byte("https://example.com/a1.mp4\n"),
		filepath.Join(showAnime2, "Season 1", "S01E01.strm"):  []byte("https://example.com/a2.mp4\n"),
		filepath.Join(showBangumi, "poster.png"):              tinyPNG,
		filepath.Join(showAnime1, "poster.png"):               tinyPNG,
		filepath.Join(showAnime2, "poster.png"):               tinyPNG,
	} {
		if err := os.WriteFile(p, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}

	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{
		"name":  "动漫",
		"kind":  "tvshows",
		"paths": []string{rootBangumi, rootAnime1, rootAnime2},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create anime lib: %d %s", rec.Code, rec.Body.String())
	}
	var animeLib struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &animeLib)
	if rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries/"+animeLib.ID+"/scan?sync=true", tok, nil); rec.Code != http.StatusOK {
		t.Fatalf("scan anime lib: %d %s", rec.Code, rec.Body.String())
	}

	// Simulate an upgraded pre-0.3.28 database: delete all root Folder rows and
	// flatten every Series directly under library_id.
	if err := srv.DB.Gorm.Exec(`DELETE FROM items WHERE library_id = ? AND type = 'Folder'`, animeLib.ID).Error; err != nil {
		t.Fatal(err)
	}
	if err := srv.DB.Gorm.Exec(`UPDATE items SET parent_id = ? WHERE library_id = ? AND type = 'Series'`, animeLib.ID, animeLib.ID).Error; err != nil {
		t.Fatal(err)
	}

	// Run the same startup repair hook that router.New executes.
	rootsEnsured, reparented := srv.Scanner.EnsureLibraryRootFolders()
	if rootsEnsured != 3 || reparented != 3 {
		t.Fatalf("expected 3 roots ensured and 3 series reparented, got (%d, %d)", rootsEnsured, reparented)
	}

	type folderItem struct {
		ID                 string            `json:"Id"`
		Name               string            `json:"Name"`
		Type               string            `json:"Type"`
		IsFolder           bool              `json:"IsFolder"`
		ChildCount         int               `json:"ChildCount"`
		RecursiveItemCount int               `json:"RecursiveItemCount"`
		ImageTags          map[string]string `json:"ImageTags"`
		PrimaryImageItemID string            `json:"PrimaryImageItemId"`
		PrimaryImageTag    string            `json:"PrimaryImageTag"`
	}

	// 1. Exact client Folders tab request must return 3 root Folders in Filename order: 动漫, 动漫, 番剧.
	for _, includeTypes := range []string{
		"Movie,Series,Video,Folder",
		"Movie,Series,Episode,Video,Folder",
	} {
		url := "/emby/Users/" + uid + "/Items?ParentId=" + animeLib.ID +
			"&IncludeItemTypes=" + includeTypes +
			"&SortBy=IsFolder,Filename,SortName&SortOrder=Ascending&Limit=30"
		rec = doJSON(t, h, http.MethodGet, url, tok, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s failed: %d %s", url, rec.Code, rec.Body.String())
		}
		var resp struct {
			Items            []folderItem `json:"Items"`
			TotalRecordCount int          `json:"TotalRecordCount"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
			t.Fatalf("parse response: %v", err)
		}
		if resp.TotalRecordCount != 3 || len(resp.Items) != 3 {
			t.Fatalf("includeTypes=%s expected 3 root folders, got total=%d items=%+v", includeTypes, resp.TotalRecordCount, resp.Items)
		}
		wantNames := []string{"动漫", "动漫", "番剧"}
		for i, it := range resp.Items {
			if it.Type != "Folder" || !it.IsFolder {
				t.Fatalf("item[%d] expected Folder, got %+v", i, it)
			}
			if it.Name != wantNames[i] {
				t.Fatalf("item[%d] name = %q, want %q (all: %+v)", i, it.Name, wantNames[i], resp.Items)
			}
			if it.ChildCount != 1 || it.RecursiveItemCount != 1 {
				t.Fatalf("root folder %q expected ChildCount=1 RecursiveItemCount=1, got %d/%d", it.Name, it.ChildCount, it.RecursiveItemCount)
			}
			if it.PrimaryImageItemID == "" || it.PrimaryImageTag == "" {
				t.Fatalf("root folder %q must inherit PrimaryImageItemId/Tag from child series: %+v", it.Name, it)
			}
		}

		// Direct /Items/{folderId}/Images/Primary fallback must also return 200.
		imgRec := doJSON(t, h, http.MethodGet, "/emby/Items/"+resp.Items[2].ID+"/Images/Primary", tok, nil)
		if imgRec.Code != http.StatusOK {
			t.Fatalf("folder image fallback expected 200, got %d", imgRec.Code)
		}

		// Opening the 番剧 root folder must return ONLY 白圣女与黑牧师 (not the other roots' series).
		childURL := "/emby/Users/" + uid + "/Items?ParentId=" + resp.Items[2].ID +
			"&IncludeItemTypes=Movie,Series,Video,Folder&SortBy=IsFolder,Filename,SortName&SortOrder=Ascending&Limit=30"
		childRec := doJSON(t, h, http.MethodGet, childURL, tok, nil)
		if childRec.Code != http.StatusOK {
			t.Fatalf("open 番剧 root failed: %d %s", childRec.Code, childRec.Body.String())
		}
		var childResp struct {
			Items            []folderItem `json:"Items"`
			TotalRecordCount int          `json:"TotalRecordCount"`
		}
		_ = json.Unmarshal(childRec.Body.Bytes(), &childResp)
		if childResp.TotalRecordCount != 1 || len(childResp.Items) != 1 || childResp.Items[0].Name != "白圣女与黑牧师" {
			t.Fatalf("expected only 白圣女与黑牧师 inside 番剧, got %+v", childResp.Items)
		}
	}
}
