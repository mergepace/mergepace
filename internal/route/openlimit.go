package route

import (
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/pace"
)

// openCheck says whether new work may start while agent pull requests are
// open: not at or over pace.OpenLimitOf (a limit apart from the number of
// agents, so "Fewest agents at once" can't push it past). Only new work
// asks: fixes, reviews and merges go on. ok is false with the answer to
// give.
func openCheck(snap *snapshot, lim pace.Limits, aside map[int]bool) (Result, bool) {
	o := pace.OpenLimitOf(snap.signals, lim).WithWaiting(asideAgentPulls(snap, aside))
	if !o.Reached() {
		return Result{}, true
	}
	return Result{Status: Wait, Why: PaceReached, Cause: CauseOpenLimit, Reason: o.Hold()}, false
}

// asideAgentPulls lists the open agent pull requests in aside: set aside
// for a person, so they don't count toward the limit.
func asideAgentPulls(snap *snapshot, aside map[int]bool) []int {
	var out []int
	for _, f := range snap.inFlight {
		if f.agent && f.PR != 0 && aside[f.PR] {
			out = append(out, f.PR)
		}
	}
	return out
}

// OpenPulls is the open pull request limit with the pull requests open
// now (the zero value, no limit, while the pace limits couldn't be read).
func (s Status) OpenPulls() pace.OpenLimit {
	return pace.OpenLimit{Limit: s.OpenLimit, PerHour: s.OpenLimitPerHour, Open: s.AgentPulls, Waiting: s.SetAsidePulls}
}

// heldForPersonCodes are the dispatcher's holds on an open pull request that
// no agent will touch until a person acts: the fix tries are used up, the
// builder never called in, the changes weren't made (#6578), or the asked
// changes are in files only a person may push (HeldPersonPushes, #5), or the
// pull request isn't one of Mergepace's own, so only a person can move it
// (HeldNotOwned, #239).
// Anything else, a pull request an agent is still fixing included, keeps
// counting.
var heldForPersonCodes = map[dispatch.HoldCode]bool{
	dispatch.HeldSilentFixer:     true,
	dispatch.HeldChangesNotFixed: true,
	dispatch.HeldPersonPushes:    true,
	dispatch.HeldForPerson:       true,
	dispatch.HeldNotOwned:        true,
}

// openWaiting is aside with the open pull requests the dispatcher holds for
// a person added (HeldReasons), so they take no slot of the open limit. They
// stay open and on Stuck; only the count changes. aside is left as it is. A
// hold that can't be read adds none (fail closed: the pull request counts).
func (r *Router) openWaiting(repo string, snap *snapshot, aside map[int]bool) map[int]bool {
	if r.HeldReasons == nil || snap == nil {
		return aside
	}
	var held map[int]bool
	for _, h := range r.HeldReasons(repo) {
		if h.PR != 0 && heldForPersonCodes[h.Code] {
			if held == nil {
				held = map[int]bool{}
			}
			held[h.PR] = true
		}
	}
	if held == nil {
		return aside
	}
	out := make(map[int]bool, len(aside)+len(held))
	for pr := range aside {
		out[pr] = aside[pr]
	}
	for pr := range held {
		out[pr] = true
	}
	return out
}
