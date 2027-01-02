package route

import (
	"strings"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
)

// fixNowScan is how many of a repository's newest events fixNow reads.
const fixNowScan = 500

// fixNow says whether a fix for a task whose claim was just given back
// (m, inside releaseGrace) may start without waiting for the grace to end.
// The grace exists because the git host may not list the task's new pull
// request yet; that doubt is gone when Mergepace already knows an open pull
// request of the task (prs: its numbers, from the snapshot) and has seen,
// after the claim was given back, its tests fail (ci_failed) or a review
// ask for changes (review changes_asked). Nothing else skips the grace, and
// anything that can't be read (no events, no pull request, no time) waits.
// HandedIn (the dispatcher) and handedIn (claim_task) both decide by this
// one function, so a start is never made for a claim that is then refused.
func fixNow(m lease.Released, prs map[int]bool, evs []events.Event) bool {
	if m.At.IsZero() || len(prs) == 0 {
		return false
	}
	for _, e := range evs {
		if !prs[e.PR] || !e.At.After(m.At) {
			continue
		}
		switch e.Kind {
		case events.CIFailed:
			return true
		case events.Review:
			if strings.HasPrefix(e.Detail, "changes_asked") {
				return true
			}
		}
	}
	return false
}

// fixNowFor is fixNow for task in repo, from the snapshot and the kept
// events (no read of the git host). A nil snapshot or log waits.
func (r *Router) fixNowFor(repo, task string, m lease.Released, snap *snapshot) bool {
	if r.Events == nil || snap == nil || task == "" || task == FixMainRef {
		return false
	}
	prs := map[int]bool{}
	for _, f := range snap.inFlight {
		if f.PR == 0 || f.fork || f.Branch == "" || f.Branch == snap.branch {
			continue
		}
		if f.Branch == task || closesTask(f.closes, task) || closesTask(f.partOf, task) {
			prs[f.PR] = true
		}
	}
	if len(prs) == 0 {
		return false
	}
	evs := append(r.Events.Recent(repo, fixNowScan), r.Events.KeptLonger(repo)...)
	return fixNow(m, prs, evs)
}
