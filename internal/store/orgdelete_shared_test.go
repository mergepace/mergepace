package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/workspaces"
)

// sharedDeleteSetup makes an organization with the code accounts logins
// (IDs from 1001), a project made under the first one with a repository
// of each, a grant and a deleted project of the first one, and unlinks
// the first account, as the app's removal does (#5096).
func sharedDeleteSetup(t *testing.T, db *DB, logins ...string) (o workspaces.Workspace, projectID, deletedID string) {
	t.Helper()
	ctx := context.Background()
	o = testLinkedOrg(t, db, "FABRIKAM", 1001, logins...)
	p, err := db.MakeProject(ctx, "github.com", "1001", logins[0], "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	d, err := db.MakeProject(ctx, "github.com", "1001", logins[0], "Old", alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE projects SET org_id = $1 WHERE id IN ($2, $3)`, o.ID, p.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES
		('github.com', '1', $1, $2), ('github.com', '2', $1, $3)`, p.ID, logins[0]+"/app", logins[len(logins)-1]+"/api"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO grants (level, level_id, grantee_kind, grantee, code_host, code_host_user_id, role, by, at)
		VALUES ('project', $1, 'account', 'github.com:5', 'github.com', '5', 'admin', '5', now())`, p.ID); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, d.ID, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE deleted_projects SET org_id = $1 WHERE id = $2`, o.ID, d.ID); err != nil {
		t.Fatal(err)
	}
	acct := workspaces.Account{Host: "github.com", OwnerID: "1001", Login: logins[0]}
	if _, _, err := db.UnlinkAccountGone(ctx, acct, "GitHub organization "+logins[0], "the app was removed", time.Now()); err != nil {
		t.Fatal(err)
	}
	return o, p.ID, d.ID
}

func deleteAccountData(t *testing.T, db *DB, login string) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := db.AskOrgDelete(context.Background(), OrgDelete{Org: login, Host: "github.com", OwnerID: "1001", By: "octo"}, now); err != nil {
		t.Fatal(err)
	}
	finishOrgDelete(t, db, now)
}

func countRows(t *testing.T, db *DB, q string, args ...any) int {
	t.Helper()
	var n int
	if err := db.pool.QueryRow(context.Background(), q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// #5522: the 30-day deletion of an uninstalled account keeps the projects
// (live and deleted) of an organization with another linked code account,
// with their repositories and grants.
func TestOrgDeleteKeepsSharedOrgProjects(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	_, p, d := sharedDeleteSetup(t, db, "acme", "beta")
	deleteAccountData(t, db, "acme")
	if n := countRows(t, db, `SELECT count(*) FROM projects WHERE id = $1`, p); n != 1 {
		t.Errorf("the shared project: %d rows, want 1", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM deleted_projects WHERE id = $1`, d); n != 1 {
		t.Errorf("the shared deleted project: %d rows, want 1", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM project_repos WHERE project_id = $1`, p); n != 1 {
		t.Errorf("the shared project's repositories: %d, want 1 (beta/api)", n)
	}
	if n := countRows(t, db, `SELECT count(*) FROM grants WHERE level = 'project' AND level_id = $1`, p); n != 1 {
		t.Errorf("the shared project's grants: %d, want 1", n)
	}
}

// A project in an organization with no other linked account is deleted as
// before.
func TestOrgDeleteRemovesUnsharedOrgProjects(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	_, p, d := sharedDeleteSetup(t, db, "acme", "beta")
	if _, err := db.pool.Exec(context.Background(), `DELETE FROM workspace_sources`); err != nil {
		t.Fatal(err)
	}
	deleteAccountData(t, db, "acme")
	if n := countRows(t, db, `SELECT (SELECT count(*) FROM projects WHERE id = $1) + (SELECT count(*) FROM deleted_projects WHERE id = $2)
		+ (SELECT count(*) FROM project_repos WHERE project_id = $1) + (SELECT count(*) FROM grants WHERE level_id = $1::text)`, p, d); n != 0 {
		t.Errorf("%d rows of the unshared projects are left", n)
	}
}
