package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
)

// Locking usage budgets at an organization stops its workspace's shared
// budgets counting (AddShared), so its confirmation names them, as it named
// a project's budget before #805: LevelsBelow lists each shared budget of
// the organization's workspace with its value and version, for usage
// budgets only, and not for an organization outside the workspace.
func TestLevelsBelowShared(t *testing.T) {
	t.Parallel()
	db := migratedWorkspaceBudgets(t, time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC))
	ctx := context.Background()
	acme := levels.Ref{Kind: levels.Org, ID: "github.com:1", Name: "acme"}

	below, err := db.LevelsBelow(ctx, acme, levels.UsageBudgets)
	if err != nil {
		t.Fatal(err)
	}
	if len(below.Values) != 1 || below.More != 0 {
		t.Fatalf("levels below acme's usage budgets: %+v; want shared budget One alone", below)
	}
	b := below.Values[0]
	if b.Level != (levels.Ref{Kind: levels.Shared, ID: projectOne, Name: "One"}) || b.Unreadable || b.Version != 1 {
		t.Errorf("shared budget below: %+v; want One at version 1, readable", b)
	}
	p := levels.LockPreview(levels.LockChange{Setting: levels.UsageBudgets, At: acme, Was: levels.Open, Now: levels.Locked,
		Below: []levels.Held{{Level: b.Level, Value: b.Value}}})
	if want := "Locking stops 1 lower level from using its own value: shared budget One."; len(p.Lines) != 1 || p.Lines[0] != want {
		t.Errorf("lock preview: %q; want %q", p.Lines, want)
	}

	// beta (github.com:2) is in the same workspace: its lock stops the
	// budget in beta/web, so it lists it too.
	if below, err := db.LevelsBelow(ctx, levels.Ref{Kind: levels.Org, ID: "github.com:2", Name: "beta"}, levels.UsageBudgets); err != nil || len(below.Values) != 1 {
		t.Errorf("levels below beta: %+v, %v; want shared budget One", below, err)
	}
	// Not another setting, and not an organization outside the workspace.
	if below, err := db.LevelsBelow(ctx, acme, levels.Agents); err != nil || len(below.Values) != 0 {
		t.Errorf("levels below acme's agents: %+v, %v; want none", below, err)
	}
	if below, err := db.LevelsBelow(ctx, levels.Ref{Kind: levels.Org, ID: "github.com:3", Name: "other"}, levels.UsageBudgets); err != nil || len(below.Values) != 0 {
		t.Errorf("levels below an organization outside the workspace: %+v, %v; want none", below, err)
	}
}

// A value the workspace set on a repository is below an organization's
// lock too: LevelsBelow lists it, and the repository's own value where it
// has one.
func TestLevelsBelowWorkspaceValues(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	setWorkspaceValue(t, db, appRepo, levels.Agents, "workspace", `{"fewest":1,"most":3}`, "")
	if _, err := db.pool.Exec(ctx, `UPDATE level_settings SET owner_id = $2, repo_name = $3 WHERE level_kind = 'repo' AND level_key = $1`,
		repoRef(appRepo).ID, appRepo.OwnerID, appRepo.Name); err != nil {
		t.Fatal(err)
	}
	b, err := db.LevelsBelow(ctx, orgRef(appRepo), levels.Agents)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Values) != 1 || b.Values[0].Level.Kind != levels.Repo || b.Values[0].Unreadable || b.Values[0].Value != (levels.AgentRange{Fewest: 1, Most: 3}) {
		t.Fatalf("below with only the workspace's value: %+v; want the repository with {1 3}", b)
	}
}
