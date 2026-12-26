package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
)

// #1685 item 1: "Stop using Mergepace" shows a failed step, with what to
// do next, when the repository's place can't be given back.
func TestStopUsingShowsAPlaceThatCouldNotBeFreed(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, fl, _ := stopSite(t)
	db := newOrgReposDB(2, "acme/one")
	db.fakeLaunchers = fl
	app.Launch.Store = db
	if code, body := get(t, c, srv+"/settings?repo=acme/app&open=leave"); code != http.StatusOK {
		t.Fatalf("%d\n%s", code, body)
	}
	db.setErr(fmt.Errorf("database down"))
	code, body := postStop(t, c, srv)
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "give this repository&#39;s place back") && !strings.Contains(body, "give this repository's place back") {
		t.Fatalf("%d\n%s", code, body)
	}
	if !strings.Contains(body, "again in a minute") {
		t.Fatalf("no next step:\n%s", body)
	}
}

// #1685 item 2: viewing a page doesn't take a freed place back; an action
// does.
func TestOrgReposPageViewKeepsAFreedPlaceFree(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	var installed atomic.Bool
	installed.Store(true)
	app.App = removedAppHost(t, &installed)
	db := newOrgReposDB(3, "acme/zero")
	app.Launch.Store = db
	if err := app.freeRepo(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if code, body := get(t, http.DefaultClient, srv.URL+"/r/acme/app/today"); code != http.StatusOK {
		t.Fatalf("page view: %d\n%s", code, body)
	}
	if db.has("acme/app") {
		t.Fatal("a page view took a freed place back")
	}
	if code, msg := app.takeOnRepo(context.Background(), "acme/app"); code != 0 {
		t.Fatalf("an action: %d %s", code, msg)
	}
	if !db.has("acme/app") {
		t.Fatal("an action didn't take the place back")
	}
}

// #1685 item 3: a full memory of places held evicts the oldest tenth at
// once, and keeps the newest.
func TestNoteTakenEvictsInBatches(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	at := time.Now()
	for i := range takenKept {
		app.noteTaken(fmt.Sprintf("acme/r%d", i), at.Add(time.Duration(i)*time.Second))
	}
	app.noteTaken("acme/new", at.Add(time.Hour))
	tk := &app.removedRepos().taken
	tk.mu.Lock()
	n := len(tk.at)
	_, hasOld := tk.at["acme/r0"]
	_, hasNew := tk.at["acme/new"]
	_, hasKept := tk.at[fmt.Sprintf("acme/r%d", takenKept-1)]
	tk.mu.Unlock()
	if hasOld || !hasNew || !hasKept || n > takenKept-takenKept/10+1 {
		t.Fatalf("after eviction: %d remembered, old %v, new %v, newest kept %v", n, hasOld, hasNew, hasKept)
	}
}

// #1685 item 4: uninstalling the app frees every place of the
// installation, not only the first newReposMax.
func TestOrgReposUninstallFreesAll(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	app.WebhookSecret = "s3cret"
	n := newReposMax + 500
	names := make([]string, n)
	var list []string
	for i := range names {
		names[i] = fmt.Sprintf("acme/r%d", i)
		list = append(list, fmt.Sprintf(`{"full_name":%q}`, names[i]))
	}
	db := newOrgReposDB(n+10, names...)
	app.Launch.Store = db
	body := `{"action":"deleted","installation":{"id":5},"repositories":[` + strings.Join(list, ",") + `]}`
	if code := deliver(t, srv.URL, "installation", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("uninstall: %d", code)
	}
	for _, r := range []string{names[0], names[newReposMax], names[n-1]} {
		if db.has(r) {
			t.Errorf("%s still holds a place", r)
		}
	}
}

// #1685 item 5: a rename that can't be applied here (the app isn't
// installed on it) still moves the old name's place.
func TestOrgReposRenameNotInstalledMovesPlace(t *testing.T) {
	t.Parallel()
	app, base, store, h, _, _ := renameServer(t)
	db := newOrgReposDB(3, "acme/app")
	app.Launch.Store = renamingOrgRepos{renamingLaunchers: store, org: db}
	h.set("acme/new", "42")
	body := `{"action":"renamed","repository":{"id":42,"full_name":"acme/new","default_branch":"main"},"changes":{"repository":{"name":{"from":"app"}}}}`
	if code := deliver(t, base, "repository", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("renamed: %d", code)
	}
	if db.has("acme/app") || !db.has("acme/new") {
		t.Fatalf("the place didn't move: %v", db.taken)
	}
}

// #1685 item 6: a repository its organization's cap refuses gets no
// settings saved, and no start offered. #1721: that isn't a failed run:
// it has no facts, so nothing starts for it, whatever launchers and
// budget it has.
func TestOrgReposRefusedRepoIsSkippedBeforeStarting(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	db := newOrgReposDB(1, "acme/one")
	app.Launch.Store = db
	f, err := app.repoFacts(context.Background(), "acme/two", false)
	if err != nil || !reflect.DeepEqual(f, dispatch.RepoFacts{Repo: "acme/two"}) {
		t.Fatalf("repoFacts for a refused repository: %+v, %v", f, err)
	}
	if d := dispatch.Decide(dispatch.Facts{Now: time.Now(), RepoFacts: f, StartFacts: watchStartFacts(f)}); len(d.Starts) != 0 {
		t.Fatalf("starts for a refused repository: %+v", d.Starts)
	}
	if code, _ := app.checkOrgRepo(context.Background(), "acme/two"); code != http.StatusForbidden {
		t.Fatalf("checkOrgRepo: %d", code)
	}
}

// lockedBuffer is a bytes.Buffer safe for a logger and a test at once.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// #1721 item 3: a refused repository is logged once, not on every run,
// and again only after it was taken on in between; it is no failure.
func TestOrgReposRefusedRepoLoggedOnce(t *testing.T) {
	t.Parallel()
	var logs lockedBuffer
	app, err := New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	leases, _ := lease.Open("")
	app.Router = &route.Router{Src: app.GitHub, Leases: leases, Config: config.Default(), Now: time.Now}
	db := newOrgReposDB(1, "acme/one")
	app.Launch.Store = db
	const line = "its organization is at its cap of repositories"
	for range 3 {
		if f, err := app.repoFacts(context.Background(), "acme/two", false); err != nil || f.Repo != "acme/two" {
			t.Fatalf("refused repository: %+v, %v", f, err)
		}
	}
	if n := strings.Count(logs.String(), line); n != 1 {
		t.Fatalf("logged %d times over three runs, want once:\n%s", n, logs.String())
	}
	// Taken on (a place freed), then refused again: logged again.
	if app.noteOrgRefused("acme/two", "x", true) {
		t.Fatal("not remembered as refused")
	}
	app.noteOrgRefused("acme/two", "", false)
	if _, err := app.repoFacts(context.Background(), "acme/two", false); err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(logs.String(), line); n != 2 {
		t.Fatalf("logged %d times, want twice after it was taken on in between", n)
	}
}

// #1721: when the repositories can't be counted (and the repository isn't
// known to hold a place), nothing is decided: the run fails (fail closed).
func TestOrgReposUncountedRepoFailsTheRun(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	db := newOrgReposDB(5)
	db.setErr(fmt.Errorf("database down"))
	app.Launch.Store = db
	if _, err := app.repoFacts(context.Background(), "acme/two", false); err == nil || !strings.Contains(err.Error(), "Try again in a minute") {
		t.Fatalf("repoFacts while the repositories can't be counted: %v", err)
	}
}

// orgCapLaunchers is the work hub's launcher store with an organization's
// cap of repositories (org).
type orgCapLaunchers struct {
	*stateLaunchers
	org *orgReposDB
}

func (o orgCapLaunchers) TakeOnRepo(ctx context.Context, repo string, now time.Time, delivered bool) (bool, error) {
	return o.org.TakeOnRepo(ctx, repo, now, delivered)
}
func (o orgCapLaunchers) CheckRepoAt(ctx context.Context, repo string, now time.Time) (bool, error) {
	return o.org.CheckRepoAt(ctx, repo, now)
}
func (o orgCapLaunchers) FreeRepo(ctx context.Context, repo string, now time.Time) error {
	return o.org.FreeRepo(ctx, repo, now)
}
func (o orgCapLaunchers) DropRepos(ctx context.Context, repos []string) error {
	return o.org.DropRepos(ctx, repos)
}
func (o orgCapLaunchers) MoveRepo(ctx context.Context, from, to string) error {
	return o.org.MoveRepo(ctx, from, to)
}
func (o orgCapLaunchers) MoveRepoOwned(ctx context.Context, from, to string, ownerID int64) error {
	return o.org.MoveRepoOwned(ctx, from, to, ownerID)
}
func (o orgCapLaunchers) TakenRepos(ctx context.Context, limit int) ([]string, error) {
	return o.org.TakenRepos(ctx, limit)
}

// #1721 item 2: offerStart gives a start to no waiting worker when its
// repository's organization is at its cap of repositories; with room, the
// same start is kept for the worker.
func TestOrgReposOfferStartSkipsRefusedRepo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		cap     int
		offered bool
	}{
		{"refused", 1, false},
		{"room", 2, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			org := newOrgReposDB(tc.cap, "acme/one")
			app, _, db := workHubServerWith(t, func(db *stateLaunchers) LauncherStore { return orgCapLaunchers{db, org} })
			if app.orgRepos() == nil {
				t.Fatal("the launcher store has no cap of repositories")
			}
			_, c := worker(t, app, "builder")
			req := record(t, db, "s-0000fb01", "builder", time.Now())
			if ok, _ := db.OfferStart(context.Background(), req.Repo, req.StartID, "standard", time.Now()); !ok {
				t.Fatal("not offered")
			}
			w := &waiter{key: c, tiers: map[string]bool{"standard": true}, repos: map[string]bool{"acme/app": true}, slots: 1, got: make(chan *offer, 1)}
			app.hub.mu.Lock()
			app.hub.init()
			app.hub.add(w)
			w.ended, w.lingerUntil = true, time.Now().Add(time.Minute)
			app.hub.mu.Unlock()
			if got := app.offerStart(context.Background(), db, db.start(req.StartID)); got != tc.offered {
				t.Fatalf("offerStart: %v, want %v", got, tc.offered)
			}
		})
	}
}

// #1721 item 2: startNewRepos saves no settings for a repository its
// organization's cap refuses, and starts the others on Small.
func TestOrgReposStartNewReposSkipsRefusedRepo(t *testing.T) {
	t.Parallel()
	app := tokenOnlyApp(t)
	app.Launch.Store = newOrgReposDB(1, "acme/one")
	app.startNewRepos([]repoRef{{FullName: "acme/two"}, {FullName: "other/x"}})
	waitUntil(t, "a repository with room to be started on Small", func() bool {
		_, saved := app.Settings.Get("other/x")
		return saved
	})
	if _, saved := app.Settings.Get("acme/two"); saved {
		t.Fatal("settings were saved for a repository its organization's cap refuses")
	}
}

// #1751: a repository its organization's cap refuses says why nothing
// starts (the Overview's hold line), until it is taken on again.
func TestStartsHoldNamesTheOrganizationsCap(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	if why, code := app.StartsHold("acme/two"); code != "" || why != "" {
		t.Fatalf("hold before any refusal: %q %q", why, code)
	}
	const words = "acme already has 1 repositories on this server, the most it allows. Turn Mergepace off on one you no longer use."
	app.noteOrgRefused("Acme/Two", words, true)
	why, code := app.StartsHold("acme/two")
	if code != dispatch.HoldPaused || !strings.Contains(why, words) || !strings.Contains(why, "acme/two") {
		t.Fatalf("hold = %q %q, want the refusal's words with HoldPaused", why, code)
	}
	app.noteOrgRefused("acme/two", "", false)
	if why, code := app.StartsHold("acme/two"); code != "" || why != "" {
		t.Fatalf("hold after it was taken on: %q %q", why, code)
	}
}

// #1751: at dispatchSeenMax refusals one is evicted to make room; the
// others are kept, so their refusals aren't logged again.
func TestNoteOrgRefusedEvictsOne(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	for i := range dispatchSeenMax {
		app.noteOrgRefused(fmt.Sprintf("acme/r%d", i), "x", true)
	}
	if !app.noteOrgRefused("acme/new", "x", true) {
		t.Fatal("a new refusal isn't new")
	}
	q := app.queue()
	q.mu.Lock()
	n := len(q.dispatch.orgRefused)
	q.mu.Unlock()
	if n != dispatchSeenMax {
		t.Fatalf("%d kept, want %d (one evicted, not all)", n, dispatchSeenMax)
	}
}

// ownedOrgRepos is orgReposDB that also records the owners' account IDs
// it is given (RepoOwnerStore).
type ownedOrgRepos struct {
	*orgReposDB
	mu    sync.Mutex
	took  map[string]int64 // TakeOnRepoOwned, by repository
	noted map[string]int64 // NoteRepoOwners, by repository
}

func newOwnedOrgRepos(names ...string) *ownedOrgRepos {
	return &ownedOrgRepos{orgReposDB: newOrgReposDB(10, names...), took: map[string]int64{}, noted: map[string]int64{}}
}

func (o *ownedOrgRepos) TakeOnRepoOwned(ctx context.Context, repo string, ownerID int64, now time.Time, delivered bool) (bool, error) {
	o.mu.Lock()
	o.took[repo] = ownerID
	o.mu.Unlock()
	return o.orgReposDB.TakeOnRepo(ctx, repo, now, delivered)
}

func (o *ownedOrgRepos) NoteRepoOwners(_ context.Context, repos []string, ownerID int64) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, r := range repos {
		o.noted[r] = ownerID
	}
	return nil
}

func (o *ownedOrgRepos) FillRepoOwner(_ context.Context, _, _, _ string, ownerID int64) (int64, error) {
	return ownerID, nil
}

func (o *ownedOrgRepos) OwnerIDOf(context.Context, string) (store.RepoOwners, error) {
	return store.RepoOwners{}, nil
}

// #2052: a delivery takes its repository on with the owner's account ID
// it names, only when that owner's login is the repository's owner; one
// that names none, or another login, takes it on without one.
func TestOrgReposDeliveryRecordsOwner(t *testing.T) {
	t.Parallel()
	app, srv := tokenServer(t)
	app.WebhookSecret = "s3cret"
	db := newOwnedOrgRepos()
	app.Launch.Store = db
	for _, body := range []string{
		`{"action":"opened","issue":{"number":1},"repository":{"full_name":"acme/app","owner":{"login":"Acme","id":7}}}`,
		`{"action":"opened","issue":{"number":1},"repository":{"full_name":"acme/other","owner":{"login":"someone","id":9}}}`,
		`{"action":"opened","issue":{"number":1},"repository":{"full_name":"acme/none"}}`,
	} {
		if code := deliver(t, srv.URL, "issues", body, sign("s3cret", body)); code >= 300 {
			t.Fatalf("delivery: %d", code)
		}
	}
	db.mu.Lock()
	defer db.mu.Unlock()
	if len(db.took) != 1 || db.took["acme/app"] != 7 {
		t.Fatalf("taken on with an owner: %v", db.took)
	}
	for _, r := range []string{"acme/app", "acme/other", "acme/none"} {
		if !db.has(r) {
			t.Errorf("%s not taken on", r)
		}
	}
}

// #2052: repositories the app is added to get the installation's account
// ID as their owner's, only those under its login.
func TestOrgReposInstallRecordsOwner(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	db := newOwnedOrgRepos()
	app.Launch.Store = db
	var p webhookPayload
	if err := json.Unmarshal([]byte(`{"installation":{"id":5,"account":{"login":"Acme","id":7}}}`), &p); err != nil {
		t.Fatal(err)
	}
	noted := func() map[string]int64 {
		db.mu.Lock()
		defer db.mu.Unlock()
		return maps.Clone(db.noted)
	}
	app.noteRepoOwners(context.Background(), p, []repoRef{{FullName: "acme/a"}, {FullName: "other/b"}, {FullName: "bad"}})
	if got := noted(); len(got) != 1 || got["acme/a"] != 7 {
		t.Fatalf("noted: %v", got)
	}
	// No account in the delivery: nothing.
	p.Installation.Account = nil
	app.noteRepoOwners(context.Background(), p, []repoRef{{FullName: "acme/c"}})
	if got := noted(); len(got) != 1 {
		t.Fatalf("noted without an account: %v", got)
	}
}
