package stats

import (
	"testing"
	"time"
)

func TestHeadline(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	from := to.Add(-7 * 24 * time.Hour)
	prevFrom := from.Add(-7 * 24 * time.Hour)
	hrs := func(h float64) float64 { return h * 3600 }

	merged := func(pr int, end time.Time, task string, ready float64, asked, failed int) Pull {
		return Pull{PR: pr, Task: task, Opened: end.Add(-time.Hour), Ended: end, Outcome: OutcomeMerged,
			Seconds: map[string]float64{PartAgent: hrs(ready - 1), PartReviewAgent: hrs(1)}, ChangesAsked: asked, CommitsFailed: failed}
	}
	var pulls []Pull
	// This week: 6 merged (ready 1..6 h), 1 with changes asked, 1 closed.
	for i := 1; i <= 6; i++ {
		asked := 0
		if i == 2 {
			asked = 1
		}
		pulls = append(pulls, merged(i, from.Add(time.Duration(i)*time.Hour), "#1", float64(i)+1, asked, 0))
	}
	pulls = append(pulls, Pull{PR: 7, Opened: from, Ended: from.Add(time.Hour), Outcome: OutcomeClosed})
	// Before: 5 merged, each 2 h, all first time.
	for i := 0; i < 5; i++ {
		pulls = append(pulls, merged(20+i, prevFrom.Add(time.Duration(i+1)*time.Hour), "#2", 2, 0, 0))
	}
	// Open pull requests never count.
	pulls = append(pulls, Pull{PR: 99, Opened: from, Outcome: OutcomeOpen})

	runs := []Run{
		{ID: "a", Start: true, Started: from.Add(time.Hour), DidSomething: true},
		{ID: "b", Start: true, Started: from.Add(2 * time.Hour), Silent: true},
		{ID: "c", Start: true, Started: from.Add(3 * time.Hour)}, // idle
		{ID: "d", Start: true, Started: prevFrom.Add(time.Hour), DidSomething: true},
	}
	eps := []RedEpisode{
		{Start: from.Add(24 * time.Hour), End: from.Add(48 * time.Hour)},
		{Start: to.Add(-24 * time.Hour), Open: true},
	}
	h := Headline(HeadlineInput{Pulls: pulls, Runs: runs, Episodes: eps}, from, to)

	if h.This.Ended != 7 || h.This.Merged != 6 || h.Before.Merged != 5 || h.This.Few || h.Before.Few {
		t.Fatalf("counts: %+v %+v", h.This, h.Before)
	}
	if h.This.MergedPerDay != 0.9 || h.Before.MergedPerDay != 0.7 {
		t.Errorf("merged a day: %v, %v", h.This.MergedPerDay, h.Before.MergedPerDay)
	}
	// Ready: 2..7 h: median 4.5 h, slowest 10% is the 6th of 6.
	if h.This.ReadyMedian != 270*time.Minute || h.This.ReadySlowest != 7*time.Hour || h.Before.ReadyMedian != 2*time.Hour {
		t.Errorf("ready: %v %v / %v", h.This.ReadyMedian, h.This.ReadySlowest, h.Before.ReadyMedian)
	}
	if h.This.FirstTime != 5.0/6 || h.Before.FirstTime != 1 {
		t.Errorf("first time: %v %v", h.This.FirstTime, h.Before.FirstTime)
	}
	// 2 of 3 runs did nothing. The closed pull request is counted on its own.
	if h.This.Closed != 1 || h.Before.Closed != 0 || h.This.RunsWasted != 2 || h.This.Runs != 3 || h.Before.RunsWasted != 0 || h.Before.Runs != 1 {
		t.Errorf("runs: %+v %+v", h.This, h.Before)
	}
	// Red 1 day, then 1 day open: 5 of 7 days green; 2 breaks.
	if g := h.This.MainGreen; g < 0.714 || g > 0.715 || h.This.MainBreaks != 2 || h.Before.MainGreen != 1 {
		t.Errorf("main: %v %d", h.This.MainGreen, h.This.MainBreaks)
	}
	// Changes: merged a day +29% better; ready +125% worse; first time -17% same;
	// wasted from 0: no verdict; main green -29% worse.
	want := map[string]HeadlineChange{
		"merged": {VerdictBetter, true}, "ready": {VerdictWorse, true}, "first": {VerdictSame, false},
		"wasted": {}, "main": {VerdictWorse, false},
	}
	got := map[string]HeadlineChange{"merged": h.Merged, "ready": h.Ready, "first": h.FirstTime, "wasted": h.Wasted, "main": h.MainGreen}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s change: got %+v, want %+v", k, got[k], w)
		}
	}
	// Biggest wait: agent waits 1..6 h = 21 h vs review 6 h.
	if h.Wait == nil || h.Wait.Part != PartAgent || h.Wait.Share != 78 || h.Wait.Sentence != "Waiting for an agent: 78% of waiting" {
		t.Errorf("wait: %+v", h.Wait)
	}
}

// The words every page shares: one way to round, one "too few" (#1576).
func TestHeadlineWords(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ got, want string }{
		{PerDayWords(PerDay(9, 7)), "1.3 a day"}, {PerDayWords(PerDay(7, 7)), "1 a day"},
		{PerDayWords(PerDay(3, 0)), "0 a day"}, {PerDayWords(PerDay(525, 7)), "75 a day"},
		{WastedShare(6, 18), "33%"}, {WastedShare(1, 8), "13%"}, {WastedShare(0, 4), "0%"}, {WastedShare(0, 0), ""},
		{TooFewYet(2), "Shows after 5 finished pull requests from agents (2 so far)"},
	} {
		if c.got != c.want {
			t.Errorf("got %q, want %q", c.got, c.want)
		}
	}
}

func TestHeadlineTooFewAndNoArrow(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	from := to.Add(-7 * 24 * time.Hour)
	var pulls []Pull
	// This period 5 ended, the one before only 4: below 5 there, so no verdicts.
	for i := 0; i < 5; i++ {
		pulls = append(pulls, Pull{PR: i + 1, Ended: from.Add(time.Hour), Outcome: OutcomeMerged})
	}
	for i := 0; i < 4; i++ {
		pulls = append(pulls, Pull{PR: 10 + i, Ended: from.Add(-time.Hour), Outcome: OutcomeMerged})
	}
	h := Headline(HeadlineInput{Pulls: pulls}, from, to)
	if h.This.Few || !h.Before.Few || h.Before.Ended != 4 || h.Before.TooFew() != "Shows after 5 finished pull requests from agents (4 so far)" {
		t.Fatalf("few: %+v %+v", h.This, h.Before)
	}
	if h.Merged != (HeadlineChange{}) || h.MainGreen != (HeadlineChange{}) {
		t.Errorf("verdict with too few pull requests before: %+v %+v", h.Merged, h.MainGreen)
	}
	if h.Wait != nil {
		t.Errorf("wait with no waiting time: %+v", h.Wait)
	}
}

func TestHeadlineNoTaskStartsAtOpened(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 12, 14, 0, 0, 0, 0, time.UTC)
	from := to.Add(-7 * 24 * time.Hour)
	end := from.Add(10 * time.Hour)
	// No task: its parts (here 9 h of waiting for an agent) don't count; the
	// time runs from pr_opened.
	p := Pull{PR: 1, Opened: end.Add(-30 * time.Minute), Ended: end, Outcome: OutcomeMerged,
		Seconds: map[string]float64{PartAgent: 9 * 3600}}
	h := Headline(HeadlineInput{Pulls: []Pull{p}}, from, to)
	if h.This.ReadyMedian != 30*time.Minute || !h.This.Few {
		t.Errorf("no task: %v few=%v", h.This.ReadyMedian, h.This.Few)
	}
	// A task with no timed part falls back to pr_opened too.
	p.Task = "#5"
	p.Seconds = nil
	if h := Headline(HeadlineInput{Pulls: []Pull{p}}, from, to); h.This.ReadyMedian != 30*time.Minute {
		t.Errorf("task without parts: %v", h.This.ReadyMedian)
	}
}

func TestHeadlineChangeRule(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		now, before float64
		enough, up  bool
		want        HeadlineChange
	}{
		{120, 100, true, true, HeadlineChange{VerdictBetter, true}},
		{119, 100, true, true, HeadlineChange{VerdictSame, false}},
		{80, 100, true, true, HeadlineChange{VerdictWorse, false}},
		{80, 100, true, false, HeadlineChange{VerdictBetter, false}},
		{200, 100, false, true, HeadlineChange{}},
		{5, 0, true, true, HeadlineChange{}},
	} {
		if got := headlineChange(c.now, c.before, c.enough, c.up); got != c.want {
			t.Errorf("%+v: got %+v", c, got)
		}
	}
}
