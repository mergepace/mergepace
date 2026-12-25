package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
)

// PauseEvents returns repo's events that tell when nothing could merge
// between from and to ("Pause everything": paused, resumed, "until"
// changed; the stop after a bad merge: started, ended, resumed): the last
// of each kind before from (so a pause or hold that began earlier is
// known) and every one from from to to, oldest first. Merge time leaves
// those hours out (#5622, #5623). Names match without case.
func (db *DB) PauseEvents(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error) {
	kinds := events.StopEventKinds
	rows, err := db.pool.Query(ctx, `SELECT at, repo, kind, agent, pr, detail FROM (
		(SELECT DISTINCT ON (kind) id, at, repo, kind, agent, pr, detail FROM events
			WHERE lower(repo) = lower($1) AND kind = ANY($4) AND at < $2
			ORDER BY kind, at DESC, id DESC)
		UNION ALL
		(SELECT id, at, repo, kind, agent, pr, detail FROM events
			WHERE lower(repo) = lower($1) AND kind = ANY($4) AND at >= $2 AND at <= $3
			ORDER BY at, id LIMIT 1000)
	) e ORDER BY at, id`, repo, from, to, kinds)
	if err != nil {
		return nil, err
	}
	return shortEvents(rows)
}

// shortEvents reads rows of at, repo, kind, agent, pr and detail.
func shortEvents(rows pgx.Rows) ([]events.Event, error) {
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (events.Event, error) {
		var e events.Event
		err := row.Scan(&e.At, &e.Repo, &e.Kind, &e.Agent, &e.PR, &e.Detail)
		e.At = e.At.UTC()
		return e, err
	})
}

// LevelPausePeriods returns the periods repo's organization had "Starting
// agents paused" on between from and to (#5711), and those the workspace
// set it on repo itself (a project's pause, copied onto each of its
// repositories when projects became groups, #326), saved by
// level_pause_periods as each pause started and ended: sorted and never
// overlapping, a pause still on ending at to. A pause from above stops
// everything below it, so merge time leaves those hours out as it does the
// repository's own pause. The levels are found by repo's name: its saved
// settings row or its project membership (project_repos) for repo's own
// periods, and its owner's organization (workspace_sources, or the owner's
// own key from before organizations). Names match without case.
func (db *DB) LevelPausePeriods(ctx context.Context, repo string, from, to time.Time) ([]events.StopPeriod, error) {
	rows, err := db.pool.Query(ctx, `WITH owners AS (
			SELECT host, owner_id FROM host_owners WHERE owner_login <> '' AND lower(owner_login) = lower(split_part($1, '/', 1))
		)
		SELECT from_at, coalesce(to_at, $3) FROM level_pause_periods
		WHERE from_at <= $3 AND (to_at IS NULL OR to_at >= $2) AND (
			(level_kind = 'repo' AND level_key IN (
				SELECT level_key FROM level_settings WHERE level_kind = 'repo' AND setting = 'starts_paused' AND repo_name <> '' AND lower(repo_name) = lower($1)
				UNION ALL SELECT host || ':' || repo_id FROM project_repos WHERE repo_name <> '' AND lower(repo_name) = lower($1)))
			OR (level_kind = 'org' AND level_key IN (
				SELECT l.org_id::text FROM workspace_sources l JOIN owners o ON o.host = l.host AND o.owner_id = l.owner_id
				UNION ALL SELECT host || ':' || owner_id FROM owners)))
		ORDER BY from_at LIMIT 1000`, repo, from, to)
	if err != nil {
		return nil, err
	}
	ps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (events.StopPeriod, error) {
		var p events.StopPeriod
		err := row.Scan(&p.From, &p.To)
		p.From, p.To = p.From.UTC(), p.To.UTC()
		return p, err
	})
	if err != nil {
		return nil, err
	}
	return events.JoinPeriods(ps), nil
}
