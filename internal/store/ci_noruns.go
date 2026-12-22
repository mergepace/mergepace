package store

import (
	"context"
	"time"
)

// NoRunApp is an app whose check suites stay queued with no check runs in
// a repository (#169): its ID, its slug and name as GitHub shows them, and
// when it was noted.
type NoRunApp struct {
	ID         int64
	Slug, Name string
	At         time.Time
}

// MaxNoRunApps is how many apps one repository keeps noted: more are not
// noted, so they are still waited for (the stricter answer).
const MaxNoRunApps = 50

// NoRunApps reads the apps noted for repo on host (NoteNoRunApps), by app
// ID: none when nothing is noted.
func (db *DB) NoRunApps(ctx context.Context, host, repo string) ([]NoRunApp, error) {
	host, repo = ciKey(host, repo)
	rows, err := db.pool.Query(ctx, `SELECT app_id, slug, name, noted_at FROM ci_noruns
		WHERE host = $1 AND repo = $2 ORDER BY app_id LIMIT $3`, host, repo, MaxNoRunApps)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []NoRunApp
	for rows.Next() {
		var a NoRunApp
		if err := rows.Scan(&a.ID, &a.Slug, &a.Name, &a.At); err != nil {
			return nil, err
		}
		a.At = a.At.UTC()
		out = append(out, a)
	}
	return out, rows.Err()
}

// NoteNoRunApps notes apps for repo on host at at: their queued check
// suites stayed empty past the wait. An app noted already keeps its first
// time. Apps with ID 0 are skipped, and once the repository has
// MaxNoRunApps noted no more are added.
func (db *DB) NoteNoRunApps(ctx context.Context, host, repo string, apps []NoRunApp, at time.Time) error {
	host, repo = ciKey(host, repo)
	if repo == "" {
		return nil
	}
	for _, a := range apps {
		if a.ID == 0 {
			continue
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO ci_noruns (host, repo, app_id, slug, name, noted_at)
			SELECT $1, $2, $3, $4, $5, $6
			WHERE (SELECT count(*) FROM ci_noruns WHERE host = $1 AND repo = $2) < $7
			ON CONFLICT (repo, host, app_id) DO NOTHING`,
			host, repo, a.ID, a.Slug, a.Name, at.UTC(), MaxNoRunApps); err != nil {
			return err
		}
	}
	return nil
}

// ClearNoRunApps removes the notes of apps for repo on host: each made a
// check run, so its empty queued suites count as CI again.
func (db *DB) ClearNoRunApps(ctx context.Context, host, repo string, apps []int64) error {
	host, repo = ciKey(host, repo)
	if len(apps) == 0 {
		return nil
	}
	_, err := db.pool.Exec(ctx, `DELETE FROM ci_noruns WHERE host = $1 AND repo = $2 AND app_id = ANY($3)`, host, repo, apps)
	return err
}
