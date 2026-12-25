package store

import (
	"context"
	"testing"
	"time"
)

// Deleting an organization's data deletes the spending counts of the
// workspace budgets whose repositories are all its own, and keeps those of
// a budget that also holds another organization's repository (#958).
func TestOrgDeleteSharedBudgetCounts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, q, args...); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for _, r := range [][2]string{{"acme/app", "77"}, {"acme/web", "78"}, {"other/app", "90"}} {
		exec(`INSERT INTO repo_settings (repo, settings, host, repo_id, updated_at) VALUES ($1, '{}', 'github.com', $2, now())`, r[0], r[1])
	}
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "zzz")
	const own, mixed = "11111111-1111-1111-1111-111111111111", "22222222-2222-2222-2222-222222222222"
	for _, b := range []string{own, mixed} {
		exec(`INSERT INTO workspace_budgets (id, workspace_id, name, budgets) VALUES ($1, $2, 'b', '{}')`, b, o.ID)
		exec(`INSERT INTO usage_buckets (level_kind, level_key, bucket, reported) VALUES ('shared', $1, now(), 1)`, b)
	}
	exec(`INSERT INTO workspace_budget_repos (budget_id, host, repo_id, repo_name) VALUES
		($1, 'github.com', '77', 'acme/app'), ($1, 'github.com', '78', 'acme/web'),
		($2, 'github.com', '78', 'acme/web'), ($2, 'github.com', '90', 'other/app')`, own, mixed)
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "7", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	for id, want := range map[string]int{own: 0, mixed: 1} {
		if n := countRows(t, db, `SELECT count(*) FROM usage_buckets WHERE level_kind = 'shared' AND level_key = $1`, id); n != want {
			t.Errorf("counts of budget %s: %d, want %d", id, n, want)
		}
	}
}
