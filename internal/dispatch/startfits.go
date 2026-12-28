package dispatch

import "fmt"

// A new-work start is made only when saved facts show a free task its agent
// could claim (#131): every start costs a paid run and one of the day's
// starts. The facts come from the router's saved queue and status (no new
// code host reads). What is already checked there: After: waits, files in
// use and held starts leave a task out of FreeTasks. This file adds what
// still sent runs away empty: the pace refusal and the launcher's tier.

// newWorkPaceReached reports whether a new-work start must wait because
// the claim its agent would ask for is refused with pace_reached right now
// (RepoFacts.FixPaceReached is claim_task's own answer for the agents
// working: the same refusal for any task). It says so in Held, so the start
// is made once an agent finishes. The pace facts unknown (PaceTarget 0)
// are handled by the pace rule itself, as before.
func (d *decider) newWorkPaceReached() bool {
	if !d.f.FixPaceReached {
		return false
	}
	d.holdReason(HeldWaiting, 0, "", fmt.Sprintf("Enough agents are working (target %d): no new builder is started, as it would be told to wait for one to finish.", d.f.PaceTarget))
	return true
}

// newWorkTier is the tier a new-work start asks for: the first free task's
// tier (FreeTaskTier) when a connection of that tier or stronger can start
// it; otherwise the first tier with a free task, not held for another
// start, that one can (a strong task first in the queue must not keep a
// standard connection from starting for the standard task behind it, and
// neither must one that waits for a plan window, bigHeld). When
// none fits, or the per-tier counts aren't known, it is the first task's
// tier, so start says why no connection fits (HoldNoLauncher).
func (d *decider) newWorkTier() Tier {
	f := d.f
	first := ParseTier(string(f.FreeTaskTier))
	if len(f.FreeTiers) == 0 {
		return first
	}
	counts := f.LauncherTiers[RoleBuilder]
	if f.LauncherTiers == nil {
		counts = map[Tier]int{TierStandard: f.Launchers[RoleBuilder]}
	}
	fits := func(t Tier) bool {
		if f.FreeTiers[t]-f.StartHeld[t] <= 0 || t == TierStrong && d.bigHeld() {
			return false
		}
		_, ok := launcherTier(counts, t)
		return ok
	}
	if fits(first) {
		return first
	}
	for _, t := range []Tier{TierStandard, TierLight, TierStrong} {
		if fits(t) {
			return t
		}
	}
	return first
}
