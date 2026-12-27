package web

import (
	"context"
	"encoding/json"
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

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// fakeHost serves one open pull request on api/openapi.yaml and two ready
// issues, both opened by a member: one on the same file, one elsewhere.
func fakeHost(t testing.TB) *httptest.Server { return countingHost(t, nil) }

// countingHost is fakeHost that adds one to openPullReads (when not nil)
// for each read of the open pull requests, so a test can tell whether the
// router read them again. Each test passes its own counter.
func countingHost(t testing.TB, openPullReads *atomic.Int64) *httptest.Server {
	return githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch p := r.URL.Path; {
		case p == "/repos/acme/app":
			io.WriteString(w, `{"default_branch":"main"}`)
		case p == "/repos/acme/app/labels":
			io.WriteString(w, `[{"name":"docs"},{"name":"security"}]`)
		case p == "/repos/acme/app/issues":
			io.WriteString(w, `[{"number":5,"title":"API","body":"Paths: api/openapi.yaml","author_association":"MEMBER"},{"number":6,"title":"Web","body":"Paths: web/**","author_association":"MEMBER"}]`)
		case p == "/repos/acme/app/issues/5" || p == "/repos/acme/app/issues/6": // read again before it is handed out
			io.WriteString(w, `{"number":`+strings.TrimPrefix(p, "/repos/acme/app/issues/")+`,"state":"open","labels":[{"name":"agent-ready"},{"name":"ready"}]}`)
		case p == "/repos/acme/app/pulls" && r.URL.Query().Get("state") == "open":
			if openPullReads != nil {
				openPullReads.Add(1)
			}
			io.WriteString(w, `[{"number":2,"head":{"ref":"claude/x"},"user":{"login":"bot"}}]`)
		case p == "/repos/acme/app/pulls":
			io.WriteString(w, `[]`)
		case strings.HasSuffix(p, "/files"):
			io.WriteString(w, `[{"filename":"api/openapi.yaml"}]`)
		case p == "/repos/acme/app/actions/runs":
			io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
		default:
			http.NotFound(w, r)
		}
	}))
}

func apiServer(t *testing.T, token string) (*httptest.Server, func()) {
	t.Helper()
	srv, _, done := countingAPIServer(t, token, nil)
	return srv, done
}

// countingAPIServer is apiServer on countingHost(t, openPullReads), with the
// app, so a test can set up its router.
func countingAPIServer(t *testing.T, token string, openPullReads *atomic.Int64) (*httptest.Server, *Server, func()) {
	t.Helper()
	gh := countingHost(t, openPullReads)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.APIToken = token
	srv := serveApp(t, app)
	return srv, app, func() { srv.Close(); gh.Close() }
}

func post(t *testing.T, url, token, body string) (int, map[string]any) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, url, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestAPIOffWithoutToken(t *testing.T) {
	t.Parallel()

	srv, done := apiServer(t, "")
	defer done()
	code, out := post(t, srv.URL+"/api/v1/next", "", `{}`)
	if code != http.StatusServiceUnavailable || !strings.Contains(out["error"].(string), "MERGEPACE_API_TOKEN") {
		t.Fatalf("got %d %v", code, out)
	}
}

func TestAPIRejectsWrongToken(t *testing.T) {
	t.Parallel()

	srv, done := apiServer(t, "secret")
	defer done()
	if code, _ := post(t, srv.URL+"/api/v1/next", "nope", `{}`); code != http.StatusUnauthorized {
		t.Fatalf("got %d, want 401", code)
	}
}

// With the GitHub App, the shared MERGEPACE_API_TOKEN reaches every
// installed repository, so the server won't start with it unless
// MERGEPACE_ALLOW_SHARED_TOKEN=1 says so. Without the App it starts as
// before.
func TestCheckSharedToken(t *testing.T) {
	t.Parallel()

	for _, c := range []struct {
		token          string
		withApp, allow bool
		refused        bool
	}{
		{"", true, false, false},        // no server-wide access key
		{"secret", false, false, false}, // local or one repository
		{"secret", true, false, true},   // the App, not allowed
		{"secret", true, true, false},   // the App, allowed on purpose
	} {
		err := CheckSharedToken(c.token, c.withApp, c.allow)
		if (err != nil) != c.refused {
			t.Fatalf("CheckSharedToken(%q, app %v, allow %v) = %v, want refused %v", c.token, c.withApp, c.allow, err, c.refused)
		}
		if err != nil && (!strings.Contains(err.Error(), "MERGEPACE_TOKEN_KEY") || !strings.Contains(err.Error(), "MERGEPACE_ALLOW_SHARED_TOKEN=1")) {
			t.Fatalf("refusal doesn't say what to do: %v", err)
		}
	}
}

// Allowed on a GitHub App server, the server-wide access key still can't approve,
// and it must name the repository whose claims it lists. Without the App
// it works as before.
func TestSharedTokenOnAppServer(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	app.APIToken = "shared"
	approve := `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"0123456789abcdef0123456789abcdef01234567"}`

	// Without the App: as today.
	if code, body := call(t, "GET", srv.URL+"/api/v1/leases", "shared", ""); code != http.StatusOK {
		t.Fatalf("leases without repo, no App: %d %s", code, body)
	}
	if code, body := call(t, "POST", srv.URL+"/api/v1/approve", "shared", approve); code == http.StatusForbidden {
		t.Fatalf("approve with the server-wide access key, no App: %d %s", code, body)
	}

	app.App = &ghapp.App{ID: 1}
	code, body := call(t, "POST", srv.URL+"/api/v1/approve", "shared", approve)
	if code != http.StatusForbidden || !strings.Contains(body, "can't approve") || !strings.Contains(body, "Agents tab of acme/app") {
		t.Fatalf("approve with the server-wide access key on the App: %d %s", code, body)
	}
	if n := len(app.Approvals.For("acme/app", 42, "0123456789abcdef0123456789abcdef01234567")); n != 0 {
		t.Fatalf("%d approvals stored, want none", n)
	}
	code, body = call(t, "GET", srv.URL+"/api/v1/leases", "shared", "")
	if code != http.StatusUnprocessableEntity || !strings.Contains(body, "?repo=") {
		t.Fatalf("leases without repo on the App: %d %s", code, body)
	}
	if code, body := call(t, "GET", srv.URL+"/api/v1/leases?repo=acme/app", "shared", ""); code != http.StatusOK {
		t.Fatalf("leases with repo on the App: %d %s", code, body)
	}
	// The rest of the API still works with it, once allowed.
	if code, body := call(t, "POST", srv.URL+"/api/v1/next", "shared", `{"repo":"acme/app","agent":"b1"}`); code != http.StatusOK || !strings.Contains(body, "assigned") {
		t.Fatalf("next with the server-wide access key on the App: %d %s", code, body)
	}
}

// Without the GitHub App the server-wide access key approves: one stored approval.
func TestSharedTokenApprovesWithoutApp(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	app.AgentClaimed = func(context.Context, string, string) (bool, error) { return false, nil }
	body := `{"repo":"acme/app","pr":42,"agent":"reviewer","head":"abc123"}`
	if code, out := post(t, srv.URL+"/api/v1/approve", "tok", body); code != http.StatusOK {
		t.Fatalf("approve with the server-wide access key, no App: %d %v", code, out)
	}
	if n := len(app.Approvals.For("acme/app", 42, "abc123")); n != 1 {
		t.Fatalf("%d approvals stored, want 1", n)
	}
}

// #1067: only a review start of one pull request is told its tasks, so a
// builder start (start_info, offers) needs no read of the pull requests;
// when they can't be read the answer leaves them out (the worker fails
// closed), and a pull request that closes none gets an empty list.
func TestReviewTasks(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	ctx := context.Background()
	review := launcher.Start{ID: "s-00000000e1", Repo: "acme/app", Role: launcher.RoleReviewer, PR: 2}
	if got := app.reviewTasks(ctx, review); got == nil || len(*got) != 0 {
		t.Fatalf("review start of a pull request that closes nothing: %v", got)
	}
	// #1073: a pull request missing from the open list (opened after it was
	// built) is unknown, not "closes no task".
	missing := review
	missing.PR = 5
	if got := app.reviewTasks(ctx, missing); got != nil {
		t.Fatalf("review start of a pull request missing from the list: %v", *got)
	}
	for name, st := range map[string]launcher.Start{
		"builder start":     {ID: "s-00000000e2", Repo: "acme/app", Role: launcher.RoleBuilder, PR: 5, Rule: "changes"},
		"review of no pull": {ID: "s-00000000e3", Repo: "acme/app", Role: launcher.RoleReviewer},
	} {
		if got := app.reviewTasks(ctx, st); got != nil {
			t.Errorf("%s: %v", name, *got)
		}
	}
	app.Router = nil
	if got := app.reviewTasks(ctx, review); got != nil {
		t.Fatalf("pull requests that can't be read: %v", *got)
	}
}

// Tasks aren't handed out through the API while the repository's ID can't
// be read: neither its saved settings nor the defaults may be used.
func TestAPINoTaskWhileRepoIDUnknown(t *testing.T) {
	t.Parallel()

	srv, app, _ := mergeSite(t)
	h := &repoIDHost{}
	withRepoIDs(app, h)
	routeByRepoID(app)
	for _, c := range []struct{ path, body string }{
		{"/api/v1/next", `{"repo":"acme/app","agent":"b1"}`},
		{"/api/v1/claim", `{"repo":"acme/app","agent":"b1","task":"#5","paths":["a.go"]}`},
	} {
		code, out := post(t, srv.URL+c.path, "tok", c.body)
		if code != http.StatusServiceUnavailable || out["error"] != settings.ErrRepoIDUnknown.Error() {
			t.Fatalf("%s: %d %v", c.path, code, out)
		}
	}
	if n := len(app.Router.Leases.Active("acme/app", time.Now())); n != 0 {
		t.Fatalf("%d claims made while the ID was unknown", n)
	}
}

// routeByRepoID wires the router's settings by repository ID as runServe
// does (routerConfig in cmd/mergepace): the settings of the repository
// with the current ID, the defaults for a replaced one or while the ID
// can't be read.
func routeByRepoID(app *Server) {
	app.Router.ConfigFor = func(repo string) (config.Config, error) {
		c, err := app.configChecked(context.Background(), repo)
		if settingsStop(err) {
			return config.Config{}, err
		}
		return c, nil
	}
}

// While the repository's ID can't be read, the board is still shown (GET
// /api/v1/status), and next and claim say why they hand out nothing (503
// with Retry-After and the reason), not that Mergepace lacks access.
func TestAPIWhileRepoIDUnknown(t *testing.T) {
	t.Parallel()

	srv, app, done := countingAPIServer(t, "secret", nil)
	defer done()
	app.Router.ConfigFor = func(string) (config.Config, error) { return config.Config{}, settings.ErrRepoIDUnknown }
	code, body := call(t, "GET", srv.URL+"/api/v1/status?repo=acme/app", "secret", "")
	if code != http.StatusOK || !strings.Contains(body, `"repo": "acme/app"`) {
		t.Fatalf("status: %d %s, want the board", code, body)
	}
	for path, body := range map[string]string{
		"/api/v1/next":  `{"repo":"acme/app","agent":"builder-1"}`,
		"/api/v1/claim": `{"repo":"acme/app","agent":"builder-1","task":"#6","paths":["web/index.html"]}`,
	} {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer secret")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out map[string]any
		json.NewDecoder(resp.Body).Decode(&out)
		resp.Body.Close()
		if resp.StatusCode != http.StatusServiceUnavailable || resp.Header.Get("Retry-After") == "" || out["error"] != settings.ErrRepoIDUnknown.Error() {
			t.Errorf("%s: %d %v (Retry-After %q), want 503 with the reason", path, resp.StatusCode, out, resp.Header.Get("Retry-After"))
		}
	}
}

// #1630: with sign-in on, a key with no maker (made while sign-in was off)
// is refused on every call, worker keys too; a CI job's start key (no maker
// by design) isn't. With sign-in off nothing changes.
func TestKeyMadeBeforeSignInRefusedWithSignIn(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	now := time.Now()
	nobody, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "", now))
	octo, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", now))
	worker, _, _ := listed(t, app)(app.Tokens.MakeWorker([]string{"acme/app"}, agenttoken.RoleBuilder, "", 0, now))
	ci, _, _ := listed(t, app)(app.Tokens.MakeCIStart(agenttoken.Repo{Name: "acme/app", Host: "github.com", ID: "4242"}, "l-ci1", "s-00000000c1", agenttoken.RoleBuilder, "", now))
	next := func(tok string) (int, string) {
		return call(t, "POST", srv.URL+"/api/v1/next", tok, `{"repo":"acme/app","agent":"b1"}`)
	}
	notifications := func(tok string) (int, string) {
		return call(t, "GET", srv.URL+"/api/v1/notifications", tok, "")
	}

	// Sign-in off: the key with no maker works as before.
	if code, body := next(nobody); code != http.StatusOK {
		t.Fatalf("no maker, sign-in off: %d %s", code, body)
	}
	if code, body := notifications(worker); strings.Contains(body, "before sign-in") {
		t.Fatalf("worker key with no maker, sign-in off: %d %s", code, body)
	}

	// Sign-in on: refused with what to do next.
	app.Auth = &auth.Sessions{}
	want := "This access key was made before sign-in was turned on. Make a new one on the repository's Agents tab."
	if code, body := next(nobody); code != http.StatusUnauthorized || !strings.Contains(body, want) {
		t.Fatalf("no maker, sign-in on: %d %s", code, body)
	}
	if code, body := notifications(worker); code != http.StatusUnauthorized || !strings.Contains(body, want) {
		t.Fatalf("worker key with no maker, sign-in on: %d %s", code, body)
	}
	// A key with a maker still works; a CI start key isn't refused for
	// having no maker.
	if code, body := next(octo); code != http.StatusOK {
		t.Fatalf("key with a maker, sign-in on: %d %s", code, body)
	}
	if _, body := next(ci); strings.Contains(body, "before sign-in") {
		t.Fatalf("CI start key, sign-in on: %s", body)
	}
}

// #1821: someone held for too many refused changes is told so, with when to
// try again, on "CI is fixed"; a failed lookup still says GitHub couldn't
// be asked. Both are refused.
func TestCIFixedRefusedTooOften(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	press := func() (int, string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/ci-fixed", nil)
		req.Header.Set("Origin", srv.URL)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	at := holdForRefusals(app, "octo", 1)
	want := (&refusedTooOften{login: "octo", until: at.Add(refusedWindow)}).Msg()
	if code, body := press(); code == http.StatusSeeOther || !strings.Contains(body, want) || strings.Contains(body, "check your access with GitHub") {
		t.Fatalf("held: %d %q, want %q", code, body, want)
	}
	forgetPerms(app)
	h.mu.Lock()
	h.octo = "outage"
	h.mu.Unlock()
	if code, body := press(); code == http.StatusSeeOther || !strings.Contains(body, "check your access with GitHub") || strings.Contains(body, "Too many changes") {
		t.Fatalf("outage: %d %q", code, body)
	}
	if got := stallEvents(app, events.CIFixed); len(got) != 0 {
		t.Fatalf("a refused press was recorded: %+v", got)
	}
}

// workerStartHost is a dispatch host for a planner worker key that makes
// its own starts: peek asks the work check, startKey asks for a start key
// sending rule and task (none when rule is "") and gives the start
// recorded for it, if any.
type workerStartHost struct {
	t     *testing.T
	h     *dispatchHost
	db    *fakeLaunchers
	srv   *httptest.Server
	token string
}

func newWorkerStartHost(t *testing.T, h *dispatchHost, db *fakeLaunchers, role string) *workerStartHost {
	t.Helper()
	h.app.Tokens, _ = agenttoken.NewSigner(testKey)
	srv := serveApp(t, h.app)
	tok, c, _ := h.app.Tokens.MakeWorker([]string{"acme/app"}, role, "", 0, h.app.Now())
	h.app.Issued.Add(c, h.app.Now())
	return &workerStartHost{t: t, h: h, db: db, srv: srv, token: tok}
}

func (w *workerStartHost) peek() map[string]any {
	w.t.Helper()
	st, out := post(w.t, w.srv.URL+"/api/v1/work/peek", w.token, `{"repo":"acme/app","tier":"standard"}`)
	if st != http.StatusOK {
		w.t.Fatalf("peek: %d %v", st, out)
	}
	return out
}

func (w *workerStartHost) startKey(rule, task string) (launcher.Start, bool) {
	w.t.Helper()
	body := `{"repo":"acme/app","tier":"standard"}`
	if rule != "" {
		body = fmt.Sprintf(`{"repo":"acme/app","tier":"standard","rule":%q,"task":%q}`, rule, task)
	}
	st, out := post(w.t, w.srv.URL+"/api/v1/work/start-key", w.token, body)
	if st != http.StatusOK || out["token"] == nil {
		w.t.Fatalf("start key: %d %v", st, out)
	}
	w.db.mu.Lock()
	defer w.db.mu.Unlock()
	for _, s := range w.db.starts {
		if s.ID == out["start_id"] {
			return s, true
		}
	}
	return launcher.Start{}, false
}

// end marks every start called in and ended, as a run that finished.
func (w *workerStartHost) end() {
	w.db.mu.Lock()
	defer w.db.mu.Unlock()
	for i := range w.db.starts {
		w.db.starts[i].CalledIn, w.db.starts[i].Ended = dispatchNow, dispatchNow
	}
}

// meetingHold is how long a held AddStart waits for a second one: a safety
// net for the case where the two calls can't meet because the server keeps
// deciding and recording together (the fixed behaviour).
const meetingHold = 5 * time.Second // real time on purpose: only a safety net, a run that needs it has failed

// meetingStarts, once armed, holds each AddStart call until a second one
// arrives (or a short wait passes): two start-key calls that both decided
// before either recorded meet there, unless something keeps deciding and
// recording apart.
type meetingStarts struct {
	*followUpPullsFake
	mu      sync.Mutex
	armed   bool
	arrived int
	met     chan struct{}
}

func (m *meetingStarts) AddStart(ctx context.Context, st launcher.Start) error {
	m.mu.Lock()
	armed := m.armed
	if armed {
		if m.arrived++; m.arrived == 2 {
			close(m.met)
		}
	}
	m.mu.Unlock()
	if armed {
		select {
		case <-m.met:
		case <-time.After(meetingHold):
		}
	}
	return m.followUpPullsFake.AddStart(ctx, st)
}

// gateTransport holds the first read of the question label's issues until
// release is closed, after saying so on started.
type gateTransport struct {
	next    http.RoundTripper
	once    sync.Once
	started chan struct{}
	release chan struct{}
}

func (g *gateTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/repos/acme/app/issues" && r.URL.Query().Get("labels") == "needs-answer" {
		first := false
		g.once.Do(func() { first = true })
		if first {
			close(g.started)
			<-g.release
		}
	}
	return g.next.RoundTrip(r)
}

// quietUsage holds every hand-out for quiet hours until an hour from now.
type quietUsage struct{}

// launchersDownDB is a startsDB whose launchers can't be read.
type launchersDownDB struct{ *startsDB }

func (launchersDownDB) RepoLaunchers(context.Context, string) ([]launcher.Launcher, error) {
	return nil, errors.New("database down")
}

// usersHost is a code host that answers /users/octo with status and body,
// telling remaining of 5000 calls left this hour.
func usersHost(t *testing.T, status int, body string, remaining int) *github.Client {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", fmt.Sprint(remaining))
		w.Header().Set("X-RateLimit-Reset", fmt.Sprint(time.Now().Add(30*time.Minute).Unix()))
		if r.URL.Path != "/users/octo" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(status)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

// With script (#2983): "CI is fixed" answers with the live cards only: the
// press is recorded and the cards show again, or a refusal is said above
// them (200, nothing recorded). Without script it redirects (TestCIFixedButton).
func TestCIFixedAnswersTheLiveCards(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	clock := &firstClock{}
	app.Now = clock.now
	press := func() string {
		t.Helper()
		code, hdr, body := postHX(t, c, srv.URL, "/r/acme/app/ci-fixed", nil)
		if code != http.StatusOK || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("answer %d, Cache-Control %q:\n%s", code, hdr.Get("Cache-Control"), body)
		}
		if strings.Contains(body, "<html") || strings.Contains(body, `class="tabs"`) || !strings.Contains(body, `id="waiting-title"`) {
			t.Fatalf("not the live cards alone:\n%s", body)
		}
		return body
	}
	h.mu.Lock()
	h.octo = "read"
	h.mu.Unlock()
	if body := press(); !strings.Contains(body, "Only people with write access to acme/app can say its CI is fixed") || len(stallEvents(app, events.CIFixed)) != 0 {
		t.Fatalf("read access:\n%s", body)
	}
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	clock.add(time.Minute) // a refusal is kept for a minute (#1643)
	if body := press(); strings.Contains(body, "error-card") || len(stallEvents(app, events.CIFixed)) != 1 {
		t.Fatalf("write access: %d recorded\n%s", len(stallEvents(app, events.CIFixed)), body)
	}
}

// A body whose field has the wrong kind of value says which field and its
// shape, not only that the body must be JSON.
func TestReadReqNamesTheWrongField(t *testing.T) {
	t.Parallel()

	for body, want := range map[string]string{
		`{"checks":"bad"}`: `must be a list of checks`,
		`{"pr":"7"}`:       `must be a whole number; it is text`,
		`nope`:             "The request body must be JSON.",
	} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodPost, "/api/v1/checks", strings.NewReader(body))
		if _, ok := readReq(w, r); ok || w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), want) {
			t.Errorf("%s: %d %s, want %q", body, w.Code, w.Body.String(), want)
		}
	}
}
