package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration/plans"
)

// run runs one statement, failing t on its error.
func run(t *testing.T, db *DB, sql string, args ...any) {
	t.Helper()
	noErr[any](t)(db.pool.Exec(context.Background(), sql, args...))
}

// nameAccount saves account id (github.com) under login, as any path that
// learns it does (host_owners).
func nameAccount(t *testing.T, db *DB, id, login string) {
	t.Helper()
	run(t, db, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', $1, $2)
		ON CONFLICT (host, owner_id) DO UPDATE SET owner_login = EXCLUDED.owner_login`, id, login)
}

// seedAccount saves everything kept by an account's login for acme.
func seedAccount(t *testing.T, db *DB, at time.Time) {
	t.Helper()
	ctx := context.Background()
	applyPro(t, db, "p1", at)
	if err := db.AddOrgMerge(ctx, "acme/app", 1, at); err != nil {
		t.Fatal(err)
	}
	noErr[time.Time](t)(db.GraceStart(ctx, "acme", at, at))
	if _, _, err := db.AddOrgKey(ctx, "acme", "k1", []byte("wrapped")); err != nil {
		t.Fatal(err)
	}
	run(t, db, `INSERT INTO connection_log (org, connection_id, integration, at, method, write, outcome) VALUES ('acme', 'c1', 'x', $1, 'GET', false, 'ok')`, at)
	run(t, db, `INSERT INTO connection_log_counts (org, n) VALUES ('acme', 1)`)
	run(t, db, `INSERT INTO recovery_counts (kind, owner, period, n) VALUES ('checks', 'model:acme:c1', $1, 4)`, at)
}

// accountRows is which names hold rows, one letter per table: plan,
// merges, grace, key, log, log count, checks.
func accountRows(t *testing.T, db *DB) string {
	t.Helper()
	return joinedRows(t, db, `SELECT org || '=' || string_agg(w, '' ORDER BY n) FROM (
		SELECT org, 'P' w, 1 n FROM org_plans UNION ALL SELECT org, 'M', 2 FROM org_month_merges
		UNION ALL SELECT org, 'C', 3 FROM org_month_merge_counts UNION ALL SELECT org, 'G', 4 FROM org_cap_grace
		UNION ALL SELECT org, 'K', 5 FROM org_keys UNION ALL SELECT org, 'L', 6 FROM connection_log
		UNION ALL SELECT org, 'N', 7 FROM connection_log_counts
		UNION ALL SELECT substr(owner, 7, length(owner) - 9), 'R', 8 FROM recovery_counts) x GROUP BY org ORDER BY org`)
}

// A renamed account keeps its plan, this month's count and grace, its
// sealing key, its connections' log and its helper checks; the account
// that takes its old name gets none of them.
func TestAccountRowsFollowRename(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	nameAccount(t, db, "1", "Acme")
	seedAccount(t, db, at)
	if changed, err := db.RenameHostOrg(ctx, "github.com", "1", "Acme", "Acme-Co"); err != nil || !changed {
		t.Fatalf("RenameHostOrg = %v, %v", changed, err)
	}
	if got, want := accountRows(t, db), "acme-co=PMCGKLNR"; got != want {
		t.Fatalf("after the rename: %s; want %s", got, want)
	}
	// The same merge delivered again under the new name counts once.
	if err := db.AddOrgMerge(ctx, "acme-co/app", 1, at); err != nil {
		t.Fatal(err)
	}
	if n := noErr[int](t)(db.OrgMonthMerges(ctx, "acme-co", at)); n != 1 {
		t.Errorf("merges after the rename: %d; want 1", n)
	}
	nameAccount(t, db, "2", "acme")
	if got, want := planNames(t, db, "acme", "acme-co"), "acme:- acme-co:Pro"; got != want {
		t.Errorf("plans: %s; want %s", got, want)
	}
	if id, _, err := db.AddOrgKey(ctx, "acme", "k2", []byte("other")); err != nil || id != "k2" {
		t.Errorf("the new acme's key = %q, %v; want its own", id, err)
	}
}

// A rename Mergepace never heard of: the account seen next under the old
// name gets none of the first one's rows, which wait for the first one's
// new name and come back with it.
func TestAccountRowsNameTaken(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	nameAccount(t, db, "1", "acme")
	seedAccount(t, db, at)
	nameAccount(t, db, "2", "acme")
	if got, want := accountRows(t, db), "-id:github.com:1=PMCGKLNR"; got != want {
		t.Fatalf("after the name was taken: %s; want %s", got, want)
	}
	if got, want := planNames(t, db, "acme"), "acme:-"; got != want {
		t.Fatalf("plans: %s; want %s", got, want)
	}
	// Its provider's events still reach it meanwhile, by its ID.
	team := plans.Change{EventID: "e2", Org: plans.AccountRef("github.com", "1"), Ref: "sub_1", Plan: wsTeam, At: at.Add(time.Hour)}
	if !change(t, db, team) {
		t.Fatal("an event for an account with no known name wasn't applied")
	}
	nameAccount(t, db, "1", "acme-co")
	// No grace: the bigger plan ended it, as any upgrade does.
	if got, want := accountRows(t, db), "acme-co=PMCKLNR"; got != want {
		t.Fatalf("after its new name: %s; want %s", got, want)
	}
	if got, want := planNames(t, db, "acme", "acme-co"), "acme:- acme-co:Team"; got != want {
		t.Fatalf("plans: %s; want %s", got, want)
	}
}

// A provider's event names the account by its ID, so it lands on the
// account whatever it is called by then.
func TestApplyPlanChangeByAccount(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	workspaceOf(t, db, "acme", "beta") // IDs 801 and 802
	acme := plans.AccountRef("github.com", "801")
	change(t, db, plans.Change{EventID: "e1", Org: acme, Ref: "sub_1", Plan: wsPro, At: at})
	if got, want := planNames(t, db, "acme", "beta"), "acme:Pro beta:Pro"; got != want {
		t.Fatalf("plans: %s; want %s", got, want)
	}
	if _, err := db.RenameHostOrg(ctx, "github.com", "801", "acme", "acme-co"); err != nil {
		t.Fatal(err)
	}
	change(t, db, plans.Change{EventID: "e2", Org: acme, Ref: "sub_1", Plan: wsTeam, At: at.Add(time.Hour)})
	if got, want := planNames(t, db, "acme", "acme-co", "beta"), "acme:- acme-co:Team beta:Team"; got != want {
		t.Fatalf("plans after the rename: %s; want %s", got, want)
	}
	if s := noErr[plans.Standing](t)(db.PlanStanding(ctx, "beta")); s.From != "acme-co" {
		t.Fatalf("the plan is from %q; want acme-co", s.From)
	}
}

// Two accounts named the same for a moment, by an old delivery sent again:
// once the first has its real name back, the second has its rows again.
func TestAccountRowsNameGivenBack(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	nameAccount(t, db, "1", "acme-co")
	nameAccount(t, db, "2", "acme")
	seedAccount(t, db, at)
	nameAccount(t, db, "1", "acme")
	if got, want := planNames(t, db, "acme"), "acme:-"; got != want {
		t.Fatalf("plans while both have the name: %s; want %s", got, want)
	}
	nameAccount(t, db, "1", "acme-co")
	if got, want := accountRows(t, db), "acme=PMCGKLNR"; got != want {
		t.Fatalf("after the first has its name back: %s; want %s", got, want)
	}
}
