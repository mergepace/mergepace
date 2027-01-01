package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/quiethours"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Settings saved by the pages never drop or add a pause; clearing keeps it.
func TestPauseKeptBySettings(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	st := app.Settings.For("acme/app")
	st.Paused = nil
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if app.Settings.For("acme/app").Paused == nil {
		t.Fatal("Set dropped the pause")
	}
	if err := app.Settings.ResetKeeping("acme/app", time.Now(), func(settings.Settings) (settings.Settings, bool) { return settings.Settings{}, false }); err != nil {
		t.Fatal(err)
	}
	if app.Settings.For("acme/app").Paused == nil {
		t.Fatal("clearing settings resumed")
	}
	other := settings.From("acme/other", app.Settings.Base)
	other.Paused = &settings.Pause{By: "x", Since: time.Now()}
	if err := app.Settings.Set(other); err != nil {
		t.Fatal(err)
	}
	if app.Settings.For("acme/other").Paused != nil {
		t.Fatal("Set added a pause")
	}
}

// On the pages: write access may pause, only admins resume; the banner
// shows on every tab; keys can't use the page addresses.
func TestPauseEverythingPages(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	post := func(path, bearer string, v url.Values) int {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/"+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp.StatusCode
	}
	page := func(path string) string {
		t.Helper()
		if path == "" {
			path = "/today"
		}
		if path == "/setup" {
			_, b := get(t, c, srv.URL+setupAt("acme/app"))
			return b
		}
		_, b := get(t, c, srv.URL+"/r/acme/app"+path)
		return b
	}

	set("read")
	if b := page(""); strings.Contains(b, `id="pause-open"`) || strings.Contains(page("/today?open=pause"), `>Pause</button>`) {
		t.Fatal("read access is offered the pause")
	}
	if code := post("pause", "", url.Values{}); code != http.StatusForbidden {
		t.Fatalf("read access paused: %d", code)
	}
	if code := post("pause", "tok", url.Values{}); code != http.StatusForbidden {
		t.Fatalf("a key on the page address: %d", code)
	}
	set("write")
	if b := page(""); !strings.Contains(b, `id="pause-open"`) {
		t.Fatal("write access isn't offered the pause")
	} else if p := panelOf(page("/today?open=pause")); strings.Contains(p, `<details class="pause-form"`) || !strings.Contains(p, `>Pause until I resume</button>`) || !strings.Contains(p, `name="until" value="" checked><span class="choice-title">Until I resume<`) {
		t.Fatalf("the pause isn't one button with its \"Until\" list shown:\n%s", p)
	}
	if code := post("pause", "", url.Values{"until": {"1h"}}); code != http.StatusSeeOther {
		t.Fatalf("write access pausing: %d", code)
	}
	p := app.Settings.For("acme/app").Paused
	if p == nil || p.By != "octo" || p.Until.IsZero() {
		t.Fatalf("saved pause %+v", p)
	}
	for _, tab := range []string{"", "/merging", "/agents", "/setup"} {
		b := page(tab)
		if tab == "" {
			// Today's paused card: who, until, what stops.
			if !strings.Contains(b, "octo paused everything") || !strings.Contains(b, "no merging, no new starts, no work handed out") || !strings.Contains(b, "Running agents stop at their next step.") {
				t.Fatalf("no paused card on Today")
			}
		} else if !strings.Contains(b, "Paused by octo since") || !strings.Contains(b, "Nothing merges or starts.") {
			t.Fatalf("no banner on %q", tab)
		}
	}
	if b := page(""); strings.Contains(b, "Resume now") || !strings.Contains(b, "Only an admin") {
		t.Fatal("write access is offered Resume")
	}
	if code := post("resume", "", nil); code != http.StatusForbidden {
		t.Fatalf("write access resumed: %d", code)
	}
	if code := post("pause", "", url.Values{"until": {""}}); code != http.StatusForbidden {
		t.Fatalf("write access changed until: %d", code)
	}
	set("admin")
	if b := page(""); !strings.Contains(b, ">Resume</button>") || strings.Contains(b, "Looser:") {
		t.Fatal("an admin isn't offered Resume")
	}
	if code := post("pause", "", url.Values{"until": {""}, "was": {pauseWas(app.Settings.For("acme/app").Paused)}}); code != http.StatusSeeOther || !app.Settings.For("acme/app").Paused.Until.IsZero() {
		t.Fatalf("admin changing until: %d", code)
	}
	if code := post("resume", "", nil); code != http.StatusSeeOther || app.Settings.For("acme/app").Paused != nil {
		t.Fatalf("admin resuming: %d", code)
	}
	if b := page("/merging"); strings.Contains(b, "Paused by") {
		t.Fatal("banner after resuming")
	}
	evs := pauseEvents(app)
	if len(evs) != 3 || evs[2].Agent != "octo" {
		t.Fatalf("events %+v", evs)
	}
	if got := eventText(evs[0]); !strings.Contains(got, "octo paused everything until") {
		t.Fatalf("activity text %q", got)
	}
}

// #1785: a person held for too many refused changes is told so, with when
// to try again, on pause and resume; a failed lookup still says GitHub
// couldn't be asked. Both are refused.
func TestPausePagesRefusedTooOften(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	setPerm := func(p string) { h.mu.Lock(); h.octo = p; h.mu.Unlock() }
	setPerm("admin")
	for _, path := range []string{"pause", "resume"} {
		// The message is worked out from the same refusal time the hold
		// records: a minute boundary between two reads of the clock must
		// not make the expected minute differ from the page's.
		refusedAt := holdForRefusals(app, "octo", 1)
		want := (&refusedTooOften{login: "octo", until: refusedAt.Add(refusedWindow)}).Msg()
		st, b := postPage(t, c, srv.URL, "/r/acme/app/"+path, url.Values{})
		if st != http.StatusServiceUnavailable || strings.TrimSpace(b) != want {
			t.Fatalf("%s while held: %d %q, want %q", path, st, b, want)
		}
		forgetPerms(app)
		setPerm("outage")
		st, b = postPage(t, c, srv.URL, "/r/acme/app/"+path, url.Values{})
		if st != http.StatusServiceUnavailable || strings.TrimSpace(b) != accessCheckFailed {
			t.Fatalf("%s during the outage: %d %q", path, st, b)
		}
		setPerm("admin")
	}
	if p := app.Settings.For("acme/app").Paused; p != nil {
		t.Fatalf("a refused press paused: %+v", p)
	}
}

// With script (#2983): Pause, Change and Resume answer with the header's
// pause block only, whatever happened (200, so htmx swaps it in); a
// refusal is said inside the block and changes nothing. Without script
// the same posts redirect, as the test above shows.
func TestPausePagesAnswerTheBlockOnly(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	set := func(perm string) {
		h.mu.Lock()
		h.octo = perm
		h.mu.Unlock()
		app.permMu.Lock()
		app.perms = nil
		app.permMu.Unlock()
	}
	post := func(path, from string, v url.Values) (int, string, http.Header) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/"+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Current-URL", srv.URL+"/r/acme/app"+from)
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b), resp.Header
	}
	onlyBlock := func(code int, body string, hdr http.Header) {
		t.Helper()
		if code != http.StatusOK || hdr.Get("Cache-Control") != "no-store" {
			t.Fatalf("answer %d, cache %q: %s", code, hdr.Get("Cache-Control"), body)
		}
		if !strings.HasPrefix(body, `<div id="pause-block"`) || strings.Contains(body, "<html") || strings.Contains(body, `class="tabs"`) {
			t.Fatalf("not the pause block alone: %s", body)
		}
	}

	set("read")
	code, body, hdr := post("pause", "", url.Values{})
	onlyBlock(code, body, hdr)
	if !strings.Contains(body, "Only people with write access to acme/app can pause it") || app.Settings.For("acme/app").Paused != nil {
		t.Fatalf("read access: %s", body)
	}

	set("write")
	code, body, hdr = post("pause", "", url.Values{"until": {"1h"}})
	onlyBlock(code, body, hdr)
	if !strings.Contains(body, "octo paused everything") || strings.Contains(body, "error-card") || app.Settings.For("acme/app").Paused == nil {
		t.Fatalf("pausing: %s", body)
	}
	if strings.Contains(body, "Resume now") || !strings.Contains(body, "Only an admin") {
		t.Fatalf("write access offered Resume: %s", body)
	}
	code, body, hdr = post("resume", "", nil)
	onlyBlock(code, body, hdr)
	if !strings.Contains(body, "Only the repository&#39;s admins can resume acme/app") || !strings.Contains(body, "octo paused everything") || app.Settings.For("acme/app").Paused == nil {
		t.Fatalf("write access resuming: %s", body)
	}

	set("admin")
	code, body, hdr = post("pause", "", url.Values{"until": {"nonsense"}})
	onlyBlock(code, body, hdr)
	if !strings.Contains(body, "Pick when the pause ends") || strings.Contains(body, "Go back") || !strings.Contains(body, "Then try again.") {
		t.Fatalf("bad until: %s", body)
	}
	// Resumed from another tab: no Pause form there, just an empty block.
	code, body, hdr = post("resume", "/merging", nil)
	onlyBlock(code, body, hdr)
	if app.Settings.For("acme/app").Paused != nil || strings.Contains(body, "Pause</button>") || strings.Contains(body, "Paused by") {
		t.Fatalf("resumed from Rules: %s", body)
	}
	// From Today the Pause form comes back.
	for _, today := range []string{"/today", ""} {
		post("pause", today, url.Values{"until": {""}})
		code, body, hdr = post("resume", today, nil)
		onlyBlock(code, body, hdr)
		if !strings.Contains(body, `id="pause-open"`) {
			t.Fatalf("resumed from Today (%q): %s", today, body)
		}
	}
}

// Today's paused card says who paused, until when and what stops, and
// Resume lists what comes back ("Looser:") before it resumes.
func TestPausedCardAndResumeLooser(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	for _, tc := range []struct {
		name string
		b    pauseBanner
		want []string
		not  []string
	}{
		{"until someone resumes", pauseBanner{Repo: "acme/app", On: true, Today: true, By: "octo", Since: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC), CanResume: true, Counted: true, Ready: 3, Tasks: 5},
			[]string{"Paused until someone resumes", "octo paused everything", "no merging, no new starts, no work handed out", "Running agents stop at their next step.",
				"Waiting while paused: 3 pull requests could merge, 5 tasks ready.", "Merging and starting agents come back: 3 pull requests can merge, and agents can start on 5 ready tasks.", ">Resume</button>"}, []string{"Looser:", "Resume now"}},
		{"until a time, nothing counted", pauseBanner{Repo: "acme/app", On: true, Today: true, By: "octo", Since: time.Date(2026, 11, 22, 12, 0, 0, 0, time.UTC), Until: time.Date(2026, 11, 22, 13, 0, 0, 0, time.UTC), CanResume: true},
			[]string{"Paused until ", "Merging and starting agents come back."}, []string{"Waiting while paused", "until someone resumes", "Looser:"}},
		{"not an admin", pauseBanner{Repo: "acme/app", On: true, Today: true, By: "octo", Since: time.Now()},
			[]string{"Only an admin of this repository can resume."}, []string{"Resume now", "Looser:"}},
	} {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "pauseblock", &tc.b)
		body := rec.Body.String()
		for _, w := range tc.want {
			if !strings.Contains(body, w) {
				t.Errorf("%s: lacks %q:\n%s", tc.name, w, body)
			}
		}
		for _, w := range tc.not {
			if strings.Contains(body, w) {
				t.Errorf("%s: has %q:\n%s", tc.name, w, body)
			}
		}
	}

	// The form says what it stops (the fix for main too) and offers "I
	// resume it" first.
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "pauseblock", &pauseBanner{Repo: "acme/app", Form: true})
	if body := rec.Body.String(); !strings.Contains(body, `hx-get="/r/acme/app/panel/pause"`) || !strings.Contains(body, ">Pause</a>") {
		t.Errorf("Today's control:\n%s", body)
	}
	rec = httptest.NewRecorder()
	app.render(rec, "repo", "pausefields", map[string]any{"Repo": "acme/app", "Until": pauseUntils(quiethours.Clock{At: time.Now()})})
	body := rec.Body.String()
	if !strings.Contains(body, `>Pause until I resume</button>`) || !strings.Contains(body, "The fix for main is held too, unless a person merges it.") ||
		strings.Index(body, `>Until I resume</span>`) < 0 || strings.Index(body, `>Until I resume</span>`) > strings.Index(body, `value="1h"`) {
		t.Errorf("pause form:\n%s", body)
	}
}

// Every end to pick says the day and time it means, on the person's own
// clock, tonight goes once it has passed, and "Change when it ends" starts at
// the end that is set (#1575).
func TestPauseEndsSayWhen(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	zone, ok := quiethours.ZoneNamed("America/Toronto")
	if !ok {
		t.Fatal("no such zone")
	}
	lines := func(at time.Time) string {
		var b strings.Builder
		for _, c := range pauseUntils(quiethours.Clock{Zone: zone, At: at}).Items {
			b.WriteString(c.Title + ": " + c.Line + "\n")
		}
		return b.String()
	}
	evening := time.Date(2026, 12, 29, 0, 30, 0, 0, time.UTC) // Monday, 19:30 there
	if got, want := lines(evening), "Until I resume: \nFor an hour: Mon Dec 28, 20:30\nUntil tomorrow morning: Tue Dec 29, 09:00\nUntil a day I pick: \nUntil 22:00 today: Mon Dec 28, 22:00\n"; got != want {
		t.Errorf("at 19:30:\n%s", got)
	}
	if got := lines(evening.Add(3*time.Hour + 28*time.Minute)); strings.Contains(got, "22:00") || !strings.Contains(got, "For an hour: Mon Dec 28, 23:58") {
		t.Errorf("at 22:58:\n%s", got)
	}
	// After midnight and before 9:00 the morning is this one's, not a day later.
	if got := lines(evening.Add(6 * time.Hour)); !strings.Contains(got, "Until this morning: Tue Dec 29, 09:00") { // 01:30 there
		t.Errorf("at 01:30:\n%s", got)
	}
	if got := pauseUntils(quiethours.Clock{At: evening}).Items[1].Line; got != "Tue Dec 29, 01:30 UTC" {
		t.Errorf("no zone named: %q", got)
	}

	b := pauseBanner{Repo: "acme/app", On: true, By: "octo", CanResume: true, Until: evening.Add(48 * time.Hour), Clock: quiethours.Clock{Zone: zone, At: evening}}
	form := func() string {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "pauseblock", &b)
		return rec.Body.String()
	}
	if got := form(); !strings.Contains(got, `<option value="date" selected>`) || !strings.Contains(got, `name="date" value="2026-12-30T19:30"`) || strings.Contains(got, `<option value="" selected>`) {
		t.Errorf("Change doesn't start at the end that is set:\n%s", got)
	}
	b.Until = time.Time{}
	if got := form(); !strings.Contains(got, `<option value="" selected>`) || strings.Contains(got, ` value="2`) {
		t.Errorf("Change of a pause with no end:\n%s", got)
	}
}

// Work says the repository is paused, with Resume for an admin, and promises
// no agent meanwhile; the panel says until when; and a press tells the rest
// of the page (#1575).
func TestWorkSaysPaused(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	at, _ := url.Parse(srv.URL)
	c.Jar.SetCookies(at, []*http.Cookie{{Name: zoneCookie, Value: "America/Toronto", Path: "/"}})
	page := func(path string) string {
		t.Helper()
		resp, err := c.Get(srv.URL + "/r/acme/app" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if got := page("/tasks"); strings.Contains(got, `id="pause-title"`) {
		t.Fatal("Work says paused before it is")
	}
	post := func(path string, v url.Values, panel bool) http.Header {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/"+path, strings.NewReader(v.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", srv.URL)
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Current-URL", srv.URL+"/r/acme/app/tasks")
		if panel {
			req.Header.Set("HX-Target", "panel")
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.Header
	}
	if got := post("pause", url.Values{"until": {"1h"}, "panel": {"/r/acme/app/panel/pause"}}, true).Get("HX-Trigger"); got != "mp:paused" {
		t.Fatalf("Pause in its panel tells the page %q", got)
	}
	zone, _ := quiethours.ZoneNamed("America/Toronto")
	until := app.Settings.For("acme/app").Paused.Until
	if got := page("/tasks"); !strings.Contains(got, "Paused by octo since") || !strings.Contains(got, "until "+string(when(until))) || !strings.Contains(got, ">Resume</button>") || strings.Contains(got, "in its turn") {
		t.Fatalf("Work while paused:\n%s", got)
	}
	if got := page("/today?open=pause"); !strings.Contains(got, "Paused until "+until.In(zone).Format("Mon Jan 2, 15:04")+"<") {
		t.Fatalf("the panel while paused:\n%s", got)
	}
	if got := post("resume", nil, false).Get("HX-Trigger"); got != "mp:paused" {
		t.Fatalf("Resume tells the page %q", got)
	}
	if got := post("pause", url.Values{"until": {"nonsense"}}, false).Get("HX-Trigger"); got != "" {
		t.Fatalf("a refused pause tells the page %q", got)
	}

	// The cards: nothing is next in line while paused, and the row of the
	// pause goes with it.
	d := liveData{Repo: "acme/app", Paused: true}
	if note, _ := workQueueNote(d, route.Queued{}, 0); note != pausedNote {
		t.Errorf("a ready task says %q", note)
	}
	if got := workEmpty(d, "", "agent-ready").Text; !strings.Contains(got, "while the repository is paused") {
		t.Errorf("empty board says %q", got)
	}
	cached := []stuckLine{{Kind: stuck.PausedWork, Refs: []string{"#1"}}, {Kind: stuck.PausedWork, Fix: stuck.ResumeStartsFix}}
	d.Stuck, d.Waiting = cached, 2
	if d.dropPaused(); len(d.Stuck) != 1 || d.Waiting != 1 || len(cached) != 2 || cached[0].Refs == nil {
		t.Errorf("after Resume: %+v, %d waiting, cached %+v", d.Stuck, d.Waiting, cached)
	}
}
