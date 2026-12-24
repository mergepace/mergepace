package store

// Reports counted in usage budgets (docs/design/usage/README.md, "Who may
// report what", "Reservations", "When reservations end", "Checking a
// budget" and "Data › Buckets only where a budget is"; build step U12,
// part 2).
//
// A report is counted in its own transaction: under pg_advisory_xact_lock
// for each level in the repository's chain that has a usage budget, always
// in the order server, organization, project, repository (the same locks
// every other write to a level's sum takes), and then the run's own lock,
// so two reports of one run, or two runs of one level, are counted one
// after the other. What it adds goes into usage_buckets rows only for those
// levels; a run with a start ID fills its open reservations with it, oldest
// first, and its final report releases them.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/usage"
)

// The kinds of budget level, as the settings at levels name them
// (levels.Kind), in the order their locks are taken (budgetOrder: a
// workspace budget, BudgetShared, after the organization's).
const (
	BudgetServer  = "server"
	BudgetOrg     = "org"
	BudgetProject = "project"
	BudgetRepo    = "repo"
)

// budgetOrder is the order the levels' locks are taken in.
var budgetOrder = []string{BudgetServer, BudgetOrg, BudgetShared, BudgetProject, BudgetRepo}

// BudgetLevel is one level with a usage budget: its kind and key (the
// server's is "", an organization's, project's or repository's its level
// key: a repository's is store.RepoKey, host:repo_id, and always the
// report's own repository). A repository's level without a key (its ID not
// known) goes by the repository's owner/name, as before keys were kept.
type BudgetLevel struct {
	Kind, Key string
}

// shared says whether the level's budgets are shared by several
// repositories: every level but the repository's own.
func (l BudgetLevel) shared() bool { return l.Kind != BudgetRepo }

// BudgetCount says how a report counts in budgets. A report stored without
// one (nil) counts in none.
type BudgetCount struct {
	// Levels are the levels of the repository's chain that have a usage
	// budget, in any order (they are locked in budgetOrder). None: no
	// buckets are written, but the run's reservations are still filled and
	// released, and its assumed row removed.
	Levels []BudgetLevel
	// RunLimits are the per-run usage limits by role (above 0: set), the
	// most one run adds to shared budgets; TwiceReserved, for a role
	// without one, caps it at twice what the run reserved (usage.RunCap).
	// A run's role is its start's; without a start ID a report has no
	// shared part at all.
	RunLimits     map[string]int64
	TwiceReserved bool
	// Weights are the weights for a report's source; nil uses
	// usage.DefaultWeights.
	Weights func(source string) usage.Weights
}

func (c *BudgetCount) weights(source string) usage.Weights {
	if c.Weights == nil {
		return usage.DefaultWeights()
	}
	return c.Weights(source)
}

// lockBudgetLevels takes the levels' locks in budgetOrder (each level
// once) and returns them in that order. A level of a kind it doesn't know
// is an error: nothing is counted rather than counted without its lock.
func lockBudgetLevels(ctx context.Context, tx pgx.Tx, repo string, list []BudgetLevel) ([]BudgetLevel, error) {
	norm := make([]BudgetLevel, len(list))
	for i, l := range list {
		norm[i] = normLevel(repo, l)
	}
	return lockLevels(ctx, tx, norm)
}

// lockLevels is lockBudgetLevels for levels already named as their locks
// and buckets name them (normLevel): a repository's by its own name.
func lockLevels(ctx context.Context, tx pgx.Tx, list []BudgetLevel) ([]BudgetLevel, error) {
	var out []BudgetLevel
	for _, l := range list {
		if !slices.Contains(budgetOrder, l.Kind) {
			return nil, fmt.Errorf("a usage budget level of kind %q isn't known", l.Kind)
		}
		if !slices.ContainsFunc(out, func(o BudgetLevel) bool { return o.Kind == l.Kind && strings.EqualFold(o.Key, l.Key) }) {
			out = append(out, l)
		}
	}
	slices.SortStableFunc(out, func(a, b BudgetLevel) int {
		if d := slices.Index(budgetOrder, a.Kind) - slices.Index(budgetOrder, b.Kind); d != 0 {
			return d
		}
		return strings.Compare(strings.ToLower(a.Key), strings.ToLower(b.Key))
	})
	for _, l := range out {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('usage_level:' || $1 || ':' || lower($2), 0))`, l.Kind, l.Key); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// usageRun names the run a report belongs to: its start ID, else (an agent
// that polls) the hash of its own run ID; neither: the report is a run of
// its own.
type usageRun struct {
	repo, start string
	hash        []byte
	// role and tier are the start's (describe): its tier is its
	// launcher's (a waiting worker's start, the worker's), "" when it
	// isn't known, which counts in every tier's budget. Without a start
	// ID both are "": the task's tier isn't known here.
	role, tier string
	// key, names and resolved: resolve.
	key      string
	names    []string
	resolved bool
}

// describe reads the run's role and tier from its start.
// The start may be under an earlier name of the repository (resolve, which
// it calls first when not yet done) and its launcher under the new one.
func (r *usageRun) describe(ctx context.Context, tx pgx.Tx) error {
	if r.start == "" {
		return nil
	}
	if err := r.resolve(ctx, tx, r.key); err != nil {
		return err
	}
	err := tx.QueryRow(ctx, `SELECT s.role, CASE WHEN s.tier <> '' THEN s.tier ELSE coalesce(l.tier, '') END
		FROM launcher_starts s LEFT JOIN LATERAL (SELECT tier FROM launchers l WHERE l.id = s.launcher_id
			AND (lower(l.repo) = ANY($1) OR (l.level_kind <> 'repo' AND lower(l.repo) = lower(split_part(s.repo, '/', 1))))
			ORDER BY lower(l.repo) = lower(s.repo) DESC LIMIT 1) l ON true
		WHERE lower(s.repo) = ANY($1) AND s.id = $2
		ORDER BY lower(s.repo) = $1[1] DESC LIMIT 1`, r.names, r.start).Scan(&r.role, &r.tier)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	return err
}

// resolve reads, once, the repository's level key (key when it is one,
// else the one the store has under the run's name now, repoKeyOf) and the
// names the run's reservations were made under with that key: a run that
// was started before its repository was renamed or transferred has its
// start, reports and reservations under the old name, and is still the
// same run. names is in lower case and always holds the run's own name.
func (r *usageRun) resolve(ctx context.Context, tx pgx.Tx, key string) error {
	if r.resolved {
		return nil
	}
	if !isRepoKey(key) {
		var err error
		if key, err = repoKeyOf(ctx, tx, r.repo); err != nil {
			return err
		}
	}
	r.key = key
	r.names = []string{strings.ToLower(r.repo)}
	if r.key != "" && r.start != "" {
		rows, err := tx.Query(ctx, `SELECT DISTINCT lower(repo) FROM usage_reservations
			WHERE repo_key <> '' AND repo_key = $1 AND start_id = $2 AND lower(repo) <> lower($3) ORDER BY 1 LIMIT `+fmt.Sprint(maxRunNames),
			r.key, r.start, r.repo)
		if err != nil {
			return err
		}
		more, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		r.names = append(r.names, more...)
	}
	r.resolved = true
	return nil
}

// maxRunNames caps the earlier names one run is found under.
const maxRunNames = 20

// nameList is the run's names (resolve), or only its own before resolve.
func (r usageRun) nameList() []string {
	if r.resolved {
		return r.names
	}
	return []string{strings.ToLower(r.repo)}
}

// isRepoKey says whether key is a repository's level key (store.RepoKey:
// its code host and a known ID), not a name.
func isRepoKey(key string) bool {
	i := strings.LastIndex(key, ":")
	return i > 0 && i < len(key)-1 && key[i+1:] != settings.RepoIDGone && !strings.ContainsAny(key, "/ \t\r\n")
}

// repoLevelKey is the key of the repository's level among lv, "" when it
// has none or its ID isn't known.
func repoLevelKey(lv []BudgetLevel) string {
	for _, l := range lv {
		if l.Kind == BudgetRepo && isRepoKey(l.Key) {
			return l.Key
		}
	}
	return ""
}

// repoKeyByName is the one repository level key the store has under the
// name $1 now: from its settings row, else its project row (both follow a
// rename, RenameRepo); empty when none or more than one matches.
const repoKeyByName = `coalesce((SELECT min(k) FROM (
		SELECT host || ':' || repo_id AS k FROM repo_settings
			WHERE lower(repo) = lower($1) AND host <> '' AND repo_id NOT IN ('', '` + settings.RepoIDGone + `')
		UNION SELECT host || ':' || repo_id FROM project_repos
			WHERE lower(repo_name) = lower($1) AND repo_name <> ''
	) n HAVING count(*) = 1), '')`

// repoKeyOf reads repo's level key (repoKeyByName), "" when not known.
func repoKeyOf(ctx context.Context, tx pgx.Tx, repo string) (string, error) {
	var k string
	err := tx.QueryRow(ctx, `SELECT `+repoKeyByName, repo).Scan(&k)
	return k, err
}

func (r usageRun) alone() bool { return r.start == "" && len(r.hash) == 0 }

// lock takes the run's lock, after the levels' locks.
func (r usageRun) lock(ctx context.Context, tx pgx.Tx) error {
	if r.alone() {
		return nil
	}
	key := "start:" + r.start
	if r.start == "" {
		key = "run:" + hex.EncodeToString(r.hash)
	}
	_, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('usage_run:' || lower($1) || ':' || $2, 0))`, r.repo, key)
	return err
}

// runReport is one of a run's reports as budgets count it.
type runReport struct {
	id    int64
	at    time.Time
	total float64
}

// reports reads the run's reports that count (not ignored, plus also, when
// it isn't 0) in the order they were received. An agent that polls has
// its reports from the last KeepUsageBuckets read: older ones are in no
// bucket any more.
func (r usageRun) reports(ctx context.Context, tx pgx.Tx, c *BudgetCount, also int64, now time.Time) ([]runReport, error) {
	if r.alone() {
		return nil, nil
	}
	where := `start_id = $2 AND start_id <> ''`
	args := []any{r.nameList(), r.start, also}
	if r.start == "" {
		where = `start_id = '' AND run = $2 AND received_at >= $4`
		args = []any{r.nameList(), r.hash, also, now.Add(-KeepUsageBuckets)}
	}
	rows, err := tx.Query(ctx, `SELECT id, received_at, source, tokens_read, tokens_written, tokens_cache_read, tokens_cache_write, tokens_reasoning
		FROM usage_reports WHERE lower(repo) = ANY($1) AND `+where+` AND (ignored_at IS NULL OR id = $3)
		ORDER BY received_at, id LIMIT `+fmt.Sprint(maxUsageReports+1), args...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (runReport, error) {
		var rr runReport
		var rep usage.Report
		t := &rep.Tokens
		if err := row.Scan(&rr.id, &rr.at, &rep.Source, &t.Read, &t.Written, &t.CacheRead, &t.CacheWrite, &t.Reasoning); err != nil {
			return rr, err
		}
		rr.total = usage.Usage(rep, c.weights(rep.Source))
		return rr, nil
	})
	if err != nil {
		return nil, err
	}
	if len(list) > maxUsageReports {
		return nil, fmt.Errorf("run %s has more than %d usage reports: it can't be counted in budgets", r.start, maxUsageReports)
	}
	return list, nil
}

// heldReservation is one of a run's open reservations.
type heldReservation struct {
	id int64
	usage.Held
}

// open reads the run's open reservations, oldest first, locked for this
// transaction. Only runs with a start ID have them in budgets' eyes:
// reports without one never cover another run's reservation.
func (r usageRun) open(ctx context.Context, tx pgx.Tx) ([]heldReservation, error) {
	if r.start == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT id, high_end, used FROM usage_reservations
		WHERE lower(repo) = ANY($1) AND start_id = $2 AND start_id <> '' AND released_at IS NULL
		ORDER BY created, id FOR UPDATE`, r.nameList(), r.start)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (heldReservation, error) {
		var h heldReservation
		return h, row.Scan(&h.id, &h.HighEnd, &h.Used)
	})
}

// setUsed writes each reservation's new usage.
func setUsed(ctx context.Context, tx pgx.Tx, held []heldReservation, used []float64) error {
	for i, h := range held {
		if used[i] == h.Used {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE usage_reservations SET used = $2 WHERE id = $1`, h.id, used[i]); err != nil {
			return err
		}
	}
	return nil
}

// cap is the run's cap in shared budgets (usage.RunCap): runs without a
// start ID have no shared part at all (sharedFor).
func (r usageRun) cap(ctx context.Context, tx pgx.Tx, c *BudgetCount) (float64, error) {
	limit := c.RunLimits[r.role]
	if r.start == "" || limit > 0 || !c.TwiceReserved {
		return usage.RunCap(limit, c.TwiceReserved, 0), nil
	}
	var reserved float64
	err := tx.QueryRow(ctx, `SELECT coalesce(sum(high_end), 0) FROM usage_reservations
		WHERE lower(repo) = ANY($1) AND start_id = $2 AND start_id <> ''`, r.nameList(), r.start).Scan(&reserved)
	return usage.RunCap(limit, c.TwiceReserved, reserved), err
}

// addBuckets adds own to the repository's bucket and shared to the shared
// levels' (only for a run with a start ID: reports without one count only
// in their repository's budgets), in column col ("reported" or
// "assumed"), in the bucket that holds at. A negative amount takes usage
// out, never below 0. Buckets older than KeepUsageBuckets are left alone.
func (r usageRun) addBuckets(ctx context.Context, tx pgx.Tx, lv []BudgetLevel, col string, at, now time.Time, own, shared float64) error {
	bucket := usage.BucketStart(at)
	if bucket.Before(now.Add(-KeepUsageBuckets)) {
		return nil
	}
	for _, l := range lv {
		n := own
		if l.shared() {
			if r.start == "" {
				continue
			}
			n = shared
		}
		if n == 0 || math.IsNaN(n) {
			continue
		}
		if _, err := tx.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, `+col+`)
			VALUES ($1, $2, $3, $4, GREATEST(0, $5::float8))
			ON CONFLICT (level_kind, lower(level_key), tier, bucket) DO UPDATE SET `+col+` = GREATEST(0, usage_buckets.`+col+` + $5::float8)`,
			l.Kind, l.Key, r.tier, bucket, n); err != nil {
			return err
		}
	}
	return nil
}

// countReport counts report id (just stored, received at at) in budgets:
// it removes the run's assumed row (a late report replaces it), adds what
// is new since the run's previous report to the buckets and to its open
// reservations, and, for a final report, releases them. The levels'
// locks are already taken (lv) and so is the run's.
func countReport(ctx context.Context, tx pgx.Tx, run usageRun, lv []BudgetLevel, c *BudgetCount, r usage.Report, id int64, at time.Time) error {
	if err := run.resolve(ctx, tx, repoLevelKey(lv)); err != nil {
		return err
	}
	if err := run.describe(ctx, tx); err != nil {
		return err
	}
	list, err := run.reports(ctx, tx, c, 0, at)
	if err != nil {
		return err
	}
	var totals []float64
	for _, rr := range list {
		if rr.id != id {
			totals = append(totals, rr.total)
		}
	}
	before := usage.Counted(totals)
	total := usage.Usage(r, c.weights(r.Source))
	cap, err := run.cap(ctx, tx, c)
	if err != nil {
		return err
	}
	if run.start != "" {
		// A report with the start ID replaces the usage assumed for it.
		var amount float64
		var written time.Time
		err := tx.QueryRow(ctx, `DELETE FROM usage_assumed WHERE lower(repo) = ANY($1) AND start_id = $2 RETURNING amount, written_at`,
			run.names, run.start).Scan(&amount, &written)
		switch {
		case err == nil:
			own, shared := usage.Added(before, before+math.Max(amount, 0), cap)
			if err := run.addBuckets(ctx, tx, lv, "assumed", written, at, -own, -shared); err != nil {
				return err
			}
		case !errors.Is(err, pgx.ErrNoRows):
			return err
		}
	}
	own, shared := usage.Added(before, total, cap)
	if own > 0 {
		held, err := run.open(ctx, tx)
		if err != nil {
			return err
		}
		hs := make([]usage.Held, len(held))
		for i, h := range held {
			hs[i] = h.Held
		}
		used, _ := usage.Fill(hs, own)
		if err := setUsed(ctx, tx, held, used); err != nil {
			return err
		}
	}
	if err := run.addBuckets(ctx, tx, lv, "reported", at, at, own, shared); err != nil {
		return err
	}
	if r.Kind == "final" && run.start != "" {
		if _, err := tx.Exec(ctx, `UPDATE usage_reservations SET released_at = $3, released_why = 'final'
			WHERE lower(repo) = ANY($1) AND start_id = $2 AND start_id <> '' AND released_at IS NULL`, run.names, run.start, at.UTC()); err != nil {
			return err
		}
	}
	return nil
}

// uncountReport takes report id, just ignored, out of the buckets: each of
// the run's reports is counted again as if it had never come (a later
// report may then add what it had added), and what that changes goes into
// the buckets of the reports' times; the run's open reservations get the
// usage taken out back, newest first. The levels' and run's locks are
// already taken.
func uncountReport(ctx context.Context, tx pgx.Tx, run usageRun, lv []BudgetLevel, c *BudgetCount, id int64, at, now time.Time, alone usage.Report) error {
	if err := run.resolve(ctx, tx, repoLevelKey(lv)); err != nil {
		return err
	}
	if err := run.describe(ctx, tx); err != nil {
		return err
	}
	var list []runReport
	if run.alone() {
		list = []runReport{{id: id, at: at, total: usage.Usage(alone, c.weights(alone.Source))}}
	} else {
		var err error
		if list, err = run.reports(ctx, tx, c, id, now); err != nil {
			return err
		}
	}
	cap, err := run.cap(ctx, tx, c)
	if err != nil {
		return err
	}
	with := make([]float64, len(list))
	var without []float64
	for i, rr := range list {
		with[i] = rr.total
		if rr.id != id {
			without = append(without, rr.total)
		}
	}
	ownWith, sharedWith := usage.Contributions(with, cap)
	ownWithout, sharedWithout := usage.Contributions(without, cap)
	type change struct{ own, shared float64 }
	changes := map[time.Time]*change{}
	var order []time.Time
	j := 0
	for i, rr := range list {
		ow, sw := 0.0, 0.0
		if rr.id != id {
			ow, sw = ownWithout[j], sharedWithout[j]
			j++
		}
		b := usage.BucketStart(rr.at)
		ch := changes[b]
		if ch == nil {
			ch = &change{}
			changes[b] = ch
			order = append(order, b)
		}
		ch.own += ow - ownWith[i]
		ch.shared += sw - sharedWith[i]
	}
	for _, b := range order {
		ch := changes[b]
		if err := run.addBuckets(ctx, tx, lv, "reported", b, now, ch.own, ch.shared); err != nil {
			return err
		}
	}
	taken := usage.Counted(with) - usage.Counted(without)
	if taken <= 0 {
		return nil
	}
	held, err := run.open(ctx, tx)
	if err != nil {
		return err
	}
	hs := make([]usage.Held, len(held))
	for i, h := range held {
		hs[i] = h.Held
	}
	return setUsed(ctx, tx, held, usage.Unfill(hs, taken))
}
