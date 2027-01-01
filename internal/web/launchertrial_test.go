package web

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// A broken launcher gets a Test start on its own once its trial is due
// (#2448); a paused one, a working one and any while starts are paused
// don't, and a trial isn't repeated before the next wait.
func TestTryBrokenLaunchers(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Now()
	broken := sealedLauncher(t, app, "l-1", "acme/app")
	broken.Broken = launcher.BrokenReason
	pausedBroken := sealedLauncher(t, app, "l-2", "acme/app")
	pausedBroken.Broken, pausedBroken.Paused = launcher.BrokenReason, true
	working := sealedLauncher(t, app, "l-3", "acme/app")
	db.saved["l-1"], db.saved["l-2"], db.saved["l-3"] = broken, pausedBroken, working
	ls := []launcher.Launcher{broken, pausedBroken, working}
	db.starts = []launcher.Start{
		sentStart("acme/app", "s-1111111111", "l-1", now.Add(-2*time.Hour)),
		sentStart("acme/app", "s-2222222222", "l-2", now.Add(-2*time.Hour)),
	}
	k, _ := app.Launch.Kinds.KindFor("pasted")
	fake := k.(*launcher.Fake)
	try := func() {
		app.TryBrokenLaunchers(context.Background(), "acme/app", ls, append([]launcher.Start(nil), db.starts...))
	}

	// Starts paused: nothing is tried.
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
		t.Fatal(err)
	}
	try()
	if n := len(fake.Calls()); n != 0 {
		t.Fatalf("%d starts while starts are paused, want none", n)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = false }); err != nil {
		t.Fatal(err)
	}

	// Only l-1 is tried, as Test would.
	try()
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Launcher.ID != "l-1" || calls[0].Request.Reason != testReason {
		t.Fatalf("calls %+v, want one Test start of l-1", calls)
	}
	if st := db.start("acme/app", calls[0].Request.StartID); st.Rule != testRule || st.LauncherID != "l-1" {
		t.Fatalf("trial start recorded as %+v", st)
	}

	// Its own start is the newest now: no second trial yet.
	try()
	if n := len(fake.Calls()); n != 1 {
		t.Fatalf("%d starts after a second run, want still 1", n)
	}

	// Two broken launchers due at once: one trial per run.
	other := sealedLauncher(t, app, "l-4", "acme/app")
	other.Broken = launcher.BrokenReason
	db.saved["l-4"] = other
	app.TryBrokenLaunchers(context.Background(), "acme/app", []launcher.Launcher{other, broken}, nil)
	if calls := fake.Calls(); len(calls) != 2 || calls[1].Launcher.ID != "l-4" {
		t.Fatalf("calls %+v, want one more, of l-4", calls)
	}
}

// The Agents page's Test button (#1979): an admin's press starts a Test
// run of the launcher and comes back with a note; a key, an empty or
// unknown launcher, and someone without admin access start nothing.
func TestLauncherTestPage(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	l := sealedLauncher(t, app, "l-1", "acme/app")
	l.Broken = launcher.BrokenReason
	db.saved["l-1"] = l
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	post := func(site, bearer string, v url.Values) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, site+"/r/acme/app/agents/test", strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", site)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode, resp.Header.Get("Location")
	}
	k, _ := app.Launch.Kinds.KindFor("pasted")
	fake := k.(*launcher.Fake)

	if code, _ := post(site, sharedToken, url.Values{"launcher": {"l-1"}}); code != http.StatusForbidden {
		t.Fatalf("a key on the page address: %d", code)
	}
	if code, _ := post(site, "", url.Values{"launcher": {" "}}); code != http.StatusUnprocessableEntity {
		t.Fatalf("no launcher: %d", code)
	}
	if code, _ := post(site, "", url.Values{"launcher": {"l-9"}}); code != http.StatusNotFound {
		t.Fatalf("unknown launcher: %d", code)
	}
	if n := len(fake.Calls()); n != 0 {
		t.Fatalf("%d starts from refused presses", n)
	}
	code, loc := post(site, "", url.Values{"launcher": {"l-1"}})
	calls := fake.Calls()
	if code != http.StatusSeeOther || loc != "/r/acme/app/agents?tested=1" || len(calls) != 1 || calls[0].Launcher.ID != "l-1" || calls[0].Request.Reason != testReason {
		t.Fatalf("admin's press: %d %q, calls %+v", code, loc, calls)
	}
	if st := db.start("acme/app", calls[0].Request.StartID); st.Rule != testRule {
		t.Fatalf("start recorded as %+v", st)
	}
	_, body := getTeam(t, http.DefaultClient, site+"/r/acme/app/agents?tested=1")
	if !strings.Contains(body, "Mergepace sent a test run.") {
		t.Error("the page doesn't say the test run was sent")
	}

	// The launcher refuses the run: the page says so, not "sent".
	fake.SetOutcome(launcher.Outcome{Result: launcher.ResultFailed, Detail: "token expired"}, nil)
	if code, loc := post(site, "", url.Values{"launcher": {"l-1"}}); code != http.StatusBadGateway || loc != "" {
		t.Fatalf("refused run: %d %q, want 502 and no redirect", code, loc)
	}

	// Write access isn't enough: testing is for admins.
	srv, sApp, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "write"
	h.mu.Unlock()
	forgetPerms(sApp)
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/agents/test", strings.NewReader("launcher=l-1"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", srv.URL)
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("write access: %d, want 403", resp.StatusCode)
	}
}

// #2584: a launcher just added is started once as a test, without a task,
// and that start never uses the day's budget.
func TestNewLauncherIsTestedOnce(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	app.Launch.testNow = true
	k, _ := app.Launch.Kinds.KindFor("pasted")
	fake := k.(*launcher.Fake)
	code, body := call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`","secret":"tok-123"}`)
	if code != http.StatusCreated {
		t.Fatalf("add: %d %s", code, body)
	}
	calls := fake.Calls()
	if len(calls) != 1 || calls[0].Request.Reason != testReason || calls[0].Request.Task != "" {
		t.Fatalf("calls %+v, want one test start with no task", calls)
	}
	if st := db.start("acme/app", calls[0].Request.StartID); st.Rule != testRule || st.Task != "" {
		t.Fatalf("start recorded as %+v", st)
	}
	if strings.Contains(body, "tok-123") && !strings.Contains(body, "secret") {
		t.Fatal("the answer shows the secret")
	}

	v := budgetOf(t, app, db)
	if v.StartsToday != 0 {
		t.Fatalf("a test start used %d of the day's starts", v.StartsToday)
	}
}

// The web's test rule is the one dispatch leaves out of the budget.
func TestTestRuleIsDispatchs(t *testing.T) {
	t.Parallel()

	if testRule != dispatch.RuleTest {
		t.Fatalf("testRule %q, dispatch.RuleTest %q", testRule, dispatch.RuleTest)
	}
}

func budgetOf(t *testing.T, app *Server, db *fakeLaunchers) budgetView {
	t.Helper()
	starts, _ := db.RecentStarts(context.Background(), "acme/app", time.Now().Add(-48*time.Hour))
	return app.budgetOf(context.Background(), "acme/app", nil, starts)
}

// No test start while starts are paused.
func TestNewLauncherNotTestedWhilePaused(t *testing.T) {
	t.Parallel()

	app, u, _ := launcherServer(t)
	app.Launch.testNow = true
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
		t.Fatal(err)
	}
	k, _ := app.Launch.Kinds.KindFor("pasted")
	call(t, "POST", u, sharedToken, `{"repo":"acme/app","kind":"pasted","role":"builder","url":"`+fakeURL+`","secret":"tok-123"}`)
	if n := len(k.(*launcher.Fake).Calls()); n != 0 {
		t.Fatalf("%d starts while paused", n)
	}
}

func TestLauncherTestRow(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	test := func(ago time.Duration, res launcher.Result, called bool) launcher.Start {
		st := launcher.Start{ID: "s-1", LauncherID: "l-1", Rule: testRule, At: now.Add(-ago), Result: res}
		if called {
			st.CalledIn = st.At.Add(time.Minute)
		}
		return st
	}
	for _, c := range []struct {
		name   string
		starts []launcher.Start
		detail string
		status string
		has    string
	}{
		{"none", nil, "", statusNotTested, "Press Test"},
		{"other launcher", []launcher.Start{{LauncherID: "l-2", Rule: testRule, At: now}}, "", statusNotTested, "Press Test"},
		{"testing", []launcher.Start{test(time.Minute, launcher.ResultSent, false)}, "", statusTesting, "updates"},
		{"connected", []launcher.Start{test(time.Hour, launcher.ResultSent, true)}, "", statusConnected, "called back at"},
		{"opening the code", []launcher.Start{test(2*time.Minute, launcher.ResultSent, true)}, "", statusTesting, "opening the code"},
		{"no call-back", []launcher.Start{test(time.Hour, launcher.ResultSent, false)}, "", statusNoCallBack, "start_info"},
		{"bad token", []launcher.Start{test(time.Minute, launcher.ResultFailed, false)}, "The token was refused; it may have been regenerated on claude.ai. Paste the new one.", statusTestFailed, "token is wrong"},
		{"bad address", []launcher.Start{test(time.Minute, launcher.ResultFailed, false)}, "Claude Code answered 404.", statusTestFailed, "address is wrong"},
		{"newest wins", []launcher.Start{test(time.Hour, launcher.ResultFailed, false), test(time.Minute, launcher.ResultSent, false)}, "", statusTesting, ""},
	} {
		status, detail, _ := launcherTestRow("l-1", c.starts, now, func(string) string { return c.detail })
		if status != c.status || !strings.Contains(detail, c.has) {
			t.Errorf("%s: %q %q, want %q with %q", c.name, status, detail, c.status, c.has)
		}
	}
}

// #2979: Test answers an htmx post with the launcher's row only, with the
// note above it (and a problem the same way); without script it redirects
// as before.
func TestLauncherTestRowHX(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	l := sealedLauncher(t, app, "l-1", "acme/app")
	l.Broken = launcher.BrokenReason
	db.saved["l-1"] = l
	site := strings.TrimSuffix(u, "/api/v1/launchers")
	const path = "/r/acme/app/agents/test"

	code, hd, body := postHX(t, http.DefaultClient, site, path, url.Values{"launcher": {"l-1"}})
	onlyRow(t, code, hd, body, testedNotice, `hx-post="/r/acme/app/agents/test"`)
	if code, hd, body := postHX(t, http.DefaultClient, site, path, url.Values{"launcher": {"l-9"}}); code != http.StatusOK || hd.Get("HX-Redirect") != "/r/acme/app/agents?rowfail=gone" || strings.Contains(body, "agent-slot") {
		t.Fatalf("unknown launcher: %d %v %s", code, hd, body)
	}
	if code, _ := postPage(t, http.DefaultClient, site, path, url.Values{"launcher": {"l-1"}}); code != http.StatusSeeOther {
		t.Fatalf("no script: %d", code)
	}
}

// #3247: the Test notice says the row updates by itself (it does), not
// "Reload to see it".
func TestTestedNoticeSaysRowUpdates(t *testing.T) {
	t.Parallel()
	if strings.Contains(testedNotice, "Reload") || !strings.Contains(testedNotice, "updates by itself") {
		t.Fatalf("notice %q", testedNotice)
	}
}

// #3247: an admin's Test goes in What happened with their login, as pause
// and resume do; a refused press and Mergepace's own trial of a broken
// launcher leave no line.
func TestLauncherTestLogged(t *testing.T) {
	t.Parallel()
	site, app, db, browser, _ := runsAsSite(t)
	tested := func() []events.Event {
		var out []events.Event
		for _, e := range app.Events.Recent("acme/app", 100) {
			if e.Kind == events.LauncherTested {
				out = append(out, e)
			}
		}
		return out
	}
	kinds := new(launcher.Registry)
	kinds.Register(&launcher.Fake{KindName: "pasted", Pasted: true})
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	app.Launch.Sealer, app.Launch.Kinds = sealer, kinds
	l := sealedLauncher(t, app, "l-4", "acme/app")
	l.Broken = launcher.BrokenReason
	db.saved["l-4"] = l

	if code, _ := postPage(t, browser, site.URL, "/r/acme/app/agents/test", url.Values{"launcher": {"l-9"}}); code != http.StatusNotFound {
		t.Fatalf("unknown launcher: %d", code)
	}
	app.TryBrokenLaunchers(context.Background(), "acme/app", []launcher.Launcher{l}, nil)
	if evs := tested(); len(evs) != 0 {
		t.Fatalf("logged before any press: %+v", evs)
	}

	if code, _ := postPage(t, browser, site.URL, "/r/acme/app/agents/test", url.Values{"launcher": {"l-4"}}); code != http.StatusSeeOther {
		t.Fatalf("admin's press: %d", code)
	}
	evs := tested()
	if len(evs) != 1 || evs[0].Agent != "octo" || evs[0].Launcher != "l-4" {
		t.Fatalf("tested events %+v, want one by octo for l-4", evs)
	}
	if got, want := eventText(evs[0]), "octo tested a builder launcher"; got != want {
		t.Fatalf("What happened reads %q, want %q", got, want)
	}
}

// sharedTrialDB is the fake launcher store with a launcher lock shared by
// every repository, and starts read in every repository, as store.DB has.
type sharedTrialDB struct {
	*fakeLaunchers
	lock sync.Mutex
}

func (d *sharedTrialDB) WithLauncherLock(ctx context.Context, _ string, fn func(context.Context) error) error {
	d.lock.Lock()
	defer d.lock.Unlock()
	return fn(ctx)
}

func (d *sharedTrialDB) SharedStarts(_ context.Context, ids []string, since time.Time) ([]launcher.Start, error) {
	d.fakeLaunchers.mu.Lock()
	defer d.fakeLaunchers.mu.Unlock()
	var out []launcher.Start
	for _, s := range d.starts {
		for _, id := range ids {
			if s.LauncherID == id && !s.At.Before(since) {
				out = append(out, s)
			}
		}
	}
	return out, nil
}

// A broken launcher set at an organization gets one trial at a time: two
// repositories running at once, each with the starts it read before the
// other tried, send one Test start between them (#3586).
func TestTryBrokenLaunchersSharedGetsOneTrial(t *testing.T) {
	t.Parallel()

	app, _, fake := launcherServer(t)
	db := &sharedTrialDB{fakeLaunchers: fake}
	app.Launch.Store = db
	now := time.Now()
	org := sealedLauncher(t, app, "l-1", "acme/app")
	org.Broken = launcher.BrokenReason
	org.Level, org.LevelKey, org.Host = launcher.LevelOrg, "github.com:1", "github.com"
	fake.saved["l-1"] = org
	fake.starts = []launcher.Start{sentStart("acme/app", "s-1111111111", "l-1", now.Add(-2*time.Hour))}
	stale := append([]launcher.Start(nil), fake.starts...)
	k, _ := app.Launch.Kinds.KindFor("pasted")
	kind := k.(*launcher.Fake)

	var wg sync.WaitGroup
	for _, repo := range []string{"acme/app", "acme/web"} {
		l := org
		l.Repo = repo // a launcher at a level is labelled with the repository for its run
		wg.Add(1)
		go func() {
			defer wg.Done()
			app.TryBrokenLaunchers(context.Background(), repo, []launcher.Launcher{l}, stale)
		}()
	}
	wg.Wait()
	if n := len(kind.Calls()); n != 1 {
		t.Fatalf("%d trial starts from two repositories, want 1", n)
	}
}
