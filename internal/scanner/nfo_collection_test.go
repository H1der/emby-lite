package scanner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNFOCollectionName(t *testing.T) {
	dir := t.TempDir()
	cases := []struct {
		name, xml, wantName, wantNum string
	}{
		{"kodi", "<movie><title>A</title><set><name>Series A</name><overview>o</overview></set><collectionnumber>10</collectionnumber></movie>", "Series A", "10"},
		{"legacy", "<movie><title>B</title><set>Series B</set></movie>", "Series B", ""},
		{"none", "<movie><title>C</title></movie>", "", ""},
	}
	for _, tc := range cases {
		p := filepath.Join(dir, tc.name+".nfo")
		if err := os.WriteFile(p, []byte(tc.xml), 0o644); err != nil {
			t.Fatal(err)
		}
		nfo, ok := ReadFirstNFO(p)
		if !ok || nfo == nil {
			t.Fatalf("%s: nfo not parsed", tc.name)
		}
		if got := nfo.EffectiveCollectionName(); got != tc.wantName {
			t.Errorf("%s: collection name = %q, want %q", tc.name, got, tc.wantName)
		}
		if got := strings.TrimSpace(nfo.CollectionNumber); got != tc.wantNum {
			t.Errorf("%s: collection number = %q, want %q", tc.name, got, tc.wantNum)
		}
	}
}
