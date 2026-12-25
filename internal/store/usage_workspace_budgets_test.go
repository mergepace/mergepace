package store

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/usage"
)

// workspaceBudgetsMigration is migration 0212's file name.
const workspaceBudgetsMigration = "migrations/0212_workspace_budgets.sql"

// The fixed data of the workspace budget tests: workspace fabrikamWS with
// two code accounts, acme (github.com:1) and beta (github.com:2). Project
// One has a budget in the middle of its period and holds acme/app
// (github.com:7) and beta/web (github.com:8); project Two set its budgets
// to none.
var (
	sharedApp = Repository{Host: "github.com", OwnerID: "1", RepoID: "7", OwnerLogin: "acme", Name: "acme/app"}
	sharedWeb = Repository{Host: "github.com", OwnerID: "2", RepoID: "8", OwnerLogin: "beta", Name: "beta/web"}
	sharedNew = Repository{Host: "github.com", OwnerID: "1", RepoID: "9", OwnerLogin: "acme", Name: "acme/new"}
)

// sharedBudgetAt is project One's budget: 1,000 every 5 hours.
var sharedBudgetAt = settings.Budget{Amount: 1000, Window: settings.WindowRolling, Hours: 5}

// seedWorkspaceBudgets saves the fixed data before migration 0212, with
// project One's spend (200 in a bucket half an hour before now) and two
// open reservations made in it: acme/app's by its key (300) and beta/web's
// before its key was known, by the project (100); and one of a repository
// in neither (50), which counts in no workspace budget.
func seedWorkspaceBudgets(t *testing.T, db *DB, now time.Time) {
	t.Helper()
	ctx := context.Background()
	one, err := json.Marshal(settings.Budgets{sharedBudgetAt})
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []struct {
		sql  string
		args []any
	}{
		{`INSERT INTO workspaces (id, name, slug) VALUES ($1, 'Fabrikam', 'fabrikam')`, []any{fabrikamWS}},
		{`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '1', 'acme'), ('github.com', '2', 'beta')`, nil},
		{`INSERT INTO workspace_sources (host, owner_id, org_id) VALUES ('github.com', '1', $1), ('github.com', '2', $1)`, []any{fabrikamWS}},
		{`INSERT INTO projects (id, host, owner_id, name, org_id) VALUES ($1, 'github.com', '1', 'One', $3), ($2, 'github.com', '1', 'Two', $3)`,
			[]any{projectOne, projectTwo, fabrikamWS}},
		{`INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '7', $1, 'acme/app'), ('github.com', '8', $1, 'beta/web')`,
			[]any{projectOne}},
		{`INSERT INTO level_settings (level_kind, level_key, setting, value, lock, version) VALUES
			('project', $1, 'usage_budgets', $3, 'open', 3), ('project', $2, 'usage_budgets', '[]', 'open', 2)`,
			[]any{projectOne, projectTwo, string(one)}},
		{`INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported, assumed) VALUES ('project', $1, '', $2, 200, 0)`,
			[]any{projectOne, usage.BucketStart(now.Add(-30 * time.Minute))}},
		{`INSERT INTO usage_reservations (repo, start_id, kind, high_end, created, project_key, repo_key) VALUES
			('acme/app', 's-w1', 'task', 300, $2, $1, 'github.com:7'), ('beta/web', 's-w2', 'task', 100, $2, $1, ''),
			('other/x', 's-w9', 'task', 50, $2, '', 'github.com:99')`,
			[]any{projectOne, now.Add(-10 * time.Minute)}},
	} {
		if _, err := db.pool.Exec(ctx, q.sql, q.args...); err != nil {
			t.Fatalf("%s: %v", q.sql, err)
		}
	}
}

// migratedWorkspaceBudgets is a database with the fixed data, migrated.
func migratedWorkspaceBudgets(t *testing.T, now time.Time) *DB {
	t.Helper()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceBudgetsMigration)); err != nil {
		t.Fatal(err)
	}
	seedWorkspaceBudgets(t, db, now)
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	return db
}

// sharedOne is project One's budget as a workspace budget in a chain.
func sharedOne() ReserveBudget {
	return ReserveBudget{Level: BudgetLevel{Kind: BudgetShared, Key: projectOne},
		Budget: usage.ChainBudget{Level: projectOne, Budget: sharedBudgetAt}}
}

// Migration 0212 on fixed data: project One's budget becomes a workspace
// budget for exactly its repositories, with its spend and open
// reservations; project Two's "none" goes; each moved value writes one
// history entry; and running it again changes nothing.
func TestWorkspaceBudgetsMigration(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 4, 10, 0, 0, 0, time.UTC)
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceBudgetsMigration)); err != nil {
		t.Fatal(err)
	}
	seedWorkspaceBudgets(t, db, now)
	sql, err := fs.ReadFile(migrations, workspaceBudgetsMigration)
	if err != nil {
		t.Fatal(err)
	}
	version0, err := db.SettingsVersion(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for run := 1; run <= 2; run++ {
		if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		for _, c := range []struct{ what, q, want string }{
			{"budgets", `SELECT id::text || '=' || name || ':' || moved_from || ':' || (budgets->0->>'amount') FROM workspace_budgets ORDER BY 1`,
				projectOne + "=One:project:1000"},
			{"repositories", `SELECT budget_id::text || '=' || host || ':' || repo_id FROM workspace_budget_repos ORDER BY 1`,
				projectOne + "=github.com:7 " + projectOne + "=github.com:8"},
			{"buckets", `SELECT level_kind || ':' || level_key || '=' || reported FROM usage_buckets ORDER BY 1`,
				"shared:" + projectOne + "=200"},
			{"project values", `SELECT count(*)::text FROM level_settings WHERE level_kind = 'project'`, "0"},
			{"history", `SELECT level_key || '@' || version || ':' || by_login || ':' || summary FROM level_settings_history ORDER BY 1`,
				projectOne + "@4:server:Moved to a workspace budget for the same repositories when projects became groups " +
					projectTwo + "@3:server:Removed when projects became groups: projects no longer hold settings"},
			{"reservations", `SELECT count(*)::text FROM usage_reservations WHERE released_at IS NULL AND project_key = '` + projectOne + `'`, "2"},
		} {
			if got := joinedRows(t, db, c.q); got != c.want {
				t.Errorf("run %d: %s = %q; want %q", run, c.what, got, c.want)
			}
		}
		if v, err := db.SettingsVersion(ctx); err != nil || v != version0+1 {
			t.Errorf("run %d: settings version %d, %v; want %d (moved on once)", run, v, err, version0+1)
		}
	}
	// It leaves nothing migration 0218 refuses.
	runDropProject(t, db)
	// The spend and the open reservations kept: 200 + 300 + 100.
	if got := sharedCounted(t, db, ReserveChain{Repo: "acme/app", Budgets: []ReserveBudget{sharedOne()}, Now: now}); got[0] != 600 {
		t.Errorf("the workspace budget counts %v; want 600 (the spend and both open reservations)", got)
	}
}

// After the move: a repository of the budget counts in it; one added to
// the project later doesn't join it; one whose code account leaves the
// workspace leaves it.
func TestWorkspaceBudgetMembers(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 4, 10, 0, 0, 0, time.UTC)
	db := migratedWorkspaceBudgets(t, now)
	ctx := context.Background()
	shared := func(r Repository) string {
		t.Helper()
		c, err := db.ReadChain(ctx, r)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, b := range c.Shared {
			if len(b.Budgets) != 1 || b.Budgets[0] != sharedBudgetAt {
				t.Errorf("%s: budget %s has %v; want %v", r.Name, b.ID, b.Budgets, sharedBudgetAt)
			}
			out = append(out, b.Name)
		}
		return strings.Join(out, ",")
	}
	if got := shared(sharedApp); got != "One" {
		t.Errorf("acme/app counts in %q; want One", got)
	}
	if got := shared(sharedWeb); got != "One" {
		t.Errorf("beta/web counts in %q; want One", got)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '9', $1, 'acme/new')`, projectOne); err != nil {
		t.Fatal(err)
	}
	if got := shared(sharedNew); got != "" {
		t.Errorf("a repository added to the project later counts in %q; want none", got)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM workspace_sources WHERE host = 'github.com' AND owner_id = '2'`); err != nil {
		t.Fatal(err)
	}
	if got := shared(sharedWeb); got != "" {
		t.Errorf("a repository whose account left the workspace counts in %q; want none", got)
	}
	if got := shared(sharedApp); got != "One" {
		t.Errorf("after beta left, acme/app counts in %q; want One", got)
	}
	list, err := db.WorkspaceBudgetsOf(ctx, "github.com", "1")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "One" || strings.Join(list[0].Repos, ",") != "acme/app,beta/web" {
		t.Errorf("the workspace's budgets: %+v; want One for acme/app and beta/web", list)
	}
	if list, err := db.WorkspaceBudgetsOf(ctx, "github.com", "2"); err != nil || len(list) != 0 {
		t.Errorf("an account in no workspace: %+v, %v; want none", list, err)
	}
}

// Migration 0212 runs in one transaction: when it fails, the project's
// budget, buckets and history are as they were, it isn't recorded as run,
// and the error names it.
func TestWorkspaceBudgetsMigrationFails(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 4, 10, 0, 0, 0, time.UTC)
	db := emptyDB(t)
	ctx := context.Background()
	files := migrationsBefore(workspaceBudgetsMigration)
	if err := db.migrateFrom(ctx, files); err != nil {
		t.Fatal(err)
	}
	seedWorkspaceBudgets(t, db, now)
	sql, err := fs.ReadFile(migrations, workspaceBudgetsMigration)
	if err != nil {
		t.Fatal(err)
	}
	files[workspaceBudgetsMigration] = &fstest.MapFile{Data: append(sql, "\nSELECT 1 / 0;\n"...)}
	err = db.migrateFrom(ctx, files)
	if err == nil || !strings.Contains(err.Error(), workspaceBudgetsMigration) {
		t.Fatalf("a failing migration: %v; want an error naming %s", err, workspaceBudgetsMigration)
	}
	var table *string
	var values, buckets, history, recorded int
	if err := db.pool.QueryRow(ctx, `SELECT to_regclass('workspace_budgets')::text,
		(SELECT count(*) FROM level_settings WHERE level_kind = 'project'),
		(SELECT count(*) FROM usage_buckets WHERE level_kind = 'project'),
		(SELECT count(*) FROM level_settings_history),
		(SELECT count(*) FROM schema_migrations WHERE name = $1)`, workspaceBudgetsMigration).Scan(&table, &values, &buckets, &history, &recorded); err != nil {
		t.Fatal(err)
	}
	if table != nil || values != 2 || buckets != 1 || history != 0 || recorded != 0 {
		t.Fatalf("after the failure: table %v, %d project values, %d buckets, %d history, recorded %d; want none, 2, 1, 0, 0",
			table, values, buckets, history, recorded)
	}
}

// A project takes no new usage budget, nor a change to one: the save is
// refused with the design's sentence and nothing is written.
func TestProjectBudgetRefused(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	addProjects(t, db, projectOne, "acme/app")
	ref := levels.Ref{Kind: levels.Group, ID: projectOne, Name: "One"}
	for _, c := range []Change{
		{Setting: levels.UsageBudgets, Op: SetValue, Value: settings.Budgets{sharedBudgetAt}},
		{Setting: levels.UsageBudgets, Op: UseParent},
		{Setting: levels.UsageBudgets, Op: SetLock, Lock: levels.Locked},
	} {
		_, err := db.Save(ctx, ref, alice, []Change{c})
		if !errors.Is(err, ErrProjectNoBudgets) {
			t.Errorf("op %v: %v; want ErrProjectNoBudgets", c.Op, err)
		}
	}
	if got := joinedRows(t, db, `SELECT count(*)::text FROM level_settings WHERE level_kind = 'project'`); got != "0" {
		t.Errorf("project values after the refusals: %s; want 0", got)
	}
	if ErrProjectNoBudgets.Error() != "Projects no longer hold settings: set it on the workspace or the repository." {
		t.Errorf("the refusal says %q; want the design's sentence", ErrProjectNoBudgets)
	}
}

// Budgets add up: a repository's workspace budgets take the project's
// place among its budgets in force (after the server's and the
// organization's, before its own), so work needs room in each; they count
// where a project's did, not while the organization locks usage budgets.
func TestAddShared(t *testing.T) {
	t.Parallel()
	org := levels.Ref{Kind: levels.Org, ID: "github.com:1", Name: "acme"}
	repo := levels.Ref{Kind: levels.Repo, ID: "github.com:7", Name: "acme/app"}
	ws := WorkspaceBudget{ID: projectOne, Name: "One", Budgets: settings.Budgets{sharedBudgetAt}}
	eff := func(r levels.Resolved) levels.Effective {
		return levels.Effective{Settings: map[levels.Setting]levels.Resolved{levels.UsageBudgets: r}}
	}
	kinds := func(e levels.Effective) string {
		var out []string
		for _, b := range e.Budgets() {
			out = append(out, string(b.Level.Kind))
		}
		return strings.Join(out, ",")
	}
	both := eff(levels.Resolved{Setting: levels.UsageBudgets, Set: true, From: repo, Value: []levels.LevelBudget{
		{Level: org, Budget: settings.Budget{Amount: 5000, Window: settings.WindowRolling, Hours: 5}},
		{Level: repo, Budget: settings.Budget{Amount: 300, Window: settings.WindowRolling, Hours: 5}}}})
	got := AddShared(both, []WorkspaceBudget{ws})
	if k := kinds(got); k != "org,shared,repo" {
		t.Errorf("with the organization's and its own: %s; want org,shared,repo", k)
	}
	if k := kinds(both); k != "org,repo" {
		t.Errorf("the effective settings passed in were changed: %s", k)
	}
	if !got.Limits().RunUsageRequired {
		t.Error("with budgets, a per-run usage limit isn't required")
	}
	none := AddShared(eff(levels.Resolved{Setting: levels.UsageBudgets}), []WorkspaceBudget{ws})
	if r := none.Get(levels.UsageBudgets); !r.Set || r.From != ws.Ref() || kinds(none) != "shared" {
		t.Errorf("with no other budget: %+v; want set from the workspace budget", r)
	}
	if !none.Limits().RunUsageRequired {
		t.Error("with only a workspace budget, a per-run usage limit isn't required")
	}
	locked := eff(levels.Resolved{Setting: levels.UsageBudgets, Set: true, From: org, LockedBy: &org, Value: []levels.LevelBudget{
		{Level: org, Budget: settings.Budget{Amount: 5000, Window: settings.WindowRolling, Hours: 5}}}})
	if k := kinds(AddShared(locked, []WorkspaceBudget{ws})); k != "org" {
		t.Errorf("under the organization's lock: %s; want only the organization's, as a project's was", k)
	}
	if k := kinds(AddShared(both, nil)); k != "org,repo" {
		t.Errorf("with no workspace budget: %s; want org,repo", k)
	}
}

// A workspace budget that can't be read is an error, never no budget.
func TestWorkspaceBudgetUnreadable(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 4, 10, 0, 0, 0, time.UTC)
	db := migratedWorkspaceBudgets(t, now)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `UPDATE workspace_budgets SET budgets = '{"amount": "lots"}'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReadChain(ctx, sharedApp); err == nil {
		t.Error("an unreadable workspace budget: no error; want the chain refused")
	}
	if _, err := db.pool.Exec(ctx, `UPDATE workspace_budgets SET budgets = '[{"amount": -5}]'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReadChain(ctx, sharedApp); err == nil {
		t.Error("an unusable workspace budget: no error; want the chain refused")
	}
}

// Budgets add up after the move: a start needs room in the repository's
// own, the workspace budget and the organization's. The workspace budget
// already counts 600 of its 1,000 (the moved spend and reservations), so
// 500 more is held by it alone; 200 fits all three (within the part kept
// for work in flight) and is then counted in
// the workspace budget from beta/web too.
func TestWorkspaceBudgetReserves(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 4, 10, 0, 0, 0, time.UTC)
	db := migratedWorkspaceBudgets(t, now)
	chain := ReserveChain{Repo: "acme/app", Budgets: []ReserveBudget{orgBudget(100_000), sharedOne(), repoBudget(100_000)}, Now: now}
	r := reserveIn(t, db, chain, ReserveItem{StartID: "s-w3", Kind: usage.ReserveTask, HighEnd: 500})
	if !r.Held || r.Hold.Budget.Level != projectOne {
		t.Fatalf("500 more: held %v by %q; want held by the workspace budget", r.Held, r.Hold.Budget.Level)
	}
	if r := reserveIn(t, db, chain, ReserveItem{StartID: "s-w4", Kind: usage.ReserveTask, HighEnd: 200}); r.Held {
		t.Fatalf("200 more: held by %q; want it to fit", r.Hold.Budget.Level)
	}
	web := ReserveChain{Repo: "beta/web", Budgets: []ReserveBudget{sharedOne()}, Now: now}
	if got := sharedCounted(t, db, web); got[0] != 800 {
		t.Errorf("the workspace budget from beta/web counts %v; want 800", got)
	}
}
