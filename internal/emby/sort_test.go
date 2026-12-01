package emby

import (
	"strings"
	"testing"
)

func TestSortNameExprFor(t *testing.T) {
	if got := sortNameExprFor("sqlite"); got != "LOWER(items.sort_name)" {
		t.Fatalf("sqlite sort expression = %q", got)
	}
	if got := sortNameExprFor("postgres"); !strings.Contains(got, `COLLATE "C"`) {
		t.Fatalf("postgres sort expression must pin ordinal collation: %q", got)
	}
}
