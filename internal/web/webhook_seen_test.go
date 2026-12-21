package web

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/store"
)

// stamp is t as a webhook payload writes times.
func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

// reachHost is a code host client whose repositories answer when reached
// says the app reaches them, and 404 otherwise.
func reachHost(t *testing.T, reached func(repo string) bool) *github.Client {
	t.Helper()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) == 3 && parts[0] == "repos" && reached(parts[1]+"/"+parts[2]) {
			fmt.Fprintf(w, `{"id":99,"full_name":%q,"default_branch":"main"}`, parts[1]+"/"+parts[2])
			return
		}
		http.NotFound(w, r)
	}))
	t.Cleanup(gh.Close)
	return &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
}

// seenLaunchers is the launcher store with the database's list of webhook
// deliveries claimed and handled (store.DB.ClaimWebhookSeen); down makes it
// fail.
type seenLaunchers struct {
	*fakeLaunchers
	smu     sync.Mutex
	keys    map[string]time.Time // claims
	handled map[string]time.Time
	down    bool
	reads   int
}

func newSeenLaunchers() *seenLaunchers {
	return &seenLaunchers{fakeLaunchers: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, keys: map[string]time.Time{}, handled: map[string]time.Time{}}
}

func (s *seenLaunchers) ClaimWebhookSeen(_ context.Context, key string, now time.Time) (bool, error) {
	s.smu.Lock()
	defer s.smu.Unlock()
	s.reads++
	if s.down {
		return false, errors.New("database down")
	}
	if at, ok := s.handled[key]; ok && now.Sub(at) < store.KeepWebhookSeen {
		return false, nil
	}
	if at, ok := s.keys[key]; ok && now.Sub(at) < store.WebhookClaimFor {
		return false, nil
	}
	s.keys[key] = now
	return true, nil
}

func (s *seenLaunchers) DoneWebhookSeen(_ context.Context, key string, now time.Time) error {
	s.smu.Lock()
	defer s.smu.Unlock()
	if s.down {
		return errors.New("database down")
	}
	s.handled[key] = now
	return nil
}

func (s *seenLaunchers) ForgetWebhookSeen(_ context.Context, key string, now time.Time) error {
	s.smu.Lock()
	defer s.smu.Unlock()
	if s.down {
		return errors.New("database down")
	}
	if s.keys[key].Equal(now) {
		delete(s.keys, key)
	}
	return nil
}

func (s *seenLaunchers) setDown(down bool) {
	s.smu.Lock()
	defer s.smu.Unlock()
	s.down = down
}

// deliverBody sends a signed delivery with its own new delivery ID and
// returns the status and the answer's text.
func deliverBody(t *testing.T, url, event, body string) (int, string) {
	t.Helper()
	code, text, err := deliverRaw(url, event, body)
	if err != nil {
		t.Fatal(err)
	}
	return code, text
}

// deliverRaw is deliverBody without a test, for another goroutine (where
// t.Fatal doesn't stop the test): the error is the caller's to report.
func deliverRaw(url, event, body string) (int, string, error) {
	req, _ := http.NewRequest(http.MethodPost, url+"/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", event)
	req.Header.Set("X-GitHub-Delivery", fmt.Sprintf("d-%d", deliveryIDs.Add(1)))
	req.Header.Set("X-Hub-Signature-256", sign("s3cret", body))
	resp, err := webhookClient.Do(req)
	if err != nil {
		return 0, "", err
	}
	defer resp.Body.Close()
	text, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, strings.TrimSpace(string(text)), nil
}

// #1648: the same signed "issue closed" body sent again, with a new
// delivery ID, releases nothing; nor does one sent under another event,
// or one too old to act on.
func TestWebhookReplayReleasesNothing(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	grant := func() {
		app.Router.Leases.Grant("acme/app", "a1", "#7", []string{"p/**"}, time.Hour, time.Now())
	}
	held := func() bool {
		for _, l := range app.Router.Leases.AllActive(time.Now()) {
			if l.Task == "#7" {
				return true
			}
		}
		return false
	}
	grant()
	closed := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"state_reason":"completed","updated_at":"` + stamp(now) + `"}}`
	if code, _ := deliverBody(t, srv.URL, "issues", closed); code != http.StatusNoContent || held() {
		t.Fatalf("first delivery: %d, held %v; want 204 and released", code, held())
	}
	grant()
	if code, text := deliverBody(t, srv.URL, "issues", closed); code != http.StatusOK || text != "Already handled." || !held() {
		t.Fatalf("sent again: %d %q, held %v; want 200 Already handled. and still held", code, text, held())
	}

	// An issue_comment deleted body sent as issues: refused, nothing done.
	comment := `{"action":"deleted","repository":{"full_name":"acme/app"},"issue":{"number":7,"updated_at":"` + stamp(now) + `"},"comment":{"id":3}}`
	if code, _ := deliverBody(t, srv.URL, "issues", comment); code != http.StatusBadRequest || !held() {
		t.Fatalf("a comment body as issues: %d, held %v; want 400 and still held", code, held())
	}
	// A pull_request_review body sent as pull_request closed: refused.
	review := `{"action":"closed","repository":{"full_name":"acme/app"},"pull_request":{"number":12,"merged":true,"closed_at":"` + stamp(now) + `","head":{"ref":"claude/x","repo":{"full_name":"acme/app"}}},"review":{"state":"approved"}}`
	if code, _ := deliverBody(t, srv.URL, "pull_request", review); code != http.StatusBadRequest {
		t.Fatalf("a review body as pull_request: %d; want 400", code)
	}

	// Too old, or with no time: nothing changes.
	// #1808: a time more than hookAheadMax ahead is made up: too old too.
	for _, at := range []string{`,"updated_at":"` + stamp(now.Add(-hookRecentFor-time.Hour)) + `"`, ``, `,"updated_at":"yesterday"`,
		`,"updated_at":"` + stamp(now.Add(hookAheadMax+time.Hour)) + `"`} {
		old := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7` + at + `}}`
		if code, text := deliverBody(t, srv.URL, "issues", old); code != http.StatusOK || text != "Too old to act on; nothing changed." || !held() {
			t.Fatalf("old delivery %q: %d %q, held %v", at, code, text, held())
		}
	}
	app.Router.Leases.Grant("acme/app", "a2", "claude/x", []string{"q/**"}, time.Hour, time.Now())
	oldPR := `{"action":"closed","repository":{"full_name":"acme/app"},"pull_request":{"number":12,"merged":true,"closed_at":"` + stamp(now.Add(-hookRecentFor-time.Hour)) + `","head":{"ref":"claude/x","repo":{"full_name":"acme/app"}}}}`
	if code, _ := deliverBody(t, srv.URL, "pull_request", oldPR); code != http.StatusOK {
		t.Fatalf("old pull request closed: %d; want 200", code)
	}
	for _, l := range app.Router.Leases.AllActive(time.Now()) {
		if l.Task == "claude/x" {
			return
		}
	}
	t.Fatal("an old pull request closed delivery released its branch's claim")
}

// #1648: while the database can't say whether a delivery was handled, it
// changes nothing (503); once it can, the same delivery works, and two
// server copies share the list.
func TestWebhookSeenAcrossCopies(t *testing.T) {
	t.Parallel()

	db := newSeenLaunchers()
	app1, srv1 := boardServer(t)
	app2, srv2 := boardServer(t)
	app1.Launch.Store, app2.Launch.Store = db, db
	now := time.Now()
	held := func(app *Server) bool {
		for _, l := range app.Router.Leases.AllActive(time.Now()) {
			if l.Task == "#7" {
				return true
			}
		}
		return false
	}
	app1.Router.Leases.Grant("acme/app", "a1", "#7", []string{"p/**"}, time.Hour, now)
	app2.Router.Leases.Grant("acme/app", "a1", "#7", []string{"p/**"}, time.Hour, now)
	closed := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"updated_at":"` + stamp(now) + `"}}`

	db.setDown(true)
	if code, _ := deliverBody(t, srv1.URL, "issues", closed); code != http.StatusServiceUnavailable || !held(app1) {
		t.Fatalf("database down: %d, held %v; want 503 and still held", code, held(app1))
	}
	db.setDown(false)
	// Not remembered as handled: GitHub's Redeliver works.
	if code, _ := deliverBody(t, srv1.URL, "issues", closed); code != http.StatusNoContent || held(app1) {
		t.Fatalf("redelivered: %d, held %v; want 204 and released", code, held(app1))
	}
	// The other copy has it in the shared list.
	if code, text := deliverBody(t, srv2.URL, "issues", closed); code != http.StatusOK || text != "Already handled." || !held(app2) {
		t.Fatalf("other copy: %d %q, held %v; want 200 Already handled. and still held", code, text, held(app2))
	}
	// A delivery that changes nothing isn't looked up.
	db.smu.Lock()
	reads := db.reads
	db.smu.Unlock()
	opened := `{"action":"opened","repository":{"full_name":"acme/app"},"issue":{"number":8}}`
	if code, _ := deliverBody(t, srv2.URL, "issues", opened); code != http.StatusNoContent {
		t.Fatalf("issue opened: %d", code)
	}
	db.smu.Lock()
	defer db.smu.Unlock()
	if db.reads != reads {
		t.Fatal("a delivery that changes nothing read the list of deliveries handled")
	}
}

// #1648: an old "installation deleted" body frees nothing while GitHub
// says the app still reaches its repositories; once GitHub says it
// doesn't, it does. A failed read changes nothing (503).
func TestWebhookRemovalConfirmedWithGitHub(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	gone, broken := false, false
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case broken:
			http.Error(w, "boom", http.StatusBadGateway)
		case gone:
			http.NotFound(w, r)
		default:
			io.WriteString(w, `{"id":5,"full_name":"acme/app"}`)
		}
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.WebhookSecret = "s3cret"
	srv := serveApp(t, app)
	removed := func() bool { _, ok := app.removedAt("acme/app"); return ok }
	set := func(g, b bool) { mu.Lock(); gone, broken = g, b; mu.Unlock() }

	body := `{"action":"deleted","installation":{"id":5},"repositories":[{"full_name":"acme/app"}]}`
	if code, text := deliverBody(t, srv.URL, "installation", body); code != http.StatusOK || removed() {
		t.Fatalf("app still installed: %d %q, removed %v; want 200 and not removed", code, text, removed())
	}
	set(false, true)
	if code, _ := deliverBody(t, srv.URL, "installation", body); code != http.StatusServiceUnavailable || removed() {
		t.Fatalf("GitHub unreachable: %d, removed %v; want 503 and not removed", code, removed())
	}
	set(true, false)
	if code, _ := deliverBody(t, srv.URL, "installation", body); code != http.StatusNoContent || !removed() {
		t.Fatalf("app removed: %d, removed %v; want 204 and removed", code, removed())
	}
	// Added back: applied only once GitHub confirms the app reaches it.
	back := `{"action":"added","installation":{"id":5},"repositories_added":[{"full_name":"acme/app"}]}`
	if code, _ := deliverBody(t, srv.URL, "installation_repositories", back); code != http.StatusOK || !removed() {
		t.Fatalf("added, GitHub says not reached: %d, removed %v; want 200 and still removed", code, removed())
	}
	set(false, false)
	if code, _ := deliverBody(t, srv.URL, "installation_repositories", back); code != http.StatusNoContent || removed() {
		t.Fatalf("added: %d, removed %v; want 204 and not removed", code, removed())
	}
	// A suspend acts only while its own time is recent.
	old := `{"action":"suspend","installation":{"id":5,"suspended_at":"` + stamp(time.Now().Add(-hookRecentFor-time.Hour)) + `"},"repositories":[{"full_name":"acme/app"}]}`
	if code, _ := deliverBody(t, srv.URL, "installation", old); code != http.StatusOK || removed() {
		t.Fatalf("old suspend: %d, removed %v; want 200 and not marked", code, removed())
	}
	// installation_repositories with installation's own list: refused.
	odd := `{"action":"removed","installation":{"id":5},"repositories":[{"full_name":"acme/app"}]}`
	if code, _ := deliverBody(t, srv.URL, "installation_repositories", odd); code != http.StatusBadRequest {
		t.Fatalf("installation body as installation_repositories: %d; want 400", code)
	}
}

// #1648: an installation delivery drops the app's cached token even when
// it acts on nothing else (too old, or already handled). Checked with the
// token for one repository (RepoToken), the one requests use (#1819).
func TestWebhookInstallationAlwaysForgetsTokens(t *testing.T) {
	t.Parallel()

	var minted atomic.Int32
	host := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/acme/app/installation" {
			fmt.Fprint(w, `{"id":5}`)
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/app/installations/5/access_tokens" {
			minted.Add(1)
			fmt.Fprintf(w, `{"token":"t","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
			return
		}
		http.NotFound(w, r)
	}))
	defer host.Close()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	app, srv := boardServer(t)
	app.App = ghapp.New(5, key, host.URL)
	token := func() int32 {
		t.Helper()
		if _, err := app.App.RepoToken(context.Background(), "acme", "app"); err != nil {
			t.Fatal(err)
		}
		return minted.Load()
	}
	if token() != 1 || token() != 1 {
		t.Fatalf("minted %d tokens; want 1, then cached", minted.Load())
	}
	old := `{"action":"suspend","installation":{"id":5,"suspended_at":"` + stamp(time.Now().Add(-hookRecentFor-time.Hour)) + `"},"repositories":[{"full_name":"acme/app"}]}`
	if code, text := deliverBody(t, srv.URL, "installation", old); code != http.StatusOK || text != "Too old to act on; nothing changed." {
		t.Fatalf("old suspend: %d %q", code, text)
	}
	if got := token(); got != 2 {
		t.Fatalf("after a too-old delivery minted %d tokens; want 2 (cache dropped)", got)
	}
	again := `{"action":"suspend","installation":{"id":5,"suspended_at":"` + stamp(time.Now()) + `"},"repositories":[{"full_name":"acme/app"}]}`
	app.hooksSeen().note(webhookKey("installation", []byte(again)), time.Now())
	if code, text := deliverBody(t, srv.URL, "installation", again); code != http.StatusOK || text != "Already handled." {
		t.Fatalf("repeated delivery: %d %q", code, text)
	}
	if got := token(); got != 3 {
		t.Fatalf("after a repeated delivery minted %d tokens; want 3 (cache dropped)", got)
	}
}

// #1648: every 503 a state-changing delivery gets says when to try again.
func TestWebhookRetryAfterOnEveryFailure(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	if err := app.Router.Leases.UseBackend(downLeases{}, time.Now()); err != nil {
		t.Fatal(err)
	}
	body := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"updated_at":"` + stamp(time.Now()) + `"}}`
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/webhooks/github", strings.NewReader(body))
	req.Header.Set("X-GitHub-Event", "issues")
	req.Header.Set("X-GitHub-Delivery", "d-retry")
	req.Header.Set("X-Hub-Signature-256", sign("s3cret", body))
	resp, err := webhookClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" {
		t.Fatalf("release failed: %d, Retry-After %q; want 503 with Retry-After", resp.StatusCode, resp.Header.Get("Retry-After"))
	}
}

// downLeases is a claims database that can't be reached.
type downLeases struct{}

func (downLeases) Change(context.Context, string, func([]lease.Lease) (lease.Changes, error)) error {
	return errors.New("database down")
}

func (downLeases) Active(context.Context, string, time.Time) ([]lease.Lease, error) {
	return nil, errors.New("database down")
}

func (downLeases) Get(context.Context, string) (lease.Lease, bool, error) {
	return lease.Lease{}, false, errors.New("database down")
}

func (downLeases) Expire(context.Context, time.Time) ([]lease.Lease, error) {
	return nil, errors.New("database down")
}

// #1648: the in-memory list of deliveries handled is bounded and forgets
// after hookSeenKept.
func TestSeenHooksBounded(t *testing.T) {
	t.Parallel()

	var h seenHooks
	now := time.Now()
	for i := range hookSeenMax + 1 {
		h.note(fmt.Sprint(i), now)
	}
	if len(h.at) != hookSeenMax || h.has("0", now) || !h.has("1", now) || !h.has(fmt.Sprint(hookSeenMax), now) {
		t.Fatalf("%d kept; the oldest should go first", len(h.at))
	}
	if h.has("1", now.Add(hookSeenKept+time.Minute)) {
		t.Fatal("a delivery older than hookSeenKept is still seen")
	}
}

// failingDone fails DoneWebhookSeen its first fails calls.
type failingDone struct {
	*seenLaunchers
	mu           sync.Mutex
	fails, calls int
}

func (f *failingDone) DoneWebhookSeen(ctx context.Context, key string, now time.Time) error {
	f.mu.Lock()
	f.calls++
	fail := f.calls <= f.fails
	f.mu.Unlock()
	if fail {
		return errors.New("database down")
	}
	return f.seenLaunchers.DoneWebhookSeen(ctx, key, now)
}

// #1830 item 3: marking a delivery handled is tried again a few times
// before giving up.
func TestWebhookDoneRetried(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		fails, calls int
		saved        bool
	}{
		{fails: 0, calls: 1, saved: true},
		{fails: doneTries - 1, calls: doneTries, saved: true},
		{fails: doneTries + 5, calls: doneTries, saved: false},
	} {
		db := &failingDone{seenLaunchers: newSeenLaunchers(), fails: tc.fails}
		app, srv := boardServer(t)
		app.Launch.Store = db
		closed := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"updated_at":"` + stamp(time.Now()) + `"}}`
		if code, text := deliverBody(t, srv.URL, "issues", closed); code != http.StatusNoContent {
			t.Fatalf("fails %d: %d %q; want 204", tc.fails, code, text)
		}
		app.waitDone()
		db.mu.Lock()
		calls := db.calls
		db.mu.Unlock()
		db.smu.Lock()
		saved := len(db.handled) == 1
		db.smu.Unlock()
		if calls != tc.calls || saved != tc.saved {
			t.Errorf("fails %d: %d tries, saved %v; want %d, %v", tc.fails, calls, saved, tc.calls, tc.saved)
		}
	}
}

// waitDone waits for the handled marks being saved in the background.
func (s *Server) waitDone() { s.doneMarks().wg.Wait() }

// slowDone holds DoneWebhookSeen until release is closed.
type slowDone struct {
	*seenLaunchers
	release chan struct{}
}

func (d slowDone) DoneWebhookSeen(ctx context.Context, key string, now time.Time) error {
	<-d.release
	return d.seenLaunchers.DoneWebhookSeen(ctx, key, now)
}

// #1850 item 3: a slow database doesn't hold up a delivery's answer; the
// mark is saved once it answers. After shutdown starts, no try waits.
func TestWebhookDoneInBackground(t *testing.T) {
	t.Parallel()

	db := slowDone{seenLaunchers: newSeenLaunchers(), release: make(chan struct{})}
	// The database answers at the latest when the test ends, so nothing
	// waits on it past a failure (#2074).
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(db.release) }) }
	t.Cleanup(release)
	app, srv := boardServer(t)
	app.Launch.Store = db
	closed := `{"action":"closed","repository":{"full_name":"acme/app"},"issue":{"number":7,"updated_at":"` + stamp(time.Now()) + `"}}`
	// The delivery runs on another goroutine: its error comes back on the
	// channel, since t.Fatal there wouldn't stop the test.
	type answer struct {
		code int
		err  error
	}
	answered := make(chan answer, 1)
	go func() {
		code, _, err := deliverRaw(srv.URL, "issues", closed)
		answered <- answer{code, err}
	}()
	select {
	case a := <-answered:
		if a.err != nil {
			t.Fatalf("delivering: %v", a.err)
		}
		if a.code != http.StatusNoContent {
			t.Fatalf("answer %d; want 204", a.code)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the delivery waited for the database")
	}
	release()
	app.waitDone()
	db.smu.Lock()
	saved := len(db.handled)
	db.smu.Unlock()
	if saved != 1 {
		t.Fatalf("%d marks saved; want 1", saved)
	}

	// Shutting down: one try, no waits for more.
	down := &failingDone{seenLaunchers: newSeenLaunchers(), fails: 100}
	app2, srv2 := boardServer(t)
	app2.Launch.Store = down
	app2.StopWaits()
	if code, _ := deliverBody(t, srv2.URL, "issues", closed); code != http.StatusNoContent {
		t.Fatalf("shutting down: %d; want 204", code)
	}
	app2.waitDone()
	down.mu.Lock()
	defer down.mu.Unlock()
	if down.calls != 1 {
		t.Fatalf("shutting down: %d tries; want 1", down.calls)
	}
}
