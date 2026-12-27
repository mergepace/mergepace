package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/web/ui"
)

// Mergepace's own UTC times in a page's message are put in <time> tags, so
// the page shows them in the viewer's time zone (#1264); the rest of the
// text is escaped and reads as before.
func TestLocalTimes(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 9, 23, 50, 0, 0, time.UTC)
	for _, c := range []struct{ in, want string }{
		{"Paused since " + whenText(now.Add(-48*time.Hour)) + ".",
			`Paused since <time datetime="2026-11-07T23:50:00Z">Sat Nov 7, 23:50 UTC</time>.`},
		// The year is the one nearest now, across New Year too.
		{"until " + whenText(time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)),
			`until <time datetime="2027-01-02T09:00:00Z">Sat Jan 2, 09:00 UTC</time>`},
		{"replace it before 16 Nov 09:30 UTC.",
			`replace it before <time datetime="2026-11-16T09:30:00Z">16 Nov 09:30 UTC</time>.`},
		// A time alone is the nearest one: just after midnight is tomorrow.
		{"used up until 00:10 UTC (in 20 min). Numbers are from 23:41 UTC.",
			`used up until <time datetime="2026-11-10T00:10:00Z" data-time-only>00:10 UTC</time> (in 20 min). ` +
				`Numbers are from <time datetime="2026-11-09T23:41:00Z" data-time-only>23:41 UTC</time>.`},
		// Escaped, and a weekday that doesn't fit the date (Nov 9, 2026 is a
		// Monday) stays text.
		{`<b>"x"</b> on Tue Nov 9, 10:00 UTC`, `&lt;b&gt;&#34;x&#34;&lt;/b&gt; on Tue Nov 9, 10:00 UTC`},
		// A weekday that fits only a year far from now stays text: Mon Dec
		// 1 is in 2025, 343 days back, not in 2026 (a Tuesday).
		{"made Mon Dec 1, 10:00 UTC", "made Mon Dec 1, 10:00 UTC"},
		// A date whose weekday fits, but more than half a year (183 days)
		// from now, stays text: Fri May 1 is 2026, 192 days back.
		{"made Fri May 1, 10:00 UTC", "made Fri May 1, 10:00 UTC"},
		// A past time ("since", "are from") is the latest one not after
		// now: "since 1 May" is May 1, 2026, 192 days back (May 1, 2027
		// would be nearer), so it stays text.
		{"stuck since 1 May 10:00 UTC", "stuck since 1 May 10:00 UTC"},
		// A clock that follows a date in another form is part of that date:
		// not read as today's.
		{"merged Nov 1, 14:02 UTC", "merged Nov 1, 14:02 UTC"},
		{"merged 2026-11-01 15:04 UTC", "merged 2026-11-01 15:04 UTC"},
		{"no time here", "no time here"},
	} {
		if got := string(localTimes(c.in, now)); got != c.want {
			t.Errorf("localTimes(%q)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}

// A past time alone ("since 00:30 UTC", "Numbers are from …") is never
// after now: read at 23:00 UTC, "since 00:30 UTC" is today's 00:30, not
// tomorrow's, which is nearer (#1270). A time that isn't past still takes
// the nearest.
func TestLocalTimesPast(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 9, 23, 0, 0, 0, time.UTC)
	for _, c := range []struct{ in, want string }{
		{"Waiting since 00:30 UTC.", `Waiting since <time datetime="2026-11-09T00:30:00Z" data-time-only>00:30 UTC</time>.`},
		{"Since 00:30 UTC.", `Since <time datetime="2026-11-09T00:30:00Z" data-time-only>00:30 UTC</time>.`},
		{"Numbers are from 00:30 UTC.", `Numbers are from <time datetime="2026-11-09T00:30:00Z" data-time-only>00:30 UTC</time>.`},
		// A moment after now still counts as now, not yesterday.
		{"since 23:00 UTC", `since <time datetime="2026-11-09T23:00:00Z" data-time-only>23:00 UTC</time>`},
		// The Agents page's past times (pastClock, #1430): today's, not
		// tomorrow's, all day.
		{"#15 was given back at 00:30 UTC", `#15 was given back at <time datetime="2026-11-09T00:30:00Z" data-time-only>00:30 UTC</time>`},
		{"approved #123456 at 00:30 UTC", `approved #123456 at <time datetime="2026-11-09T00:30:00Z" data-time-only>00:30 UTC</time>`},
		{"Its access key was cancelled at 00:30 UTC", `Its access key was cancelled at <time datetime="2026-11-09T00:30:00Z" data-time-only>00:30 UTC</time>`},
		{"Its access key ended at 00:30 UTC", `Its access key ended at <time datetime="2026-11-09T00:30:00Z" data-time-only>00:30 UTC</time>`},
		{"last asked at 00:30 UTC", `last asked at <time datetime="2026-11-09T00:30:00Z" data-time-only>00:30 UTC</time>`},
		// Not past: the nearest, tomorrow.
		{"until 00:30 UTC", `until <time datetime="2026-11-10T00:30:00Z" data-time-only>00:30 UTC</time>`},
		// A date: the latest year not after now (Jan 2 is 311 days back in
		// 2026 and 54 ahead in 2027, so it stays text), and one that fits.
		{"since 2 Jan 09:00 UTC", "since 2 Jan 09:00 UTC"},
		{"since 1 Oct 09:00 UTC", `since <time datetime="2026-10-01T09:00:00Z">1 Oct 09:00 UTC</time>`},
	} {
		if got := string(localTimes(c.in, now)); got != c.want {
			t.Errorf("localTimes(%q)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}

// Every whenText within months of now comes back as the same time.
func TestLocalTimesReadsWhenText(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	for d := -150 * 24 * time.Hour; d <= 150*24*time.Hour; d += 37 * time.Hour {
		at := now.Add(d).Truncate(time.Minute)
		want := `<time datetime="` + at.Format(time.RFC3339) + `">` + whenText(at) + `</time>`
		if got := string(localTimes(whenText(at), now)); got != want {
			t.Fatalf("%v: got %s, want %s", at, got, want)
		}
	}
}

// The page script shows a <time data-time-only> as a time alone, but only
// when it falls on the viewer's own today: otherwise with its day.
func TestTimeScriptTimeOnly(t *testing.T) {
	t.Parallel()

	if !strings.Contains(timeScript, `hasAttribute("data-time-only")&&d.toDateString()===new Date().toDateString()?d.toLocaleTimeString`) {
		t.Fatal("timeScript doesn't show time-only times as a time, with the day when it isn't the viewer's today")
	}
}

// The Stuck now card shows the times in its lines in the viewer's time
// zone (#1270).
func TestLocalTimesInStuckNow(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	at := whenText(time.Now().Add(time.Hour))
	d := liveData{Repo: "acme/app", Stuck: []stuckLine{
		{Item: stuck.Item{Kind: stuck.MergeFailed, Ref: "#42", Since: time.Now(), Why: "Not merged: paused until " + at + ".", Fix: "Resume, or wait until " + at + "."}, URL: "https://github.com/acme/app/pull/42"},
		{Item: stuck.Item{Kind: stuck.MergeFailed, Ref: "acme/app", Since: time.Now(), Why: "Held until " + at + ".", Fix: "Wait until " + at + "."}},
	}}
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", d)
	page := rec.Body.String()
	timeTagIn(t, page, "Not merged: paused until ")
	timeTagIn(t, page, "Resume, or wait until ")
	timeTagIn(t, page, "Held until ")
	timeTagIn(t, page, "Wait until ")
}

// timeTagIn fails unless the part of page from after onward shows a time
// as <time datetime=…> before the end of its paragraph, list item, cell
// or span (#1264), and says whether it is a time alone (data-time-only).
func timeTagIn(t *testing.T, page, after string) (timeOnly bool) {
	t.Helper()
	i := strings.Index(page, after)
	if i < 0 {
		t.Fatalf("no %q on the page:\n%s", after, page)
	}
	rest := page[i:]
	for _, end := range []string{"</p>", "</li>", "</td>", "</span>"} {
		if j := strings.Index(rest, end); j >= 0 {
			rest = rest[:j]
		}
	}
	tag := regexp.MustCompile(`<time datetime="[0-9T:Z-]+"( data-time-only)?>`).FindStringSubmatch(rest)
	if tag == nil {
		t.Fatalf("the time after %q isn't in the viewer's time zone: %s", after, rest)
	}
	return tag[1] != ""
}

// The merge stop's time shows in the viewer's time zone on the Overview's
// live line and the Rules tab's stop card.
func TestLocalTimesOnTheMergeStop(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	setBrake(t, app, 0, mergerule.StopUntilPerson)
	breakAfter(app, true, time.Minute, 10*time.Minute)
	_, live := get(t, c, srv.URL+"/r/acme/app/live")
	timeTagIn(t, live, `id="merge-brake"`)
	_, rules := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	timeTagIn(t, rules, `<h2 id="merge-stop-title">Mergepace stopped merging here</h2>`)
}

// The "check a pull request" answer shows the times in its Why and Needs
// in the viewer's time zone. The page's own check adds no pause or stop
// words today, so the form is drawn with an answer that has times.
func TestLocalTimesInTheTryAnswer(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	at := whenText(time.Now().Add(time.Hour))
	f := &mergeForm{Repo: "acme/app", Answers: &answersView{Repo: "acme/app"}, TryPR: 42, Try: &mergeAnswer{PR: 42,
		Why: "Everything is paused until " + at + ".", Needs: "Resume, or wait until " + at + "."}}
	var out strings.Builder
	if err := app.pageTemplates("rules").ExecuteTemplate(&out, "merge-form", pageData{Repo: "acme/app", Merge: f}); err != nil {
		t.Fatal(err)
	}
	timeTagIn(t, out.String(), "Pull request #42: can't be merged yet.</strong> Everything is paused until ")
	timeTagIn(t, out.String(), "<p>Resume, or wait until ")
}

// A pause's "until" shows in the viewer's time zone in What happened.
func TestLocalTimesInActivity(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	if _, err := app.setPause("acme/app", "octo", time.Now().Add(time.Hour), mayPause); err != nil {
		t.Fatal(err)
	}
	_, page := get(t, c, srv.URL+"/r/acme/app/today")
	if timeTagIn(t, page, "octo paused everything until ") {
		t.Fatal("a pause's until is a day and time, not a time alone")
	}
}

// The settings' API use line (on the Merging page) shows its reset time in
// the viewer's time zone, as a time alone.
func TestLocalTimesInAPIUse(t *testing.T) {
	t.Parallel()

	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	app.Router.Src = useSource{Source: app.Router.Src, use: github.HourUse{Calls: map[string]int{"page": 10}, Limit: 5000, Remaining: 4990, Reset: useReset}}
	_, page := get(t, c, srv.URL+"/r/acme/app/rules?open=more")
	if !timeTagIn(t, page, "4,990 left until ") {
		t.Fatal("the reset time isn't marked as a time alone")
	}
}

// The access key list's "replace it before …" and the notice after a
// cancel show their times in the viewer's time zone.
func TestLocalTimesOnAccessKeys(t *testing.T) {
	t.Parallel()

	app, srv := tokenServer(t)
	code, body := tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens", "", url.Values{"repo": {"acme/app"}})
	i := strings.Index(body, agenttoken.Prefix)
	if code != http.StatusOK || i < 0 {
		t.Fatalf("make: %d", code)
	}
	cl, err := app.Tokens.Check(body[i:i+strings.IndexAny(body[i:], "<\n ")], time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_, body = tokenForm(t, http.DefaultClient, srv.URL+"/connect/tokens/cancel", "", url.Values{"token": {cl.Nonce}})
	timeTagIn(t, body, "<strong>Done.</strong> The access key for acme/app made ")

	// A repository-owned key whose maker lost admin a day ago (drawn
	// directly: the test host can't say who lost admin).
	page := pageData{Repo: "acme/app", Tab: tabAgents, TokensOn: true, TokenList: []tokenRow{{Nonce: "n1", Repo: "acme/app", By: "rev", Owned: true, Made: time.Now(), Expires: time.Now().Add(time.Hour),
		Stopped: "Made by rev, who no longer has admin access: replace it before " + time.Now().Add(6*24*time.Hour).UTC().Format("2 Jan 15:04 UTC") + "."}}}
	var out strings.Builder
	if err := app.pageTemplates("agents").ExecuteTemplate(&out, "keys", page); err != nil {
		t.Fatal(err)
	}
	timeTagIn(t, out.String(), "replace it before ")
}

// fakeLimit is an integration.Limit with a fixed sentence.
type fakeLimit struct{}

func (fakeLimit) Error() string              { return "limit" }
func (fakeLimit) LimitedUntil() time.Time    { return time.Time{} }
func (fakeLimit) LimitText(time.Time) string { return "The limit is used up." }

// "Numbers are from" a last good read on another UTC day writes the date,
// so a read about a day old never shows as today's (pastGrace lets a
// time alone be up to 15 minutes ahead).
func TestNumbersAreFromAnotherDay(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 10, 0, 5, 0, 0, time.UTC)
	s := &Server{Now: func() time.Time { return now }}
	for _, c := range []struct {
		ok   time.Time
		want string
	}{
		{now.Add(-23*time.Hour - 55*time.Minute), `Numbers are from <time datetime="2026-11-09T00:10:00Z">Mon Nov 9, 00:10 UTC</time> (23 hours ago) and update after the reset; agents keep the tasks they hold.`},
		{now.Add(-3 * time.Minute), `Numbers are from <time datetime="2026-11-10T00:02:00Z" data-time-only>00:02 UTC</time> (3 minutes ago) and update after the reset; agents keep the tasks they hold.`},
	} {
		s.hostSeen = map[string]hostEntry{"acme/app": {okAt: c.ok}}
		if got := string(localTimes(s.limitBanner("acme/app", fakeLimit{}), now)); !strings.HasSuffix(got, c.want) {
			t.Errorf("okAt %v:\n got %s\nwant …%s", c.ok, got, c.want)
		}
	}
}

// A clock in a page message is read as a time alone unless it is part of
// a date or a longer clock; a number before it ("#1 14:02 UTC") isn't a
// date. A past time alone a few minutes after now (another server copy's
// clock ahead) is still today's, not yesterday's (#1302).
func TestLocalTimesClockParts(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 9, 23, 0, 0, 0, time.UTC)
	for _, c := range []struct{ in, want string }{
		{"#1 14:02 UTC", `#1 <time datetime="2026-11-09T14:02:00Z" data-time-only>14:02 UTC</time>`},
		{"merged Nov 1 14:02 UTC", "merged Nov 1 14:02 UTC"},
		{"merged Nov 1, 14:02 UTC", "merged Nov 1, 14:02 UTC"},
		{"merged 2026-11-01 15:04 UTC", "merged 2026-11-01 15:04 UTC"},
		{"at 14:02:05 UTC", "at 14:02:05 UTC"},
		{"since 23:10 UTC", `since <time datetime="2026-11-09T23:10:00Z" data-time-only>23:10 UTC</time>`},
	} {
		if got := string(localTimes(c.in, now)); got != c.want {
			t.Errorf("localTimes(%q)\n got %s\nwant %s", c.in, got, c.want)
		}
	}
}

// Pages show no "UTC" in their text: times are in <time> tags, which show
// the viewer's zone (#2770). The Report's note about its days is the one
// place that names UTC.
func TestPagesNameNoUTC(t *testing.T) {
	t.Parallel()

	srv, _, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = "admin"
	h.mu.Unlock()
	timeTag := regexp.MustCompile(`(?s)<time[ >].*?</time>`)
	for _, path := range []string{"/", "/needs", "/settings?open=signin", "/r/acme/app"} {
		_, page := get(t, c, srv.URL+path)
		if text := timeTag.ReplaceAllString(page, ""); strings.Contains(text, "UTC") {
			i := strings.Index(text, "UTC")
			t.Errorf("%s says UTC outside a <time> tag: …%s…", path, text[max(0, i-80):min(len(text), i+20)])
		}
	}
}

// No template writes "UTC" itself, except the Report's note: times go
// through when or localTimes.
func TestTemplatesWriteNoUTC(t *testing.T) {
	t.Parallel()

	files, err := filepath.Glob("templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("templates: %v %v", files, err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "UTC") && !strings.Contains(line, "Each day runs midnight to midnight UTC.") {
				t.Errorf("%s:%d writes UTC itself; use when or localTimes: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}

// Work's cards, the task page's head and history, and the card for failing
// tests on main show the viewer's own time, as Today's other lines do; a
// failure from an earlier day names its day (#526).
func TestLocalTimesOnCardsAndHeads(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := app.Now().UTC()
	held := "waits for a free place. It merges again from " + now.Add(20*time.Minute).Format("15:04") + " UTC."
	render := func(page, name string, data any) string {
		rec := httptest.NewRecorder()
		app.render(rec, page, name, data)
		return rec.Body.String()
	}

	timeTagIn(t, render("work", "mp-card", &ui.TaskCard{Title: "Dark mode", Note: held, Href: "/x"}), "It merges again from ")
	timeTagIn(t, render("work", "mp-head", &ui.PageHead{Title: "Dark mode", Line: held}), "It merges again from ")
	timeTagIn(t, render("work", "mp-events", []ui.Event{{What: "Waiting", Why: held}}), "It merges again from ")

	since := now.Add(-5 * 24 * time.Hour).Truncate(time.Minute)
	d := liveData{Repo: "acme/app", Over: overview{MainRed: &overviewMainRed{Since: since, PR: 33}}}
	top := overviewStatus(overviewIn{Over: d.Over})
	d.Top = &top
	body := render("repo", "live", d)
	if want := `Since <time datetime="` + since.Format(time.RFC3339) + `">` + whenText(since) + `</time>, after #33 merged.`; !strings.Contains(body, want) {
		t.Fatalf("the card for main lacks %q:\n%s", want, body)
	}
}
