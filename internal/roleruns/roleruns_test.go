package roleruns_test

import (
	"testing"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/roleruns"
	"github.com/mergepace/mergepace/internal/route"
)

func TestLineSaysOnlyWhatIsSaved(t *testing.T) {
	t.Parallel()
	c := roleruns.Counts{"builder": 12, "planner": 1, roleruns.Docs: 3, "recovery": 9}
	for id, want := range map[string]string{
		"builders": "Line. Started 12 times in the last 7 days.",
		"planner":  "Line. Started once in the last 7 days.",
		"docs":     "Line. 3 tasks taken in the last 7 days.",
		"qa":       "Line.",
		"helper":   "Line.",
		"":         "Line.",
	} {
		if got := c.Line(id, "Line."); got != want {
			t.Errorf("%q says %q, want %q", id, got, want)
		}
	}
	if got := roleruns.Counts(nil).Line("builders", "Line."); got != "Line." {
		t.Errorf("with nothing read: %q", got)
	}
	if roleruns.DocsTask != route.DocsRefPrefix || roleruns.NotesTask != route.ReleaseNotesRef {
		t.Error("the docs tasks counted aren't the ones the router makes")
	}
	for _, id := range []string{"builders", "reviewers", "planner", "security", "qa", "docs", "sorter", "improver"} {
		if f, ok := featurelist.ByID(id); !ok || f.Page != featurelist.Agents {
			t.Errorf("%s isn't a feature of Agents", id)
		}
	}
}
