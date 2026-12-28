package web

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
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
// test: installed, removed (404), no answer until the test ends (or
// stopHang), or the person's check panics.
const (
	appInstalled int32 = iota
	appRemoved
	appHangs
	appPanics
	appInstallPanics // the App's installation read panics (the person's check says yes)
)

type appHost struct {
	mode atomic.Int32
	// frameHangs: the frame's wait never ends (else it has already run out).
	frameHangs atomic.Bool
	// nowPanics: the server's clock panics once, at its next reading.
	nowPanics atomic.Bool
	stop      chan struct{} // closed when the test ends
	// entered gets a value each time the person's check starts to hang,
	// and frameWaits each time a page starts a frame wait that never runs
	// out (both dropped when full).
	entered, frameWaits chan struct{}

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

// stopHang lets every read hanging so far answer: the person's check as
// the mode now says (no answer while it still hangs), the App's an error;
// later reads follow the mode again.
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
// answers the test switches. Its hooks are set once, after the sign-in's
// background work has ended and before the test's first request; tests
// switch them only through host and clock.
func accessSite(t *testing.T) (srv *httptest.Server, app *Server, c *http.Client, host *appHost, clock *atomic.Int64, answer func()) {
	t.Helper()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	settleBackground(t, app) // nothing the sign-in started still reads the hooks below
	now := time.Now()
	clock = &atomic.Int64{}
	clock.Store(now.UnixNano())
	host = &appHost{stop: make(chan struct{}), entered: make(chan struct{}, 16), frameWaits: make(chan struct{}, 16)}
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

	app.Now = func() time.Time {
		if host.nowPanics.CompareAndSwap(true, false) {
			panic("test: the clock broke")
		}
		return time.Unix(0, clock.Load())
	}
	// The person's own check hangs with the App's (its answers are kept
	// for minutes, so it is the one asked again first).
	app.canSeeFn = func(ctx context.Context, r *http.Request, repo string) (bool, error) {
		switch host.mode.Load() {
		case appPanics:
			panic("test: the access check broke")
		case appHangs:
			release := host.hung()
			select {
			case host.entered <- struct{}{}:
			default:
			}
			select {
			case <-host.stop:
				return false, errors.New("no answer")
			case <-ctx.Done():
				return false, ctx.Err()
			case <-release:
			}
			if host.mode.Load() == appHangs {
				return false, errors.New("no answer")
			}
		}
		return app.Auth.CanSee(ctx, r, repo)
	}
	// Tests switch it with host.frameHangs.
	app.frameAfterFn = func(time.Duration) <-chan time.Time {
		if host.frameHangs.Load() {
			select {
			case host.frameWaits <- struct{}{}:
			default:
			}
			return nil
		}
		return firedAfter(0)
	}
	pk := testAppKey(t)
	app.App = ghapp.New(99, pk, gh.URL)
	base := githubtest.HTTP(gh)
	app.App.HTTP = &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if host.mode.Load() == appInstallPanics {
			panic("test: the App's read broke")
		}
		return base.Transport.RoundTrip(req)
	})}

	if err := lists.SaveRepoList(t.Context(), key, []string{"acme/app"}, now); err != nil {
		t.Fatal(err)
	}
	held.repos = []string{"acme/app"}
	close(held.release)
	saveCards(t, snaps, "acme/app", liveData{Repo: "acme/app", Label: "agent-ready",
		Top:   &overviewCard{Tone: "warn", Title: "1 needs you"},
		Stuck: []stuckLine{{Item: stuck.Item{Kind: "question_settled", Ref: "#7", Since: now.Add(-time.Hour), Why: savedToday}}}}, now)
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
	for _, want := range []string{checkingLine, `data-page-soon="/r/acme/app/today"`, `<a href="/r/acme/app/today" aria-current="page">Today</a>`} {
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

// The frame's own request for the page is held while the check runs and
// answers with the page, or the refusal, as soon as it ends: never the frame
// again, and nothing of the repository before a yes. (A frame's wait has
// always run out here, so only the held one can wait.)
func TestFrameRequestHeldUntilTheCheckEnds(t *testing.T) {
	t.Parallel()
	for name, mode := range map[string]int32{"may open": appInstalled, "may not": appRemoved} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			srv, app, c, host, _, answer := homeFastSiteRepo(t)
			answer()
			at := srv.URL + "/r/acme/app/today"
			if code, body := fetch(t, c, at); code != http.StatusOK || !strings.Contains(body, checkingLine) || strings.Contains(body, savedToday) {
				t.Fatalf("Today while the check runs = %d, want only the frame\n%.1500s", code, mainOf(body))
			}
			got := make(chan fetchedPage, 1)
			held := make(chan struct{})
			go func() {
				req, _ := http.NewRequestWithContext(httptrace.WithClientTrace(t.Context(), &httptrace.ClientTrace{
					WroteRequest: func(httptrace.WroteRequestInfo) { close(held) }}), http.MethodGet, at, nil)
				req.Header.Set(soonHeader, "1")
				resp, err := c.Do(req)
				if err != nil {
					got <- fetchedPage{body: err.Error()}
					return
				}
				defer resp.Body.Close()
				b, _ := io.ReadAll(resp.Body)
				got <- fetchedPage{resp.StatusCode, string(b)}
			}()
			<-held
			host.mode.Store(mode)
			host.stopHang()
			var p fetchedPage
			select {
			case p = <-got:
			case <-t.Context().Done():
				t.Fatal("the frame's request never answered")
			}
			settleBackground(t, app)
			if strings.Contains(p.body, checkingLine) {
				t.Errorf("the frame's request got the frame again (%d)\n%.1500s", p.code, mainOf(p.body))
			}
			if yes := mode == appInstalled; strings.Contains(p.body, savedToday) != yes || refusedPage(p.code, p.body) == yes {
				t.Errorf("the frame's request = %d, may open %v\n%.1500s", p.code, yes, mainOf(p.body))
			}
		})
	}
}

// A check that outlasts the held request: the frame again, still with nothing
// of the repository, asking every second whether the check has ended.
func TestFrameAsksAgainWhenTheHeldRequestRunsOut(t *testing.T) {
	t.Parallel()
	_, app, _, _, _, _ := homeFastSiteRepo(t)
	w, r := httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/r/acme/app/today?open=pause", nil)
	r.Header.Set(soonHeader, "1")
	app.renderChecking(w, r, "acme/app", tabToday)
	body := w.Body.String()
	if !strings.Contains(body, checkingLine) || !strings.Contains(body, `hx-get="/r/acme/app/checking"`) || strings.Contains(body, "data-page-soon") || strings.Contains(body, savedToday) {
		t.Errorf("the frame after the held request\n%.1500s", mainOf(body))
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
	srv, app, c, host, clock, answer := accessSite(t)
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

	// The action's no is kept in place of the saved answer: each page is
	// refused (here its own live check also says no; the frame's wait
	// never runs out).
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

	// Once that no is older than the window (a recent one refuses at
	// once), a check that ends after the frame: the frame asks again, is
	// told to reload, and the reload is refused with that check's no,
	// while the git host hangs again.
	settleBackground(t, app)
	clock.Add(int64(repoListTTL))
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
// without one shows only the frame (Agents, Merging, Knowledge, Report and a
// task's page, as Today and Work, and the old addresses Team and Rules); once the live check behind the page said no, the
// next visit is refused while the next check hangs (the no is kept, not
// used up by the page's own background requests).
func TestFirstPaintPagesUseRecentAccessOnly(t *testing.T) {
	t.Parallel()
	for _, page := range []string{"today", "tasks", "agents", "merging", "knowledge", "report", "task/1", "team", "rules"} {
		t.Run(strings.ReplaceAll(page, "/", "-")+"-revoked", func(t *testing.T) {
			t.Parallel()
			srv, app, c, host, clock, answer := accessSite(t)
			confirm(t, srv, app, c, host, answer)
			app.App.ForgetRepo("acme", "app")
			host.mode.Store(appRemoved)
			clock.Add(int64(time.Minute))
			fetch(t, c, srv.URL+"/r/acme/app/"+page) // from the kept yes; the check behind it says no
			settleBackground(t, app)
			host.mode.Store(appHangs)
			if code, body := fetch(t, c, srv.URL+"/r/acme/app/"+page); !refusedPage(code, body) {
				t.Errorf("%s after the live check said no = %d, want a refusal\n%.1500s", page, code, mainOf(body))
			}
		})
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
	for _, suspended := range []bool{false, true} {
		t.Run(map[bool]string{false: "a removed repository", true: "a suspended repository"}[suspended], func(t *testing.T) {
			t.Parallel()
			srv, app, c, host, _, answer := accessSite(t)
			confirm(t, srv, app, c, host, answer)
			host.mode.Store(appHangs)
			if suspended {
				app.markSuspended("acme/app")
			} else {
				app.markRemoved("acme/app")
			}
			code, body := fetch(t, c, srv.URL+"/r/acme/app/today")
			if strings.Contains(body, savedToday) || code == http.StatusOK && !strings.Contains(body, checkingLine) && !strings.Contains(body, removedCard) {
				t.Errorf("Today = %d, want the frame or a refusal\n%.1500s", code, mainOf(body))
			}
			if _, known := app.removedAt("acme/app"); !known {
				t.Error("the page cleared the mark")
			}
		})
	}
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

// A live check that panics counts as no answer (fail closed): the run
// ends and is counted out (the frame doesn't ask forever, no slot is
// lost), a kept yes is dropped, and the next visit is refused.
func TestAccessCheckPanicFailsClosed(t *testing.T) {
	t.Parallel()
	ended := func(t *testing.T, app *Server, c *http.Client, srv *httptest.Server) {
		t.Helper()
		settleBackground(t, app)
		app.accessSeen.mu.Lock()
		running := app.accessSeen.running
		app.accessSeen.mu.Unlock()
		if running != 0 {
			t.Errorf("%d checks still counted as running after the panic", running)
		}
		if app.accessChecking(requestAs(t, srv, c), "acme/app") {
			t.Error("the check that panicked still counts as checking")
		}
		if resp, _ := hxGet(t, c, srv.URL+"/r/acme/app/checking"); resp.Header.Get("HX-Refresh") != "true" {
			t.Errorf("the frame's checking part after the panic: HX-Refresh %q, want a reload", resp.Header.Get("HX-Refresh"))
		}
	}
	refusedNext := func(t *testing.T, srv *httptest.Server, c *http.Client, host *appHost) {
		t.Helper()
		host.mode.Store(appHangs)
		if code, body := fetch(t, c, srv.URL+"/r/acme/app/today"); !refusedPage(code, body) {
			t.Errorf("Today after the check panicked = %d, want a refusal\n%.1500s", code, mainOf(body))
		}
	}
	t.Run("no kept yes", func(t *testing.T) {
		t.Parallel()
		srv, app, c, host, _, _ := accessSite(t)
		host.mode.Store(appPanics)
		if code, body := fetch(t, c, srv.URL+"/r/acme/app/today"); strings.Contains(body, savedToday) {
			t.Fatalf("Today while the check panics = %d, shows saved data\n%.1500s", code, body)
		}
		ended(t, app, c, srv)
		refusedNext(t, srv, c, host)
	})
	t.Run("a kept yes", func(t *testing.T) {
		t.Parallel()
		srv, app, c, host, clock, answer := accessSite(t)
		confirm(t, srv, app, c, host, answer)
		host.mode.Store(appPanics)
		clock.Add(int64(time.Minute))
		fetch(t, c, srv.URL+"/r/acme/app/today") // from the kept yes; the check behind it panics
		ended(t, app, c, srv)
		refusedNext(t, srv, c, host)
	})
	t.Run("outside the host check", func(t *testing.T) {
		// The run itself panics (not the host's answer): it still ends,
		// is counted out, and drops the kept yes for a no.
		t.Parallel()
		srv, app, c, host, clock, answer := accessSite(t)
		confirm(t, srv, app, c, host, answer)
		r := requestAs(t, srv, c)
		key, ok := app.accessKey(r, "acme/app")
		if !ok {
			t.Fatal("no access key")
		}
		asked := time.Unix(0, clock.Load())
		a := &app.accessSeen
		host.nowPanics.Store(true) // the run's first reading of the clock
		a.mu.Lock()
		run := app.startAccessRun(r, "acme/app", key, asked)
		a.mu.Unlock()
		if run == nil {
			t.Fatal("no run started")
		}
		settleBackground(t, app)
		if host.nowPanics.Load() {
			t.Fatal("the run didn't read the clock")
		}
		if !run.ended() {
			t.Fatal("the run that panicked never ended")
		}
		a.mu.Lock()
		e := a.entryLocked(key, false)
		running, yes, no := a.running, e.yes, e.no
		a.mu.Unlock()
		if run.ok || running != 0 || !yes.IsZero() || !no.Equal(asked) {
			t.Errorf("after the panic: ok %v, running %d, yes %v, no %v; want false, 0, none, %v", run.ok, running, yes, no, asked)
		}
		ended(t, app, c, srv)
	})
}

// A yes asked before a no but finishing after it isn't kept, through the
// pages and the test clock: Today's check behind the frame hangs, an
// action a minute later is refused (a live no), then the hanging check
// answers yes; the next visit is refused, not drawn from that yes.
func TestLaterNoWinsThroughPage(t *testing.T) {
	t.Parallel()
	srv, app, c, host, clock, answer := accessSite(t)
	answer()
	host.mode.Store(appHangs)
	if code, body := fetch(t, c, srv.URL+"/r/acme/app/today"); code != http.StatusOK || !strings.Contains(body, checkingLine) {
		t.Fatalf("Today while the check hangs = %d\n%.1500s", code, body)
	}
	select { // the check behind the frame has asked (and read the clock)
	case <-host.entered:
	case <-t.Context().Done():
		t.Fatal("the check behind the frame never asked")
	}

	clock.Add(int64(time.Minute))
	app.App.ForgetRepo("acme", "app")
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
		t.Fatalf("the action after access was taken away = %d, want 404", resp.StatusCode)
	}

	app.App.ForgetRepo("acme", "app")
	host.mode.Store(appInstalled)
	r := requestAs(t, srv, c)
	key, _ := app.accessKey(r, "acme/app")
	a := &app.accessSeen
	a.mu.Lock()
	run := a.entryLocked(key, false).run
	a.mu.Unlock()
	host.stopHang() // the earlier check answers now: yes
	settleBackground(t, app)
	if run == nil || !run.ok {
		t.Fatal("the earlier check didn't answer yes")
	}
	host.mode.Store(appHangs)
	if code, body := fetch(t, c, srv.URL+"/r/acme/app/today"); !refusedPage(code, body) {
		t.Errorf("Today after a later no = %d, want a refusal, not the earlier yes\n%.1500s", code, mainOf(body))
	}
}

// A no dropped past the cap still stops a slower yes asked before it; a
// yes asked after it is kept.
func TestAccessSeenDroppedNoStopsOlderYes(t *testing.T) {
	t.Parallel()
	srv, app, c, _, _, _ := accessSite(t)
	r := requestAs(t, srv, c)
	key, ok := app.accessKey(r, "acme/app")
	if !ok {
		t.Fatal("no access key")
	}
	t0 := time.Unix(1_000_000, 0)
	app.noteAccess(r, map[string]bool{"acme/app": false}, true, t0)
	a := &app.accessSeen
	a.mu.Lock()
	for i := range accessSeenKept {
		a.entryLocked("u999 acme/r"+itoa(i), true)
	}
	gone := a.entryLocked(key, false) == nil
	a.mu.Unlock()
	if !gone {
		t.Fatal("the no wasn't dropped past the cap")
	}
	kept := func() time.Time {
		a.mu.Lock()
		defer a.mu.Unlock()
		if e := a.entryLocked(key, false); e != nil {
			return e.yes
		}
		return time.Time{}
	}
	app.noteAccess(r, map[string]bool{"acme/app": true}, true, t0.Add(-time.Second)) // asked before the no, ends after
	if !kept().IsZero() {
		t.Error("a yes asked before a dropped no was kept")
	}
	app.noteAccess(r, map[string]bool{"acme/app": true}, true, t0)
	if !kept().IsZero() {
		t.Error("a yes asked with a dropped no was kept")
	}
	app.noteAccess(r, map[string]bool{"acme/app": true}, true, t0.Add(time.Second))
	if !kept().Equal(t0.Add(time.Second)) {
		t.Error("a yes asked after the dropped no wasn't kept")
	}
}

// Past the cap on checks behind pages, a page checks live instead (a kept
// yes isn't used and is dropped), and starts no check.
func TestAccessChecksCapped(t *testing.T) {
	t.Parallel()
	srv, app, c, host, clock, answer := accessSite(t)
	confirm(t, srv, app, c, host, answer)
	a := &app.accessSeen
	a.mu.Lock()
	a.running = accessRunsMax
	a.mu.Unlock()
	app.App.ForgetRepo("acme", "app")
	host.mode.Store(appRemoved)
	clock.Add(int64(time.Minute))
	if code, body := fetch(t, c, srv.URL+"/r/acme/app/today"); !refusedPage(code, body) {
		t.Errorf("Today past the cap, access gone = %d, want a live refusal\n%.1500s", code, mainOf(body))
	}
	settleBackground(t, app)
	a.mu.Lock()
	running := a.running
	a.running = 0
	a.mu.Unlock()
	if running != accessRunsMax {
		t.Errorf("running = %d past the cap, want %d (no check started)", running, accessRunsMax)
	}
	if app.accessChecking(requestAs(t, srv, c), "acme/app") {
		t.Error("a check started past the cap")
	}
}

// roundTripFunc is an http.RoundTripper made of a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A page that joins a check started before an action's no is refused even
// if that check then says yes, and that stale yes kicks nothing: Today's
// check hangs, an action a minute later is refused, a third visit waits on
// the same check, which then answers yes.
func TestJoinedCheckStaleYesRefused(t *testing.T) {
	t.Parallel()
	srv, app, c, host, clock, answer := accessSite(t)
	answer()
	settleBackground(t, app)
	host.mode.Store(appHangs)
	if code, body := fetch(t, c, srv.URL+"/r/acme/app/today"); code != http.StatusOK || !strings.Contains(body, checkingLine) {
		t.Fatalf("Today while the check hangs = %d\n%.1500s", code, body)
	}
	select {
	case <-host.entered:
	case <-t.Context().Done():
		t.Fatal("the check behind the frame never asked")
	}

	clock.Add(int64(time.Minute))
	app.App.ForgetRepo("acme", "app")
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
		t.Fatalf("the action after access was taken away = %d, want 404", resp.StatusCode)
	}

	active := func() time.Time {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		if p := q.paces["acme/app"]; p != nil {
			return p.active
		}
		return time.Time{}
	}
	before := active()
	clock.Add(int64(time.Minute))
	host.frameHangs.Store(true)
	got := fetchLater(c, srv.URL+"/r/acme/app/today")
	select { // the third visit waits on the earlier check
	case <-host.frameWaits:
	case <-t.Context().Done():
		t.Fatal("the third visit never waited")
	}
	app.App.ForgetRepo("acme", "app")
	host.mode.Store(appInstalled)
	host.stopHang() // the earlier check answers yes while the visit waits
	var p fetchedPage
	select {
	case p = <-got:
	case <-t.Context().Done():
		t.Fatal("the third visit never answered")
	}
	settleBackground(t, app)
	if !refusedPage(p.code, p.body) {
		t.Errorf("a visit that joined a check overtaken by a no = %d, want a refusal\n%.1500s", p.code, mainOf(p.body))
	}
	if !active().Equal(before) {
		t.Errorf("the stale yes counted as the repository's visit: active %v, was %v", active(), before)
	}
}

// A panic in the App's installation read (after the person's yes) counts
// as no answer too: the live check says no with an error, and the no is
// kept; nothing crashes.
func TestAccessInstallationPanicFailsClosed(t *testing.T) {
	t.Parallel()
	srv, app, c, host, _, answer := accessSite(t)
	confirm(t, srv, app, c, host, answer)
	app.App.ForgetRepo("acme", "app")
	host.mode.Store(appInstallPanics)
	r := requestAs(t, srv, c)
	out, err := app.visibleOr(r, []string{"acme/app"})
	if out["acme/app"] || err == nil {
		t.Errorf("access while the App's read panics = %v, err %v; want no, with an error", out["acme/app"], err)
	}
	key, _ := app.accessKey(r, "acme/app")
	a := &app.accessSeen
	a.mu.Lock()
	e := a.entryLocked(key, false)
	yes, no := e.yes, e.no
	a.mu.Unlock()
	if !yes.IsZero() || no.IsZero() {
		t.Errorf("after the panic: yes %v, no %v; want no yes and a no kept", yes, no)
	}
}

// hxGet asks u from c as htmx does and returns the answer and its body.
func hxGet(t *testing.T, c *http.Client, u string) (*http.Response, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, u, nil)
	req.Header.Set("HX-Request", "true")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp, string(b)
}

// refusedPage reports whether a page answered a refusal with nothing of
// the repository: not found, or, for a repository Mergepace knew, "Mergepace
// was removed from this repository" (removedPage).
func refusedPage(code int, body string) bool {
	if strings.Contains(body, savedToday) || strings.Contains(body, checkingLine) {
		return false
	}
	return code == http.StatusNotFound && strings.Contains(body, "acme/app on GitHub") ||
		code == http.StatusOK && strings.Contains(body, removedCard)
}

// mainOf is body from its <main> on, for a failure's message.
func mainOf(body string) string {
	if i := strings.Index(body, "<main"); i >= 0 {
		return body[i:]
	}
	return body
}

// A visit that joined a check, whose entry was then dropped past the cap and
// made again by a later no, must not be drawn from the check's older yes.
func TestJoinedCheckStaleYesAfterEvictionRefused(t *testing.T) {
	t.Parallel()
	srv, app, c, host, clock, answer := accessSite(t)
	answer()
	settleBackground(t, app)
	host.mode.Store(appHangs)
	host.frameHangs.Store(true)
	got := fetchLater(c, srv.URL+"/r/acme/app/today")
	select {
	case <-host.entered:
	case <-t.Context().Done():
		t.Fatal("the check behind the visit never asked")
	}
	select {
	case <-host.frameWaits:
	case <-t.Context().Done():
		t.Fatal("the visit never waited")
	}

	// The visit's entry is dropped past the cap while it waits.
	r := requestAs(t, srv, c)
	key, ok := app.accessKey(r, "acme/app")
	if !ok {
		t.Fatal("no access key")
	}
	a := &app.accessSeen
	a.mu.Lock()
	for i := range accessSeenKept {
		a.entryLocked("u999 acme/r"+itoa(i), true)
	}
	gone := a.entryLocked(key, false) == nil
	a.mu.Unlock()
	if !gone {
		t.Fatal("the entry wasn't dropped past the cap")
	}

	// Access is taken away: the action's live no lands on a new entry.
	clock.Add(int64(time.Minute))
	app.App.ForgetRepo("acme", "app")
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
		t.Fatalf("the action after access was taken away = %d, want 404", resp.StatusCode)
	}

	app.App.ForgetRepo("acme", "app")
	host.mode.Store(appInstalled)
	host.stopHang() // the older check answers yes while the visit waits
	var p fetchedPage
	select {
	case p = <-got:
	case <-t.Context().Done():
		t.Fatal("the visit never answered")
	}
	settleBackground(t, app)
	if !refusedPage(p.code, p.body) {
		t.Errorf("a visit whose entry was dropped, then refused, drew from an older yes = %d\n%.1500s", p.code, mainOf(p.body))
	}
}

// fetchedPage is a page fetched in the background by fetchLater.
type fetchedPage struct {
	code int
	body string
}

// fetchLater fetches addr in the background; its answer comes on the
// channel (code 0 and the error's text when the request failed).
func fetchLater(c *http.Client, addr string) <-chan fetchedPage {
	got := make(chan fetchedPage, 1)
	go func() { // no t here: not the test's goroutine
		resp, err := c.Get(addr)
		if err != nil {
			got <- fetchedPage{0, err.Error()}
			return
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		got <- fetchedPage{resp.StatusCode, string(b)}
	}()
	return got
}
