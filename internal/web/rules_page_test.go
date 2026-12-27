package web

import (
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
