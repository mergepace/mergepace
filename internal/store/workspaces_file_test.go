package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// fileOrgs is a server file's orgs:, checked.
func fileOrgs(t *testing.T, list ...workspaces.FileWorkspace) []workspaces.FileWorkspace {
	t.Helper()
	list, err := workspaces.CleanFile(list)
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// orgNameOf is the name of the organization (host, ownerID) is linked to,
// "" for none.
func orgNameOf(t *testing.T, db *DB, host, ownerID string) string {
	t.Helper()
	o, ok, err := db.WorkspaceOfAccount(context.Background(), host, ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return ""
	}
	return o.Name
}

// projectRepoNames lists project id's repositories' names, sorted.
func projectRepoNames(t *testing.T, db *DB, id string) string {
	t.Helper()
	rows, err := db.pool.Query(context.Background(), `SELECT repo_name FROM project_repos WHERE project_id = $1 ORDER BY repo_name`, id)
	if err != nil {
		t.Fatal(err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(names, ",")
}

// #5557: the server file's organization links the code account Mergepace
// knows at once and keeps the one it hasn't seen as a pending link (no
// organization of its own, nothing linked); a restart (another
// connection) keeps it, and the installation event that brings its ID
// links it to the file's organization.
func TestFileOrgsPendingLink(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	db := openTest(t, url)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'Acme')`); err != nil {
		t.Fatal(err)
	}
	list := fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}, {Host: "github.com", Owner: "beta"}}})
	if err := db.ApplyFileWorkspaces(ctx, list); err != nil {
		t.Fatal(err)
	}
	o, _, err := db.WorkspaceBySlug(ctx, "fabrikam", time.Now())
	if err != nil || o.Name != "FABRIKAM" || o.MadeBy.ID != "" {
		t.Fatalf("the file's organization: %+v %v", o, err)
	}
	if got := orgNameOf(t, db, "github.com", "100"); got != "FABRIKAM" {
		t.Fatalf("known account linked to %q, want FABRIKAM", got)
	}
	accounts, err := db.WorkspaceAccounts(ctx, o.ID)
	if err != nil || len(accounts) != 1 {
		t.Fatalf("linked: %+v %v (the pending one isn't linked)", accounts, err)
	}
	// Applied again (the next start), it changes nothing.
	if err := db.ApplyFileWorkspaces(ctx, list); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM workspaces`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("organizations after applying twice: %d %v", n, err)
	}

	restarted := openTest(t, url)
	pending, err := restarted.OrgPendingLinks(ctx, o.ID)
	if err != nil || len(pending) != 1 || pending[0] != (workspaces.FileAccount{Host: "github.com", Owner: "beta"}) {
		t.Fatalf("pending after a restart: %+v %v", pending, err)
	}
	// The installation event brings beta's ID (Mergepace has no row for
	// it yet).
	if _, err := restarted.InstallHostOrg(ctx, "github.com", "200", "Beta", nil); err != nil {
		t.Fatal(err)
	}
	if got := orgNameOf(t, restarted, "github.com", "200"); got != "FABRIKAM" {
		t.Fatalf("beta linked to %q after its ID arrived, want FABRIKAM", got)
	}
	if pending, err := restarted.OrgPendingLinks(ctx, o.ID); err != nil || len(pending) != 0 {
		t.Fatalf("still pending: %+v %v", pending, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM workspaces`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("organizations: %d %v (beta got one of its own)", n, err)
	}
	var summary string
	if err := db.pool.QueryRow(ctx, `SELECT summary FROM audit WHERE what = 'code account linked' AND level_key = $1 ORDER BY id DESC LIMIT 1`, o.ID).Scan(&summary); err != nil ||
		summary != "Linked Beta to organization FABRIKAM, as the server file says." {
		t.Fatalf("audit %q %v", summary, err)
	}
	// A file without it drops the pending link: an account the file no
	// longer names is never linked through it.
	if err := db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "gamma"}}})); err != nil {
		t.Fatal(err)
	}
	if err := db.ApplyFileWorkspaces(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if pending, err := db.OrgPendingLinks(ctx, o.ID); err != nil || len(pending) != 0 {
		t.Fatalf("pending after the file dropped it: %+v %v", pending, err)
	}
}

// #5557: a file project replaces the screen-made project of the same
// name: its repositories become exactly the file's known ones (one moved
// from another project, one not in the list removed, one not known yet
// waiting); a screen project the file doesn't list is kept; the
// organization Mergepace made for the code account is taken over (its
// project and settings kept). A project the file stops listing stays as
// it is.
func TestFileOrgsProjectReplacesScreenProject(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'acme')`); err != nil {
		t.Fatal(err)
	}
	web, err := db.MakeProject(ctx, "github.com", "100", "acme", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	mobile, err := db.MakeProject(ctx, "github.com", "100", "acme", "Mobile", alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES
		('github.com', '1', $1, 'acme/old'), ('github.com', '2', $2, 'acme/app')`, web.ID, mobile.ID); err != nil {
		t.Fatal(err)
	}
	before := orgNameOf(t, db, "github.com", "100")
	list := fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}},
		Projects: []workspaces.FileProject{{Name: "web", Repos: []string{"acme/app", "acme/new"}}}})
	if err := db.ApplyFileWorkspaces(ctx, list); err != nil {
		t.Fatal(err)
	}
	if before != "acme" || orgNameOf(t, db, "github.com", "100") != "FABRIKAM" {
		t.Fatalf("organization %q → %q, want acme taken over as FABRIKAM", before, orgNameOf(t, db, "github.com", "100"))
	}
	if got := projectRepoNames(t, db, web.ID); got != "acme/app" {
		t.Fatalf("Web holds %q, want acme/app only", got)
	}
	if got := projectRepoNames(t, db, mobile.ID); got != "" {
		t.Fatalf("Mobile holds %q, want nothing (acme/app moved)", got)
	}
	var projects int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM projects`).Scan(&projects); err != nil || projects != 2 {
		t.Fatalf("projects: %d %v (want Web and Mobile, no second Web)", projects, err)
	}
	// acme/new becomes known (the one-time copy reads its ID): it joins.
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES ('acme/new', '{}', now(), 'github.com', '3')`); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error { return ownerSeen(ctx, tx, "github.com", "100", "acme") }); err != nil {
		t.Fatal(err)
	}
	if got := projectRepoNames(t, db, web.ID); got != "acme/app,acme/new" {
		t.Fatalf("Web holds %q after acme/new became known", got)
	}
	// The file stops listing Web: it stays, with its repositories.
	if err := db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}}})); err != nil {
		t.Fatal(err)
	}
	if got := projectRepoNames(t, db, web.ID); got != "acme/app,acme/new" {
		t.Fatalf("Web holds %q after the file dropped it", got)
	}
	// A file project with no screen project of its name is made.
	list = fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}},
		Projects: []workspaces.FileProject{{Name: "Site", Repos: []string{"acme/new"}}}})
	if err := db.ApplyFileWorkspaces(ctx, list); err != nil {
		t.Fatal(err)
	}
	var site string
	if err := db.pool.QueryRow(ctx, `SELECT id::text FROM projects WHERE name = 'Site' AND made_by_id = $1`, ServerID).Scan(&site); err != nil {
		t.Fatal(err)
	}
	if got := projectRepoNames(t, db, site); got != "acme/new" {
		t.Fatalf("Site holds %q", got)
	}
}

// #5557: the file never moves a code account away from an organization
// that has its own settings or a maker (its repositories could lose
// rules there), nor takes a name another organization has: the whole
// file is refused with a sentence, and nothing changes.
func TestFileOrgsRefusedByDatabase(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	testLinkedOrg(t, db, "Held", 100, "acme")
	list := fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}, {Host: "github.com", Owner: "beta"}}})
	err := db.ApplyFileWorkspaces(ctx, list)
	var fe *FileWorkspaceError
	if !errors.As(err, &fe) || !strings.Contains(fe.Msg, "orgs: FABRIKAM: code account acme is linked to organization Held (/w/held)") {
		t.Fatalf("got %v", err)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM workspaces) + (SELECT count(*) FROM org_pending_links)`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows after a refused file: %d %v (want only Held)", n, err)
	}
	if got := orgNameOf(t, db, "github.com", "100"); got != "Held" {
		t.Fatalf("acme moved to %q", got)
	}
	// Its slug takes it over instead.
	list = fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Slug: "held", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}}})
	if err := db.ApplyFileWorkspaces(ctx, list); err != nil {
		t.Fatal(err)
	}
	if got := orgNameOf(t, db, "github.com", "100"); got != "FABRIKAM" {
		t.Fatalf("taken over by slug: %q", got)
	}
	// A name another organization has (the slug names this one; a name
	// alone would take that one over).
	testLinkedOrg(t, db, "Other", 300, "other")
	err = db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "other", Slug: "held"}))
	if !errors.As(err, &fe) || !strings.Contains(fe.Msg, "another organization on this server, at /w/other, has that name") {
		t.Fatalf("a taken name: %v", err)
	}
	// A pending link whose account turns up linked to a held organization
	// stays pending; the event goes on.
	if err := db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Slug: "held", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "late"}}})); err != nil {
		t.Fatal(err)
	}
	testLinkedOrg(t, db, "Late", 400, "late")
	if _, err := db.InstallHostOrg(ctx, "github.com", "400", "late", nil); err != nil {
		t.Fatal(err)
	}
	if got := orgNameOf(t, db, "github.com", "400"); got != "Late" {
		t.Fatalf("late moved to %q", got)
	}
	o, _, _ := db.WorkspaceBySlug(ctx, "held", time.Now())
	if pending, err := db.OrgPendingLinks(ctx, o.ID); err != nil || len(pending) != 1 {
		t.Fatalf("pending: %+v %v", pending, err)
	}
}

// #5557 review: a project holds one code account's repositories. A file
// project whose repositories are from another code account than the
// organization's project of that name refuses the file (nothing
// changes); an event leaves that project as it is; a file project with
// no project of its name is made under its repositories' code account,
// not the organization's first one.
func TestFileOrgsProjectOneCodeAccount(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'acme'), ('github.com', '200', 'beta')`); err != nil {
		t.Fatal(err)
	}
	web, err := db.MakeProject(ctx, "github.com", "100", "acme", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ('github.com', '1', $1, 'acme/app');
		`, web.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES ('beta/site', '{}', now(), 'github.com', '2')`); err != nil {
		t.Fatal(err)
	}
	accounts := []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}, {Host: "github.com", Owner: "beta"}}
	err = db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: accounts,
		Projects: []workspaces.FileProject{{Name: "web", Repos: []string{"beta/site"}}}}))
	var fe *FileWorkspaceError
	if !errors.As(err, &fe) || !strings.Contains(fe.Msg, "orgs: FABRIKAM: its project Web is under code account acme, but the file lists beta's repositories in it") {
		t.Fatalf("got %v", err)
	}
	if got := projectRepoNames(t, db, web.ID); got != "acme/app" {
		t.Fatalf("Web holds %q after a refused file", got)
	}
	if got := orgNameOf(t, db, "github.com", "200"); got != "" {
		t.Fatalf("beta linked to %q by a refused file", got)
	}

	// The same project, set by an event (the file's projects saved
	// while beta's account was another's): Web keeps what it holds.
	if err := db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: accounts})); err != nil {
		t.Fatal(err)
	}
	o, _, err := db.WorkspaceBySlug(ctx, "fabrikam", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO org_file_projects (org_id, name, repos) VALUES ($1, 'Web', $2)`, o.ID, []string{"beta/site"}); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error { return setFileProjectsOf(ctx, tx, o.ID) }); err != nil {
		t.Fatalf("an event: %v", err)
	}
	if got := projectRepoNames(t, db, web.ID); got != "acme/app" {
		t.Fatalf("Web holds %q after an event", got)
	}

	// A file project of its own is made under beta, its repositories'
	// code account.
	if err := db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: accounts,
		Projects: []workspaces.FileProject{{Name: "Site", Repos: []string{"beta/site"}}}})); err != nil {
		t.Fatal(err)
	}
	var site, owner string
	if err := db.pool.QueryRow(ctx, `SELECT id::text, owner_id FROM projects WHERE name = 'Site'`).Scan(&site, &owner); err != nil {
		t.Fatal(err)
	}
	if owner != "200" || projectRepoNames(t, db, site) != "beta/site" {
		t.Fatalf("Site under %q holds %q, want beta's (200) with beta/site", owner, projectRepoNames(t, db, site))
	}
}

// #5557 review: a pending code account whose file organization has no
// room is left where it is: not unlinked from the organization Mergepace
// made for it, and still pending.
func TestFileOrgsPendingLinkNoRoom(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if err := db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "late"}}})); err != nil {
		t.Fatal(err)
	}
	o, _, err := db.WorkspaceBySlug(ctx, "fabrikam", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO workspace_sources (host, owner_id, org_id) SELECT 'filler.example', g::text, $1 FROM generate_series(1, $2::int) g`, o.ID, workspaces.MaxAccounts); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '400', 'late')`); err != nil {
		t.Fatal(err)
	}
	err = pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := ensureWorkspace(ctx, tx, "github.com", "400", "late"); err != nil {
			return err
		}
		return applyPendingLink(ctx, tx, "github.com", "400", "late")
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := orgNameOf(t, db, "github.com", "400"); got == "" || got == "FABRIKAM" {
		t.Fatalf("late linked to %q, want its own organization kept", got)
	}
	if pending, err := db.OrgPendingLinks(ctx, o.ID); err != nil || len(pending) != 1 {
		t.Fatalf("pending: %+v %v", pending, err)
	}
}

// #5682: with a project of the same name under each of two code accounts,
// strict mode takes the one under the file's repositories' code account
// instead of refusing because the first one is under the other.
func TestFileOrgsProjectSameNameTwoAccounts(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'acme'), ('github.com', '200', 'beta')`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES ('beta/site', '{}', now(), 'github.com', '2')`); err != nil {
		t.Fatal(err)
	}
	accounts := []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}, {Host: "github.com", Owner: "beta"}}
	if err := db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: accounts})); err != nil {
		t.Fatal(err)
	}
	// acme's is made first, so it has the lower ID.
	if _, err := db.MakeProject(ctx, "github.com", "100", "acme", "Web", alice); err != nil {
		t.Fatal(err)
	}
	betaWeb, err := db.MakeProject(ctx, "github.com", "200", "beta", "Web", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.ApplyFileWorkspaces(ctx, fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: accounts,
		Projects: []workspaces.FileProject{{Name: "Web", Repos: []string{"beta/site"}}}})); err != nil {
		t.Fatalf("strict file refused: %v", err)
	}
	if got := projectRepoNames(t, db, betaWeb.ID); got != "beta/site" {
		t.Fatalf("beta's Web holds %q, want beta/site", got)
	}
}

// #5630: the app installed on a code account the server file names (or
// repositories added to it) gives the file's project the repositories
// the code host listed, by their ID, without a settings row; a
// repository the file doesn't name, or under another account's name,
// stays out; and a saved stale name loses to the listed ID.
func TestInstallHostOrgFileProjectRepos(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	list := fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "acme"}},
		Projects: []workspaces.FileProject{{Name: "Web", Repos: []string{"acme/app", "acme/site"}}}})
	if err := db.ApplyFileWorkspaces(ctx, list); err != nil {
		t.Fatal(err)
	}
	// A settings row saved under acme/site for an older repository of
	// that name: the code host's ID for it now wins.
	if _, err := db.pool.Exec(ctx, `INSERT INTO repo_settings (repo, settings, updated_at, host, repo_id) VALUES ('acme/site', '{}', now(), 'github.com', '9')`); err != nil {
		t.Fatal(err)
	}
	if got, more, err := db.PendingLinks(ctx, 5); err != nil || more || len(got) != 1 || got[0] != (PendingLink{Host: "github.com", Owner: "acme", Org: "FABRIKAM"}) {
		t.Fatalf("pending before the install: %+v %v %v", got, more, err)
	}
	repos := []Repository{{RepoID: "1", Name: "Acme/App"}, {RepoID: "2", Name: "acme/other"}, {RepoID: "3", Name: "beta/app"}}
	if _, err := db.InstallHostOrg(ctx, "github.com", "100", "Acme", repos); err != nil {
		t.Fatal(err)
	}
	projectOf := func() string {
		t.Helper()
		var id string
		if err := db.pool.QueryRow(ctx, `SELECT p.id::text FROM projects p JOIN workspaces o ON o.id = p.org_id WHERE o.name = 'FABRIKAM' AND p.name = 'Web'`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	siteID := func(p string) string {
		t.Helper()
		var id string
		if err := db.pool.QueryRow(ctx, `SELECT repo_id FROM project_repos WHERE project_id = $1 AND repo_name = 'acme/site'`, p).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// acme/app by its listed ID; acme/site, not listed, by the saved one.
	if got := projectRepoNames(t, db, projectOf()); got != "acme/app,acme/site" || siteID(projectOf()) != "9" {
		t.Fatalf("after install: %q", got)
	}
	if got, _, err := db.PendingLinks(ctx, 5); err != nil || len(got) != 0 {
		t.Fatalf("pending after the install: %+v %v", got, err)
	}
	// Repositories added later: acme/site's listed ID replaces the stale
	// saved one.
	if _, err := db.InstallHostOrg(ctx, "github.com", "100", "acme", []Repository{{RepoID: "5", Name: "acme/site"}}); err != nil {
		t.Fatal(err)
	}
	p := projectOf()
	if got := projectRepoNames(t, db, p); got != "acme/app,acme/site" {
		t.Fatalf("after add: %q", got)
	}
	if id := siteID(p); id != "5" {
		t.Fatalf("acme/site's ID: %q, want 5", id)
	}
	// A code account the file doesn't name changes nothing.
	if _, err := db.InstallHostOrg(ctx, "github.com", "200", "beta", []Repository{{RepoID: "3", Name: "beta/app"}}); err != nil {
		t.Fatal(err)
	}
	if got := projectRepoNames(t, db, p); got != "acme/app,acme/site" {
		t.Fatalf("after another account: %q", got)
	}
}

// PendingLinks lists at most max, and says when there are more.
func TestPendingLinksMax(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	list := fileOrgs(t, workspaces.FileWorkspace{Name: "FABRIKAM", Accounts: []workspaces.FileAccount{{Host: "github.com", Owner: "beta"}, {Host: "github.com", Owner: "acme"}}})
	if err := db.ApplyFileWorkspaces(ctx, list); err != nil {
		t.Fatal(err)
	}
	got, more, err := db.PendingLinks(ctx, 1)
	if err != nil || !more || len(got) != 1 || got[0].Owner != "acme" {
		t.Fatalf("max 1: %+v %v %v", got, more, err)
	}
	if got, more, err := db.PendingLinks(ctx, 2); err != nil || more || len(got) != 2 {
		t.Fatalf("max 2: %+v %v %v", got, more, err)
	}
}
