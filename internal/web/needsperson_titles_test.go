package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/stuck"
)

// Every Needs-you title names its pull request or task, is at most 6 words,
// and carries no state word or word the design keeps off screen
// (docs/design/messages, "Needs-you item").
func TestNeedsYouTitlesAreShort(t *testing.T) {
	t.Parallel()
	for _, kind := range stuck.Kinds {
		title := needKindTitles[kind]
		if title == "" {
			continue
		}
		withRef := title + " #12"
		if n := len(strings.Fields(withRef)); n > 6 {
			t.Errorf("%s: %q has %d words, want at most 6", kind, withRef, n)
		}
		for _, w := range append([]string{"Waiting"}, neverOnScreen...) {
			if strings.Contains(strings.ToLower(title), strings.ToLower(w)) {
				t.Errorf("%s: %q shows %q", kind, title, w)
			}
		}
	}
}

// The busy repository's pages keep the design's off-screen words away too:
// an almost empty repository hides them.
func TestBusyPagesShowNoOffScreenWords(t *testing.T) {
	t.Parallel()
	base := filledSite(t)
	for _, p := range filledPages {
		_, body := get(t, noFollow(), base+p.Path)
		if got := shownWords(body); len(got) > 0 {
			t.Errorf("%s shows %v", p.Name, got)
		}
	}
}
