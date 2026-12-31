package server_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"emby-lite/internal/model"
)

func TestSQLFailureReturns500AndIsNotCached(t *testing.T) {
	srv, _ := setupTestServer(t)
	h := srv.Handler
	rec := doJSON(t, h, http.MethodPost, "/api/web/setup", "", map[string]any{
		"username":    "admin",
		"password":    "SecretPass123!",
		"server_name": "EmbyLite Error",
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("setup failed: %d %s", rec.Code, rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/emby/Users/AuthenticateByName", "", map[string]any{"Username": "admin", "Pw": "SecretPass123!"})
	var login struct {
		AccessToken string `json:"AccessToken"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &login)
	tok := login.AccessToken
	if tok == "" {
		t.Fatalf("login failed: %s", rec.Body.String())
	}
	rec = doJSON(t, h, http.MethodPost, "/api/admin/libraries", tok, map[string]any{"name": "Movies", "kind": "movies", "paths": []string{"/media/movies"}})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create library failed: %d %s", rec.Code, rec.Body.String())
	}
	if err := srv.DB.Gorm.Exec("DROP TABLE item_genres").Error; err != nil {
		t.Fatal(err)
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Items/Filters", tok, nil)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("filters SQL error status=%d body=%s, want 500", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), `"Genres":[]`) {
		t.Fatalf("SQL error synthesized empty filters payload: %s", rec.Body.String())
	}
	if err := srv.DB.Gorm.AutoMigrate(&model.ItemGenre{}); err != nil {
		t.Fatalf("restore table: %v", err)
	}
	rec = doJSON(t, h, http.MethodGet, "/emby/Items/Filters", tok, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("filters after restore status=%d body=%s", rec.Code, rec.Body.String())
	}
}
