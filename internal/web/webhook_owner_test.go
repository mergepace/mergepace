package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// #1906: the app uninstalled from every repository of an organization
// (installation deleted, confirmed with GitHub) schedules deleting its
// data in 30 days; a delivery naming another owner's repository schedules
// nothing; installing again calls it off.
func TestWebhookUninstallSchedulesOrgDelete(t *testing.T) {
	t.Parallel()

	var reached atomic.Bool // whether GitHub says the app reaches acme/app
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// acme/kept: installed again, before its uninstall's late delivery.
		if !reached.Load() && !strings.Contains(r.URL.Path, "/acme/kept") {
			http.NotFound(w, r)
			return
		}
		io.WriteString(w, `{"id":5,"full_name":"acme/app"}`)
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	od := &fakeOrgDeletes{rows: map[string]store.OrgDelete{}}
	app.Launch.Store = orgDeleteLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, od}
	srv := serveApp(t, app)
	defer app.orgDeleter().wg.Wait()

	mixed := `{"action":"deleted","installation":{"id":5,"account":{"login":"acme","id":9}},"repositories":[{"full_name":"acme/app"},{"full_name":"other/x"}]}`
	if code, text := deliverBody(t, srv.URL, "installation", mixed); code != http.StatusNoContent {
		t.Fatalf("mixed: %d %q", code, text)
	}
	od.mu.Lock()
	if len(od.uninstalled) != 0 {
		t.Errorf("scheduled for a delivery naming another owner's repository: %v", od.uninstalled)
	}
	od.mu.Unlock()

	// A late uninstall naming a repository GitHub says the App reaches
	// again: nothing is scheduled, though the rest are confirmed gone.
	late := `{"action":"deleted","installation":{"id":4,"account":{"login":"acme","id":9}},"repositories":[{"full_name":"acme/old"},{"full_name":"acme/kept"}]}`
	deliverBody(t, srv.URL, "installation", late)
	od.mu.Lock()
	if len(od.uninstalled) != 0 {
		t.Errorf("scheduled though GitHub still reaches acme/kept: %v", od.uninstalled)
	}
	od.mu.Unlock()

	gone := `{"action":"deleted","installation":{"id":6,"account":{"login":"acme","id":9}},"repositories":[{"full_name":"acme/app"},{"full_name":"acme/web"}]}`
	if code, text := deliverBody(t, srv.URL, "installation", gone); code != http.StatusNoContent {
		t.Fatalf("uninstalled: %d %q", code, text)
	}
	od.mu.Lock()
	if len(od.uninstalled) != 1 || !strings.HasPrefix(od.uninstalled[0], "acme ") || !strings.HasSuffix(od.uninstalled[0], " 9") {
		t.Errorf("uninstalled = %v, want acme's, by its ID", od.uninstalled)
	}
	if d := od.rows["acme"]; d.Due.Sub(d.Asked) != store.OrgDeleteWait {
		t.Errorf("due %v after the uninstall, want 30 days", d.Due.Sub(d.Asked))
	}
	od.mu.Unlock()

	// Installed again, as GitHub confirms: kept.
	reached.Store(true)
	back := `{"action":"created","installation":{"id":7,"account":{"login":"acme","id":9}},"repositories":[{"full_name":"acme/app"}]}`
	deliverBody(t, srv.URL, "installation", back)
	od.mu.Lock()
	defer od.mu.Unlock()
	if _, waiting := od.rows["acme"]; waiting || len(od.installed) != 1 {
		t.Errorf("installed again: still waiting %v, installed %v", waiting, od.installed)
	}
}

// ownerStoreDB is the launcher store with the repositories taken on, and
// their owners' account IDs, in a real database (store.DB), as a server
// with one has (OrgRepoStore, RepoOwnerStore, DroppedRepoStore).
type ownerStoreDB struct {
	*fakeLaunchers
	db *store.DB
}

func (o ownerStoreDB) TakeOnRepo(ctx context.Context, repo string, now time.Time, delivered bool) (bool, error) {
	return o.db.TakeOnRepo(ctx, repo, now, delivered)
}

func (o ownerStoreDB) CheckRepoAt(ctx context.Context, repo string, now time.Time) (bool, error) {
	return o.db.CheckRepoAt(ctx, repo, now)
}

func (o ownerStoreDB) FreeRepo(ctx context.Context, repo string, now time.Time) error {
	return o.db.FreeRepo(ctx, repo, now)
}

func (o ownerStoreDB) DropRepos(ctx context.Context, repos []string) error {
	return o.db.DropRepos(ctx, repos)
}

func (o ownerStoreDB) MoveRepo(ctx context.Context, from, to string) error {
	return o.db.MoveRepo(ctx, from, to)
}

func (o ownerStoreDB) MoveRepoOwned(ctx context.Context, from, to string, ownerID int64) error {
	return o.db.MoveRepoOwned(ctx, from, to, ownerID)
}

func (o ownerStoreDB) TakenRepos(ctx context.Context, limit int) ([]string, error) {
	return o.db.TakenRepos(ctx, limit)
}

func (o ownerStoreDB) TakeOnRepoOwned(ctx context.Context, repo string, ownerID int64, now time.Time, delivered bool) (bool, error) {
	return o.db.TakeOnRepoOwned(ctx, repo, ownerID, now, delivered)
}

func (o ownerStoreDB) NoteRepoOwners(ctx context.Context, repos []string, ownerID int64) error {
	return o.db.NoteRepoOwners(ctx, repos, ownerID)
}

func (o ownerStoreDB) FillRepoOwner(ctx context.Context, repo, host, repoID string, ownerID int64) (int64, error) {
	return o.db.FillRepoOwner(ctx, repo, host, repoID, ownerID)
}

func (o ownerStoreDB) OwnerIDOf(ctx context.Context, org string) (store.RepoOwners, error) {
	return o.db.OwnerIDOf(ctx, org)
}

func (o ownerStoreDB) ReposDropped(ctx context.Context, repos []string) (map[string]bool, error) {
	return o.db.ReposDropped(ctx, repos)
}

func (o ownerStoreDB) UndropRepos(ctx context.Context, repos []string) error {
	return o.db.UndropRepos(ctx, repos)
}

// #325: a repository taken on from a page has no owner recorded, so the
// Stop page refuses its real owner. The next signed delivery records the
// owner, even right after the page was open; an unsigned one never does,
// and another account named later changes nothing and is logged.
func TestDeliveryRecordsMissingOwner(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	var log syncBuffer
	app, err := New(reachHost(t, func(string) bool { return true }), config.Default(), slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.pickerHost = &pickerFake{head: "h1"}
	app.Settings = &settings.Store{Base: config.Default()}
	app.WebhookSecret = "s3cret"
	app.Launch.Store = ownerStoreDB{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, db}
	srv := serveApp(t, app)
	owner := func() (int64, bool) {
		t.Helper()
		o, err := db.OwnerIDOf(context.Background(), "octo")
		if err != nil {
			t.Fatal(err)
		}
		return o.Owner()
	}
	if code, msg := app.takeOnRepo(context.Background(), "octo/app"); code != 0 {
		t.Fatalf("page take-on: %d %s", code, msg)
	}
	named := func(id string) string {
		return `{"action":"opened","repository":{"id":99,"full_name":"octo/app","owner":{"login":"octo","id":` + id + `}},"issue":{"number":` + id + `}}`
	}
	if code := deliver(t, srv.URL, "issues", named("7"), "sha256=bad"); code < 400 {
		t.Fatalf("a bad signature: %d", code)
	}
	if id, ok := owner(); ok {
		t.Fatalf("an unsigned delivery recorded %d", id)
	}
	for _, id := range []string{"7", "8"} {
		if code := deliver(t, srv.URL, "issues", named(id), sign("s3cret", named(id))); code >= 300 {
			t.Fatalf("delivery naming %s: %d", id, code)
		}
		if got, ok := owner(); !ok || got != 7 {
			t.Fatalf("after a delivery naming %s: owner %d %v, want 7", id, got, ok)
		}
	}
	if said := log.String(); !strings.Contains(said, "names another owner") || !strings.Contains(said, "named=8 recorded=7") {
		t.Errorf("the other account isn't in the log: %s", said)
	}
}

// #1506: the app was only installed, so its account has no name saved and
// its workspace knows none of its repositories. The next signed delivery
// says the name. One in no workspace is asked about again after a while.
func TestDeliveryNamesOwner(t *testing.T) {
	t.Parallel()
	db, ctx := sharedDB(t), context.Background()
	app, err := New(reachHost(t, func(string) bool { return true }), config.Default(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.pickerHost = &pickerFake{head: "h1"}
	app.Settings = &settings.Store{Base: config.Default()}
	app.WebhookSecret = "s3cret"
	app.Launch.Store = ownerStoreDB{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, db}
	app.LevelsDB = func() LevelsStore { return db }
	srv := serveApp(t, app)
	n := 0
	deliverNamed := func() {
		t.Helper()
		n++
		body := `{"action":"opened","repository":{"id":99,"full_name":"Octo/app","owner":{"login":"Octo","id":7,"type":"Organization"}},"issue":{"number":` + strconv.Itoa(n) + `}}`
		if code := deliver(t, srv.URL, "issues", body, sign("s3cret", body)); code >= 300 {
			t.Fatalf("delivery: %d", code)
		}
	}
	who := workspaces.Person{ID: "1", Login: "octo"}
	w, err := db.MakeWorkspace(ctx, "Octo team", "octo-team", who)
	if err != nil {
		t.Fatal(err)
	}
	repos := func(want ...string) {
		t.Helper()
		if got, err := db.WorkspaceRepoNames(ctx, w.ID); err != nil || !slices.Equal(got, want) {
			t.Fatalf("repositories %v, %v, want %v", got, err, want)
		}
	}
	deliverNamed()
	if err := db.LinkWorkspaceSource(ctx, w.ID, workspaces.Account{Host: app.GitHub.Host(), OwnerID: "7"}, who); err != nil {
		t.Fatal(err)
	}
	deliverNamed() // asked a moment ago
	repos()
	now = now.Add(nameOwnerAgain)
	deliverNamed()
	repos("octo/app")
}

// #2222: end to end, with a real database: the app installed on an
// account records its ID on the repositories added (noteRepoOwners), and
// a page taking one on later keeps it, so its owner can delete its data.
// Renamed with its owner (the same account under a new login), the
// repository keeps the ID; transferred to another account, it doesn't.
func TestInstallThenPageTakeOnKeepsOwner(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	app, err := New(reachHost(t, func(string) bool { return true }), config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.pickerHost = &pickerFake{head: "h1"}
	app.Settings = &settings.Store{Base: config.Default()}
	app.WebhookSecret = "s3cret"
	app.Launch.Store = ownerStoreDB{&fakeLaunchers{saved: map[string]launcher.Launcher{}}, db}
	srv := serveApp(t, app)
	send := func(event, body string) {
		t.Helper()
		if code := deliver(t, srv.URL, event, body, sign("s3cret", body)); code >= 300 {
			t.Fatalf("%s: %d", event, code)
		}
	}
	owners := func(org string) store.RepoOwners {
		t.Helper()
		o, err := db.OwnerIDOf(context.Background(), org)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	send("installation", `{"action":"created","installation":{"id":5,"account":{"login":"Octo","id":7}},"repositories":[{"full_name":"octo/app"},{"full_name":"octo/two"}]}`)
	if code, msg := app.takeOnRepo(context.Background(), "octo/app"); code != 0 {
		t.Fatalf("page take-on: %d %s", code, msg)
	}
	if id, ok := owners("octo").Owner(); !ok || id != 7 {
		t.Fatalf("after the page took it on: %+v", owners("octo"))
	}
	// The owner renamed: the delivery names the same account.
	send("repository", `{"action":"transferred","installation":{"id":5},"repository":{"id":99,"full_name":"octo2/app","owner":{"login":"octo2","id":7}},"changes":{"owner":{"from":{"user":{"login":"octo"}}}}}`)
	if code, msg := app.takeOnRepo(context.Background(), "octo2/app"); code != 0 {
		t.Fatalf("take-on after the rename: %d %s", code, msg)
	}
	if id, ok := owners("octo2").Owner(); !ok || id != 7 {
		t.Fatalf("after the owner's rename: %+v", owners("octo2"))
	}
	// Transferred to another account: no ID goes with it.
	if code, msg := app.takeOnRepo(context.Background(), "octo/two"); code != 0 {
		t.Fatalf("page take-on: %d %s", code, msg)
	}
	send("repository", `{"action":"transferred","installation":{"id":5},"repository":{"id":98,"full_name":"other/two","owner":{"login":"other","id":8}},"changes":{"owner":{"from":{"user":{"login":"octo"}}}}}`)
	if o := owners("other"); len(o.IDs) != 0 {
		t.Fatalf("a transfer carried the old owner's ID: %+v", o)
	}
}

// #2276: each server keeps its own deliveries seen (a Server field, not a
// package map keyed by server), so one server's claim isn't another's.
func TestHooksSeenPerServer(t *testing.T) {
	t.Parallel()

	a, b := &Server{}, &Server{}
	now := time.Now()
	if !a.hooksSeen().claim("k", now) {
		t.Fatal("first claim refused")
	}
	if a.hooksSeen().claim("k", now) {
		t.Fatal("the same server claimed a delivery twice")
	}
	if !b.hooksSeen().claim("k", now) {
		t.Fatal("another server's claim held this one's")
	}
	if a.doneMarks() == b.doneMarks() || a.doneMarks() != a.doneMarks() {
		t.Fatal("done marks shared between servers, or not kept on one")
	}
}
