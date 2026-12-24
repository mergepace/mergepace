package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// Each repository's page data as last read, per page (#4704 for Today's
// cards, #6052 for any page), so a deploy or another server copy answers
// the first visit at once. data is opaque here (the web package encodes
// it); readAt is when the data was read.

// maxPageSnapBytes bounds one repository's saved data for one page.
const maxPageSnapBytes = 4 << 20

// PageSnapsKeep is how long saved page data stays after its last save: a
// repository nobody opened for that long reads its pages again.
const PageSnapsKeep = 30 * 24 * time.Hour

// SavePageSnap keeps repo's data for page read at readAt, replacing the
// data saved before unless that was read later (another copy's newer read
// stays).
func (db *DB) SavePageSnap(ctx context.Context, repo, page string, data []byte, readAt time.Time) error {
	if repo == "" || page == "" || len(data) == 0 || readAt.IsZero() {
		return errors.New("store: saved page data needs its repository, page, data and read time")
	}
	if len(data) > maxPageSnapBytes {
		return errors.New("store: page data too large to keep")
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO page_snaps (repo_key, page, data, read_at) VALUES ($1, $2, $3, $4)
		ON CONFLICT (repo_key, page) DO UPDATE SET data = EXCLUDED.data, read_at = EXCLUDED.read_at
		WHERE page_snaps.read_at <= EXCLUDED.read_at`,
		strings.ToLower(repo), page, data, readAt)
	return err
}

// PageSnap is repo's saved data for page and when it was read; found is
// false when none is saved.
func (db *DB) PageSnap(ctx context.Context, repo, page string) (data []byte, readAt time.Time, found bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT data, read_at FROM page_snaps WHERE repo_key = $1 AND page = $2`, strings.ToLower(repo), page).Scan(&data, &readAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, time.Time{}, false, nil
	}
	if err != nil {
		return nil, time.Time{}, false, err
	}
	return data, readAt, true, nil
}

// DeleteOldPageSnaps deletes the page data read before before, so the
// table keeps only repositories still in use.
func (db *DB) DeleteOldPageSnaps(ctx context.Context, before time.Time) (int64, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM page_snaps WHERE read_at < $1`, before)
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

// RecentPageSnapRepos lists the repositories whose data for page was read
// at or after since, the most recently read first, at most limit of them:
// the repositories people opened lately.
func (db *DB) RecentPageSnapRepos(ctx context.Context, page string, since time.Time, limit int) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT repo_key FROM page_snaps WHERE page = $1 AND read_at >= $2
		ORDER BY read_at DESC LIMIT $3`, page, since, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// WithPageSnapLock runs fn while holding repo's lock for page, so two
// server copies that start together make one read: locked is false, with
// fn not run, when another copy holds it. The lock goes when fn returns.
func (db *DB) WithPageSnapLock(ctx context.Context, repo, page string, fn func(ctx context.Context) error) (locked bool, err error) {
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT pg_try_advisory_xact_lock(hashtextextended($1, 0))`,
			"page_snap:"+strings.ToLower(repo)+":"+page).Scan(&locked); err != nil || !locked {
			return err
		}
		return fn(ctx)
	})
	return locked, err
}
