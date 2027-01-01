package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// workspaceDecisionsMigration is the migration that lets a decision hold
// for a whole workspace (#1547).
const workspaceDecisionsMigration = "migrations/0241_workspace_decisions.sql"

// #1547: a decision holds for one repository or for one workspace, kept by
// the workspace's ID; neither list ever shows the other's, and each strike
// reaches only its own.
func TestWorkspaceDecisionsApart(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ws := testLinkedOrg(t, db, "Acme", 5001, "acme")
	other := testLinkedOrg(t, db, "Other", 6001, "zed")

	wd, err := db.SaveDecision(ctx, decisions.Decision{Workspace: ws.ID, Text: " Use Postgres ", Who: "alex", When: decisionT0})
	if err != nil {
		t.Fatal(err)
	}
	if wd.ID == 0 || wd.Workspace != ws.ID || wd.Repo != "" || wd.Text != "Use Postgres" {
		t.Fatalf("saved %+v", wd)
	}
	rd, err := db.SaveDecision(ctx, decisions.Decision{Repo: "acme/app", Text: "Repo only", Who: "alex", When: decisionT0})
	if err != nil {
		t.Fatal(err)
	}

	// Refused: both, neither, an issue, a workspace that isn't there.
	for name, d := range map[string]decisions.Decision{
		"both":    {Repo: "acme/app", Workspace: ws.ID, Text: "x", Who: "alex"},
		"neither": {Text: "x", Who: "alex"},
		"issue":   {Workspace: ws.ID, Issue: 4, Text: "x", Who: "alex"},
	} {
		if _, err := db.SaveDecision(ctx, d); !errors.Is(err, ErrDecisionWho) {
			t.Errorf("%s: err = %v, want ErrDecisionWho", name, err)
		}
	}
	for _, id := range []string{"not-a-uuid", "0192f0a0-0000-7000-8000-000000000999"} {
		if _, err := db.SaveDecision(ctx, decisions.Decision{Workspace: id, Text: "x", Who: "alex", When: decisionT0}); !errors.Is(err, workspaces.ErrNotFound) {
			t.Errorf("workspace %q: err = %v, want ErrNotFound", id, err)
		}
	}

	list, err := db.WorkspaceDecisions(ctx, ws.ID, 10)
	if err != nil || len(list) != 1 || list[0].ID != wd.ID || list[0].Workspace != ws.ID {
		t.Fatalf("workspace's = %+v, %v", list, err)
	}
	if list, err := db.Decisions(ctx, "acme/app", 10); err != nil || len(list) != 1 || list[0].ID != rd.ID || list[0].Workspace != "" {
		t.Fatalf("repository's = %+v, %v", list, err)
	}
	// A workspace's row has repo '': no repository lists it, the empty name included.
	if list, err := db.Decisions(ctx, "", 10); err != nil || len(list) != 0 {
		t.Fatalf("repository '' = %+v, %v", list, err)
	}
	if list, err := db.DecisionsIn(ctx, []string{"", "acme/app"}, 10); err != nil || len(list) != 1 {
		t.Fatalf("DecisionsIn = %+v, %v", list, err)
	}
	if list, err := db.WorkspaceDecisions(ctx, other.ID, 10); err != nil || len(list) != 0 {
		t.Fatalf("other workspace's = %+v, %v", list, err)
	}

	// Through the account: the workspace's, with its name.
	name, list, err := db.AccountWorkspaceDecisions(ctx, "github.com", "5001", 10)
	if err != nil || name != "Acme" || len(list) != 1 || list[0].ID != wd.ID {
		t.Fatalf("account's = %q, %+v, %v", name, list, err)
	}
	if name, list, err := db.AccountWorkspaceDecisions(ctx, "github.com", "9999", 10); err != nil || name != "" || len(list) != 0 {
		t.Fatalf("unlinked account's = %q, %+v, %v", name, list, err)
	}

	// Strikes reach only their own place.
	if ok, err := db.StrikeDecision(ctx, "", wd.ID, "sam", decisionT0); err != nil || ok {
		t.Fatalf("repository strike of a workspace's = %v, %v", ok, err)
	}
	if ok, err := db.StrikeWorkspaceDecision(ctx, other.ID, wd.ID, "sam", decisionT0); err != nil || ok {
		t.Fatalf("other workspace's strike = %v, %v", ok, err)
	}
	if ok, err := db.StrikeWorkspaceDecision(ctx, ws.ID, rd.ID, "sam", decisionT0); err != nil || ok {
		t.Fatalf("workspace strike of a repository's = %v, %v", ok, err)
	}
	if ok, err := db.StrikeWorkspaceDecision(ctx, ws.ID, wd.ID, "sam", decisionT0.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("strike = %v, %v", ok, err)
	}
	if ok, err := db.StrikeWorkspaceDecision(ctx, ws.ID, wd.ID, "sam", decisionT0.Add(time.Hour)); err != nil || ok {
		t.Fatalf("second strike = %v, %v", ok, err)
	}
	list, _ = db.WorkspaceDecisions(ctx, ws.ID, 10)
	if len(list) != 1 || list[0].Struck == nil || list[0].Struck.Who != "sam" {
		t.Fatalf("after strike = %+v", list)
	}
	if list, _ := db.Decisions(ctx, "acme/app", 10); list[0].Struck != nil {
		t.Fatal("the repository's decision was struck")
	}
}

// #1547: a workspace's decisions go when the workspace is deleted, and stay
// with it when a code account moves to another workspace: the account's
// repositories then get their new workspace's.
func TestWorkspaceDecisionsDeleteAndMove(t *testing.T) {
	t.Parallel()
	db, from, to, acme := moveSite(t)
	ctx := context.Background()
	by := workspaces.Person{ID: "77", Login: "alice"}
	save := func(ws, text string) decisions.Decision {
		t.Helper()
		d, err := db.SaveDecision(ctx, decisions.Decision{Workspace: ws, Text: text, Who: "alex", When: decisionT0})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	fromD, toD := save(from.ID, "from's"), save(to.ID, "to's")
	if _, err := db.MoveWorkspaceSource(ctx, from.ID, to.ID, acme, by); err != nil {
		t.Fatal(err)
	}
	if list, err := db.WorkspaceDecisions(ctx, from.ID, 10); err != nil || len(list) != 1 || list[0].ID != fromD.ID {
		t.Fatalf("from's after the move = %+v, %v; want it kept", list, err)
	}
	name, list, err := db.AccountWorkspaceDecisions(ctx, acme.Host, acme.OwnerID, 10)
	if err != nil || name != to.Name || len(list) != 1 || list[0].ID != toD.ID {
		t.Fatalf("the moved account gets %q, %+v, %v; want only its new workspace's", name, list, err)
	}

	if err := db.DeleteWorkspace(ctx, to.ID, by); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM decisions WHERE id = $1`, toD.ID).Scan(&n); err != nil || n != 0 {
		t.Fatalf("a deleted workspace's decision is still kept: %d, %v", n, err)
	}
	if list, _ := db.WorkspaceDecisions(ctx, from.ID, 10); len(list) != 1 {
		t.Fatalf("another workspace's went too: %+v", list)
	}
}

// #1547: decisions saved before workspace decisions (fixed rows, migrated)
// are unchanged: each still its repository's, with its issue, text, who,
// times and strike, and none a workspace's.
func TestWorkspaceDecisionsMigrationKeepsOld(t *testing.T) {
	t.Parallel()
	db := emptyDB(t)
	ctx := context.Background()
	if err := db.migrateFrom(ctx, migrationsBefore(workspaceDecisionsMigration)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO decisions (id, repo, issue, text, who, created, struck_by, struck_at) VALUES
		(41, 'acme/app', 7, 'Use Postgres', 'alex', '2026-11-27T12:00:00Z', NULL, NULL),
		(42, 'acme/app', 0, 'Old one', 'sam', '2026-11-20T12:00:00Z', 'alex', '2026-11-25T12:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if err := db.migrateFrom(ctx, migrations); err != nil {
		t.Fatal(err)
	}
	list, err := db.Decisions(ctx, "acme/app", 10)
	if err != nil || len(list) != 2 {
		t.Fatalf("after = %+v, %v", list, err)
	}
	t0 := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	a, b := list[0], list[1]
	if a.ID != 41 || a.Repo != "acme/app" || a.Issue != 7 || a.Text != "Use Postgres" || a.Who != "alex" || !a.When.Equal(t0) || a.Struck != nil || a.Workspace != "" {
		t.Errorf("first = %+v", a)
	}
	if b.ID != 42 || b.Issue != 0 || b.Text != "Old one" || b.Who != "sam" || b.Struck == nil || b.Struck.Who != "alex" || !b.Struck.When.Equal(t0.AddDate(0, 0, -2)) || b.Workspace != "" {
		t.Errorf("second = %+v", b)
	}
	var ws int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM decisions WHERE workspace_id IS NOT NULL`).Scan(&ws); err != nil || ws != 0 {
		t.Fatalf("%d rows became a workspace's, %v", ws, err)
	}
	// Running it again changes nothing.
	sql, err := migrations.ReadFile(workspaceDecisionsMigration)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, string(sql)); err != nil {
		t.Fatal(err)
	}
}

// #1547: the cap and the cleanup count a workspace's decisions on their
// own: a full workspace loses only its own oldest.
func TestWorkspaceDecisionsCleanup(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	ws := testLinkedOrg(t, db, "Acme", 5001, "acme")
	fillDecisions(t, db, "acme/app", 3, 10)
	if _, err := db.pool.Exec(ctx, `INSERT INTO decisions (repo, workspace_id, text, who, created, struck_by, struck_at)
		VALUES ('', $1, 'gone', 'alex', $2, 'alex', $2)`, ws.ID, decisionT0.AddDate(0, 0, -decisions.StruckKeepDays-1)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveDecision(ctx, decisions.Decision{Workspace: ws.ID, Text: "stays", Who: "alex", When: decisionT0}); err != nil {
		t.Fatal(err)
	}
	n, err := db.CleanDecisions(ctx, decisionT0)
	if err != nil || n != 1 {
		t.Fatalf("cleaned %d, %v; want the old struck one", n, err)
	}
	if list, _ := db.WorkspaceDecisions(ctx, ws.ID, 10); len(list) != 1 || list[0].Text != "stays" {
		t.Fatalf("left %+v", list)
	}
	if got := countDecisions(t, db, "acme/app"); got != 3 {
		t.Fatalf("the repository's = %d, want 3", got)
	}
}
