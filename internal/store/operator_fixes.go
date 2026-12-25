package store

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
)

// Fixes an operator may press (docs/design/operator/README.md, "What an
// operator may do"; #826; migration 0212_operator_fixes.sql). A fix is
// one of recovery's safe actions on one stuck thing. The rules are in
// internal/operator (FixState, MayRun, IsFix); this file only saves them,
// so every server copy shows the same fixes, a press asks once, and one
// copy runs each.

// Limits of what operator fixes keep.
const (
	// KeepOperatorFixes is how long an ended fix is kept.
	KeepOperatorFixes = 180 * 24 * time.Hour
	// OperatorFixRetake is how long a fix taken to run and never ended
	// (the server copy stopped) waits before another copy may take it.
	OperatorFixRetake = 10 * time.Minute
	// operatorFixesEndedMax is the most ended fixes one repository keeps:
	// past it, the oldest go, so a stuck thing that comes and goes all day
	// doesn't grow the table.
	operatorFixesEndedMax = 500
	// operatorFixesSyncMax is the most fixes one sync saves for a
	// repository; operatorFixesListMax the most OperatorFixes lists, and
	// operatorFixesTakeMax the most one take hands out.
	operatorFixesSyncMax = 200
	operatorFixesListMax = 200
	operatorFixesTakeMax = 50
)

// operatorFixesLock serializes the syncs of one repository across server
// copies, so two copies offering the same fix save it once.
const operatorFixesLock = `SELECT pg_advisory_xact_lock(hashtextextended('operator_fixes:' || $1, 0))`

// liveFixStates are the states the partial unique index holds once per
// repository, action and target.
var liveFixStates = []string{string(operator.FixOffered), string(operator.FixAsked), string(operator.FixSuggested)}

// operatorFixesStage deletes an owner's fixes with its data.
var operatorFixesStage = orgDeleteStage{table: "operator_fixes", match: `owner = $1`}

func init() { orgDeleteStages = append(orgDeleteStages, operatorFixesStage) }

// Errors of AskOperatorFix and EndOperatorFix: a call Mergepace's own code
// got wrong, so their words say what to send instead.
var (
	ErrOperatorFixWhy = errors.New("say why the fix is asked for: a reason is needed")
	ErrOperatorFixAsk = errors.New("a fix can only be asked to run or suggested to the workspace's admins")
	ErrOperatorFixEnd = errors.New("a fix can only end as done, refused or gone")
)

// OperatorFix is one saved fix.
type OperatorFix struct {
	ID     int64
	Owner  string
	Repo   string
	Action recovery.Action
	Target string
	// For is the stuck thing it is for.
	For   string
	State operator.FixState
	// Offered is when it was first offered; Seen when its stuck thing was
	// last seen.
	Offered, Seen time.Time
	// SuggestedBy, SuggestedWhy and SuggestedAt: who suggested it to the
	// workspace's admins; AskedBy, AskedWhy and AskedAt: who asked for it
	// to run. Zero when nobody did.
	SuggestedBy, SuggestedWhy string
	SuggestedAt               time.Time
	AskedBy, AskedWhy         string
	AskedAt                   time.Time
	// Taken is when a server copy took it to run; Ended when it ended,
	// with Result in words.
	Taken, Ended time.Time
	Result       string
}

// Candidate is the safe action f stands for.
func (f OperatorFix) Candidate() recovery.Candidate {
	return recovery.Candidate{Action: f.Action, Target: f.Target, For: f.For}
}

// SyncOperatorFixes saves the fixes repo has now: each of now that can be
// a fix (operator.IsFix: never ask_person) is offered, or, when it is live
// already, noted as seen at at. An offered or suggested fix not in now
// turns gone: its stuck thing moved on (#828). A suggestion nobody
// answered within operator.SuggestFor ends refused, saying so. One that
// was asked keeps its state and record until it ends (EndOperatorFix):
// Mergepace checks it again before it runs. Two server copies syncing at
// once save each fix once.
func (db *DB) SyncOperatorFixes(ctx context.Context, repo string, now []recovery.Candidate, at time.Time) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	owner := operatorOwner(repo)
	var actions, targets, fors []string
	seen := map[string]bool{}
	for _, c := range now {
		if !operator.IsFix(c) || len(actions) >= operatorFixesSyncMax {
			continue
		}
		target := cutText(c.Target, operatorTextMax)
		k := string(c.Action) + "|" + target
		if seen[k] {
			continue
		}
		seen[k] = true
		actions = append(actions, string(c.Action))
		targets = append(targets, target)
		fors = append(fors, cutText(c.For, operatorTextMax))
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, operatorFixesLock, repo); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO operator_fixes (owner, repo, action, target, for_ref, state, offered, seen)
			SELECT $1, $2, a, t, f, $6, $7, $7 FROM unnest($3::text[], $4::text[], $5::text[]) AS n(a, t, f)
			ON CONFLICT (repo, action, target) WHERE state IN ('offered', 'asked', 'suggested')
			DO UPDATE SET seen = GREATEST(operator_fixes.seen, EXCLUDED.seen), for_ref = EXCLUDED.for_ref`,
			owner, repo, actions, targets, fors, string(operator.FixOffered), at); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE operator_fixes SET state = $2, ended = $3
			WHERE repo = $1 AND state = ANY($4::text[])
			AND NOT EXISTS (SELECT 1 FROM unnest($5::text[], $6::text[]) AS n(a, t) WHERE n.a = action AND n.t = target)`,
			repo, string(operator.FixGone), at, []string{string(operator.FixOffered), string(operator.FixSuggested)}, actions, targets); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE operator_fixes SET state = $2, ended = $3, result = $4
			WHERE repo = $1 AND state = $5 AND (suggested_at IS NULL OR suggested_at <= $6)`,
			repo, string(operator.FixRefused), at, operator.Unanswered, string(operator.FixSuggested), at.Add(-operator.SuggestFor)); err != nil {
			return err
		}
		return cleanOperatorFixes(ctx, tx, repo, at)
	})
}

// cleanOperatorFixes is the clean-up's bounded share on a sync: ended
// fixes over KeepOperatorFixes old (anyone's, at most operatorCleanMax),
// and repo's ended ones past the newest operatorFixesEndedMax.
func cleanOperatorFixes(ctx context.Context, tx pgx.Tx, repo string, at time.Time) error {
	if _, err := tx.Exec(ctx, `DELETE FROM operator_fixes WHERE ctid IN (SELECT ctid FROM operator_fixes
		WHERE ended IS NOT NULL AND ended < $1 LIMIT $2)`, at.Add(-KeepOperatorFixes), operatorCleanMax); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM operator_fixes WHERE id IN (SELECT id FROM operator_fixes
		WHERE repo = $1 AND ended IS NOT NULL ORDER BY ended DESC, id DESC OFFSET $2 LIMIT $3)`,
		repo, operatorFixesEndedMax, operatorCleanMax)
	return err
}

const operatorFixColumns = `id, owner, repo, action, target, for_ref, state, offered, seen,
	suggested_by, suggested_why, suggested_at, asked_by, asked_why, asked_at, taken, ended, result`

func scanOperatorFix(row pgx.CollectableRow) (OperatorFix, error) {
	var f OperatorFix
	var action, state string
	var suggestedAt, askedAt, taken, ended *time.Time
	if err := row.Scan(&f.ID, &f.Owner, &f.Repo, &action, &f.Target, &f.For, &state, &f.Offered, &f.Seen,
		&f.SuggestedBy, &f.SuggestedWhy, &suggestedAt, &f.AskedBy, &f.AskedWhy, &askedAt, &taken, &ended, &f.Result); err != nil {
		return f, err
	}
	f.Action, f.State = recovery.Action(action), operator.FixState(state)
	f.SuggestedAt, f.AskedAt, f.Taken, f.Ended = timeOrZero(suggestedAt), timeOrZero(askedAt), timeOrZero(taken), timeOrZero(ended)
	return f, nil
}

// OperatorFixes lists owner's fixes: the live ones first, then the ended
// ones, newest first within each, at most operatorFixesListMax.
func (db *DB) OperatorFixes(ctx context.Context, owner string) ([]OperatorFix, error) {
	owner = strings.ToLower(strings.TrimSpace(owner))
	rows, err := db.pool.Query(ctx, `SELECT `+operatorFixColumns+` FROM operator_fixes WHERE owner = $1
		ORDER BY (ended IS NULL) DESC, id DESC LIMIT $2`, owner, operatorFixesListMax)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanOperatorFix)
}

// AskOperatorFix records a press on fix id: to is operator.FixAsked (run
// it on the repository's next dispatcher run) or operator.FixSuggested
// (suggest it to the workspace's admins), by a person (by, their login)
// for why. Whether the workspace lets it run (operator.MayRun) is the
// caller's to check. asked is false when the fix can't move to to
// (operator.FixState.MayAsk: already asked, ended, or unknown), so two
// people or server copies pressing it ask once.
func (db *DB) AskOperatorFix(ctx context.Context, id int64, to operator.FixState, by, why string, at time.Time) (asked bool, err error) {
	by, why = strings.TrimSpace(by), strings.TrimSpace(why)
	switch {
	case to != operator.FixAsked && to != operator.FixSuggested:
		return false, ErrOperatorFixAsk
	case by == "":
		return false, ErrOperatorWho
	case why == "":
		return false, ErrOperatorFixWhy
	}
	var from []string
	for _, s := range liveFixStates {
		if operator.FixState(s).MayAsk(to) {
			from = append(from, s)
		}
	}
	set := `asked_by = $3, asked_why = $4, asked_at = $5`
	if to == operator.FixSuggested {
		set = `suggested_by = $3, suggested_why = $4, suggested_at = $5`
	}
	tag, err := db.pool.Exec(ctx, `UPDATE operator_fixes SET state = $2, `+set+` WHERE id = $1 AND state = ANY($6::text[])`,
		id, string(to), cutText(by, operatorTextMax), cutText(why, operatorWhyMax), at, from)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// TakeOperatorFixes hands repo's asked fixes to this server copy to run,
// oldest first, at most operatorFixesTakeMax: each one no copy holds, or
// that a copy took over OperatorFixRetake ago and never ended (it
// stopped). Two copies taking at once never get the same fix. Taken times
// are the database's clock, so every copy measures the wait alike.
func (db *DB) TakeOperatorFixes(ctx context.Context, repo string) ([]OperatorFix, error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	rows, err := db.pool.Query(ctx, `UPDATE operator_fixes SET taken = now() WHERE id IN (
			SELECT id FROM operator_fixes WHERE repo = $1 AND state = $2
			AND (taken IS NULL OR taken <= now() - make_interval(secs => $3))
			ORDER BY id LIMIT $4 FOR UPDATE SKIP LOCKED)
		AND state = $2 AND (taken IS NULL OR taken <= now() - make_interval(secs => $3))
		RETURNING `+operatorFixColumns,
		repo, string(operator.FixAsked), OperatorFixRetake.Seconds(), operatorFixesTakeMax)
	if err != nil {
		return nil, err
	}
	fixes, err := pgx.CollectRows(rows, scanOperatorFix)
	if err != nil {
		return nil, err
	}
	// RETURNING keeps no order: oldest first, as asked.
	slices.SortFunc(fixes, func(a, b OperatorFix) int { return cmp.Compare(a.ID, b.ID) })
	return fixes, nil
}

// EndOperatorFix ends live fix id at at as state (done, refused or gone),
// with result in words. Only a fix that was asked to run can be done; a
// suggested one may also be refused or gone. Any other fix (offered,
// ended already, or unknown) is left as it is.
func (db *DB) EndOperatorFix(ctx context.Context, id int64, state operator.FixState, result string, at time.Time) error {
	if !state.Ends() {
		return ErrOperatorFixEnd
	}
	from := []string{string(operator.FixAsked), string(operator.FixSuggested)}
	if state == operator.FixDone {
		from = from[:1]
	}
	_, err := db.pool.Exec(ctx, `UPDATE operator_fixes SET state = $2, ended = $3, result = $4 WHERE id = $1 AND state = ANY($5::text[])`,
		id, string(state), at, cutText(result, operatorWhyMax), from)
	return err
}
