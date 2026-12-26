package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// KindsOnHead are the kinds of reviewers started for repo's pull request pr
// at head (launcher.Start.Kind, #1233), each once, in the order they were
// first started: what start_info tells the general reviewer also looks
// (docs/design/kinds/README.md, "Who reviews what"). Starts whose request
// failed or was limited never ran, so they don't count.
func (db *DB) KindsOnHead(ctx context.Context, repo string, pr int, head string) ([]string, error) {
	rows, err := db.pool.Query(ctx, `SELECT kind FROM launcher_starts
		WHERE lower(repo) = lower($1) AND pr = $2 AND lower(head) = lower($3) AND kind <> '' AND result NOT IN ('failed', 'limited')
		GROUP BY kind ORDER BY min(at), kind`, repo, pr, head)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
