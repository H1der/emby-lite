package scanner

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNFOProviderIDsMetaTubeCaseInsensitive(t *testing.T) {
	cases := []struct {
		name      string
		uniqueTyp string
		wantID    string
	}{
		{"lowercase", "metatube", "javbus:ABC-123"},
		{"mixedcase", "MetaTube", "javbus:XYZ-789"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "movie.nfo")
			content := `<movie><title>Test</title><tmdbid>27205</tmdbid><uniqueid type="` + tc.uniqueTyp + `">` + tc.wantID + `</uniqueid></movie>`
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			nfo, ok := ReadFirstNFO(path)
			if !ok {
				t.Fatalf("ReadFirstNFO failed")
			}
			ids := nfo.ProviderIDs()
			if ids["MetaTube"] != tc.wantID {
				t.Fatalf("MetaTube id = %q, want %q (all=%+v)", ids["MetaTube"], tc.wantID, ids)
			}
			if ids["Tmdb"] != "27205" {
				t.Fatalf("Tmdb id = %q, want 27205", ids["Tmdb"])
			}
			if _, ok := ids["Tvdb"]; ok {
				t.Fatalf("metatube uniqueid must not populate Tvdb: %+v", ids)
			}
		})
	}
}
