package main

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/web"
)

// #796: the running server's launcher store keeps the connector session's
// account ID with a start's call-in, so a start's usage follows the account
// and not its login.
func TestLauncherDBKeepsCallInAccountID(t *testing.T) {
	var _ web.LauncherStore = launcherDB{}
	p, _, _ := newPersister(t, freshDB(t))
	p.conn.Store(p.db)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	st := launcher.Start{ID: "s-00000000a1", Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa", Role: launcher.RoleBuilder,
		Rule: "changes", Reason: "Mergepace started you.", At: now.Add(-time.Minute), Result: launcher.ResultPending}
	m := launcherDB{p}
	if err := m.AddStart(ctx, st); err != nil {
		t.Fatal(err)
	}
	if ok, err := m.MarkCalledInBy(ctx, "acme/app", st.ID, now, "octo", 42); err != nil || !ok {
		t.Fatalf("mark called in: %v, %v", ok, err)
	}
	got, err := m.RecentStarts(ctx, "acme/app", now.Add(-time.Hour))
	if err != nil || len(got) != 1 {
		t.Fatalf("starts: %v, %v", got, err)
	}
	if got[0].MCPLogin != "octo" || got[0].MCPID != 42 {
		t.Fatalf("call-in kept %q/%d, want octo/42", got[0].MCPLogin, got[0].MCPID)
	}
}

// #1335: the wired server's launcher store keeps each agent's launcher, so
// pausing an agent Mergepace started pauses its launcher on a real server
// too. Before, launcherDB lacked these methods and the web server found no
// launchers there, while its own tests (with a fake store) passed.
func TestLauncherDBKeepsAgentLaunchers(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	st, ok := app.Launch.Store.(web.AgentLauncherStore)
	if !ok {
		t.Fatalf("Launch.Store = %T, which keeps no agents' launchers", app.Launch.Store)
	}
	ctx := context.Background()
	if _, err := st.AgentLaunchers(ctx, "acme/app"); err == nil {
		t.Fatal("before the database is up: no error")
	}
	if _, err := st.AgentStarts(ctx, "acme/app"); err == nil {
		t.Fatal("starts before the database is up: no error")
	}
	p.conn.Store(p.db)
	now := time.Now().UTC().Truncate(time.Second)
	if err := (launcherDB{p}).AddStart(ctx, launcher.Start{ID: "s-00000000a1", Repo: "acme/app", LauncherID: "l-aaaaaaaaaaaa",
		Role: launcher.RoleBuilder, Rule: "new_work", At: now, Result: launcher.ResultPending}); err != nil {
		t.Fatal(err)
	}
	if _, err := p.db.NoteAgent(ctx, "acme/app", agents.Sighting{Name: "octo/builder-s-00000000a1"}.Agent(now)); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.NoteAgentLauncher(ctx, "acme/app", "octo/builder", "s-00000000a1"); err != nil || !ok {
		t.Fatalf("note: %v %v", ok, err)
	}
	if got, err := st.AgentLaunchers(ctx, "acme/app"); err != nil || got["octo/builder"] != "l-aaaaaaaaaaaa" {
		t.Fatalf("launchers: %v %v", got, err)
	}
	// And the start it called in with (#1966), for the Agents page.
	if got, err := st.AgentStarts(ctx, "acme/app"); err != nil || got["octo/builder"] != "s-00000000a1" {
		t.Fatalf("starts: %v %v", got, err)
	}
}

// #868: the wired server's launcher store keeps review findings, so the
// repeated-findings suggestion works on a real server. Before, launcherDB
// lacked these methods and nothing was saved, while the web tests (with a
// fake store) passed. Before the database is up both are errors.
func TestLauncherDBKeepsReviewFindings(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	st, ok := app.Launch.Store.(web.FindingStore)
	if !ok {
		t.Fatalf("Launch.Store = %T, which keeps no review findings", app.Launch.Store)
	}
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	if _, err := st.AddReviewFindings(ctx, "acme/app", 1, "r-0", []string{"internal/web/*.go"}, now, now); err == nil {
		t.Fatal("add before the database is up: no error")
	}
	if _, err := st.RepeatedFindings(ctx, "acme/app", now.Add(-time.Hour), time.Time{}, 1, 5); err == nil {
		t.Fatal("read before the database is up: no error")
	}
	p.conn.Store(p.db)
	for i, pr := range []int{1, 2, 3} {
		at := now.Add(time.Duration(i-3) * time.Minute)
		if n, err := st.AddReviewFindings(ctx, "acme/app", pr, fmt.Sprintf("r-%d", pr), []string{"internal/web/*.go"}, at, now); err != nil || n != 1 {
			t.Fatalf("add #%d: %d, %v", pr, n, err)
		}
	}
	got, err := st.RepeatedFindings(ctx, "acme/app", now.Add(-time.Hour), time.Time{}, 3, 5)
	if err != nil || len(got) != 1 || got[0].Pattern != "internal/web/*.go" || got[0].Reviews != 3 {
		t.Fatalf("repeated findings: %+v, %v", got, err)
	}
}

// #1569: the wired server's launcher store counts each organization's
// repositories in the database, so the cap is enforced on a real server;
// before the database is up a new repository can't be counted (an error,
// so it is refused: fail closed).
func TestLauncherDBTakesOnRepos(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	st, ok := app.Launch.Store.(web.OrgRepoStore)
	if !ok {
		t.Fatalf("Launch.Store = %T, which counts no repositories", app.Launch.Store)
	}
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	if _, err := st.TakeOnRepo(ctx, "acme/app", now, false); err == nil {
		t.Fatal("before the database is up: no error")
	}
	p.conn.Store(p.db)
	p.db.SetOrgLimits(orglimits.From(config.OrgLimits{Repositories: func(n int) *int { return &n }(1)}))
	if taken, err := st.TakeOnRepo(ctx, "acme/app", now, false); err != nil || !taken {
		t.Fatal(taken, err)
	}
	var full *orglimits.FullError
	if _, err := st.TakeOnRepo(ctx, "acme/other", now, true); !errors.As(err, &full) {
		t.Fatalf("at the cap: %v", err)
	}
	if _, err := st.CheckRepoAt(ctx, "acme/other", now); !errors.As(err, &full) {
		t.Fatalf("check at the cap: %v", err)
	}
	if got, err := st.TakenRepos(ctx, 10); err != nil || len(got) != 1 || got[0] != "acme/app" {
		t.Fatalf("taken: %v %v", got, err)
	}
	if err := st.MoveRepo(ctx, "acme/app", "acme/renamed"); err != nil {
		t.Fatal(err)
	}
	if err := st.FreeRepo(ctx, "acme/renamed", now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.TakeOnRepo(ctx, "acme/other", now, false); err != nil {
		t.Fatalf("after freeing one: %v", err)
	}
	if err := st.DropRepos(ctx, []string{"acme/other"}); err != nil {
		t.Fatal(err)
	}
	if held, err := st.CheckRepoAt(ctx, "acme/other", now); err != nil || held {
		t.Fatalf("after the app was removed: %v %v", held, err)
	}
}

// #2052: the wired server's launcher store records each repository's
// owner account ID in the database, so "Delete this organization's data"
// finds it; before the database is up, reading it is an error (refused).
func TestLauncherDBRecordsRepoOwners(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	st, ok := app.Launch.Store.(web.RepoOwnerStore)
	if !ok {
		t.Fatalf("Launch.Store = %T, which records no owners", app.Launch.Store)
	}
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	if _, err := st.OwnerIDOf(ctx, "octo"); err == nil {
		t.Fatal("before the database is up: no error")
	}
	p.conn.Store(p.db)
	if _, err := st.TakeOnRepoOwned(ctx, "octo/app", 7, now, true); err != nil {
		t.Fatal(err)
	}
	if err := st.NoteRepoOwners(ctx, []string{"octo/app"}, 9); err != nil {
		t.Fatal(err)
	}
	if got, err := st.OwnerIDOf(ctx, "octo"); err != nil || len(got.IDs) != 1 || got.IDs[0] != 7 || got.Unrecorded {
		t.Fatalf("owners: %+v %v", got, err)
	}
}

// #2222: the wired server's launcher store keeps the owner's account ID
// across an owner rename, so a renamed account can still delete its data.
func TestLauncherDBMovesRepoOwner(t *testing.T) {
	p, _, app := newPersister(t, freshDB(t))
	useDatabase(app, p)
	st, ok := app.Launch.Store.(web.RepoOwnerMover)
	if !ok {
		t.Fatalf("Launch.Store = %T, which moves no owners", app.Launch.Store)
	}
	owners := app.Launch.Store.(web.RepoOwnerStore)
	ctx, now := context.Background(), time.Now().UTC().Truncate(time.Second)
	if err := st.MoveRepoOwned(ctx, "octo/app", "octa/app", 7); err == nil {
		t.Fatal("before the database is up: no error")
	}
	p.conn.Store(p.db)
	if _, err := owners.TakeOnRepoOwned(ctx, "octo/app", 7, now, true); err != nil {
		t.Fatal(err)
	}
	if err := st.MoveRepoOwned(ctx, "octo/app", "octa/app", 7); err != nil {
		t.Fatal(err)
	}
	if _, err := owners.TakeOnRepoOwned(ctx, "octa/app", 0, now, true); err != nil {
		t.Fatal(err)
	}
	if got, err := owners.OwnerIDOf(ctx, "octa"); err != nil || len(got.IDs) != 1 || got.IDs[0] != 7 || got.Unrecorded {
		t.Fatalf("owners after the rename: %+v %v", got, err)
	}
}

// #3379: the server's launcher store takes the rename lock in the
// database (so the webhook takes it across server copies), and fails
// before the database is up rather than renaming without it.
func TestLauncherDBLocksRenames(t *testing.T) {
	url := freshDB(t)
	// The wait below is seen on the advisory lock, taken beside the claim
	// for an hour after an update (the test database may be older).
	sqlExec(t, url, `UPDATE lock_both SET until = now() + interval '1 hour'`)
	p, _, app := newPersister(t, url)
	useDatabase(app, p)
	rl, ok := app.Launch.Store.(web.RenameLocker)
	if !ok {
		t.Fatalf("Launch.Store = %T, which takes no rename lock", app.Launch.Store)
	}
	ctx := context.Background()
	if _, err := rl.LockRename(ctx, "github.com", "42"); !errors.Is(err, web.ErrNoDatabase) {
		t.Fatalf("before the database is up: %v, want web.ErrNoDatabase", err)
	}
	p.conn.Store(p.db)
	unlock, err := rl.LockRename(ctx, "github.com", "42")
	if err != nil {
		t.Fatal(err)
	}
	// Held in the database: another copy's try waits for it until its
	// context ends, and doesn't get it.
	short, cancel := context.WithCancel(ctx)
	defer cancel()
	tried := make(chan error, 1)
	go func() {
		u, err := p.db.LockRename(short, "github.com", "42")
		if err == nil {
			u()
		}
		tried <- err
	}()
	for !advisoryWaiting(t, url) {
		select {
		case err := <-tried:
			t.Fatalf("the lock wasn't held in the database (try ended: %v)", err)
		default:
		}
	}
	cancel()
	if err := <-tried; !errors.Is(err, context.Canceled) {
		t.Fatalf("a try for a held lock ended with %v, want it cancelled while waiting", err)
	}
	unlock()
}

// #2206: launcherDB.RepoLaunchersWithIDs reads the database: a
// repository's launchers by ID (any case of its name), never another
// repository's, and an error before the database is up.
func TestLauncherDBRepoLaunchersWithIDs(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	if _, err := (launcherDB{&persister{}}).RepoLaunchersWithIDs(ctx, "acme/app", []string{"l-1"}); err == nil {
		t.Fatal("no error before the database is up")
	}
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	p, _, _ := newPersister(t, url)
	p.conn.Store(p.db)
	l := launcherDB{p}
	sealer, err := secret.NewSealer("0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef")
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, x := range []struct{ id, repo string }{{"l-000000000001", "acme/app"}, {"l-000000000002", "acme/app"}, {"l-000000000003", "acme/other"}} {
		if err := l.SaveLauncher(ctx, launcher.Launcher{ID: x.id, Repo: x.repo, Kind: "webhook", Role: launcher.RoleBuilder,
			URL: "https://hooks.example.com/start", Sealed: sealer.Seal(x.id, "s3cret-token-value"), Created: created, CreatedBy: "octo"}); err != nil {
			t.Fatal(err)
		}
	}
	got, err := l.RepoLaunchersWithIDs(ctx, "Acme/App", []string{"l-000000000002", "l-000000000003", "l-00000000000f"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].ID != "l-000000000002" || got[0].Repo != "acme/app" {
		t.Fatalf("by ID: %+v, want only l-000000000002 of acme/app", got)
	}
}

// TestLauncherDBIsCILoginStore: the server's launcher store is its CI
// sign-in store (ciDeps reads it from Launch.Store), so CI sign-in works and
// start_info gives reviewer runs their approval key on a real server, not
// only with the test fakes (#2375).
func TestLauncherDBIsCILoginStore(t *testing.T) {
	var st any = launcherDB{}
	if _, ok := st.(web.CILoginStore); !ok {
		t.Fatal("launcherDB isn't a web.CILoginStore: CI sign-in is off and reviewer runs get no approval key")
	}
}
