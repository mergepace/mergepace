package orglimits

import (
	"context"
	"fmt"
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

// Uncapped says whether something other than the server file, a plan
// provider (#91), uncaps org from the monthly merge cap. nil is none
// registered: only the server file decides. An error counts as not
// uncapped (fail closed).
type Uncapped func(ctx context.Context, org string) (bool, error)

// MonthMerges reads how many agent pull requests org (any case) merged in
// the month that starts at month, as saved.
type MonthMerges func(ctx context.Context, org string, month time.Time) (int, error)

// MonthHold is new work held for the monthly merge cap: the sentence, and
// when the hold ends by itself (the month's end; zero when the count
// couldn't be read).
type MonthHold struct {
	Why   string
	Until time.Time
}

// MonthHeld says whether repo's organization is held at now by its monthly
// merge cap under l: it has a cap, isn't uncapped (uncapped may be nil),
// and merged that many agent pull requests or more this month (count). A
// count that can't be read holds it (fail closed), and says so. With no
// cap, nothing is read.
func (l Limits) MonthHeld(ctx context.Context, repo string, now time.Time, count MonthMerges, uncapped Uncapped) (MonthHold, bool) {
	org := OrgOf(repo)
	limit := l.MergesPerMonth(org)
	if org == "" || limit <= 0 {
		return MonthHold{}, false
	}
	if uncapped != nil {
		if free, err := uncapped(ctx, org); err == nil && free {
			return MonthHold{}, false
		}
	}
	if count == nil {
		return MonthHold{Why: unreadWhy(org)}, true
	}
	n, err := count(ctx, org, MonthOf(now))
	if err != nil {
		return MonthHold{Why: unreadWhy(org)}, true
	}
	if n < limit {
		return MonthHold{}, false
	}
	end := MonthEnd(now)
	return MonthHold{Why: MonthFullText(org, limit, end), Until: end}, true
}

// MonthFullText is the hold's sentence for org at its cap of limit merged
// agent pull requests a month, which ends at end. It names the cap, not
// the count, so it stays the same while open work still merges.
func MonthFullText(org string, limit int, end time.Time) string {
	what := "agent pull requests"
	if limit == 1 {
		what = "agent pull request"
	}
	return fmt.Sprintf("%s merged the %s %s this server allows each organization a month: new work waits until %s (reviews, fixes and merges go on), or ask whoever runs this server for more.",
		org, Thousands(limit), what, end.UTC().Format("2 Jan 15:04 UTC"))
}

// unreadWhy is the hold's sentence when org's merges this month can't be
// read.
func unreadWhy(org string) string {
	return fmt.Sprintf("Mergepace couldn't read how many agent pull requests %s merged this month, so no new work starts; it tries again at the next run.", org)
}
