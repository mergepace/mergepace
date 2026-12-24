package store

import (
	"context"
	"errors"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"testing"
	"time"
)

// A save that sets a level's first usage budget, or changes a budget's
// window or tier, rebuilds that level's usage buckets in its transaction;
// one that changes only the amount doesn't; and a rebuild that fails fails
// the save, with nothing saved. A project takes no usage budget (#805):
// TestProjectBudgetRefused.
func TestSaveRebuildingBudgetBuckets(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, kind := range []string{BudgetOrg, BudgetRepo} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			db := testDB(t)
			p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
				t.Fatal(err)
			}
			var ref levels.Ref
			var repo *Repository
			switch kind {
			case BudgetOrg:
				ref = levels.Ref{Kind: levels.Org, ID: OrgKey("github.com", "100"), Name: "fabrikam"}
			default:
				ref = repoRef(appRepo)
				repo = &appRepo
			}
			key := ref.ID
			if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login, kind) VALUES ('github.com', '100', 'fabrikam', 'organization') ON CONFLICT DO NOTHING`); err != nil {
				t.Fatal(err)
			}
			// A report in the window, so a rebuild must ask how it counts.
			if _, err := db.pool.Exec(ctx, `INSERT INTO usage_reports (received_at, repo, report_id, login, start_id, tokens_read) VALUES ($1, 'fabrikam/app', 'r-1', 'alice', 's-1', 5)`, time.Now().UTC()); err != nil {
				t.Fatal(err)
			}
			stale := func() {
				t.Helper()
				if _, err := db.pool.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES ($1, $2, '', $3, 7)
					ON CONFLICT DO NOTHING`, kind, key, time.Now().UTC().Add(-time.Hour).Truncate(10*time.Minute)); err != nil {
					t.Fatal(err)
				}
			}
			reported := func() float64 { r, _ := bucketSum(t, db, kind, key); return r }
			budget := func(amount int64, hours int, tier string) settings.Budgets {
				return settings.Budgets{{Amount: amount, Window: settings.WindowRolling, Hours: hours, Tier: tier}}
			}
			var failing error
			rb := &BucketRebuild{Now: time.Now().UTC(), Counts: func(string) (*BudgetCount, error) {
				if failing != nil {
					return nil, failing
				}
				return &BudgetCount{}, nil
			}}
			save := func(v settings.Budgets, version int64) error {
				_, err := db.SaveRebuilding(ctx, ref, alice, repo, []Change{{Setting: levels.UsageBudgets, Op: SetValue, Value: v, Version: version}}, rb)
				return err
			}
			version := func() int64 {
				var v int64
				err := db.pool.QueryRow(ctx, `SELECT coalesce(max(version), 0) FROM level_settings WHERE level_kind = $1 AND level_key = $2 AND setting = $3`,
					string(ref.Kind), rowKey(t, db, ref), string(levels.UsageBudgets)).Scan(&v)
				if err != nil {
					t.Fatal(err)
				}
				return v
			}

			// A failing rebuild fails the save: no budget is saved.
			stale()
			failing = errors.New("reports can't be read")
			if err := save(budget(100000, 24, ""), 0); err == nil {
				t.Fatal("a save whose rebuild failed went through")
			}
			if version() != 0 {
				t.Error("a refused save left a budget")
			}
			failing = nil
			// The first budget rebuilds.
			if err := save(budget(100000, 24, ""), 0); err != nil {
				t.Fatal(err)
			}
			if got := reported(); got != 5 {
				t.Errorf("buckets after the first budget: %v, want rebuilt from the report (5)", got)
			}
			// Only the amount changes: left alone.
			stale()
			if err := save(budget(200000, 24, ""), version()); err != nil {
				t.Fatal(err)
			}
			if got := reported(); got != 12 {
				t.Errorf("buckets after an amount change: %v, want left alone", got)
			}
			// The window, then what it counts, change: rebuilt.
			if err := save(budget(200000, 48, ""), version()); err != nil {
				t.Fatal(err)
			}
			if got := reported(); got != 5 {
				t.Errorf("buckets after a window change: %v, want rebuilt", got)
			}
			stale()
			if err := save(budget(200000, 48, "strong"), version()); err != nil {
				t.Fatal(err)
			}
			if got := reported(); got != 5 {
				t.Errorf("buckets after a tier change: %v, want rebuilt", got)
			}
		})
	}
}
