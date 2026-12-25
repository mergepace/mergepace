package store

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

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
	rows, err := db.pool.Query(ctx, `SELECT at, repo, kind, agent, pr, detail, title FROM (
		(SELECT DISTINCT ON (kind) id, at, repo, kind, agent, pr, detail, title FROM events
			WHERE lower(repo) = lower($1) AND kind = ANY($4) AND at < $2
			ORDER BY kind, at DESC, id DESC)
		UNION ALL
		(SELECT id, at, repo, kind, agent, pr, detail, title FROM events
			WHERE lower(repo) = lower($1) AND kind = ANY($5) AND at >= $2 AND at <= $3
			ORDER BY at DESC, id DESC LIMIT $6)
	) e ORDER BY at DESC, id DESC`, repo, from.UTC(), to.UTC(), []string{events.MainRed, events.MainGreen}, events.MainEventKinds, MaxMainEvents)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (events.Event, error) {
		var e events.Event
		err := row.Scan(&e.At, &e.Repo, &e.Kind, &e.Agent, &e.PR, &e.Detail, &e.Title)
		e.At = e.At.UTC()
		return e, err
	})
	slices.Reverse(list)
	return list, err
}

// SaveMainDays sets the main numbers (merges that broke main, and how long
// its tests failed) on the saved days of repo that days name, and saves
// breaks, in one transaction. A day with no saved row gets none, and an
// agent's row is never touched. It is safe to repeat.
func (db *DB) SaveMainDays(ctx context.Context, repo string, days []StatsDay, breaks []StatsBreak) error {
	b := &pgx.Batch{}
	for _, d := range days {
		b.Queue(`UPDATE stats_daily SET main_breaks = $3, main_red_seconds = $4, main_red_seconds_after_merge = $5
			WHERE lower(repo) = lower($1) AND day = $2 AND agent = '' AND NOT account
				AND (main_breaks, main_red_seconds, main_red_seconds_after_merge) IS DISTINCT FROM ($3, $4, $5)`,
			repo, dateOf(d.Day), d.MainBreaks, d.MainRedSeconds, d.MainRedSecondsAfterMerge)
	}
	for _, br := range breaks {
		b.Queue(upsertBreak, repo, br.PR, br.MergeCommit, br.FailingFrom.UTC(), nullTime(br.FailingTo))
	}
	if b.Len() == 0 {
		return nil
	}
	return pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		return tx.SendBatch(ctx, b).Close()
	})
}
