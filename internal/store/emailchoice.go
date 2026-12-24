package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/emailchoice"
)

// What each person wants emailed, and their confirmed address (#45,
// migration 0203_email_choices.sql): the database's emailchoice.Store.

var _ emailchoice.Store = (*DB)(nil)

// EmailChoice is person's choice and addresses; Nothing when none is saved.
func (db *DB) EmailChoice(ctx context.Context, person int64) (emailchoice.Saved, error) {
	s := emailchoice.Saved{Choice: emailchoice.Nothing}
	var until *time.Time
	err := db.pool.QueryRow(ctx, `SELECT choice, address, pending, pending_until FROM email_choices WHERE person = $1`, person).
		Scan(&s.Choice, &s.Address, &s.Pending, &until)
	if errors.Is(err, pgx.ErrNoRows) {
		return s, nil
	}
	if until != nil {
		s.PendingUntil = *until
	}
	return s, err
}

// SetEmailChoice saves only the choice.
func (db *DB) SetEmailChoice(ctx context.Context, person int64, c emailchoice.Choice, now time.Time) error {
	if person == 0 || !c.Valid() {
		return emailchoice.ErrChoice
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO email_choices (person, choice, updated) VALUES ($1, $2, $3)
		ON CONFLICT (person) DO UPDATE SET choice = EXCLUDED.choice, updated = EXCLUDED.updated`, person, string(c), now)
	return err
}

// AskEmailAddress keeps address as person's waiting one, within the limits
// (emailchoice.AskEvery, AsksADay, PeopleADay). PeopleADay counts the
// people sent a link to the address in the last day (email_asks), whatever
// they did since. A lock on the address keeps two people asking at once
// from both being the last one allowed.
func (db *DB) AskEmailAddress(ctx context.Context, person int64, address, hash string, now time.Time) error {
	if person == 0 || address == "" || hash == "" {
		return emailchoice.ErrAddress
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('email_choice:' || $1, 0))`, strings.ToLower(address)); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO email_choices (person, updated) VALUES ($1, $2) ON CONFLICT (person) DO NOTHING`, person, now); err != nil {
			return err
		}
		var last, since *time.Time
		var a emailchoice.Asked
		if err := tx.QueryRow(ctx, `SELECT asked_at, asks, asks_since FROM email_choices WHERE person = $1 FOR UPDATE`, person).Scan(&last, &a.Count, &since); err != nil {
			return err
		}
		if last != nil && since != nil {
			a.Last, a.Since = *last, *since
		}
		next, err := a.Next(now)
		if err != nil {
			return err
		}
		lower, cutoff := strings.ToLower(address), now.Add(-24*time.Hour)
		if _, err := tx.Exec(ctx, `DELETE FROM email_asks WHERE at <= $1`, cutoff); err != nil {
			return err
		}
		var people int
		if err := tx.QueryRow(ctx, `SELECT count(DISTINCT person) FROM email_asks
			WHERE address_lower = $1 AND person <> $2 AND at > $3`, lower, person, cutoff).Scan(&people); err != nil {
			return err
		}
		if people >= emailchoice.PeopleADay {
			return emailchoice.ErrBusy
		}
		if _, err := tx.Exec(ctx, `INSERT INTO email_asks (address_lower, person, at) VALUES ($1, $2, $3)`, lower, person, now); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE email_choices SET pending = $2, pending_hash = $3, pending_until = $4,
			asked_at = $5, asks = $6, asks_since = $7, updated = $5 WHERE person = $1`,
			person, address, hash, now.Add(emailchoice.LinkLifetime), now, next.Count, next.Since)
		return err
	})
}

// DropEmailPending forgets person's waiting address; what was asked still
// counts for the limits.
func (db *DB) DropEmailPending(ctx context.Context, person int64) error {
	_, err := db.pool.Exec(ctx, `UPDATE email_choices SET pending = '', pending_hash = '', pending_until = NULL WHERE person = $1`, person)
	return err
}

// WaitingEmail is the address person's link of hash would confirm at now.
func (db *DB) WaitingEmail(ctx context.Context, person int64, hash string, now time.Time) (string, error) {
	var address string
	err := db.pool.QueryRow(ctx, `SELECT pending FROM email_choices
		WHERE person = $1 AND pending_hash = $2 AND pending_hash <> '' AND pending_until > $3`, person, hash, now).Scan(&address)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", emailchoice.ErrLink
	}
	return address, err
}

// ConfirmEmailAddress makes person's waiting address the confirmed one: one
// statement, so a link works once.
func (db *DB) ConfirmEmailAddress(ctx context.Context, person int64, hash string, now time.Time) error {
	tag, err := db.pool.Exec(ctx, `UPDATE email_choices SET address = pending, confirmed_at = $3,
		pending = '', pending_hash = '', pending_until = NULL, updated = $3
		WHERE person = $1 AND pending_hash = $2 AND pending_hash <> '' AND pending_until > $3`, person, hash, now)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return emailchoice.ErrLink
	}
	return nil
}
