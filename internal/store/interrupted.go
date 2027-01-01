package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/usage"
)

// Interrupted tasks (#1467; internal/interrupted): one row per task whose
// run stopped holding its claim with no hand-off and no pull request.

// SaveInterrupted keeps s for repo (s.Task and s.At are needed) and returns
// it as kept: a later stop of the same task replaces the earlier one, and
// InARow goes on from it when s.Head is the same (nothing new pushed),
// else starts at 1 (interrupted.After), in one statement, so two server
// copies never count the same stop apart. In the same write it deletes
// repo's rows saved more than keep before s.At and, past most, the oldest.
func (db *DB) SaveInterrupted(ctx context.Context, repo string, s interrupted.Stop, keep time.Duration, most int) (interrupted.Stop, error) {
	if repo == "" || s.Task == "" || s.At.IsZero() || keep <= 0 || most <= 0 {
		return s, errors.New("store: an interrupted task needs a repository, a task, a time, how long it is kept and a cap")
	}
	repo = strings.ToLower(repo)
	paths := s.Paths
	if paths == nil {
		paths = []string{}
	}
	var saved *time.Time
	if !s.SavedAt.IsZero() {
		at := s.SavedAt.UTC()
		saved = &at
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return s, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := tx.QueryRow(ctx, `INSERT INTO interrupted_tasks (repo, task, start_id, account, agent, why, head, work_saved, paths, saved_at, in_a_row)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, 1)
		ON CONFLICT (repo, task) DO UPDATE SET start_id = EXCLUDED.start_id, account = EXCLUDED.account,
			agent = EXCLUDED.agent, why = EXCLUDED.why, head = EXCLUDED.head, work_saved = EXCLUDED.work_saved,
			paths = EXCLUDED.paths, saved_at = EXCLUDED.saved_at,
			in_a_row = CASE WHEN interrupted_tasks.head = EXCLUDED.head THEN interrupted_tasks.in_a_row + 1 ELSE 1 END
		RETURNING in_a_row`,
		repo, strings.ToLower(s.Task), s.Start, s.Account, s.Agent, s.Why, s.Head, saved, paths, s.At.UTC()).Scan(&s.InARow); err != nil {
		return s, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM interrupted_tasks WHERE repo = $1 AND saved_at <= $2`, repo, s.At.Add(-keep).UTC()); err != nil {
		return s, err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM interrupted_tasks WHERE (repo, task) IN (
			SELECT repo, task FROM interrupted_tasks WHERE repo = $1
			ORDER BY saved_at DESC, task OFFSET $2)`, repo, most); err != nil {
		return s, err
	}
	return s, tx.Commit(ctx)
}

// InterruptedTasks returns repo's interrupted tasks, at most most of them,
// the newest first. Task is in lower case, as kept.
func (db *DB) InterruptedTasks(ctx context.Context, repo string, most int) ([]interrupted.Stop, error) {
	rows, err := db.pool.Query(ctx, `SELECT task, start_id, account, agent, why, head, work_saved, paths, saved_at, in_a_row
		FROM interrupted_tasks WHERE repo = $1 ORDER BY saved_at DESC, task LIMIT $2`, strings.ToLower(repo), max(most, 0))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []interrupted.Stop
	for rows.Next() {
		var s interrupted.Stop
		var saved *time.Time
		if err := rows.Scan(&s.Task, &s.Start, &s.Account, &s.Agent, &s.Why, &s.Head, &saved, &s.Paths, &s.At, &s.InARow); err != nil {
			return nil, err
		}
		if saved != nil {
			s.SavedAt = *saved
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// EndInterrupted deletes repo's interrupted task saved at or before
// through: a newer stop (saved after through, by another server copy) is
// kept.
func (db *DB) EndInterrupted(ctx context.Context, repo, task string, through time.Time) error {
	return db.endTaskRow(ctx, `DELETE FROM interrupted_tasks WHERE repo = $1 AND task = $2 AND saved_at <= $3`, repo, task, through)
}

// endTaskRow runs del, a delete of repo's row of task saved at or before
// through ($1, $2 and $3: repo and task in lower case, as kept).
func (db *DB) endTaskRow(ctx context.Context, del, repo, task string, through time.Time) error {
	_, err := db.pool.Exec(ctx, del, strings.ToLower(repo), strings.ToLower(task), through.UTC())
	return err
}

// Account holds (#1468, #1736; interrupted.AccountHold): one row per
// account held for credits (a login and a provider, or one connection:
// interrupted.AccountKey), read by every repository whose launchers' runs
// sign in as its login.

// maxCreditStops caps the stops CreditStops reads, and maxAccountHolds the
// holds one AccountHolds reads.
const (
	maxCreditStops  = 200
	maxAccountHolds = 500
)

// CreditStops is repo's runs that stopped for credits in reports received
// from since on: each final report with end plan_limit of a start
// Mergepace made, as a fresh hold of the account its run signed in as (the
// start's connector login, else the report's sender; a report with neither
// is left out), with the reset the report named, else the latest one its
// plan windows named (zero: none), the provider the report named (Provider;
// "" when it named none or one not of the fixed form) and the launcher of
// the start (Launchers; none when the start isn't kept): what the hold
// covers is decided from them (interrupted.AccountHold.Scoped).
// The newest first, at most maxCreditStops.
func (db *DB) CreditStops(ctx context.Context, repo string, since time.Time) ([]interrupted.AccountHold, error) {
	rows, err := db.pool.Query(ctx, `SELECT lower(coalesce(nullif(s.mcp_login, ''), u.login)), u.start_id, u.received_at, u.plan, u.resets_at,
			u.provider, coalesce(s.launcher_id, '')
		FROM usage_reports u
		LEFT JOIN launcher_starts s ON lower(s.repo) = lower(u.repo) AND s.id = u.start_id
		WHERE lower(u.repo) = lower($1) AND u.received_at >= $2 AND u.end_reason = 'plan_limit' AND u.kind <> 'snapshot'
			AND u.start_id <> '' AND u.ignored_at IS NULL AND coalesce(nullif(s.mcp_login, ''), u.login) <> ''
		ORDER BY u.received_at DESC, u.id DESC LIMIT $3`, repo, since.UTC(), maxCreditStops)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []interrupted.AccountHold
	for rows.Next() {
		h := interrupted.AccountHold{Repo: strings.ToLower(repo)}
		var plan []byte
		var resets *time.Time
		var launcherID string
		if err := rows.Scan(&h.Account, &h.Start, &h.Since, &plan, &resets, &h.Provider, &launcherID); err != nil {
			return nil, err
		}
		if !usage.ValidProvider(h.Provider) {
			h.Provider = ""
		}
		if launcherID != "" {
			h.Launchers = []string{launcherID}
		}
		if h.ResetsAt = latestReset(plan); resets != nil {
			h.ResetsAt = resets.UTC()
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// latestReset is the latest resets_at among a report's plan windows (as
// saved: [{window, used_percent, resets_at}]); zero when none can be read.
func latestReset(plan []byte) time.Time {
	var windows []usage.PlanWindow
	if json.Unmarshal(plan, &windows) != nil {
		return time.Time{}
	}
	var at time.Time
	for _, w := range windows {
		if t, err := time.Parse(time.RFC3339, w.ResetsAt); err == nil && t.After(at) {
			at = t.UTC()
		}
	}
	return at
}

// HoldAccount keeps stop s for its account (its login, provider and
// connection: interrupted.AccountKey; interrupted.HoldStop) and returns the
// hold as kept. The holds it reads are read and written under their row
// locks, and those of one start under that start's lock too, so two server
// copies keep the same: a stop whose report names its provider takes in the
// hold of one connection its last save made for the same start, and a last
// save after that report makes none (#1763), in one transaction, so no
// connection either holds is free at any moment. In the same write it
// deletes holds freed more than interrupted.AccountKeep before s.Since.
func (db *DB) HoldAccount(ctx context.Context, s interrupted.AccountHold) (interrupted.AccountHold, error) {
	if s.Account == "" || s.Repo == "" || s.Since.IsZero() {
		return s, errors.New("store: an account hold needs an account, a repository and a time")
	}
	if s.Provider != "" && !usage.ValidProvider(strings.ToLower(s.Provider)) {
		return s, errors.New("store: an account hold's provider must be a short fixed-form name")
	}
	s.Repo = strings.ToLower(s.Repo)
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return s, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if s, err = lockStartHolds(ctx, tx, s); err != nil {
		return s, err
	}
	k := s.Key()
	others, err := sameStartHolds(ctx, tx, k, s.Start)
	if err != nil {
		return s, err
	}
	fresh, _ := interrupted.MergeStop(nil, s)
	tag, err := tx.Exec(ctx, `INSERT INTO account_holds (account, provider, connection, repo, start_id, since, resets_at, launchers)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (account, provider, connection) DO NOTHING`,
		k.Account, k.Provider, k.Connection, fresh.Repo, fresh.Start, fresh.Since.UTC(), nullTime(fresh.ResetsAt), notNil(fresh.Launchers))
	if err != nil {
		return s, err
	}
	var prev *interrupted.AccountHold
	if tag.RowsAffected() == 0 {
		// Held already (or another copy made it just now): merge under the
		// row's lock.
		p, err := scanAccountHold(tx.QueryRow(ctx, `SELECT `+accountHoldCols+` FROM account_holds
			WHERE account = $1 AND provider = $2 AND connection = $3 FOR UPDATE`, k.Account, k.Provider, k.Connection))
		if err != nil {
			return s, err
		}
		prev = &p
	}
	h, drop, changed := interrupted.HoldStop(prev, s, others)
	if !changed {
		if prev == nil {
			// A wider hold of the same start is there: the row just made goes.
			drop = []interrupted.AccountKey{k}
		} else {
			return h, tx.Commit(ctx)
		}
	} else if err := writeAccountHold(ctx, tx, h); err != nil {
		return s, err
	}
	for _, d := range drop {
		if _, err := tx.Exec(ctx, `DELETE FROM account_holds WHERE account = $1 AND provider = $2 AND connection = $3`,
			d.Account, d.Provider, d.Connection); err != nil {
			return s, err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM account_holds WHERE freed_at < $1`, s.Since.Add(-interrupted.AccountKeep).UTC()); err != nil {
		return s, err
	}
	return h, tx.Commit(ctx)
}

// accountStartLock takes the lock of one start's account holds, until the
// transaction ends.
const accountStartLock = `SELECT pg_advisory_xact_lock(hashtextextended('account_holds:' || $1 || ':' || $2, 0))`

// lockStartHolds takes the lock of s's start's holds (none when s names no
// start), and gives s, a stop of one connection, the provider a final
// report of the same start already named (#1763): the report came first
// and its hold may have been merged into its provider's hold of another
// start, so the last save read later holds that provider's account too,
// not a second hold of its own.
func lockStartHolds(ctx context.Context, tx pgx.Tx, s interrupted.AccountHold) (interrupted.AccountHold, error) {
	if s.Start == "" {
		return s, nil
	}
	if _, err := tx.Exec(ctx, accountStartLock, strings.ToLower(s.Account), strings.ToLower(s.Start)); err != nil {
		return s, err
	}
	if s.Connection == "" {
		return s, nil
	}
	rows, err := tx.Query(ctx, `SELECT provider FROM usage_reports
		WHERE lower(repo) = lower($1) AND start_id = $2 AND end_reason = 'plan_limit' AND kind <> 'snapshot'
			AND ignored_at IS NULL AND provider <> '' ORDER BY received_at, id LIMIT 10`, s.Repo, s.Start)
	if err != nil {
		return s, err
	}
	providers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return s, err
	}
	for _, p := range providers {
		if p = strings.ToLower(p); usage.ValidProvider(p) {
			s.Provider, s.Connection = p, ""
			break
		}
	}
	return s, nil
}

// sameStartHolds is, under their row locks, the holds of key's login made
// for start other than key's own (none when start is ""): the ones a stop
// of start may widen or be left to (interrupted.HoldStop). Taken after
// start's lock and before key's own row, in every call, so two stops never
// wait on each other.
func sameStartHolds(ctx context.Context, tx pgx.Tx, key interrupted.AccountKey, start string) ([]interrupted.AccountHold, error) {
	if start == "" {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `SELECT `+accountHoldCols+` FROM account_holds
		WHERE account = $1 AND lower(start_id) = lower($2) AND NOT (provider = $3 AND connection = $4)
		ORDER BY provider, connection FOR UPDATE`, key.Account, start, key.Provider, key.Connection)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []interrupted.AccountHold
	for rows.Next() {
		h, err := scanAccountHold(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// writeAccountHold saves h on its row (its AccountKey), which is there.
func writeAccountHold(ctx context.Context, tx pgx.Tx, h interrupted.AccountHold) error {
	answers, err := json.Marshal(notNilList(h.Answers))
	if err != nil {
		return err
	}
	k := h.Key()
	_, err = tx.Exec(ctx, `UPDATE account_holds SET repo = $4, start_id = $5, since = $6, resets_at = $7,
			tried_at = $8, freed_at = $9, answers = $10, launchers = $11 WHERE account = $1 AND provider = $2 AND connection = $3`,
		k.Account, k.Provider, k.Connection, h.Repo, h.Start, h.Since.UTC(), nullTime(h.ResetsAt), nullTime(h.TriedAt), nullTime(h.FreedAt),
		answers, notNil(h.Launchers))
	return err
}

// AccountHolds is the holds of accounts (any case) and those that keep one
// of launchers (interrupted.AccountHold.Launchers), in no order, at most
// maxAccountHolds.
func (db *DB) AccountHolds(ctx context.Context, accounts, launchers []string) ([]interrupted.AccountHold, error) {
	lower := make([]string, 0, len(accounts))
	for _, a := range accounts {
		if a != "" {
			lower = append(lower, strings.ToLower(a))
		}
	}
	if len(lower) == 0 && len(launchers) == 0 {
		return nil, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT `+accountHoldCols+` FROM account_holds WHERE account = ANY($1) OR launchers && $2::text[] LIMIT $3`,
		lower, notNil(launchers), maxAccountHolds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []interrupted.AccountHold
	for rows.Next() {
		h, err := scanAccountHold(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, h)
	}
	return out, rows.Err()
}

// TakeAccountTry records a try at now on account's hold since since, only
// while it is still held and its latest try is still prev (zero: none), in
// one statement: two server copies never both take the same try. It says
// whether this call took it. Swapping now and prev gives a try back (now
// zero: none was made).
func (db *DB) TakeAccountTry(ctx context.Context, account interrupted.AccountKey, since, prev, now time.Time) (bool, error) {
	k := keyOf(account)
	tag, err := db.pool.Exec(ctx, `UPDATE account_holds SET tried_at = $6
		WHERE account = $1 AND provider = $2 AND connection = $3 AND since = $4 AND freed_at IS NULL AND tried_at IS NOT DISTINCT FROM $5`,
		k.Account, k.Provider, k.Connection, since.UTC(), nullTime(prev), nullTime(now))
	return tag.RowsAffected() > 0, err
}

// FreeAccount frees account's hold since since at at, if it is still held,
// and says whether this call freed it.
func (db *DB) FreeAccount(ctx context.Context, account interrupted.AccountKey, since, at time.Time) (bool, error) {
	k := keyOf(account)
	tag, err := db.pool.Exec(ctx, `UPDATE account_holds SET freed_at = $5
		WHERE account = $1 AND provider = $2 AND connection = $3 AND since = $4 AND freed_at IS NULL`,
		k.Account, k.Provider, k.Connection, since.UTC(), at.UTC())
	return tag.RowsAffected() > 0, err
}

// keyOf is account in the case it is kept in.
func keyOf(account interrupted.AccountKey) interrupted.AccountKey {
	return interrupted.AccountHold{Account: account.Account, Provider: account.Provider, Connection: account.Connection}.Key()
}

// NoteAccountAnswer keeps a on account's hold since since
// (interrupted.AccountHold.WithAnswer: cleaned, the newest
// interrupted.MaxAnswers).
func (db *DB) NoteAccountAnswer(ctx context.Context, account interrupted.AccountKey, since time.Time, a interrupted.Answer) error {
	b, err := json.Marshal([]interrupted.Answer{interrupted.AccountHold{}.WithAnswer(a).Answers[0]})
	if err != nil {
		return err
	}
	k := keyOf(account)
	_, err = db.pool.Exec(ctx, `UPDATE account_holds SET answers = (
			SELECT coalesce(jsonb_agg(x.e ORDER BY x.n), '[]') FROM (
				SELECT e, n FROM jsonb_array_elements(answers || $5::jsonb) WITH ORDINALITY AS t(e, n)
				ORDER BY n DESC LIMIT $6) x)
		WHERE account = $1 AND provider = $2 AND connection = $3 AND since = $4`,
		k.Account, k.Provider, k.Connection, since.UTC(), b, interrupted.MaxAnswers)
	return err
}

// NoteAccountLaunchers adds ids to the launchers of account's hold since
// since (interrupted.AccountHold.WithLaunchers), under the row's lock.
func (db *DB) NoteAccountLaunchers(ctx context.Context, account interrupted.AccountKey, since time.Time, ids []string) error {
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	k := keyOf(account)
	h, err := scanAccountHold(tx.QueryRow(ctx, `SELECT `+accountHoldCols+` FROM account_holds
		WHERE account = $1 AND provider = $2 AND connection = $3 AND since = $4 FOR UPDATE`, k.Account, k.Provider, k.Connection, since.UTC()))
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	h, added := h.WithLaunchers(ids)
	if !added {
		return nil
	}
	if _, err := tx.Exec(ctx, `UPDATE account_holds SET launchers = $5 WHERE account = $1 AND provider = $2 AND connection = $3 AND since = $4`,
		k.Account, k.Provider, k.Connection, since.UTC(), h.Launchers); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// accountHoldCols are the columns scanAccountHold reads, in its order.
const accountHoldCols = `account, provider, connection, repo, start_id, since, resets_at, tried_at, freed_at, answers, launchers`

// scanAccountHold reads one row of accountHoldCols.
func scanAccountHold(row interface{ Scan(...any) error }) (interrupted.AccountHold, error) {
	var h interrupted.AccountHold
	var resets, tried, freed *time.Time
	var answers []byte
	if err := row.Scan(&h.Account, &h.Provider, &h.Connection, &h.Repo, &h.Start, &h.Since, &resets, &tried, &freed, &answers, &h.Launchers); err != nil {
		return h, err
	}
	h.Since = h.Since.UTC()
	for _, p := range []struct {
		from *time.Time
		to   *time.Time
	}{{resets, &h.ResetsAt}, {tried, &h.TriedAt}, {freed, &h.FreedAt}} {
		if p.from != nil {
			*p.to = p.from.UTC()
		}
	}
	if err := json.Unmarshal(answers, &h.Answers); err != nil {
		return h, err
	}
	return h, nil
}
