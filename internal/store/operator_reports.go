package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/operator"
)

// Reports people send with "Report a problem" (docs/design/operator/README.md,
// "Report a problem", "What is kept"; #860; migration
// 0213_operator_reports.sql). A report is an operator case with source
// operator.Report and a cause of its own, so each report is its own case.
// Its text is outside text: saved as data, never logged, never put in an
// error. A person reads and answers only their own reports: someone
// else's answers as one that doesn't exist (ErrNoReport).

// Limits of what a report keeps.
const (
	// reportMessagesMax is the most messages a report shows: the newest.
	reportMessagesMax = 500
)

// reportsLock serializes the sends of one person across server copies, so
// the day's limits hold however many copies take their sends.
const reportsLock = `SELECT pg_advisory_xact_lock(hashtextextended('operator_reports:' || $1::bigint::text, 0))`

// Errors of the report calls. Neither names the report or quotes its text.
var (
	// ErrNoReport: no such report, or not the person's own.
	ErrNoReport = errors.New("there is no such report: open your reports and pick one from the list")
	// ErrReportWho: a report or a message with nobody named, a call
	// Mergepace's own code got wrong.
	ErrReportWho = errors.New("say who sends it: a person's code host user ID and login, or the team member's login")
	// ErrReportMoved: a team message written after the report's newest
	// message was another one (NewReportMessage.After): a second press of
	// the same answer, or someone else wrote in between. Nothing was added.
	ErrReportMoved = errors.New("the report has a newer message: read it again, then answer")
)

// SavedReport is a saved report, with its messages when read one at a time
// (ReportFor, ReportOfCase).
type SavedReport struct {
	operator.ReportFacts
	Case               int64
	Happened, Expected string
	Sent               time.Time
	// Closed is zero while open; ClosedWhy says why it closed.
	Closed    time.Time
	ClosedWhy string
	// Turn is whose turn it is, from the last message.
	Turn     operator.Turn
	Messages []ReportMessage
}

// Open reports whether r hasn't ended.
func (r SavedReport) Open() bool { return r.Closed.IsZero() }

// ReportMessage is one message on a report: from its sender, or from the
// team (By, who wrote it).
type ReportMessage struct {
	ID       int64
	FromTeam bool
	By       string
	Text     string
	At       time.Time
}

// SaveReport saves a report r sends: what happened and what they expected
// (checked as operator.CheckReport says). It opens a case of its own and
// returns its ID. Past operator.ReportsADay in the last day, it refuses
// with *operator.TooMany, also when the sends come through several server
// copies.
func (db *DB) SaveReport(ctx context.Context, r operator.ReportFacts, happened, expected string, now time.Time) (int64, error) {
	if r.PersonID <= 0 || strings.TrimSpace(r.Login) == "" {
		return 0, ErrReportWho
	}
	if err := operator.CheckReport(happened, expected); err != nil {
		return 0, err
	}
	names := make([]string, 0, min(len(r.Names), operator.NamesMax))
	for _, n := range r.Names {
		if n = strings.TrimSpace(n); n != "" && len(names) < operator.NamesMax {
			names = append(names, cutText(n, operatorTextMax))
		}
	}
	var id int64
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, reportsLock, r.PersonID); err != nil {
			return err
		}
		if err := underDayLimit(ctx, tx, `SELECT sent FROM operator_reports WHERE person = $1 AND sent > $2`,
			r.PersonID, operator.ReportsADay, false, now); err != nil {
			return err
		}
		owner := cutText(strings.ToLower(strings.TrimSpace(r.Owner)), operatorTextMax)
		if err := tx.QueryRow(ctx, `INSERT INTO operator_cases (id, owner, source, cause, opened, last_seen, version)
			SELECT n, $1, $2, 'report:' || n, $3, $3, $4 FROM (SELECT nextval(pg_get_serial_sequence('operator_cases', 'id')) AS n) s
			RETURNING id`, owner, string(operator.Report), now, cutText(r.Version, operatorTextMax)).Scan(&id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO operator_reports (case_id, person, login, owner, route, version, names, happened, expected, sent)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`,
			id, r.PersonID, cutText(strings.TrimSpace(r.Login), operatorTextMax), owner, cutText(r.Route, operatorTextMax),
			cutText(r.Version, operatorTextMax), names, strings.TrimSpace(happened), strings.TrimSpace(expected), now)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, db.cleanOperatorSome(ctx, now)
}

// underDayLimit reads, in tx, the times of the sends query finds for key
// in the day before now, and refuses with *operator.TooMany when max were
// sent already.
func underDayLimit(ctx context.Context, tx pgx.Tx, query string, key int64, max int, message bool, now time.Time) error {
	rows, err := tx.Query(ctx, query, key, now.Add(-operator.SendDay))
	if err != nil {
		return err
	}
	sent, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return err
	}
	if again, ok := operator.SendAgain(sent, max, now); !ok {
		return &operator.TooMany{Message: message, Again: again}
	}
	return nil
}

// reportColumns are a report's columns with its case's, from operator_reports
// r joined with operator_cases c, and the last message's sender (from_team,
// NULL for none) for the turn.
const reportColumns = `r.case_id, r.person, r.login, r.owner, r.route, r.version, r.names, r.happened, r.expected, r.sent,
	c.closed, c.closed_why,
	(SELECT m.from_team FROM operator_report_messages m WHERE m.case_id = r.case_id ORDER BY m.id DESC LIMIT 1)
	FROM operator_reports r JOIN operator_cases c ON c.id = r.case_id`

func scanReport(row pgx.CollectableRow) (SavedReport, error) {
	var r SavedReport
	var closed *time.Time
	var lastFromTeam *bool
	if err := row.Scan(&r.Case, &r.PersonID, &r.Login, &r.Owner, &r.Route, &r.Version, &r.Names, &r.Happened, &r.Expected, &r.Sent,
		&closed, &r.ClosedWhy, &lastFromTeam); err != nil {
		return r, err
	}
	if closed != nil {
		r.Closed = *closed
	}
	r.Turn = operator.TurnAfter(lastFromTeam != nil && *lastFromTeam)
	return r, nil
}

// ReportsOf lists person's reports, newest first, without their messages:
// those with a case ID below before (0 for the newest), at most limit (1
// to 100).
func (db *DB) ReportsOf(ctx context.Context, person int64, before int64, limit int) ([]SavedReport, error) {
	if limit <= 0 || limit > operatorListMax {
		limit = operatorListMax
	}
	rows, err := db.pool.Query(ctx, `SELECT `+reportColumns+` WHERE r.person = $1 AND ($2::bigint <= 0 OR r.case_id < $2)
		ORDER BY r.case_id DESC LIMIT $3`, person, before, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanReport)
}

// ReportFor is person's report on case caseID, with its messages. found is
// false when there is none, and when it is someone else's. A message from
// the team has no By here: the person sees it as from Mergepace's team,
// never with who in the team wrote it.
func (db *DB) ReportFor(ctx context.Context, person, caseID int64) (r SavedReport, found bool, err error) {
	if person <= 0 {
		return r, false, nil
	}
	r, found, err = db.reportWhere(ctx, `r.case_id = $1 AND r.person = $2`, caseID, person)
	for i := range r.Messages {
		if r.Messages[i].FromTeam {
			r.Messages[i].By = ""
		}
	}
	return r, found, err
}

// ReportTurns is whose turn it is on each report among cases, by case ID;
// a case that is no report isn't in it. At most operatorListMax cases are
// read, the first ones given.
func (db *DB) ReportTurns(ctx context.Context, cases []int64) (map[int64]operator.Turn, error) {
	cases = cases[:min(len(cases), operatorListMax)]
	out := make(map[int64]operator.Turn, len(cases))
	if len(cases) == 0 {
		return out, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT r.case_id,
		(SELECT m.from_team FROM operator_report_messages m WHERE m.case_id = r.case_id ORDER BY m.id DESC LIMIT 1)
		FROM operator_reports r WHERE r.case_id = ANY($1)`, cases)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var lastFromTeam *bool
		if err := rows.Scan(&id, &lastFromTeam); err != nil {
			return nil, err
		}
		out[id] = operator.TurnAfter(lastFromTeam != nil && *lastFromTeam)
	}
	return out, rows.Err()
}

// ReportOfCase is the report on case caseID, with its messages, for the
// team. found is false when the case is no report.
func (db *DB) ReportOfCase(ctx context.Context, caseID int64) (r SavedReport, found bool, err error) {
	return db.reportWhere(ctx, `r.case_id = $1`, caseID)
}

func (db *DB) reportWhere(ctx context.Context, where string, args ...any) (r SavedReport, found bool, err error) {
	rows, err := db.pool.Query(ctx, `SELECT `+reportColumns+` WHERE `+where, args...)
	if err != nil {
		return r, false, err
	}
	reports, err := pgx.CollectRows(rows, scanReport)
	if err != nil || len(reports) == 0 {
		return r, false, err
	}
	r = reports[0]
	rows, err = db.pool.Query(ctx, `SELECT id, from_team, by_login, body, at FROM (SELECT id, from_team, by_login, body, at
		FROM operator_report_messages WHERE case_id = $1 ORDER BY id DESC LIMIT $2) m ORDER BY id`, r.Case, reportMessagesMax)
	if err != nil {
		return r, false, err
	}
	r.Messages, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (m ReportMessage, err error) {
		return m, row.Scan(&m.ID, &m.FromTeam, &m.By, &m.Text, &m.At)
	})
	return r, err == nil, err
}

// NewReportMessage is a message to add to a report.
type NewReportMessage struct {
	Case int64
	// FromTeam: written by the team (By, their login). Else by the
	// report's sender, Person their code host user ID: only on their own
	// report.
	FromTeam bool
	Person   int64
	By       string
	Text     string
	At       time.Time
	// After, for a team message only, is the ID of the report's newest
	// message the writer read (0: none yet). Once another message came
	// after it, nothing is added and AddReportMessage answers
	// ErrReportMoved: so pressing Send twice, from any server copy, sends
	// once.
	After int64
}

// AddReportMessage adds m to its report, checked as operator.CheckMessage
// says, and opens the report again when it was closed. It returns the
// message's ID. A message from the sender on a report that isn't theirs is
// ErrNoReport, as for one that doesn't exist; past operator.MessagesADay
// of theirs on the report in the last day, it refuses with
// *operator.TooMany, also through several server copies. A team message
// whose After is no longer the newest message is ErrReportMoved.
func (db *DB) AddReportMessage(ctx context.Context, m NewReportMessage) (int64, error) {
	if (m.FromTeam && strings.TrimSpace(m.By) == "") || (!m.FromTeam && m.Person <= 0) {
		return 0, ErrReportWho
	}
	if err := operator.CheckMessage(m.Text); err != nil {
		return 0, err
	}
	var id int64
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var person int64
		var login string
		err := tx.QueryRow(ctx, `SELECT person, login FROM operator_reports WHERE case_id = $1`, m.Case).Scan(&person, &login)
		if errors.Is(err, pgx.ErrNoRows) || (err == nil && !m.FromTeam && person != m.Person) {
			return ErrNoReport
		}
		if err != nil {
			return err
		}
		// One writer at a time on the sender's reports, so the day's limit
		// and After hold across server copies.
		if _, err := tx.Exec(ctx, reportsLock, person); err != nil {
			return err
		}
		by := login
		if m.FromTeam {
			by = strings.TrimSpace(m.By)
			var newest int64
			if err := tx.QueryRow(ctx, `SELECT COALESCE(MAX(id), 0) FROM operator_report_messages WHERE case_id = $1`, m.Case).Scan(&newest); err != nil {
				return err
			}
			if newest != m.After {
				return ErrReportMoved
			}
		} else {
			if err := underDayLimit(ctx, tx, `SELECT at FROM operator_report_messages WHERE case_id = $1 AND NOT from_team AND at > $2`,
				m.Case, operator.MessagesADay, true, m.At); err != nil {
				return err
			}
		}
		if err := tx.QueryRow(ctx, `INSERT INTO operator_report_messages (case_id, from_team, by_login, body, at)
			VALUES ($1, $2, $3, $4, $5) RETURNING id`, m.Case, m.FromTeam, cutText(by, operatorTextMax), strings.TrimSpace(m.Text), m.At).Scan(&id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE operator_cases SET closed = NULL, closed_by = '', closed_why = '', last_seen = GREATEST(last_seen, $2)
			WHERE id = $1`, m.Case, m.At)
		return err
	})
	if err != nil {
		return 0, err
	}
	return id, nil
}

// SolveReport closes person's open report on case caseID, as they said
// it's solved (operator.SolvedWhy). solved is false when it was closed
// already; someone else's report is ErrNoReport, as one that doesn't
// exist.
func (db *DB) SolveReport(ctx context.Context, person, caseID int64, now time.Time) (solved bool, err error) {
	var login string
	err = db.pool.QueryRow(ctx, `SELECT login FROM operator_reports WHERE case_id = $1 AND person = $2 AND $2 > 0`, caseID, person).Scan(&login)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, ErrNoReport
	}
	if err != nil {
		return false, err
	}
	tag, err := db.pool.Exec(ctx, `UPDATE operator_cases SET closed = $2, closed_by = $3, closed_why = $4 WHERE id = $1 AND closed IS NULL`,
		caseID, now, login, operator.SolvedWhy)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
