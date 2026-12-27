package dispatch

import (
	"fmt"
	"strconv"

	"github.com/mergepace/mergepace/internal/config"
)

// NoTriageWhy is the hold while triage is on and no launcher or worker key
// starts the triage role alone: its one next action.
const NoTriageWhy = "No agent can triage outside issues: add a connection with only the triage role on Agents › Connections."

// triage is rule 7d (after the security reviewer, before builders for new
// work): one triage agent for the oldest issue someone without write
// access opened that has no triage start yet. At most one runs at a time
// per repository and at most TriageDaily start a day, counted from the
// saved starts, inside the start budget. Only launchers that start the
// triage role alone count (the pool's), so with none it holds with the one
// next action. Like the other new-work rules it never runs while the
// repository is paused or in Watch only (Decide returns before this then)
// or main is broken. It reads only saved facts.
func (d *decider) triage() {
	f := d.f
	if config.CleanTriage(f.TriageLevel) != config.TriageOn {
		return
	}
	if f.Launchers[RoleTriage] <= 0 && len(f.Down[RoleTriage]) == 0 {
		d.holdCode(HoldNoLauncher, Hold{Why: NoTriageWhy, Role: RoleTriage})
		return
	}
	if f.TriageUnread {
		d.holdReason(HeldFactsUnread, 0, "", "Couldn't read which outside issues wait for triage, so none is started this run; Mergepace reads it again next run.")
		return
	}
	daily := f.TriageDaily
	if daily < config.MinTriageDaily || daily > config.MaxTriageDaily {
		daily = config.DefaultTriageDaily
	}
	used := 0
	triaged := map[string]bool{}
	for _, s := range f.Starts {
		if s.Role != RoleTriage || s.Rule != RuleTriage {
			continue
		}
		triaged[s.Task] = true
		if f.Now.Sub(s.At) < BudgetWindow {
			used++
		}
		if d.pending(s) || (calledIn(s) && d.running(s)) {
			d.holdReason(HeldAgentWorking, 0, "", "A triage agent is already working: the next outside issue waits for it.")
			return
		}
	}
	next := 0
	for _, n := range f.TriageAsked {
		if n > 0 && !triaged["#"+strconv.Itoa(n)] {
			next = n
			break
		}
	}
	if next == 0 {
		return
	}
	task := "#" + strconv.Itoa(next)
	if used >= daily {
		d.holdReason(HeldDailyLimit, 0, task, fmt.Sprintf("The most triage starts a day (%d) were made in the last day: %s waits for the next one.", daily, task))
		return
	}
	d.start(StartRequest{
		Role:   RoleTriage,
		Rule:   RuleTriage,
		Task:   task,
		Tier:   TierLight,
		Reason: fmt.Sprintf("Mergepace started you: someone without write access opened %s in %s.", task, f.Repo),
	})
}
