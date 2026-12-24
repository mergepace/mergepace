package store

import (
	"context"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// MaxMainEvents is the most events MainEvents reads between from and to:
// the newest, so a very busy period loses its oldest end, never today.
const MaxMainEvents = 20000

// MainEvents returns the saved events repo's times with failing tests on
// main are worked out from (events.MainEventKinds) from from to to, and the
// last time main turned red and green before from, so a period that began
// red is known. Oldest first; names match without case. It reads the
// events_audit index, a short range per kind.
func (db *DB) MainEvents(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error) {
	rows, err := db.pool.Query(ctx, `SELECT at, repo, kind, agent, pr, detail FROM (
		(SELECT DISTINCT ON (kind) id, at, repo, kind, agent, pr, detail FROM events
			WHERE lower(repo) = lower($1) AND kind = ANY($4) AND at < $2
			ORDER BY kind, at DESC, id DESC)
		UNION ALL
		(SELECT id, at, repo, kind, agent, pr, detail FROM events
			WHERE lower(repo) = lower($1) AND kind = ANY($5) AND at >= $2 AND at <= $3
			ORDER BY at DESC, id DESC LIMIT $6)
	) e ORDER BY at DESC, id DESC`, repo, from.UTC(), to.UTC(), []string{events.MainRed, events.MainGreen}, events.MainEventKinds, MaxMainEvents)
	if err != nil {
		return nil, err
	}
	list, err := shortEvents(rows)
	slices.Reverse(list)
	return list, err
}
