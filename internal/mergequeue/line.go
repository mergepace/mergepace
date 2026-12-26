package mergequeue

import (
	"cmp"
	"fmt"
	"time"
)

// The merge line (docs/design/launch, "Merge planner": one order for
// everything): trains, one-by-one updates with the base branch, the check
// after a stop and reviewer starts rank pull requests with Before, so every
// place says the same pull request goes first.

// DefaultMergeWait is the merge wait of a repository that sets no
// target_merge_hours.
const DefaultMergeWait = time.Hour

// Place is what decides a pull request's place in the merge line. The
// caller fills it from saved facts: no read of the code host.
type Place struct {
	Number int
	// FixMain: it is the fix for a red main.
	FixMain bool
	// Security: its claimed task carries the security label.
	Security bool
	// Waiting is how many tasks it unblocks, whole After: chains counted,
	// each task once.
	Waiting int
	// Since is when it was first ready; zero is unknown, which counts as
	// waiting longest.
	Since time.Time
}

// Before orders a and b at now, with wait the repository's merge wait: <0
// when a goes first, >0 when b does, 0 only for the same number. First to
// last: the fix for a red main; security fixes; those past the merge wait,
// longest first; the one that unblocks the most tasks; the one waiting
// longest; the lowest number. Security changes the place in line, never
// the checks.
func Before(a, b Place, now time.Time, wait time.Duration) int {
	if a.FixMain != b.FixMain {
		return first(a.FixMain)
	}
	if a.Security != b.Security {
		return first(a.Security)
	}
	pa, pb := a.past(now, wait), b.past(now, wait)
	if pa != pb {
		return first(pa)
	}
	if pa {
		if c := longer(a.Since, b.Since); c != 0 {
			return c
		}
	}
	if a.Waiting != b.Waiting {
		return cmp.Compare(b.Waiting, a.Waiting)
	}
	if c := longer(a.Since, b.Since); c != 0 {
		return c
	}
	return cmp.Compare(a.Number, b.Number)
}

// first is -1 when yes (it goes first), else 1.
func first(yes bool) int {
	if yes {
		return -1
	}
	return 1
}

// longer orders by waiting time: the earlier since first, an unknown (zero)
// one before any known.
func longer(a, b time.Time) int {
	switch {
	case a.IsZero() && b.IsZero():
		return 0
	case a.IsZero():
		return -1
	case b.IsZero():
		return 1
	}
	return a.Compare(b)
}

// past says whether p has waited longer than wait at now; an unknown Since
// counts as longest, so past. A wait of 0 or less has no limit.
func (p Place) past(now time.Time, wait time.Duration) bool {
	return wait > 0 && (p.Since.IsZero() || now.Sub(p.Since) > wait)
}

// Why is p's reason for its place, in a few words: "fixes the failing main
// branch", "security fix", "waited 72 min, past the 60 min limit", "5 tasks
// wait for it" or "waiting 18 min".
func (p Place) Why(now time.Time, wait time.Duration) string {
	switch {
	case p.FixMain:
		return "fixes the failing main branch"
	case p.Security:
		return "security fix"
	case p.past(now, wait) && p.Since.IsZero():
		return fmt.Sprintf("waited more than %d min", minutes(wait))
	case p.past(now, wait):
		return fmt.Sprintf("waited %d min, past the %d min limit", minutes(now.Sub(p.Since)), minutes(wait))
	case p.Waiting == 1:
		return "1 task waits for it"
	case p.Waiting > 1:
		return fmt.Sprintf("%d tasks wait for it", p.Waiting)
	case p.Since.IsZero():
		return "waiting"
	}
	return fmt.Sprintf("waiting %d min", minutes(now.Sub(p.Since)))
}

// minutes is d in whole minutes, never below 0.
func minutes(d time.Duration) int { return max(0, int(d/time.Minute)) }
