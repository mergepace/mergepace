package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

var pillCount = regexp.MustCompile(`id="bell"[^>]*>(\d+) needs? you<`)

// pillOf is the number on a page's "N need you" pill, 0 when it is hidden.
func pillOf(t *testing.T, page string) int {
	t.Helper()
	m := pillCount.FindStringSubmatch(page)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// addLooserChange gives person 1 one "Looser:" change on acme/app.
func addLooserChange(t *testing.T, st *notify.Memory) {
	t.Helper()
	addLooserChangeIn(t, st, "acme/app")
}

// addLooserChangeIn gives person 1 one "Looser:" change on repo.
func addLooserChangeIn(t *testing.T, st *notify.Memory, repo string) {
	t.Helper()
	if _, err := st.AddItems(context.Background(), []notify.Item{{Person: 1, Repo: repo, Kind: notify.KindSettingsLooser,
		Text: "Looser: change 1", Key: "settings_looser:" + repo + ":s:1", At: time.Now().Add(-time.Minute)}}); err != nil {
		t.Fatal(err)
	}
}

// stuckNeedsSite is a signed-in person with two repositories, one of which, acme/app,
// has stuck work and one "Looser:" change: what only Today used to count.
func stuckNeedsSite(t *testing.T, stuckItems int) (*httptest.Server, *Server, *http.Client) {
	t.Helper()
	srv, app, c, st := notifySite(t)
	app.mu.Lock()
	app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app", "acme/web"}, nil }
	app.mu.Unlock()
	addLooserChange(t, st)
	app.firstLabels.noteDone("acme/app") // past the first run, so / is All repositories
	get(t, c, srv.URL+"/r/acme/app/live")
	seedStuck(app, stuckItems)
	return srv, app, c
}

// seedStuck gives acme/app's kept cards n stuck items.
func seedStuck(app *Server, n int) {
	d := cardsOf(app, "acme/app")
	var items []stuck.Item
	for i := range n {
		items = append(items, stuck.Item{Kind: stuck.NoChanges, Ref: "#" + strconv.Itoa(70+i), Since: time.Now().Add(-time.Hour), Why: "An agent made no changes."})
	}
	d.Stuck = stuckLines(changeLinks{}, "acme/app", items)
	seedCards(app, d)
	app.needLinesStale("acme/app")
}

// Today's list, the pill on every page, All repositories' row and answer and
// the repository menu say one number for a repository.
func TestNeedsYouIsOneCountEverywhere(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 3)
	_, today := get(t, c, srv.URL+"/r/acme/app/today")
	list := between(today, `id="waiting-title"`, `<div id="junction"`)
	want := strings.Count(list, `<li class="today-need"`) + strings.Count(list, `<li class="ui-row"`)
	if want < 4 {
		t.Fatalf("Today lists %d things, want the 3 stuck ones and the looser change at least:\n%s", want, list)
	}
	if n := pillOf(t, today); n != want {
		t.Errorf("Today's pill says %d, its list has %d", n, want)
	}
	get(t, c, srv.URL+"/") // the menu labels only repositories All repositories has a row for
	if l := app.menuLabels([]string{"acme/app"}, app.bellFor(asSignedIn(t, srv, c)).list)["acme/app"]; l.Text != strconv.Itoa(want)+" need you" {
		t.Errorf("the repository menu says %q, want %d", l.Text, want)
	}
	// Each page works it out from the kept cards, not from what Today left.
	for _, path := range []string{"/r/acme/app/tasks", "/r/acme/app/merging", "/settings", "/"} {
		app.needLinesStale("acme/app")
		_, body := get(t, c, srv.URL+path)
		if n := pillOf(t, body); n != want {
			t.Errorf("%s: the pill says %d, Today's list has %d", path, n, want)
		}
		if path == "/" {
			if !strings.Contains(body, plural(want, "thing", "things")+".") {
				t.Errorf("All repositories doesn't say %d things:\n%s", want, between(body, `status-card`, `id="repositories"`))
			}
		}
	}
}

// Something solved leaves the count at the next event, not after a wait.
func TestNeedsYouCountFollowsEvents(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 3)
	_, before := get(t, c, srv.URL+"/settings")
	d := cardsOf(app, "acme/app")
	d.Stuck = d.Stuck[:1]
	seedCards(app, d)
	if _, kept := get(t, c, srv.URL+"/settings"); pillOf(t, kept) != pillOf(t, before) {
		t.Errorf("without an event the kept count is reused: %d then %d", pillOf(t, before), pillOf(t, kept))
	}
	app.eventChanged(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 7})
	settleBackground(t, app)
	seedCards(app, d) // the read the event started ends with the same cards
	if _, after := get(t, c, srv.URL+"/settings"); pillOf(t, after) != pillOf(t, before)-2 {
		t.Errorf("after the event the pill says %d, want %d", pillOf(t, after), pillOf(t, before)-2)
	}
}

// countingTransport counts the calls that leave for the code host.
type countingTransport struct {
	base http.RoundTripper
	n    *atomic.Int64
}

func (c countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.n.Add(1)
	return c.base.RoundTrip(r)
}

// Counting reads nothing from the code host, also with no access answer
// kept: buttons and items for admins only are then left out.
func TestNeedLinesNeverCallTheHost(t *testing.T) {
	t.Parallel()
	_, app, _ := stuckNeedsSite(t, 2)
	settleBackground(t, app)
	app.permMu.Lock()
	app.perms = nil
	app.permMu.Unlock()
	var calls atomic.Int64
	app.GitHub.HTTP.Transport = countingTransport{app.GitHub.HTTP.Transport, &calls}
	lines, ok := app.needLines(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), "acme/app")
	if !ok || len(lines) < 2 {
		t.Fatalf("lines %+v, %v; want the stuck ones", lines, ok)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("counting made %d calls to the code host, want none", n)
	}
	// A repository with no cards kept has none to count, and starts no read.
	if _, ok := app.needLines(context.Background(), httptest.NewRequest(http.MethodGet, "/", nil), "acme/other"); ok || calls.Load() != 0 {
		t.Errorf("no cards: ok %v after %d calls", ok, calls.Load())
	}
}

// GitHub calls running low is one thing for the person, however many
// repositories of the installation say it.
func TestNeedLinesMarkTheSharedLimit(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", APILimit: &apiLimitNeed{Text: "GitHub calls: 4,600 of 5,000", Href: "/x"}}
	lines := needLinesOf(d)
	if len(lines) != 1 || !lines[0].item.Shared {
		t.Errorf("lines %+v, want one shared", lines)
	}
	if d.APILimit == nil {
		t.Error("counting changed the page's data")
	}
}

// Conflicts are one line on Today's list, and count as one thing on every
// page (alerts: TestOrgSecurityAlertsColumn, TestRepoFindingsRows).
func TestConflictsAndAlertsAreOneCount(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 2)
	_, before := get(t, c, srv.URL+"/r/acme/app/today")
	base := pillOf(t, before)
	app.Setup = alertsSetup{"acme/app": conflictRows(3, false)} // acme/web has none
	seedStuck(app, 2)
	r := asSignedIn(t, srv, c)
	f := app.repoFindingsFor(r, "acme/app")
	if f.Conflicts != "3" || f.count() != 1 {
		t.Fatalf("findings %+v", f)
	}
	_, today := get(t, c, srv.URL+"/r/acme/app/today")
	list := between(today, `id="waiting-title"`, `<div id="junction"`)
	wantAll(t, list, "Fix the merge conflict on 3 pull requests", `/acme/app/pulls`)
	want := strings.Count(list, `<li class="today-need"`) + strings.Count(list, `<li class="ui-row"`)
	if want != base+1 {
		t.Fatalf("Today lists %d, had %d before, want one more", want, base)
	}
	for _, path := range []string{"/r/acme/app/today", "/r/acme/app/tasks", "/"} {
		_, body := get(t, c, srv.URL+path)
		if n := pillOf(t, body); n != want {
			t.Errorf("%s: the pill says %d, Today's list has %d", path, n, want)
		}
		if path == "/" && !strings.Contains(body, "acme/app: "+strconv.Itoa(want)+" things.") {
			t.Errorf("All repositories doesn't say %d things for acme/app", want)
		}
	}
}

// Who may not see a repository's alerts on the code host gets no item and
// no count for them; the words follow the number.
func TestRepoFindingsRows(t *testing.T) {
	t.Parallel()
	f := repoFindings{Conflicts: "1", Alerts: "100+", Host: "GitHub", Web: "https://github.com/acme/app"}
	rows := f.rows(nil)
	if f.count() != 2 || len(rows) != 2 || rows[0].Title != "Fix or dismiss 100+ open security alerts" || rows[1].Title != "Fix the merge conflict on 1 pull request" {
		t.Errorf("rows %+v", rows)
	}
	if rows[0].Action.Href != "https://github.com/acme/app/security" || rows[1].Action.Href != "https://github.com/acme/app/pulls" {
		t.Errorf("links %q %q", rows[0].Action.Href, rows[1].Action.Href)
	}
	if !rows[0].First || rows[1].First || !(repoFindings{Found: 1}).rows(nil)[0].First {
		t.Error("security isn't always first, or a conflict is")
	}
	f.Fixing = true
	if l := f.rows(nil)[1].Line; !strings.Contains(l, "Mergepace starts an agent") {
		t.Errorf("with conflict fixes on, the line is %q", l)
	}
	// The cards know which: one is named and leads to its page as other pull
	// requests do, and says who fixes it; more are listed under the row.
	clash := []overviewPull{{Number: 7, Title: "Edit the README", Link: "https://github.com/acme/app/pull/7", State: "Conflicts with main", Base: "main"}, {Number: 9, Title: "Edit it again"}}
	for _, c := range []struct {
		fixing, byAgent bool
		line            string
	}{
		{false, false, "Conflicts with main. Merge main into its branch to fix it."},
		{false, true, "Conflicts with main. Merge main into its branch to fix it."},
		{true, false, "Conflicts with main. Merge main into its branch to fix it."},
		{true, true, "Conflicts with main. Mergepace starts an agent to fix it."},
	} {
		f.Fixing, clash[0].ByAgent = c.fixing, c.byAgent
		if r := f.rows(clash[:1])[1]; r.Title != "Fix the merge conflict on #7 “Edit the README”" || !strings.HasSuffix(r.Href, "/pr/7") || r.Action.Href != clash[0].Link || r.Line != c.line {
			t.Errorf("one named, %+v: %+v", c, r)
		}
	}
	for count, want := range map[string]string{"2": "Fix the merge conflict on 2 pull requests|#7 “Edit the README”|#9 “Edit it again”",
		"1":   "Fix the merge conflict on 2 pull requests|#7 “Edit the README”|#9 “Edit it again”", // the cards are newer than the count
		"30+": "Fix the merge conflict on 30+ pull requests|#7 “Edit the README”|#9 “Edit it again”|The others are on GitHub."} {
		f.Conflicts = count
		if r := f.rows(clash)[1]; r.Title+"|"+strings.Join(r.Details, "|") != want || r.Action.Href != "https://github.com/acme/app/pulls" {
			t.Errorf("%s: %+v, want %q", count, r, want)
		}
	}
	if (repoFindings{}).count() != 0 || len((repoFindings{}).rows(nil)) != 0 {
		t.Error("nothing found, but there are items")
	}
	_, app, _ := stuckNeedsSite(t, 0)
	app.Setup = alertsRows // acme/app has 3 open
	if f := app.repoFindingsFor(httptest.NewRequest(http.MethodGet, "/", nil), "acme/app"); f.Alerts != "" {
		t.Errorf("signed out: alerts %q, want none", f.Alerts)
	}
}

// Today says an agent comes for a conflict only where one can start now.
func TestConflictsAreFixedOnlyWhereAnAgentStarts(t *testing.T) {
	t.Parallel()
	_, app, _ := stuckNeedsSite(t, 0)
	app.Setup = alertsSetup{"acme/app": conflictRows(1, false)}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	check := func(why string, want bool) {
		t.Helper()
		if f := app.repoFindingsFor(r, "acme/app"); f.Conflicts != "1" || f.Fixing != want {
			t.Errorf("%s: %+v, want fixing %v", why, f, want)
		}
	}
	plan := func(launchers int) {
		p := agentplan.Make(agentplan.Facts{})
		p.Builders.Launchers = launchers
		app.plans.Note("acme/app", p, app.Now())
	}
	saved := func(change func(*settings.Settings)) {
		t.Helper()
		if _, _, err := app.Settings.Update("acme/app", change); err != nil {
			t.Fatal(err)
		}
	}
	check("no plan known yet", false)
	plan(0)
	check("nothing here starts a builder", false)
	plan(1)
	check("a builder can start", true)
	saved(func(st *settings.Settings) { st.Paused = &settings.Pause{By: "octo", Since: app.Now()} })
	check("everything is paused", false)
	saved(func(st *settings.Settings) { st.Paused, st.StartsPaused = nil, true })
	check("starting agents is paused", false)
	saved(func(st *settings.Settings) { st.StartsPaused, st.Mode = false, settings.ModeWatch })
	check("only watching", false)
	saved(func(st *settings.Settings) { st.Mode = settings.ModeFull })
	check("on again", true)
}

// dropCards leaves acme/app's Today cards unreadable for counting (the
// read hit the host's limit, as just after a deploy with nothing saved):
// they stay fresh, so no visit reads them again, and every other saved fact
// stays. The kept lines are old: only the cards could replace them.
func dropCards(app *Server) {
	d := cardsOf(app, "acme/app")
	d.Limited = true
	seedCards(app, d)
	app.needLinesStale("acme/app")
}

// Before a repository's Today cards are kept the app bar, All repositories
// and Account say the number they said after Today: the last saved one, never
// the shorter list the row alone knows.
func TestNeedsYouCountSameBeforeCardsAreKept(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 3)
	_, today := get(t, c, srv.URL+"/r/acme/app/today")
	want := pillOf(t, today)
	if want < 4 {
		t.Fatalf("Today says %d, want the 3 stuck ones and the looser change", want)
	}
	for _, kept := range []bool{true, false} {
		for _, path := range []string{"/r/acme/app/tasks", "/settings", "/", "/settings?open=signin"} {
			if !kept {
				dropCards(app)
			}
			_, body := get(t, c, srv.URL+path)
			if n := pillOf(t, body); n != want {
				t.Errorf("cards kept %v, %s: the pill says %d, want %d", kept, path, n, want)
			}
			if path == "/" && !strings.Contains(body, "acme/app: "+strconv.Itoa(want)+" things.") {
				t.Errorf("cards kept %v: All repositories doesn't say %d things for acme/app", kept, want)
			}
		}
	}
}

// noteCount is how many things Needs you lists in repo, 0 when none.
func noteCount(t *testing.T, page, repo string) int {
	t.Helper()
	m := regexp.MustCompile(`data-needs="(\d+)"><h2 id="[^"]*" title="` + regexp.QuoteMeta(repo) + `">`).FindStringSubmatch(page)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	return n
}

// ageCards makes repo's kept cards an hour old.
func ageCards(app *Server, repo string) {
	c := &app.live
	c.Mu.Lock()
	defer c.Mu.Unlock()
	c.SlotLocked(repo).At = time.Now().Add(-time.Hour)
}

// The Notifications page reads old cards of the repositories it lists again
// before it counts, so Today, opened next, says the same number.
func TestNotificationsCountIsNow(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 3)
	settleBackground(t, app)
	_, kept := get(t, c, srv.URL+"/needs")
	was := noteCount(t, kept, "acme/app")
	if was < 3 {
		t.Fatalf("with cards just read the page says %d, want the 3 stuck ones:\n%s", was, kept)
	}
	// An hour later nothing is stuck any more, and no event said so.
	ageCards(app, "acme/app")
	get(t, c, srv.URL+"/needs") // answers at once and starts the read
	settleBackground(t, app)
	_, page := get(t, c, srv.URL+"/needs")
	get(t, c, srv.URL+"/r/acme/app/today")
	settleBackground(t, app) // Today shows old cards at once, and new ones as they come in
	_, today := get(t, c, srv.URL+"/r/acme/app/today")
	list := between(today, `id="waiting-title"`, `<div id="junction"`)
	want := strings.Count(list, `<li class="today-need"`) + strings.Count(list, `<li class="ui-row"`)
	if n := noteCount(t, page, "acme/app"); n != want || n >= was {
		t.Errorf("the page says %d things (%d before the hour), Today lists %d", n, was, want)
	}
}

// A read that never ends holds the page no time at all: it answers at once
// with the last count (no timer: the client would fail on a wait).
func TestNotificationsCountDoesNotHang(t *testing.T) {
	t.Parallel()
	srv, app, c := stuckNeedsSite(t, 3)
	settleBackground(t, app)
	_, kept := get(t, c, srv.URL+"/needs")
	ageCards(app, "acme/app")
	never := make(chan struct{}) // a read that never ends
	app.live.Mu.Lock()
	app.live.SlotLocked("acme/app").Loading = never
	app.live.Mu.Unlock()
	t.Cleanup(func() { close(never) })
	_, page := get(t, c, srv.URL+"/needs")
	if n, was := noteCount(t, page, "acme/app"), noteCount(t, kept, "acme/app"); n != was || n == 0 {
		t.Errorf("while the read runs the page says %d things, want the last count %d", n, was)
	}
}
