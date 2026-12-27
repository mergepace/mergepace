package store

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/tierread"
)

// The size read for each connection from its usage reports (#21;
// internal/tierread): saved once per launcher, newest report wins, and
// never written into the launcher's own tier, so a size a person picked
// stays.

// NoteTierRead saves tier and model for the launcher repo's start startID
// went through, read from a report received at at. A size read from a
// newer report already saved stays (ok false), and so does everything for
// a start the store doesn't know. tier is "" for a model no adapter knows.
func (db *DB) NoteTierRead(ctx context.Context, repo, startID, tier, model string, at time.Time) (bool, error) {
	if strings.TrimSpace(startID) == "" {
		return false, nil
	}
	tag, err := db.pool.Exec(ctx, `INSERT INTO launcher_tier_reads (launcher_id, tier, model, read_at)
		SELECT launcher_id, $3, $4, $5 FROM launcher_starts
		WHERE lower(repo) = lower($1) AND id = $2 AND launcher_id <> ''
		ON CONFLICT (launcher_id) DO UPDATE SET tier = EXCLUDED.tier, model = EXCLUDED.model, read_at = EXCLUDED.read_at
		WHERE launcher_tier_reads.read_at <= EXCLUDED.read_at`,
		repo, startID, tier, model, at.UTC())
	if err != nil {
		return false, err
	}
	return tag.RowsAffected() > 0, nil
}

// TiersRead is the size read for each of the launchers ids that has one
// and whose size nobody picked (tierread.Reader): "" for one read as a
// model no adapter knows. A launcher whose tier a person set, at its
// adding (any tier but standard) or by changing it later, is left out, so
// its size is never answered over (the launchers_tier_picked trigger,
// migration 0222).
func (db *DB) TiersRead(ctx context.Context, ids []string) (map[string]string, error) {
	out := map[string]string{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT r.launcher_id, r.tier FROM launcher_tier_reads r
		JOIN launchers l ON l.id = r.launcher_id AND NOT l.tier_picked
		WHERE r.launcher_id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, tier string
		if err := rows.Scan(&id, &tier); err != nil {
			return nil, err
		}
		out[id] = tier
	}
	return out, rows.Err()
}

// TierState is what Agents › Change needs to know of a launcher's size
// besides its tier (#1362): whether a person picked it, and the size read
// from its newest usage report, which is kept even while a size is picked.
type TierState struct {
	// Picked: a person picked its tier (the launchers_tier_picked
	// trigger, migrations 0222 and 0225). Not picked, its size is read
	// from its runs ("Automatic").
	Picked bool
	// Read is the size read from its newest usage report: "" when no
	// report named a model yet, or one named a model no adapter knows.
	Read string
}

// TierStates is the TierState of each of the launchers ids that exists. A
// launcher not in the map isn't known: whoever reads it counts its size as
// picked, so nothing goes back to being read without a person seeing it.
func (db *DB) TierStates(ctx context.Context, ids []string) (map[string]TierState, error) {
	out := map[string]TierState{}
	if len(ids) == 0 {
		return out, nil
	}
	rows, err := db.pool.Query(ctx, `SELECT l.id, l.tier_picked, coalesce(r.tier, '') FROM launchers l
		LEFT JOIN launcher_tier_reads r ON r.launcher_id = l.id
		WHERE l.id = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var st TierState
		if err := rows.Scan(&id, &st.Picked, &st.Read); err != nil {
			return nil, err
		}
		out[id] = st
	}
	return out, rows.Err()
}

// TierWeek is repo's builder runs since since, by the tier of their work
// ("" counted as standard), with the tokens of the final reports they sent,
// and when the repository's oldest kept usage report was received
// (tierread.Week). Test starts don't count, nor ignored reports.
func (db *DB) TierWeek(ctx context.Context, repo string, since time.Time) (tierread.Week, error) {
	w := tierread.Week{Starts: map[string]int{}, Reported: map[string]int{}, Tokens: map[string]int64{}}
	rows, err := db.pool.Query(ctx, `
		WITH s AS (
			SELECT id, CASE WHEN work_tier IN ('light', 'strong') THEN work_tier ELSE 'standard' END AS tier
			FROM launcher_starts
			WHERE lower(repo) = lower($1) AND at >= $2 AND role = 'builder' AND rule <> 'test'
		), r AS (
			SELECT start_id, max(coalesce(tokens_read, 0) + coalesce(tokens_written, 0) + coalesce(tokens_cache_read, 0)
				+ coalesce(tokens_cache_write, 0) + coalesce(tokens_reasoning, 0)) AS tokens
			FROM usage_reports
			WHERE lower(repo) = lower($1) AND start_id <> '' AND kind = 'final' AND ignored_at IS NULL AND received_at >= $2
			GROUP BY start_id
		)
		SELECT s.tier, count(*), count(r.start_id), coalesce(sum(r.tokens), 0)::bigint
		FROM s LEFT JOIN r ON r.start_id = s.id
		GROUP BY s.tier`, repo, since.UTC())
	if err != nil {
		return w, err
	}
	defer rows.Close()
	for rows.Next() {
		var tier string
		var starts, reported int
		var tokens int64
		if err := rows.Scan(&tier, &starts, &reported, &tokens); err != nil {
			return w, err
		}
		w.Starts[tier], w.Reported[tier], w.Tokens[tier] = starts, reported, tokens
	}
	if err := rows.Err(); err != nil {
		return w, err
	}
	var first *time.Time
	if err := db.pool.QueryRow(ctx, `SELECT min(received_at) FROM usage_reports WHERE lower(repo) = lower($1) AND ignored_at IS NULL`, repo).Scan(&first); err != nil {
		return w, err
	}
	if first != nil {
		w.FirstReport = *first
	}
	return w, nil
}

// tierSuggestionStage deletes the dismissals of an organization's
// repositories with its data ("Delete this organization's data").
var tierSuggestionStage = orgDeleteStage{table: "tier_suggestion_dismissed", key: "repo"}

func init() { orgDeleteStages = append(orgDeleteStages, tierSuggestionStage) }

// TierSuggestionDismissed is until when repo's "Small tasks could run on a
// lighter model" is hidden; zero when it isn't.
func (db *DB) TierSuggestionDismissed(ctx context.Context, repo string) (time.Time, error) {
	var until time.Time
	err := db.pool.QueryRow(ctx, `SELECT until_at FROM tier_suggestion_dismissed WHERE repo = lower($1)`, repo).Scan(&until)
	if errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, nil
	}
	return until, err
}

// DismissTierSuggestion hides repo's suggestion until until.
func (db *DB) DismissTierSuggestion(ctx context.Context, repo, by string, until time.Time) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO tier_suggestion_dismissed (repo, until_at, by_login) VALUES (lower($1), $2, $3)
		ON CONFLICT (repo) DO UPDATE SET until_at = EXCLUDED.until_at, by_login = EXCLUDED.by_login`,
		repo, until.UTC(), by)
	return err
}
