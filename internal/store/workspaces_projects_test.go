package store

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// The Linked tab's "N repositories in projects": the repositories of the
// organization's projects, by the code account they're under.
func TestOrgProjectRepoCounts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := db.MakeProject(ctx, "github.com", "100", "acme", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE projects SET org_id = $1 WHERE id = $2`, o.ID, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES
		('github.com', '1', $1, 'Acme/app'), ('github.com', '2', $1, 'acme/web'), ('gitlab.example.com', '3', $1, 'acme-gl/api')`, p.ID); err != nil {
		t.Fatal(err)
	}
	got, err := db.WorkspaceProjectRepoCounts(ctx, o.ID)
	if err != nil || len(got) != 2 || got["acme"] != 2 || got["acme-gl"] != 1 {
		t.Fatalf("counts = %v, %v", got, err)
	}
}

// A code account linked to an organization lists the organization's
// projects, whichever of its code accounts each was made under (#5094);
// one linked to none lists its own.
func TestProjectsOfOrg(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", workspaces.Person{})
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []workspaces.Account{{Host: "github.com", OwnerID: "100"}, {Host: "gitlab.example.com", OwnerID: "9"}} {
		if err := db.LinkWorkspaceSource(ctx, o.ID, a, workspaces.Person{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []struct{ host, owner, name string }{{"github.com", "100", "Web"}, {"gitlab.example.com", "9", "Mobile"}, {"github.com", "200", "Elsewhere"}} {
		made, err := db.MakeProject(ctx, p.host, p.owner, p.owner, p.name, alice)
		if err != nil {
			t.Fatal(err)
		}
		if p.owner != "200" {
			if _, err := db.pool.Exec(ctx, `UPDATE projects SET org_id = $1 WHERE id = $2`, o.ID, made.ID); err != nil {
				t.Fatal(err)
			}
		}
	}
	names := func(host, owner string) string {
		t.Helper()
		list, err := db.Projects(ctx, host, owner)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, p := range list {
			out = append(out, p.Name)
		}
		return strings.Join(out, ",")
	}
	if got := names("github.com", "100"); got != "Mobile,Web" {
		t.Errorf("through github.com 100: %s", got)
	}
	if got := names("gitlab.example.com", "9"); got != "Mobile,Web" {
		t.Errorf("through gitlab.example.com 9: %s", got)
	}
	if got := names("github.com", "200"); got != "Elsewhere" {
		t.Errorf("an account linked to none: %s", got)
	}
}

// Unlinking a code account takes its repositories out of the
// organization's projects in the same step, another account's stay, and
// the audit entry counts them (#5506).
func TestUnlinkOrgLeavesProjects(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	by := workspaces.Person{ID: alice.ID, Login: alice.Login}
	o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", by)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		`INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'Acme'), ('github.com', '200', 'Beta')`,
	} {
		if _, err := db.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"100", "200"} {
		if err := db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "github.com", OwnerID: id}, by); err != nil {
			t.Fatal(err)
		}
	}
	p, err := db.MakeProject(ctx, "github.com", "100", "acme", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE projects SET org_id = $1 WHERE id = $2`, o.ID, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES
		('github.com', '1', $1, 'acme/app'), ('github.com', '2', $1, 'Acme/web'), ('github.com', '3', $1, 'beta/api')`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.UnlinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "github.com", OwnerID: "100"}, by); err != nil {
		t.Fatal(err)
	}
	var names []string
	rows, err := db.pool.Query(ctx, `SELECT repo_name FROM project_repos WHERE project_id = $1`, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	if len(names) != 1 || names[0] != "beta/api" {
		t.Fatalf("project repositories after unlinking = %v, want only beta/api", names)
	}
	var detail string
	if err := db.pool.QueryRow(ctx, `SELECT summary FROM audit WHERE what = 'code account unlinked' ORDER BY at DESC LIMIT 1`).Scan(&detail); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(detail, "2 repositories left their projects") {
		t.Fatalf("audit = %q, want the count of repositories", detail)
	}
}

// A project holds repositories of every account connected to its workspace
// (#1432): each is listed with its own account, so only that account's owners
// count as its owners; a transfer inside the workspace, or an account's new
// name, leaves it where it is, and one out of the workspace doesn't.
func TestProjectAcrossAccounts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	testLinkedOrg(t, db, "FABRIKAM", 1001, "acme", "beta")
	app := Repository{Host: "github.com", OwnerID: "1001", RepoID: "1", OwnerLogin: "acme", Name: "acme/app"}
	api := Repository{Host: "github.com", OwnerID: "1002", RepoID: "2", OwnerLogin: "beta", Name: "beta/api"}
	web := Repository{Host: "github.com", OwnerID: "1002", RepoID: "3", OwnerLogin: "beta", Name: "beta/web"}
	p, err := db.MakeProjectWith(ctx, "github.com", "1001", "acme", "Shop", alice, &RepoMoves{Who: alice, Repos: []MovedRepo{{Repo: app}, {Repo: api}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, web, alice); err != nil {
		t.Fatal(err)
	}
	holds := func() string {
		t.Helper()
		list, err := db.ProjectRepos(ctx, p.ID)
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range list {
			out = append(out, r.Name+"="+r.OwnerID)
		}
		return strings.Join(out, " ")
	}
	if got := holds(); got != "acme/app=1001 beta/api=1002 beta/web=1002" {
		t.Fatalf("holds %s", got)
	}

	// beta/api moves to acme: still in the workspace.
	moved := api
	moved.OwnerID, moved.OwnerLogin, moved.Name = "1001", "acme", "acme/api"
	if out, err := db.MoveHostRepo(ctx, HostRepoMove{Repo: moved, OldName: "beta/api", OldOwnerID: "1002", Transferred: true}); err != nil || out.LeftProject.ID != "" {
		t.Fatalf("a transfer inside the workspace: %+v, %v", out, err)
	}
	// beta gets a new name: its repositories here follow.
	if _, err := db.RenameHostOrg(ctx, "github.com", "1002", "beta", "gamma"); err != nil {
		t.Fatal(err)
	}
	if got := holds(); got != "acme/api=1001 acme/app=1001 gamma/web=1002" {
		t.Fatalf("holds %s", got)
	}
	// acme/app moves to an account that isn't connected: it leaves.
	moved = app
	moved.OwnerID, moved.OwnerLogin, moved.Name = "3000", "solo", "solo/app"
	if out, err := db.MoveHostRepo(ctx, HostRepoMove{Repo: moved, OldName: "acme/app", OldOwnerID: "1001", Transferred: true}); err != nil || out.LeftProject.ID != p.ID {
		t.Fatalf("a transfer out of the workspace: %+v, %v", out, err)
	}
	if got := holds(); got != "acme/api=1001 gamma/web=1002" {
		t.Fatalf("holds %s", got)
	}
}
