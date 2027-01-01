package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/stats"
)

// BuilderKindResults is, for repo's kinds, how many of an agent's merged
// tasks each called and how many of those a review sent back, before and
// since the kind was on for builders (#1737; docs/design/kinds/builders.md,
// "Does it help"), by the kind's lower-case name (stats.CountBuilderKinds).
// It reads saved rows only, merges at most stats.BuilderKindWindowDays
// before now, in one query whatever the number
// of kinds: each saved merge (merged_pull_files), its pull request's row
// (stats_pulls: merged, built by an agent, changes asked) and the first time
// an agent took its task (stats_tasks). A kind set for the whole workspace
// is counted with repo's own merges, as every kind is.
func (db *DB) BuilderKindResults(ctx context.Context, repo string, kinds []stats.BuilderKind, now time.Time) (map[string]stats.BuilderKindResult, error) {
	key := strings.ToLower(strings.TrimSpace(repo))
	if key == "" {
		return nil, errors.New("store: a kind's results need a repository")
	}
	merges, err := db.builderMerges(ctx, key, now.AddDate(0, 0, -stats.BuilderKindWindowDays))
	if err != nil {
		return nil, err
	}
	return stats.CountBuilderKinds(kinds, merges), nil
}

// builderMerges is repo's saved merges of agents' pull requests since
// since, newest first, at most MergedKeep.
func (db *DB) builderMerges(ctx context.Context, key string, since time.Time) ([]stats.BuilderMerge, error) {
	rows, err := db.pool.Query(ctx, `SELECT m.pull, m.files, LEAST(p.opened, t.taken), p.changes_asked > 0 OR p.fix_review_starts > 0
		FROM merged_pull_files m
		JOIN stats_pulls p ON lower(p.repo) = m.repo_key AND p.pr = m.pull
		LEFT JOIN LATERAL (SELECT min(taken) AS taken FROM stats_tasks
			WHERE lower(repo) = m.repo_key AND pr = m.pull AND pr > 0) t ON true
		WHERE m.repo_key = $1 AND m.merged_at >= $2 AND p.outcome = 'merged' AND p.agent <> ''
		ORDER BY m.merged_at DESC, m.pull DESC LIMIT $3`, key, since, MergedKeep)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (stats.BuilderMerge, error) {
		var m stats.BuilderMerge
		err := row.Scan(&m.PR, &m.Files, &m.Started, &m.SentBack)
		m.Started = m.Started.UTC()
		return m, err
	})
}
