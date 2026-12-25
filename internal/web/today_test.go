package web

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// The old Overview address sends people to Today, keeping the query, so
// links in notifications, bookmarks and docs keep working (#3272).
func TestOverviewAddressRedirectsToToday(t *testing.T) {
	t.Parallel()

	_, srv := boardServer(t)
	for from, to := range map[string]string{
		"/r/acme/app":                   "/r/acme/app/today",
		"/r/acme/app?show=merged":       "/r/acme/app/today?show=merged",
		"/r/acme/app?agents=open#agent": "/r/acme/app/today?agents=open",
	} {
		resp, err := noFollow().Get(srv.URL + from)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != to {
			t.Errorf("%s: %d to %q, want 302 to %q", from, resp.StatusCode, resp.Header.Get("Location"), to)
		}
	}
}

// The first tab reads Today and is the current one on its own address; the
// page keeps the design's order: the answer beside Needs you, Right now (Working now, Up
// next, Pull requests on their way behind the line), This week, More.
func TestTodayTabAndOrder(t *testing.T) {
	t.Parallel()

	_, srv := boardServer(t)
	_, page := get(t, noFollow(), srv.URL+"/r/acme/app/today")
	if !strings.Contains(page, `<a href="/r/acme/app/today" aria-current="page">Today</a>`) || strings.Contains(page, ">Overview</a>") {
		t.Errorf("the first tab isn't Today:\n%s", page)
	}
	_, live := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	inOrder(t, live, `id="status-live" hx-swap-oob="true"`, `id="right-now" class="today-now" hx-swap-oob="true"`, "Working now", "Up next", `id="prs-title"`, `id="waiting-title"`)
	inOrder(t, page, `class="today-top"`, `id="status-live"`, `id="live"`, `<div id="junction"`, `id="right-now"`, `id="week-title"`, `id="more"`)
}

// A time written as "N minutes ago" is drawn as <time data-ago> so app.js
// keeps it current, and the words come from agoText (#4134).
func TestLocalTimesDrawsAgoMarksAsLiveTimes(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	got := string(localTimes("Started "+agoMark(now.Add(-33*time.Minute), now)+" · 2 h left <b>", now))
	want := `Started <time datetime="2026-11-24T11:27:00Z" data-ago>33 minutes ago</time> · 2 h left &lt;b&gt;`
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	if got := string(localTimes("not a timex", now)); strings.Contains(got, "<time") {
		t.Errorf("a forged mark became a time: %s", got)
	}
}

var agoTimeTags = regexp.MustCompile(`<time datetime="[^"]*" data-ago>|</time>`)

// withoutAgoTimes is a page with its live times as plain words, so a test
// can read "25 minutes ago" as a person does.
func withoutAgoTimes(page string) string { return agoTimeTags.ReplaceAllString(page, "") }

// todayNeedsSite is a signed-in Today for acme/app, the person's one
// repository, with n looser changes waiting in its Needs you.
func todayNeedsSite(t *testing.T, n int) (*httptest.Server, *http.Client) {
	t.Helper()
	srv, app, c, st := notifySite(t)
	withMyRepos(t, app)
	now := time.Now()
	var items []notify.Item
	for i := range n {
		items = append(items, notify.Item{Person: 1, Repo: "acme/app", Kind: notify.KindSettingsLooser, Text: fmt.Sprintf("Looser: change %d", i+1),
			Key: fmt.Sprintf("settings_looser:acme/app:setting%d:1", i), At: now.Add(-time.Duration(i+1) * time.Minute)})
	}
	if _, err := st.AddItems(context.Background(), items); err != nil {
		t.Fatal(err)
	}
	get(t, c, srv.URL+"/r/acme/app/live") // the cards are read once, as a first visit does
	return srv, c
}

// Needs you and the app bar's pill count one set (docs/design/app,
// "Today"): the answer, the pill and the list agree; Today shows the first
// three and folds the rest, and a live refresh carries the pill too.
func TestTodayNeedsYouAndPillAreOneSet(t *testing.T) {
	t.Parallel()
	srv, c := todayNeedsSite(t, 5)
	_, page := get(t, c, srv.URL+"/r/acme/app/today")
	wantAll(t, page,
		`5 things need you</h1>`,
		`aria-label="5 things need you in all your repositories: open the list" title="In all your repositories">5 need you</a>`,
		`<h2 id="waiting-title" class="sr-only">Needs you</h2>`)
	needs := between(page, `id="waiting-title"`, `<div id="junction"`)
	shown, folded, _ := strings.Cut(needs, `<summary>2 more need you</summary>`)
	if folded == "" {
		t.Fatalf("the rest isn't folded as \"2 more need you\":\n%s", needs)
	}
	if n := strings.Count(shown, `<li class="today-need"`); n != 3 {
		t.Errorf("Today shows %d items before the fold, want 3:\n%s", n, shown)
	}
	if n := strings.Count(folded, `<li class="ui-row"`); n != 2 {
		t.Errorf("the fold holds %d items, want 2", n)
	}
	if n := len(filledButton.FindAllString(needs, -1)); n != 1 {
		t.Errorf("Needs you has %d filled buttons, want the first item's only", n)
	}
	_, live := getHX(t, c, srv.URL+"/r/acme/app/live")
	wantAll(t, live, `<a id="bell" hx-swap-oob="true" class="needs-pill" href="/notifications" aria-label="5 things need you in all your repositories: open the list" title="In all your repositories">5 need you</a>`)
}

// Nothing waiting: the answer says so, the pill hides and Needs you says so
// in words.
func TestTodayNothingNeedsYou(t *testing.T) {
	t.Parallel()
	srv, c := todayNeedsSite(t, 0)
	_, page := get(t, c, srv.URL+"/r/acme/app/today")
	if strings.Contains(page, "things need you</h1>") || strings.Contains(page, "1 thing needs you</h1>") || !strings.Contains(page, `<a id="bell" class="needs-pill" href="/notifications" hidden></a>`) {
		t.Errorf("nothing waits, yet the answer or the pill counts something:\n%s", page)
	}
	wantAll(t, page, "What needs you next shows up here.")
	if strings.Contains(page, "more need you</summary>") {
		t.Error("a fold with nothing in it")
	}
}

// This week draws the merges of each of the 7 days as bars (the shared
// part), today's muted as it isn't over, with the chart said in words.
func TestTodayThisWeekBars(t *testing.T) {
	t.Parallel()
	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC) // a Tuesday
	app.Now = func() time.Time { return now }
	if w := app.weekFor(context.Background(), "acme/app"); w.Bars.Label != "" {
		t.Errorf("nothing counted yet, yet bars: %+v", w.Bars)
	}
	f := newFakeStats()
	f.days = []store.StatsDay{{Repo: "acme/app", Day: now.Add(-24 * time.Hour)}}
	for i, ended := range []time.Time{now.Add(-25 * time.Hour), now.Add(-26 * time.Hour), now.Add(-time.Hour)} {
		f.pulls = append(f.pulls, store.StatsPull{Repo: "acme/app", PR: i + 1, Opened: ended.Add(-time.Hour), Ended: ended, Outcome: stats.OutcomeMerged})
	}
	app.Usage = f
	w := app.weekFor(context.Background(), "acme/app")
	if got := w.Bars.Text(); got != "Merged per day: Wed 0, Thu 0, Fri 0, Sat 0, Sun 0, Mon 2, Tue 1" {
		t.Errorf("bars: %q", got)
	}
	if last := w.Bars.Items[6]; !last.Muted || w.Bars.Items[5].Muted {
		t.Errorf("only today is muted: %+v", w.Bars.Items)
	}
	var b strings.Builder
	if err := app.pageTemplates("repo").ExecuteTemplate(&b, "thisweek", w); err != nil {
		t.Fatal(err)
	}
	wantAll(t, b.String(), `<figure class="mp-bars">`, `aria-label="Merged per day: Wed 0`, `>Merged a day</a></span>`)
}

// Today's first paint waits on no read of the git host's list of
// repositories: its pill (todayPill) and the app bar's (bellFor, #260) both
// count from the person's last list (AGENTS.md, "Every page shows something
// within 1–2 seconds"; reviews of #249).
func TestTodayFirstPaintWaitsOnNoRepoList(t *testing.T) {
	t.Parallel()
	srv, app, c, st := notifySite(t)
	var calls atomic.Int32
	app.mu.Lock()
	app.listReposFn = func(ctx context.Context, _ *http.Request) ([]string, error) {
		// Count the reads the page waits on: the switcher's refresh runs
		// behind the page on a request that never ends (refreshRepoList).
		if ctx.Done() != nil {
			calls.Add(1)
		}
		return []string{"acme/app"}, nil
	}
	app.mu.Unlock()
	addLooserChange(t, st)
	get(t, c, srv.URL+"/r/acme/app/live")  // the cards are read once, as a first visit does
	get(t, c, srv.URL+"/r/acme/app/today") // and the switcher's saved list is filled
	calls.Store(0)
	_, page := get(t, c, srv.URL+"/r/acme/app/today")
	if n := calls.Load(); n != 0 {
		t.Errorf("Today's first paint waited on %d reads of the repository list, want none", n)
	}
	wantAll(t, page, `1 needs you</a>`)
	_, live := getHX(t, c, srv.URL+"/r/acme/app/live")
	wantAll(t, live, `<a id="bell" hx-swap-oob="true" class="needs-pill"`)
}

// Of the items Today shows, the first is open with its reason and buttons;
// the others are a title each, and their Show is part of the fold: it opens
// the item and posts nothing.
func TestTodayFirstNeedIsOpen(t *testing.T) {
	t.Parallel()
	srv, c := todayNeedsSite(t, 3)
	_, live := getHX(t, c, srv.URL+"/r/acme/app/live")
	items := strings.Split(live, `<li class="today-need"`)[1:]
	if len(items) != 3 {
		t.Fatalf("%d items, want 3:\n%s", len(items), live)
	}
	for i, it := range items {
		head, _, ok := strings.Cut(it, "</summary>")
		if !ok || !strings.Contains(head, `<details class="fold" name="needs"`) || !strings.Contains(head, `<h3 class="ui-row-title">`) || !strings.Contains(head, "Looser: change ") {
			t.Fatalf("item %d has no fold with its title:\n%s", i+1, it)
		}
		if open := strings.Contains(head, " open>"); open != (i == 0) {
			t.Errorf("item %d is open: %v", i+1, open)
		}
		if strings.Contains(head, "<form") || strings.Contains(head, "<button") || strings.Contains(head, "<a ") {
			t.Errorf("item %d can act while it is closed:\n%s", i+1, head)
		}
	}
}

// A press that went wrong says so on its own item, so that one is open.
func TestTodayNeedWithANoteIsOpen(t *testing.T) {
	t.Parallel()
	n := todayNeeds{Shown: []uiRow{{Title: "a"}, {Title: "b", Note: &uiNotice{Text: "Couldn't save"}}, {Title: "c"}}}
	for i, it := range n.Items() {
		if it.Open != (i == 1) {
			t.Errorf("item %d open: %v", i+1, it.Open)
		}
	}
	if len((todayNeeds{}).Items()) != 0 {
		t.Error("items from nothing")
	}
}

// Whatever state Today is in, the page has one h1.
func TestTodayHasOneHeading(t *testing.T) {
	t.Parallel()
	app, srv := boardServer(t)
	clear, needs := overviewStatus(overviewIn{Repo: "acme/app"}), needsYouCard(1, "")
	red := overviewStatus(overviewIn{Repo: "acme/app", Over: overview{MainRed: &overviewMainRed{}}})
	for name, d := range map[string]liveData{
		"nothing needs you": {Top: &clear}, "needs you": {Top: &needs, Over: overview{ForYou: []overviewPull{{Number: 1}}}}, "main red": {Top: &red},
		"no agent": {Top: &clear, Connect: true}, "not read": {Err: "Couldn't read"}, "host limit": {Limited: true, Limit: "used up"}, "older": {Top: &clear, Older: true},
	} {
		d.Repo = "acme/app"
		seedLive(app, "acme/app", true, time.Now(), d, false)
		_, page := get(t, noFollow(), srv.URL+"/r/acme/app/today")
		if n := strings.Count(page, "<h1"); n != 1 {
			t.Errorf("%s: %d h1, want 1", name, n)
		}
	}
}
