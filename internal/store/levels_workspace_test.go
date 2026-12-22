package store

import (
	"context"
	"io/fs"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
)

const workspaceValuesMigration = "migrations/0198_level_settings_workspace_levels.sql"

// The migration adds the workspace's value, lock and setter next to every
// row's own, meaning "the workspace set nothing" on the rows saved before
// it, so they read and resolve as before; running it again changes nothing.
func TestWorkspaceValuesMigration(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceValuesMigration)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.Label, "mine", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	sql, err := fs.ReadFile(migrations, workspaceValuesMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatalf("again: %v", err)
	}
	var by, lock string
	var value []byte
	if err := db.pool.QueryRow(ctx, `SELECT workspace_set_by, workspace_value, workspace_lock FROM level_settings
		WHERE level_kind = 'repo' AND level_key = $1 AND setting = 'label'`, repoRef(appRepo).ID).Scan(&by, &value, &lock); err != nil {
		t.Fatal(err)
	}
	if by != "" || value != nil || lock != "open" {
		t.Fatalf("row saved before = (%q, %s, %q), want ('', NULL, 'open')", by, value, lock)
	}
	chain, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	e := chain.Repo.Level.Settings[levels.Label]
	if e.Value != "mine" || e.Workspace != nil {
		t.Fatalf("label = %+v, want the repository's own with nothing from the workspace", e)
	}
}

// setWorkspaceValue writes the workspace's columns of repo's row for s
// straight into level_settings (nothing writes them yet), making the row
// when there is none.
func setWorkspaceValue(t *testing.T, db *DB, repo Repository, s levels.Setting, by, value, lock string) {
	t.Helper()
	var v any
	if value != "" {
		v = value
	}
	if _, err := db.pool.Exec(context.Background(), `INSERT INTO level_settings (level_kind, level_key, setting, version, workspace_set_by, workspace_value, workspace_lock)
		VALUES ('repo', $1, $2, 1, $3, $4, $5)
		ON CONFLICT (level_kind, level_key, setting) DO UPDATE SET workspace_set_by = $3, workspace_value = $4, workspace_lock = $5`,
		repoRef(repo).ID, string(s), by, v, lock); err != nil {
		t.Fatal(err)
	}
}

// A repository's chain carries the values the workspace set on it next to
// its own, and resolves them as "Set by the workspace": a setter or lock
// this binary doesn't know as the strictest. A save of the repository's own
// value keeps them.
func TestReadChainWorkspaceValues(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.Label, "mine", 0, ""); err != nil {
		t.Fatal(err)
	}
	setWorkspaceValue(t, db, appRepo, levels.Label, "workspace", `"workspace's"`, "locked")
	setWorkspaceValue(t, db, appRepo, levels.Agents, "workspace", `{"fewest":1,"most":3}`, "stricter")
	setWorkspaceValue(t, db, appRepo, levels.AimHours, "a newer one", `5`, "open")

	chain, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	got := chain.Repo.Level.Settings
	if w := got[levels.Label].Workspace; got[levels.Label].Value != "mine" || w == nil || w.SetBy != levels.SetByWorkspace || w.Value != "workspace's" || w.Lock != levels.Locked {
		t.Fatalf("label = %+v (workspace %+v), want the repository's own and the workspace's locked value", got[levels.Label], w)
	}
	if w := got[levels.Agents].Workspace; got[levels.Agents].IsSet() || w == nil || w.Value != (levels.AgentRange{Fewest: 1, Most: 3}) || w.Lock != levels.Stricter {
		t.Fatalf("agents = %+v (workspace %+v), want only the workspace's, only stricter", got[levels.Agents], w)
	}
	server := levels.Level{Ref: levels.Ref{Kind: levels.Server}}
	eff, err := levels.Resolve(chain.Chain(), server)
	if err != nil {
		t.Fatal(err)
	}
	if r := eff.Get(levels.Label); r.Value != "workspace's" || r.LockedBy == nil {
		t.Errorf("label in force = %v locked by %v, want the workspace's, locked", r.Value, r.LockedBy)
	}
	if r := eff.Get(levels.AimHours); r.Value != 5.0 || r.LockedBy == nil {
		t.Errorf("aim hours in force = %v locked by %v, want the workspace's, locked (setter not known)", r.Value, r.LockedBy)
	}
	if err := levels.RepoSaveHeld(chain.Repo.Level, levels.Agents, levels.AgentRange{Fewest: 1, Most: 5}); err == nil {
		t.Error("a looser agents save under the workspace's only-stricter value was allowed, want it refused")
	}

	// The repository's own save keeps what the workspace set.
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.Label, "other", chain.Repo.Version(levels.Label), ""); err != nil {
		t.Fatal(err)
	}
	again, err := db.ReadChain(ctx, appRepo)
	if err != nil {
		t.Fatal(err)
	}
	if e := again.Repo.Level.Settings[levels.Label]; e.Value != "other" || e.Workspace == nil || e.Workspace.Value != "workspace's" {
		t.Fatalf("label after the repository's save = %+v, want its new value with the workspace's kept", e)
	}
}

// A workspace value that can't be read, or one on a row that isn't a
// repository's, makes the chain unreadable: never dropped for a looser one.
func TestReadChainWorkspaceValueUnreadable(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	setWorkspaceValue(t, db, appRepo, levels.ClaimMinutes, "workspace", `"soon"`, "locked")
	if _, err := db.ReadChain(ctx, appRepo); err == nil || !strings.Contains(err.Error(), "can't be read") {
		t.Fatalf("ReadChain = %v, want the workspace's value refused as unreadable", err)
	}

	db2 := testDB(t)
	if _, err := db2.SetSetting(ctx, orgRef(appRepo), alice, levels.Label, "org", 0, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := db2.pool.Exec(ctx, `UPDATE level_settings SET workspace_set_by = 'workspace', workspace_value = '"x"' WHERE level_kind = 'org'`); err != nil {
		t.Fatal(err)
	}
	if _, err := db2.ReadChain(ctx, appRepo); err == nil || !strings.Contains(err.Error(), "only a repository carries those") {
		t.Fatalf("ReadChain = %v, want a workspace value on an organization's row refused", err)
	}
}
