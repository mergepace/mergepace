package store

// The kinds of work each claim was given (#1248; migration
// 0234_claim_kinds.sql says what each column holds): what next_task,
// claim_task and add_files gave, kept so a renewal answers the same and a kind changed later doesn't change work under way.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/builderkinds"
)

// Limits of what is kept.
const (
	// claimKindsKeep is how long a claim's kinds are kept: a claim lasts
	// hours, a run at most a few.
	claimKindsKeep = 30 * 24 * time.Hour
	// claimKindsMost is the most claims kept per repository: a new one
	// drops the oldest past it.
	claimKindsMost = 5000
)

func init() {
	orgDeleteStages = append(orgDeleteStages, orgDeleteStage{table: "claim_kinds", key: "repo"})
}

var _ builderkinds.Store = (*DB)(nil)

// SaveClaimKinds keeps kinds for repo's claim lease, in place of what was
// kept, and drops repo's claims kept longer than claimKindsKeep or past
// claimKindsMost.
func (db *DB) SaveClaimKinds(ctx context.Context, repo, lease string, kinds []builderkinds.Given) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	if repo == "" || lease == "" {
		return errors.New("store: a claim's kinds need a repository and a claim")
	}
	if kinds == nil {
		kinds = []builderkinds.Given{}
	}
	b, err := json.Marshal(kinds)
	if err != nil {
		return err
	}
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `INSERT INTO claim_kinds (repo, lease, kinds, saved_at) VALUES ($1, $2, $3, now())
		ON CONFLICT (repo, lease) DO UPDATE SET kinds = EXCLUDED.kinds, saved_at = EXCLUDED.saved_at`, repo, lease, b); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM claim_kinds WHERE repo = $1 AND (saved_at < now() - $2::interval
			OR lease IN (SELECT lease FROM claim_kinds WHERE repo = $1 ORDER BY saved_at DESC, lease OFFSET $3))`,
		repo, claimKindsKeep.String(), claimKindsMost); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// ClaimKinds is what is kept for repo's claim lease: ok false when nothing
// is.
func (db *DB) ClaimKinds(ctx context.Context, repo, lease string) ([]builderkinds.Given, bool, error) {
	var b []byte
	err := db.pool.QueryRow(ctx, `SELECT kinds FROM claim_kinds WHERE repo = $1 AND lease = $2`,
		strings.ToLower(strings.TrimSpace(repo)), lease).Scan(&b)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	var kinds []builderkinds.Given
	if err := json.Unmarshal(b, &kinds); err != nil {
		return nil, false, err
	}
	return kinds, true, nil
}
