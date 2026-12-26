package store

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/weakspot"
)

// The tasks made from weak spots (weak_spots, migration
// 0228_weak_spots.sql): what is saved about each until its fix was checked.
// No row names a workspace or a repository.

// weakSpotsMax is the most tasks one list holds.
const weakSpotsMax = 200

const weakSpotColumns = `id, kind, what, issue, state, proposal, tries, before_count, before_chances, down, opened, closed_at, live_at, ended`

// OpenWeakSpot saves the task made from a spot. opened is false when the
// spot has one that hasn't ended.
func (db *DB) OpenWeakSpot(ctx context.Context, w weakspot.Watch) (opened bool, err error) {
	tag, err := db.pool.Exec(ctx, `INSERT INTO weak_spots (kind, what, issue, state, proposal, before_count, before_chances, opened)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8) ON CONFLICT DO NOTHING`,
		w.Spot.Kind, w.Spot.What, w.Issue, w.State, w.Proposal, w.Before.Count, w.Before.Chances, w.Opened)
	return tag.RowsAffected() == 1, err
}

// SaveWeakSpot saves where w's task is now, unless it moved on from the
// state was since w was read (another server copy).
func (db *DB) SaveWeakSpot(ctx context.Context, w weakspot.Watch, was weakspot.State) (saved bool, err error) {
	tag, err := db.pool.Exec(ctx, `UPDATE weak_spots SET state = $2, tries = $3, down = $4, closed_at = $5, live_at = $6, ended = $7
		WHERE id = $1 AND state = $8 AND ended IS NULL`,
		w.ID, w.State, w.Tries, w.Down, nullTime(w.Closed), nullTime(w.Live), nullTime(w.Ended), was)
	return tag.RowsAffected() == 1, err
}

// WeakSpots lists the tasks that haven't ended, and those that ended at or
// after since, newest first.
func (db *DB) WeakSpots(ctx context.Context, since time.Time) ([]weakspot.Watch, error) {
	rows, err := db.pool.Query(ctx, `SELECT `+weakSpotColumns+` FROM weak_spots WHERE ended IS NULL OR ended >= $1
		ORDER BY id DESC LIMIT $2`, since, weakSpotsMax)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (weakspot.Watch, error) {
		var w weakspot.Watch
		var closed, live, ended *time.Time
		err := row.Scan(&w.ID, &w.Spot.Kind, &w.Spot.What, &w.Issue, &w.State, &w.Proposal, &w.Tries, &w.Before.Count, &w.Before.Chances,
			&w.Down, &w.Opened, &closed, &live, &ended)
		w.Closed, w.Live, w.Ended = timeOf(closed), timeOf(live), timeOf(ended)
		return w, err
	})
}

// WeakVersions are the versions of this server first seen since since,
// oldest first, from what the history of repos says. A version that ran
// before since isn't new, whenever one more repository saw it.
func (db *DB) WeakVersions(ctx context.Context, repos []string, since time.Time) ([]weakspot.Version, error) {
	rows, err := db.pool.Query(ctx, `SELECT detail, min(at) FROM events WHERE lower(repo) = ANY($1) AND kind = $2 AND at >= $3::timestamptz - interval '30 days'
		GROUP BY detail HAVING min(at) >= $3 ORDER BY 2, 1`, repos, events.ServerVersionChanged, since)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (weakspot.Version, error) {
		var v weakspot.Version
		err := row.Scan(&v.Commit, &v.First)
		return v, err
	})
}
