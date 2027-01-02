package whoseturn

import (
	"strings"
	"testing"
)

func TestGaveUpLines(t *testing.T) {
	t.Parallel()
	g := GaveUp{Title: "PR #913", Job: "test (rest)", URL: "https://git.example/run/9", Failing: "2 h 40 min", Tried: "2 h 35 min"}
	want := "PR #913 can't merge yet. The CI check test (rest) has been failing for 2 h 40 min (https://git.example/run/9). An agent last tried 2 h 35 min ago and stopped without a fix. Nobody is on it now."
	if got := g.Words(); got != want {
		t.Errorf("Words = %q, want %q", got, want)
	}
	g = GaveUp{Title: "PR #913", Failing: "1 h", NeverTried: true, Planned: true}
	got := g.Words()
	if !strings.Contains(got, "No agent has tried yet.") || !strings.Contains(got, NobodyOnIt+" Mergepace starts one as soon as it may.") {
		t.Errorf("planned start not said: %q", got)
	}
	g.Tried, g.NeverTried = "5 min", false
	if got := g.Words(); strings.Contains(got, "as soon as it may") {
		t.Errorf("a change an agent tried says a start is planned: %q", got)
	}
	if StartAgainAction == SeeFailingAction {
		t.Error("the two buttons share a label")
	}
}
