package web

import (
	"os"
	"regexp"
	"testing"
)

// The pages moved onto the shared components (#4149) draw no banner, empty
// state, "Saved" or "Looser:" block and no list of rows by hand: each is the
// shared template (notice, looser, saved, empty, rows). This counts what is
// left by hand in each page's template; the numbers only go down.
func TestPagesUseSharedComponents(t *testing.T) {
	t.Parallel()

	hand := regexp.MustCompile(`class="[^"]*\b(?:error-card|saved-line|card error|ui-looser)\b[^"]*"|<ul class="rows"|<p[^>]*role="(?:alert|status)"`)
	for _, c := range []struct {
		file string
		max  int
	}{
		{"templates/customize.html", 0},
	} {
		b, err := os.ReadFile(c.file)
		if err != nil {
			t.Fatal(err)
		}
		if n := len(hand.FindAll(b, -1)); n > c.max {
			t.Errorf("%s has %d hand-made banners, lists or looser blocks, want at most %d: use the shared notice, looser, saved, empty and rows templates", c.file, n, c.max)
		}
	}
}
