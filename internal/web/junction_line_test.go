package web

import (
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
