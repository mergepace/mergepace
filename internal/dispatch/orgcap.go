package dispatch

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/orglimits"
)

// The monthly merge cap on a shared server (#90): an organization that
// merged as many agent pull requests this month as the server file allows
// it gets no builder for new work until the month ends. Reviewers,
// mergers and builders that fix open pull requests (requested changes,
// failing CI, conflicts) and the fixer of main still start: they finish
// what is open.

// OrgCapFunc says whether repo's organization is at its monthly merge cap
// at now: the hold's sentence, and when the month ends (zero when the
// count couldn't be read). It reads only what is saved, never the code
// host, and nothing at all when no cap applies.
type OrgCapFunc func(ctx context.Context, repo string, now time.Time) (orglimits.MonthHold, bool)

// OrgCapOf is the OrgCapFunc of the caps limits gives (read at each ask,
// so the server's current ones count), the saved counts count reads and
// the plan provider's uncapped organizations (nil: none registered, so
// only the server file uncaps).
func OrgCapOf(limits func() orglimits.Limits, count orglimits.MonthMerges, uncapped orglimits.Uncapped) OrgCapFunc {
	return func(ctx context.Context, repo string, now time.Time) (orglimits.MonthHold, bool) {
		return limits().MonthHeld(ctx, repo, now, count, uncapped)
	}
}

// orgCapHeld holds the builder for new work when the facts say the
// organization is at its monthly merge cap, and reports whether it did.
func (d *decider) orgCapHeld() bool {
	c := d.f.OrgCap
	if c.Why == "" {
		return false
	}
	d.holdCode(HoldOrgMergeCap, Hold{Why: c.Why, Role: RoleBuilder, Resets: c.Until})
	return true
}

// orgCapWhy is the hold's sentence when the cap holds with none given.
const orgCapWhy = "No new work starts: the organization's monthly merge cap couldn't be checked. Mergepace tries again at the next run."

// orgCap is r.OrgCap's answer for repo at now, asked only when a task is
// free (facts.FreeTask): only new work waits for the cap. A hold that ends
// by itself wakes repo's run when the month ends.
func (r *Runner) orgCap(ctx context.Context, repo string, facts RepoFacts, now time.Time) orglimits.MonthHold {
	if r.OrgCap == nil || !facts.FreeTask {
		return orglimits.MonthHold{}
	}
	h, held := r.OrgCap(ctx, repo, now)
	if !held {
		return orglimits.MonthHold{}
	}
	if h.Why == "" {
		h.Why = orgCapWhy // held all the same (fail closed)
	}
	r.wakeAt(repo, h.Until, now)
	return h
}
