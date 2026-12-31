package stats

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

func TestMergeFlow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	merged := func(ago time.Duration, testsSec float64, runs int, workSec float64) Pull {
		return Pull{Outcome: OutcomeMerged, Ended: now.Add(-ago),
			Seconds: map[string]float64{PartTests: testsSec, PartWorking: workSec, PartMerge: 9999, PartAgent: 9999},
			Started: map[string]int{PartTests: runs}}
	}
	rows := []Pull{
		merged(time.Hour, 600, 2, 3600),    // 5 min a run, 1.17 h to ready
		merged(2*time.Hour, 900, 3, 7200),  // 5 min a run, 2.25 h
		merged(3*time.Hour, 1200, 2, 3600), // 10 min a run, 1.33 h
		merged(8*24*time.Hour, 60, 1, 60),  // older than 7 days: left out
		{Outcome: OutcomeClosed, Ended: now.Add(-time.Hour), Seconds: map[string]float64{PartTests: 1}, Started: map[string]int{PartTests: 1}},
		{Outcome: OutcomeOpen, Seconds: map[string]float64{PartTests: 1}, Started: map[string]int{PartTests: 1}},
	}
	f := MergeFlow(rows, now)
	if f.Merges != 3 {
		t.Fatalf("merges %d, want 3 (not the closed, open or older ones)", f.Merges)
	}
	if f.CIMinutes != 5 {
		t.Errorf("CI minutes %v, want the median 5", f.CIMinutes)
	}
	// Waiting for an agent and for the merge don't count toward ready.
	if want := 4800.0 / 3600; f.ReadyHours < want-0.01 || f.ReadyHours > want+0.01 {
		t.Errorf("ready hours %v, want about %v", f.ReadyHours, want)
	}
	if got := MergeFlow(nil, now); got.Merges != 0 || got.CIMinutes != 0 || got.ReadyHours != 0 {
		t.Errorf("no rows: %+v, want zeros (unknown)", got)
	}
}

func TestSuggestMergeLimit(t *testing.T) {
	t.Parallel()
	for _, s := range Suggest(SuggestInput{MergeCIMinutes: 9}) {
		if s.ID == SuggestMergeLimit {
			t.Fatalf("shown while merging isn't the limit: %+v", s)
		}
	}
	s := only(t, SuggestInput{MergeLimit: 6, MergeCIMinutes: 9}, SuggestMergeLimit)
	if s.Sentence != "Each merge waits for 9 min of CI: make it faster or use the merge queue." || s.Kind != KindAsk || s.Action() != ActionHost {
		t.Fatalf("suggestion %+v", s)
	}
}

func TestFalseStop(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	from, to := t0.Add(-time.Hour), t0.Add(24*time.Hour)
	ev := func(kind, detail string, after time.Duration) events.Event {
		return events.Event{Kind: kind, Detail: detail, At: t0.Add(after)}
	}
	merge := ev(events.PRMerged, "", 36*time.Minute)
	merge.PR = 7
	if got := FalseStop([]events.Event{ev(events.MainRed, "aaaaaaaaaaaa", 0), ev(events.MainGreen, "aaaaaaaaaaaa", 6*time.Minute), merge}, from, to); got != 36*time.Minute {
		t.Errorf("same commit: %v, want 36m", got)
	}
	if got := FalseStop([]events.Event{ev(events.MainRed, "aaaaaaaaaaaa", 0), ev(events.MainGreen, "bbbbbbbbbbbb", 6*time.Minute), merge}, from, to); got != 0 {
		t.Errorf("green on another commit: %v, want 0", got)
	}
	if got := FalseStop([]events.Event{ev(events.MainRed, "aaaaaaaaaaaa", 0), ev(events.MainGreen, "aaaaaaaaaaaa", 6*time.Minute)}, from, to); got != 0 {
		t.Errorf("no merge since: %v, want 0 (not known to have ended)", got)
	}
	early := ev(events.PRMerged, "", 3*time.Minute)
	if got := FalseStop([]events.Event{ev(events.MainRed, "aaaaaaaaaaaa", 0), early, ev(events.MainGreen, "aaaaaaaaaaaa", 6*time.Minute), merge}, from, to); got != 0 {
		t.Errorf("merged while red: %v, want 0 (nothing stopped)", got)
	}
}

func TestEmptyGreenTrains(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	from, to := t0.Add(-time.Hour), t0.Add(24*time.Hour)
	trains := []TrainEnd{
		{Why: "moved", Pulls: []int{1, 2}, Started: t0, Ended: t0.Add(30 * time.Minute)},
		{Why: "held", Pulls: []int{3, 4}, Started: t0, Ended: t0.Add(40 * time.Minute)},
		{Why: "not_green", Pulls: []int{5, 6}, Started: t0, Ended: t0.Add(50 * time.Minute)},
		{Why: TrainLanded, Pulls: []int{8}, Started: t0, Ended: t0.Add(50 * time.Minute)},
	}
	evs := []events.Event{{Kind: events.PRMerged, PR: 3, At: t0.Add(35 * time.Minute)}}
	if got := EmptyGreenTrains(trains, evs, from, to); got != 1 {
		t.Errorf("got %d, want 1: landed 0 of 2 counts, 1 of 2 doesn't, a red or a landed train doesn't", got)
	}
}

func TestMergeFlowLines(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)
	from := to.Add(-7 * 24 * time.Hour)
	pull := func(n int, ended time.Time, mergeSec float64) Pull {
		return Pull{PR: n, Outcome: OutcomeMerged, Ended: ended,
			Seconds: map[string]float64{PartMerge: mergeSec}, Started: map[string]int{PartMerge: 1}}
	}
	var pulls []Pull
	var evs []events.Event
	for i := 1; i <= 5; i++ {
		pulls = append(pulls, pull(i, from.Add(time.Duration(i)*time.Hour), 600))
		evs = append(evs, events.Event{Kind: events.TestRun, PR: i, At: from.Add(time.Duration(i) * time.Hour), Detail: "ci success 3"})
	}
	in := MergeFlowInput{Pulls: pulls, Events: evs}
	lines := MergeFlowLines(in, from, to)
	keys := map[string]MoreLine{}
	for _, l := range lines {
		keys[l.Key] = l
	}
	if l := keys[MoreReadyToMerged]; l.Value != "median 10 min, 1 in 10 took over 10 min" || l.Of != "before: not known" {
		t.Errorf("ready line %+v", l)
	}
	if l := keys[MoreRunsPerMerged]; l.Value != "1.0" {
		t.Errorf("runs line %+v", l)
	}
	if _, ok := keys[MoreEmptyTrains]; ok {
		t.Error("trains weren't read: that line must be left out, not shown as 0")
	}
	if l := keys[MoreFalseStop]; l.Value != "0 min" {
		t.Errorf("false stop line %+v", l)
	}
	if got := MergeFlowLines(MergeFlowInput{Pulls: pulls[:4], Events: evs}, from, to); got != nil {
		t.Errorf("4 merges: %v, want none shown", got)
	}
}
