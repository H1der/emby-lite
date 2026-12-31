package database

import (
	"path/filepath"
	"sync"
	"testing"

	"emby-lite/internal/config"
)

// TestR4ConcurrentBumpsDoNotRegressLibraryRevision covers P1-03: concurrent
// BumpLibraryRevisionErr calls must serialize their DB write and local cache
// publish as one atomic unit. Before the fix, a bump that committed to the
// DB first could resume after a concurrent bump already published a newer
// value locally, overwriting the cache with the older revision and leaving
// it permanently out of sync with the database.
func TestR4ConcurrentBumpsDoNotRegressLibraryRevision(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "concurrent.db")
	cfg.Storage.DataDir = tmp
	db, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := db.BumpLibraryRevisionErr(); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()

	cached, err := db.GetLibraryRevisionErr()
	if err != nil {
		t.Fatal(err)
	}
	fromDB, err := db.readLibraryRevisionFromDB()
	if err != nil {
		t.Fatal(err)
	}
	if cached != fromDB {
		t.Fatalf("local cache %q diverged from the last committed DB value %q after %d concurrent bumps", cached, fromDB, n)
	}
}
