package database

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"emby-lite/internal/config"
)

func TestP103LibraryRevisionDBErrorNotFixedOne(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "rev.db")
	cfg.Storage.DataDir = tmp
	db, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.Gorm.Exec("DROP TABLE settings").Error; err != nil {
		t.Fatal(err)
	}
	if rev, err := db.GetLibraryRevisionErr(); err == nil {
		t.Fatalf("expected error reading missing settings table, got rev=%q", rev)
	}
	if rev := db.GetLibraryRevision(); rev == "1" {
		t.Fatalf("DB failure must not collapse to fixed revision 1")
	}
}

func TestP103SlowReadDoesNotOverwriteLocalBump(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "slow.db")
	cfg.Storage.DataDir = tmp
	db, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	orig := readLibraryRevisionFn
	readLibraryRevisionFn = func(d *DB) (string, error) {
		close(entered)
		<-release
		return "stale-old-rev", nil
	}
	defer func() { readLibraryRevisionFn = orig }()

	db.libRevMu.Lock()
	db.libRevVal = ""
	db.libRevExp = time.Time{}
	db.libRevSeq = 0
	db.libRevMu.Unlock()

	var wg sync.WaitGroup
	var got string
	var gotErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		got, gotErr = db.GetLibraryRevisionErr()
	}()
	<-entered
	if err := db.BumpLibraryRevisionErr(); err != nil {
		t.Fatal(err)
	}
	db.libRevMu.RLock()
	bumped := db.libRevVal
	db.libRevMu.RUnlock()
	close(release)
	wg.Wait()
	if gotErr != nil {
		t.Fatal(gotErr)
	}
	if got != bumped || got == "stale-old-rev" {
		t.Fatalf("slow read overwrote local bump: got=%q bumped=%q", got, bumped)
	}
}


func TestP103SlowReadRereadsAfterConcurrentPublish(t *testing.T) {
	tmp := t.TempDir()
	cfg := config.Default()
	cfg.Server.Mode = "release"
	cfg.Database.Type = "sqlite"
	cfg.Database.SQLitePath = filepath.Join(tmp, "slow2.db")
	cfg.Storage.DataDir = tmp
	db, err := Open(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	entered := make(chan struct{})
	release := make(chan struct{})
	var calls int32
	orig := readLibraryRevisionFn
	readLibraryRevisionFn = func(d *DB) (string, error) {
		n := atomic.AddInt32(&calls, 1)
		if n == 1 {
			close(entered)
			<-release
			return "RA-stale", nil
		}
		return "RB-authoritative", nil
	}
	defer func() { readLibraryRevisionFn = orig }()

	db.libRevMu.Lock()
	db.libRevVal = ""
	db.libRevExp = time.Time{}
	db.libRevSeq = 0
	db.libRevMu.Unlock()

	var wg sync.WaitGroup
	var got string
	var gotErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		got, gotErr = db.GetLibraryRevisionErr()
	}()
	<-entered

	// Simulate InvalidateSeries: commit a new revision transactionally, then
	// publish by invalidating (never overwriting) the local cache -- exactly
	// the sequence the slow reader above must not be allowed to clobber with
	// its already-stale in-flight read.
	if err := db.Gorm.Exec(`INSERT INTO settings (key, value, encrypted, updated_at) VALUES (?, ?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value = excluded.value, updated_at = excluded.updated_at`,
		"library_revision", "RB-authoritative", false, time.Now().UTC()).Error; err != nil {
		t.Fatal(err)
	}
	db.PublishLibraryRevision()
	close(release)
	wg.Wait()

	if gotErr != nil {
		t.Fatal(gotErr)
	}
	if got == "RA-stale" {
		t.Fatalf("slow read returned stale pre-publish revision RA: got=%q", got)
	}
	if got != "RB-authoritative" {
		t.Fatalf("slow read did not re-read the authoritative post-publish revision: got=%q", got)
	}

	next, err := db.GetLibraryRevisionErr()
	if err != nil {
		t.Fatal(err)
	}
	if next == "RA-stale" {
		t.Fatalf("next read returned stale revision RA after a concurrent publish: got=%q", next)
	}
	if next != "RB-authoritative" {
		t.Fatalf("next read did not return the authoritative revision: got=%q", next)
	}
}
