package dispatch

import (
	"strings"
	"testing"
)

func fitsFacts() Facts {
	f := base()
	f.FreeTask = true
	f.FreeTasks = 1
	f.FreeTaskTier = TierStandard
	f.FreeTiers = map[Tier]int{TierStandard: 1}
	return f
}

// A task fits: the start goes ahead (#131).
func TestNewWorkStartsWhenATaskFits(t *testing.T) {
	t.Parallel()
	got := Decide(fitsFacts())
	if len(got.Starts) != 1 || got.Starts[0].Rule != RuleNewWork {
		t.Fatalf("starts %+v, want one new-work start", got.Starts)
	}
}

// The claim would be refused with pace_reached: no start, and Held says why.
func TestNewWorkWaitsWhenPaceReached(t *testing.T) {
	t.Parallel()
	f := fitsFacts()
	f.FixPaceReached = true
	got := Decide(f)
	if len(got.Starts) != 0 {
		t.Fatalf("starts %+v, want none", got.Starts)
	}
	if !strings.Contains(holdText(got.Held), "Enough agents are working") {
		t.Errorf("held = %+v, want the pace line", got.Held)
	}
}

// Only a standard connection works: a strong task first in the queue doesn't
// stop the start for the standard task behind it.
func TestNewWorkPicksTheTierAConnectionServes(t *testing.T) {
	t.Parallel()
	f := fitsFacts()
	f.FreeTasks = 2
	f.FreeTaskTier = TierStrong
	f.FreeTiers = map[Tier]int{TierStrong: 1, TierStandard: 1}
	f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierStandard: 1}}
	got := Decide(f)
	if len(got.Starts) != 1 || got.Starts[0].Tier != TierStandard {
		t.Fatalf("starts %+v, want one standard start", got.Starts)
	}
}

// Only strong tasks are free and only a standard connection works: no start,
// and Held says a stronger connection is needed.
func TestNewWorkWaitsWhenNoConnectionServesTheTier(t *testing.T) {
	t.Parallel()
	f := fitsFacts()
	f.FreeTaskTier = TierStrong
	f.FreeTiers = map[Tier]int{TierStrong: 1}
	f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierStandard: 1}}
	got := Decide(f)
	if len(got.Starts) != 0 {
		t.Fatalf("starts %+v, want none", got.Starts)
	}
	if !strings.Contains(holdText(got.Held), "strong") {
		t.Errorf("held = %+v, want the tier line", got.Held)
	}
}

// A strong task already held for another start doesn't count as a fit.
func TestNewWorkIgnoresTasksHeldForAStart(t *testing.T) {
	t.Parallel()
	f := fitsFacts()
	f.FreeTaskTier = TierStrong
	f.FreeTiers = map[Tier]int{TierStrong: 1, TierStandard: 1}
	f.StartHeld = map[Tier]int{TierStrong: 1}
	f.LauncherTiers = map[Role]map[Tier]int{RoleBuilder: {TierStandard: 1, TierStrong: 1}}
	if got := newWorkTierFor(f); got != TierStandard {
		t.Errorf("tier = %s, want standard", got)
	}
}

func newWorkTierFor(f Facts) Tier {
	d := &decider{f: f}
	return d.newWorkTier()
}
