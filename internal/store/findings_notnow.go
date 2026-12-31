package store

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
)

// "Not now" on Today's "Make this a rule?" (#1550): the file patterns of
// repeated review findings a person hid, each until a time.
const (
	// FindingNotNowFor is how long Not now hides a pattern: the findings'
	// own window, so the same reviews never come back.
	FindingNotNowFor = FindingsKeep
	// findingsNotNowMax is the most patterns hidden per repository: past
	// it the ones that end first go.
	findingsNotNowMax = 200
)

// HideFindingNotNow saves that repo's findings on pattern are not offered
// again until now plus FindingNotNowFor. Pressing it again starts the time
// again. Rows past their time, and past findingsNotNowMax in the
// repository the ones that end first, are deleted. An empty, too long or
// NUL pattern saves nothing.
func (db *DB) HideFindingNotNow(ctx context.Context, repo, pattern string, now time.Time) error {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" || len(pattern) > findingPatternMax || !utf8.ValidString(pattern) || strings.ContainsRune(pattern, 0) {
		return nil
	}
	repo, now = strings.ToLower(repo), now.UTC()
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := findingsLock(ctx, tx, repo); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO findings_not_now (repo, pattern, until) VALUES ($1, $2, $3)
		ON CONFLICT (repo, pattern) DO UPDATE SET until = EXCLUDED.until`, repo, pattern, now.Add(FindingNotNowFor)); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM findings_not_now WHERE repo = $1 AND until <= $2`, repo, now); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM findings_not_now WHERE repo = $1 AND pattern IN
		(SELECT pattern FROM findings_not_now WHERE repo = $1 ORDER BY until DESC, pattern OFFSET $2)`, repo, findingsNotNowMax); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// FindingsNotNow is repo's patterns hidden at now: each one's Not now
// hasn't run out yet.
func (db *DB) FindingsNotNow(ctx context.Context, repo string, now time.Time) (map[string]bool, error) {
	rows, err := db.pool.Query(ctx, `SELECT pattern FROM findings_not_now WHERE repo = $1 AND until > $2`, strings.ToLower(repo), now.UTC())
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(list))
	for _, p := range list {
		out[p] = true
	}
	return out, nil
}
