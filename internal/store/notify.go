package store

import (
	"context"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/notify"
)

// Notifications, followed pull requests and who saw which repository
// (#858): the database's notify.Store. Repository names compare in any
// case, as elsewhere.

var _ notify.Store = (*DB)(nil)

// Lengths kept, so odd input can't grow a row.
const (
	notifyTextMax = 1000
	notifyKeyMax  = 200
	notifyLinkMax = 500
)

// notifyRepoMost bounds the repositories one FollowedRepos or ViewedRepos
// read returns.
const notifyRepoMost = 5000

// notifyCleanMax bounds the rows one Clean deletes from each table, so one
// call stays short; the next call deletes more.
const notifyCleanMax = 5000

// AddItems keeps items once per person, repository and key (a settings_looser
// notice also replaces the person's older one for the same setting by the
// same maker), then only each
// person's newest notify.MaxPerPerson. It says how many were new.
func (db *DB) AddItems(ctx context.Context, items []notify.Item) (int, error) {
	if len(items) == 0 {
		return 0, nil
	}
	n := 0
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		people := map[int64]bool{}
		for _, it := range items {
			if it.Person == 0 {
				continue
			}
			if fam, _, ok := notify.LooserFamily(it); ok {
				// A new looser-change notice replaces the person's older
				// one for the same setting by the same maker (#3771).
				if _, err := tx.Exec(ctx, `DELETE FROM notifications WHERE person = $1 AND lower(repo) = lower($2)
					AND kind = $3 AND left(key, length($4)) = $4 AND key <> $5 AND at <= $6`,
					it.Person, it.Repo, notify.KindSettingsLooser, fam, it.Key, it.At); err != nil {
					return err
				}
			}
			tag, err := tx.Exec(ctx, `INSERT INTO notifications (person, repo, pr, kind, text, link, key, at)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT (person, lower(repo), key) DO NOTHING`,
				it.Person, it.Repo, it.PR, it.Kind, cut(it.Text, notifyTextMax), cut(it.Link, notifyLinkMax), cut(it.Key, notifyKeyMax), it.At)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 1 {
				n++
				people[it.Person] = true
			}
		}
		for p := range people {
			if _, err := tx.Exec(ctx, `DELETE FROM notifications WHERE id IN
				(SELECT id FROM notifications WHERE person = $1 ORDER BY at DESC, id DESC OFFSET $2)`, p, notify.MaxPerPerson); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// cut keeps at most n bytes of s, on a character boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "")
}

// Items are the person's notifications at or after since, newest first,
// at most limit.
func (db *DB) Items(ctx context.Context, person int64, since time.Time, limit int) ([]notify.Item, error) {
	rows, err := db.pool.Query(ctx, `SELECT id, repo, pr, kind, text, link, key, at FROM notifications
		WHERE person = $1 AND at >= $2 ORDER BY at DESC, id DESC LIMIT $3`, person, since, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (notify.Item, error) {
		it := notify.Item{Person: person}
		err := r.Scan(&it.ID, &it.Repo, &it.PR, &it.Kind, &it.Text, &it.Link, &it.Key, &it.At)
		return it, err
	})
}

// ReadUntil is when the person last opened their list; zero for never.
func (db *DB) ReadUntil(ctx context.Context, person int64) (time.Time, error) {
	var at time.Time
	err := db.pool.QueryRow(ctx, `SELECT read_until FROM notification_reads WHERE person = $1`, person).Scan(&at)
	if err == pgx.ErrNoRows {
		return time.Time{}, nil
	}
	return at, err
}

// MarkRead moves the person's read time forward to at (never back).
func (db *DB) MarkRead(ctx context.Context, person int64, at time.Time) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO notification_reads (person, read_until) VALUES ($1, $2)
		ON CONFLICT (person) DO UPDATE SET read_until = GREATEST(notification_reads.read_until, EXCLUDED.read_until)`, person, at)
	return err
}

// AddFollow starts or renews a follow. The count and the insert hold a lock
// for the person, so two server copies can't both add the 51st.
func (db *DB) AddFollow(ctx context.Context, f notify.Follow, now time.Time) error {
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('pr_follows:' || $1::bigint::text, 0))`, f.Person); err != nil {
			return err
		}
		var running int
		var has bool
		if err := tx.QueryRow(ctx, `SELECT count(*), coalesce(bool_or(lower(repo) = lower($2) AND pr = $3), false)
			FROM pr_follows WHERE person = $1 AND ends > $4`, f.Person, f.Repo, f.PR, now).Scan(&running, &has); err != nil {
			return err
		}
		if !has && running >= notify.MaxFollows {
			return notify.ErrTooManyFollows
		}
		_, err := tx.Exec(ctx, `INSERT INTO pr_follows (person, login, repo, pr, since, ends) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (person, lower(repo), pr) DO UPDATE SET login = EXCLUDED.login, ends = EXCLUDED.ends,
				since = CASE WHEN pr_follows.ends > $7 THEN pr_follows.since ELSE EXCLUDED.since END`,
			f.Person, f.Login, f.Repo, f.PR, f.Since, f.Ends, now)
		return err
	})
}

// EndFollow ends one person's follow of a pull request.
func (db *DB) EndFollow(ctx context.Context, person int64, repo string, pr int) (bool, error) {
	tag, err := db.pool.Exec(ctx, `DELETE FROM pr_follows WHERE person = $1 AND lower(repo) = lower($2) AND pr = $3`, person, repo, pr)
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// EndFollows ends every follow of a pull request.
func (db *DB) EndFollows(ctx context.Context, repo string, pr int) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM pr_follows WHERE lower(repo) = lower($1) AND pr = $2`, repo, pr)
	return err
}

func collectFollows(rows pgx.Rows) ([]notify.Follow, error) {
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (notify.Follow, error) {
		var f notify.Follow
		err := r.Scan(&f.Person, &f.Login, &f.Repo, &f.PR, &f.Since, &f.Ends)
		return f, err
	})
}

// Follows are the person's running follows, newest first.
func (db *DB) Follows(ctx context.Context, person int64, now time.Time) ([]notify.Follow, error) {
	rows, err := db.pool.Query(ctx, `SELECT person, login, repo, pr, since, ends FROM pr_follows
		WHERE person = $1 AND ends > $2 ORDER BY since DESC, pr LIMIT $3`, person, now, notify.MaxFollows)
	if err != nil {
		return nil, err
	}
	return collectFollows(rows)
}

// Followers are the running follows of a pull request in repo (pr 0: of
// every pull request there).
func (db *DB) Followers(ctx context.Context, repo string, pr int, now time.Time) ([]notify.Follow, error) {
	rows, err := db.pool.Query(ctx, `SELECT person, login, repo, pr, since, ends FROM pr_follows
		WHERE lower(repo) = lower($1) AND ($2 = 0 OR pr = $2) AND ends > $3 ORDER BY pr, person`, repo, pr, now)
	if err != nil {
		return nil, err
	}
	return collectFollows(rows)
}

func collectRepos(rows pgx.Rows) ([]string, error) {
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// FollowedRepos are the repositories with a running follow.
func (db *DB) FollowedRepos(ctx context.Context, now time.Time) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT min(repo) FROM pr_follows WHERE ends > $1
		GROUP BY lower(repo) ORDER BY lower(repo) LIMIT $2`, now, notifyRepoMost)
	if err != nil {
		return nil, err
	}
	return collectRepos(rows)
}

// SeeRepo records that a person opened a repository's pages.
func (db *DB) SeeRepo(ctx context.Context, v notify.Viewer) error {
	first := v.First
	if first.IsZero() || first.After(v.Seen) {
		first = v.Seen
	}
	_, err := db.pool.Exec(ctx, `INSERT INTO repo_viewers (person, login, repo, access, seen, first_seen) VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (person, lower(repo)) DO UPDATE SET login = EXCLUDED.login, repo = EXCLUDED.repo,
			access = EXCLUDED.access, seen = GREATEST(repo_viewers.seen, EXCLUDED.seen),
			first_seen = LEAST(repo_viewers.first_seen, EXCLUDED.first_seen)`,
		v.Person, v.Login, v.Repo, v.Access, v.Seen, first)
	return err
}

// Viewers are the people who saw repo at or after since, the most recent
// first.
func (db *DB) Viewers(ctx context.Context, repo string, since time.Time) ([]notify.Viewer, error) {
	rows, err := db.pool.Query(ctx, `SELECT person, login, repo, access, seen, first_seen FROM repo_viewers
		WHERE lower(repo) = lower($1) AND seen >= $2 ORDER BY seen DESC LIMIT 1000`, repo, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (notify.Viewer, error) {
		var v notify.Viewer
		err := r.Scan(&v.Person, &v.Login, &v.Repo, &v.Access, &v.Seen, &v.First)
		return v, err
	})
}

// ViewedRepos are the repositories someone saw at or after since.
func (db *DB) ViewedRepos(ctx context.Context, since time.Time) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT min(repo) FROM repo_viewers WHERE seen >= $1
		GROUP BY lower(repo) ORDER BY lower(repo) LIMIT $2`, since, notifyRepoMost)
	if err != nil {
		return nil, err
	}
	return collectRepos(rows)
}

// Clean deletes notifications older than notify.KeepFor, ended follows and
// views older than notify.SeenFor, up to notifyCleanMax rows of each.
func (db *DB) Clean(ctx context.Context, now time.Time) error {
	for _, q := range []struct {
		sql string
		arg time.Time
	}{
		{`DELETE FROM notifications WHERE id IN (SELECT id FROM notifications WHERE at < $1 LIMIT $2)`, now.Add(-notify.KeepFor)},
		{`DELETE FROM pr_follows WHERE ctid IN (SELECT ctid FROM pr_follows WHERE ends <= $1 LIMIT $2)`, now},
		{`DELETE FROM repo_viewers WHERE ctid IN (SELECT ctid FROM repo_viewers WHERE seen < $1 LIMIT $2)`, now.Add(-notify.SeenFor)},
	} {
		if _, err := db.pool.Exec(ctx, q.sql, q.arg, notifyCleanMax); err != nil {
			return err
		}
	}
	return nil
}
