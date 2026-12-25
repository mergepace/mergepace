package store

import (
	"context"
	"io/fs"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/usage"
)

// TestReservationLevelsMigration: migration 0093 gives the reservations
// open at upgrade their keys from today's names; released ones and names
// that match two keys are left without, and those without a key still
// count by name.
func TestReservationLevelsMigration(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	addProjects(t, db, projectOne, "acme/app")
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '1', 'acme'), ('github.com', '3', 'dup'), ('github.com', '4', 'dup')`); err != nil {
		t.Fatal(err)
	}
	open := reserve(t, db, "s-m1", 300, now)
	released := reserve(t, db, "s-m2", 50, now)
	var dup int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO usage_reservations (repo, start_id, kind, high_end, created)
		VALUES ('dup/x', 's-m3', 'task', 70, $1) RETURNING id`, now).Scan(&dup); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE usage_reservations SET released_at = $2, released_why = 'final' WHERE id = $1`, released, now); err != nil {
		t.Fatal(err)
	}
	sql, err := oldMigration("migrations/0093_reservation_levels.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	read := func(id int64) levelKeys {
		t.Helper()
		var k levelKeys
		if err := db.pool.QueryRow(ctx, `SELECT org_key, project_key, repo_key FROM usage_reservations WHERE id = $1`, id).Scan(&k.org, &k.project, &k.repo); err != nil {
			t.Fatal(err)
		}
		return k
	}
	if got, want := read(open), (levelKeys{org: "github.com:1", project: projectOne, repo: "github.com:7"}); got != want {
		t.Errorf("open: %+v, want %+v", got, want)
	}
	if got := read(released); got != (levelKeys{}) {
		t.Errorf("released: %+v, want no keys", got)
	}
	if got := read(dup); got != (levelKeys{}) {
		t.Errorf("two organizations named dup: %+v, want no keys", got)
	}
	// Renamed after the upgrade: still counted in the organization's budget
	// (a project holds none since #327).
	if _, err := db.pool.Exec(ctx, `UPDATE project_repos SET repo_name = 'acme-labs/web'`); err != nil {
		t.Fatal(err)
	}
	if got := sharedCounted(t, db, ReserveChain{Repo: "acme-labs/web", Budgets: []ReserveBudget{orgBudget(10000)}, Now: now}); got[0] != 300 {
		t.Errorf("after the renames: %v, want 300", got)
	}
	// Without a key, the organization's budget matches by name, as before.
	dupOrg := ReserveBudget{Level: BudgetLevel{Kind: BudgetOrg, Key: "github.com:3"},
		Budget: usage.ChainBudget{Level: "github.com:3", Budget: settings.Budget{Amount: 10000, Window: settings.WindowRolling, Hours: 5}}}
	if got := sharedCounted(t, db, ReserveChain{Repo: "dup/y", Budgets: []ReserveBudget{dupOrg}, Now: now}); got[0] != 70 {
		t.Errorf("dup's organization: %v, want the 70 matched by name", got)
	}
}

// TestRepoBudgetKeysMigration: migration 0095 moves a repository's buckets
// kept under its name to its key (added to those already there), gives
// open reservations the repository's key, and takes an open reservation
// out of a project, and that project's organization, of an organization
// the repository wasn't in; names whose key isn't known stay as they are.
func TestRepoBudgetKeysMigration(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	addProjects(t, db, projectOne, "acme/app")
	addRepo(t, db, "acme/app", "7")
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '1', 'acme'), ('github.com', '2', 'zed')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported, assumed) VALUES
		('repo', 'Acme/App', 'strong', $1, 10, 1), ('repo', 'github.com:7', 'strong', $1, 5, 0),
		('repo', 'acme/app', '', $2, 7, 0), ('repo', 'other/x', '', $1, 3, 0)`, at, at.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	open := reserve(t, db, "s-m1", 300, at)
	var moved int64
	if err := db.pool.QueryRow(ctx, `INSERT INTO usage_reservations (repo, start_id, kind, high_end, created, org_key, project_key)
		VALUES ('zed/app', 's-m2', 'task', 70, $1, 'github.com:1', $2) RETURNING id`, at, projectOne).Scan(&moved); err != nil {
		t.Fatal(err)
	}
	sql, err := oldMigration("migrations/0095_repo_budget_levels.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	all := allBuckets(t, db)
	if len(all) != 3 {
		t.Errorf("buckets after the migration: %v, want 3 rows", all)
	}
	if rep, as := bucketSum(t, db, BudgetRepo, "github.com:7"); rep != 22 || as != 1 {
		t.Errorf("under the key: %v reported, %v assumed; want 22 and 1", rep, as)
	}
	if rep, _ := bucketSum(t, db, BudgetRepo, "acme/app"); rep != 0 {
		t.Errorf("left under the name: %v, want none", rep)
	}
	if rep, _ := bucketSum(t, db, BudgetRepo, "other/x"); rep != 3 {
		t.Errorf("a name without a key: %v, want its 3 kept", rep)
	}
	read := func(id int64) levelKeys {
		t.Helper()
		var k levelKeys
		if err := db.pool.QueryRow(ctx, `SELECT org_key, project_key, repo_key FROM usage_reservations WHERE id = $1`, id).Scan(&k.org, &k.project, &k.repo); err != nil {
			t.Fatal(err)
		}
		return k
	}
	if got := read(open); got.repo != "github.com:7" {
		t.Errorf("open reservation: %+v, want the repository's key", got)
	}
	if got, want := read(moved), (levelKeys{org: "github.com:2"}); got != want {
		t.Errorf("reservation put in another organization's project: %+v, want %+v", got, want)
	}
	// Run again, it changes nothing.
	if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
	if rep, _ := bucketSum(t, db, BudgetRepo, "github.com:7"); rep != 22 {
		t.Errorf("after running it again: %v, want 22", rep)
	}
}

// TestRepoBudgetOldNamesMigration: migration 0096 moves the buckets kept
// under a repository's name from before a rename made before 0095 to the
// key its reservations under that name were made with (#2958). A name in
// use now, a name with two keys and a key without a known ID stay as they
// are, so nothing counts less where it counts now.
func TestRepoBudgetOldNamesMigration(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 19, 10, 0, 0, 0, time.UTC)
	addRepo(t, db, "acme/web", "7") // was acme/app
	addRepo(t, db, "acme/old", "9") // a name 8 had before
	if _, err := db.pool.Exec(ctx, `INSERT INTO usage_reservations (repo, start_id, kind, high_end, created, released_at, repo_key) VALUES
		('Acme/App', 's-1', 'task', 10, $1, $1, 'github.com:7'), ('acme/app', 's-2', 'task', 10, $1, NULL, 'github.com:7'),
		('acme/old', 's-3', 'task', 10, $1, $1, 'github.com:8'),
		('acme/two', 's-4', 'task', 10, $1, $1, 'github.com:10'), ('acme/two', 's-5', 'task', 10, $1, $1, 'github.com:11'),
		('acme/gone', 's-6', 'task', 10, $1, $1, 'github.com:-'), ('acme/none', 's-7', 'task', 10, $1, $1, '')`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported, assumed) VALUES
		('repo', 'Acme/App', 'strong', $1, 10, 1), ('repo', 'github.com:7', 'strong', $1, 5, 0), ('repo', 'acme/app', '', $2, 7, 0),
		('repo', 'acme/old', '', $1, 3, 0), ('repo', 'acme/two', '', $1, 4, 0), ('repo', 'acme/gone', '', $1, 6, 0),
		('repo', 'acme/none', '', $1, 8, 0), ('org', 'acme/app', '', $1, 9, 0)`, at, at.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	sql, err := fs.ReadFile(migrations, "migrations/0096_repo_budget_old_names_levels.sql")
	if err != nil {
		t.Fatal(err)
	}
	for run := range 2 { // run again, it changes nothing
		if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatal(err)
		}
		if rep, as := bucketSum(t, db, BudgetRepo, "github.com:7"); rep != 22 || as != 1 {
			t.Errorf("run %d, under the key: %v reported, %v assumed; want 22 and 1", run, rep, as)
		}
		for name, want := range map[string]float64{"acme/app": 0, "acme/old": 3, "acme/two": 4, "acme/gone": 6, "acme/none": 8} {
			if rep, _ := bucketSum(t, db, BudgetRepo, name); rep != want {
				t.Errorf("run %d, under %s: %v, want %v", run, name, rep, want)
			}
		}
		if rep, _ := bucketSum(t, db, BudgetRepo, "github.com:8"); rep != 0 {
			t.Errorf("run %d, a name in use now moved to its earlier key: %v, want none", run, rep)
		}
		if rep, _ := bucketSum(t, db, BudgetOrg, "acme/app"); rep != 9 {
			t.Errorf("run %d, another level's bucket: %v, want its 9 kept", run, rep)
		}
	}
}
