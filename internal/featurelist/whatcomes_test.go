package featurelist

import "testing"

// "What comes with a change" says plainly that it is a note and what it
// tells you (#1819).
func TestWhatComesWithAChangeWords(t *testing.T) {
	t.Parallel()
	for _, f := range All() {
		if f.ID != "r2" {
			continue
		}
		if f.About != "Each pull request says which of these it has. It's only a note and never stops a merge." {
			t.Errorf("about: %q", f.About)
		}
		if f.Line != "Tells you when code changes without a test, or docs fall behind." {
			t.Errorf("line: %q", f.Line)
		}
		return
	}
	t.Fatal("no feature r2")
}
