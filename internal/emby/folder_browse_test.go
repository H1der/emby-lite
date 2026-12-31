package emby

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"emby-lite/internal/auth"
	"emby-lite/internal/model"

	"github.com/gin-gonic/gin"
)

func execGetItems(t *testing.T, h *Handler, p *auth.Principal, rawURL string) (int, struct {
	Items            []map[string]any `json:"Items"`
	TotalRecordCount int              `json:"TotalRecordCount"`
}) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	req := httptest.NewRequest(http.MethodGet, rawURL, nil)
	c.Request = req
	c.Params = gin.Params{{Key: "userId", Value: p.User.ID}}
	c.Set(principalCtxKey, p)
	h.GetItems(c)
	var out struct {
		Items            []map[string]any `json:"Items"`
		TotalRecordCount int              `json:"TotalRecordCount"`
	}
	if rec.Code == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatalf("GET %s invalid json: %v body=%s", rawURL, err, rec.Body.String())
		}
	}
	return rec.Code, out
}

func TestEmbyFolderBrowseMatchesWebFormatAcrossNestedLevels(t *testing.T) {
	h, db, p, lib1, _ := setupProgressTestHandler(t)
	now := time.Now().UTC()

	// Configure lib1 as a multi-root library (two physical roots).
	if err := db.Gorm.Model(&model.Library{}).Where("id = ?", lib1).Updates(map[string]any{
		"kind":       "tvshows",
		"paths_json": `["/media/番剧","/netdisk/动漫"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}

	// Level 1: physical roots (parent_id = "").
	rootA := mkItem(t, db, model.Item{
		ID:        "f-root-a",
		LibraryID: lib1,
		ParentID:  "",
		Type:      "Folder",
		IsFolder:  true,
		Name:      "番剧",
		SortName:  "fan ju",
		DirPath:   "/media/番剧",
		AddedAt:   now.Add(-5 * time.Hour),
	})
	rootB := mkItem(t, db, model.Item{
		ID:        "f-root-b",
		LibraryID: lib1,
		ParentID:  "",
		Type:      "Folder",
		IsFolder:  true,
		Name:      "动漫",
		SortName:  "dong man",
		DirPath:   "/netdisk/动漫",
		AddedAt:   now.Add(-4 * time.Hour),
	})

	// Level 2 under rootA: two subfolders (one properly parented, one with stale
	// parent_id=lib1 to test dir_path fallback) plus a newer direct Series.
	sub2024 := mkItem(t, db, model.Item{
		ID:        "f-2024",
		LibraryID: lib1,
		ParentID:  rootA.ID,
		Type:      "Folder",
		IsFolder:  true,
		Name:      "2024",
		SortName:  "2024",
		DirPath:   "/media/番剧/2024",
		AddedAt:   now.Add(-3 * time.Hour),
	})
	subStale := mkItem(t, db, model.Item{
		ID:        "f-ova",
		LibraryID: lib1,
		ParentID:  lib1, // stale parent_id; must still appear under rootA via dir_path
		Type:      "Folder",
		IsFolder:  true,
		Name:      "剧场版",
		SortName:  "ju chang ban",
		DirPath:   "/media/番剧/剧场版",
		AddedAt:   now.Add(-3 * time.Hour),
	})
	directSeries := mkItem(t, db, model.Item{
		ID:        "s-direct",
		LibraryID: lib1,
		ParentID:  rootA.ID,
		Type:      "Series",
		IsFolder:  true,
		Name:      "A计划",
		SortName:  "a ji hua",
		DirPath:   "/media/番剧/A计划",
		AddedAt:   now, // newest item; must still sort AFTER folders in folder view
	})

	// Level 3 under sub2024: nested folder + series.
	subJan := mkItem(t, db, model.Item{
		ID:        "f-2024-jan",
		LibraryID: lib1,
		ParentID:  sub2024.ID,
		Type:      "Folder",
		IsFolder:  true,
		Name:      "一月新番",
		SortName:  "yi yue xin fan",
		DirPath:   "/media/番剧/2024/一月新番",
		AddedAt:   now.Add(-2 * time.Hour),
	})
	seriesInJan := mkItem(t, db, model.Item{
		ID:        "s-frieren",
		LibraryID: lib1,
		ParentID:  subJan.ID,
		Type:      "Series",
		IsFolder:  true,
		Name:      "葬送的芙莉莲",
		SortName:  "zang song de fu li lian",
		DirPath:   "/media/番剧/2024/一月新番/葬送的芙莉莲",
		AddedAt:   now,
	})
	_ = rootB
	_ = seriesInJan

	// 1. Level 1: multi-root library returns the two root folders with non-empty ParentId=lib1
	// and ChildCount reflecting both properly parented and stale-parent direct children.
	code, l1 := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+lib1+"&IncludeItemTypes=Series&SortBy=IsFolder,SortName&SortOrder=Ascending")
	if code != http.StatusOK || len(l1.Items) != 2 {
		t.Fatalf("level 1 expected 2 root folders, code=%d got=%+v", code, l1.Items)
	}
	for _, it := range l1.Items {
		if it["Type"] != "Folder" || it["IsFolder"] != true {
			t.Fatalf("level 1 item must be Folder: %+v", it)
		}
		if it["ParentId"] != lib1 {
			t.Fatalf("root folder ParentId = %v, want %q", it["ParentId"], lib1)
		}
		if it["Id"] == rootA.ID {
			if cnt, _ := it["ChildCount"].(float64); int(cnt) != 3 {
				t.Fatalf("rootA ChildCount = %v, want 3 (2 subfolders + 1 series)", it["ChildCount"])
			}
		}
	}

	// 2. Level 2: clicking into rootA must return both subfolders (2024, 剧场版) BEFORE directSeries
	// regardless of whether the Emby client matches Web's exact params or omits Folder/IsFolder.
	level2Queries := []struct {
		name string
		url  string
	}{
		{
			name: "web_format",
			url:  "/emby/Users/" + p.User.ID + "/Items?ParentId=" + rootA.ID + "&IncludeItemTypes=Movie,Series,Video,Folder&SortBy=IsFolder,DateCreated&SortOrder=Ascending,Descending",
		},
		{
			name: "client_omits_folder_in_include_types",
			url:  "/emby/Users/" + p.User.ID + "/Items?ParentId=" + rootA.ID + "&IncludeItemTypes=Series&SortBy=IsFolder,SortName&SortOrder=Ascending",
		},
		{
			name: "client_movie_series_without_folder",
			url:  "/emby/Users/" + p.User.ID + "/Items?ParentId=" + rootA.ID + "&IncludeItemTypes=Movie,Series&SortBy=DateCreated&SortOrder=Descending",
		},
		{
			name: "client_single_descending_order_with_isfolder",
			url:  "/emby/Users/" + p.User.ID + "/Items?ParentId=" + rootA.ID + "&IncludeItemTypes=Movie,Series,Video,Folder&SortBy=IsFolder,DateCreated&SortOrder=Descending",
		},
		{
			name: "client_includes_collectionfolder_and_userview",
			url:  "/emby/Users/" + p.User.ID + "/Items?ParentId=" + rootA.ID + "&IncludeItemTypes=CollectionFolder,UserView,Movie,Series",
		},
		{
			name: "client_no_include_types_no_sort",
			url:  "/emby/Users/" + p.User.ID + "/Items?ParentId=" + rootA.ID,
		},
	}

	for _, tc := range level2Queries {
		t.Run(tc.name, func(t *testing.T) {
			code, resp := execGetItems(t, h, p, tc.url)
			if code != http.StatusOK {
				t.Fatalf("status=%d", code)
			}
			if len(resp.Items) != 3 {
				t.Fatalf("expected 3 items (2 subfolders + 1 series), got %d: %+v", len(resp.Items), resp.Items)
			}
			// First two items must be the two Folder entries (sorted ahead of Series).
			if resp.Items[0]["Type"] != "Folder" || resp.Items[1]["Type"] != "Folder" {
				t.Fatalf("folders must appear first, got types [%v, %v, %v]",
					resp.Items[0]["Type"], resp.Items[1]["Type"], resp.Items[2]["Type"])
			}
			gotFolders := map[any]bool{resp.Items[0]["Id"]: true, resp.Items[1]["Id"]: true}
			if !gotFolders[sub2024.ID] || !gotFolders[subStale.ID] {
				t.Fatalf("missing expected level-2 subfolders: got %+v", resp.Items)
			}
			if resp.Items[2]["Id"] != directSeries.ID || resp.Items[2]["Type"] != "Series" {
				t.Fatalf("expected directSeries last, got %+v", resp.Items[2])
			}
		})
	}

	// 3. Level 3: clicking into sub2024 must show subJan (even when IncludeItemTypes=Series).
	code, l3 := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+sub2024.ID+"&IncludeItemTypes=Series")
	if code != http.StatusOK || len(l3.Items) != 1 || l3.Items[0]["Id"] != subJan.ID || l3.Items[0]["Type"] != "Folder" {
		t.Fatalf("level 3 expected subJan folder, code=%d got=%+v", code, l3.Items)
	}

	// 4. MediaTypes=Video on non-recursive folder browse still preserves subfolders.
	code, mtResp := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+rootA.ID+"&MediaTypes=Video")
	if code != http.StatusOK || len(mtResp.Items) != 2 {
		t.Fatalf("MediaTypes=Video on folder expected 2 subfolders, code=%d got=%+v", code, mtResp.Items)
	}

	// 5. Explicit exclusions and recursive queries must NOT leak Folder items (or the folder itself).
	code, recResp := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+rootA.ID+"&Recursive=true&IncludeItemTypes=Series")
	if code != http.StatusOK || len(recResp.Items) != 2 {
		t.Fatalf("recursive Series query expected 2 series, code=%d got=%+v", code, recResp.Items)
	}
	for _, it := range recResp.Items {
		if it["Type"] != "Series" {
			t.Fatalf("recursive Series query leaked non-Series: %+v", it)
		}
	}

	code, recAll := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+rootA.ID+"&Recursive=true")
	if code != http.StatusOK {
		t.Fatalf("recursive all failed: %d", code)
	}
	for _, it := range recAll.Items {
		if it["Id"] == rootA.ID {
			t.Fatalf("recursive folder query must not return the folder itself: %+v", it)
		}
	}

	code, exclResp := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+rootA.ID+"&ExcludeItemTypes=Folder")
	if code != http.StatusOK || len(exclResp.Items) != 1 || exclResp.Items[0]["Id"] != directSeries.ID {
		t.Fatalf("ExcludeItemTypes=Folder should exclude subfolders, code=%d got=%+v", code, exclResp.Items)
	}

	code, notFolderResp := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+rootA.ID+"&IsFolder=false")
	if code != http.StatusOK || len(notFolderResp.Items) != 0 {
		t.Fatalf("IsFolder=false should exclude folders and series, code=%d got=%+v", code, notFolderResp.Items)
	}

	code, onlyFolders := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+rootA.ID+"&IncludeItemTypes=Folder")
	if code != http.StatusOK || len(onlyFolders.Items) != 2 {
		t.Fatalf("IncludeItemTypes=Folder should return only 2 subfolders, code=%d got=%+v", code, onlyFolders.Items)
	}

	// 6. Root-level CollectionFolder/UserView discovery must still return libraries.
	code, viewsResp := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?IncludeItemTypes=CollectionFolder,UserView")
	if code != http.StatusOK || len(viewsResp.Items) == 0 || viewsResp.Items[0]["Type"] != "CollectionFolder" {
		t.Fatalf("root CollectionFolder query should still return library views, code=%d got=%+v", code, viewsResp.Items)
	}
}

func TestSingleRootLibraryFolderBrowsePreservesSubfolders(t *testing.T) {
	h, db, p, _, lib2 := setupProgressTestHandler(t)
	now := time.Now().UTC()

	if err := db.Gorm.Model(&model.Library{}).Where("id = ?", lib2).Updates(map[string]any{
		"kind":       "movies",
		"paths_json": `["/media/movies"]`,
	}).Error; err != nil {
		t.Fatal(err)
	}

	root := mkItem(t, db, model.Item{
		ID:        "sr-root",
		LibraryID: lib2,
		ParentID:  "",
		Type:      "Folder",
		IsFolder:  true,
		Name:      "movies",
		SortName:  "movies",
		DirPath:   "/media/movies",
		AddedAt:   now.Add(-3 * time.Hour),
	})
	sub := mkItem(t, db, model.Item{
		ID:        "sr-sub",
		LibraryID: lib2,
		ParentID:  root.ID,
		Type:      "Folder",
		IsFolder:  true,
		Name:      "漫威系列",
		SortName:  "man wei xi lie",
		DirPath:   "/media/movies/漫威系列",
		AddedAt:   now.Add(-2 * time.Hour),
	})
	subNested := mkItem(t, db, model.Item{
		ID:        "sr-sub-nested",
		LibraryID: lib2,
		ParentID:  sub.ID,
		Type:      "Folder",
		IsFolder:  true,
		Name:      "第一阶段",
		SortName:  "di yi jie duan",
		DirPath:   "/media/movies/漫威系列/第一阶段",
		AddedAt:   now.Add(-time.Hour),
	})
	mov := mkItem(t, db, model.Item{
		ID:        "sr-mov",
		LibraryID: lib2,
		ParentID:  root.ID,
		Type:      "Movie",
		Name:      "盗梦空间",
		SortName:  "dao meng kong jian",
		DirPath:   "/media/movies/盗梦空间 (2010)",
		AddedAt:   now,
	})

	// Single-root library non-recursive query with IncludeItemTypes=Movie must keep the subfolder
	// and sort it ahead of the movie.
	code, resp := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+lib2+"&IncludeItemTypes=Movie&SortBy=DateCreated&SortOrder=Descending")
	if code != http.StatusOK || len(resp.Items) != 2 {
		t.Fatalf("single-root library browse expected 2 items, code=%d got=%+v", code, resp.Items)
	}
	if resp.Items[0]["Id"] != sub.ID || resp.Items[0]["Type"] != "Folder" {
		t.Fatalf("expected subfolder first, got %+v", resp.Items[0])
	}
	if resp.Items[1]["Id"] != mov.ID || resp.Items[1]["Type"] != "Movie" {
		t.Fatalf("expected movie second, got %+v", resp.Items[1])
	}

	// Clicking into the subfolder must show nested subfolder even with IncludeItemTypes=Movie.
	code, l2 := execGetItems(t, h, p, "/emby/Users/"+p.User.ID+"/Items?ParentId="+sub.ID+"&IncludeItemTypes=Movie")
	if code != http.StatusOK || len(l2.Items) != 1 || l2.Items[0]["Id"] != subNested.ID {
		t.Fatalf("level 2 expected nested subfolder, code=%d got=%+v", code, l2.Items)
	}
}
