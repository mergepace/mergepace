package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

// Path lists keep their underscores on the Saved line.
func TestUndoValueTextKeepsPathUnderscores(t *testing.T) {
	t.Parallel()
	paths := []string{"docs/one_at_a_time.md", "api/openapi.yaml"}
	for _, set := range []levels.Setting{levels.OneAtATime, levels.RiskyFiles} {
		if got, want := undoValueText(levels.Def{Setting: set}, paths), "docs/one_at_a_time.md, api/openapi.yaml"; got != want {
			t.Errorf("%s: %q, want %q", set, got, want)
		}
	}
}

// foldOf is the "More" fold that holds Branch names on page: its opening tag.
func foldOf(t *testing.T, page string) string {
	t.Helper()
	i := strings.Index(page, `id="more-branch-names"`)
	if i < 0 {
		t.Fatalf("no More fold around Branch names:\n%s", page)
	}
	j := strings.Index(page[i:], ">")
	return page[i : i+j]
}
