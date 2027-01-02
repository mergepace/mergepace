package store

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
)

// InstallWaitDays is how long a saved wait for an owner's yes lasts.
const InstallWaitDays = 30

// InstallWait is one person's wait for an organization's owner to accept
// the install (#1795).
type InstallWait struct {
	// UserID is the person's code host user ID.
	UserID  int64
	AskedAt time.Time
	// Had marks the repositories the person could see when they asked
	// (comma-separated marks); with Many, only Have, how many, is known.
	Had  string
	Have int
	Many bool
	// Account is the account asked for; "" while it isn't known.
	Account string
}

// SaveInstallWait saves w as its person's wait, in place of any earlier
// one (its account unknown again), and drops waits older than
// InstallWaitDays, so the table holds at most one live row per person.
func (db *DB) SaveInstallWait(ctx context.Context, w InstallWait) error {
	if w.UserID == 0 {
		return errors.New("store: an install wait needs a person")
	}
	at := w.AskedAt.UTC()
	if _, err := db.pool.Exec(ctx, `DELETE FROM install_waits WHERE asked_at < $1`, at.AddDate(0, 0, -InstallWaitDays)); err != nil {
		return err
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO install_waits (user_id, asked_at, had, have, many, account) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (user_id) DO UPDATE SET asked_at = EXCLUDED.asked_at, had = EXCLUDED.had, have = EXCLUDED.have,
			many = EXCLUDED.many, account = EXCLUDED.account`, w.UserID, at, w.Had, w.Have, w.Many, w.Account)
	return err
}

// InstallWaitOf is userID's wait, when there is one that was asked at or
// after since; false when there is none (an older one counts as none).
func (db *DB) InstallWaitOf(ctx context.Context, userID int64, since time.Time) (InstallWait, bool, error) {
	w := InstallWait{UserID: userID}
	err := db.pool.QueryRow(ctx, `SELECT asked_at, had, have, many, account FROM install_waits WHERE user_id = $1 AND asked_at >= $2`,
		userID, since.UTC()).Scan(&w.AskedAt, &w.Had, &w.Have, &w.Many, &w.Account)
	if errors.Is(err, pgx.ErrNoRows) {
		return InstallWait{}, false, nil
	}
	if err != nil {
		return InstallWait{}, false, err
	}
	return w, true, nil
}

// SetInstallWaitAccount saves the account of userID's wait asked at
// asked; a newer wait (asked again since) is left as it is.
func (db *DB) SetInstallWaitAccount(ctx context.Context, userID int64, asked time.Time, account string) error {
	_, err := db.pool.Exec(ctx, `UPDATE install_waits SET account = $3 WHERE user_id = $1 AND asked_at = $2`, userID, asked.UTC(), account)
	return err
}

// DropInstallWait ends userID's wait (installed, or "Stop waiting").
func (db *DB) DropInstallWait(ctx context.Context, userID int64) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM install_waits WHERE user_id = $1`, userID)
	return err
}
