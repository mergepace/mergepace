package store

import (
	"context"
	"strings"
	"time"
)

// KindFound is what one kind of reviewer did in a window: how many pull
// requests it read and how many times it asked for a change (#1237).
type KindFound struct{ Read, Asked int }

// KindsFound are, for each kind of reviewer (its name in lower case), the
// pull requests of repo (any case) it was started for since `since` and the
// change requests it made since then. Both come from saved starts and saved
// requests: nothing is read from the git host, so a page may call it.
func (db *DB) KindsFound(ctx context.Context, repo string, since time.Time) (map[string]KindFound, error) {
	out := map[string]KindFound{}
	rows, err := db.pool.Query(ctx, `SELECT lower(kind), count(DISTINCT pr) FROM launcher_starts
		WHERE lower(repo) = lower($1) AND kind <> '' AND pr > 0 AND at >= $2 AND result NOT IN ('failed', 'limited')
		GROUP BY lower(kind)`, repo, since.UTC())
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			rows.Close()
			return nil, err
		}
		f := out[k]
		f.Read = n
		out[k] = f
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows, err = db.pool.Query(ctx, `SELECT lower(kind), count(*) FROM change_requests
		WHERE repo = $1 AND at >= $2 GROUP BY lower(kind)`, strings.ToLower(repo), since.UTC())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var k string
		var n int
		if err := rows.Scan(&k, &n); err != nil {
			return nil, err
		}
		f := out[k]
		f.Asked = n
		out[k] = f
	}
	return out, rows.Err()
}
