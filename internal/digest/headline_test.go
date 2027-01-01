package digest

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/stats"
)

func TestHeadlineRows(t *testing.T) {
	t.Parallel()
	h := stats.HeadlineNumbers{
		This:   stats.HeadlinePeriod{Ended: 8, Merged: 7, MergedPerDay: 1, ReadyMedian: 3 * time.Hour, ReadySlowest: 9 * time.Hour, FirstTime: 0.71, RunsWasted: 9, Runs: 50, MainGreen: 0.96, MainBreaks: 1},
		Before: stats.HeadlinePeriod{Ended: 6, Merged: 5, MergedPerDay: 0.7, ReadyMedian: 2 * time.Hour, FirstTime: 0.8, RunsWasted: 5, Runs: 40, MainGreen: 1},
		Merged: stats.HeadlineChange{Verdict: stats.VerdictBetter, Up: true},
		Ready:  stats.HeadlineChange{Verdict: stats.VerdictWorse, Up: true},
		Wasted: stats.HeadlineChange{Verdict: stats.VerdictSame},
		Wait:   &stats.BiggestWait{Sentence: "Waiting for the reviewer agent: 41% of waiting"},
	}
	rows := HeadlineRows(h)
	want := []string{"1 a day|↑ better", "3 h usual|↑ worse", "71%|", "18%|about the same", "96%|", "Waiting for the reviewer agent: 41% of waiting|"}
	if len(rows) != len(want) {
		t.Fatalf("%d rows", len(rows))
	}
	for i, r := range rows {
		if got := r.Value + "|" + r.Change; got != want[i] {
			t.Errorf("row %d (%s): %q, want %q", i, r.Label, got, want[i])
		}
	}
	if rows[1].Sub != "1 in 10 took over 9 h" || rows[3].Sub != "9 of 50 runs" || rows[4].Sub != "1 break" || rows[0].Last != "0.7 a day" {
		t.Errorf("rows %+v", rows)
	}
	h.This.Closed = 2 // closed changes are said beside the merged ones, and no run is wasted for them
	if again := HeadlineRows(h); again[0].Sub != "7 merged, 2 closed without merging" || again[3] != rows[3] {
		t.Errorf("with 2 closed: %+v and %+v", again[0], again[3])
	}
	if rows[5].Last != "" || strings.Contains(lastWeek(WeekRows(rows)[5]), "last week") {
		t.Errorf("the biggest wait has nothing to compare: %+v", rows[5])
	}
}

func TestHeadlineRowsTooFew(t *testing.T) {
	t.Parallel()
	h := stats.HeadlineNumbers{This: stats.HeadlinePeriod{Ended: 3, Merged: 3, Few: true, MergedPerDay: 0.4}, Before: stats.HeadlinePeriod{Ended: 9}}
	rows := HeadlineRows(h)
	if rows[0].Value != "0.4 a day" {
		t.Errorf("merged a day: %q", rows[0].Value)
	}
	for _, r := range rows[1:5] {
		if r.Value != "Shows after 5 finished pull requests from agents (3 so far)" || r.Change != "" || r.Sub != "" {
			t.Errorf("%s: %+v", r.Label, r)
		}
	}
	if rows[5].Value != "–" {
		t.Errorf("no wait: %q", rows[5].Value)
	}
	// A week before with too few has no number to compare with.
	h.This, h.Before = stats.HeadlinePeriod{Ended: 9, Merged: 9}, h.This
	for _, r := range HeadlineRows(h)[1:5] {
		if r.Last != "too few to compare" {
			t.Errorf("%s compares with %q", r.Label, r.Last)
		}
	}
}

// Main that failed for 6 minutes in a week isn't "100%" green (#478).
func TestMainGreenNeverRoundsUpToAll(t *testing.T) {
	t.Parallel()
	for x, want := range map[float64]string{1: "100%", 1 - 6.0/(7*24*60): "99.9%", 0.99999: "99.9%", 0.996: "99.6%", 0.96: "96%", 0: "0%"} {
		if got := greenPercent(x); got != want {
			t.Errorf("greenPercent(%v) = %s, want %s", x, got, want)
		}
	}
}
