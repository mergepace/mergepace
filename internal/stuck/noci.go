package stuck

import (
	"fmt"
	"time"
)

// NoCI: an open pull request's head commit has had no CI check start for
// NoCIAfter, so nothing will ever test it (#170). It happens when the
// workflow that covers its files reached the default branch after the branch
// was pushed. It only reports: nothing is held.
const NoCI = "no_ci"

// NoCIAfter is how long a head must have had no CI check before it shows.
const NoCIAfter = 30 * time.Minute

// noCIFix is the one next action: update the branch, or cover its files.
const noCIFix = "Update the branch from the default branch: CI starts on the new commit. If it still doesn't, add a workflow that covers the files this pull request changes. Steps: /docs/ci-not-starting on your Mergepace server."

// noCIItems makes one item for each open pull request whose head has had no
// tests run (Tests is none) for NoCIAfter. A draft, a pull request with a
// merge conflict (the code host runs no CI on it), one the merge rules
// already allow or need no tests for, and one whose runs are
// already listed as not starting are left out: another item says it.
func noCIItems(f Facts) []Item {
	var out []Item
	for _, p := range f.PRs {
		if p.Draft || p.MergeAllowed || p.NeedsNoTests || p.Tests != TestsNone || !p.Conflict.IsZero() || !p.CIQueued.IsZero() {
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
		out = append(out, Item{Kind: NoCI, Ref: ref, Since: since, Fix: noCIFix,
			Why: fmt.Sprintf("%s has had no CI on its latest commit for %s.", ref, Duration(f.Now.Sub(since)))})
	}
	return out
}
