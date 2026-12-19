package store

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/orglimits"
)

// AddModelSpend adds cents of hosted model use to org's month at at (#91),
// and forgets its months before the last one.
func (db *DB) AddModelSpend(ctx context.Context, org string, at time.Time, cents int64) error {
	org = strings.ToLower(strings.TrimSpace(org))
	if org == "" || cents <= 0 {
		return nil
	}
	m := orglimits.MonthOf(at)
	_, err := db.pool.Exec(ctx, `WITH old AS (DELETE FROM org_model_spend WHERE org = $1 AND month < $4 RETURNING 1)
		INSERT INTO org_model_spend (org, month, cents) VALUES ($1, $2, $3)
		ON CONFLICT (org, month) DO UPDATE SET cents = org_model_spend.cents + EXCLUDED.cents`, org, m, cents, m.AddDate(0, -1, 0))
	return err
}

// ModelSpend is org's hosted model use in cents in the month of at.
func (db *DB) ModelSpend(ctx context.Context, org string, at time.Time) (int64, error) {
	var n int64
	err := db.pool.QueryRow(ctx, `SELECT COALESCE((SELECT cents FROM org_model_spend WHERE org = $1 AND month = $2), 0)`,
		strings.ToLower(strings.TrimSpace(org)), orglimits.MonthOf(at)).Scan(&n)
	return n, err
}
