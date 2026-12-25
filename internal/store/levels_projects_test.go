package store

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/mergepace/mergepace/internal/levels"
)

// A repository is in one project at most.
func TestRepoInOneProject(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	a, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	b, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
		t.Fatalf("adding again: %v", err)
	}
	var other *InOtherProjectError
	err = db.AddRepo(ctx, b.ID, appRepo, alice)
	if !errors.As(err, &other) || other.Project != "Mobile app" {
		t.Fatalf("err = %v, want already in Mobile app", err)
	}
	if err.Error() != "fabrikam/app is already in project Mobile app. Move it from there instead." {
		t.Fatalf("message %q", err)
	}
	// Another organization's repository can't join.
	elsewhere := Repository{Host: "github.com", OwnerID: "999", RepoID: "300", Name: "other/app"}
	if err := db.AddRepo(ctx, b.ID, elsewhere, alice); err == nil {
		t.Fatal("added another organization's repository")
	}
	// Removed, it can join the other one.
	if ok, err := db.RemoveRepo(ctx, a.ID, appRepo, alice); err != nil || !ok {
		t.Fatalf("remove: %v, %v", ok, err)
	}
	if ok, _ := db.RemoveRepo(ctx, a.ID, appRepo, alice); ok {
		t.Fatal("removed twice")
	}
	if err := db.AddRepo(ctx, b.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	c, _ := db.ReadChain(ctx, appRepo)
	if c.Project == nil || c.Project.Level.Ref.ID != b.ID {
		t.Fatalf("project = %+v, want Client X", c.Project)
	}
	if repos, _ := db.ProjectRepos(ctx, b.ID); len(repos) != 1 || repos[0].Name != "fabrikam/app" {
		t.Fatalf("Client X repos = %+v", repos)
	}
	// The table itself refuses a second row for the repository.
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id) VALUES ('github.com', '200', $1)`, a.ID); err == nil {
		t.Fatal("the table took a repository in two projects")
	}
}

// Project names are 1 to 60 characters and unique per organization,
// whatever their letter case.
func TestProjectNames(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "  Mobile app ", alice)
	if err != nil || p.Name != "Mobile app" || !regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`).MatchString(p.ID) {
		t.Fatalf("made %+v, %v", p, err)
	}
	var taken *ProjectNameTakenError
	if _, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "mobile APP", alice); !errors.As(err, &taken) {
		t.Fatalf("err = %v, want the name taken", err)
	}
	if _, err := db.MakeProject(ctx, "github.com", "101", "other", "Mobile app", alice); err != nil {
		t.Fatalf("another organization: %v", err)
	}
	for _, name := range []string{"", "   ", strings.Repeat("é", 61), "two\nlines"} {
		if _, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", name, alice); !errors.Is(err, ErrProjectName) {
			t.Fatalf("%q: err = %v, want ErrProjectName", name, err)
		}
	}
	if _, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", strings.Repeat("é", 60), alice); err != nil {
		t.Fatalf("60 characters: %v", err)
	}
	q, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	if err := db.RenameProject(ctx, q.ID, "MOBILE app", alice); !errors.As(err, &taken) {
		t.Fatalf("rename: err = %v, want the name taken", err)
	}
	if err := db.RenameProject(ctx, q.ID, "Client Y", alice); err != nil {
		t.Fatal(err)
	}
	list, _ := db.Projects(ctx, "github.com", "100")
	// Sorted by name in the database's collation: "Client Y" comes first
	// in any of them; where "éé…" sorts depends on it.
	if len(list) != 3 || list[0].Name != "Client Y" || (list[1].Name != "Mobile app" && list[2].Name != "Mobile app") {
		t.Fatalf("projects = %+v", list)
	}
	if err := db.RenameProject(ctx, "not-a-uuid", "x", alice); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("err = %v, want not found", err)
	}
}

// Deleting a project: its repositories are in no project, its settings
// stop applying and are kept in history; saving at it is then refused.
func TestDeleteProject(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	p, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	db.AddRepo(ctx, p.ID, appRepo, alice)
	db.AddRepo(ctx, p.ID, webRepo, alice)
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Label, "mobile", 0, "Task label."); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, p.ID, bob); err != nil {
		t.Fatal(err)
	}
	c, _ := db.ReadChain(ctx, appRepo)
	if c.Project != nil {
		t.Fatalf("project = %+v after delete", c.Project)
	}
	h, _ := db.History(ctx, p.Ref(), levels.Label)
	if len(h) != 2 || h[0].ValueBefore != "mobile" || h[0].By != bob || !strings.Contains(h[0].Summary, "2 repositories") {
		t.Fatalf("history = %+v", h)
	}
	if _, err := db.SetSetting(ctx, p.Ref(), alice, levels.Label, "x", 0, ""); !errors.Is(err, ErrProjectNoSettings) {
		t.Fatalf("err = %v, want refused: projects hold no settings", err)
	}
	if err := db.DeleteProject(ctx, p.ID, bob); !errors.Is(err, ErrProjectNotFound) {
		t.Fatalf("err = %v, want not found", err)
	}
	a, _ := db.AuditFor(ctx, orgRef(appRepo), 0)
	if len(a) != 2 || a[0].What != "project deleted" || a[1].What != "project made" {
		t.Fatalf("organization audit = %+v", a)
	}
}

// A deleted project is kept 30 days: its name, who made it, its
// organization, its repositories and its settings and locks read back; then
// DeleteOldProjects removes it with its history, with an audit entry.
func TestDeletedProjectKept30Days(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO host_owners (host, owner_id, owner_login) VALUES ('github.com', '100', 'fabrikam')`); err != nil {
		t.Fatal(err)
	}
	p, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err := db.AddRepo(ctx, p.ID, webRepo, alice); err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Label, "mobile", 0, "Task label."); err != nil {
		t.Fatal(err)
	}
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Label, "mobile-ready", 1, "Task label."); err != nil {
		t.Fatal(err)
	}
	if _, err := savedChangesBeforeTheMove(ctx, db, p.Ref(), alice, []Change{{Setting: levels.Agents, Op: SetLock, Lock: levels.Stricter, Value: levels.AgentRange{Fewest: 1, Most: 3}, Summary: "Only stricter below."}}); err != nil {
		t.Fatal(err)
	}
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Instructions, "Be brief.", 0, "Instructions."); err != nil {
		t.Fatal(err)
	}
	if _, err := usedParentBeforeTheMove(ctx, db, p.Ref(), alice, levels.Instructions, 1, "Instructions: use the organization's."); err != nil {
		t.Fatal(err)
	}
	beforeDelete := time.Now()
	if err := db.DeleteProject(ctx, p.ID, bob); err != nil {
		t.Fatal(err)
	}
	d, err := db.DeletedProject(ctx, strings.ToUpper(p.ID))
	if err != nil {
		t.Fatal(err)
	}
	if d.ID != p.ID || d.Name != "Mobile app" || d.Host != "github.com" || d.OwnerID != "100" || d.MadeBy != alice || !d.MadeAt.Equal(p.MadeAt) || d.DeletedBy != bob || d.DeletedAt.Before(beforeDelete.Add(-time.Minute)) {
		t.Fatalf("deleted project = %+v", d)
	}
	if len(d.Repos) != 2 || d.Repos[0] != (Repository{Host: "github.com", OwnerID: "100", RepoID: "200", Name: "fabrikam/app"}) || d.Repos[1].Name != "fabrikam/web" {
		t.Fatalf("repositories = %+v", d.Repos)
	}
	st := d.Level.Level.Settings
	if len(st) != 2 || st[levels.Label].Value != "mobile-ready" || st[levels.Agents].Lock != levels.Stricter || !st[levels.Agents].IsSet() {
		t.Fatalf("settings = %+v", st)
	}
	if v := d.Level.Versions; v[levels.Label] != 3 || v[levels.Agents] != 2 || v[levels.Instructions] != 3 {
		t.Fatalf("versions = %+v, want the delete's history versions", v)
	}
	if d.Level.Level.Ref != p.Ref() {
		t.Fatalf("level = %+v", d.Level.Level.Ref)
	}
	// The organization's audit entry names it.
	a, _ := db.AuditFor(ctx, orgRef(appRepo), 0)
	if len(a) != 2 || a[0].What != "project deleted" || a[0].Level.Name != "fabrikam" || a[0].By != bob {
		t.Fatalf("organization audit = %+v", a)
	}
	// A live project, or none, isn't a deleted one.
	live, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	for _, id := range []string{live.ID, "not-a-uuid"} {
		if _, err := db.DeletedProject(ctx, id); !errors.Is(err, ErrDeletedProjectNotFound) {
			t.Fatalf("%s: err = %v, want not found", id, err)
		}
	}
	// Nothing is old enough yet.
	if n, failed, err := db.DeleteOldProjects(ctx, nil); err != nil || n != 0 || len(failed) != 0 {
		t.Fatalf("removed %d (failed %v), %v; want 0", n, failed, err)
	}
	// Another deleted project, recent, is kept when the first one goes.
	if _, err := savedBeforeTheMove(ctx, db, live.Ref(), alice, levels.Label, "x", 0, "Task label."); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, live.ID, alice); err != nil {
		t.Fatal(err)
	}
	if list, err := db.DeletedProjects(ctx, "github.com", "100"); err != nil || len(list) != 2 || list[0].ID != live.ID || list[1].ID != p.ID {
		t.Fatalf("deleted projects = %+v, %v; want Client X then Mobile app", list, err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE deleted_projects SET deleted_at = deleted_at - interval '31 days' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	// Past 30 days it can't be read back, even before it is removed.
	if _, err := db.DeletedProject(ctx, p.ID); !errors.Is(err, ErrDeletedProjectNotFound) {
		t.Fatalf("err = %v, want not found after 30 days", err)
	}
	if list, _ := db.DeletedProjects(ctx, "github.com", "100"); len(list) != 1 || list[0].ID != live.ID {
		t.Fatalf("deleted projects = %+v, want Client X only", list)
	}
	if n, failed, err := db.DeleteOldProjects(ctx, nil); err != nil || n != 1 || len(failed) != 0 {
		t.Fatalf("removed %d (failed %v), %v; want 1", n, failed, err)
	}
	if h, _ := db.History(ctx, p.Ref(), levels.Label); len(h) != 0 {
		t.Fatalf("history after 30 days = %+v, want none", h)
	}
	var left int
	db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM deleted_projects WHERE id = $1) + (SELECT count(*) FROM deleted_project_repos WHERE project_id = $1)
		+ (SELECT count(*) FROM level_settings_history WHERE level_key = $1::text)`, p.ID).Scan(&left)
	if left != 0 {
		t.Fatalf("%d rows of Mobile app left", left)
	}
	if h, _ := db.History(ctx, live.Ref(), levels.Label); len(h) != 2 {
		t.Fatalf("Client X history = %d rows, want 2 (kept)", len(h))
	}
	if _, err := db.DeletedProject(ctx, live.ID); err != nil {
		t.Fatalf("Client X: %v", err)
	}
	for _, ref := range []levels.Ref{orgRef(appRepo), p.Ref()} {
		a, _ := db.AuditFor(ctx, ref, 1)
		if len(a) != 1 || a[0].What != "project gone" || !a[0].By.IsServer() || a[0].By != ServerWho || !strings.Contains(a[0].Summary, "Mobile app") {
			t.Fatalf("%s audit = %+v", ref.Kind, a)
		}
		if ref.Kind == levels.Org && a[0].Level.Name != "fabrikam" {
			t.Fatalf("organization audit name = %q, want fabrikam", a[0].Level.Name)
		}
	}
	if n, failed, err := db.DeleteOldProjects(ctx, nil); err != nil || n != 0 || len(failed) != 0 {
		t.Fatalf("again: removed %d (failed %v), %v; want 0", n, failed, err)
	}
}

// A project brought back after its delete ("Undo the delete") keeps its
// history when its old deleted row is purged: only the stale row goes, with
// no "project gone" entry.
func TestDeleteOldProjectsKeepsRestored(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Label, "mobile", 0, "Task label."); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, p.ID, bob); err != nil {
		t.Fatal(err)
	}
	// Brought back with the same ID, and its old deleted row left behind.
	if _, err := db.pool.Exec(ctx, `INSERT INTO projects (id, host, owner_id, name) VALUES ($1, 'github.com', '100', 'Mobile app')`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE deleted_projects SET deleted_at = deleted_at - interval '31 days' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	before, _ := db.History(ctx, p.Ref(), levels.Label)
	if len(before) == 0 {
		t.Fatal("no history before the purge")
	}
	if n, failed, err := db.DeleteOldProjects(ctx, nil); err != nil || n != 1 || len(failed) != 0 {
		t.Fatalf("removed %d (failed %v), %v; want 1 (the stale deleted row)", n, failed, err)
	}
	if h, _ := db.History(ctx, p.Ref(), levels.Label); len(h) != len(before) {
		t.Fatalf("history after the purge = %d rows, want %d (kept)", len(h), len(before))
	}
	var left int
	db.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM deleted_projects WHERE id = $1) + (SELECT count(*) FROM deleted_project_repos WHERE project_id = $1)`, p.ID).Scan(&left)
	if left != 0 {
		t.Fatalf("%d stale deleted rows left", left)
	}
	a, _ := db.AuditFor(ctx, p.Ref(), 0)
	for _, e := range a {
		if e.What == "project gone" {
			t.Fatalf("audit = %+v, want no \"project gone\" for a live project", a)
		}
	}
	if n, failed, err := db.DeleteOldProjects(ctx, nil); err != nil || n != 0 || len(failed) != 0 {
		t.Fatalf("again: removed %d (failed %v), %v; want 0", n, failed, err)
	}
}

// oldDeletedProject makes a project with some history, deletes it and moves
// its delete past 30 days.
func oldDeletedProject(t *testing.T, db *DB, name string) Project {
	t.Helper()
	ctx := context.Background()
	p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", name, alice)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Label, "mobile", 0, "Task label."); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, p.ID, bob); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, `UPDATE deleted_projects SET deleted_at = deleted_at - interval '31 days' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	return p
}

// A project brought back after DeleteOldProjects read the old ones, but
// before it removed them, keeps its history and gets no "project gone"
// entry.
func TestDeleteOldProjectsRestoredMeanwhile(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	p := oldDeletedProject(t, db, "Mobile app")
	before, _ := db.History(ctx, p.Ref(), levels.Label)
	if len(before) == 0 {
		t.Fatal("no history before the purge")
	}
	afterOldProjectsRead = func() {
		if _, err := db.pool.Exec(ctx, `INSERT INTO projects (id, host, owner_id, name) VALUES ($1, 'github.com', '100', 'Mobile app')`, p.ID); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { afterOldProjectsRead = nil })
	if n, failed, err := db.DeleteOldProjects(ctx, nil); err != nil || n != 1 || len(failed) != 0 {
		t.Fatalf("removed %d (failed %v), %v; want 1 (the stale deleted row)", n, failed, err)
	}
	if h, _ := db.History(ctx, p.Ref(), levels.Label); len(h) != len(before) {
		t.Fatalf("history after the purge = %d rows, want %d (kept)", len(h), len(before))
	}
	for _, ref := range []levels.Ref{orgRef(appRepo), p.Ref()} {
		a, _ := db.AuditFor(ctx, ref, 0)
		for _, e := range a {
			if e.What == "project gone" {
				t.Fatalf("%s audit = %+v, want no \"project gone\" for a project brought back", ref.Kind, a)
			}
		}
	}
}

// One deleted project that can't be removed doesn't stop the others: it is
// reported, left as it was, and left out when the caller skips it.
func TestDeleteOldProjectsGoesOnPastFailure(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	bad := oldDeletedProject(t, db, "Broken")
	good := oldDeletedProject(t, db, "Mobile app")
	// Removing the broken one's deleted row fails, as a database error would.
	if _, err := db.pool.Exec(ctx, `CREATE FUNCTION refuse_delete() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN RAISE EXCEPTION 'refused for the test'; END $$`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.pool.Exec(ctx, fmt.Sprintf(`CREATE TRIGGER refuse BEFORE DELETE ON deleted_projects FOR EACH ROW
		WHEN (OLD.id = '%s') EXECUTE FUNCTION refuse_delete()`, bad.ID)); err != nil {
		t.Fatal(err)
	}
	n, failed, err := db.DeleteOldProjects(ctx, nil)
	if err != nil || n != 1 {
		t.Fatalf("removed %d, %v; want 1", n, err)
	}
	if len(failed) != 1 || failed[0].ID != bad.ID || failed[0].Name != "Broken" || failed[0].Err == nil || !strings.Contains(failed[0].Err.Error(), "refused for the test") {
		t.Fatalf("failed = %+v, want Broken", failed)
	}
	if h, _ := db.History(ctx, good.Ref(), levels.Label); len(h) != 0 {
		t.Fatalf("Mobile app history = %+v, want none", h)
	}
	if a, _ := db.AuditFor(ctx, good.Ref(), 1); len(a) != 1 || a[0].What != "project gone" {
		t.Fatalf("Mobile app audit = %+v, want project gone", a)
	}
	// The broken one is left as it was: its deleted row, its history, and no
	// "project gone" entry.
	var rows int
	db.pool.QueryRow(ctx, `SELECT count(*) FROM deleted_projects WHERE id = $1`, bad.ID).Scan(&rows)
	if h, _ := db.History(ctx, bad.Ref(), levels.Label); rows != 1 || len(h) == 0 {
		t.Fatalf("Broken: %d deleted rows and %d history rows, want both kept", rows, len(h))
	}
	if a, _ := db.AuditFor(ctx, bad.Ref(), 1); len(a) == 1 && a[0].What == "project gone" {
		t.Fatalf("Broken audit = %+v, want no project gone", a)
	}
	// Skipped, nothing is left to do; not skipped, it is tried again.
	if n, failed, err := db.DeleteOldProjects(ctx, []string{bad.ID}); err != nil || n != 0 || len(failed) != 0 {
		t.Fatalf("skipping it: removed %d (failed %v), %v; want 0", n, failed, err)
	}
	if n, failed, err := db.DeleteOldProjects(ctx, nil); err != nil || n != 0 || len(failed) != 1 {
		t.Fatalf("again: removed %d (failed %v), %v; want it failing again", n, failed, err)
	}
	if _, err := db.pool.Exec(ctx, `DROP TRIGGER refuse ON deleted_projects`); err != nil {
		t.Fatal(err)
	}
	if n, failed, err := db.DeleteOldProjects(ctx, nil); err != nil || n != 1 || len(failed) != 0 {
		t.Fatalf("fixed: removed %d (failed %v), %v; want 1", n, failed, err)
	}
}

// An organization has at most MaxProjects projects and a project at most
// MaxProjectRepos repositories; the lists stop there too.
func TestProjectCaps(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	if _, err := db.pool.Exec(ctx, `INSERT INTO projects (id, host, owner_id, name)
		SELECT gen_random_uuid(), 'github.com', '100', 'p' || i FROM generate_series(1, $1::int) i`, MaxProjects-1); err != nil {
		t.Fatal(err)
	}
	p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatalf("the last one: %v", err)
	}
	_, err = db.MakeProject(ctx, "github.com", "100", "fabrikam", "One more", alice)
	if err == nil || err.Error() != "This organization already has 1000 projects, the most it can have. Delete one it no longer needs, then make this one." {
		t.Fatalf("err = %v, want the cap", err)
	}
	if _, err := db.MakeProject(ctx, "github.com", "101", "other", "One more", alice); err != nil {
		t.Fatalf("another organization: %v", err)
	}
	if list, err := db.Projects(ctx, "github.com", "100"); err != nil || len(list) != MaxProjects {
		t.Fatalf("projects = %d, %v; want %d", len(list), err, MaxProjects)
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name)
		SELECT 'github.com', 'r' || i, $1, 'fabrikam/r' || i FROM generate_series(1, $2::int) i`, p.ID, MaxProjectRepos-1); err != nil {
		t.Fatal(err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatalf("the last one: %v", err)
	}
	err = db.AddRepo(ctx, p.ID, webRepo, alice)
	if err == nil || err.Error() != "Project Mobile app already holds 10000 repositories, the most one project can hold. Remove one it no longer needs, or put fabrikam/web in another project." {
		t.Fatalf("err = %v, want the cap", err)
	}
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatalf("adding one it holds again: %v", err)
	}
	if repos, err := db.ProjectRepos(ctx, p.ID); err != nil || len(repos) != MaxProjectRepos {
		t.Fatalf("repositories = %d, %v; want %d", len(repos), err, MaxProjectRepos)
	}
	c, _ := db.ReadChain(ctx, webRepo)
	if c.Project != nil {
		t.Fatalf("fabrikam/web is in %+v", c.Project)
	}
}

// Every project change needs who made it, as Save does.
func TestProjectChangesNeedWho(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	p, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	db.AddRepo(ctx, p.ID, appRepo, alice)
	const want = "A change needs who made it. Sign in again."
	_, err1 := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", Who{})
	err2 := db.RenameProject(ctx, p.ID, "Client X", Who{})
	err3 := db.AddRepo(ctx, p.ID, webRepo, Who{})
	_, err4 := db.RemoveRepo(ctx, p.ID, appRepo, Who{})
	err5 := db.DeleteProject(ctx, p.ID, Who{})
	for i, err := range []error{err1, err2, err3, err4, err5} {
		if err == nil || err.Error() != want {
			t.Errorf("change %d: err = %v, want %q", i+1, err, want)
		}
	}
	list, _ := db.Projects(ctx, "github.com", "100")
	repos, _ := db.ProjectRepos(ctx, p.ID)
	if len(list) != 1 || list[0].Name != "Mobile app" || len(repos) != 1 || repos[0].Name != "fabrikam/app" {
		t.Fatalf("after refused changes: projects %+v, repositories %+v", list, repos)
	}
}

// AddRepo: the other project deleted between the insert and the read gives
// a sentence; adding a repository again to its own project refreshes its
// name.
func TestAddRepoRaceAndRename(t *testing.T) {
	db := testDB(t)
	ctx := context.Background()
	a, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	b, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { afterAddConflict = nil })
	afterAddConflict = func() {
		afterAddConflict = nil
		if err := db.DeleteProject(ctx, a.ID, bob); err != nil {
			t.Errorf("delete meanwhile: %v", err)
		}
	}
	err := db.AddRepo(ctx, b.ID, appRepo, alice)
	if err == nil || err.Error() != "fabrikam/app changed projects while it was being added. Try again." {
		t.Fatalf("err = %v, want try again", err)
	}
	if err := db.AddRepo(ctx, b.ID, appRepo, alice); err != nil {
		t.Fatalf("trying again: %v", err)
	}
	v, _ := db.SettingsVersion(ctx)
	renamed := appRepo
	renamed.Name = "fabrikam/mobile"
	if err := db.AddRepo(ctx, b.ID, renamed, alice); err != nil {
		t.Fatal(err)
	}
	if repos, _ := db.ProjectRepos(ctx, b.ID); len(repos) != 1 || repos[0].Name != "fabrikam/mobile" {
		t.Fatalf("repositories = %+v, want the new name", repos)
	}
	if after, _ := db.SettingsVersion(ctx); after != v+1 {
		t.Fatalf("settings version %d, want %d", after, v+1)
	}
	// The same name again changes nothing.
	if err := db.AddRepo(ctx, b.ID, renamed, alice); err != nil {
		t.Fatal(err)
	}
	if after, _ := db.SettingsVersion(ctx); after != v+1 {
		t.Fatalf("settings version %d, want %d (unchanged)", after, v+1)
	}
}

// A delete after a preview is refused when the project's repositories
// changed since; the preview's lines follow the summary in the audit.
func TestDeleteProjectChecked(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	if err := db.AddRepo(ctx, p.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProjectChecked(ctx, p.ID, bob, nil, "", nil); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("preview without fabrikam/app: %v", err)
	}
	if err := db.DeleteProjectChecked(ctx, p.ID, bob, []string{RepoKey(appRepo.Host, appRepo.RepoID), "github.com:201"}, "", nil); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("preview with another repository: %v", err)
	}
	if err := db.DeleteProjectChecked(ctx, p.ID, bob, []string{strings.ToUpper(RepoKey(appRepo.Host, appRepo.RepoID))}, "Looser: risky files.", nil); err != nil {
		t.Fatal(err)
	}
	list, _ := db.AuditFor(ctx, p.Ref(), 1)
	if len(list) != 1 || list[0].Summary != "Deleted project Client X; its 1 repository is now in no project. Looser: risky files." {
		t.Errorf("audit: %+v", list)
	}
}

// A rename queues a recheck of each of the project's repositories, so a
// check run's "from project <name>" shows the new name.
func TestRenameProjectQueuesRechecks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	for _, r := range []Repository{appRepo, webRepo} {
		if err := db.AddRepo(ctx, p.ID, r, alice); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM level_rechecks`); err != nil {
		t.Fatal(err)
	}
	if err := db.RenameProject(ctx, p.ID, "Client Y", alice); err != nil {
		t.Fatal(err)
	}
	rows, _ := db.pool.Query(ctx, `SELECT level_key FROM level_rechecks WHERE level_kind = 'repo' ORDER BY level_key`)
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	want := []string{RepoKey(appRepo.Host, appRepo.RepoID), RepoKey(webRepo.Host, webRepo.RepoID)}
	if !slices.Equal(got, want) {
		t.Errorf("rechecks queued %v, want %v", got, want)
	}
}
