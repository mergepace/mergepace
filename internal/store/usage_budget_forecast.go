package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/usage"
)

// BudgetStates reads the state of every budget of chain now, fresh from
// the database (never from a cache), for the dispatcher's decision. It
// takes no lock: the reserving transaction checks again under the locks.
func (db *DB) BudgetStates(ctx context.Context, chain ReserveChain) ([]usage.BudgetState, error) {
	repo := strings.TrimSpace(chain.Repo)
	if repo == "" {
		return nil, errors.New("BudgetStates needs the repository the work is in")
	}
	var out []usage.BudgetState
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		lv := make([]BudgetLevel, len(chain.Budgets))
		for i, b := range chain.Budgets {
			lv[i] = normLevel(repo, b.Level)
		}
		checks, err := budgetChecks(ctx, tx, repo, lv, chain.Budgets, chain.Now.UTC())
		if err != nil {
			return err
		}
		for _, c := range checks {
			out = append(out, c.State)
		}
		return nil
	})
	return out, err
}

// BudgetForecast is one budget's state and where it is heading, for pages
// (BudgetForecasts).
type BudgetForecast struct {
	State usage.BudgetState
	// SetAside is the usage set aside for work still going (open
	// reservations, part of State.Counted), and Runs how many runs (or
	// claims of agents that poll) hold it.
	SetAside int64
	Runs     int
	// Forecast is where the budget is heading at the pace of the last
	// hours (usage.Forecast); its RunsOut is zero when it doesn't run out
	// before it resets, or there's no pace to go on.
	Forecast usage.Projection
}

// BudgetForecasts reads the state of every budget of chain now, with what
// is set aside and its forecast, for pages: fresh from the database, in one
// read-only transaction, taking no lock. Nothing decides from it: the
// dispatcher reads BudgetStates, and the reserving transaction checks
// again under the locks.
func (db *DB) BudgetForecasts(ctx context.Context, chain ReserveChain) ([]BudgetForecast, error) {
	repo := strings.TrimSpace(chain.Repo)
	if repo == "" {
		return nil, errors.New("BudgetForecasts needs the repository the budgets are read for")
	}
	now := chain.Now.UTC()
	var out []BudgetForecast
	err := pgx.BeginTxFunc(ctx, db.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
		out = out[:0]
		lv := make([]BudgetLevel, len(chain.Budgets))
		for i, b := range chain.Budgets {
			lv[i] = normLevel(repo, b.Level)
		}
		sums, err := budgetSums(ctx, tx, repo, lv, chain.Budgets, now, true)
		if err != nil {
			return err
		}
		for i, b := range chain.Budgets {
			cb := b.Budget
			cb.Own = lv[i].Kind == BudgetRepo
			st := usage.State(cb, sums[i].reported, sums[i].assumed, sums[i].open, now)
			f := BudgetForecast{State: st}
			for _, r := range sums[i].open {
				if tierCounts(st.Tier, r.Tier) {
					f.SetAside += r.Open
				}
			}
			for tier, n := range sums[i].runs {
				if tierCounts(st.Tier, tier) {
					f.Runs += n
				}
			}
			if w, ok := forecastWindow(cb.Budget); ok {
				hours := bucketHours(st.Tier, sums[i].reported, sums[i].assumed)
				f.Forecast = usage.Forecast(usage.Budget{Amount: cb.Budget.Amount, Window: w}, hours, f.SetAside, now)
			}
			out = append(out, f)
		}
		return nil
	})
	return out, err
}

// tierCounts says whether usage of tier have counts in a budget for tier
// want ("" for all work), as usage.State counts it: usage of a tier not
// known counts in every budget.
func tierCounts(want, have string) bool {
	return want == "" || want == have || !slices.Contains(settings.BudgetTiers, have)
}

// bucketHours sums reported and assumed buckets counting in a budget for
// tier into hours, oldest first, for usage.Forecast.
func bucketHours(tier string, lists ...[]usage.Bucket) []usage.HourUsage {
	by := map[time.Time]int64{}
	for _, list := range lists {
		for _, b := range list {
			if b.Usage > 0 && tierCounts(tier, b.Tier) {
				by[b.Start.UTC().Truncate(time.Hour)] += b.Usage
			}
		}
	}
	out := make([]usage.HourUsage, 0, len(by))
	for h, n := range by {
		out = append(out, usage.HourUsage{Hour: h, Tokens: n})
	}
	slices.SortFunc(out, func(a, b usage.HourUsage) int { return a.Hour.Compare(b.Hour) })
	return out
}

// forecastWindow is b's window as usage.Forecast reads it; false when it
// can't be read (no forecast is shown then).
func forecastWindow(b settings.Budget) (usage.Window, bool) {
	switch b.Window {
	case settings.WindowRolling:
		if b.Hours < settings.MinRollingHours || b.Hours > settings.MaxRollingHours {
			return usage.Window{}, false
		}
		return usage.Window{Kind: usage.WindowRolling, Hours: b.Hours}, true
	case settings.WindowFixed:
		at, err := time.Parse("15:04", b.At)
		if err != nil {
			return usage.Window{}, false
		}
		w := usage.Window{Kind: usage.WindowFixed, Hour: at.Hour(), Minute: at.Minute()}
		switch b.Every {
		case settings.EveryDay:
		case settings.EveryWeek:
			d := slices.Index(settings.Weekdays, b.Day)
			if d < 0 {
				return usage.Window{}, false
			}
			w.Weekly, w.Weekday = true, time.Weekday((d+1)%7) // Weekdays start on Monday
		default:
			return usage.Window{}, false
		}
		return w, true
	}
	return usage.Window{}, false
}

// maxPlanReports caps the reports PlanReports reads.
const maxPlanReports = 500

// PlanReports reads the newest reports with a plan window, from a run with
// a start ID, received since since, from repo and from the repositories
// under levels, newest first, at most maxPlanReports (ignored reports are
// left out). They are what holds starts at a plan limit
// (usage.NewPlanHold). Levels go by their keys, through the keys of the
// run's reservations: repo's own runs by its level key (those started
// under an earlier name too, which come back named repo, so they hold it
// as its own); an organization's, the runs reserved under its key or in a
// repository it has now; a project's, those of its repositories now; the
// server's, all. A run whose reservations have no key for the level is
// matched by name, as before keys were kept.
func (db *DB) PlanReports(ctx context.Context, repo string, levels []BudgetLevel, since time.Time) ([]UsageReport, error) {
	var key string
	if err := db.pool.QueryRow(ctx, `SELECT `+repoKeyByName, repo).Scan(&key); err != nil {
		return nil, err
	}
	// resv: one of the report's run's reservations matches cond.
	resv := func(cond string) string {
		return `EXISTS (SELECT 1 FROM usage_reservations v WHERE lower(v.repo) = lower(u.repo) AND v.start_id = u.start_id AND ` + cond + `)`
	}
	own := `(lower(u.repo) = lower($1) OR ($3 <> '' AND ` + resv(`v.repo_key = $3`) + `))`
	where := []string{own}
	args := []any{repo, since.UTC(), key}
	for _, l := range levels {
		switch l.Kind {
		case BudgetOrg:
			args = append(args, l.Key)
			n := len(args)
			where = append(where, resv(fmt.Sprintf(`((v.org_key <> '' AND lower(v.org_key) = lower($%[1]d))
				OR (v.repo_key <> '' AND v.repo_key IN (%[2]s)))`, n, orgRepoKeysSQL(n))),
				`(NOT `+resv(`v.org_key <> ''`)+` AND lower(split_part(u.repo, '/', 1)) = lower(split_part($1, '/', 1)))`)
		case BudgetServer:
			where = append(where, `true`)
		}
	}
	rows, err := db.pool.Query(ctx, `SELECT u.id, `+planCols(own)+` FROM usage_reports u
		WHERE u.ignored_at IS NULL AND u.start_id <> '' AND u.plan <> '[]'::jsonb AND u.received_at >= $2 AND (`+strings.Join(where, " OR ")+`)
		ORDER BY u.received_at DESC, u.id DESC LIMIT `+fmt.Sprint(maxPlanReports), args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanUsageReport)
}

// planCols is usageCols for PlanReports: a report matched as the
// repository's own (own) is named $1, the repository's name now.
func planCols(own string) string {
	return strings.Replace(usageCols, "received_at, repo,", "received_at, CASE WHEN "+own+" THEN $1 ELSE u.repo END,", 1)
}
