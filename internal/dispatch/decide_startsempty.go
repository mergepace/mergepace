package dispatch

import "fmt"

// fixPaceReached reports whether s, a fix start, must wait because the
// claim its agent would ask for is refused with pace_reached right now
// (RepoFacts.FixPaceReached, the answer claim_task gives): the run would
// find nothing and cost a paid start (#6493). It says so in Held, so the
// start is made again once the agents working drop under the target.
// Starts for a broken main, merges and reviews take no such claim.
func (d *decider) fixPaceReached(s StartRequest) bool {
	if !d.f.FixPaceReached || !fixRule(s.Rule) {
		return false
	}
	d.holdReason(HeldWaiting, s.PR, s.Task, fmt.Sprintf("Enough agents are working (target %d): the fix for #%d starts when one finishes, as an agent started now would be told to wait.", d.f.PaceTarget, s.PR))
	return true
}

// placesTaken reports whether a builder start by rule (for pr and task, 0
// and "" for new work) must wait because the builders on their way will take
// every place claim_task and next_task still have (RepoFacts.ClaimRoom):
// one more would be told to wait, and cost a paid start. On their way are
// those started that hold no claim yet and weren't refused one, whether or
// not they called in, this run's starts too. It says so in Held.
func (d *decider) placesTaken(rule Rule, pr int, task string) bool {
	if d.f.ClaimRoom <= 0 {
		return false
	}
	coming := 0
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && d.running(s) && !d.claiming(s) && !s.ClaimGranted && !s.ClaimRefused() {
			coming++
		}
	}
	for _, s := range d.out.Starts {
		if s.Role == RoleBuilder {
			coming++
		}
	}
	if coming < d.f.ClaimRoom {
		return false
	}
	why := "Agents already started take the last free places: the next builder starts once there is room for it."
	if fixRule(rule) {
		why = fmt.Sprintf("Agents already started take the last free places: the fix for #%d starts once there is room for it.", pr)
	}
	d.holdReason(HeldWaiting, pr, task, why)
	return true
}
