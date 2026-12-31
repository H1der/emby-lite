package auth

import (
	"path/filepath"
	"testing"

	"emby-lite/internal/cache"
	"emby-lite/internal/config"
	"emby-lite/internal/database"
	"emby-lite/internal/model"
)

func newVisibleTestService(t *testing.T) (*Service, *database.DB) {
	t.Helper()
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "auth.db")
	cfg.Storage.DataDir = tmp
	db, err := database.Open(cfg)
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cs := cache.NewMemoryStore(128)
	t.Cleanup(func() { _ = cs.Close() })
	return NewService(db, cs, cfg), db
}

func TestVisibleLibraryIDsAPIKeyScopedUsesTargetACLAndSeparateCache(t *testing.T) {
	svc, db := newVisibleTestService(t)
	libA := model.Library{ID: "lib-a", Name: "A", Kind: "movies", PathsJSON: `["/a"]`}
	libB := model.Library{ID: "lib-b", Name: "B", Kind: "movies", PathsJSON: `["/b"]`, Hidden: true}
	if err := db.Gorm.Create(&libA).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&libB).Error; err != nil {
		t.Fatal(err)
	}
	user := model.User{ID: "u-acl", Username: "acl", PasswordHash: "x"}
	if err := db.Gorm.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Create(&model.UserLibrary{UserID: user.ID, LibraryID: libA.ID}).Error; err != nil {
		t.Fatal(err)
	}
	policy := svc.ResolvePolicy(&user)
	pToken := &Principal{User: &user, Policy: policy}
	pAPI := &Principal{IsAPIKey: true, APIKeyID: "key-1", User: &user, Policy: policy}

	apiIDs, err := svc.VisibleLibraryIDs(pAPI)
	if err != nil {
		t.Fatalf("api visible: %v", err)
	}
	if len(apiIDs) != 1 || apiIDs[0] != libA.ID {
		t.Fatalf("api scoped ids=%v, want [%s]", apiIDs, libA.ID)
	}
	// Reverse order must not reuse an over-broad cache entry for the token caller.
	tokenIDs, err := svc.VisibleLibraryIDs(pToken)
	if err != nil {
		t.Fatalf("token visible: %v", err)
	}
	if len(tokenIDs) != 1 || tokenIDs[0] != libA.ID {
		t.Fatalf("token ids=%v, want [%s]", tokenIDs, libA.ID)
	}
}

func TestVisibleLibraryIDsACLErrorIsReturned(t *testing.T) {
	svc, db := newVisibleTestService(t)
	lib := model.Library{ID: "lib-err", Name: "Err", Kind: "movies", PathsJSON: `["/e"]`}
	if err := db.Gorm.Create(&lib).Error; err != nil {
		t.Fatal(err)
	}
	user := model.User{ID: "u-err", Username: "err", PasswordHash: "x"}
	if err := db.Gorm.Create(&user).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Gorm.Exec("DROP TABLE user_libraries").Error; err != nil {
		t.Fatal(err)
	}
	p := &Principal{User: &user, Policy: svc.ResolvePolicy(&user)}
	if ids, err := svc.VisibleLibraryIDs(p); err == nil {
		t.Fatalf("expected ACL query error, got ids=%v", ids)
	}
}
