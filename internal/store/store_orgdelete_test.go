package store

import (
	"context"
	"errors"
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

// orgOwnRows saves, at each of keys (an organization's level keys: its
// workspace's ID, its code account's host:ID), one setting, one entry of
// its history and one audit entry.
func orgOwnRows(t *testing.T, db *DB, keys ...string) {
	t.Helper()
	ctx := context.Background()
	for _, k := range keys {
		for _, q := range []string{
			`INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ('org', $1, 'x', '1', 1)`,
			`INSERT INTO level_settings_history (level_kind, level_key, setting, version, value_before, lock_before, by_id, by_login, summary)
				VALUES ('org', $1, 'x', 1, NULL, 'open', '77', 'alice', 'set x')`,
			`INSERT INTO audit (at, by_id, by_login, level_kind, level_key, level_name, what, summary)
				VALUES (now(), '77', 'alice', 'org', $1, 'acme', 'setting changed', 'set x')`,
		} {
			if _, err := db.pool.Exec(ctx, q, k); err != nil {
				t.Fatalf("%s: %v", q, err)
			}
		}
	}
}

// orgOwnLeft counts the settings, history and audit rows left at keys.
func orgOwnLeft(t *testing.T, db *DB, keys ...string) int {
	t.Helper()
	return countRows(t, db, `SELECT (SELECT count(*) FROM level_settings WHERE level_kind = 'org' AND level_key = ANY($1))
		+ (SELECT count(*) FROM level_settings_history WHERE level_kind = 'org' AND level_key = ANY($1))
		+ (SELECT count(*) FROM audit WHERE level_kind = 'org' AND level_key = ANY($1))`, keys)
}

// An asked deletion leaves nothing of the organization behind (owner,
// 2026-12-25; #39): its own settings, their history and its audit entries,
// under its workspace's ID and its code account's key, its code account
// and its workspace go, as after an uninstall, and the server's audit
// keeps that it was deleted, and by whom. Another organization's are
// untouched.
func TestOrgDeleteAskedDropsOwnSettings(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme")
	other := testLinkedOrg(t, db, "CONTOSO", 2001, "zeta")
	orgOwnRows(t, db, o.ID, "github.com:1001", other.ID, "github.com:2001")
	others := orgOwnLeft(t, db, other.ID, "github.com:2001")
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "1001", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	if n := orgOwnLeft(t, db, o.ID, "github.com:1001"); n != 0 {
		t.Errorf("the organization's own settings, history and audit: %d rows left, want 0", n)
	}
	if n := orgOwnLeft(t, db, other.ID, "github.com:2001"); n != others {
		t.Errorf("another organization's: %d rows left, want %d", n, others)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM host_owners WHERE owner_id = '1001'`:       0,
		`SELECT count(*) FROM host_owners WHERE owner_id = '2001'`:       1,
		`SELECT count(*) FROM workspace_sources WHERE owner_id = '2001'`: 1,
		`SELECT count(*) FROM workspaces WHERE id = '` + o.ID + `'`:      0,
		`SELECT count(*) FROM workspaces WHERE id = '` + other.ID + `'`:  1,
		`SELECT count(*) FROM audit WHERE level_kind = 'server' AND by_login = 'octo' AND what = 'organization data deleted'
			AND summary = 'Deleted everything Mergepace kept about acme, its own settings included: octo asked for it.'`: 1,
	} {
		if n := countRows(t, db, q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

// An asked deletion of one code account of a shared workspace keeps what
// belongs to its other accounts: the workspace, its settings, their
// history and its audit stay, and so does the other account (#39).
func TestOrgDeleteAskedKeepsSharedWorkspace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	now := time.Now().UTC().Truncate(time.Second)
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	orgOwnRows(t, db, o.ID)
	before := orgOwnLeft(t, db, o.ID)
	if _, err := db.AskOrgDelete(context.Background(), OrgDelete{Org: "acme", Host: "github.com", OwnerID: "1001", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
	if n := orgOwnLeft(t, db, o.ID); n != before {
		t.Errorf("the shared workspace's settings, history and audit: %d rows left, want %d", n, before)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM workspaces WHERE id = '` + o.ID + `'`:                                  1,
		`SELECT count(*) FROM host_owners WHERE owner_id IN ('1001', '1002')`:                        1,
		`SELECT count(*) FROM workspace_sources WHERE org_id = '` + o.ID + `'`:                       1,
		`SELECT count(*) FROM workspace_sources WHERE org_id = '` + o.ID + `' AND owner_id = '1002'`: 1,
	} {
		if n := countRows(t, db, q); n != want {
			t.Errorf("%s = %d, want %d", q, n, want)
		}
	}
}

// An asked deletion that fails on its very last step changes nothing of
// that step and goes on where it was: the next batch drops the
// organization's own settings and finishes (#39).
func TestOrgDeleteAskedStopsOnLastStep(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	o := testLinkedOrg(t, db, "FABRIKAM", 1001, "acme")
	orgOwnRows(t, db, o.ID)
	before := orgOwnLeft(t, db, o.ID)
	if _, err := db.AskOrgDelete(ctx, OrgDelete{Org: "acme", Host: "github.com", OwnerID: "1001", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	stopped := errors.New("stopped")
	fail := orgBatchOpts{finish: func() error { return stopped }}
	failed := false
	for range orgDeleteBatchCap {
		_, ok, err := db.deleteOrgBatch(ctx, now, MaxOrgDeleteBatch, fail)
		if errors.Is(err, stopped) {
			failed = true
			break
		}
		if err != nil || !ok {
			t.Fatalf("before the last step: ok %v, %v", ok, err)
		}
	}
	if !failed {
		t.Fatal("the deletion never reached its last step")
	}
	if n := orgOwnLeft(t, db, o.ID); n != before {
		t.Errorf("stopped on its last step: %d own rows left, want all %d", n, before)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM host_owners WHERE owner_id = '1001'`: 1,
		`SELECT count(*) FROM org_deletes WHERE finished IS NULL`:  1,
		`SELECT count(*) FROM audit WHERE level_kind = 'server'`:   0,
	} {
		if n := countRows(t, db, q); n != want {
			t.Errorf("stopped: %s = %d, want %d", q, n, want)
		}
	}
	// After its wait, it goes on and finishes.
	finishOrgDelete(t, db, now.Add(orgDeleteRetry))
	if n := orgOwnLeft(t, db, o.ID); n != 0 {
		t.Errorf("gone on: %d own rows left, want 0", n)
	}
	for q, want := range map[string]int{
		`SELECT count(*) FROM host_owners WHERE owner_id = '1001'`: 0,
		`SELECT count(*) FROM org_deletes WHERE finished IS NULL`:  0,
		`SELECT count(*) FROM audit WHERE level_kind = 'server'`:   1,
	} {
		if n := countRows(t, db, q); n != want {
			t.Errorf("gone on: %s = %d, want %d", q, n, want)
		}
	}
}
