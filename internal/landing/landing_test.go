package landing

import (
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// A pull request may land by its label only when it carries it, and never
// from a fork, as a draft or on a branch Mergepace names.
func TestCandidate(t *testing.T) {
	t.Parallel()
	p := Pull{Branch: "jane/fix", Labels: []string{"docs", "Land"}}
	if !Candidate("land", p) {
		t.Error("with the label: not a candidate")
	}
	for name, change := range map[string]func(p *Pull){
		"a fork":             func(p *Pull) { p.Fork = true },
		"a draft":            func(p *Pull) { p.Draft = true },
		"Mergepace's branch": func(p *Pull) { p.Branch = "mergepace/setup" },
		"without the label":  func(p *Pull) { p.Labels = []string{"docs", "landing"} },
	} {
		q := p
		change(&q)
		if Candidate("land", q) {
			t.Errorf("%s: a candidate", name)
		}
	}
	if p.Labels = append(p.Labels, ""); Candidate("", p) {
		t.Error("off: a candidate")
	}
}

// The newest change of this label on this pull request counts, whatever
// order the events come in; at the same time, taking it off wins.
func TestLast(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 28, 9, 0, 0, 0, time.UTC)
	ev := func(pr int, label string, on bool, by string, after time.Duration) events.Event {
		return Event("acme/app", pr, label, Change{Added: on, By: by, At: at.Add(after)})
	}
	evs := []events.Event{
		ev(7, "land", true, "jane", 2*time.Minute), ev(7, "Land", false, "bo", time.Minute), ev(7, "land", true, "ann", 0),
		ev(7, "docs", false, "bo", time.Hour), ev(8, "land", false, "bo", time.Hour),
		{Kind: events.PRLandLabel, PR: 7, Detail: "something land", At: at.Add(time.Hour)}, {Kind: events.PRMerged, PR: 7, Detail: "added land", At: at.Add(time.Hour)},
	}
	for range 2 {
		if c, ok := Last(evs, 7, "land"); !ok || !c.Added || c.By != "jane" || !c.At.Equal(at.Add(2*time.Minute)) {
			t.Errorf("last %+v %v, want jane's", c, ok)
		}
		slices.Reverse(evs)
	}
	tie := []events.Event{ev(7, "land", true, "jane", 0), ev(7, "land", false, "bo", 0)}
	for range 2 {
		if c, ok := Last(tie, 7, "land"); !ok || c.Added {
			t.Errorf("at the same time: %+v %v, want it taken off", c, ok)
		}
		slices.Reverse(tie)
	}
	if _, ok := Last(evs, 9, "land"); ok {
		t.Error("a pull request nobody labelled has a change")
	}
}

// Only a label put on by an agent the repository lists, or by an account
// with write access, counts; one that can't be read doesn't.
func TestCounts(t *testing.T) {
	t.Parallel()
	agents := []string{"builder-bot[bot]"}
	for name, tc := range map[string]struct {
		c          Change
		writer, ok bool
		want       bool
	}{
		"a writer":              {Change{Added: true, By: "jane"}, true, true, true},
		"no write access":       {Change{Added: true, By: "jane"}, false, true, false},
		"access unread":         {Change{Added: true, By: "jane"}, true, false, false},
		"a listed agent":        {Change{Added: true, By: "Builder-Bot[bot]"}, false, false, true},
		"taken off":             {Change{By: "jane"}, true, true, false},
		"nobody knows who":      {Change{Added: true}, true, true, false},
		"taken off by an agent": {Change{By: "builder-bot[bot]"}, true, true, false},
	} {
		if got := Counts(tc.c, agents, func(string) (bool, bool) { return tc.writer, tc.ok }); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}
