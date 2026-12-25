package store

import (
	"context"
	"fmt"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/integration/plans"
)

func TestPlanOfNone(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	_, ok, err := db.PlanOf(context.Background(), "acme")
	if err != nil || ok {
		t.Fatalf("PlanOf with no row = ok %v, err %v; want false, nil", ok, err)
	}
}

func TestApplyPlanChangeReplay(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	c := plans.Change{EventID: "evt_1", Org: "Acme", Plan: plans.Plan{Name: "Pro", MergesPerMonth: 3000, HostedChecks: 1000}, At: at}
	applied, err := db.ApplyPlanChange(ctx, c)
	if err != nil || !applied {
		t.Fatalf("first apply = %v, %v; want true, nil", applied, err)
	}
	c.Plan = plans.Plan{Name: "Team"}
	applied, err = db.ApplyPlanChange(ctx, c)
	if err != nil || applied {
		t.Fatalf("replayed apply = %v, %v; want false, nil", applied, err)
	}
	p, ok, err := db.PlanOf(ctx, "acme")
	if err != nil || !ok || p.Name != "Pro" || p.MergesPerMonth != 3000 || p.HostedChecks != 1000 {
		t.Fatalf("PlanOf = %+v, %v, %v; want the first change's Pro plan", p, ok, err)
	}
}

func TestApplyPlanChangeOlderIgnored(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	if _, err := db.ApplyPlanChange(ctx, plans.Change{EventID: "b", Org: "acme", Plan: plans.Plan{Name: "Team"}, At: at}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ApplyPlanChange(ctx, plans.Change{EventID: "a", Org: "acme", Plan: plans.Plan{Name: "Free", MergesPerMonth: 300}, At: at.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	p, _, _ := db.PlanOf(ctx, "acme")
	if p.Name != "Team" {
		t.Fatalf("an older event out of order changed the plan to %q; want Team kept", p.Name)
	}
}

// A change that ends a plan applies only when it ends the plan in force:
// cancelling an old subscription after moving to another one changes
// nothing.
func TestEndedOtherRefIgnored(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	team := plans.Change{EventID: "a", Org: "acme", Ref: "sub_team", Plan: plans.Plan{Name: "Team"}, At: at}
	if _, err := db.ApplyPlanChange(ctx, team); err != nil {
		t.Fatal(err)
	}
	old := plans.Change{EventID: "b", Org: "acme", Ref: "sub_pro", Ends: true, Plan: plans.Plan{Name: "Free", MergesPerMonth: 300}, At: at.Add(time.Hour)}
	if _, err := db.ApplyPlanChange(ctx, old); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := db.PlanOf(ctx, "acme"); p.Name != "Team" {
		t.Fatalf("the old subscription's end changed the plan to %q; want Team kept", p.Name)
	}
	end := plans.Change{EventID: "c", Org: "acme", Ref: "sub_team", Ends: true, Plan: plans.Plan{Name: "Free", MergesPerMonth: 300}, At: at.Add(2 * time.Hour)}
	if _, err := db.ApplyPlanChange(ctx, end); err != nil {
		t.Fatal(err)
	}
	if p, _, _ := db.PlanOf(ctx, "acme"); p.Name != "Free" {
		t.Fatalf("the current subscription's end: plan %q; want Free", p.Name)
	}
}

// applyPro saves event id moving acme to a paid Pro plan (subscription
// sub_1) at at.
func applyPro(t *testing.T, db *DB, id string, at time.Time) {
	t.Helper()
	pro := plans.Plan{Name: "Pro", MergesPerMonth: 3000, Paid: true}
	if _, err := db.ApplyPlanChange(context.Background(), plans.Change{EventID: id, Org: "acme", Plan: pro, At: at, Ref: "sub_1"}); err != nil {
		t.Fatal(err)
	}
}

// A paid plan is saved as paid and read back so.
func TestPlanPaidSaved(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	applyPro(t, db, "p1", at)
	p, ok, err := db.PlanOf(ctx, "acme")
	if err != nil || !ok || !p.Paid {
		t.Fatalf("PlanOf = %+v, %v, %v; want a paid plan", p, ok, err)
	}
}

// What a plan includes (#719) is saved and read back, and a later change
// that leaves it out turns it off again; a row saved before the columns
// existed reads as including neither.
func TestPlanFeaturesSaved(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	both := plans.Plan{Name: "Big", CompanySignIn: true, AuditLog: true}
	if _, err := db.ApplyPlanChange(ctx, plans.Change{EventID: "f1", Org: "Acme", Plan: both, At: at}); err != nil {
		t.Fatal(err)
	}
	if p, ok, err := db.PlanOf(ctx, "acme"); err != nil || !ok || !p.CompanySignIn || !p.AuditLog {
		t.Fatalf("PlanOf = %+v, %v, %v; want both included", p, ok, err)
	}
	if s, err := db.PlanStanding(ctx, "acme"); err != nil || !s.Own.CompanySignIn || !s.Own.AuditLog {
		t.Fatalf("PlanStanding = %+v, %v; want both on its own plan", s, err)
	}
	audit := plans.Plan{Name: "Mid", AuditLog: true}
	if _, err := db.ApplyPlanChange(ctx, plans.Change{EventID: "f2", Org: "acme", Plan: audit, At: at.Add(time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if p, _, err := db.PlanOf(ctx, "acme"); err != nil || p.CompanySignIn || !p.AuditLog {
		t.Fatalf("after a change without company sign-in, PlanOf = %+v, %v", p, err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO org_plans (org, name, merges_per_month, hosted_checks, changed_at) VALUES ('old', 'Old', 0, 0, $1)`, at); err != nil {
		t.Fatal(err)
	}
	if p, ok, err := db.PlanOf(ctx, "old"); err != nil || !ok || p.CompanySignIn || p.AuditLog {
		t.Fatalf("a plan saved before = %+v, %v, %v; want neither included", p, ok, err)
	}
}

// A plan change starts the month's grace afresh: an organization that used
// its grace on Free and then upgrades gets its 7 days again at the new cap.
func TestPlanChangeResetsGrace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	day3 := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	if _, err := db.GraceStart(ctx, "acme", day3, day3); err != nil {
		t.Fatal(err)
	}
	day12 := day3.AddDate(0, 0, 9)
	applyPro(t, db, "up", day12)
	day25 := day3.AddDate(0, 0, 22)
	got, err := db.GraceStart(ctx, "acme", day25, day25)
	if err != nil || !got.Equal(day25) {
		t.Fatalf("grace after the upgrade starts %v (%v); want a new one on day 25", got, err)
	}
}

// A renewal (the same plan again) keeps the grace already running.
func TestSamePlanKeepsGrace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	day3 := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	applyPro(t, db, "a", day3.Add(-time.Hour))
	if _, err := db.GraceStart(ctx, "acme", day3, day3); err != nil {
		t.Fatal(err)
	}
	applyPro(t, db, "b", day3.Add(time.Hour))
	later := day3.AddDate(0, 0, 2)
	got, err := db.GraceStart(ctx, "acme", later, later)
	if err != nil || !got.Equal(day3) {
		t.Fatalf("grace after a renewal starts %v (%v); want the first one, day 3", got, err)
	}
}

// A move to a smaller cap (a downgrade, or a cancellation back to Free)
// keeps the grace already running: only a bigger cap starts a fresh one.
func TestDowngradeKeepsGrace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	day3 := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	applyPro(t, db, "a", day3.Add(-time.Hour))
	if _, err := db.GraceStart(ctx, "acme", day3, day3); err != nil {
		t.Fatal(err)
	}
	free := plans.Change{EventID: "down", Org: "acme", Plan: plans.Plan{Name: "Free", MergesPerMonth: 300}, At: day3.Add(time.Hour), Ref: "sub_1", Ends: true}
	if _, err := db.ApplyPlanChange(ctx, free); err != nil {
		t.Fatal(err)
	}
	later := day3.AddDate(0, 0, 2)
	got, err := db.GraceStart(ctx, "acme", later, later)
	if err != nil || !got.Equal(day3) {
		t.Fatalf("grace after a downgrade starts %v (%v); want the first one, day 3", got, err)
	}
}

// Moving from a capped plan to one with no cap (0) counts as bigger.
func TestNoCapIsBigger(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	day3 := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	applyPro(t, db, "a", day3.Add(-time.Hour))
	if _, err := db.GraceStart(ctx, "acme", day3, day3); err != nil {
		t.Fatal(err)
	}
	big := plans.Change{EventID: "big", Org: "acme", Plan: plans.Plan{Name: "Team", MergesPerMonth: 0, Paid: true}, At: day3.Add(time.Hour), Ref: "sub_2"}
	if _, err := db.ApplyPlanChange(ctx, big); err != nil {
		t.Fatal(err)
	}
	later := day3.AddDate(0, 0, 2)
	got, err := db.GraceStart(ctx, "acme", later, later)
	if err != nil || !got.Equal(later) {
		t.Fatalf("grace after moving to no cap starts %v (%v); want a fresh one", got, err)
	}
}

// fabrikamWS is a workspace holding the code accounts acme and beta.
const fabrikamWS = "01900000-0000-7000-8000-0000000080a1"

// workspaceOf puts the code accounts logins (github.com, IDs from 801) in
// one workspace, fabrikamWS.
func workspaceOf(t *testing.T, db *DB, logins ...string) {
	t.Helper()
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO workspaces (id, name, slug) VALUES ($1, 'Fabrikam', 'fabrikam')`, fabrikamWS); err != nil {
		t.Fatal(err)
	}
	for i, l := range logins {
		id := fmt.Sprint(801 + i)
		if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', $1, $2)`, id, l); err != nil {
			t.Fatal(err)
		}
		if _, err := db.pool.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id) VALUES ('github.com', $1, $2)`, id, fabrikamWS); err != nil {
			t.Fatal(err)
		}
	}
}

// change saves one plan event and reports whether it was new.
func change(t *testing.T, db *DB, c plans.Change) bool {
	t.Helper()
	return noErr[bool](t)(db.ApplyPlanChange(context.Background(), c))
}

// noErr passes a call's value through, failing t at once on its error.
func noErr[T any](t *testing.T) func(T, error) T {
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// joinedRows is the one text column q returns, rows joined by a space.
func joinedRows(t *testing.T, db *DB, q string) string {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), q)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(noErr[[]string](t)(pgx.CollectRows(rows, pgx.RowTo[string])), " ")
}

// planNames is the plan each of orgs uses, by name.
func planNames(t *testing.T, db *DB, orgs ...string) string {
	t.Helper()
	var out []string
	for _, o := range orgs {
		p, ok, err := db.PlanOf(context.Background(), o)
		if err != nil {
			t.Fatal(err)
		}
		if !ok {
			p.Name = "-"
		}
		out = append(out, o+":"+p.Name)
	}
	return strings.Join(out, " ")
}

var (
	wsFree = plans.Plan{Name: "Free", MergesPerMonth: 300}
	wsPro  = plans.Plan{Name: "Pro", MergesPerMonth: 3000, Paid: true}
	wsTeam = plans.Plan{Name: "Team", Paid: true}
)

// One paid and one free account in a workspace: both use the paid plan,
// whichever was saved first; an account in no workspace keeps its own.
func TestWorkspacePlanPaidAndFree(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	workspaceOf(t, db, "acme", "Beta")
	change(t, db, plans.Change{EventID: "1", Org: "acme", Plan: wsFree, At: at})
	change(t, db, plans.Change{EventID: "2", Org: "beta", Plan: wsPro, At: at, Ref: "sub_b"})
	change(t, db, plans.Change{EventID: "3", Org: "acme", Plan: wsFree, At: at.Add(time.Hour)})
	change(t, db, plans.Change{EventID: "4", Org: "solo", Plan: wsFree, At: at})
	if got, want := planNames(t, db, "acme", "BETA", "solo", "nobody"), "acme:Pro BETA:Pro solo:Free nobody:-"; got != want {
		t.Fatalf("plans %s; want %s", got, want)
	}
	s, err := db.PlanStanding(context.Background(), "acme")
	if err != nil || s.From != "beta" || !s.OwnHas || s.Own.Name != "Free" || len(s.AlsoPaid) != 0 {
		t.Fatalf("acme's standing %+v (%v); want beta's Pro in use, its own Free, nobody paying twice", s, err)
	}
}

// Two paid accounts: the workspace keeps the first, and a change, a
// replay and an end of the other one don't touch it; the other is named
// as paying twice.
func TestWorkspacePlanTwoPaid(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	workspaceOf(t, db, "acme", "beta")
	change(t, db, plans.Change{EventID: "1", Org: "acme", Plan: wsPro, At: at, Ref: "sub_a"})
	change(t, db, plans.Change{EventID: "2", Org: "beta", Plan: wsTeam, At: at.Add(time.Hour), Ref: "sub_b"})
	if got, want := planNames(t, db, "acme", "beta"), "acme:Pro beta:Pro"; got != want {
		t.Fatalf("after beta pays too: %s; want %s (the kept one)", got, want)
	}
	s, err := db.PlanStanding(context.Background(), "beta")
	if err != nil || s.From != "acme" || s.Own.Name != "Team" || strings.Join(s.AlsoPaid, ",") != "beta" {
		t.Fatalf("beta's standing %+v (%v); want acme's Pro in use and beta paying twice", s, err)
	}
	bigger := plans.Plan{Name: "Enterprise", Paid: true, HostedChecks: 9000}
	change(t, db, plans.Change{EventID: "3", Org: "beta", Plan: bigger, At: at.Add(2 * time.Hour), Ref: "sub_b"})
	if change(t, db, plans.Change{EventID: "3", Org: "beta", Plan: bigger, At: at.Add(2 * time.Hour), Ref: "sub_b"}) {
		t.Fatal("a replayed event was applied again")
	}
	change(t, db, plans.Change{EventID: "4", Org: "beta", Plan: wsFree, At: at.Add(3 * time.Hour), Ref: "sub_b", Ends: true})
	if got, want := planNames(t, db, "acme", "beta"), "acme:Pro beta:Pro"; got != want {
		t.Fatalf("after beta's own changes: %s; want %s", got, want)
	}
}

// Plans saved before their accounts are in a workspace: the workspace
// keeps the one it uses when the first change comes, so a change to the
// other one doesn't take it over.
func TestWorkspacePlanMadeAfterPlans(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	change(t, db, plans.Change{EventID: "1", Org: "acme", Plan: wsPro, At: at, Ref: "sub_a"})
	change(t, db, plans.Change{EventID: "2", Org: "beta", Plan: plans.Plan{Name: "Small", MergesPerMonth: 2000, Paid: true}, At: at, Ref: "sub_b"})
	workspaceOf(t, db, "acme", "beta")
	if got, want := planNames(t, db, "acme", "beta"), "acme:Pro beta:Pro"; got != want {
		t.Fatalf("after the workspace is made: %s; want %s", got, want)
	}
	change(t, db, plans.Change{EventID: "3", Org: "beta", Plan: wsTeam, At: at.Add(time.Hour), Ref: "sub_b"})
	if got, want := planNames(t, db, "acme", "beta"), "acme:Pro beta:Pro"; got != want {
		t.Fatalf("after beta's own plan changes: %s; want %s (the one in use before)", got, want)
	}
	if got, want := joinedRows(t, db, `SELECT org FROM workspace_plans`), "acme"; got != want {
		t.Fatalf("kept %q; want %q", got, want)
	}
}

// The kept plan ends while another is paid: the other takes over, so the
// workspace never drops to Free.
func TestWorkspacePlanKeptEnds(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	at := time.Date(2027, 1, 5, 10, 0, 0, 0, time.UTC)
	workspaceOf(t, db, "acme", "beta")
	change(t, db, plans.Change{EventID: "1", Org: "acme", Plan: wsTeam, At: at, Ref: "sub_a"})
	change(t, db, plans.Change{EventID: "2", Org: "beta", Plan: wsPro, At: at, Ref: "sub_b"})
	change(t, db, plans.Change{EventID: "3", Org: "acme", Plan: wsFree, At: at.Add(time.Hour), Ref: "sub_a", Ends: true})
	if got, want := planNames(t, db, "acme", "beta"), "acme:Pro beta:Pro"; got != want {
		t.Fatalf("after the kept plan ended: %s; want %s", got, want)
	}
	// acme pays again: beta's plan stays the one in use.
	change(t, db, plans.Change{EventID: "4", Org: "acme", Plan: wsTeam, At: at.Add(2 * time.Hour), Ref: "sub_a2"})
	if got, want := planNames(t, db, "acme", "beta"), "acme:Pro beta:Pro"; got != want {
		t.Fatalf("after acme pays again: %s; want %s", got, want)
	}
}

// A bigger cap on the plan in use starts the grace of every account in
// the workspace afresh; a change to a plan the workspace doesn't use
// keeps it.
func TestWorkspacePlanGrace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	day3 := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	workspaceOf(t, db, "acme", "beta")
	change(t, db, plans.Change{EventID: "1", Org: "acme", Plan: wsPro, At: day3.Add(-time.Hour), Ref: "sub_a"})
	if _, err := db.GraceStart(ctx, "beta", day3, day3); err != nil {
		t.Fatal(err)
	}
	change(t, db, plans.Change{EventID: "2", Org: "beta", Plan: wsTeam, At: day3.Add(time.Hour), Ref: "sub_b"})
	day5 := day3.AddDate(0, 0, 2)
	if got, err := db.GraceStart(ctx, "acme", day5, day5); err != nil || !got.Equal(day3) {
		t.Fatalf("grace after a change to the plan not in use starts %v (%v); want day 3 kept", got, err)
	}
	change(t, db, plans.Change{EventID: "3", Org: "acme", Plan: wsTeam, At: day5.Add(time.Hour), Ref: "sub_a"})
	day6 := day3.AddDate(0, 0, 3)
	if got, err := db.GraceStart(ctx, "beta", day6, day6); err != nil || !got.Equal(day6) {
		t.Fatalf("grace after the plan in use lost its cap starts %v (%v); want a fresh one on day 6", got, err)
	}
}

// A plan, count or grace that can't be read is an error, never a plan of
// none or a zero count: the dispatcher then holds new work (fail closed).
func TestWorkspacePlanUnread(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	now := time.Date(2027, 1, 3, 10, 0, 0, 0, time.UTC)
	if _, _, err := db.PlanOf(ctx, "acme"); err == nil {
		t.Error("PlanOf on a lost connection: no error")
	}
	if _, err := db.OrgMonthMerges(ctx, "acme", now); err == nil {
		t.Error("OrgMonthMerges on a lost connection: no error")
	}
	if _, err := db.GraceStart(ctx, "acme", now, now); err == nil {
		t.Error("GraceStart on a lost connection: no error")
	}
}

// workspacePlansMigration is migration 0210's file name.
const workspacePlansMigration = "migrations/0210_workspace_plans.sql"

// Migration 0210 on fixed data: each workspace keeps its highest saved
// plan (a paid one before a free one, no cap before a cap), an account
// in no workspace keeps none, and running it again changes nothing.
func TestWorkspacePlansMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspacePlansMigration)); err != nil {
		t.Fatal(err)
	}
	seedWorkspacePlans(t, db)
	sql, err := fs.ReadFile(migrations, workspacePlansMigration)
	if err != nil {
		t.Fatal(err)
	}
	kept := func() string {
		t.Helper()
		return joinedRows(t, db, `SELECT workspace_id::text || '=' || org FROM workspace_plans ORDER BY 1`)
	}
	want := "01900000-0000-7000-8000-0000000080a1=beta 01900000-0000-7000-8000-0000000080a2=delta"
	for run := 1; run <= 2; run++ {
		if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if got := kept(); got != want {
			t.Fatalf("run %d: kept %s; want %s", run, got, want)
		}
	}
	// PlanOf reads the columns of later migrations too (#719).
	features, err := fs.ReadFile(migrations, "migrations/0213_plan_features.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, string(features)); err != nil {
		t.Fatal(err)
	}
	if got, want := planNames(t, db, "acme", "gamma", "solo"), "acme:Pro gamma:Team solo:Free"; got != want {
		t.Fatalf("plans after the migration: %s; want %s", got, want)
	}
	// A deleted workspace takes its kept plan with it.
	if _, err := db.pool.Exec(ctx, `DELETE FROM workspaces WHERE id = '01900000-0000-7000-8000-0000000080a2'`); err != nil {
		t.Fatal(err)
	}
	if got, want := kept(), "01900000-0000-7000-8000-0000000080a1=beta"; got != want {
		t.Fatalf("after a workspace is deleted: kept %s; want %s", got, want)
	}
}

// Migration 0210 runs in one transaction: when it fails, nothing of it
// is left, the plans saved before are whole, it isn't recorded as run,
// and the error names it.
func TestWorkspacePlansMigrationFails(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspacePlansMigration)); err != nil {
		t.Fatal(err)
	}
	seedWorkspacePlans(t, db)
	files := migrationsBefore(workspacePlansMigration)
	sql, err := fs.ReadFile(migrations, workspacePlansMigration)
	if err != nil {
		t.Fatal(err)
	}
	files[workspacePlansMigration] = &fstest.MapFile{Data: append(sql, "\nSELECT 1 / 0;\n"...)}
	err = db.migrateFrom(ctx, files)
	if err == nil || !strings.Contains(err.Error(), workspacePlansMigration) {
		t.Fatalf("a failing migration: %v; want an error naming %s", err, workspacePlansMigration)
	}
	var table *string
	var plansLeft, recorded int
	if err := db.pool.QueryRow(ctx, `SELECT to_regclass('workspace_plans')::text,
		(SELECT count(*) FROM org_plans), (SELECT count(*) FROM schema_migrations WHERE name = $1)`, workspacePlansMigration).Scan(&table, &plansLeft, &recorded); err != nil {
		t.Fatal(err)
	}
	if table != nil || plansLeft != 5 || recorded != 0 {
		t.Fatalf("after the failure: table %v, %d plans, recorded %d; want no table, the 5 plans, not recorded", table, plansLeft, recorded)
	}
}

// seedWorkspacePlans saves, before migration 0210, two workspaces and an
// account in none: fabrikamWS with acme (Free) and beta (Pro, paid), a
// second with gamma (Pro, paid) and delta (Team, paid, no cap), and solo
// (Free).
func seedWorkspacePlans(t *testing.T, db *DB) {
	t.Helper()
	ctx := context.Background()
	for _, q := range []string{
		`INSERT INTO workspaces (id, name, slug) VALUES ('` + fabrikamWS + `', 'Fabrikam', 'fabrikam'),
			('01900000-0000-7000-8000-0000000080a2', 'Contoso', 'contoso')`,
		`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '801', 'Acme'), ('github.com', '802', 'beta'),
			('github.com', '803', 'gamma'), ('github.com', '804', 'delta'), ('github.com', '805', 'solo')`,
		`INSERT INTO workspace_sources (host, owner_id, org_id) VALUES ('github.com', '801', '` + fabrikamWS + `'),
			('github.com', '802', '` + fabrikamWS + `'), ('github.com', '803', '01900000-0000-7000-8000-0000000080a2'),
			('github.com', '804', '01900000-0000-7000-8000-0000000080a2')`,
		`INSERT INTO org_plans (org, name, merges_per_month, hosted_checks, changed_at, paid) VALUES
			('acme', 'Free', 300, 0, now(), false), ('beta', 'Pro', 3000, 100, now(), true),
			('gamma', 'Pro', 3000, 100, now(), true), ('delta', 'Team', 0, 500, now(), true),
			('solo', 'Free', 300, 0, now(), false)`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
}
