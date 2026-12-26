package weakspot

import (
	"fmt"
	"strings"
	"time"
)

// State is where a spot's task is.
type State string

const (
	Open    State = "open"       // agents work on it
	Live    State = "live"       // the fix is merged, and a newer version runs
	Person  State = "person"     // it waits for the operator
	Fixed   State = "fixed"      // over: it helped
	Little  State = "too_little" // over: too little use to tell
	NotLive State = "not_live"   // over: no newer version ran in time
	Decided State = "decided"    // over: a person closed it
)

// Watch is a spot's task, from its opening until its fix was checked. It
// holds nothing that leads to a workspace.
type Watch struct {
	ID       int64
	Spot     Spot
	Issue    int
	State    State
	Proposal bool
	Tries    int   // fixes that were checked and didn't help
	Before   Tally // the CheckDays before it opened
	Down     int   // by how many percent it happens less often, once fixed
	Opened, Closed,
	Live, Ended time.Time
}

// Version is one version of the server, and when it first ran.
type Version struct {
	Commit string
	First  time.Time
}

const (
	// LiveAfter is how long after its task was closed a version must have
	// started to hold the fix: building and starting one takes that long.
	LiveAfter = 30 * time.Minute
	// LiveWithin is how long a fix may wait for a newer version.
	LiveWithin = 7 * 24 * time.Hour
	// Quiet is how long a spot whose task is over opens no other.
	Quiet = 90 * 24 * time.Hour
)

// CheckedDays are the whole days a fix is checked on: the CheckDays after
// the day it went live.
func (w Watch) CheckedDays() (from, to time.Time) {
	from = Today(w.Live).AddDate(0, 0, 1)
	return from, from.AddDate(0, 0, CheckDays)
}

// Look is what is known about a task now.
type Look struct {
	Closed   time.Time // when its issue was closed, zero while it is open
	Versions []Version // oldest first
	After    Tally     // on CheckedDays
	Now      time.Time
}

// Do is what to write on the task's issue. Comment "" is nothing.
type Do struct {
	Comment string
	Reopen  bool
	Unlabel bool // take the task label off first, so no agent takes it
}

// Next is where w's task goes from here.
func Next(w Watch, l Look) (Watch, Do) {
	end := func(s State, say string) (Watch, Do) {
		w.State, w.Ended = s, l.Now
		return w, Do{Comment: say}
	}
	switch {
	case l.Closed.IsZero():
		if w.State == Live { // someone opened it again
			w.State, w.Closed, w.Live = Open, time.Time{}, time.Time{}
		}
		return w, Do{}
	case w.State == Person:
		w.Closed = l.Closed
		return end(Decided, "")
	case w.State == Open:
		w.Closed = l.Closed
		for _, v := range l.Versions {
			if !v.First.Before(l.Closed.Add(LiveAfter)) {
				w.State, w.Live = Live, v.First
				return w, Do{}
			}
		}
		if !l.Now.Before(l.Closed.Add(LiveWithin)) {
			return end(NotLive, "No newer version of the server ran in the 7 days after this was closed, so Mergepace can't tell whether it helped.")
		}
		return w, Do{}
	case w.State != Live:
		return w, Do{}
	}
	if _, to := w.CheckedDays(); l.Now.Before(to) {
		return w, Do{}
	}
	switch Verdict(w.Before, l.After) {
	case Helped:
		w.Down = Down(w.Before, l.After)
		return end(Fixed, fmt.Sprintf("Fixed: in the %d days after the fix went live, this happened %d%% less often than in the %d days before the task.", CheckDays, w.Down, CheckDays))
	case TooLittle:
		return end(Little, "Too little use to tell whether this helped, so Mergepace stops looking.")
	}
	w.Tries++
	w.Closed, w.Live = time.Time{}, time.Time{}
	const why = "In the 14 days after the fix went live, this happened about as often as before, so it is open again."
	if w.Tries > 1 {
		w.State = Person
		return w, Do{Comment: why + " A person decides what is next: this was the second fix.", Reopen: true, Unlabel: true}
	}
	w.State = Open
	return w, Do{Comment: why + " Find what the first fix missed.", Reopen: true}
}

// Sum adds up spot in days from from up to (not including) to. A version
// that made something worse is checked by what got worse.
func Sum(days []Day, spot Spot, from, to time.Time) Tally {
	if spot.Kind == WorseRelease {
		k, w, _ := strings.Cut(spot.What, " ")
		spot = Spot{Kind(k), w}
	}
	var t Tally
	for _, d := range days {
		if d.Spot == spot && !d.Date.Before(from) && d.Date.Before(to) {
			t.Count += d.Count
			t.Chances += d.Chances
		}
	}
	return t
}

const (
	// WorseTimes and WorseCases: a day with a new version is worse when a
	// count is WorseTimes higher than a week before, also as a share, with
	// WorseCases or more.
	WorseTimes = 3
	WorseCases = 10
)

// Worse compares day, on which the server got a new version, with the same
// weekday a week before, in the repositories counted on both, and gives the
// counts to save for each repository where something got worse.
func Worse(days []Day, day time.Time) map[string][]Count {
	day = Today(day)
	week := day.AddDate(0, 0, -7)
	type key struct {
		spot Spot
		repo string
	}
	now, before := map[key]Tally{}, map[key]Tally{}
	for _, d := range days {
		if d.Spot.Kind == WorseRelease {
			continue
		}
		switch k := (key{d.Spot, d.Repo}); {
		case d.Date.Equal(day):
			now[k] = Tally{now[k].Count + d.Count, now[k].Chances + d.Chances}
		case d.Date.Equal(week):
			before[k] = Tally{before[k].Count + d.Count, before[k].Chances + d.Chances}
		}
	}
	a, b := map[Spot]Tally{}, map[Spot]Tally{}
	for k, n := range now {
		if o, ok := before[k]; ok {
			a[k.spot] = Tally{a[k.spot].Count + n.Count, a[k.spot].Chances + n.Chances}
			b[k.spot] = Tally{b[k.spot].Count + o.Count, b[k.spot].Chances + o.Chances}
		}
	}
	out := map[string][]Count{}
	for k, n := range now {
		if _, ok := before[k]; !ok || n.Count == 0 || !worse(a[k.spot], b[k.spot]) {
			continue
		}
		out[k.repo] = append(out[k.repo], Count{Spot: Spot{WorseRelease, string(k.spot.Kind) + " " + k.spot.What}, Tally: n})
	}
	return out
}

func worse(now, before Tally) bool {
	return now.Count >= WorseCases && now.Count >= WorseTimes*before.Count &&
		now.Count*before.Chances >= WorseTimes*before.Count*now.Chances
}
