package store

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/branchclean"
)

// The leftover branches' saved heads and looks (#1647; migration
// 0241_branchclean.sql).

var _ branchclean.Store = (*DB)(nil)

// SeenHead notes that repo's branch points at head at now, and says since
// when this head has been seen on it (now when it is new or moved) and
// whether it moved since it was last noted. Two copies noting the same
// head keep the earlier time.
func (db *DB) SeenHead(ctx context.Context, repo, branch, head string, now time.Time) (since time.Time, moved bool, err error) {
	if repo == "" || branch == "" || head == "" {
		return time.Time{}, false, errors.New("store: a branch's head needs its repository, branch and commit")
	}
	var was string
	err = db.pool.QueryRow(ctx, `WITH old AS (SELECT head FROM leftover_heads WHERE repo = $1 AND branch = $2)
		INSERT INTO leftover_heads (repo, branch, head, since) VALUES ($1, $2, $3, $4)
		ON CONFLICT (repo, branch) DO UPDATE SET
			since = CASE WHEN leftover_heads.head = EXCLUDED.head THEN LEAST(leftover_heads.since, EXCLUDED.since) ELSE EXCLUDED.since END,
			head = EXCLUDED.head
		RETURNING since, coalesce((SELECT head FROM old), '')`,
		strings.ToLower(repo), branch, head, now.UTC()).Scan(&since, &was)
	if err != nil {
		return time.Time{}, false, err
	}
	return since.UTC(), was != "" && was != head, nil
}

// ForgetBranches forgets the saved heads of repo's branches that aren't in
// keep: the host no longer lists them.
func (db *DB) ForgetBranches(ctx context.Context, repo string, keep []string) error {
	if keep == nil {
		keep = []string{}
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM leftover_heads WHERE repo = $1 AND NOT (branch = ANY($2))`, strings.ToLower(repo), keep)
	return err
}

// SaveLook saves repo's latest look in place of the one before; an older
// look never replaces a newer one another copy saved.
func (db *DB) SaveLook(ctx context.Context, repo string, l branchclean.Look) error {
	data, err := json.Marshal(l)
	if err != nil {
		return err
	}
	_, err = db.pool.Exec(ctx, `INSERT INTO leftover_looks (repo, looked_at, look) VALUES ($1, $2, $3)
		ON CONFLICT (repo) DO UPDATE SET looked_at = EXCLUDED.looked_at, look = EXCLUDED.look
		WHERE leftover_looks.looked_at <= EXCLUDED.looked_at`, strings.ToLower(repo), l.At.UTC(), data)
	return err
}

// LeftoverLook is repo's latest saved look; found is false when there is
// none yet.
func (db *DB) LeftoverLook(ctx context.Context, repo string) (l branchclean.Look, found bool, err error) {
	var data []byte
	err = db.pool.QueryRow(ctx, `SELECT look FROM leftover_looks WHERE repo = $1`, strings.ToLower(repo)).Scan(&data)
	if errors.Is(err, pgx.ErrNoRows) {
		return branchclean.Look{}, false, nil
	}
	if err != nil {
		return branchclean.Look{}, false, err
	}
	if err := json.Unmarshal(data, &l); err != nil {
		return branchclean.Look{}, false, err
	}
	l.At = l.At.UTC()
	return l, true, nil
}
