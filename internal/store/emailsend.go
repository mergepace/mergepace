package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/emailchoice"
	"github.com/mergepace/mergepace/internal/notify"
)

// What was emailed to whom (#46, migration 0204_email_sends.sql): the
// database's emailchoice.Sends.

var _ emailchoice.Sends = (*DB)(nil)

const (
	// emailPeopleMost bounds the people one read returns.
	emailPeopleMost = 5000
	// keepEmailSends is how long a send is remembered; emailSendsClean
	// bounds the old ones one claim deletes.
	keepEmailSends  = 40 * 24 * time.Hour
	emailSendsClean = 100
)

// SetEmailZone saves the person's time zone, in minutes east of UTC.
func (db *DB) SetEmailZone(ctx context.Context, person int64, minutes int) error {
	_, err := db.pool.Exec(ctx, `UPDATE email_choices SET tz_minutes = $2 WHERE person = $1`, person, minutes)
	return err
}

// EmailPeople are the people who chose c and confirmed an address. Since is
// the later of the two: nothing older is news to them.
func (db *DB) EmailPeople(ctx context.Context, c emailchoice.Choice) ([]emailchoice.Person, error) {
	rows, err := db.pool.Query(ctx, `SELECT person, address, GREATEST(updated, confirmed_at), tz_minutes FROM email_choices
		WHERE choice = $1 AND address <> '' ORDER BY person LIMIT $2`, string(c), emailPeopleMost)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (p emailchoice.Person, err error) {
		err = r.Scan(&p.ID, &p.Address, &p.Since, &p.ZoneMinutes)
		return p, err
	})
}

// EmailRepos are the repositories person opened at or after since, the
// newest first, at most limit, with their login and access then.
func (db *DB) EmailRepos(ctx context.Context, person int64, since time.Time, limit int) ([]notify.Viewer, error) {
	rows, err := db.pool.Query(ctx, `SELECT person, login, repo, access, seen, first_seen FROM repo_viewers
		WHERE person = $1 AND seen >= $2 ORDER BY seen DESC, repo LIMIT $3`, person, since, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (v notify.Viewer, err error) {
		err = r.Scan(&v.Person, &v.Login, &v.Repo, &v.Access, &v.Seen, &v.First)
		return v, err
	})
}

// UnsentEmails are those of items not emailed to person yet, in order.
func (db *DB) UnsentEmails(ctx context.Context, person int64, items []int64) ([]int64, error) {
	rows, err := db.pool.Query(ctx, `SELECT i.item FROM unnest($2::bigint[]) WITH ORDINALITY AS i (item, n)
		WHERE NOT EXISTS (SELECT 1 FROM email_sends s WHERE s.person = $1 AND s.item = i.item) ORDER BY i.n`, person, items)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// ClaimEmail marks items as emailed to person in one email, and gives back
// those this call was the first for: none when another copy has them, when
// the day's most (emailchoice.MostADay) went out, or when the person's
// choice or address is gone.
func (db *DB) ClaimEmail(ctx context.Context, p emailchoice.Person, c emailchoice.Choice, items []int64, now time.Time) (mine []int64, err error) {
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		var today int
		// The row's lock makes two copies claim one after the other.
		err := tx.QueryRow(ctx, `SELECT CASE WHEN sent_day = $4::date THEN sent ELSE 0 END FROM email_choices
			WHERE person = $1 AND choice = $2 AND address = $3 AND address <> '' FOR UPDATE`, p.ID, string(c), p.Address, now.UTC().Format(time.DateOnly)).Scan(&today)
		if err == pgx.ErrNoRows || err == nil && today >= emailchoice.MostADay {
			return nil
		}
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `INSERT INTO email_sends (person, item, at) SELECT $1, unnest($2::bigint[]), $3
			ON CONFLICT DO NOTHING RETURNING item`, p.ID, items, now)
		if err != nil {
			return err
		}
		if mine, err = pgx.CollectRows(rows, pgx.RowTo[int64]); err != nil || len(mine) == 0 {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE email_choices SET sent_day = $2::date, sent = $3 WHERE person = $1`, p.ID, now.UTC().Format(time.DateOnly), today+1); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `DELETE FROM email_sends WHERE ctid IN (SELECT ctid FROM email_sends WHERE at < $1 LIMIT $2)`, now.Add(-keepEmailSends), emailSendsClean)
		return err
	})
	if err != nil {
		return nil, err
	}
	return mine, nil
}

// SkipEmails marks items as done for person without an email: what was
// over by its send, or a quiet day's digest. It doesn't count against the
// day's most, and a person whose choice is gone has nothing to mark.
func (db *DB) SkipEmails(ctx context.Context, person int64, items []int64, now time.Time) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO email_sends (person, item, at)
		SELECT $1, unnest($2::bigint[]), $3 WHERE EXISTS (SELECT 1 FROM email_choices WHERE person = $1)
		ON CONFLICT DO NOTHING`, person, items, now)
	return err
}

// ReleaseEmail takes back a claim whose send failed. The email still counts
// for the day, so an address that always fails isn't tried without end.
func (db *DB) ReleaseEmail(ctx context.Context, person int64, items []int64) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM email_sends WHERE person = $1 AND item = ANY($2)`, person, items)
	return err
}
