package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web"
)

const dispatchKey = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"

// fakeDispatchDB is the database for the dispatcher and the launcher API:
// one repository's launchers and starts, and the dispatcher locks asked for.
type fakeDispatchDB struct {
	mu        sync.Mutex
	launchers []launcher.Launcher
	starts    []launcher.Start
	repos     []string // LauncherRepos' answer
	locked    []string // TryLockRepo calls, in order
	broken    map[string]string
	outcomes  int
	lockable  bool                 // TryLockRepo gives the lock (otherwise another run holds it)
	limits    map[string]time.Time // CodeHostLimits' answer
	limitErr  error                // CodeHostLimits' error
	since     []time.Time          // CodeHostLimits calls' since, in order
	listReads int                  // LauncherRepos calls
	changes   changeSignal         // pokes waitFor when a lock is taken
}

// changeSignal wakes a test that waits for the dispatcher's work: notify
// closes the channel waiters hold and makes a new one.
type changeSignal struct {
	mu sync.Mutex
	ch chan struct{}
}

func (c *changeSignal) notify() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ch != nil {
		close(c.ch)
		c.ch = nil
	}
}

func (c *changeSignal) next() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ch == nil {
		c.ch = make(chan struct{})
	}
	return c.ch
}

func (f *fakeDispatchDB) TryLockRepo(_ context.Context, repo string) (dispatch.RepoLock, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.locked = append(f.locked, repo)
	defer f.changes.notify()
	if f.lockable {
		return fakeRepoLock{}, true, nil
	}
	return nil, false, nil // another run holds it: the runner stops there
}

// fakeRepoLock is a dispatcher lock that stays held.
type fakeRepoLock struct{}

func (fakeRepoLock) Held() bool { return true }
func (fakeRepoLock) Unlock()    {}

func (f *fakeDispatchDB) CodeHostLimits(_ context.Context, _ string, since time.Time) (map[string]time.Time, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.since = append(f.since, since)
	return f.limits, f.limitErr
}

func (f *fakeDispatchDB) HeadStarts(context.Context, string, []string) ([]launcher.Start, error) {
	return nil, nil
}

func (f *fakeDispatchDB) locks() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.locked...)
}

func (f *fakeDispatchDB) LauncherRepos(context.Context) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listReads++
	defer f.changes.notify()
	return append([]string(nil), f.repos...), nil
}

func (f *fakeDispatchDB) RepoLaunchers(context.Context, string) ([]launcher.Launcher, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := append([]launcher.Launcher(nil), f.launchers...)
	for i := range out {
		out[i].Broken = f.broken[out[i].ID]
	}
	return out, nil
}

func (f *fakeDispatchDB) RecentStarts(_ context.Context, _ string, since time.Time) ([]launcher.Start, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []launcher.Start
	for _, s := range f.starts {
		if !s.At.Before(since) {
			out = append(out, s)
		}
	}
	return out, nil
}

func (f *fakeDispatchDB) AddStart(_ context.Context, s launcher.Start) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.starts = append(f.starts, s)
	return nil
}

func (f *fakeDispatchDB) SetStartOutcome(_ context.Context, _, id string, r launcher.Result, _, _ string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.outcomes++
	for i := range f.starts {
		if f.starts[i].ID == id {
			f.starts[i].Result = r
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeDispatchDB) SetLauncherBroken(_ context.Context, _, id, reason string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.broken == nil {
		f.broken = map[string]string{}
	}
	if f.broken[id] == reason {
		return false, nil
	}
	f.broken[id] = reason
	return true, nil
}

func (f *fakeDispatchDB) SaveLauncher(_ context.Context, l launcher.Launcher) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.launchers = append(f.launchers, l)
	return nil
}
func (f *fakeDispatchDB) DeleteLauncher(context.Context, string, string) (bool, error) {
	return false, nil
}
func (f *fakeDispatchDB) LoadLaunchers(ctx context.Context) ([]launcher.Launcher, error) {
	return f.RepoLaunchers(ctx, "")
}
func (f *fakeDispatchDB) SetLauncherTier(_ context.Context, _, id, tier string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.launchers {
		if f.launchers[i].ID == id {
			f.launchers[i].Tier = tier
			return true, nil
		}
	}
	return false, nil
}

func (f *fakeDispatchDB) SetLauncherRoles(context.Context, string, string, []launcher.Role, []launcher.Role) (bool, error) {
	return false, nil
}

func (f *fakeDispatchDB) StartTier(context.Context, string, string) (string, bool, error) {
	return "", false, nil
}

func (f *fakeDispatchDB) SetLauncherPaused(_ context.Context, _, id string, paused bool) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.launchers {
		if f.launchers[i].ID == id {
			f.launchers[i].Paused = paused
			return true, nil
		}
	}
	return false, nil
}
func (f *fakeDispatchDB) MarkCalledInBy(context.Context, string, string, time.Time, string, int64) (bool, error) {
	return false, nil
}
func (f *fakeDispatchDB) MarkStartEnded(context.Context, string, string, time.Time) (bool, error) {
	return false, nil
}

var (
	_ web.LauncherStore   = (*fakeDispatchDB)(nil)
	_ codeHostLimitReader = (*fakeDispatchDB)(nil)
)

// dispatchApp is a server with logs in buf, and a sealer when sealed.
func dispatchApp(t *testing.T, sealed bool) (*web.Server, *bytes.Buffer, *slog.Logger) {
	t.Helper()
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	app, err := web.New(&github.Client{}, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if sealed {
		if app.Launch.Sealer, err = secret.NewSealer(dispatchKey); err != nil {
			t.Fatal(err)
		}
	}
	return app, &buf, log
}

func TestNoDispatcherWithoutKeyOrDatabase(t *testing.T) {
	for _, c := range []struct {
		name   string
		sealed bool
		db     dispatchDB
	}{
		{"no key", false, &fakeDispatchDB{}},
		{"no database", true, nil},
		{"neither", false, nil},
	} {
		app, buf, log := dispatchApp(t, c.sealed)
		k := newDispatcher(app, c.db, log)
		if k != nil {
			t.Errorf("%s: a dispatcher was built", c.name)
		}
		if app.Launch.Kick != nil || app.Launch.KickIfLaunchers != nil {
			t.Errorf("%s: launcher changes or deliveries would kick a dispatcher that isn't there", c.name)
		}
		if n := strings.Count(buf.String(), noDispatcher); n != 1 || strings.Count(buf.String(), "\n") != 1 {
			t.Errorf("%s: log = %q, want the one line %q", c.name, buf.String(), noDispatcher)
		}
		// A nil dispatcher does nothing, and stops at once.
		k.Kick("acme/app")
		k.Changed("acme/app")
		<-k.start(context.Background()) // closed at once: a hang here is the failure
	}
	// Both set: built, quietly, and launcher changes reach it.
	app, buf, log := dispatchApp(t, true)
	if k := newDispatcher(app, &fakeDispatchDB{}, log); k == nil || app.Launch.Kick == nil || app.Launch.KickIfLaunchers == nil || buf.Len() != 0 {
		t.Fatalf("with the key and database: dispatcher %v, kicks set %v %v, log %q", k, app.Launch.Kick != nil, app.Launch.KickIfLaunchers != nil, buf.String())
	}
	// The runner reads what holds starts from the server's one read.
	k := newDispatcher(app, &fakeDispatchDB{}, log)
	if k.runner.NoteFixWaits == nil {
		t.Error("the router isn't told which fixes keep a place")
	}
	if k.runner.Hold == nil {
		t.Fatal("the runner has no Hold: pauses and Watch only would not stop starts")
	}
	wantWhy, wantCode := app.StartsHold("acme/app")
	if why, code := k.runner.Hold("acme/app"); why != wantWhy || code != wantCode {
		t.Fatalf("Hold answers %q %q, want the server's %q %q", why, code, wantWhy, wantCode)
	}
}

// waitForListRead waits until the loop has asked for the list of
// repositories with launchers, so it is running (a kick before that waits for
// the backstop), then reads the list itself so it is kept.
func waitForListRead(t *testing.T, db *fakeDispatchDB, k *dispatchKicker) {
	t.Helper()
	waitFor(t, &db.changes, "the loop to read the list", func() bool {
		db.mu.Lock()
		defer db.mu.Unlock()
		return db.listReads > 0
	})
	k.Repos(context.Background())
}

// waitFor waits until cond holds, checking it again each time the database
// signals a change (a lock taken); the long timeout only stops a hang.
func waitFor(t *testing.T, c *changeSignal, what string, cond func() bool) {
	t.Helper()
	deadline := time.After(time.Minute) // a safety net, far longer than the test needs
	for {
		next := c.next() // taken before cond, so a change in between isn't missed
		if cond() {
			return
		}
		select {
		case <-next:
		case <-deadline:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func TestKicksOnlyReachRepositoriesWithLaunchers(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	db := &fakeDispatchDB{repos: []string{"acme/app"}}
	k := newDispatcher(app, db, log)
	k.runner.KickDelay = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := k.start(ctx)
	defer func() {
		cancel()
		<-done
	}()
	waitForListRead(t, db, k)
	if !k.has("ACME/app") {
		t.Fatal("the list of repositories with launchers wasn't read")
	}

	// No launcher: the kick costs nothing, not even a lock.
	k.Kick("other/repo")
	// A launcher added (or resumed, or tested): its repository runs at once.
	// The server saves the launcher before it kicks, so the list holds it too.
	db.mu.Lock()
	db.repos = append(db.repos, "new/repo")
	db.mu.Unlock()
	app.Launch.Kick("new/repo")
	waitFor(t, &db.changes, "a run of new/repo", func() bool {
		for _, r := range db.locks() {
			if r == "new/repo" {
				return true
			}
		}
		return false
	})
	k.Kick("acme/app")
	waitFor(t, &db.changes, "a run of acme/app", func() bool {
		for _, r := range db.locks() {
			if r == "acme/app" {
				return true
			}
		}
		return false
	})
	for _, r := range db.locks() {
		if r == "other/repo" {
			t.Fatal("a repository without launchers was run")
		}
	}
	if !k.has("new/repo") {
		t.Fatal("a repository whose launcher was added was dropped from the list")
	}
}

func TestLauncherReposReadAgain(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	db := &fakeDispatchDB{repos: []string{"acme/app"}}
	k := newDispatcher(app, db, log)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	k.now = func() time.Time { return now }
	ctx := context.Background()
	if got := k.Repos(ctx); len(got) != 1 || got[0] != "acme/app" {
		t.Fatalf("repos = %v", got)
	}
	db.mu.Lock()
	db.repos = []string{"acme/app", "acme/web"}
	db.mu.Unlock()
	now = now.Add(launcherReposEvery - time.Second)
	if got := k.Repos(ctx); len(got) != 1 {
		t.Fatalf("read again before %s: %v", launcherReposEvery, got)
	}
	now = now.Add(time.Second)
	if got := k.Repos(ctx); len(got) != 2 {
		t.Fatalf("not read again after %s: %v", launcherReposEvery, got)
	}
	// Removed launchers leave the list on the next read.
	db.mu.Lock()
	db.repos = nil
	db.mu.Unlock()
	now = now.Add(launcherReposEvery)
	if got := k.Repos(ctx); len(got) != 0 || k.has("acme/app") {
		t.Fatalf("after the launchers were removed: %v", got)
	}
}

// After a start result the dispatcher saves, the repository's launchers are
// checked: one whose last 3 starts never called in is saved broken.
func TestStartOutcomeChecksLaunchers(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	now := time.Now()
	app.Now = func() time.Time { return now }
	db := &fakeDispatchDB{
		launchers: []launcher.Launcher{{ID: "l1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder}},
	}
	for i, id := range []string{"s-1", "s-2", "s-3"} {
		db.starts = append(db.starts, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l1", Role: launcher.RoleBuilder,
			At: now.Add(-time.Duration(20+i) * time.Minute), Result: launcher.ResultSent})
	}
	db.starts = append(db.starts, launcher.Start{ID: "s-4", Repo: "acme/app", LauncherID: "l1", Role: launcher.RoleBuilder,
		At: now, Result: launcher.ResultPending})
	app.Launch.Store = db
	k := newDispatcher(app, db, log)

	if _, err := k.runner.Store.SetStartOutcome(context.Background(), "acme/app", "s-4", launcher.ResultSent, "", ""); err != nil {
		t.Fatal(err)
	}
	if db.outcomes != 1 {
		t.Fatalf("outcome saved %d times, want 1", db.outcomes)
	}
	if db.broken["l1"] == "" {
		t.Fatal("the launcher whose starts never called in wasn't saved broken")
	}
	found := false
	for _, e := range app.Events.Recent("acme/app", 10) {
		if e.Kind == events.LauncherBroken {
			found = true
		}
	}
	if !found {
		t.Fatalf("no launcher_broken event: %+v", app.Events.Recent("acme/app", 10))
	}
}

// Adding, resuming and testing a launcher through the launcher API kick
// its repository (and put it on the list); pausing doesn't.
func TestLauncherChangesKick(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	app.APIToken = "shared-token"
	leases, _ := lease.Open("")
	app.Router = &route.Router{Src: &github.Client{}, Leases: leases, Config: config.Default(), Now: time.Now}
	kinds := new(launcher.Registry)
	kinds.Register(&launcher.Fake{KindName: "pasted", Pasted: true})
	app.Launch.Kinds = kinds
	db := &fakeDispatchDB{}
	app.Launch.Store = db
	k := newDispatcher(app, db, log)
	changed := app.Launch.Kick
	var mu sync.Mutex
	var kicks []string
	kicked := make(chan struct{}, 100) // one per kick, so the test wakes for each
	app.Launch.Kick = func(repo string) {
		mu.Lock()
		kicks = append(kicks, repo)
		mu.Unlock()
		kicked <- struct{}{}
		changed(repo)
	}
	took := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := kicks
		kicks = nil
		return out
	}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	call := func(path, body string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer shared-token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}

	code, body := call("/api/v1/launchers", `{"repo":"acme/app","kind":"pasted","role":"builder","url":"https://hooks.example.com/start","secret":"tok-123"}`)
	if code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	var added struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal([]byte(body), &added); err != nil || added.ID == "" {
		t.Fatalf("add answered %s", body)
	}
	// An add kicks, and so does the test start it begins in the background
	// once that start is sent (#2584): wait for both, so the later steps
	// count only their own kicks.
	var got []string
	for len(got) < 2 {
		select {
		case <-kicked:
		case <-time.After(time.Minute): // a safety net, far longer than the test needs
			t.Fatalf("add: kicks %v, want 2", got)
		}
		got = append(got, took()...)
	}
	if len(got) != 2 || got[0] != "acme/app" || got[1] != "acme/app" || !k.has("acme/app") {
		t.Fatalf("add: kicks %v, on the list %v", got, k.has("acme/app"))
	}
	if code, body := call("/api/v1/launchers/"+added.ID+"/pause", `{"repo":"acme/app"}`); code != http.StatusOK {
		t.Fatalf("pause: %d %s", code, body)
	}
	if got := took(); len(got) != 0 {
		t.Fatalf("pause kicked %v", got)
	}
	if code, body := call("/api/v1/launchers/"+added.ID+"/resume", `{"repo":"acme/app"}`); code != http.StatusOK {
		t.Fatalf("resume: %d %s", code, body)
	}
	if got := took(); len(got) != 1 || got[0] != "acme/app" {
		t.Fatalf("resume: kicks %v", got)
	}
	if code, body := call("/api/v1/launchers/"+added.ID+"/test", `{"repo":"acme/app"}`); code != http.StatusOK {
		t.Fatalf("test: %d %s", code, body)
	}
	if got := took(); len(got) != 1 || got[0] != "acme/app" {
		t.Fatalf("test: kicks %v", got)
	}
	// A refused test (no such launcher) kicks nothing, and the body still
	// reaches the route whole.
	if code, body := call("/api/v1/launchers/l-nope/test", `{"repo":"acme/app"}`); code != http.StatusNotFound {
		t.Fatalf("test of a missing launcher: %d %s", code, body)
	}
	if code, _ := call("/api/v1/launchers/"+added.ID+"/test", `{"repo":"acme/app","extra":1}`); code != http.StatusBadRequest {
		t.Fatalf("test with an unknown field: %d, want 400", code)
	}
	if got := took(); len(got) != 0 {
		t.Fatalf("refused tests kicked %v", got)
	}
}

// lateRepo is a repository name whose once-a-minute backstop run comes at
// least 30 s into the minute, so a test that runs for a few seconds only
// sees the runs its kicks asked for.
func lateRepo(t *testing.T, prefix string) string {
	t.Helper()
	for i := 0; i < 1000; i++ {
		r := fmt.Sprintf("%s-%d", prefix, i)
		if dispatch.Offset(r) >= 30*time.Second {
			return r
		}
	}
	t.Fatal("no repository name with a late backstop")
	return ""
}

// runsOf counts the dispatcher's runs of repo (its TryLockRepo calls).
func runsOf(db *fakeDispatchDB, repo string) int {
	n := 0
	for _, r := range db.locks() {
		if r == repo {
			n++
		}
	}
	return n
}

// startedDispatcher is a running dispatcher over db, for app; it stops when
// the test ends.
func startedDispatcher(t *testing.T, app *web.Server, db *fakeDispatchDB, log *slog.Logger) *dispatchKicker {
	t.Helper()
	k := newDispatcher(app, db, log)
	k.runner.KickDelay = time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := k.start(ctx)
	t.Cleanup(func() {
		cancel()
		<-done
	})
	for _, r := range db.repos {
		waitForListRead(t, db, k)
		if !k.has(r) {
			t.Fatalf("%s isn't on the list of repositories with launchers", r)
		}
	}
	return k
}

// A signed webhook delivery for a repository without launchers neither puts
// it on the list nor runs it; one for a repository with launchers runs it.
func TestWebhookKicksOnlyRepositoriesWithLaunchers(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	app.WebhookSecret = "s3cret"
	withLaunchers := lateRepo(t, "acme/app")
	db := &fakeDispatchDB{repos: []string{withLaunchers}}
	k := startedDispatcher(t, app, db, log)
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()
	deliver := func(repo string) {
		t.Helper()
		body := `{"action":"opened","repository":{"full_name":"` + repo + `","default_branch":"main"}}`
		mac := hmac.New(sha256.New, []byte("s3cret"))
		mac.Write([]byte(body))
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/github", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", "pull_request")
		req.Header.Set("X-GitHub-Delivery", "d-"+repo)
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			t.Fatalf("delivery for %s: %d", repo, resp.StatusCode)
		}
	}

	deliver("other/repo")
	// The repository with launchers is run by the next delivery; by then a
	// run of other/repo, had it been asked for, would have happened too.
	deliver(withLaunchers)
	waitFor(t, &db.changes, "a run of "+withLaunchers, func() bool { return runsOf(db, withLaunchers) == 1 })
	if n := runsOf(db, "other/repo"); n != 0 {
		t.Fatalf("a repository without launchers was run %d times (locked)", n)
	}
	if k.has("other/repo") {
		t.Fatal("a delivery put a repository without launchers on the list")
	}
	if got := k.Repos(context.Background()); len(got) != 1 || got[0] != withLaunchers {
		t.Fatalf("backstop list = %v, want only %s", got, withLaunchers)
	}
}

// Claims taken and ended are still recorded, and kick their repository once
// each when it has launchers, and not at all when it has none.
func TestClaimEventsKick(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	withLaunchers := lateRepo(t, "acme/app")
	db := &fakeDispatchDB{repos: []string{withLaunchers}}
	var disp *dispatchKicker
	leases, _ := lease.Open("")
	leases.OnEvent = claimEvents(app, func() *dispatchKicker { return disp })
	// Before the dispatcher is built, events are still recorded.
	now := time.Now()
	early, err := leases.Grant(withLaunchers, "builder-0", "#0", []string{"a.go"}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	disp = startedDispatcher(t, app, db, log)

	l, err := leases.Grant(withLaunchers, "builder-1", "#1", []string{"b.go"}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	waitFor(t, &db.changes, "a run after the claim was taken", func() bool { return runsOf(db, withLaunchers) == 1 })
	if err := leases.Release(l.ID); err != nil {
		t.Fatal(err)
	}
	waitFor(t, &db.changes, "a run after the claim was released", func() bool { return runsOf(db, withLaunchers) == 2 })
	o, err := leases.Grant("other/repo", "builder-2", "#2", []string{"c.go"}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := leases.Release(o.ID); err != nil {
		t.Fatal(err)
	}
	if n := runsOf(db, withLaunchers); n != 2 {
		t.Fatalf("%s ran %d times, want 2 (once per claim event)", withLaunchers, n)
	}
	if n := runsOf(db, "other/repo"); n != 0 || disp.has("other/repo") {
		t.Fatalf("a repository without launchers was run %d times", n)
	}

	count := func(repo, kind string) int {
		n := 0
		for _, e := range app.Events.Recent(repo, 50) {
			if e.Kind == kind {
				n++
			}
		}
		return n
	}
	if g, r := count(withLaunchers, events.ClaimGranted), count(withLaunchers, events.ClaimReleased); g != 2 || r != 1 {
		t.Fatalf("%s: %d granted, %d released events; want 2 and 1 (%s was recorded before the dispatcher ran)", withLaunchers, g, r, early.Task)
	}
	if g, r := count("other/repo", events.ClaimGranted), count("other/repo", events.ClaimReleased); g != 1 || r != 1 {
		t.Fatalf("other/repo: %d granted, %d released events; want 1 and 1", g, r)
	}
}

// noDBStore answers ErrNoDatabase for its first reads, then the list.
type noDBStore struct {
	*fakeDispatchDB
	mu    sync.Mutex
	fails int
	reads int
}

func (s *noDBStore) LauncherRepos(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	s.reads++
	if s.fails > 0 {
		s.fails--
		s.mu.Unlock()
		return nil, web.ErrNoDatabase
	}
	s.mu.Unlock()
	return s.fakeDispatchDB.LauncherRepos(ctx)
}

// A kick that comes while the first read hasn't worked (no database at
// start) tries the read again after launcherReposRetry, not a minute later.
func TestKickRetriesFirstReadSooner(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testKickRetriesFirstReadSooner)
}

// testKickRetriesFirstReadSooner runs in a bubble: the fakes answer in
// process, and synctest.Wait returns once the retry read has ended.
func testKickRetriesFirstReadSooner(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	db := &noDBStore{fakeDispatchDB: &fakeDispatchDB{repos: []string{"acme/app"}}, fails: 1}
	k := newDispatcher(app, db, log)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	var cmu sync.Mutex
	k.now = func() time.Time { cmu.Lock(); defer cmu.Unlock(); return now }
	if got := k.Repos(context.Background()); len(got) != 0 {
		t.Fatalf("repos = %v before the database is connected", got)
	}
	k.Kick("acme/app") // too soon after the failed read: nothing happens
	synctest.Wait()
	if k.has("acme/app") {
		t.Fatal("read again before the retry time")
	}
	cmu.Lock()
	now = now.Add(launcherReposRetry)
	cmu.Unlock()
	k.Kick("acme/app")
	synctest.Wait() // the retry read has ended
	if !k.has("acme/app") {
		t.Fatal("the list wasn't read again after launcherReposRetry")
	}
}

// Shutdown goes on after dispatchStopWait when the dispatcher doesn't stop.
func TestWaitDispatcherGivesUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testWaitDispatcherGivesUp)
}

// testWaitDispatcherGivesUp runs in a bubble: dispatchStopWait is fake time.
func testWaitDispatcherGivesUp(t *testing.T) {
	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	start := time.Now()
	waitDispatcher(make(chan struct{}), log) // never closes
	if got := time.Since(start); got != dispatchStopWait {
		t.Fatalf("waited %v, want dispatchStopWait (%v)", got, dispatchStopWait)
	}
	if strings.Count(buf.String(), "\n") != 1 {
		t.Fatalf("want one log line, got %q", buf.String())
	}
	closed := make(chan struct{})
	close(closed)
	buf.Reset()
	waitDispatcher(closed, log)
	if buf.Len() != 0 {
		t.Fatalf("logged for a dispatcher that stopped: %q", buf.String())
	}
}

// gatedStore holds each read after the first until the test lets it go, and
// says when it has started.
type gatedStore struct {
	*fakeDispatchDB
	mu      sync.Mutex
	reads   int
	started chan int
	gates   map[int]chan struct{}
}

func (s *gatedStore) LauncherRepos(ctx context.Context) ([]string, error) {
	s.mu.Lock()
	s.reads++
	n := s.reads
	gate := s.gates[n]
	s.mu.Unlock()
	s.started <- n
	if gate != nil {
		<-gate
	}
	if n == 1 {
		return nil, web.ErrNoDatabase
	}
	return s.fakeDispatchDB.LauncherRepos(ctx)
}

// A repository Changed adds while a read is under way survives the end of
// the retry read that started earlier (#596).
func TestChangedDuringFirstReadSurvives(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testChangedDuringFirstReadSurvives)
}

// testChangedDuringFirstReadSurvives runs in a bubble: synctest.Wait returns
// once the retry read has ended.
func testChangedDuringFirstReadSurvives(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	db := &gatedStore{
		fakeDispatchDB: &fakeDispatchDB{repos: []string{"acme/app"}},
		started:        make(chan int, 10),
		gates:          map[int]chan struct{}{2: make(chan struct{}), 3: make(chan struct{})},
	}
	k := newDispatcher(app, db, log)
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	var cmu sync.Mutex
	k.now = func() time.Time { cmu.Lock(); defer cmu.Unlock(); return now }
	k.Repos(context.Background()) // read 1: no database yet
	<-db.started
	cmu.Lock()
	now = now.Add(launcherReposRetry)
	cmu.Unlock()
	k.Kick("acme/app") // starts the retry read (read 2), held at its gate
	if n := <-db.started; n != 2 {
		t.Fatalf("read %d started, want 2", n)
	}
	done := make(chan []string)
	go func() { done <- k.Repos(context.Background()) }() // read 3, held
	if n := <-db.started; n != 3 {
		t.Fatalf("read %d started, want 3", n)
	}
	k.Changed("acme/new") // added while read 3 is under way
	close(db.gates[2])    // the retry read ends first
	synctest.Wait()
	close(db.gates[3])
	got := <-done
	found := false
	for _, r := range got {
		if r == "acme/new" {
			found = true
		}
	}
	if !found {
		t.Fatalf("repos = %v, want acme/new kept", got)
	}
}

func TestBackstopIncludesInstalledRepositoriesWithoutLaunchers(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	db := &fakeDispatchDB{repos: []string{"acme/app"}}
	k := newDispatcher(app, db, log)
	reads := 0
	k.planRepos = func(context.Context) ([]string, error) {
		reads++
		return []string{"acme/app", "acme/bare"}, nil
	}
	got := k.Repos(context.Background())
	if want := []string{"acme/app", "acme/bare"}; !slices.Equal(got, want) {
		t.Fatalf("Repos = %v, want %v", got, want)
	}
	k.Repos(context.Background())
	if reads != 1 {
		t.Errorf("the installed repositories were read %d times in a row, want once", reads)
	}
	// Kicks still only reach repositories with launchers.
	if k.has("acme/bare") {
		t.Error("a repository without launchers counts as having them")
	}
}

// The installed repositories (planRepos): a failed read keeps the last good
// list and is tried again on the next call; one read runs at a time; a good
// read isn't repeated before launcherReposEvery, and is after it.
func TestBackstopInstalledReadAgain(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	db := &fakeDispatchDB{repos: []string{"acme/app"}}
	k := newDispatcher(app, db, log)
	var mu sync.Mutex
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	k.now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	var (
		reads int
		list  = []string{"acme/bare"}
		fail  error
		gate  chan struct{} // when set, the next read waits for it
		in    = make(chan struct{}, 1)
	)
	k.planRepos = func(context.Context) ([]string, error) {
		mu.Lock()
		reads++
		g, l, err := gate, slices.Clone(list), fail
		gate = nil
		mu.Unlock()
		if g != nil {
			in <- struct{}{}
			<-g
		}
		return l, err
	}
	readsNow := func() int { mu.Lock(); defer mu.Unlock(); return reads }
	ctx := context.Background()
	want := []string{"acme/app", "acme/bare"}

	if got := k.Repos(ctx); !slices.Equal(got, want) || readsNow() != 1 {
		t.Fatalf("first: Repos = %v after %d reads", got, readsNow())
	}

	// (c) A good read isn't repeated before launcherReposEvery.
	advance(launcherReposEvery - time.Second)
	if got := k.Repos(ctx); !slices.Equal(got, want) || readsNow() != 1 {
		t.Fatalf("before %s: Repos = %v after %d reads, want no new read", launcherReposEvery, got, readsNow())
	}

	// (d) It is after; (a) a failed read keeps the last good list.
	advance(time.Second)
	mu.Lock()
	fail, list = errors.New("down"), nil
	mu.Unlock()
	if got := k.Repos(ctx); !slices.Equal(got, want) || readsNow() != 2 {
		t.Fatalf("failed read: Repos = %v after %d reads, want the last good list and 2 reads", got, readsNow())
	}
	// (a) ... and is tried again on the next call, not launcherReposEvery later.
	advance(time.Minute)
	mu.Lock()
	fail, list = nil, []string{"acme/bare", "acme/new"}
	mu.Unlock()
	if got := k.Repos(ctx); !slices.Equal(got, []string{"acme/app", "acme/bare", "acme/new"}) || readsNow() != 3 {
		t.Fatalf("retry: Repos = %v after %d reads, want the new list and 3 reads", got, readsNow())
	}

	// (b) One read at a time: a call while a read is held starts none.
	advance(launcherReposEvery)
	g := make(chan struct{})
	mu.Lock()
	gate = g
	mu.Unlock()
	done := make(chan []string)
	go func() { done <- k.Repos(ctx) }()
	<-in // read 4 is under way
	if got := k.Repos(ctx); !slices.Equal(got, []string{"acme/app", "acme/bare", "acme/new"}) {
		t.Fatalf("during a read: Repos = %v, want the last good list", got)
	}
	if n := readsNow(); n != 4 {
		t.Fatalf("%d reads while one was under way, want 4", n)
	}
	close(g)
	<-done
	if n := readsNow(); n != 4 {
		t.Fatalf("%d reads, want 4", n)
	}
}

// newDispatcher turns on the code host limit hold (#573): a launcher whose
// recent run reported the code host's API limit waits for the reset, so a
// run starts nothing and says why; the stored reports are read from
// BudgetWindow ago; a read that fails stops the run (fail closed).
func TestDispatcherHoldsCodeHostLimits(t *testing.T) {
	app, _, log := dispatchApp(t, true)
	now := time.Now()
	db := &fakeDispatchDB{
		lockable:  true,
		launchers: []launcher.Launcher{{ID: "l1", Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder}},
		starts: []launcher.Start{{ID: "s-1", Repo: "acme/app", LauncherID: "l1", Role: launcher.RoleBuilder,
			At: now.Add(-10 * time.Minute), Result: launcher.ResultSent}},
		limits: map[string]time.Time{"s-1": now.Add(time.Hour)},
	}
	k := newDispatcher(app, db, log)
	if k == nil || k.runner.CodeHostLimits == nil {
		t.Fatal("the code host limit hold isn't wired")
	}
	// The reports are read over the runner's own window: Run passes the
	// since it reads the recent starts with, from the now it took.
	k.runner.Now = func() time.Time { return now }
	if err := k.runner.Run(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	db.mu.Lock()
	since, starts := append([]time.Time(nil), db.since...), len(db.starts)
	db.mu.Unlock()
	if len(since) != 1 {
		t.Fatalf("CodeHostLimits asked %d times, want 1", len(since))
	}
	if !since[0].Equal(now.Add(-dispatch.BudgetWindow)) {
		t.Fatalf("asked since %v, want %v (the runner's clock)", since[0], now.Add(-dispatch.BudgetWindow))
	}
	if starts != 1 {
		t.Fatalf("%d starts, want only the old one: nothing new while the launcher waits", starts)
	}
	held := k.runner.Held("acme/app")
	if len(held) != 1 || held[0].Code != dispatch.HoldCodeHostLimit {
		t.Fatalf("held %+v, want code_host_limit", held)
	}

	db.mu.Lock()
	db.limitErr = errors.New("database down")
	db.mu.Unlock()
	if err := k.runner.Run(context.Background(), "acme/app"); err == nil {
		t.Fatal("a failed read didn't stop the run")
	}
}

// newDispatcher turns on the hold for Mergepace's own budget at the code
// host (#573): it follows what the GitHub client's earlier answers said.
func TestDispatcherHoldsCodeHostLow(t *testing.T) {
	reset := time.Now().Add(40 * time.Minute).Truncate(time.Second)
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "100")
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(reset.Unix()))
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	app, _, log := dispatchApp(t, true)
	app.GitHub = &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	k := newDispatcher(app, &fakeDispatchDB{}, log)
	if k == nil || k.runner.CodeHostLow == nil {
		t.Fatal("the code host budget hold isn't wired")
	}
	if _, held := k.runner.CodeHostLow("acme/app"); held {
		t.Fatal("held with nothing known")
	}
	app.GitHub.GetRepo(context.Background(), "acme", "app")
	until, held := k.runner.CodeHostLow("acme/app")
	if !held || !until.Equal(reset) {
		t.Fatalf("held %v until %v, want until %v", held, until, reset)
	}
	if _, held := k.runner.CodeHostLow("not-a-repo"); held {
		t.Fatal("held for a name without owner")
	}
}

// #313: with the server's database the runner reads usage budgets fresh and
// records each start with its reservation; a store that isn't the database
// (a test fake) leaves usage limits off.
func TestDispatcherUsageLimitsComeWithTheDatabase(t *testing.T) {
	t.Parallel()

	app, _, log := dispatchApp(t, true)
	if k := newDispatcher(app, &fakeDispatchDB{}, log); k.runner.Usage != nil || k.runner.UsageChain != nil {
		t.Fatal("usage limits were set for a store that isn't the database")
	}
	k := newDispatcher(app, launcherDB{&persister{}}, log)
	if k == nil || k.runner.Usage == nil || k.runner.UsageChain == nil {
		t.Fatalf("with the database: usage %v, chain %v; want both", k.runner.Usage, k.runner.UsageChain != nil)
	}
	// Not connected yet: the reads fail, so nothing starts meanwhile.
	if _, err := k.runner.Usage.UsageEstimates(context.Background(), []string{"acme/app"}); err == nil {
		t.Error("usage was read with no database")
	}
}

// tierReadDB is fakeDispatchDB with sizes read from usage reports (#21).
type tierReadDB struct {
	*fakeDispatchDB
	read map[string]string
	err  error
}

func (d *tierReadDB) TiersRead(context.Context, []string) (map[string]string, error) {
	return d.read, d.err
}

// The dispatcher sees each connection nobody picked a size for at the size
// read from its usage reports; a picked size stays; when the sizes can't
// be read, those connections count as standard, so a strong task never
// goes to a connection read as lighter (#21).
func TestCheckingStoreUsesTheSizesRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := &tierReadDB{fakeDispatchDB: &fakeDispatchDB{launchers: []launcher.Launcher{
		{ID: "l-read-strong", Repo: "acme/app", Tier: "standard"},
		{ID: "l-read-light", Repo: "acme/app"},
		{ID: "l-picked-light", Repo: "acme/app", Tier: "light"},
		{ID: "l-no-report", Repo: "acme/app"},
	}}, read: map[string]string{"l-read-strong": "strong", "l-read-light": "light", "l-picked-light": "strong"}}
	c := checkingStore{Store: db}
	tiers := func() map[string]string {
		t.Helper()
		ls, err := c.LaunchersInForce(ctx, "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for _, l := range ls {
			out[l.ID] = launcher.TierOf(l)
		}
		return out
	}
	want := map[string]string{"l-read-strong": "strong", "l-read-light": "light", "l-picked-light": "light", "l-no-report": "standard"}
	if got := tiers(); !maps.Equal(got, want) {
		t.Fatalf("tiers %v, want %v", got, want)
	}
	db.err = errors.New("database down")
	for id, tier := range tiers() {
		if id != "l-picked-light" && tier != "standard" {
			t.Errorf("unreadable sizes: %s counts as %s, want standard", id, tier)
		}
	}
}
