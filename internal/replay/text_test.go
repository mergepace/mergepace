package replay

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/stats"
)

// The text summary says the Report page's measure first, in the page's
// words, then all the time main was red.
func TestWriteTextSaysThePageMeasureFirst(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	WriteText(&b, Analyze(redBeforeAndAfterMerge(), config.Default(), at(12)))
	out := b.String()
	failed := strings.Index(out, "main's tests failed: 2 h 30 min\n  "+stats.MainTotalsHint+"\n")
	red := strings.Index(out, "All the time main was red, any workflow: 6 h\n")
	if failed < 0 || red < 0 || red < failed {
		t.Errorf("want the page's measure, then all the time main was red:\n%s", out)
	}
}

func TestWriteTextNoMergeBrokeMain(t *testing.T) {
	t.Parallel()
	var b strings.Builder
	WriteText(&b, Analyze(Data{Repo: "acme/app", DefaultBranch: "main", From: t0, To: at(24)}, config.Default(), at(24)))
	if out := b.String(); !strings.Contains(out, "No merge broke the tests on main.\n") || strings.Contains(out, "tests failed:") {
		t.Errorf("no merge broke main:\n%s", out)
	}
}
