package orglimits

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
)

// The monthly merge cap (#90): on a shared server, whoever runs it may cap
// how many agent pull requests each organization merges in a calendar
// month (UTC), org_limits.merges_per_month in the server file. At the cap
// the organization's new work waits until the month ends; work that
// finishes what is open (reviews, fixes, merges) goes on. Unset, nothing
// is read and nothing changes.

// MergesPerMonth is org's cap on merged agent pull requests a calendar
// month (UTC): its own value under org_limits.orgs, else the server's;
// 0 is no cap (unset, or the server file uncaps org with `unlimited`).
func (l Limits) MergesPerMonth(org string) int {
	key := strings.ToLower(org)
	if l.mergesFree[key] {
		return 0
	}
	if v, ok := l.orgs[key][MergesPerMonth]; ok {
		return v
	}
	return l.all[MergesPerMonth]
}

// Unlimited says whether the server file uncaps org (`unlimited`): no cap
// and no limit on anything a plan includes.
func (l Limits) Unlimited(org string) bool { return l.mergesFree[strings.ToLower(org)] }

// CapOf is org's cap on merged agent pull requests a month when it is on
// plan (has false: no saved plan): the server file's `unlimited` always
// wins (0); else a saved plan's cap (0 is none); else MergesPerMonth.
func (l Limits) CapOf(org string, plan plans.Plan, has bool) int {
	if l.mergesFree[strings.ToLower(org)] {
		return 0
	}
	if has {
		return max(plan.MergesPerMonth, 0)
	}
	return l.MergesPerMonth(org)
}

// MonthOf is the start of t's calendar month, UTC: the month a merge at t
// counts in.
func MonthOf(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// MonthEnd is when t's calendar month (UTC) ends: the start of the next.
func MonthEnd(t time.Time) time.Time {
	return MonthOf(t).AddDate(0, 1, 0)
}

// GraceDays is how long an organization keeps its full pace after it
// reaches its monthly cap: then it runs at the Low pace until the month
// ends or its plan changes. Merges never stop.
const GraceDays = 7

// PlanSource reads org's saved plan (false: none saved). nil is no plan
// provider: only the server file decides.
type PlanSource func(ctx context.Context, org string) (plans.Plan, bool, error)

// GraceStart is when org's grace in the month that starts at month began,
// starting (and saving) it at now when none is saved: one grace a month.
type GraceStart func(ctx context.Context, org string, month, now time.Time) (time.Time, error)

// MonthMerges reads how many agent pull requests org (any case) merged in
// the month that starts at month, as saved.
type MonthMerges func(ctx context.Context, org string, month time.Time) (int, error)

// CapState is where an organization stands against its monthly cap.
type CapState struct {
	Org       string
	Used, Cap int
	// Near is 80% of the cap or more.
	Near bool
	// GraceUntil is when the full pace ends, once the cap is reached
	// (zero under it).
	GraceUntil time.Time
	// MonthEnd is when the count starts again.
	MonthEnd time.Time
	// Slowed is the Low pace: after the grace, or when the count can't be
	// read (fail closed, never a stop).
	Slowed bool
	// Unread is true when the count or the grace couldn't be read.
	Unread bool
}

// Capped says whether s has a cap at all.
func (s CapState) Capped() bool { return s.Cap > 0 }

// StateOf is org's standing at now: its cap from the server file and its
// saved plan (plan may be nil; a plan that can't be read leaves the server
// file's cap, fail closed), its merges this month (count) and its grace
// (grace starts one the first time the cap is reached). With no cap,
// nothing is read and the zero CapState is returned.
func (l Limits) StateOf(ctx context.Context, org string, now time.Time, count MonthMerges, grace GraceStart, plan PlanSource) CapState {
	if org == "" || l.mergesFree[strings.ToLower(org)] {
		return CapState{}
	}
	var p plans.Plan
	has, planErr := false, error(nil)
	if plan != nil {
		p, has, planErr = plan(ctx, org)
	}
	limit := l.CapOf(org, p, has && planErr == nil)
	if planErr != nil {
		// Unread like a count that can't be read: the Low pace, no grace
		// started (it would use up the month's grace of a plan with no cap).
		return CapState{Org: org, Cap: max(limit, 1), MonthEnd: MonthEnd(now), Unread: true, Slowed: true}
	}
	if limit <= 0 {
		return CapState{}
	}
	month := MonthOf(now)
	s := CapState{Org: org, Cap: limit, MonthEnd: MonthEnd(now)}
	if count == nil {
		s.Unread, s.Slowed = true, true
		return s
	}
	n, err := count(ctx, org, month)
	if err != nil {
		s.Unread, s.Slowed = true, true
		return s
	}
	s.Used, s.Near = n, AtLeast80(n, limit)
	if n < limit {
		return s
	}
	if grace == nil {
		s.Unread, s.Slowed = true, true
		return s
	}
	start, err := grace(ctx, org, month, now)
	if err != nil {
		s.Unread, s.Slowed = true, true
		return s
	}
	s.GraceUntil = start.AddDate(0, 0, GraceDays)
	s.Slowed = !now.Before(s.GraceUntil)
	return s
}
