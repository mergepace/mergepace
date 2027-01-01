package dispatch

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/settings"
)

// The monthly merge cap on a shared server (#90, with plans #91): an
// organization that merged as many agent pull requests this month as its
// cap allows keeps its full pace for orglimits.GraceDays, then runs at the
// Low pace (settings.UsageSmall: its agents and reviewers at once, or the
// repository's own values when smaller, and its starts a day for new work)
// until the month ends or its plan changes. Merges never stop: reviewers,
// mergers and builders that fix open pull requests still start, only
// fewer at once, and they never use up the starts new work may have.

// OrgCapFunc is where repo's organization stands against its monthly cap
// at now. It reads only what is saved, never the code host, and nothing
// at all when no cap applies.
type OrgCapFunc func(ctx context.Context, repo string, now time.Time) orglimits.CapState

// OrgCapOf is the OrgCapFunc of the caps limits gives (read at each ask,
// so the server's current ones count), the saved counts, the saved graces
// and the plan provider's saved plans (nil: none registered).
func OrgCapOf(limits func() orglimits.Limits, count orglimits.MonthMerges, grace orglimits.GraceStart, plan orglimits.PlanSource) OrgCapFunc {
	return func(ctx context.Context, repo string, now time.Time) orglimits.CapState {
		return limits().StateOf(ctx, orglimits.OrgOf(repo), now, count, grace, plan)
	}
}

// slowedSize is the Low pace's values.
func slowedSize() settings.UsagePreset {
	for _, p := range settings.UsagePresets {
		if p.Key == settings.UsageSmall {
			return p
		}
	}
	return settings.UsagePreset{MaxAgents: 2, DailyStarts: 10, Reviewers: 1}
}

// lowOf is the smaller of own and low, where own 0 (unset: the default)
// counts as larger.
func lowOf(own, low int) int {
	if own <= 0 || own > low {
		return low
	}
	return own
}

// slowFacts sets f to the Low pace, keeping any of its own values that
// are smaller. The repository's own starts a day stay as they are: Low's
// number limits only new work (newWorkUsedUp), so reviews and fixes go on.
func slowFacts(f *RepoFacts) {
	low := slowedSize()
	f.MaxAgents = lowOf(f.MaxAgents, low.MaxAgents)
	f.PaceTarget = lowOf(f.PaceTarget, low.MaxAgents)
	if f.MinAgents > f.MaxAgents {
		f.MinAgents = f.MaxAgents
	}
	f.ReviewParallel = lowOf(f.ReviewParallel, low.Reviewers)
}

// orgCapHeld holds the builder for new work when the organization's count
// can't be read, or when it runs at the Low pace and Low's agents are
// already working, and reports whether it did.
func (d *decider) orgCapHeld() bool {
	c := d.f.OrgCap
	low := slowedSize().MaxAgents
	// A count that can't be read holds all new work (fail closed); past
	// the grace, new work waits once Low's agents are working.
	if !c.Unread && (!c.Slowed || d.buildersWorking() < low) {
		return false
	}
	resets := c.MonthEnd
	if c.Unread {
		resets = time.Time{} // ends once the count can be read, not at a time
	}
	d.holdCode(HoldOrgMergeCap, Hold{Why: slowedWhy(c, low), Role: RoleBuilder, Resets: resets})
	return true
}

// finishes reports whether a start of rule brings open work to its merge (a
// review, a fix, a merge, a broken main or a recovery) rather than starting
// something new.
func finishes(rule Rule) bool {
	switch rule {
	case RuleReview, RuleReviewKind, RuleAlreadyDone, RuleMerge, RuleFixMain, RuleRecovery:
		return true
	}
	return fixRule(rule)
}

// newWork says whether a start by rule counts toward the Low pace's starts a
// day: it doesn't finish work, and it isn't a person's test of a connection.
func newWork(rule Rule) bool { return rule != RuleTest && !finishes(rule) }

// newWorkUsedUp reports whether s must wait because its organization runs
// at the Low pace and as many agents as Low allows in a day were started
// for other than finishing work in the last BudgetWindow, this run's starts
// included. It says so once a run.
func (d *decider) newWorkUsedUp(s StartRequest) bool {
	c, most := d.f.OrgCap, slowedSize().DailyStarts
	if !c.Slowed || finishes(s.Rule) {
		return false
	}
	used := 0
	for _, st := range d.f.Starts {
		if newWork(st.Rule) && d.f.Now.Sub(st.At) < BudgetWindow {
			used++
		}
	}
	for _, st := range d.out.Starts {
		if newWork(st.Rule) {
			used++
		}
	}
	if used < most {
		return false
	}
	if !slices.ContainsFunc(d.out.Held, func(h Hold) bool { return h.Code == HoldOrgMergeCap }) {
		d.holdCode(HoldOrgMergeCap, d.about(s, Hold{Why: slowedStart(c) + fmt.Sprintf("new work waits, because %d agents were started for it in the last 24 hours.", most), Resets: c.MonthEnd}))
	}
	return true
}

// slowedStart is how both holds of a slowed organization begin.
func slowedStart(c orglimits.CapState) string {
	return fmt.Sprintf("Slower until %s: %s's merged agent pull requests this month are over its %s. Merges, reviews and fixes go on; ",
		c.MonthEnd.UTC().Format("2 Jan"), c.Org, orglimits.Thousands(c.Cap))
}

// slowedWhy is the hold's sentence. It names the cap, not the count, so it
// stays the same while open work still merges.
func slowedWhy(c orglimits.CapState, low int) string {
	if c.Unread {
		return fmt.Sprintf("No new work for now: Mergepace couldn't read %s's plan or how many agent pull requests it merged this month. Merges, reviews and fixes go on; new work starts again once it can.", c.Org)
	}
	return slowedStart(c) + fmt.Sprintf("new work starts %d at a time.", low)
}

// orgCap is r.OrgCap's answer for repo at now. A grace that ends, and the
// month's end while slowed, wake repo's run (events first: one wake each).
func (r *Runner) orgCap(ctx context.Context, repo string, now time.Time) orglimits.CapState {
	if r.OrgCap == nil {
		return orglimits.CapState{}
	}
	s := r.OrgCap(ctx, repo, now)
	if !s.GraceUntil.IsZero() && now.Before(s.GraceUntil) {
		r.wakeAt(repo, s.GraceUntil, now)
	}
	if s.Slowed && !s.MonthEnd.IsZero() {
		r.wakeAt(repo, s.MonthEnd, now)
	}
	return s
}
