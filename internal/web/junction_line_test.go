package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

// A merge from the last day reads "N minutes ago"; a day or older keeps its date.
func TestMergedWhen(t *testing.T) {
	t.Parallel()
	if got, want := mergedWhen(lineNow.Add(-35*time.Minute), lineNow), agoMark(lineNow.Add(-35*time.Minute), lineNow); got != want {
		t.Errorf("recent = %q, want %q", got, want)
	}
	if got := mergedWhen(lineNow.Add(-25*time.Hour), lineNow); got != "Wed Dec 23, 11:00 UTC" {
		t.Errorf("a day old = %q", got)
	}
}

// Main's newest merges are shown by their title, as text, and one with no
// saved title still says what it is.
func TestNewestMergesShowTheirTitle(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", MergesKnown: true, Merges: []mergeSeen{
		{PR: 172, At: lineNow.Add(-time.Minute), Title: "feat: <b>search</b>"}, {PR: 171, At: lineNow.Add(-time.Hour)}}}
	app, _, done := issuesApp(t)
	defer done()
	var out strings.Builder
	if err := app.pageTemplates("repo").ExecuteTemplate(&out, "mp-main", d.line(lineNow, time.UTC).Main); err != nil {
		t.Fatal(err)
	}
	has(t, out.String(), `<a href="/r/acme/app/pr/172">feat: &lt;b&gt;search&lt;/b&gt;</a>`, `>#172, `, `>A pull request with no title yet, #171</a>`)
}

// A ready change that only waits for the merge train says "Next to merge";
// any other hold says "Held".
func TestLineTrainWaitIsNextToMerge(t *testing.T) {
	t.Parallel()
	for state, want := range map[string]string{
		heldWords(trainFormingWhy):            "Next to merge",
		heldWords(nextToMergeAfter(12)):       "Next to merge",
		heldWords(heldSettingsWhy):            "Held",
		heldWords("Mergepace is paused here"): "Held",
	} {
		d := liveData{Repo: "acme/app"}
		d.Over.Pulls = []overviewPull{{Number: 7, Title: "x", Phase: stats.PhaseReady, State: state}}
		if got := d.line(lineNow, time.UTC).Rows[0].Words; got != want {
			t.Errorf("%q: %q, want %q", state, got, want)
		}
	}
}
