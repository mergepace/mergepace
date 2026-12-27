package web

import (
	"context"
	"errors"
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
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// Test while the repository's ID can't be read starts nothing: 503 with
// Retry-After and why (the ID), not the "Resume starts" of a starts
// pause (#1153). In Watch only it answers in the mode's own words.
func TestLauncherTestWhileRepoIDUnknown(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	h := &repoIDHost{}
	withRepoIDs(app, h)
	app.Settings.CurrentID = app.CurrentRepoID
	h.set("acme/app", "42")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
		t.Fatal(err)
	}
	k, _ := app.Launch.Kinds.KindFor("pasted")
	test := func() (int, string, string) {
		t.Helper()
		req, _ := http.NewRequest("POST", u+"/l-1/test", strings.NewReader(`{"repo":"acme/app"}`))
		req.Header.Set("Authorization", "Bearer "+sharedToken)
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get("Retry-After"), string(b)
	}

	h.set("acme/app", "")
	code, retry, body := test()
	if code != http.StatusServiceUnavailable || retry == "" || !strings.Contains(body, "No agents start for acme/app") ||
		!strings.Contains(body, "can't read this repository's ID") || !strings.Contains(body, "So Test started nothing") ||
		strings.Contains(body, "Resume starts") {
		t.Fatalf("ID unknown: %d (Retry-After %q) %s; want 503 with Retry-After saying the ID can't be read", code, retry, body)
	}

	h.set("acme/app", "42")
	code, _, body = test()
	if code != http.StatusConflict || !strings.Contains(body, "Resume starts") {
		t.Fatalf("starts paused: %d %s; want 409 saying to press Resume starts", code, body)
	}

	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	code, _, body = test()
	if code != http.StatusConflict || !strings.Contains(body, watchWords("acme/app")) || !strings.Contains(body, modeTurnOn) ||
		!strings.Contains(body, "So Test started nothing") || strings.Contains(body, "Resume starts") {
		t.Fatalf("Watch only: %d %s; want the mode's own words", code, body)
	}
	if calls := k.(*launcher.Fake).Calls(); len(calls) != 0 {
		t.Fatalf("%d starts, want 0", len(calls))
	}
}

// With no saved settings, a refused pause names the server's defaults,
// not saved settings the repository doesn't have.
func TestPauseRefusedByServerDefaults(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	app.Settings.Base.Tasks.StrongLabel = settings.From("acme/app", app.Settings.Base).Label // clashes with the task label
	_, err := app.setPause("acme/app", "octo", time.Time{}, mayPause)
	if err == nil || !strings.Contains(err.Error(), "Nothing was paused: ") || !strings.Contains(err.Error(), "server's default settings") ||
		strings.Contains(err.Error(), "saved settings need fixing") {
		t.Fatalf("refused pause: %v", err)
	}
	if _, saved := app.Settings.Get("acme/app"); saved {
		t.Fatal("a refused pause was saved")
	}
}

// idApp is a server reading repository IDs as runServe does (withRepoIDs),
// with acme/app's settings, edited by edit, saved for the repository with
// ID 42. The returned host says which repository has the name now: set it
// to "43" for a replaced repository, "" for an ID that can't be read.
func idApp(t *testing.T, edit func(*settings.Settings)) (*Server, *repoIDHost) {
	t.Helper()
	cfg := config.Default()
	// A code host that has nothing: the IDs come from h, and no test
	// reaches a real one.
	gh := githubtest.NewServer(t, http.NotFoundHandler())
	t.Cleanup(gh.Close)
	app, err := New(&github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Settings = &settings.Store{Base: cfg}
	h := &repoIDHost{}
	withRepoIDs(app, h)
	app.Settings.CurrentID = app.CurrentRepoID
	h.set("acme/app", "42")
	if _, _, err := app.Settings.Update("acme/app", edit); err != nil {
		t.Fatal(err)
	}
	if st, ok := app.Settings.Get("acme/app"); !ok || st.RepoID != "42" {
		t.Fatalf("saved %+v, %v; want ID 42", st, ok)
	}
	return app, h
}

// The pause is read for the repository with its current ID (#1124): a
// replaced repository isn't held by the old one's pause, and while the ID
// can't be read nothing is handed out, merged or started.
func TestPauseWhileRepoIDUnknown(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) {
		st.Paused = &settings.Pause{By: "octo", Since: time.Now().Add(-time.Hour)}
		st.StartsPaused = true
	})
	if res, held := app.pausedResult("acme/app"); !held || res.Why != WhyPaused {
		t.Fatalf("own pause: %+v %v", res, held)
	}

	h.set("acme/app", "43")
	if res, held := app.pausedResult("acme/app"); held {
		t.Fatalf("replaced: held by the old repository's pause: %+v", res)
	}
	if why := app.StartsPausedWhy("acme/app"); why != "" {
		t.Fatalf("replaced: starts held: %q", why)
	}
	if app.mergesPaused("acme/app") {
		t.Fatal("replaced: merges held by the old repository's pause")
	}

	h.set("acme/app", "")
	res, held := app.pausedResult("acme/app")
	if !held || res.Status != route.Wait || !strings.Contains(res.Reason, "can't read this repository's ID") || !strings.Contains(res.Reason, "ask again") {
		t.Fatalf("ID unknown: %+v %v; want wait saying to ask again", res, held)
	}
	if why := app.StartsPausedWhy("acme/app"); !strings.Contains(why, "No agents start") {
		t.Fatalf("ID unknown: starts %q; want held", why)
	}
	if !app.mergesPaused("acme/app") {
		t.Fatal("ID unknown: merges not held")
	}
	ans := mergeAnswer{Repo: "acme/app", Allowed: true, MergeWith: "x"}
	app.pauseMerge(&ans)
	if ans.Allowed || ans.MergeWith != "" || !strings.Contains(ans.Why, "Nothing merges") || ans.Needs != "Ask again in a few minutes." {
		t.Fatalf("ID unknown: can_merge %+v", ans)
	}
	if v := app.pauseViewOf("acme/app"); !strings.Contains(v.Text, "Nothing merges, starts or is handed out") || !v.Held || v.Paused {
		t.Fatalf("ID unknown: pause view %+v; want held, not paused", v)
	}
}

// A replaced repository has no saved settings of its own: a refused pause
// names the server's defaults, not the settings saved under the name for
// the repository before it.
func TestPauseRefusedForReplacedRepository(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) { st.ClaimMinutes = 45 })
	h.set("acme/app", "43")
	app.Settings.Base.Tasks.StrongLabel = settings.From("acme/app", app.Settings.Base).Label // clashes with the task label
	_, err := app.setPause("acme/app", "octo", time.Time{}, mayPause)
	if err == nil || !strings.Contains(err.Error(), "server's default settings") || strings.Contains(err.Error(), "saved settings need fixing") {
		t.Fatalf("refused pause: %v", err)
	}
}

// blockingIDs is a code host whose repository ID reads block until the
// test ends (a slow code host), counting them, behind a RepoIDs on a fake
// clock: advance moves it, so a kept ID can expire with no real wait.
type blockingIDs struct {
	mu    sync.Mutex
	clock time.Time
	reads int
	done  chan struct{}
}

func (b *blockingIDs) now() time.Time {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.clock
}

func (b *blockingIDs) advance(d time.Duration) {
	b.mu.Lock()
	b.clock = b.clock.Add(d)
	b.mu.Unlock()
}

func (b *blockingIDs) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reads
}

func (b *blockingIDs) fetch(ctx context.Context, owner, name string) (string, error) {
	b.mu.Lock()
	b.reads++
	b.mu.Unlock()
	select {
	case <-b.done:
	case <-ctx.Done():
	}
	return "", errors.New("unreachable")
}

// #3350: the pause banner on every tab reads the repository's ID only as
// kept, so with a code host that blocks and no kept ID fresh a page still
// shows at once, and a saved pause still shows its banner.
func TestPauseBannerNeverWaitsOnCodeHost(t *testing.T) {
	t.Parallel()

	until := time.Now().Add(24 * time.Hour)
	app, h := idApp(t, func(st *settings.Settings) {
		st.Paused = &settings.Pause{By: "octo", Since: time.Now().Add(-time.Hour), Until: until}
	})
	b := &blockingIDs{clock: time.Now(), done: make(chan struct{})}
	t.Cleanup(func() { close(b.done) })
	app.RepoIDs = &github.RepoIDs{Fetch: b.fetch, Now: b.now}
	h.set("acme/app", "42") // not asked: every read goes to b

	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/r/acme/app", nil)
	banner := func(form bool) *pauseBanner {
		t.Helper()
		return app.pauseBannerFor(req, "acme/app", form)
	}

	// No ID kept: the pause saved under the name, with no read.
	if p := banner(false); p == nil || !p.On || p.By != "octo" {
		t.Fatalf("no kept ID: banner %+v; want the saved pause", p)
	}
	// What every tab shows above its own content (page): the banner.
	if d := app.page(req, pageData{Repo: "acme/app", Tab: tabSetup}); d.Pause == nil || !d.Pause.On {
		t.Fatalf("page: pause %+v; want the banner", d.Pause)
	}
	if n := b.count(); n != 0 {
		t.Fatalf("the banner read the code host %d times; want none", n)
	}

	// The kept ID is the saved one's: its pause.
	app.RepoIDs.Set("acme/app", "42")
	if p := banner(false); p == nil || !p.On {
		t.Fatalf("kept ID: banner %+v; want the pause", p)
	}
	// Another repository has the name now: not its pause, and the Overview
	// offers the pause instead.
	app.RepoIDs.Set("acme/app", "43")
	if p := banner(true); p == nil || p.On || !p.Form {
		t.Fatalf("replaced: banner %+v; want the form, not the old pause", p)
	}
	// The kept ID expired: the name's saved pause again, still no read.
	b.advance(2 * github.RepoIDTTL)
	if p := banner(false); p == nil || !p.On {
		t.Fatalf("kept ID expired: banner %+v; want the saved pause", p)
	}
	// A pause whose "until" came isn't shown.
	app.Now = func() time.Time { return until.Add(time.Minute) }
	if p := banner(false); p != nil {
		t.Fatalf("ended: banner %+v; want none", p)
	}
	if n := b.count(); n != 0 {
		t.Fatalf("the banner read the code host %d times; want none", n)
	}
}

// #3350: merging, handing out and starting still read the repository's
// ID fresh from the code host, not the kept-ID-only read the banner uses.
// No ID is kept (withRepoIDs' clock moves on each read) and another
// repository has the name now: the banner shows the pause saved under the
// name, while each decision reads the ID (43) and isn't held by it. Under
// the kept-ID-only read they would hold, the ID unknown.
func TestPauseDecisionsReadIDFresh(t *testing.T) {
	t.Parallel()

	app, h := idApp(t, func(st *settings.Settings) {
		st.Paused = &settings.Pause{By: "octo", Since: time.Now().Add(-time.Hour)}
	})
	h.set("acme/app", "43")
	reads := func() int {
		h.mu.Lock()
		defer h.mu.Unlock()
		return h.n
	}
	req := httptest.NewRequest(http.MethodGet, "/r/acme/app/", nil)
	before := reads()
	if p := app.pauseBannerFor(req, "acme/app", false); p == nil || !p.On {
		t.Fatalf("banner %+v; want the pause saved under the name", p)
	}
	if n := reads(); n != before {
		t.Fatalf("the banner read the code host %d times; want none", n-before)
	}

	for _, d := range []struct {
		name string
		held func() bool
	}{
		{"hand-out", func() bool { _, held := app.pausedResult("acme/app"); return held }},
		{"merge", func() bool { return app.mergesPaused("acme/app") }},
		{"start", func() bool { return app.StartsPausedWhy("acme/app") != "" }},
	} {
		before := reads()
		if d.held() {
			t.Errorf("%s held by the old repository's pause: it didn't read the ID fresh", d.name)
		}
		if reads() == before {
			t.Errorf("%s didn't read the ID from the code host", d.name)
		}
	}
}
