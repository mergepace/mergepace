package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/usage"
)

// How long usage rows are kept (docs/design/usage/README.md, "Retention"):
// reports, reservations and assumed usage KeepUsage (the default of the
// server setting retention.raw_days), budget buckets KeepUsageBuckets.
const (
	KeepUsage        = 400 * 24 * time.Hour
	KeepUsageBuckets = 8 * 24 * time.Hour
)

// maxUsageReports caps UsageReports and StartReports.
const maxUsageReports = 10000

// UsageMeta is what Mergepace knows about a report besides its own fields.
type UsageMeta struct {
	ReceivedAt time.Time
	// Agent is the agent's stable name; empty keeps the report's own.
	Agent string
	// Login is the account that sent the report.
	Login string
	// Count says how a new report counts in usage budgets (usage_budget.go);
	// nil counts it in none.
	Count *BudgetCount
}

// UsageReport is a stored usage report. Its Run is always empty: only
// RunHash is kept.
type UsageReport struct {
	ID int64
	usage.Report
	RunHash    []byte // usage.RunHash of the run ID; nil when the report had none
	ReceivedAt time.Time
	Login      string
}

// usageCols are usage_reports' columns, in the order they are written and
// read (without id). ignored_by and ignored_at are left out: a new report
// is never ignored (their defaults), and the reads leave ignored reports
// out, so only IgnoreUsageReport and the export use them.
const usageCols = `received_at, repo, report_id, start_id, agent, login, run, role, task, pr, kind, started_at, ended_at, end_reason,
	tokens_read, tokens_written, tokens_cache_read, tokens_cache_write, tokens_reasoning, models, plan,
	cost_micros, cost_currency, cost_estimate, steps, findings_high, findings_medium, findings_low, source, resets_at, provider`

// ErrReportIDTaken is AddUsageReport's answer when the report's report_id
// is already stored for its repository from another sender (login, the
// server token's "" its own) or for another start: nothing is stored.
var ErrReportIDTaken = errors.New("this report ID was already used by another sender or for another start")

// AddUsageReport stores r, checked with its Validate (which also clamps
// its plan windows' resets_at), and reports whether it was new: false
// means a report with its report_id is already stored for its repository
// (any case), which is left as it was. id is the stored report's, either
// way. A stored report counts as the same only when its start_id and
// sender (meta.Login) match r's, without case; otherwise the answer is
// ErrReportIDTaken and the stored report is left as it was. The agent's run ID is stored only as usage.RunHash.
//
// With meta.Count, a new report is counted in usage budgets in the same
// transaction (countReport): a repeat counts nothing again.
//
// What a stored report does not give back exactly: times with an offset
// (started_at, ended_at, a plan window's resets_at) come back in UTC;
// anything finer than a microsecond is cut off; an empty review comes back
// as none. Two copies sending the same report_id at once store it once: one
// gets isNew, the other the same id. If cleanup deletes the stored row
// between the two steps of a repeat, the report is stored again (and so is
// new); if that keeps happening, the error says to send it again.
func (db *DB) AddUsageReport(ctx context.Context, r usage.Report, meta UsageMeta) (id int64, isNew bool, err error) {
	if meta.ReceivedAt.IsZero() {
		return 0, false, errors.New("AddUsageReport needs the time the report was received")
	}
	if problems := r.Validate(meta.ReceivedAt); len(problems) > 0 {
		return 0, false, fmt.Errorf("the usage report can't be stored: %s", strings.Join(problems, " "))
	}
	agent := r.Agent
	if meta.Agent != "" {
		agent = meta.Agent
	}
	var run []byte
	if r.Run != "" {
		h := usage.RunHash(r.Run)
		run = h[:]
	}
	models, err := json.Marshal(notNilList(r.Models))
	if err != nil {
		return 0, false, err
	}
	plan, err := json.Marshal(notNilList(r.Plan))
	if err != nil {
		return 0, false, err
	}
	var costMicros *int64
	var currency string
	var estimate bool
	if r.Cost != nil {
		costMicros, currency, estimate = r.Cost.Micros, r.Cost.Currency, r.Cost.Estimate
	}
	var high, medium, low *int64
	if r.Review != nil && r.Review.Findings != nil {
		f := *r.Review.Findings
		high, medium, low = &f.High, &f.Medium, &f.Low
	}
	t := r.Tokens
	args := []any{meta.ReceivedAt.UTC(), r.Repo, r.ReportID, r.StartID, agent, meta.Login, run, r.Role, r.Task, r.PR, r.Kind,
		rfc3339(r.StartedAt), rfc3339(r.EndedAt), r.End, t.Read, t.Written, t.CacheRead, t.CacheWrite, t.Reasoning, models, plan,
		costMicros, currency, estimate, r.Steps, high, medium, low, r.Source, rfc3339(r.ResetsAt), r.Provider}
	for attempt := 0; attempt < 3; attempt++ {
		err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
			// Counted in budgets: the levels' locks, then the run's, are
			// taken before anything is written, so the run's earlier
			// reports read below are all there.
			var lv []BudgetLevel
			ur := usageRun{repo: r.Repo, start: r.StartID, hash: run}
			if meta.Count != nil {
				var err error
				if lv, err = lockBudgetLevels(ctx, tx, r.Repo, meta.Count.Levels); err != nil {
					return err
				}
				if err := ur.lock(ctx, tx); err != nil {
					return err
				}
			}
			err := tx.QueryRow(ctx, `INSERT INTO usage_reports (`+usageCols+`)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31)
				ON CONFLICT (lower(repo), report_id) DO NOTHING RETURNING id`, args...).Scan(&id)
			if err == nil {
				isNew = true
				if meta.Count != nil {
					return countReport(ctx, tx, ur, lv, meta.Count, r, id, meta.ReceivedAt.UTC())
				}
				return nil
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			isNew = false
			var start, login string
			if err := tx.QueryRow(ctx, `SELECT id, start_id, login FROM usage_reports WHERE lower(repo) = lower($1) AND report_id = $2`,
				r.Repo, r.ReportID).Scan(&id, &start, &login); err != nil {
				return err
			}
			// A repeat is only one from the same sender for the same
			// start: anyone else's report under this ID is refused, so
			// nobody can take a run's ID first (#1644).
			if !strings.EqualFold(start, r.StartID) || !strings.EqualFold(login, meta.Login) {
				id = 0
				return ErrReportIDTaken
			}
			return nil
		})
		// The stored row was deleted (by cleanup) between the two steps:
		// store the report again.
		if !errors.Is(err, pgx.ErrNoRows) {
			return id, isNew, err
		}
	}
	return 0, false, errors.New("the usage report changed while it was being stored: send it again")
}

// rfc3339 is a checked RFC 3339 time, or NULL when empty.
func rfc3339(s string) any {
	if s == "" {
		return nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil { // Validate already refused it
		return nil
	}
	return t.UTC()
}

// notNilList keeps a nil list from being stored as JSON null.
func notNilList[T any](list []T) []T {
	if list == nil {
		return []T{}
	}
	return list
}

// UsageReports returns repo's reports received from from (included) to to
// (excluded), oldest first: at most 10,000 (more is an error that says to
// ask for a shorter period). Ignored reports are left out (see
// usageReports).
func (db *DB) UsageReports(ctx context.Context, repo string, from, to time.Time) ([]UsageReport, error) {
	return db.usageReports(ctx, `lower(repo) = lower($1) AND received_at >= $2 AND received_at < $3`, repo, from.UTC(), to.UTC())
}

// UsageStartSeen is what one start's reports in a period say: the start
// reported (it has a row at all) and whether any of them was a snapshot.
type UsageStartSeen struct {
	// StartID is the reports' start_id as stored (never empty).
	StartID  string
	Snapshot bool
}

// maxUsageStartsSeen caps UsageStartsSeen.
const maxUsageStartsSeen = 50000

// UsageStartsSeen returns, for each start ID with reports of repo received
// from from (included) to to (excluded), whether any of them was a
// snapshot: the Setup usage row's facts, counted in the database instead
// of reading every report (UsageReports). Ignored reports are left out,
// as usageReports does; reports without a start ID count nowhere. Start
// IDs are grouped as stored: callers that match without case fold them.
func (db *DB) UsageStartsSeen(ctx context.Context, repo string, from, to time.Time) ([]UsageStartSeen, error) {
	rows, err := db.pool.Query(ctx, `SELECT start_id, bool_or(kind = 'snapshot') FROM usage_reports
		WHERE ignored_at IS NULL AND lower(repo) = lower($1) AND received_at >= $2 AND received_at < $3 AND start_id <> ''
		GROUP BY start_id LIMIT `+fmt.Sprint(maxUsageStartsSeen+1), repo, from.UTC(), to.UTC())
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (UsageStartSeen, error) {
		var u UsageStartSeen
		err := row.Scan(&u.StartID, &u.Snapshot)
		return u, err
	})
	if err != nil {
		return nil, err
	}
	if len(list) > maxUsageStartsSeen {
		return nil, fmt.Errorf("More than %d runs reported usage in this period. Ask for a shorter period.", maxUsageStartsSeen)
	}
	return list, nil
}

// StartReports returns the reports of repo's start startID, oldest first
// (at most 10,000), without ignored ones.
func (db *DB) StartReports(ctx context.Context, repo, startID string) ([]UsageReport, error) {
	if startID == "" {
		return nil, nil
	}
	return db.usageReports(ctx, `lower(repo) = lower($1) AND start_id = $2 AND start_id <> ''`, repo, startID)
}

// usageReports reads the reports matching where. It is the one read of
// reports for numbers and budgets, so it leaves out reports someone ignored
// ("Ignore this report", docs/design/usage "Who may report what"): they
// count nowhere. The export reads every row, ignored ones with who ignored
// them.
func (db *DB) usageReports(ctx context.Context, where string, args ...any) ([]UsageReport, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, `+usageCols+` FROM usage_reports WHERE ignored_at IS NULL AND (`+where+`)`+
		fmt.Sprintf(` ORDER BY received_at, id LIMIT %d`, maxUsageReports+1), args...)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, scanUsageReport)
	if err != nil {
		return nil, err
	}
	if len(list) > maxUsageReports {
		return nil, fmt.Errorf("More than %d usage reports match. Ask for a shorter period.", maxUsageReports)
	}
	return list, nil
}

func scanUsageReport(row pgx.CollectableRow) (UsageReport, error) {
	var u UsageReport
	r := &u.Report
	var started, ended, resets *time.Time
	var models, plan []byte
	var costMicros, high, medium, low *int64
	var currency string
	var estimate bool
	err := row.Scan(&u.ID, &u.ReceivedAt, &r.Repo, &r.ReportID, &r.StartID, &r.Agent, &u.Login, &u.RunHash, &r.Role, &r.Task, &r.PR,
		&r.Kind, &started, &ended, &r.End, &r.Tokens.Read, &r.Tokens.Written, &r.Tokens.CacheRead, &r.Tokens.CacheWrite,
		&r.Tokens.Reasoning, &models, &plan, &costMicros, &currency, &estimate, &r.Steps, &high, &medium, &low, &r.Source, &resets, &r.Provider)
	if err != nil {
		return u, err
	}
	u.ReceivedAt = u.ReceivedAt.UTC()
	if started != nil {
		r.StartedAt = started.UTC().Format(time.RFC3339Nano)
	}
	if ended != nil {
		r.EndedAt = ended.UTC().Format(time.RFC3339Nano)
	}
	if resets != nil {
		r.ResetsAt = resets.UTC().Format(time.RFC3339Nano)
	}
	if err := json.Unmarshal(models, &r.Models); err != nil {
		return u, fmt.Errorf("usage report %d: models: %w", u.ID, err)
	}
	if err := json.Unmarshal(plan, &r.Plan); err != nil {
		return u, fmt.Errorf("usage report %d: plan: %w", u.ID, err)
	}
	if len(r.Models) == 0 {
		r.Models = nil
	}
	if len(r.Plan) == 0 {
		r.Plan = nil
	}
	if costMicros != nil || currency != "" || estimate {
		r.Cost = &usage.Cost{Micros: costMicros, Currency: currency, Estimate: estimate}
	}
	if high != nil && medium != nil && low != nil {
		r.Review = &usage.Review{Findings: &usage.Findings{High: *high, Medium: *medium, Low: *low}}
	}
	return u, nil
}

// maxCodeHostLimits caps the starts CodeHostLimits reads per repository.
const maxCodeHostLimits = 1000

// CodeHostLimits lists repo's starts whose runs reported the code host's
// API limit (end code_host_limit) in a report received from since on, by
// start ID, each with until when its launcher waits
// (usage.Report.CodeHostLimitUntil of the start's latest such report: a
// newer report replaces an older one, even with an earlier reset). A
// start's latest report with an end decides: a later report with another
// end (the run went on and ended otherwise) ends the hold. Ignored reports
// and reports without a start ID are left out; at most the newest
// maxCodeHostLimits starts are read. It feeds the dispatcher's
// CodeHostLimits (#573). The limit reports are found through
// usage_reports_code_host_limit, so it doesn't read the repository's other
// reports of the day: the SQL spells 'code_host_limit' (usage.EndCodeHostLimit)
// as a literal, since a parameter can't match the partial index's WHERE
// under a prepared statement's generic plan, and the NOT EXISTS repeats
// the non-empty start_id test so it can use usage_reports_start.
func (db *DB) CodeHostLimits(ctx context.Context, repo string, since time.Time) (map[string]time.Time, error) {
	// DISTINCT ON keeps each start's latest report whole, so its
	// received_at and resets_at come from the same report.
	rows, err := db.pool.Query(ctx, `SELECT start_id, received_at, resets_at FROM (
			SELECT DISTINCT ON (u.start_id) u.start_id, u.received_at, u.resets_at FROM usage_reports u
			WHERE lower(u.repo) = lower($1) AND u.received_at >= $2 AND u.end_reason = 'code_host_limit' AND u.start_id <> '' AND u.ignored_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM usage_reports l
				WHERE lower(l.repo) = lower(u.repo) AND l.start_id = u.start_id AND l.start_id <> '' AND l.ignored_at IS NULL
				AND l.end_reason <> '' AND l.end_reason <> 'code_host_limit' AND (l.received_at, l.id) > (u.received_at, u.id))
			ORDER BY u.start_id, u.received_at DESC, u.id DESC) latest
		ORDER BY received_at DESC LIMIT $3`, repo, since.UTC(), maxCodeHostLimits)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var start string
		var at time.Time
		var resets *time.Time
		if err := rows.Scan(&start, &at, &resets); err != nil {
			return nil, err
		}
		r := usage.Report{End: usage.EndCodeHostLimit}
		if resets != nil {
			r.ResetsAt = resets.UTC().Format(time.RFC3339)
		}
		if until, ok := r.CodeHostLimitUntil(at.UTC()); ok {
			out[start] = until
		}
	}
	return out, rows.Err()
}

// maxCodeHostKeys caps the limited starts CodeHostLimitedKeys reads.
const maxCodeHostKeys = 10000

// CodeHostLimitedKeys lists the worker keys (their nonces: the holder of a
// start a waiting worker confirmed) whose runs reported the code host's API
// limit in a report received from since on, in any repository, each with
// until when that key gets no work. Each start counts as in CodeHostLimits
// (its latest report with an end decides); a key with several such starts
// waits until the latest of their ends, since the code host's limit is per
// account and an earlier report's reset still stands. Until times already
// past are returned too: the caller compares with its own clock. It reads at
// most maxCodeHostKeys limited starts, newest reports first. It feeds the waiting workers' per-key hold (#573):
// a worker launcher serves every waiting worker of a repository, role and
// tier, so the key whose run hit the limit waits, not the launcher.
func (db *DB) CodeHostLimitedKeys(ctx context.Context, since time.Time) (map[string]time.Time, error) {
	rows, err := db.pool.Query(ctx, `SELECT s.holder, latest.received_at, latest.resets_at FROM (
			SELECT DISTINCT ON (lower(u.repo), u.start_id) u.repo, u.start_id, u.received_at, u.resets_at FROM usage_reports u
			WHERE u.received_at >= $1 AND u.end_reason = 'code_host_limit' AND u.start_id <> '' AND u.ignored_at IS NULL
			AND NOT EXISTS (SELECT 1 FROM usage_reports l
				WHERE lower(l.repo) = lower(u.repo) AND l.start_id = u.start_id AND l.start_id <> '' AND l.ignored_at IS NULL
				AND l.end_reason <> '' AND l.end_reason <> 'code_host_limit' AND (l.received_at, l.id) > (u.received_at, u.id))
			ORDER BY lower(u.repo), u.start_id, u.received_at DESC, u.id DESC) latest
		JOIN launcher_starts s ON lower(s.repo) = lower(latest.repo) AND s.id = latest.start_id
		WHERE s.state = 'sent' AND s.holder <> ''
		ORDER BY latest.received_at DESC
		LIMIT $2`, since.UTC(), maxCodeHostKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]time.Time{}
	for rows.Next() {
		var key string
		var at time.Time
		var resets *time.Time
		if err := rows.Scan(&key, &at, &resets); err != nil {
			return nil, err
		}
		r := usage.Report{End: usage.EndCodeHostLimit}
		if resets != nil {
			r.ResetsAt = resets.UTC().Format(time.RFC3339)
		}
		if until, ok := r.CodeHostLimitUntil(at.UTC()); ok && until.After(out[key]) {
			out[key] = until
		}
	}
	return out, rows.Err()
}

// maxAccountKeys caps the starts KeysCalledInAs reads.
const maxAccountKeys = 10000

// KeysCalledInAs lists the worker keys (their nonces: the holder of a start
// a waiting worker confirmed) whose starts from since on, in any repository,
// called in as one of logins (code host logins, any case), each with the
// logins (lower-case) its starts called in as. Starts that called in with no
// account (through the API) are left out: they can't be tied to one. It
// reads at most maxAccountKeys starts, newest first. It feeds the waiting
// workers' hold for accounts near GitHub's secondary limits on content
// creation (#573).
func (db *DB) KeysCalledInAs(ctx context.Context, logins []string, since time.Time) (map[string][]string, error) {
	lower := make([]string, 0, len(logins))
	for _, l := range logins {
		if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
			lower = append(lower, l)
		}
	}
	if len(lower) == 0 {
		return map[string][]string{}, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT holder, lower(mcp_login) FROM launcher_starts
		WHERE at >= $1 AND state = 'sent' AND holder <> '' AND mcp_login <> '' AND lower(mcp_login) = ANY($2)
		ORDER BY at DESC
		LIMIT $3`, since.UTC(), lower, maxAccountKeys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var key, login string
		if err := rows.Scan(&key, &login); err != nil {
			return nil, err
		}
		if !slices.Contains(out[key], login) {
			out[key] = append(out[key], login)
		}
	}
	return out, rows.Err()
}

// IgnoredReport is what IgnoreUsageReport found and did.
type IgnoredReport struct {
	// Found: repo has that report.
	Found bool
	// Now: this call ignored it; false when it already was (a second
	// click changes nothing) or wasn't found.
	Now bool
	// StartID is the report's start ID ("" when it had none).
	StartID string
}

// IgnoreUsageReport marks repo's report id as ignored by by at at ("Ignore
// this report"): it then counts nowhere (usageReports leaves it out). A
// report already ignored keeps who ignored it first. With count (how the
// report's run counts in budgets), the report is taken out of the budgets'
// buckets in the same transaction (uncountReport), under the same locks as
// a new report; nil leaves the buckets as they are.
func (db *DB) IgnoreUsageReport(ctx context.Context, repo string, id int64, by string, at time.Time, count *BudgetCount) (IgnoredReport, error) {
	if strings.TrimSpace(by) == "" || at.IsZero() {
		return IgnoredReport{}, errors.New("IgnoreUsageReport needs who ignored the report and when")
	}
	var out IgnoredReport
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		out = IgnoredReport{}
		var rep usage.Report
		var hash []byte
		var received time.Time
		var ignored *time.Time
		t := &rep.Tokens
		err := tx.QueryRow(ctx, `SELECT repo, start_id, run, received_at, ignored_at, source,
				tokens_read, tokens_written, tokens_cache_read, tokens_cache_write, tokens_reasoning
			FROM usage_reports WHERE id = $2 AND lower(repo) = lower($1)`, repo, id).Scan(
			&rep.Repo, &rep.StartID, &hash, &received, &ignored, &rep.Source, &t.Read, &t.Written, &t.CacheRead, &t.CacheWrite, &t.Reasoning)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		out = IgnoredReport{Found: true, StartID: rep.StartID}
		if ignored != nil {
			return nil
		}
		ur := usageRun{repo: rep.Repo, start: rep.StartID, hash: hash}
		var lv []BudgetLevel
		if count != nil {
			if lv, err = lockBudgetLevels(ctx, tx, rep.Repo, count.Levels); err != nil {
				return err
			}
			if err := ur.lock(ctx, tx); err != nil {
				return err
			}
		}
		tag, err := tx.Exec(ctx, `UPDATE usage_reports SET ignored_by = $2, ignored_at = $3 WHERE id = $1 AND ignored_at IS NULL`,
			id, strings.TrimSpace(by), at.UTC())
		if err != nil || tag.RowsAffected() == 0 {
			return err // ignored at the same moment by someone else: theirs counts
		}
		out.Now = true
		if count == nil {
			return nil
		}
		return uncountReport(ctx, tx, ur, lv, count, id, received.UTC(), at.UTC(), rep)
	})
	if err != nil {
		return IgnoredReport{}, err
	}
	return out, nil
}

// DeleteOldUsage deletes usage reports, reservations and assumed usage
// older than keep, and budget buckets older than KeepUsageBuckets, in
// batches of RawBatch, and says how many rows went.
func (db *DB) DeleteOldUsage(ctx context.Context, now time.Time, keep time.Duration) (int64, error) {
	old := now.Add(-keep)
	var n int64
	for _, d := range []struct {
		table, where string
		arg          time.Time
	}{
		{"usage_reports", "received_at < $1", old},
		{"usage_reservations", "created < $1", old},
		{"usage_assumed", "written_at < $1", old},
		{"usage_buckets", "bucket < $1", now.Add(-KeepUsageBuckets)},
	} {
		got, err := db.deleteBatched(ctx, d.table, d.where, d.arg)
		n += got
		if err != nil {
			return n, err
		}
	}
	return n, nil
}
