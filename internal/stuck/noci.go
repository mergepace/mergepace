package stuck

import (
	"fmt"
	"time"

	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/wording"
)

// NoCI: an open pull request's head commit has had no CI check start for
// NoCIAfter, so nothing will ever test it (#170). It happens when the
// workflow that covers its files reached the default branch after the branch
// was pushed. A head whose CI waits only for required checks that never
// reported on it (PR.MissingChecks, #1358) is one too: the commit message
// may have had words that skip CI. It only reports: nothing is held.
const NoCI = "no_ci"

// NoCIAfter is how long a head must have had no CI check before it shows.
const NoCIAfter = 30 * time.Minute

// noCIFix is the one next action: update the branch, or cover its files.
const noCIFix = "Update the branch from the default branch: CI starts on the new commit. If it still doesn't, add a workflow that covers the files this pull request changes. Steps: /docs/ci-not-starting on your Mergepace server."

// missingChecksFix is the next action for required checks that never
// started: update the branch, and drop the words that skip CI.
const missingChecksFix = "Update the branch from the default branch: the checks start on the new commit. If the commit message has words that skip CI, such as [skip ci], push a new commit without them. Steps: /docs/ci-not-starting on your Mergepace server."

// maxMissingNamed is the most check names one item lists.
const maxMissingNamed = 5

// noCIItems makes one item for each open pull request whose head has had no
// tests run (Tests is none), or whose tests wait only for required checks
// that never reported (MissingChecks), for NoCIAfter. A draft, a pull
// request with a merge conflict (the code host runs no CI on it), one the
// merge rules already allow or need no tests for, and one whose runs are
// already listed as not starting are left out: another item says it.
func noCIItems(f Facts) []Item {
	var out []Item
	for _, p := range f.PRs {
		missing := p.Tests == TestsRunning && len(p.MissingChecks) > 0 && p.OtherApp == ""
		if p.Draft || p.MergeAllowed || p.NeedsNoTests || (p.Tests != TestsNone && !missing) || !p.Conflict.IsZero() || !p.CIQueued.IsZero() {
			continue
		}
		since := latest(p.TestsSince, p.HeadPushed)
		if since.IsZero() || f.Now.Sub(since) < NoCIAfter {
			continue
		}
		if len(out) == MaxItems {
			break
		}
		ref := fmt.Sprintf("PR #%d", p.Number)
		it := Item{Kind: NoCI, Ref: ref, Since: since, Fix: noCIFix,
			Why: fmt.Sprintf("%s has had no CI on its latest commit for %s.", ref, Duration(f.Now.Sub(since)))}
		if missing {
			it.Fix = missingChecksFix
			it.Why = fmt.Sprintf("%s has waited %s for required checks that never started on its latest commit: %s.",
				ref, Duration(f.Now.Sub(since)), checkNames(p.MissingChecks))
		}
		out = append(out, it)
	}
	return out
}

// checkNames lists names, which come from the code host, quoted as outside
// text: at most maxMissingNamed, then how many more.
func checkNames(names []string) string {
	var q []string
	for i, n := range names {
		if i == maxMissingNamed {
			q = append(q, fmt.Sprintf("%d more", len(names)-i))
			break
		}
		q = append(q, message.Quote(n, 40))
	}
	return wording.AndList(q)
}
