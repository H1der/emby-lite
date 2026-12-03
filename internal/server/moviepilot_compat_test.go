package server_test

import (
	"encoding/json"
	"net/http"
	"testing"
)

// decodeObject unmarshals a JSON object body, failing the test on malformed JSON.
func decodeObject(t *testing.T, body []byte) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("parse object: %v body=%s", err, string(body))
	}
	return out
}

// TestMoviePilotLibraryContract guards the Emby response shapes third-party media
// managers read when they attach to a server and enumerate its libraries.
//
// MoviePilot's Emby client resolves a library's physical paths from
// Library/VirtualFolders/Query by iterating VirtualFolderInfo.LibraryOptions.PathInfos.
// A response carrying only Locations made that iteration raise on a nil slice, so the
// server looked as though it exposed no libraries even though Users/{id}/Views listed
// them. SelectableMediaFolders and Items/{id}/RemoteImages are checked for the same
// reason: both sit on the attach path and must answer with the Emby shape, not a 404.
func TestMoviePilotLibraryContract(t *testing.T) {
	srv, tmp := setupTestServer(t)
	h := srv.Handler

	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite MoviePilot",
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
	if token == "" {
		t.Fatalf("login returned no AccessToken: %s", rec.Body.String())
	}
	loginUser, _ := login["User"].(map[string]any)
	loginUserID, _ := loginUser["Id"].(string)
	if loginUserID == "" {
		t.Fatalf("login returned no User.Id: %s", rec.Body.String())
	}

	mediaRoot := tmp + "/movies"
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", token, map[string]any{
		"name":  "Movies",
		"kind":  "movies",
		"paths": []string{mediaRoot},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create library failed: %d %s", rec.Code, rec.Body.String())
	}
	lib := decodeObject(t, rec.Body.Bytes())
	libID, _ := lib["id"].(string)
	if libID == "" {
		t.Fatalf("create library returned no id: %s", rec.Body.String())
	}

	// VirtualFolders/Query must expose LibraryOptions.PathInfos, not just Locations.
	rec = doJSON(t, h, http.MethodGet, "/emby/Library/VirtualFolders/Query", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("VirtualFolders/Query status=%d body=%s", rec.Code, rec.Body.String())
	}
	vf := decodeObject(t, rec.Body.Bytes())
	items, _ := vf["Items"].([]any)
	if len(items) != 1 {
		t.Fatalf("VirtualFolders/Query Items=%d, want 1 body=%s", len(items), rec.Body.String())
	}
	first, _ := items[0].(map[string]any)
	if first == nil {
		t.Fatalf("VirtualFolders/Query item is not an object: %s", rec.Body.String())
	}
	if got, _ := first["ItemId"].(string); got != libID {
		t.Fatalf("ItemId = %q, want %q", got, libID)
	}
	if got, _ := first["CollectionType"].(string); got != "movies" {
		t.Fatalf("CollectionType = %q, want movies", got)
	}
	// The regression: without LibraryOptions.PathInfos, clients that iterate it fail.
	options, _ := first["LibraryOptions"].(map[string]any)
	if options == nil {
		t.Fatalf("VirtualFolders/Query item has no LibraryOptions: %s", rec.Body.String())
	}
	pathInfos, ok := options["PathInfos"].([]any)
	if !ok || len(pathInfos) != 1 {
		t.Fatalf("LibraryOptions.PathInfos = %#v, want one entry", options["PathInfos"])
	}
	info, _ := pathInfos[0].(map[string]any)
	if got, _ := info["Path"].(string); got != mediaRoot {
		t.Fatalf("PathInfos[0].Path = %q, want %q", got, mediaRoot)
	}
	locations, _ := first["Locations"].([]any)
	if len(locations) != 1 || locations[0] != mediaRoot {
		t.Fatalf("Locations = %#v, want [%q]", first["Locations"], mediaRoot)
	}

	// SelectableMediaFolders must expose SubFolders[].Path for the same mapping.
	rec = doJSON(t, h, http.MethodGet, "/emby/Library/SelectableMediaFolders", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("SelectableMediaFolders status=%d body=%s", rec.Code, rec.Body.String())
	}
	var folders []map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &folders); err != nil {
		t.Fatalf("parse SelectableMediaFolders: %v body=%s", err, rec.Body.String())
	}
	if len(folders) != 1 {
		t.Fatalf("SelectableMediaFolders = %d entries, want 1 body=%s", len(folders), rec.Body.String())
	}
	subs, _ := folders[0]["SubFolders"].([]any)
	if len(subs) != 1 {
		t.Fatalf("SubFolders = %#v, want one entry", folders[0]["SubFolders"])
	}
	sub, _ := subs[0].(map[string]any)
	if got, _ := sub["Path"].(string); got != mediaRoot {
		t.Fatalf("SubFolders[0].Path = %q, want %q", got, mediaRoot)
	}

	// Views must carry BaseItemDto.Path/Locations so media managers can map a
	// library back to its physical roots (MoviePilot surfaces this as library.path).
	rec = doJSON(t, h, http.MethodGet, "/emby/Users/"+loginUserID+"/Views", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("Views status=%d body=%s", rec.Code, rec.Body.String())
	}
	views := decodeObject(t, rec.Body.Bytes())
	viewItems, _ := views["Items"].([]any)
	if len(viewItems) != 1 {
		t.Fatalf("Views Items=%d, want 1 body=%s", len(viewItems), rec.Body.String())
	}
	view, _ := viewItems[0].(map[string]any)
	if got, _ := view["Path"].(string); got != mediaRoot {
		t.Fatalf("Views[0].Path = %q, want %q", got, mediaRoot)
	}
	if locs, _ := view["Locations"].([]any); len(locs) != 1 || locs[0] != mediaRoot {
		t.Fatalf("Views[0].Locations = %#v, want [%q]", view["Locations"], mediaRoot)
	}

	// Items/{id}/RemoteImages must answer with the Emby envelope, never 404.
	rec = doJSON(t, h, http.MethodGet, "/emby/Items/"+libID+"/RemoteImages", token, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("RemoteImages status=%d body=%s, want 200", rec.Code, rec.Body.String())
	}
	remote := decodeObject(t, rec.Body.Bytes())
	if _, ok := remote["Images"].([]any); !ok {
		t.Fatalf("RemoteImages must serialize Images as an array: %s", rec.Body.String())
	}
}
