package progress

import (
	"testing"
)

// TestR4InvalidateSeriesBumpsRevisionEvenWithNoMaterializedUsers covers
// P0-04: InvalidateSeries must publish a new library_revision in the same
// transaction as its dirty-marking even when no user has a materialized row
// for the series yet. Before the fix, this early-empty-userSet path returned
// without bumping the revision at all, leaving a window where an in-flight
// rebuild captured the pre-invalidation revision and could still commit a
// stale "no next episode" anchor after the scan's new data was already
// committed.
func TestR4InvalidateSeriesBumpsRevisionEvenWithNoMaterializedUsers(t *testing.T) {
	db := openProgressTestDB(t)
	before := db.GetLibraryRevision()
	if err := InvalidateSeries(db, "nobody-watches-this-series"); err != nil {
		t.Fatalf("InvalidateSeries: %v", err)
	}
	after := db.GetLibraryRevision()
	if after == before {
		t.Fatalf("library revision did not advance for a series with no materialized rows (the P0-04 window): before=%q after=%q", before, after)
	}
}
