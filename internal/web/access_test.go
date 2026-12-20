package web

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/stuck"
)

// #281: a repository page draws at once from a "may open" answer this copy
// confirmed in the last 10 minutes, with the live check behind it; with
// none, only the frame and "Checking you can still open this repository…",
// with no repository data, until the live check answers.

const (
	checkingLine = "Checking you can still open this repository…"
	savedToday   = "Saved Needs you line on Today"
)

// The GitHub App's answers about acme/app's installation, switched by a
// test: installed, removed (404), or no answer until the test ends.
const (
	appInstalled int32 = iota
	appRemoved
	appHangs
)

type appHost struct {
	mode atomic.Int32
	// frameHangs: the frame's wait never ends (else it has already run out).
	frameHangs atomic.Bool
	stop       chan struct{} // closed when the test ends

	mu      sync.Mutex
	release chan struct{} // closed by stopHang: the hanging reads so far answer
}

// hung is what a hanging read waits for: the end of the test or stopHang.
func (h *appHost) hung() chan struct{} {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.release == nil {
		h.release = make(chan struct{})
	}
	return h.release
}

// stopHang lets every read hanging so far answer (an error), so the
// background behind them ends; later reads follow the mode again.
func (h *appHost) stopHang() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.release != nil {
		close(h.release)
		h.release = nil
	}
}

// accessSite is homeFastSite (the router's reads of the git host never
// answer) with the person's saved list answered, saved Today cards for
// acme/app, a test clock, and the GitHub App on host, whose installation
// answers the test switches.
func accessSite(t *testing.T) (srv *httptest.Server, app *Server, c *http.Client, host *appHost, clock *atomic.Int64, answer func()) {
	t.Helper()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	now := time.Now()
	clock = &atomic.Int64{}
	clock.Store(now.UnixNano())
	app.Now = func() time.Time { return time.Unix(0, clock.Load()) }
	if err := lists.SaveRepoList(t.Context(), key, []string{"acme/app"}, now); err != nil {
		t.Fatal(err)
	}
	held.repos = []string{"acme/app"}
	close(held.release)
	saveCards(t, snaps, "acme/app", liveData{Repo: "acme/app", Label: "agent-ready",
		Top:   &overviewCard{Tone: "warn", Title: "1 needs you"},
		Stuck: []stuckLine{{Item: stuck.Item{Kind: "question_settled", Ref: "#7", Since: now.Add(-time.Hour), Why: savedToday}}}}, now)

	host = &appHost{stop: make(chan struct{})}
	gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/installation") {
			http.Error(w, "not here", http.StatusServiceUnavailable)
			return
		}
		switch host.mode.Load() {
		case appInstalled:
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"id":7,"permissions":{"contents":"read"}}`))
		case appRemoved:
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
		default:
			select {
			case <-host.stop:
			case <-host.hung():
			case <-r.Context().Done():
			}
			http.Error(w, "gone", http.StatusServiceUnavailable)
		}
	}))
	var once sync.Once
	t.Cleanup(gh.Close)
	t.Cleanup(func() { once.Do(func() { close(host.stop) }) }) // runs before homeFastSite's wait
	// The person's own check hangs with the App's (its answers are kept
	// for minutes, so it is the one asked again first).
	app.canSeeFn = func(ctx context.Context, r *http.Request, repo string) (bool, error) {
		if host.mode.Load() == appHangs {
			select {
			case <-host.stop:
			case <-host.hung():
			case <-ctx.Done():
			}
			return false, errors.New("no answer")
		}
		return app.Auth.CanSee(ctx, r, repo)
	}
	// Set once, before the first request; tests switch it with host.frameHangs.
	app.frameAfterFn = func(time.Duration) <-chan time.Time {
		if host.frameHangs.Load() {
			return nil
		}
		return firedAfter(0)
	}
	pk, _ := rsa.GenerateKey(rand.Reader, 2048)
	app.App = ghapp.New(99, pk, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	return srv, app, c, host, clock, answer
}

// confirm has this copy's live check answer yes for acme/app: one visit
// while the git host answers, and the check behind it ends.
func confirm(t *testing.T, srv *httptest.Server, app *Server, c *http.Client, host *appHost, answer func()) {
	t.Helper()
	answer() // the router's reads end, so the background settles
	host.mode.Store(appInstalled)
	fetch(t, c, srv.URL+"/r/acme/app/today")
	settleBackground(t, app)
}

// A git host that never answers: Today shows its frame and the checking
// line at once, with no repository data, and asks again by itself.
func TestTodayChecksAccessBehindFrame(t *testing.T) {
	t.Parallel()
	srv, _, c, _, _, _ := homeFastSiteRepo(t)
	code, body := fetch(t, c, srv.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("Today = %d, want the frame\n%.1500s", code, body)
	}
	for _, want := range []string{checkingLine, `hx-get="/r/acme/app/checking"`, `<a href="/r/acme/app/today" aria-current="page">Today</a>`} {
		if !strings.Contains(body, want) {
			t.Errorf("Today's frame doesn't show %q\n%.2500s", want, body)
		}
	}
	for _, not := range []string{savedToday, "1 needs you", `id="live"`} {
		if strings.Contains(body, not) {
			t.Errorf("Today's frame shows %q before access is known", not)
		}
	}
}

// homeFastSiteRepo is accessSite with the App's reads never answering
// either (the whole git host hangs).
func homeFastSiteRepo(t *testing.T) (*httptest.Server, *Server, *http.Client, *appHost, *atomic.Int64, func()) {
	t.Helper()
	srv, app, c, host, clock, answer := accessSite(t)
	host.mode.Store(appHangs)
	return srv, app, c, host, clock, answer
}

// With a "may open" answer this copy confirmed minutes ago, Today shows its
// saved answer and Needs you at once while the live check hangs; past 10
// minutes that answer isn't used: the frame and the checking line only.
func TestTodayDrawsFromRecentConfirmedAccess(t *testing.T) {
	t.Parallel()
	srv, app, c, host, clock, answer := accessSite(t)
	confirm(t, srv, app, c, host, answer)
	host.mode.Store(appHangs)

	clock.Add(int64(9 * time.Minute))
	code, body := fetch(t, c, srv.URL+"/r/acme/app/today")
	if code != http.StatusOK || !strings.Contains(body, savedToday) || !strings.Contains(body, "1 needs you") || strings.Contains(body, checkingLine) {
		t.Fatalf("Today with a recent answer = %d, want the saved answer\n%.2500s", code, body)
	}
}

// An answer older than 10 minutes (repoListTTL) draws nothing: the frame
// and the checking line, no repository data.
func TestTodayIgnoresOldConfirmedAccess(t *testing.T) {
	t.Parallel()
	srv, app, c, host, clock, answer := accessSite(t)
	confirm(t, srv, app, c, host, answer)
	host.mode.Store(appHangs)

	clock.Add(int64(repoListTTL + time.Second))
	code, body := fetch(t, c, srv.URL+"/r/acme/app/today")
	if code != http.StatusOK || !strings.Contains(body, checkingLine) {
		t.Fatalf("Today with an old answer = %d, want the frame and the checking line\n%.2500s", code, body)
	}
	for _, not := range []string{savedToday, "1 needs you"} {
		if strings.Contains(body, not) {
			t.Errorf("Today shows %q from an answer older than 10 minutes", not)
		}
	}
}

// Access taken away: an action is refused at once (it checks live), and
// once the live check behind a page says no, the next visit is refused
// (not found, as before) without the saved answer; the frame's checking
// part sends the page to reload into that refusal.
func TestRevokedAccessRefusedOnNextRequest(t *testing.T) {
	t.Parallel()
	srv, app, c, host, _, answer := accessSite(t)
	confirm(t, srv, app, c, host, answer)
	app.App.ForgetRepo("acme", "app") // uninstalled: the App is asked again
	host.mode.Store(appRemoved)

	form := url.Values{"title": {"Do it"}}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/tasks/add", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("an action after access was taken away = %d, want 404", resp.StatusCode)
	}

	// The action's no dropped the saved answer: each page now waits
	// for its own live check (the frame's wait never runs out here).
	refused := func(page string) {
		t.Helper()
		code, body := fetch(t, c, srv.URL+"/r/acme/app/"+page)
		if code != http.StatusNotFound || !strings.Contains(body, "acme/app on GitHub") || strings.Contains(body, savedToday) || strings.Contains(body, checkingLine) {
			t.Errorf("%s after access was taken away = %d\n%.1500s", page, code, body)
		}
	}
	host.frameHangs.Store(true)
	refused("today")
	refused("tasks")

	// A check that ends after the frame: the frame asks again, is told
	// to reload, and the reload is refused with that check's no, while
	// the git host hangs again.
	host.frameHangs.Store(false)
	host.mode.Store(appHangs)
	if code, body := fetch(t, c, srv.URL+"/r/acme/app/today"); code != http.StatusOK || !strings.Contains(body, checkingLine) {
		t.Fatalf("Today while the check hangs = %d\n%.1500s", code, body)
	}
	ask := func() *http.Response {
		hx, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/checking", nil)
		hx.Header.Set("HX-Request", "true")
		resp, err := c.Do(hx)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		return resp
	}
	if resp := ask(); resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Refresh") != "" {
		t.Errorf("checking part while the check runs = %d, HX-Refresh %q; want to ask again", resp.StatusCode, resp.Header.Get("HX-Refresh"))
	}
	host.mode.Store(appRemoved)
	host.stopHang()
	settleBackground(t, app)
	if resp := ask(); resp.StatusCode != http.StatusOK || resp.Header.Get("HX-Refresh") != "true" {
		t.Errorf("checking part after the check = %d, HX-Refresh %q; want a reload", resp.StatusCode, resp.Header.Get("HX-Refresh"))
	}
	host.mode.Store(appHangs)
	refused("today")
}

// Work behaves as Today: the board from a recent confirmed answer, the
// frame once that answer is older than 10 minutes and the check hangs.
func TestWorkChecksAccessBehindFrame(t *testing.T) {
	t.Parallel()
	srv, app, c, host, clock, answer := accessSite(t)
	confirm(t, srv, app, c, host, answer)
	host.mode.Store(appHangs)
	clock.Add(int64(time.Minute))
	code, body := fetch(t, c, srv.URL+"/r/acme/app/tasks")
	if code != http.StatusOK || strings.Contains(body, checkingLine) || !strings.Contains(body, `id="work-board"`) {
		t.Fatalf("Work with a recent answer = %d, want the board\n%.2500s", code, body)
	}
	clock.Add(int64(repoListTTL))
	code, body = fetch(t, c, srv.URL+"/r/acme/app/tasks")
	if code != http.StatusOK || !strings.Contains(body, checkingLine) || strings.Contains(body, `id="work-board"`) ||
		!strings.Contains(body, `<a href="/r/acme/app/tasks" aria-current="page">Work</a>`) {
		t.Fatalf("Work with an old answer while the check hangs = %d, want the frame and the checking line\n%.2500s", code, body)
	}
}

// The answers kept are capped (person and repository); past the cap the
// least recently used goes first.
func TestAccessSeenCapped(t *testing.T) {
	t.Parallel()
	var a accessSeen
	a.mu.Lock()
	defer a.mu.Unlock()
	for i := range accessSeenKept {
		a.entryLocked("u1 acme/r"+itoa(i), true)
	}
	a.entryLocked("u1 acme/r0", false) // used again: now the newest
	a.entryLocked("u2 acme/new", true)
	if len(a.by) != accessSeenKept || a.order.Len() != accessSeenKept {
		t.Fatalf("kept %d (%d in order), want %d", len(a.by), a.order.Len(), accessSeenKept)
	}
	if a.entryLocked("u1 acme/r1", false) != nil {
		t.Error("the least recently used answer stayed past the cap")
	}
	for _, key := range []string{"u1 acme/r0", "u2 acme/new"} {
		if a.entryLocked(key, false) == nil {
			t.Errorf("%s was dropped", key)
		}
	}
}

// Every page that draws its first paint from a recent yes does so, and
// without one shows only the frame (Team, Rules, Report and a task's page,
// as Today and Work).
func TestFirstPaintPagesUseRecentAccessOnly(t *testing.T) {
	t.Parallel()
	for _, page := range []string{"today", "tasks", "team", "rules", "report", "task/1"} {
		t.Run(page, func(t *testing.T) {
			t.Parallel()
			srv, app, c, host, clock, answer := accessSite(t)
			confirm(t, srv, app, c, host, answer)
			host.mode.Store(appHangs)
			clock.Add(int64(time.Minute))
			if code, body := fetch(t, c, srv.URL+"/r/acme/app/"+page); strings.Contains(body, checkingLine) {
				t.Fatalf("%s with a recent answer = %d, want the page\n%.1500s", page, code, body)
			}
			clock.Add(int64(repoListTTL))
			code, body := fetch(t, c, srv.URL+"/r/acme/app/"+page)
			if code != http.StatusOK || !strings.Contains(body, checkingLine) || strings.Contains(body, savedToday) {
				t.Fatalf("%s with an old answer = %d, want only the frame\n%.1500s", page, code, body)
			}
		})
	}
}

// A yes never draws a page when it is another account's, from a clock that
// went backwards, or for a repository known to be removed; and an htmx GET
// checks live.
func TestSavedAccessFailsClosed(t *testing.T) {
	t.Parallel()
	frame := func(t *testing.T, srv *httptest.Server, c *http.Client) {
		t.Helper()
		code, body := fetch(t, c, srv.URL+"/r/acme/app/today")
		if code != http.StatusOK || !strings.Contains(body, checkingLine) || strings.Contains(body, savedToday) {
			t.Fatalf("Today = %d, want only the frame\n%.1500s", code, body)
		}
	}
	t.Run("another account's yes", func(t *testing.T) {
		t.Parallel()
		srv, app, c, host, _, _ := homeFastSiteRepo(t)
		app.accessSeen.mu.Lock()
		app.accessSeen.entryLocked("u999 acme/app", true).yes = app.Now()
		app.accessSeen.mu.Unlock()
		frame(t, srv, c)
		_ = host
	})
	t.Run("a yes from the future", func(t *testing.T) {
		t.Parallel()
		srv, app, c, host, clock, answer := accessSite(t)
		confirm(t, srv, app, c, host, answer)
		host.mode.Store(appHangs)
		clock.Add(-int64(time.Hour))
		frame(t, srv, c)
	})
	t.Run("a removed repository", func(t *testing.T) {
		t.Parallel()
		srv, app, c, host, _, answer := accessSite(t)
		confirm(t, srv, app, c, host, answer)
		host.mode.Store(appHangs)
		app.markRemoved("acme/app")
		frame(t, srv, c)
	})
	t.Run("an htmx GET", func(t *testing.T) {
		t.Parallel()
		srv, app, c, host, _, answer := accessSite(t)
		confirm(t, srv, app, c, host, answer)
		app.App.ForgetRepo("acme", "app")
		host.mode.Store(appRemoved)
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/r/acme/app/today", nil)
		req.Header.Set("HX-Request", "true")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("htmx GET with a recent yes but access gone = %d, want 404 (checked live)", resp.StatusCode)
		}
	})
}

// noteAccess keeps a yes only when no check asked at the same time or
// later said no; a no drops a kept yes.
func TestNoteAccessOrder(t *testing.T) {
	t.Parallel()
	srv, app, c, _, _, _ := accessSite(t)
	r := requestAs(t, srv, c)
	key, ok := app.accessKey(r, "acme/app")
	if !ok {
		t.Fatal("no access key")
	}
	t0 := time.Unix(1_000_000, 0)
	yes, no := map[string]bool{"acme/app": true}, map[string]bool{"acme/app": false}
	kept := func() time.Time {
		app.accessSeen.mu.Lock()
		defer app.accessSeen.mu.Unlock()
		return app.accessSeen.entryLocked(key, true).yes
	}
	app.noteAccess(r, no, true, t0)
	app.noteAccess(r, yes, true, t0) // a tie: the no stays
	if !kept().IsZero() {
		t.Error("a yes asked at the same time as a no was kept")
	}
	app.noteAccess(r, yes, true, t0.Add(-time.Second)) // finishes after a later no
	if !kept().IsZero() {
		t.Error("a yes asked before a no was kept")
	}
	app.noteAccess(r, yes, true, t0.Add(time.Second))
	if !kept().Equal(t0.Add(time.Second)) {
		t.Error("a yes asked after the no wasn't kept")
	}
	app.noteAccess(r, no, true, t0.Add(2*time.Second))
	if !kept().IsZero() {
		t.Error("a no didn't drop the kept yes")
	}
}
