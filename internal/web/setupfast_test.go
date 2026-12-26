package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// The other tests' Setup views wait for their live reads, as before
// #3344; the tests here set their own clock (setupParts.after).
func init() { setupQuickWait = time.Minute }

// waitedAlready is a fake clock whose wait has already ended: a view
// shows what it has without waiting at all.
func waitedAlready(time.Duration) <-chan time.Time {
	c := make(chan time.Time, 1)
	c <- time.Time{}
	return c
}

// heldSetupSite is setupSite (a signed-in admin) whose code host (the
// GitHub client and the GitHub App) doesn't answer while held, until
// release or the test ends: a code host slower than any page should wait
// for.
type heldSetupSite struct {
	srv     *httptest.Server
	app     *Server
	browser *http.Client
	mu      sync.Mutex
	held    chan struct{} // nil: answering
}

func newHeldSetupSite(t *testing.T, f *refreshingSetup) *heldSetupSite {
	t.Helper()
	srv, app, ph, browser := signedInMergeSite(t)
	site := &heldSetupSite{srv: srv, app: app, browser: browser}
	h := &setupHost{prHost: ph}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site.mu.Lock()
		held := site.held
		site.mu.Unlock()
		if held != nil {
			select {
			case <-held:
			case <-r.Context().Done():
				return
			}
		}
		h.serve(w, r)
	}))
	t.Cleanup(func() {
		site.release()
		gh.Close()
	})
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	key := testAppKey(t)
	app.App = ghapp.New(99, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	app.Setup = f
	mountApp(t, srv, app)
	return site
}

// later forgets who may edit, as when that answer is too old: the next
// Setup view asks the code host again.
func (s *heldSetupSite) later() {
	s.app.permMu.Lock()
	s.app.perms = nil
	s.app.permMu.Unlock()
}

// forget drops the Setup views' last answers.
func (s *heldSetupSite) forget() {
	ps := s.app.setupParts()
	ps.mu.Lock()
	ps.last.DeleteFunc(func(string) bool { return true })
	ps.mu.Unlock()
}

func (s *heldSetupSite) hold() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held == nil {
		s.held = make(chan struct{})
	}
}

func (s *heldSetupSite) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.held != nil {
		close(s.held)
		s.held = nil
	}
}

// clock sets the clock the Setup views wait on.
func (s *heldSetupSite) clock(after func(time.Duration) <-chan time.Time) {
	ps := s.app.setupParts()
	ps.mu.Lock()
	ps.after = after
	ps.mu.Unlock()
}

// readsDone waits until no Setup read is under way.
func (s *heldSetupSite) readsDone() {
	ps := s.app.setupParts()
	ps.mu.Lock()
	var fs []*setupFlight
	for _, f := range ps.flights {
		fs = append(fs, f)
	}
	ps.mu.Unlock()
	for _, f := range fs {
		<-f.done
	}
}

func (s *heldSetupSite) page(t *testing.T, query string) string {
	t.Helper()
	code, b := 0, ""
	if query == "" {
		code, b = get(t, s.browser, s.srv.URL+"/settings?repo=acme/app&open=setup")
	} else { // the panel's part asks for itself again (setup.html)
		code, b = getHX(t, s.browser, s.srv.URL+"/r/acme/app/setup"+query)
	}
	if code != http.StatusOK {
		t.Fatalf("setup%s: %d\n%s", query, code, b)
	}
	return b
}

func setupFastRows() *refreshingSetup {
	return &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		labelRow(), requireRow("ready"), row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed"),
	}}}
}

const (
	stillReading  = "Still reading this repository."
	readHook      = `hx-get="/r/acme/app/setup?refreshed=1" hx-trigger="load delay:3s"`
	couldntFinish = "Couldn&#39;t finish reading this repository."
	labelButton   = `action="/r/acme/app/setup/label"`
)

// #3344: with the code host not answering, Setup answers at once with the
// person's last answer and says when it is from; its own refresh, once,
// waits for the read, and keeps the last answer (saying so) while the code
// host still doesn't answer; once it answers, the page is live again.
func TestSetupShowsLastAnswerAtOnce(t *testing.T) {
	t.Parallel()

	site := newHeldSetupSite(t, setupFastRows())
	b := site.page(t, "")
	if !strings.Contains(b, labelButton) || strings.Contains(b, stillReading) {
		t.Fatalf("a live view: want the admin's button and no reading note\n%s", b)
	}

	site.hold()
	site.later()
	site.clock(waitedAlready)
	b = site.page(t, "")
	for _, want := range []string{stillReading, "This is what Mergepace saw <time", readHook,
		"Give agents something to do", "Require Mergepace&#39;s check", labelButton} {
		if !strings.Contains(b, want) {
			t.Errorf("view while the code host is held: missing %q", want)
		}
	}
	if strings.Contains(b, couldntFinish) {
		t.Errorf("the first view says it couldn't finish")
	}
	// #841: the notice goes away by itself, so it stands under the steps and
	// nothing above it moves when it leaves.
	if strings.Index(b, stillReading) < strings.Index(b, `id="setup-flow"`) {
		t.Errorf("the still-reading notice stands above the steps")
	}

	// The refresh, still held: the last answer, with its time, and no
	// second refresh.
	b = site.page(t, "?refreshed=1")
	for _, want := range []string{couldntFinish, "This is what Mergepace saw <time", "Reload the page to try again.", labelButton} {
		if !strings.Contains(b, want) {
			t.Errorf("refresh while held: missing %q", want)
		}
	}
	if strings.Contains(b, "hx-trigger=\"load delay:3s\"") || strings.Contains(b, stillReading) {
		t.Errorf("refresh while held asks again or still says reading")
	}

	// The code host answers: the read under way finishes, and the refresh
	// shows its answer.
	site.release()
	site.readsDone()
	b = site.page(t, "?refreshed=1")
	if strings.Contains(b, stillReading) || strings.Contains(b, couldntFinish) || !strings.Contains(b, labelButton) {
		t.Errorf("refresh once read: want the live view\n%s", b)
	}
}

// #3344: with no last answer, the view shows the latest check's rows from
// memory and nothing that depends on a read not done yet: no buttons (who
// may edit isn't known), no "can't change it" line, never "All set".
func TestSetupWithoutLastAnswerIsStrict(t *testing.T) {
	t.Parallel()

	site := newHeldSetupSite(t, setupFastRows())
	site.page(t, "") // the repository is known to be the person's
	site.readsDone()
	site.forget()
	site.hold()
	site.later()
	site.clock(waitedAlready)
	b := site.page(t, "")
	for _, want := range []string{stillReading, "Buttons and the latest steps fill in by themselves", readHook,
		"Give agents something to do", "Require Mergepace&#39;s check", "Mergepace is installed", "Checked <time"} {
		if !strings.Contains(b, want) {
			t.Errorf("strict view: missing %q", want)
		}
	}
	for _, not := range []string{`method="post" action="/r/acme/app/setup/`, "You can see the setup but not change it", "This is what Mergepace saw"} {
		if strings.Contains(b, not) {
			t.Errorf("strict view: has %q", not)
		}
	}
	b = site.page(t, "?refreshed=1")
	for _, want := range []string{couldntFinish, "Buttons stay hidden until it can.", "Give agents something to do"} {
		if !strings.Contains(b, want) {
			t.Errorf("strict refresh: missing %q", want)
		}
	}
	if strings.Contains(b, `method="post" action="/r/acme/app/setup/`) || strings.Contains(b, "hx-trigger=\"load delay:3s\"") {
		t.Errorf("strict refresh: buttons or a second refresh")
	}
}

// #3344: the strict view never says "All set" while steps are being read.
func TestSetupStrictNeverAllSet(t *testing.T) {
	t.Parallel()

	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}}
	site := newHeldSetupSite(t, f)
	site.page(t, "")
	site.readsDone()
	site.forget()
	site.hold()
	site.later()
	site.clock(waitedAlready)
	b := site.page(t, "")
	if strings.Contains(b, "All set") || strings.Contains(b, "Nothing is waiting for you") || !strings.Contains(b, "Some steps aren&#39;t read yet</h2>") || strings.Count(b, "Still reading this repository") != 1 { // said once (#5644)
		t.Errorf("strict view with nothing to do in memory: want no \"All set\"\n%s", b)
	}
}

// #3344: a last answer is one person's (it holds their buttons and admin
// lines), not older than setupLastFor, and at most setupLastMax are kept.
func TestSetupLastAnswers(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	ps := &setupParts{flights: map[string]*setupFlight{}, last: newSetupLast()}
	ps.keep("acme/app\nocto\n1", setupLive{At: now, Page: setupData{CanEdit: true}})
	if _, ok := ps.lastOf("acme/app\nother\n2", now); ok {
		t.Fatal("another person got octo's answer")
	}
	if v, ok := ps.lastOf("acme/app\nocto\n1", now.Add(setupLastFor)); !ok || !v.Page.CanEdit {
		t.Fatal("octo's answer is gone before setupLastFor")
	}
	if _, ok := ps.lastOf("acme/app\nocto\n1", now.Add(setupLastFor+time.Second)); ok {
		t.Fatal("an answer older than setupLastFor is shown")
	}
	for i := range setupLastMax + 3 {
		ps.keep(strings.Repeat("k", i+1), setupLive{At: now.Add(time.Duration(i+1) * time.Second)})
	}
	if ps.last.Len() != setupLastMax {
		t.Fatalf("%d kept, want %d", ps.last.Len(), setupLastMax)
	}
	if _, ok := ps.last.Get("acme/app\nocto\n1"); ok {
		t.Fatal("the oldest answer was kept")
	}
	app := &Server{}
	a := httptest.NewRequest(http.MethodGet, "/r/acme/app/setup", nil)
	if app.setupKey(a, "Acme/App") != app.setupKey(a, "acme/app") {
		t.Fatal("the key depends on the name's case")
	}
}

// #3344: the views that must be fresh wait for their reads: after a button
// (a problem to show), a save and a usage test.
func TestSetupQuickViewOnlyForPlainViews(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		method, url string
		p           setupProblem
		want        bool
	}{
		{http.MethodGet, "/r/acme/app/setup", setupProblem{}, true},
		{http.MethodGet, "/r/acme/app/setup?refreshed=1", setupProblem{}, true},
		{http.MethodPost, "/r/acme/app/setup/label", setupProblem{}, false},
		{http.MethodGet, "/r/acme/app/setup", setupProblem{Text: "GitHub refused"}, false},
		{http.MethodGet, "/r/acme/app/setup?saved=1", setupProblem{}, false},
		{http.MethodGet, "/r/acme/app/setup?usage-test=1", setupProblem{}, false},
		{http.MethodGet, "/r/acme/app/setup?usage=saved&u=1", setupProblem{}, false},
	} {
		if got := setupQuickView(httptest.NewRequest(tc.method, tc.url, nil), tc.p); got != tc.want {
			t.Errorf("%s %s %+v: %v, want %v", tc.method, tc.url, tc.p, got, tc.want)
		}
	}
}

// #1045: after a pause the last answer shows at once: the reads are due
// again, so waiting for them "a moment" never helps. A newer one is still
// waited for. What the repository's own file says, a read of the code host,
// isn't waited for either.
func TestSetupAfterAPauseWaitsForNothing(t *testing.T) {
	t.Parallel()

	site := newHeldSetupSite(t, setupFastRows())
	site.page(t, "")
	site.hold()
	site.later()
	var waits []time.Duration
	site.clock(func(d time.Duration) <-chan time.Time {
		waits = append(waits, d)
		return waitedAlready(d)
	})
	site.page(t, "")
	key := ""
	ps := site.app.setupParts()
	ps.last.Range(func(k string, v setupLive) bool { key = k; return true })
	v, _ := ps.last.Get(key)
	v.At = v.At.Add(-2 * time.Minute)
	ps.keep(key, v)
	b := site.page(t, "")
	if len(waits) != 2 || waits[0] != setupQuickWait || waits[1] != 0 {
		t.Errorf("waits %v, want %v for a new answer and none for one from 2 minutes ago", waits, setupQuickWait)
	}
	if !strings.Contains(b, stillReading) || !strings.Contains(b, readHook) || !strings.Contains(b, labelButton) {
		t.Errorf("not the last answer with its refresh:\n%s", b)
	}
}

// The line about conflicts comes from the saved settings: a repository's own
// file can't change it, so a check of that file never holds the page.
func TestSetupConflictsLineDoesNotReadTheFile(t *testing.T) {
	t.Parallel()

	site := newHeldSetupSite(t, setupFastRows())
	let := make(chan struct{})
	site.app.Router.RepoFile = func(_ string, c config.Config) config.Config { <-let; return c }
	defer close(let)
	site.app.frameAfterFn = func(time.Duration) <-chan time.Time { return waitedAlready(0) }
	site.clock(waitedAlready)
	if b := site.page(t, ""); !strings.Contains(b, "fix an agent&#39;s pull request that conflicts") {
		t.Errorf("no line about conflicts:\n%s", b)
	}
}
