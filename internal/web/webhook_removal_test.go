package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// #1808 item 5: "repository deleted" for a repository GitHub still serves
// frees nothing.
func TestWebhookRepositoryDeletedStillServedFreesNothing(t *testing.T) {
	t.Parallel()

	client := reachHost(t, func(string) bool { return true })
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	db := newOrgReposDB(3, "acme/app")
	app.Launch.Store = db
	srv := serveApp(t, app)
	body := `{"action":"deleted","repository":{"full_name":"acme/app"}}`
	if code, text := deliverBody(t, srv.URL, "repository", body); code != http.StatusOK || text != "GitHub doesn't confirm this change; nothing changed." {
		t.Fatalf("deleted, still served: %d %q", code, text)
	}
	if !db.has("acme/app") {
		t.Fatal("a repository GitHub still serves lost its place")
	}
}

// #1808 item 4: a replayed old "completed" workflow run only leads to
// fresh reads from GitHub, and records nothing new: neither while the
// newer run is remembered, nor after a restart, when GitHub's list of runs
// shows the newer one.
func TestWebhookReplayedOldRunRecordsNothing(t *testing.T) {
	t.Parallel()

	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/app/actions/runs":
			io.WriteString(w, `{"workflow_runs":[
				{"id":5,"name":"ci","head_branch":"main","event":"push","head_sha":"d00d1e5000000000","status":"completed","conclusion":"success","created_at":"2026-11-01T14:02:00Z","run_attempt":1},
				{"id":4,"name":"ci","head_branch":"main","event":"push","head_sha":"c417c0a0000000000000","status":"completed","conclusion":"failure","created_at":"2026-11-01T13:41:00Z","run_attempt":1}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	leases, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)

	repo := `"repository":{"full_name":"acme/app","default_branch":"main"}`
	red := `{"action":"completed",` + repo + `,"workflow_run":{"id":4,"name":"ci","head_branch":"main","event":"push","head_sha":"c417c0a0000000000000","conclusion":"failure","created_at":"2026-11-01T13:41:00Z","run_attempt":1}}`
	green := `{"action":"completed",` + repo + `,"workflow_run":{"id":5,"name":"ci","head_branch":"main","event":"push","head_sha":"d00d1e5000000000","conclusion":"success","created_at":"2026-11-01T14:02:00Z","run_attempt":1}}`
	send := func(body string) {
		t.Helper()
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
		app.mainFollowing().Wait()
	}
	mainEvents := func() (n int) {
		for _, e := range app.Events.Recent("acme/app", 50) {
			if e.Kind == events.MainRed || e.Kind == events.MainGreen {
				n++
			}
		}
		return n
	}
	// Main turned green after the red run (recorded as it happened).
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "c417c0a00000"})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainGreen, Detail: "d00d1e500000"})
	send(green)
	before := mainEvents()
	send(red) // the old body, sent again
	if got := mainEvents(); got != before {
		t.Fatalf("a replayed old run recorded %d main events", got-before)
	}
	// After a restart (nothing remembered but the event log): GitHub's
	// list shows the newer run, so the old body still records nothing.
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
	send(red)
	if got := mainEvents(); got != before {
		t.Fatalf("after a restart a replayed old run recorded %d main events", got-before)
	}
}

// #1819 item 3: a removal redelivered after some reads failed doesn't read
// again the repositories already marked removed, so each redelivery of a
// large uninstall makes progress. Item 2: each claim given back is logged
// with its delivery ID.
func TestWebhookRedeliveredRemovalSkipsRemoved(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	reads := map[string]int{}
	broken := true
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimPrefix(r.URL.Path, "/repos/")
		mu.Lock()
		defer mu.Unlock()
		reads[repo]++
		if repo == "acme/flaky" && broken {
			http.Error(w, "boom", http.StatusBadGateway)
			return
		}
		http.NotFound(w, r)
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	var logs lockedBuffer
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(&logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	list := []string{"acme/flaky", "acme/sus"}
	for i := range 20 {
		list = append(list, fmt.Sprintf("acme/r%d", i))
	}
	db := newOrgReposDB(100, list...)
	app.Launch.Store = db
	// Suspended only: still read.
	app.markSuspended("acme/sus")
	srv := serveApp(t, app)

	var refs []string
	for _, r := range list {
		refs = append(refs, fmt.Sprintf(`{"full_name":%q}`, r))
	}
	body := `{"action":"deleted","installation":{"id":5},"repositories":[` + strings.Join(refs, ",") + `]}`
	if code, _ := deliverBody(t, srv.URL, "installation", body); code != http.StatusServiceUnavailable {
		t.Fatalf("one read failed: %d; want 503", code)
	}
	if !strings.Contains(logs.String(), "its claim is given back") || !strings.Contains(logs.String(), "delivery=d-") {
		t.Fatalf("no log line for the claim given back:\n%s", logs.String())
	}
	mu.Lock()
	failedFlaky := reads["acme/flaky"]
	broken = false
	mu.Unlock()
	if code, text := deliverBody(t, srv.URL, "installation", body); code != http.StatusNoContent {
		t.Fatalf("redelivered: %d %q; want 204", code, text)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, r := range list {
		switch {
		case r == "acme/flaky":
			// Counted per delivery: a retried failing read sends more requests.
			if reads[r] == failedFlaky {
				t.Errorf("%s not read again after its failure", r)
			}
		case r == "acme/sus":
			if reads[r] != 2 {
				t.Errorf("%s read %d times, want 2", r, reads[r])
			}
		default:
			if reads[r] != 1 {
				t.Errorf("%s read %d times, want 1", r, reads[r])
			}
		}
		if db.has(r) {
			t.Errorf("%s still holds a place", r)
		}
	}
}

// #1830 item 1: a removal mark this delivery didn't confirm (made earlier,
// by another delivery or another way) is no reason to skip the read: the
// app may have been added back on another copy since. Here GitHub says
// the app reaches the repository again, so nothing changes.
func TestWebhookRemovalOlderMarkReads(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	reads := map[string]int{}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimPrefix(r.URL.Path, "/repos/")
		mu.Lock()
		reads[repo]++
		mu.Unlock()
		if repo == "acme/back" {
			fmt.Fprint(w, `{"id":9,"full_name":"acme/back"}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	db := newOrgReposDB(100, "acme/back", "acme/gone")
	app.Launch.Store = db
	srv := serveApp(t, app)

	// An earlier removal of acme/back, confirmed by another delivery;
	// its "added" delivery then reached another copy.
	earlier := `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/back"}],"repositories_added":[]}`
	app.markRemoved("acme/back")
	app.confirmedBy(webhookKey("installation_repositories", []byte(earlier)), []string{"acme/back"})

	old := `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/back"},{"full_name":"acme/gone"}],"repositories_added":[]}`
	if code, text := deliverBody(t, srv.URL, "installation_repositories", old); code != http.StatusNoContent {
		t.Fatalf("removal: %d %q; want 204", code, text)
	}
	mu.Lock()
	defer mu.Unlock()
	if reads["acme/back"] != 1 || reads["acme/gone"] != 1 {
		t.Fatalf("reads %v; want each repository read once", reads)
	}
	if !db.has("acme/back") {
		t.Error("acme/back lost its place on a removal GitHub doesn't confirm")
	}
	if db.has("acme/gone") {
		t.Error("acme/gone still holds a place")
	}
}

// #1830: a mark is trusted only for the delivery that confirmed it, and
// not past hookRecentFor; a suspended one never.
func TestRemovedBy(t *testing.T) {
	t.Parallel()

	now := time.Now()
	app := &Server{Now: func() time.Time { return now }}
	app.markRemoved("acme/app")
	if app.removedBy("acme/app", "k1") {
		t.Fatal("a mark no delivery confirmed is trusted")
	}
	app.confirmedBy("k1", []string{"acme/app", "acme/unmarked"})
	if !app.removedBy("ACME/app", "k1") {
		t.Fatal("the confirming delivery's own mark isn't trusted")
	}
	if app.removedBy("acme/app", "k2") || app.removedBy("acme/app", "") {
		t.Fatal("another delivery trusts the mark")
	}
	if app.removedBy("acme/unmarked", "k1") {
		t.Fatal("a repository never marked removed counts as removed")
	}
	now = now.Add(hookRecentFor)
	if app.removedBy("acme/app", "k1") {
		t.Fatal("a mark older than hookRecentFor is trusted")
	}
	now = now.Add(-hookRecentFor)
	app.markSuspended("acme/app")
	if app.removedBy("acme/app", "k1") {
		t.Fatal("a suspended mark is trusted")
	}
}

// droppedDB is orgReposDB with the database's dropped marks
// (DroppedRepoStore), shared by every server copy using it.
type droppedDB struct {
	*orgReposDB
	dmu     sync.Mutex
	dropped map[string]bool
	down    bool // ReposDropped fails
	asked   int
}

func newDroppedDB(taken ...string) *droppedDB {
	return &droppedDB{orgReposDB: newOrgReposDB(100, taken...), dropped: map[string]bool{}}
}

func (d *droppedDB) DropRepos(ctx context.Context, repos []string) error {
	if err := d.orgReposDB.DropRepos(ctx, repos); err != nil {
		return err
	}
	d.dmu.Lock()
	defer d.dmu.Unlock()
	for _, r := range repos {
		d.dropped[strings.ToLower(r)] = true
	}
	return nil
}

func (d *droppedDB) ReposDropped(_ context.Context, repos []string) (map[string]bool, error) {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	d.asked++
	if d.down {
		return nil, errors.New("database down")
	}
	out := map[string]bool{}
	for _, r := range repos {
		if k := strings.ToLower(r); d.dropped[k] {
			out[k] = true
		}
	}
	return out, nil
}

func (d *droppedDB) UndropRepos(_ context.Context, repos []string) error {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	for _, r := range repos {
		delete(d.dropped, strings.ToLower(r))
	}
	return nil
}

func (d *droppedDB) isDropped(repo string) bool {
	d.dmu.Lock()
	defer d.dmu.Unlock()
	return d.dropped[strings.ToLower(repo)]
}

// removalCopies is a fake GitHub whose answers each test sets, counting
// reads per repository, and a server copy maker sharing db.
type removalCopies struct {
	mu      sync.Mutex
	reads   map[string]int
	reached map[string]bool // the app reaches it
	broken  map[string]bool // reading it fails
	gh      *httptest.Server
}

func newRemovalCopies(t *testing.T) *removalCopies {
	rc := &removalCopies{reads: map[string]int{}, reached: map[string]bool{}, broken: map[string]bool{}}
	rc.gh = githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimPrefix(r.URL.Path, "/repos/")
		rc.mu.Lock()
		defer rc.mu.Unlock()
		rc.reads[repo]++
		switch {
		case rc.broken[repo]:
			http.Error(w, "boom", http.StatusBadGateway)
		case rc.reached[repo]:
			fmt.Fprintf(w, `{"id":9,"full_name":%q}`, repo)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(rc.gh.Close)
	return rc
}

func (rc *removalCopies) set(m map[string]bool, repo string, v bool) {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	m[repo] = v
}

func (rc *removalCopies) readsOf(repo string) int {
	rc.mu.Lock()
	defer rc.mu.Unlock()
	return rc.reads[repo]
}

// copy starts a server copy on store; its URL.
func (rc *removalCopies) copy(t *testing.T, store LauncherStore) (*Server, string) {
	client := &github.Client{BaseURL: rc.gh.URL, HTTP: githubtest.HTTP(rc.gh)}
	app, err := New(client, config.Default(), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	app.Launch.Store = store
	srv := serveApp(t, app)
	return app, srv.URL
}

// #1850 items 1 and 2: a removal the database marks dropped isn't read
// again on any copy, even one with no mark of its own; once the app is
// added back (on another copy), the copy that confirmed the removal reads
// it again on a redelivery, and GitHub's answer stands.
func TestWebhookRemovalDroppedOnAnyCopy(t *testing.T) {
	t.Parallel()

	rc := newRemovalCopies(t)
	db := newDroppedDB("acme/a", "acme/b", "acme/flaky")
	_, urlA := rc.copy(t, db)
	_, urlB := rc.copy(t, db)
	rc.set(rc.broken, "acme/flaky", true)

	removal := `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/a"},{"full_name":"acme/b"},{"full_name":"acme/flaky"}],"repositories_added":[]}`
	if code, _ := deliverBody(t, urlA, "installation_repositories", removal); code != http.StatusServiceUnavailable {
		t.Fatalf("one read failed: %d; want 503", code)
	}
	if !db.isDropped("acme/a") || !db.isDropped("acme/b") || db.isDropped("acme/flaky") {
		t.Fatalf("dropped marks: %v", db.dropped)
	}
	// Redelivered to copy B, which marked nothing: no read for those the
	// database says are dropped. Counted per delivery: a retried failing
	// read sends more requests.
	failedFlaky := rc.readsOf("acme/flaky")
	rc.set(rc.broken, "acme/flaky", false)
	if code, text := deliverBody(t, urlB, "installation_repositories", removal); code != http.StatusNoContent {
		t.Fatalf("redelivered to B: %d %q; want 204", code, text)
	}
	if rc.readsOf("acme/a") != 1 || rc.readsOf("acme/b") != 1 || rc.readsOf("acme/flaky") == failedFlaky {
		t.Fatalf("reads %v; want acme/a and acme/b read once and acme/flaky read again", rc.reads)
	}

	// The app is added back to acme/a, on copy B.
	rc.set(rc.reached, "acme/a", true)
	added := `{"action":"added","installation":{"id":5},"repositories_added":[{"full_name":"acme/a"}],"repositories_removed":[]}`
	if code, text := deliverBody(t, urlB, "installation_repositories", added); code != http.StatusNoContent {
		t.Fatalf("added back: %d %q; want 204", code, text)
	}
	if db.isDropped("acme/a") {
		t.Fatal("added back, still marked dropped")
	}
	// Copy A marked acme/a removed for this very delivery, but the
	// database no longer says dropped: it is read, and GitHub says the
	// app reaches it, so it stays.
	if _, err := db.TakeOnRepo(context.Background(), "acme/a", time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if code, text := deliverBody(t, urlA, "installation_repositories", removal); code != http.StatusNoContent {
		t.Fatalf("redelivered to A: %d %q; want 204", code, text)
	}
	if rc.readsOf("acme/a") != 3 || rc.readsOf("acme/b") != 1 {
		t.Fatalf("reads %v; want acme/a read again (and confirmed added), acme/b not", rc.reads)
	}
	if !db.has("acme/a") || db.isDropped("acme/a") {
		t.Fatal("acme/a dropped on a removal GitHub doesn't confirm")
	}
}

// #1850 item 1: when the database can't say which are dropped, a copy
// goes by its own marks, as before: this delivery's own confirmed
// removals aren't read again, another copy's are.
func TestWebhookRemovalDroppedLookupFails(t *testing.T) {
	t.Parallel()

	rc := newRemovalCopies(t)
	db := newDroppedDB("acme/a", "acme/flaky")
	_, urlA := rc.copy(t, db)
	_, urlB := rc.copy(t, db)
	rc.set(rc.broken, "acme/flaky", true)
	removal := `{"action":"removed","installation":{"id":5},"repositories_removed":[{"full_name":"acme/a"},{"full_name":"acme/flaky"}],"repositories_added":[]}`
	if code, _ := deliverBody(t, urlA, "installation_repositories", removal); code != http.StatusServiceUnavailable {
		t.Fatalf("one read failed: %d; want 503", code)
	}
	db.dmu.Lock()
	db.down = true
	db.dmu.Unlock()
	rc.set(rc.broken, "acme/flaky", false)
	if code, text := deliverBody(t, urlA, "installation_repositories", removal); code != http.StatusNoContent {
		t.Fatalf("redelivered to A: %d %q; want 204", code, text)
	}
	if rc.readsOf("acme/a") != 1 {
		t.Fatalf("reads %v; want acme/a read once (A's own mark)", rc.reads)
	}
	if code, text := deliverBody(t, urlB, "installation_repositories", removal); code != http.StatusNoContent {
		t.Fatalf("redelivered to B: %d %q; want 204", code, text)
	}
	if rc.readsOf("acme/a") != 2 {
		t.Fatalf("reads %v; want acme/a read by B", rc.reads)
	}
	if db.has("acme/a") || db.has("acme/flaky") {
		t.Fatal("still holding places")
	}
}

// #1850 review: with the database that keeps dropped marks set up but not
// connected, an add-back can't clear the mark, so it answers 503 and
// changes nothing, rather than 204 with the mark left to be trusted later.
func TestWebhookAddBackDroppedStoreDown(t *testing.T) {
	t.Parallel()

	rc := newRemovalCopies(t)
	db := newOrgReposDB(100)
	app, url := rc.copy(t, db)
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer = sealer
	app.SignIns = func() SignInStore { return nil } // not connected now
	rc.set(rc.reached, "acme/a", true)
	added := `{"action":"added","installation":{"id":5},"repositories_added":[{"full_name":"acme/a"}],"repositories_removed":[]}`
	if code, text := deliverBody(t, url, "installation_repositories", added); code != http.StatusServiceUnavailable {
		t.Fatalf("added back with the database down: %d %q; want 503", code, text)
	}
	if db.has("acme/a") {
		t.Fatal("taken on although the dropped mark couldn't be cleared")
	}
}
