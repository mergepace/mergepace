package web

import (
	"strings"
	"testing"
)

// ---- Rules: one choice, the gates picture, what agents should know, stuck
// work and the Customize fold (docs/design/app, Screens › Rules; #195) ----

// rulesTopPart is the page before the Customize fold.
func rulesTopPart(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="customize-fold"`)
	if i < 0 {
		t.Fatalf("the Rules page has no Customize fold:\n%s", page)
	}
	return page[:i]
}
