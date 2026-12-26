package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/operator"
)

// Operator cases and the operator's log (docs/design/operator/README.md,
// "What becomes a case", "What is kept"; #734; migration
// 0206_operator_cases.sql). The rules for what is due are in
// internal/operator; this file only saves them, so a restart or another
// server copy never opens a case twice.

// Limits of what operator cases keep.
const (
	// KeepOperatorCases is how long a closed case is kept.
	KeepOperatorCases = 180 * 24 * time.Hour
	// KeepOperatorLog is how long a line of the operator's log is kept,
	// like the settings log.
	KeepOperatorLog = 400 * 24 * time.Hour
	// OperatorReopenWithin: a stuck-work case Mergepace closed ("It moved
	// again") is opened again when the same thing is stuck again within
	// this time; later, it is a new case.
	OperatorReopenWithin = time.Hour
	// OperatorMovedWhy is why Mergepace closes a stuck-work case.
	OperatorMovedWhy = "It moved again"
	// operatorTextMax is the most bytes of a cause, title, version, who or
	// what kept; operatorWhyMax of a reason.
	operatorTextMax = 300
	operatorWhyMax  = 2000
	// operatorPlacesMax is the most places one case keeps.
	operatorPlacesMax = 200
	// operatorListMax is the most cases or log lines one page lists;
	// operatorTimesMax the most times OperatorCaseTimes gives.
	operatorListMax  = 100
	operatorTimesMax = 500
	// operatorCleanMax is the most old rows a clean-up on a write deletes.
	operatorCleanMax = 500
)

// operatorCasesLock serializes the case writes of one owner across server
// copies, so two copies saving the same thing make one case.
const operatorCasesLock = `SELECT pg_advisory_xact_lock(hashtextextended('operator_cases:' || $1, 0))`

// operatorStages delete an owner's cases and places with its data, and take
// its name out of the operator's log, which keeps the action ("a deleted
// workspace"). Added after the stages already listed.
var operatorStages = []orgDeleteStage{
	{table: "operator_case_places", match: `case_id IN (SELECT id FROM operator_cases WHERE owner = $1)`},
	{table: "operator_cases", match: `owner = $1`},
	{table: "operator_log", cancel: `UPDATE operator_log SET owner = '', owner_gone = $2 WHERE owner = $1 AND $3::text IS NOT NULL`},
}

func init() { orgDeleteStages = append(orgDeleteStages, operatorStages...) }

// ErrOperatorWho is CloseOperatorCase's error for a close with nobody
// named: only Mergepace itself closes without a name.
var ErrOperatorWho = errors.New("say who closes the case: a person's login")

// OperatorCase is one saved case.
type OperatorCase struct {
	ID     int64
	Owner  string
	Source operator.Source
	Cause  string
	Title  string
	Opened time.Time
	// LastSeen is when the cause was last seen; Closed is zero while open.
	LastSeen time.Time
	Closed   time.Time
	// Version is the server's version the cause was last seen on.
	Version string
	// ClosedBy is who closed it, "" when Mergepace did; ClosedWhy in words.
	ClosedBy  string
	ClosedWhy string
	Places    []OperatorPlace
}

// Open reports whether c hasn't ended.
func (c OperatorCase) Open() bool { return c.Closed.IsZero() }

// OperatorPlace is where a stuck-work case's cause is stuck.
type OperatorPlace struct {
	Repo, Ref string
	Since     time.Time
}

// OperatorCaseTime is when a case opened, and from which source.
type OperatorCaseTime struct {
	Source operator.Source
	Opened time.Time
}

// OperatorAct is one line of the operator's log. Owner is "" for the
// server's own, and once that owner's data was deleted (OwnerGone).
type OperatorAct struct {
	ID    int64
	At    time.Time
	By    string
	Owner string
	What  string
	Why   string
	Case  int64
	// OwnerGone: the owner's data was deleted ("a deleted workspace").
	OwnerGone bool
}

// operatorOwner is the owner of repo: the part before the slash, in lower
// case.
func operatorOwner(repo string) string {
	owner, _, _ := strings.Cut(strings.ToLower(strings.TrimSpace(repo)), "/")
	return owner
}

// SyncStuckCases saves repo's stuck work that is due to become a case
// (operator.StuckDue). still holds every kind still stuck in repo, due or
// not. Each due kind joins its owner's open case of that kind, as a place,
// or opens one: the case Mergepace closed within OperatorReopenWithin, else
// a new one, unless a person closed the last one and every due thing is
// the same as then (same ref, same since: it never moved). Places of a kind
// no longer in still go, and an open case left with none closes ("It moved
// again"). opened are the cases this call opened: one server copy alone is
// told, as the owner's writes take turns.
func (db *DB) SyncStuckCases(ctx context.Context, repo string, due []operator.Found, still map[string]bool, now time.Time) (opened []int64, err error) {
	repo = strings.ToLower(strings.TrimSpace(repo))
	owner := operatorOwner(repo)
	byKind := map[string][]operator.Found{}
	var kinds []string
	for _, f := range due {
		if _, ok := byKind[f.Kind]; !ok {
			kinds = append(kinds, f.Kind)
		}
		byKind[f.Kind] = append(byKind[f.Kind], f)
	}
	stillKinds := make([]string, 0, len(still))
	for k, ok := range still {
		if ok {
			stillKinds = append(stillKinds, k)
		}
	}
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		opened = nil
		if _, err := tx.Exec(ctx, operatorCasesLock, owner); err != nil {
			return err
		}
		for _, kind := range kinds {
			id, isNew, err := stuckCaseFor(ctx, tx, owner, repo, kind, byKind[kind], now)
			if err != nil {
				return err
			}
			if id == 0 {
				continue
			}
			if isNew {
				opened = append(opened, id)
			}
			if err := addPlaces(ctx, tx, id, repo, byKind[kind], now); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `DELETE FROM operator_case_places p USING operator_cases c
			WHERE p.case_id = c.id AND c.owner = $1 AND c.source = $2 AND p.repo = $3 AND NOT (c.cause = ANY($4::text[]))`,
			owner, string(operator.Stuck), repo, stillKinds); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE operator_cases c SET closed = $3, closed_by = '', closed_why = $4
			WHERE c.owner = $1 AND c.source = $2 AND c.closed IS NULL
			AND NOT EXISTS (SELECT 1 FROM operator_case_places p WHERE p.case_id = c.id)`,
			owner, string(operator.Stuck), now, OperatorMovedWhy)
		return err
	})
	if err != nil {
		return nil, err
	}
	if len(opened) > 0 {
		err = db.cleanOperatorSome(ctx, now)
	}
	return opened, err
}

// stuckCaseFor finds or opens the case of kind for found, in tx under the
// owner's lock: id 0 when none is to open (a person closed it and nothing
// moved). isNew reports a case this call opened or opened again.
func stuckCaseFor(ctx context.Context, tx pgx.Tx, owner, repo, kind string, found []operator.Found, now time.Time) (id int64, isNew bool, err error) {
	kind = cutText(kind, operatorTextMax)
	var closed *time.Time
	var closedBy string
	err = tx.QueryRow(ctx, `SELECT id, closed, closed_by FROM operator_cases WHERE owner = $1 AND source = $2 AND cause = $3
		ORDER BY closed DESC NULLS FIRST, id DESC LIMIT 1`, owner, string(operator.Stuck), kind).Scan(&id, &closed, &closedBy)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		id = 0
	case err != nil:
		return 0, false, err
	case closed == nil:
		_, err = tx.Exec(ctx, `UPDATE operator_cases SET last_seen = GREATEST(last_seen, $2) WHERE id = $1`, id, now)
		return id, false, err
	case closedBy == "" && now.Sub(*closed) <= OperatorReopenWithin:
		_, err = tx.Exec(ctx, `UPDATE operator_cases SET closed = NULL, closed_by = '', closed_why = '', last_seen = $2 WHERE id = $1`, id, now)
		return id, true, err
	case closedBy != "":
		same, err := neverMoved(ctx, tx, id, repo, found)
		if err != nil || same {
			return 0, false, err
		}
	}
	err = tx.QueryRow(ctx, `INSERT INTO operator_cases (owner, source, cause, opened, last_seen) VALUES ($1, $2, $3, $4, $4)
		RETURNING id`, owner, string(operator.Stuck), kind, now).Scan(&id)
	return id, err == nil, err
}

// neverMoved reports whether every one of found is still a place of case
// id, with the same since: the same thing a person closed the case on.
func neverMoved(ctx context.Context, tx pgx.Tx, id int64, repo string, found []operator.Found) (bool, error) {
	for _, f := range found {
		var since time.Time
		err := tx.QueryRow(ctx, `SELECT since FROM operator_case_places WHERE case_id = $1 AND repo = $2 AND ref = $3`,
			id, repo, cutText(f.Ref, operatorTextMax)).Scan(&since)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if !since.Equal(f.Since.Truncate(time.Microsecond)) {
			return false, nil
		}
	}
	return true, nil
}

// addPlaces saves found as places of case id in repo, at most
// operatorPlacesMax a case, and notes the case as seen.
func addPlaces(ctx context.Context, tx pgx.Tx, id int64, repo string, found []operator.Found, now time.Time) error {
	for _, f := range found {
		if _, err := tx.Exec(ctx, `INSERT INTO operator_case_places (case_id, repo, ref, since)
			SELECT $1, $2, $3, $4 WHERE (SELECT count(*) FROM operator_case_places WHERE case_id = $1) < $5
			ON CONFLICT (case_id, repo, ref) DO UPDATE SET since = EXCLUDED.since`,
			id, repo, cutText(f.Ref, operatorTextMax), f.Since, operatorPlacesMax); err != nil {
			return err
		}
	}
	return nil
}

// SawServerError saves a server error of kind key (internal/problems): it
// joins the server's open case for key, noting when and on which version
// it was last seen, or opens one with title (opened true: one server copy
// alone is told).
func (db *DB) SawServerError(ctx context.Context, key, title, version string, now time.Time) (id int64, opened bool, err error) {
	key, title, version = cutText(key, operatorTextMax), cutText(title, operatorTextMax), cutText(version, operatorTextMax)
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		opened = false
		if _, err := tx.Exec(ctx, operatorCasesLock, ""); err != nil {
			return err
		}
		err := tx.QueryRow(ctx, `UPDATE operator_cases SET last_seen = GREATEST(last_seen, $3), version = $4,
			title = CASE WHEN cause = $5 THEN $6 ELSE title END
			WHERE owner = '' AND source = $1 AND cause = $2 AND closed IS NULL RETURNING id`,
			string(operator.Error), key, now, version, operator.ConnCause, title).Scan(&id)
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		opened = true
		return tx.QueryRow(ctx, `INSERT INTO operator_cases (owner, source, cause, title, opened, last_seen, version)
			VALUES ('', $1, $2, $3, $4, $4, $5) RETURNING id`, string(operator.Error), key, title, now, version).Scan(&id)
	})
	if err != nil {
		return 0, false, err
	}
	if opened {
		err = db.cleanOperatorSome(ctx, now)
	}
	return id, opened, err
}

const operatorCaseColumns = `id, owner, source, cause, title, opened, last_seen, closed, version, closed_by, closed_why`

func scanOperatorCase(row pgx.CollectableRow) (OperatorCase, error) {
	var c OperatorCase
	var source string
	var closed *time.Time
	if err := row.Scan(&c.ID, &c.Owner, &source, &c.Cause, &c.Title, &c.Opened, &c.LastSeen, &closed, &c.Version, &c.ClosedBy, &c.ClosedWhy); err != nil {
		return c, err
	}
	c.Source = operator.Source(source)
	if closed != nil {
		c.Closed = *closed
	}
	return c, nil
}

// OperatorCases lists the open cases (open true) or the closed ones,
// newest first, with their places: those with an ID below before (0 for
// the newest), at most limit (1 to 100).
func (db *DB) OperatorCases(ctx context.Context, open bool, before int64, limit int) ([]OperatorCase, error) {
	if limit <= 0 || limit > operatorListMax {
		limit = operatorListMax
	}
	where := `closed IS NOT NULL`
	if open {
		where = `closed IS NULL`
	}
	rows, err := db.pool.Query(ctx, `SELECT `+operatorCaseColumns+` FROM operator_cases WHERE `+where+`
		AND ($1::bigint <= 0 OR id < $1) ORDER BY id DESC LIMIT $2`, before, limit)
	if err != nil {
		return nil, err
	}
	cases, err := pgx.CollectRows(rows, scanOperatorCase)
	if err != nil {
		return nil, err
	}
	return cases, db.operatorPlaces(ctx, cases)
}

// OperatorCaseOf is case id with its places; found is false for none.
func (db *DB) OperatorCaseOf(ctx context.Context, id int64) (c OperatorCase, found bool, err error) {
	rows, err := db.pool.Query(ctx, `SELECT `+operatorCaseColumns+` FROM operator_cases WHERE id = $1`, id)
	if err != nil {
		return c, false, err
	}
	cases, err := pgx.CollectRows(rows, scanOperatorCase)
	if err != nil || len(cases) == 0 {
		return c, false, err
	}
	if err := db.operatorPlaces(ctx, cases); err != nil {
		return c, false, err
	}
	return cases[0], true, nil
}

// operatorPlaces fills in the places of cases, by repository and ref.
func (db *DB) operatorPlaces(ctx context.Context, cases []OperatorCase) error {
	if len(cases) == 0 {
		return nil
	}
	ids := make([]int64, len(cases))
	at := make(map[int64]int, len(cases))
	for i, c := range cases {
		ids[i], at[c.ID] = c.ID, i
	}
	rows, err := db.pool.Query(ctx, `SELECT case_id, repo, ref, since FROM operator_case_places WHERE case_id = ANY($1)
		ORDER BY case_id, repo, ref`, ids)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var p OperatorPlace
		if err := rows.Scan(&id, &p.Repo, &p.Ref, &p.Since); err != nil {
			return err
		}
		cases[at[id]].Places = append(cases[at[id]].Places, p)
	}
	return rows.Err()
}

// OperatorCaseTimes are when the cases opened at or after from opened, and
// their source, oldest first: at most 500 (the newest).
func (db *DB) OperatorCaseTimes(ctx context.Context, from time.Time) ([]OperatorCaseTime, error) {
	rows, err := db.pool.Query(ctx, `SELECT source, opened FROM (SELECT source, opened, id FROM operator_cases WHERE opened >= $1
		ORDER BY opened DESC, id DESC LIMIT $2) t ORDER BY opened, id`, from, operatorTimesMax)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OperatorCaseTime, error) {
		var t OperatorCaseTime
		var source string
		err := row.Scan(&source, &t.Opened)
		t.Source = operator.Source(source)
		return t, err
	})
}

// CloseOperatorCase closes open case id, by a person (by, their login) for
// why. closed is false for a case that is closed already or unknown. A
// stuck-work case keeps its places until they move, so it isn't opened
// again while the same thing never moved.
func (db *DB) CloseOperatorCase(ctx context.Context, id int64, by, why string, now time.Time) (closed bool, err error) {
	by = strings.TrimSpace(by)
	if by == "" {
		return false, ErrOperatorWho
	}
	tag, err := db.pool.Exec(ctx, `UPDATE operator_cases SET closed = $2, closed_by = $3, closed_why = $4 WHERE id = $1 AND closed IS NULL`,
		id, now, cutText(by, operatorTextMax), cutText(why, operatorWhyMax))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}

// LogOperatorAct saves act in the operator's log (its ID and OwnerGone are
// ignored) and returns its ID. Owner is kept in lower case.
func (db *DB) LogOperatorAct(ctx context.Context, act OperatorAct) (int64, error) {
	var id int64
	err := db.pool.QueryRow(ctx, `INSERT INTO operator_log (at, by_login, owner, what, why, case_id) VALUES ($1, $2, $3, $4, $5, $6) RETURNING id`,
		act.At, cutText(act.By, operatorTextMax), cutText(strings.ToLower(strings.TrimSpace(act.Owner)), operatorTextMax),
		cutText(act.What, operatorTextMax), cutText(act.Why, operatorWhyMax), act.Case).Scan(&id)
	if err != nil {
		return 0, err
	}
	return id, db.cleanOperatorSome(ctx, act.At)
}

// OperatorLog lists the operator's log, newest first: the lines with an ID
// below before (0 for the newest), at most limit (1 to 100).
func (db *DB) OperatorLog(ctx context.Context, before int64, limit int) ([]OperatorAct, error) {
	if limit <= 0 || limit > operatorListMax {
		limit = operatorListMax
	}
	return db.queryOperatorLog(ctx, `WHERE $1::bigint <= 0 OR id < $1 ORDER BY id DESC LIMIT $2`, before, limit)
}

// queryOperatorLog reads log lines with the given WHERE/ORDER/LIMIT tail.
func (db *DB) queryOperatorLog(ctx context.Context, tail string, args ...any) ([]OperatorAct, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, at, by_login, owner, what, why, case_id, owner_gone IS NOT NULL FROM operator_log `+tail, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (OperatorAct, error) {
		var a OperatorAct
		err := row.Scan(&a.ID, &a.At, &a.By, &a.Owner, &a.What, &a.Why, &a.Case, &a.OwnerGone)
		return a, err
	})
}

// operatorCleanSQL drops cases closed over KeepOperatorCases ago (their
// places go with them) and log lines older than KeepOperatorLog.
var operatorCleanSQL = []struct {
	table, where string
	keep         time.Duration
}{
	{"operator_cases", "closed IS NOT NULL AND closed < $1", KeepOperatorCases},
	{"operator_log", "at < $1", KeepOperatorLog},
}

// CleanOperatorCases is the clean-up of old cases and log lines: every
// one past its time, in batches. Two copies running it at once delete
// each row once.
func (db *DB) CleanOperatorCases(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	for _, c := range operatorCleanSQL {
		got, err := db.deleteBatched(ctx, c.table, c.where, now.Add(-c.keep))
		n += got
		if err != nil {
			return n, err
		}
	}
	return n, nil
}

// cleanOperatorSome is the clean-up's bounded share on a write (a case
// opened, a log line saved): at most operatorCleanMax old rows of each.
func (db *DB) cleanOperatorSome(ctx context.Context, now time.Time) error {
	for _, c := range operatorCleanSQL {
		if _, err := db.pool.Exec(ctx, `DELETE FROM `+c.table+` WHERE ctid IN (SELECT ctid FROM `+c.table+` WHERE `+c.where+` LIMIT $2)`,
			now.Add(-c.keep), operatorCleanMax); err != nil {
			return err
		}
	}
	return nil
}

// OpenErrorCases lists the server's open error cases, for the job that
// closes the ones that are over (operator.CloseQuietErrors). At most
// operatorErrorsMax come back; the rest are met at the next look.
func (db *DB) OpenErrorCases(ctx context.Context) ([]operator.ErrorCase, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, last_seen, version FROM operator_cases
		WHERE owner = '' AND source = $1 AND cause <> $3 AND closed IS NULL ORDER BY last_seen LIMIT $2`, string(operator.Error), operatorErrorsMax, operator.ConnCause)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (c operator.ErrorCase, err error) {
		return c, r.Scan(&c.ID, &c.LastSeen, &c.Version)
	})
}

// operatorErrorsMax bounds one look at the open error cases: the oldest
// seen come first, and they are the ones that can be over.
const operatorErrorsMax = 500

// CloseErrorCase closes open error case id for Mergepace itself (no
// person: closed_by stays empty), saying why. closed is false for a case
// that is closed already, not an error one, or unknown.
func (db *DB) CloseErrorCase(ctx context.Context, id int64, why string, now time.Time) (closed bool, err error) {
	tag, err := db.pool.Exec(ctx, `UPDATE operator_cases SET closed = $2, closed_by = '', closed_why = $3
		WHERE id = $1 AND owner = '' AND source = $4 AND closed IS NULL`, id, now, cutText(why, operatorWhyMax), string(operator.Error))
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
