package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
)

// deletedForUndo makes project Mobile app with fabrikam/app and fabrikam/web, a
// value and a lock, deletes it, and reads it back as the undo's preview
// does.
func deletedForUndo(t *testing.T, db *DB) (Project, DeletedProject) {
	t.Helper()
	ctx := context.Background()
	p, err := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []Repository{appRepo, webRepo} {
		if err := db.AddRepo(ctx, p.ID, r, alice); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Label, "mobile", 0, "Task label."); err != nil {
		t.Fatal(err)
	}
	if _, err := savedChangesBeforeTheMove(ctx, db, p.Ref(), alice, []Change{{Setting: levels.Agents, Op: SetLock, Lock: levels.Stricter, Value: levels.AgentRange{Fewest: 1, Most: 3}, Summary: "Only stricter below."}}); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteProject(ctx, p.ID, bob); err != nil {
		t.Fatal(err)
	}
	d, err := db.DeletedProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	return p, d
}

// undoOf is the undo of d as its preview would send it: the repositories
// in no project.
func undoOf(d DeletedProject, who Who) ProjectUndo {
	u := ProjectUndo{ID: d.ID, DeletedAt: d.DeletedAt, Who: who, Repos: []string{}}
	for _, r := range d.Repos {
		if _, ok := d.Elsewhere[strings.ToLower(RepoKey(r.Host, r.RepoID))]; !ok {
			u.Repos = append(u.Repos, RepoKey(r.Host, r.RepoID))
		}
	}
	return u
}

// "Undo the delete" within 30 days brings back the project, its settings
// and locks, and its repositories, with an audit entry and rechecks; it is
// then no longer a deleted project.
func TestUndoProjectDelete(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, d := deletedForUndo(t, db)
	if len(d.Elsewhere) != 0 {
		t.Fatalf("elsewhere = %+v, want none", d.Elsewhere)
	}
	if _, err := db.pool.Exec(ctx, `DELETE FROM level_rechecks`); err != nil {
		t.Fatal(err)
	}
	u := undoOf(d, alice)
	u.Note = "Nothing gets looser."
	got, err := db.UndoProjectDelete(ctx, u)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != p.ID || got.Name != "Mobile app" || got.MadeBy != alice || !got.MadeAt.Equal(p.MadeAt) {
		t.Fatalf("brought back = %+v", got)
	}
	c, err := db.ReadChain(ctx, appRepo)
	if err != nil || c.Project == nil || c.Project.Level.Ref.ID != p.ID {
		t.Fatalf("fabrikam/app's chain = %+v, %v; want in Mobile app", c, err)
	}
	// Its settings don't come back: projects hold none since they became
	// groups (#326). What it set stays in its history.
	if st := c.Project.Level.Settings; len(st) != 0 {
		t.Fatalf("settings = %+v, want none", st)
	}
	if h, _ := db.History(ctx, p.Ref(), levels.Label); len(h) != 2 || strings.Contains(h[0].Summary, "Brought back") {
		t.Fatalf("history = %+v", h)
	}
	if repos, _ := db.ProjectRepos(ctx, p.ID); len(repos) != 2 {
		t.Fatalf("repositories = %+v", repos)
	}
	if got := pendingRechecks(t, db); len(got) != 2 {
		t.Fatalf("rechecks = %q, want fabrikam/app and fabrikam/web", got)
	}
	for _, ref := range []levels.Ref{orgRef(appRepo), p.Ref()} {
		a, _ := db.AuditFor(ctx, ref, 1)
		if len(a) != 1 || a[0].What != "project brought back" || a[0].By != alice ||
			a[0].Summary != "Brought back project Mobile app and its 2 repositories. Nothing gets looser." {
			t.Fatalf("%s audit = %+v", ref.Kind, a)
		}
	}
	if _, err := db.DeletedProject(ctx, p.ID); !errors.Is(err, ErrDeletedProjectNotFound) {
		t.Fatalf("still deleted: %v", err)
	}
	if _, err := db.UndoProjectDelete(ctx, u); !errors.Is(err, ErrDeletedProjectNotFound) {
		t.Fatalf("undo twice: %v", err)
	}
	// Deleted again, it can be brought back again.
	if err := db.DeleteProject(ctx, p.ID, bob); err != nil {
		t.Fatal(err)
	}
	d2, err := db.DeletedProject(ctx, p.ID)
	if err != nil || len(d2.Level.Level.Settings) != 0 {
		t.Fatalf("deleted again = %+v, %v", d2, err)
	}
	if _, err := db.UndoProjectDelete(ctx, undoOf(d2, alice)); err != nil {
		t.Fatal(err)
	}
}

// A repository put in another project after the delete stays there; the
// others come back. The audit says so.
func TestUndoProjectDeleteLeavesMovedRepo(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, _ := deletedForUndo(t, db)
	other, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	if err := db.AddRepo(ctx, other.ID, webRepo, alice); err != nil {
		t.Fatal(err)
	}
	d, err := db.DeletedProject(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if e := d.Elsewhere[RepoKey(webRepo.Host, webRepo.RepoID)]; e.ID != other.ID || e.Name != "Client X" || len(d.Elsewhere) != 1 {
		t.Fatalf("elsewhere = %+v", d.Elsewhere)
	}
	u := undoOf(d, alice)
	if len(u.Repos) != 1 {
		t.Fatalf("repos = %v", u.Repos)
	}
	if _, err := db.UndoProjectDelete(ctx, u); err != nil {
		t.Fatal(err)
	}
	if c, _ := db.ReadChain(ctx, webRepo); c.Project == nil || c.Project.Level.Ref.ID != other.ID {
		t.Fatalf("fabrikam/web = %+v, want still in Client X", c.Project)
	}
	if c, _ := db.ReadChain(ctx, appRepo); c.Project == nil || c.Project.Level.Ref.ID != p.ID {
		t.Fatalf("fabrikam/app = %+v, want back in Mobile app", c.Project)
	}
	if a, _ := db.AuditFor(ctx, p.Ref(), 1); len(a) != 1 || !strings.Contains(a[0].Summary, "1 of its 2 repositories (the others are in another project now)") {
		t.Fatalf("audit = %+v", a)
	}
}

// Refused, changing nothing: a name taken again, past 30 days, and a
// preview that is stale (a repository moved, a setting changed, deleted
// again since).
func TestUndoProjectDeleteRefused(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, d := deletedForUndo(t, db)
	u := undoOf(d, alice)

	// The name is taken again (whatever the letter case).
	taken, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "MOBILE APP", alice)
	var refused *RefusedError
	if _, err := db.UndoProjectDelete(ctx, u); !errors.As(err, &refused) ||
		refused.Msg != `This organization has another project named "MOBILE APP" now, so project Mobile app can't come back. Rename that project first, then undo the delete.` {
		t.Fatalf("name taken: %v", err)
	}
	if err := db.RenameProject(ctx, taken.ID, "Old phone app", alice); err != nil {
		t.Fatal(err)
	}

	// Stale: a repository went into another project since the preview.
	if err := db.AddRepo(ctx, taken.ID, webRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UndoProjectDelete(ctx, u); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("repository moved since: %v", err)
	}
	if _, err := db.RemoveRepo(ctx, taken.ID, webRepo, alice); err != nil {
		t.Fatal(err)
	}
	// Stale: a setting the preview read changed.
	org, _ := db.ReadChain(ctx, appRepo)
	u.Versions = []LevelVersions{{Level: org.Org.Level.Ref, Versions: org.Org.Versions}}
	if _, err := db.SetSetting(ctx, org.Org.Level.Ref, alice, levels.Instructions, "Be brief.", 0, "Instructions."); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UndoProjectDelete(ctx, u); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("setting changed since: %v", err)
	}
	u.Versions = nil
	// Stale: a delete other than the one the preview read.
	stale := u
	stale.DeletedAt = d.DeletedAt.Add(-time.Second)
	if _, err := db.UndoProjectDelete(ctx, stale); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("another delete: %v", err)
	}
	// Past 30 days.
	if _, err := db.pool.Exec(ctx, `UPDATE deleted_projects SET deleted_at = deleted_at - interval '31 days' WHERE id = $1`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.UndoProjectDelete(ctx, u); !errors.Is(err, ErrDeletedProjectNotFound) {
		t.Fatalf("past 30 days: %v", err)
	}
	if _, err := db.UndoProjectDelete(ctx, ProjectUndo{ID: "not-a-uuid", Who: alice}); !errors.Is(err, ErrDeletedProjectNotFound) {
		t.Fatalf("no such project: %v", err)
	}
	if _, err := db.UndoProjectDelete(ctx, ProjectUndo{ID: p.ID, Who: ServerWho}); err == nil {
		t.Fatal("undo as the server: allowed")
	}
	// Nothing came back.
	if c, _ := db.ReadChain(ctx, appRepo); c.Project != nil {
		t.Fatalf("fabrikam/app = %+v, want in no project", c.Project)
	}
	var n int
	db.pool.QueryRow(ctx, `SELECT count(*) FROM level_settings WHERE level_kind = 'project' AND level_key = $1`, p.ID).Scan(&n)
	if n != 0 {
		t.Fatalf("%d settings rows came back", n)
	}
}

// Bringing a project back with a usage budget of its own rebuilds its
// buckets in the undo's transaction.
func TestUndoProjectDeleteRebuildsBuckets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	p, d := deletedForUndo(t, db)
	now := time.Now().UTC()
	if _, err := db.pool.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES ('project', $1, '', $2, 7)`,
		p.ID, now.Truncate(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	u := undoOf(d, alice)
	u.Buckets = &UndoBuckets{Now: now, Counts: func(string) (*BudgetCount, error) { return &BudgetCount{}, nil }}
	if _, err := db.UndoProjectDelete(ctx, u); err != nil {
		t.Fatal(err)
	}
	if rep, _ := bucketSum(t, db, BudgetProject, p.ID); rep != 0 {
		t.Errorf("buckets after the undo: %v, want rebuilt empty", rep)
	}
}
