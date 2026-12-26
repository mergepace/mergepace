package weakspot

import (
	"strings"
	"testing"
	"time"
)

func at(days, hours int) time.Time {
	return Today(now).AddDate(0, 0, days).Add(time.Duration(hours) * time.Hour)
}

func TestNext(t *testing.T) {
	t.Parallel()
	open := Watch{ID: 1, Spot: Spot{PromiseBroken, "idle_team"}, Issue: 7, State: Open, Before: Tally{40, 100}, Opened: at(-40, 0)}
	live := open
	live.State, live.Closed, live.Live = Live, at(-20, 0), at(-18, 3)
	again := live
	again.Tries = 1
	person := open
	person.State = Person
	versions := []Version{{"old", at(-30, 0)}, {"toosoon", at(-20, 0).Add(time.Minute)}, {"new", at(-18, 3)}}
	for name, c := range map[string]struct {
		was    Watch
		closed time.Time
		vs     []Version
		after  Tally
		now    time.Time
		state  State
		say    string // in the comment
		reopen bool
	}{
		"still open":                {was: open, now: at(0, 0), state: Open},
		"merged, no new version":    {was: open, closed: at(-1, 0), vs: versions, now: at(0, 0), state: Open},
		"no new version in 7 days":  {was: open, closed: at(-8, 0), vs: versions, now: at(0, 0), state: NotLive, say: "can't tell"},
		"a new version runs":        {was: open, closed: at(-20, 0), vs: versions, now: at(-18, 4), state: Live},
		"13 days after":             {was: live, closed: at(-20, 0), after: Tally{0, 100}, now: at(-4, 1), state: Live},
		"it helped":                 {was: live, closed: at(-20, 0), after: Tally{10, 100}, now: at(-3, 1), state: Fixed, say: "75% less often"},
		"too little":                {was: live, closed: at(-20, 0), after: Tally{0, 20}, now: at(-3, 1), state: Little, say: "Too little use to tell"},
		"no change":                 {was: live, closed: at(-20, 0), after: Tally{39, 100}, now: at(-3, 1), state: Open, say: "open again", reopen: true},
		"no change a second time":   {was: again, closed: at(-20, 0), after: Tally{39, 100}, now: at(-3, 1), state: Person, say: "A person", reopen: true},
		"someone opened it again":   {was: live, now: at(-3, 1), state: Open},
		"with a person, still open": {was: person, now: at(0, 0), state: Person},
		"a person closed it":        {was: person, closed: at(-1, 0), now: at(0, 0), state: Decided},
	} {
		got, do := Next(c.was, Look{Closed: c.closed, Versions: c.vs, After: c.after, Now: c.now})
		if got.State != c.state || do.Reopen != c.reopen || (do.Comment == "") != (c.say == "") || !strings.Contains(do.Comment, c.say) {
			t.Errorf("%s: %s, %+v", name, got.State, do)
		}
		if got.Ended.IsZero() == (c.state == Fixed || c.state == Little || c.state == NotLive || c.state == Decided) {
			t.Errorf("%s: %s ended %v", name, got.State, got.Ended)
		}
		if do.Unlabel != (c.state == Person && c.reopen) {
			t.Errorf("%s: the task label goes %v", name, do.Unlabel)
		}
		if strings.Contains(do.Comment, "100") || strings.Contains(do.Comment, "39") {
			t.Errorf("%s: the comment says a count: %s", name, do.Comment)
		}
	}
}

func TestAfterDays(t *testing.T) {
	t.Parallel()
	w := Watch{Live: at(-18, 3)}
	from, to := w.CheckedDays()
	if !from.Equal(at(-17, 0)) || !to.Equal(at(-3, 0)) {
		t.Errorf("%v to %v: want the 14 whole days after the day it went live", from, to)
	}
}

func TestSum(t *testing.T) {
	t.Parallel()
	inner := day("a", 2, WastedRun, "pace_reached", 4)
	days := []Day{inner, day("b", 3, WastedRun, "pace_reached", 1), day("b", 9, WastedRun, "pace_reached", 1), day("a", 2, WastedRun, "silent", 4)}
	from, to := at(-7, 0), at(0, 0)
	if got := Sum(days, inner.Spot, from, to); got != (Tally{5, 200}) {
		t.Errorf("%+v", got)
	}
	if got := Sum(days, Spot{WorseRelease, "wasted_run pace_reached"}, from, to); got != (Tally{5, 200}) {
		t.Errorf("a worse version is checked by what got worse: %+v", got)
	}
}

func TestWorse(t *testing.T) {
	t.Parallel()
	const n = 1 // the day that is over
	of := func(ws string, back, count, chances int) Day {
		d := day(ws, back, WastedRun, "pace_reached", count)
		d.Chances = chances
		return d
	}
	rel := at(-n, 0)
	for name, c := range map[string]struct {
		days []Day
		want int
	}{
		"3 times, 12 cases":      {[]Day{of("a", n, 12, 100), of("a", n+7, 4, 100)}, 1},
		"2.9 times":              {[]Day{of("a", n, 29, 100), of("a", n+7, 10, 100)}, 0},
		"9 cases":                {[]Day{of("a", n, 9, 100), of("a", n+7, 1, 100)}, 0},
		"3 times the work":       {[]Day{of("a", n, 30, 300), of("a", n+7, 10, 100)}, 0},
		"a new repository":       {[]Day{of("a", n, 40, 100)}, 0},
		"new and old together":   {[]Day{of("a", n, 40, 100), of("b", n, 4, 100), of("b", n+7, 4, 100)}, 0},
		"none the week before":   {[]Day{of("a", n, 10, 100), of("a", n+7, 0, 100)}, 1},
		"a kind of the release":  {[]Day{day("a", n, WorseRelease, "wasted_run silent", 40), day("a", n+7, WorseRelease, "wasted_run silent", 1)}, 0},
		"in two repositories":    {[]Day{of("a", n, 20, 100), of("a", n+7, 1, 100), of("b", n, 20, 100), of("b", n+7, 1, 100)}, 2},
		"only one of them is it": {[]Day{of("a", n, 40, 100), of("a", n+7, 1, 100), of("b", n, 0, 100), of("b", n+7, 0, 100)}, 1},
	} {
		got := Worse(c.days, rel)
		if len(got) != c.want {
			t.Errorf("%s: %+v, want %d", name, got, c.want)
		}
		for repo, counts := range got {
			if repo == "" || len(counts) != 1 || counts[0].Spot != (Spot{WorseRelease, "wasted_run pace_reached"}) {
				t.Errorf("%s: %s %+v", name, repo, counts)
			}
		}
	}
}
