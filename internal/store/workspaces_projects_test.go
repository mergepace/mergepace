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
