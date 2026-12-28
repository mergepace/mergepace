package usage

import (
	"slices"
	"strings"
	"time"
)

// Slowing down before a plan's limit (docs/design/resume/README.md, section
// 6; #1475): near the end of a plan window agents finish work instead of
// starting it. From SlowPercent of a window no new big task starts, from
// FinishPercent no new task at all, and the plan limit already set (95 unless
// changed) still stops everything.

const (
	// SlowPercent is the share of a plan window from which no new big task
	// (one of the strong tier) starts.
	SlowPercent = 80
	// FinishPercent is the share from which no new task starts: what is left
	// goes to fixing, reviewing and merging.
	FinishPercent = 90
	// learnStops is how many of the newest stops a limit is learned from.
	learnStops = 3
)

// PlanSlow is until when new work waits for a plan window that is nearly
// used: Big for new big tasks, New for every new task. Zero: not held.
type PlanSlow struct {
	Big, New time.Time
}

// HoldsNew says until when a new task waits at now; big is true for one of
// the strong tier. It is false when none waits.
func (p PlanSlow) HoldsNew(big bool, now time.Time) (until time.Time, percent int, held bool) {
	switch {
	case p.New.After(now):
		return p.New, FinishPercent, true
	case big && p.Big.After(now):
		return p.Big, SlowPercent, true
	}
	return time.Time{}, 0, false
}

// Reading is one usage report as a limit is learned from it: which run it is
// about, who sent it, when it came and the run's usage so far (Usage).
type Reading struct {
	Run, Login string
	At         time.Time
	Total      float64
}

// WindowUse is what login's runs used by readings received after from and up
// to to: each run once, at the largest total any of its readings gave (they
// are totals so far). first is when the earliest of them came.
func WindowUse(list []Reading, login string, from, to time.Time) (used float64, first time.Time) {
	runs := map[string]float64{}
	for _, r := range list {
		if !strings.EqualFold(r.Login, login) || !r.At.After(from) || r.At.After(to) {
			continue
		}
		runs[r.Run] = max(runs[r.Run], r.Total)
		if first.IsZero() || r.At.Before(first) {
			first = r.At
		}
	}
	for _, n := range runs {
		used += n
	}
	return used, first
}

// Learned is what an account's earlier stops say of its limit.
type Learned struct {
	Login string
	// Limits are what its runs had used in the 5 hours before each stop, the
	// newest first.
	Limits []float64
	// ResetAt is when the newest stop's limit reset (zero: not known): what
	// was used before it is not in the window now.
	ResetAt time.Time
}

// limit is the middle of the newest learnStops limits (the lower one of two);
// 0 when nothing was learned.
func (l Learned) limit() float64 {
	var known []float64
	for _, n := range l.Limits {
		if n > 0 && len(known) < learnStops {
			known = append(known, n)
		}
	}
	if len(known) == 0 {
		return 0
	}
	slices.Sort(known)
	return known[(len(known)-1)/2]
}

// SlowFor is the slowdown l's account asks for at now, from the readings of
// the last 5 hours: the share it has used of the limit its stops taught, until
// the window that began with the first of them ends. Nothing learned, or
// nothing used, asks for none.
func (l Learned) SlowFor(list []Reading, now time.Time) PlanSlow {
	limit := l.limit()
	if limit <= 0 {
		return PlanSlow{}
	}
	from := now.Add(-WindowLength(FiveHourWindow))
	if l.ResetAt.After(from) && !l.ResetAt.After(now) {
		from = l.ResetAt
	}
	used, first := WindowUse(list, l.Login, from, now)
	var p PlanSlow
	until := first.Add(WindowLength(FiveHourWindow))
	if used*100 >= limit*SlowPercent {
		p.Big = until
	}
	if used*100 >= limit*FinishPercent {
		p.New = until
	}
	return p
}

// Later is the later of p's and o's holds: with several accounts or windows
// the strictest counts.
func (p PlanSlow) Later(o PlanSlow) PlanSlow {
	if o.Big.After(p.Big) {
		p.Big = o.Big
	}
	if o.New.After(p.New) {
		p.New = o.New
	}
	return p
}
