package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/levels"
)

// A move after a preview: the repository leaves one project and joins the
// other in one step, with a recheck, a new settings version and audit
// entries carrying the preview's lines; refused when the repository isn't
// where the preview found it, or to another organization's project.
func TestMoveProjectRepo(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	a, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	b, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	other, _ := db.MakeProject(ctx, "github.com", "999", "elsewhere", "Theirs", alice)
	if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	// The preview found it in no project: refused, nothing moves.
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: "", To: b.ID, Who: alice}); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("stale move: %v, want ErrProjectsChanged", err)
	}
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: a.ID, To: other.ID, Who: alice}); err == nil ||
		!strings.Contains(err.Error(), "isn't in project Theirs's organization") {
		t.Fatalf("move to another organization: %v", err)
	}
	v, _ := db.SettingsVersion(ctx)
	summary := `Moving fabrikam/app from project Client X to project Mobile app changes: Looser: "Anything else" was 1 person.`
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: a.ID, To: b.ID, Who: bob, Summary: summary}); err != nil {
		t.Fatal(err)
	}
	if after, _ := db.SettingsVersion(ctx); after != v+1 {
		t.Errorf("settings version %d, want %d", after, v+1)
	}
	c, _ := db.ReadChain(ctx, appRepo)
	if c.Project == nil || c.Project.Level.Ref.ID != b.ID {
		t.Fatalf("project after the move: %+v", c.Project)
	}
	if repos, _ := db.ProjectRepos(ctx, a.ID); len(repos) != 0 {
		t.Errorf("still in Client X: %+v", repos)
	}
	for _, ref := range []levels.Ref{a.Ref(), b.Ref(), repoRef(appRepo)} {
		list, _ := db.AuditFor(ctx, ref, 1)
		if len(list) != 1 || list[0].What != "repository moved" || list[0].Summary != summary || list[0].By != bob {
			t.Errorf("audit of %s: %+v", ref.Name, list)
		}
	}
	var queued int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM level_rechecks WHERE level_key = $1`, RepoKey(appRepo.Host, appRepo.RepoID)).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 1 {
		t.Errorf("rechecks queued for fabrikam/app: %d, want 1", queued)
	}
	// Out of a project: "Not in a project".
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: b.ID, To: "", Who: bob}); err != nil {
		t.Fatal(err)
	}
	if c, _ := db.ReadChain(ctx, appRepo); c.Project != nil {
		t.Fatalf("still in a project: %+v", c.Project)
	}
	if list, _ := db.AuditFor(ctx, repoRef(appRepo), 1); len(list) != 1 || list[0].Summary != `Moved fabrikam/app from project Mobile app to "Not in a project".` {
		t.Errorf("audit without a preview's lines: %+v", list)
	}
	// A deleted project is a change since the preview.
	_ = db.DeleteProject(ctx, a.ID, alice)
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: "", To: a.ID, Who: bob}); !errors.Is(err, ErrProjectsChanged) {
		t.Errorf("move into a deleted project: %v", err)
	}
}

// A move rebuilds the usage buckets of the projects with a budget of their
// own, in its transaction: their old buckets go (no reports count now);
// another project's are left alone.
func TestMoveProjectRepoRebuildsBuckets(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	a, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	b, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for _, id := range []string{a.ID, b.ID} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO usage_buckets (level_kind, level_key, tier, bucket, reported) VALUES ('project', $1, '', $2, 7)`,
			id, now.Truncate(10*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	counts := func(string) (*BudgetCount, error) { return &BudgetCount{}, nil }
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: a.ID, To: b.ID, Who: bob,
		Buckets: &MoveBuckets{Projects: []string{a.ID}, Counts: counts, Now: now}}); err != nil {
		t.Fatal(err)
	}
	if rep, _ := bucketSum(t, db, BudgetProject, a.ID); rep != 0 {
		t.Errorf("Client X's buckets after the move: %v, want rebuilt empty", rep)
	}
	if rep, _ := bucketSum(t, db, BudgetProject, b.ID); rep != 7 {
		t.Errorf("Mobile app has no budget of its own, its buckets: %v, want left alone (7)", rep)
	}
}

// versionsOfChain is the versions a preview would have read.
func versionsOfChain(c StoredChain) []LevelVersions {
	var out []LevelVersions
	for _, l := range []*StoredLevel{c.Org, c.Project, c.Repo} {
		if l != nil {
			out = append(out, LevelVersions{Level: l.Level.Ref, Versions: l.Versions})
		}
	}
	return out
}

// A move or a delete is refused when a setting at one of the levels the
// preview read changed since: compared in the store's transaction, with the
// move or delete not made.
func TestMoveAndDeleteRefuseChangedSettings(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	a, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	b, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := savedBeforeTheMove(ctx, db, a.Ref(), alice, levels.Label, "x", 0, ""); err != nil {
		t.Fatal(err)
	}
	c, _ := db.ReadChain(ctx, appRepo)
	pv := versionsOfChain(c)
	// A setting at the project changes after the preview.
	if _, err := savedBeforeTheMove(ctx, db, a.Ref(), alice, levels.Label, "y", c.Project.Version(levels.Label), ""); err != nil {
		t.Fatal(err)
	}
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: a.ID, To: b.ID, Who: bob, Versions: pv}); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("move after a change: %v, want ErrProjectsChanged", err)
	}
	keys := []string{RepoKey(appRepo.Host, appRepo.RepoID)}
	if err := db.DeleteProjectChecked(ctx, a.ID, bob, keys, "", pv); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("delete after a change: %v, want ErrProjectsChanged", err)
	}
	if c, _ := db.ReadChain(ctx, appRepo); c.Project == nil || c.Project.Level.Ref.ID != a.ID {
		t.Fatalf("a refused change was made: %+v", c.Project)
	}
	// A setting nobody had set before also counts.
	c, _ = db.ReadChain(ctx, appRepo)
	pv = versionsOfChain(c)
	if _, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.Label, "z", 0, ""); err != nil {
		t.Fatal(err)
	}
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: a.ID, To: b.ID, Who: bob, Versions: pv}); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("move after a new setting: %v, want ErrProjectsChanged", err)
	}
	// With the versions read now, both go through.
	c, _ = db.ReadChain(ctx, appRepo)
	if err := db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: a.ID, To: b.ID, Who: bob, Versions: versionsOfChain(c)}); err != nil {
		t.Fatal(err)
	}
	c, _ = db.ReadChain(ctx, appRepo)
	if err := db.DeleteProjectChecked(ctx, b.ID, bob, keys, "", versionsOfChain(c)); err != nil {
		t.Fatal(err)
	}
}

// waitForCounterLock waits until a transaction waits for the settings version
// counter's lock.
func waitForCounterLock(t *testing.T, db *DB, done <-chan error) {
	t.Helper()
	if !waitForCount(t, db, done, 1, sessionLockWaitCount, "SELECT version FROM settings_version FOR UPDATE%") {
		t.Fatalf("it didn't wait for the counter: %v", <-done)
	}
}

// A save that adds a setting at a level with no row yet, not committed when
// the move or delete checks, is waited for, and the move or delete is then
// refused: a row lock can't see an insert.
func TestMoveAndDeleteWaitForNewSettingSave(t *testing.T) {
	t.Parallel()
	for _, level := range []string{"org", "repo"} {
		for _, del := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s delete=%v", level, del), func(t *testing.T) {
				t.Parallel()
				db := testDB(t)
				ctx := context.Background()
				a, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
				b, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
				if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
					t.Fatal(err)
				}
				c, _ := db.ReadChain(ctx, appRepo)
				pv := versionsOfChain(c)
				// The save has written its new row and the counter, not committed.
				tx, err := db.pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer tx.Rollback(ctx)
				// An organization's rows are kept under its own ID.
				key := madeRowKey(t, db, orgRef(appRepo))
				if level == "repo" {
					key = RepoKey(appRepo.Host, appRepo.RepoID)
				}
				if _, err := tx.Exec(ctx, `INSERT INTO level_settings (level_kind, level_key, setting, value, version) VALUES ($1, $2, $3, '"z"', 1)`,
					level, key, string(levels.Label)); err != nil {
					t.Fatal(err)
				}
				if err := bumpVersion(ctx, tx, new(int64)); err != nil {
					t.Fatal(err)
				}
				done := make(chan error, 1)
				go func() {
					if del {
						done <- db.DeleteProjectChecked(ctx, a.ID, bob, []string{RepoKey(appRepo.Host, appRepo.RepoID)}, "", pv)
						return
					}
					done <- db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: a.ID, To: b.ID, Who: bob, Versions: pv})
				}()
				waitForCounterLock(t, db, done)
				if err := tx.Commit(ctx); err != nil {
					t.Fatal(err)
				}
				if err := <-done; !errors.Is(err, ErrProjectsChanged) {
					t.Fatalf("got %v, want ErrProjectsChanged", err)
				}
			})
		}
	}
}

// Saves and a move at once don't deadlock: each ends with a save or move
// made, or the move refused as changed.
func TestMoveWithConcurrentSavesDoesNotDeadlock(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	a, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	b, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.Label, "x", 0, ""); err != nil {
		t.Fatal(err)
	}
	c, _ := db.ReadChain(ctx, appRepo)
	pv := versionsOfChain(c)
	errs := make(chan error, 3)
	go func() { // changes an existing row
		_, err := db.SetSetting(ctx, orgRef(appRepo), alice, levels.Label, "y", c.Org.Version(levels.Label), "")
		errs <- err
	}()
	go func() { // adds a new row
		_, err := db.SetSetting(ctx, repoRef(appRepo), alice, levels.Label, "z", 0, "")
		errs <- err
	}()
	go func() {
		errs <- db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: a.ID, To: b.ID, Who: bob, Versions: pv})
	}()
	for i := 0; i < 3; i++ {
		if err := <-errs; err != nil && !errors.Is(err, ErrProjectsChanged) {
			t.Errorf("got %v", err)
		}
	}
}

// Two moves of a repository in no project at once: the one that waits on
// the other's new row gets ErrProjectsChanged (a 409 with the new preview),
// not a database error.
func TestMoveProjectRepoRaceFromNoProject(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	a, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	b, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Mobile app", alice)
	// The first move has inserted its row but not committed.
	tx, err := db.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `INSERT INTO project_repos (host, repo_id, project_id, repo_name) VALUES ($1, $2, $3, $4)`,
		appRepo.Host, appRepo.RepoID, a.ID, appRepo.Name); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- db.MoveProjectRepo(ctx, RepoMove{Repo: appRepo, From: "", To: b.ID, Who: bob}) }()
	// Wait until the second move waits on the first's row.
	if !waitForCount(t, db, done, 1, sessionLockWaitCount, "INSERT INTO project_repos%") {
		t.Fatalf("the second move didn't wait: %v", <-done)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("second move: %v, want ErrProjectsChanged", err)
	}
}

// Several repositories into one project, and a project made with its
// repositories, are one transaction: all of it or none of it.
func TestMoveProjectReposAndMakeWithRepos(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	a, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Client X", alice)
	if err := db.AddRepo(ctx, a.ID, appRepo, alice); err != nil {
		t.Fatal(err)
	}
	both := []MovedRepo{{Repo: appRepo, From: a.ID}, {Repo: webRepo}}
	// A repository that isn't where the preview found it: nothing is made,
	// nothing moves.
	stale := []MovedRepo{{Repo: appRepo}, {Repo: webRepo}}
	if _, err := db.MakeProjectWith(ctx, "github.com", "100", "fabrikam", "Mobile app", alice, &RepoMoves{Repos: stale, Who: alice}); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("make with a stale repository: %v, want ErrProjectsChanged", err)
	}
	if ps, _ := db.Projects(ctx, "github.com", "100"); len(ps) != 1 {
		t.Fatalf("a refused make left projects: %+v", ps)
	}
	if repos, _ := db.ProjectRepos(ctx, a.ID); len(repos) != 1 {
		t.Fatalf("a refused make moved a repository: %+v", repos)
	}
	// A repository of another organization: refused whole.
	foreign := Repository{Host: "github.com", OwnerID: "999", RepoID: "5", OwnerLogin: "elsewhere", Name: "elsewhere/x"}
	if _, err := db.MakeProjectWith(ctx, "github.com", "100", "fabrikam", "Mobile app", alice, &RepoMoves{Repos: []MovedRepo{{Repo: webRepo}, {Repo: foreign}}, Who: alice}); err == nil ||
		!strings.Contains(err.Error(), "elsewhere/x isn't in project Mobile app's organization") {
		t.Fatalf("make with another organization's repository: %v", err)
	}
	if ps, _ := db.Projects(ctx, "github.com", "100"); len(ps) != 1 {
		t.Fatalf("a refused make left projects: %+v", ps)
	}
	v, _ := db.SettingsVersion(ctx)
	summary := "Making project Mobile app with 2 repositories changes: Nothing gets looser."
	p, err := db.MakeProjectWith(ctx, "github.com", "100", "fabrikam", "Mobile app", bob, &RepoMoves{Repos: both, Who: bob, Summary: summary})
	if err != nil {
		t.Fatal(err)
	}
	if after, _ := db.SettingsVersion(ctx); after != v+1 {
		t.Errorf("settings version %d, want one step on from %d", after, v)
	}
	if repos, _ := db.ProjectRepos(ctx, p.ID); len(repos) != 2 {
		t.Fatalf("Mobile app holds %+v", repos)
	}
	if repos, _ := db.ProjectRepos(ctx, a.ID); len(repos) != 0 {
		t.Errorf("Client X still holds %+v", repos)
	}
	for _, ref := range []levels.Ref{p.Ref(), repoRef(appRepo), repoRef(webRepo)} {
		list, _ := db.AuditFor(ctx, ref, 1)
		if len(list) != 1 || list[0].What != "repository moved" || list[0].Summary != summary {
			t.Errorf("audit of %s: %+v", ref.Name, list)
		}
	}
	if list, _ := db.AuditFor(ctx, a.Ref(), 1); len(list) != 1 || list[0].What != "repository moved" {
		t.Errorf("audit of Client X: %+v", list)
	}
	var queued int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM level_rechecks WHERE level_kind = 'repo' AND level_key = ANY($1)`,
		[]string{RepoKey(appRepo.Host, appRepo.RepoID), RepoKey(webRepo.Host, webRepo.RepoID)}).Scan(&queued); err != nil {
		t.Fatal(err)
	}
	if queued != 2 {
		t.Errorf("%d rechecks queued, want 2", queued)
	}
	// Into an existing project: all or none, and a changed version refuses.
	b, _ := db.MakeProject(ctx, "github.com", "100", "fabrikam", "Other", alice)
	c, _ := db.ReadChain(ctx, appRepo)
	pv := versionsOfChain(c)
	if _, err := savedBeforeTheMove(ctx, db, p.Ref(), alice, levels.Label, "y", 0, ""); err != nil {
		t.Fatal(err)
	}
	m := RepoMoves{Repos: []MovedRepo{{Repo: appRepo, From: p.ID}, {Repo: webRepo, From: p.ID}}, To: b.ID, Who: bob, Versions: pv}
	if err := db.MoveProjectRepos(ctx, m); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("move after a change: %v, want ErrProjectsChanged", err)
	}
	m.Versions = nil
	m.Repos[1].From = "" // webRepo isn't in no project: the second one is stale
	if err := db.MoveProjectRepos(ctx, m); !errors.Is(err, ErrProjectsChanged) {
		t.Fatalf("move with one stale: %v, want ErrProjectsChanged", err)
	}
	if repos, _ := db.ProjectRepos(ctx, b.ID); len(repos) != 0 {
		t.Fatalf("half a move was made: %+v", repos)
	}
	m.Repos[1].From = p.ID
	if err := db.MoveProjectRepos(ctx, m); err != nil {
		t.Fatal(err)
	}
	if repos, _ := db.ProjectRepos(ctx, b.ID); len(repos) != 2 {
		t.Fatalf("Other holds %+v", repos)
	}
	// Several repositories can't "move out", and none is no move.
	if err := db.MoveProjectRepos(ctx, RepoMoves{Repos: []MovedRepo{{Repo: appRepo, From: b.ID}, {Repo: webRepo, From: b.ID}}, Who: bob}); err == nil {
		t.Error("two repositories moved to no project")
	}
	if err := db.MoveProjectRepos(ctx, RepoMoves{Who: bob, To: b.ID}); err == nil {
		t.Error("an empty move was accepted")
	}
}
