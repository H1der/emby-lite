package emby

import "testing"

func TestNormalizeImageKindCanonicalizesThumb(t *testing.T) {
	cases := map[string]string{
		"Primary":  "Primary",
		"primary":  "Primary",
		"Backdrop": "Backdrop",
		"backdrop": "Backdrop",
		"Thumb":    "Thumb",
		"thumb":    "Thumb",
		"THUMB":    "Thumb",
		" Thumb ":  "Thumb",
		"Logo":     "Logo",
		"Banner":   "Banner",
	}
	for raw, want := range cases {
		if got := normalizeImageKind(raw); got != want {
			t.Fatalf("normalizeImageKind(%q) = %q, want %q", raw, got, want)
		}
	}
}
