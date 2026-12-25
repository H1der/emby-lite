package server_test

import (
	"net/http"
	"testing"
	"time"

	"emby-lite/internal/model"
)

func TestPersonDetailRequiresVisibleLibraryAssociation(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler

	setupResp := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "admin-pass-123",
		"server_name": "Person Access Test",
	})
	if setupResp.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", setupResp.Code, setupResp.Body.String())
	}
	adminLogin := decodeObject(t, doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "admin",
		"Pw":       "admin-pass-123",
	}).Body.Bytes())
	adminToken := adminLogin["AccessToken"].(string)

	now := time.Now().UTC()
	libraries := []model.Library{
		{ID: "lib-visible", Name: "Visible", Kind: "movies", PathsJSON: `[]`, ShowInMyMedia: true, CreatedAt: now, UpdatedAt: now},
		{ID: "lib-hidden", Name: "Hidden", Kind: "movies", PathsJSON: `[]`, ShowInMyMedia: true, CreatedAt: now, UpdatedAt: now},
	}
	for i := range libraries {
		if err := srv.DB.Gorm.Create(&libraries[i]).Error; err != nil {
			t.Fatalf("create library: %v", err)
		}
	}

	createGuest := doJSON(t, h, http.MethodPost, "/api/admin/users", adminToken, map[string]any{
		"username":    "guest",
		"password":    "guest-pass-123",
		"is_admin":    false,
		"library_ids": []string{"lib-visible"},
	})
	if createGuest.Code != http.StatusCreated {
		t.Fatalf("create guest failed: %d %s", createGuest.Code, createGuest.Body.String())
	}
	guestLogin := decodeObject(t, doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{
		"Username": "guest",
		"Pw":       "guest-pass-123",
	}).Body.Bytes())
	guestToken := guestLogin["AccessToken"].(string)
	guestID := guestLogin["User"].(map[string]any)["Id"].(string)

	items := []model.Item{
		{ID: "mv-visible", LibraryID: "lib-visible", Type: "Movie", Name: "Visible Movie", ScanKey: "pa:visible", AddedAt: now, CreatedAt: now, UpdatedAt: now},
		{ID: "mv-hidden", LibraryID: "lib-hidden", Type: "Movie", Name: "Hidden Movie", ScanKey: "pa:hidden", AddedAt: now, CreatedAt: now, UpdatedAt: now},
		{ID: "mv-deleted", LibraryID: "lib-visible", Type: "Movie", Name: "Deleted Movie", ScanKey: "pa:deleted", AddedAt: now, SoftDeletedAt: &now, CreatedAt: now, UpdatedAt: now},
	}
	for i := range items {
		if err := srv.DB.Gorm.Create(&items[i]).Error; err != nil {
			t.Fatalf("create item: %v", err)
		}
	}

	people := []model.Person{
		{ID: "per-visible", Name: "Visible Actor", Overview: "visible bio", ProviderIDsJSON: `{"MetaTube":"visible-id"}`, UpdatedAt: now},
		{ID: "per-hidden", Name: "Hidden Actor", Overview: "hidden bio", ProviderIDsJSON: `{"MetaTube":"hidden-id"}`, UpdatedAt: now},
		{ID: "per-deleted", Name: "Deleted Actor", Overview: "deleted bio", ProviderIDsJSON: `{"MetaTube":"deleted-id"}`, UpdatedAt: now},
		{ID: "per-mixed", Name: "Mixed Actor", Overview: "mixed bio", UpdatedAt: now},
	}
	for i := range people {
		if err := srv.DB.Gorm.Create(&people[i]).Error; err != nil {
			t.Fatalf("create person: %v", err)
		}
	}
	links := []model.ItemPerson{
		{ItemID: "mv-visible", PersonID: "per-visible", RoleType: "Actor"},
		{ItemID: "mv-hidden", PersonID: "per-hidden", RoleType: "Actor"},
		{ItemID: "mv-deleted", PersonID: "per-deleted", RoleType: "Actor"},
		{ItemID: "mv-visible", PersonID: "per-mixed", RoleType: "Actor"},
		{ItemID: "mv-hidden", PersonID: "per-mixed", RoleType: "Director"},
	}
	for i := range links {
		if err := srv.DB.Gorm.Create(&links[i]).Error; err != nil {
			t.Fatalf("create item_person: %v", err)
		}
	}

	// Admin and restricted users can read a person linked to a visible, non-deleted item.
	for _, tc := range []struct {
		name  string
		token string
		path  string
	}{
		{"admin by id", adminToken, "/emby/Persons/per-visible"},
		{"admin by name", adminToken, "/emby/Persons/Visible%20Actor"},
		{"admin via item route", adminToken, "/emby/Users/" + adminLogin["User"].(map[string]any)["Id"].(string) + "/Items/per-visible"},
		{"guest by id", guestToken, "/emby/Persons/per-visible"},
		{"guest by name", guestToken, "/emby/Persons/Visible%20Actor"},
		{"guest via item route", guestToken, "/emby/Users/" + guestID + "/Items/per-visible"},
		{"guest mixed visibility", guestToken, "/emby/Persons/per-mixed"},
	} {
		rec := doJSON(t, h, http.MethodGet, tc.path, tc.token, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: expected 200, got %d %s", tc.name, rec.Code, rec.Body.String())
		}
		if tc.path != "/emby/Persons/per-mixed" && rec.Body.Len() > 0 && tc.token == adminToken && tc.path == "/emby/Persons/per-visible" {
			body := rec.Body.String()
			if !containsString(body, "visible bio") || !containsString(body, "visible-id") {
				t.Fatalf("visible person details missing: %s", body)
			}
		}
	}

	// Hidden-library actors and actors only linked to soft-deleted items must 404.
	for _, tc := range []struct {
		name  string
		token string
		path  string
	}{
		{"guest hidden by id", guestToken, "/emby/Persons/per-hidden"},
		{"guest hidden by name", guestToken, "/emby/Persons/Hidden%20Actor"},
		{"guest hidden via item route", guestToken, "/emby/Users/" + guestID + "/Items/per-hidden"},
		{"guest deleted by id", guestToken, "/emby/Persons/per-deleted"},
		{"guest deleted by name", guestToken, "/emby/Persons/Deleted%20Actor"},
		{"admin deleted only", adminToken, "/emby/Persons/per-deleted"},
	} {
		rec := doJSON(t, h, http.MethodGet, tc.path, tc.token, nil)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: expected 404, got %d %s", tc.name, rec.Code, rec.Body.String())
		}
		if containsString(rec.Body.String(), "hidden bio") || containsString(rec.Body.String(), "deleted bio") ||
			containsString(rec.Body.String(), "hidden-id") || containsString(rec.Body.String(), "deleted-id") {
			t.Fatalf("%s: leaked person details in 404 body: %s", tc.name, rec.Body.String())
		}
	}
}

func containsString(haystack, needle string) bool {
	return len(needle) > 0 && len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}
