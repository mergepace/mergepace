package store

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/roleruns"
)

var _ roleruns.Store = (*DB)(nil)

// maxRoleRuns bounds the starts, and the docs tasks, one count takes in.
const maxRoleRuns = 20000

// RoleRuns counts repo's starts since since that called Mergepace, by the role
// each was made for, and under roleruns.Docs the docs and release-notes tasks
// taken since then. The starts use the index launcher_starts_repo_at and the
// tasks stats_tasks_key.
func (db *DB) RoleRuns(ctx context.Context, repo string, since time.Time) (map[string]int, error) {
	rows, err := db.pool.Query(ctx, `SELECT role, count(*) FROM (
			SELECT role FROM launcher_starts
			WHERE lower(repo) = lower($1) AND at >= $2 AND called_in IS NOT NULL
			ORDER BY at DESC LIMIT $3
		) s GROUP BY role
		UNION ALL
		SELECT $4, count(*) FROM (
			SELECT 1 FROM stats_tasks
			WHERE lower(repo) = lower($1) AND taken >= $2 AND (starts_with(task, $5) OR task = $6)
			LIMIT $3
		) d`,
		repo, since.UTC(), maxRoleRuns, roleruns.Docs, roleruns.DocsTask, roleruns.NotesTask)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]int{}
	for rows.Next() {
		var role string
		var n int
		if err := rows.Scan(&role, &n); err != nil {
			return nil, err
		}
		if n > 0 {
			out[role] = n
		}
	}
	return out, rows.Err()
}
