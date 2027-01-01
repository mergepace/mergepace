package web

import (
	"context"
	"html"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
)

// The Overview open while Mergepace is removed from the repository: its
// live part becomes the removed status card and stops refreshing (#280,
// #270). Other parts of the page still aren't swapped in.
func TestOverviewLiveRemoved(t *testing.T) {
	t.Parallel()

	site, _, app := signinApp(t)
	var installed atomic.Bool
	app.App = removedAppHost(t, &installed)
	app.markRemoved("acme/app")
	c, _ := signIn(t, site, "good")
	part := func(path string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodGet, site.URL+path, nil)
		req.Header.Set("HX-Request", "true")
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	code, body := part("/r/acme/app/live")
	if code != 286 {
		t.Fatalf("live part: %d, want 286 (stop refreshing)", code)
	}
	has(t, body, removedCard, `class="card status bad"`, "Someone uninstalled it on GitHub",
		`href="https://github.com/apps/mergepace-x/installations/new"`, "Add it back on GitHub ↗")
	lacks(t, body, "Stuck now", "Working now", "Up next", "<html")
	if code, _ := part("/r/acme/app/report/part"); code != http.StatusForbidden {
		t.Errorf("another part: %d, want 403", code)
	}
	// Added back: the live part is the usual one again.
	installed.Store(true)
	app.App.ForgetRepo("acme", "app")
	if code, body := part("/r/acme/app/live"); code == 286 || strings.Contains(body, removedCard) {
		t.Errorf("added back: %d", code)
	}
}

// "Working now" shows the task, when it started and how long is left; the
// session name and files are behind "Details" (#280; design: session
// names and file paths go behind Details).
func TestOverviewWorkingDetails(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	d := liveData{Repo: "acme/app", Status: route.Status{Agents: 1}, Working: []working{{
		Lease: lease.Lease{Agent: "builder-2026-10-31-20", Task: "#12", Paths: []string{"internal/agenttoken/**", "internal/web/connect.go"}},
		URL:   "https://github.com/acme/app/issues/12", Title: "Cancel one access key", Since: "20 min ago", Left: "1 h 40 min left"}}}
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", d)
	body := rec.Body.String()
	last := -1
	for _, w := range []string{"Working now", `href="/r/acme/app/task/%2312">Cancel one access key</a>`,
		"#12 · Started 20 min ago · 1 h 40 min left", "<summary>Details</summary>", "builder-2026-10-31-20 · internal/agenttoken/**, internal/web/connect.go"} {
		i := strings.Index(body, w)
		if i < 0 || i < last {
			t.Fatalf("%q missing or out of order:\n%s", w, body)
		}
		last = i
	}
	if strings.Count(body, "builder-2026-10-31-20") != 1 {
		t.Errorf("the session name shows outside Details:\n%s", body)
	}
}

// "What happened" on the Overview (#281): the last 10 events with the
// Report's filters and text, each filter a link to the Overview, and
// "Everything that happened" to the Report.
func TestOverviewWhatHappened(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 5, At: now.Add(-5 * time.Hour)})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 6, Detail: "ci", At: now.Add(-4 * time.Hour)})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainGreen, Detail: "d00d1e5", At: now.Add(-3 * time.Hour)})
	for i := range 12 {
		app.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Agent: "octo/b1", Task: "#" + strconv.Itoa(100+i), At: now.Add(-time.Duration(2*i+1) * time.Minute)})
	}

	all := app.happenedFor("acme/app", "")
	if len(all.Rows) != 10 {
		t.Fatalf("rows: %d, want the last 10", len(all.Rows))
	}
	if all.AllHref != "/r/acme/app/report?days=7&open=rp1#all" {
		t.Errorf("Everything that happened links to %q", all.AllHref)
	}
	var labels, hrefs []string
	for _, f := range all.Filters {
		labels = append(labels, f.Label)
		hrefs = append(hrefs, f.Href)
	}
	if g := strings.Join(labels, ","); g != "Everything,Merged,Problems,Reviews,Tasks taken,Changes and actions" {
		t.Errorf("filters: %s", g)
	}
	if hrefs[0] != "/r/acme/app#act" || hrefs[1] != "/r/acme/app?show=merged#act" {
		t.Errorf("filter links: %v", hrefs)
	}
	if !all.Filters[0].On || all.Filters[1].On {
		t.Error("Everything should be the one on")
	}

	// Each filter shows what the Report's does.
	for show, want := range map[string]int{"merged": 1, "problems": 1, "tasks": 12} {
		v := app.happenedFor("acme/app", show)
		n := min(want, 10)
		if len(v.Rows) != n {
			t.Errorf("%s: %d rows, want %d", show, len(v.Rows), n)
		}
		if !strings.Contains(v.AllHref, "show="+show) {
			t.Errorf("%s: Report link %q keeps no filter", show, v.AllHref)
		}
	}
	if v := app.happenedFor("acme/app", "problems"); !strings.Contains(v.Rows[0].Text, "Tests failed on #6") {
		t.Errorf("problems row: %q", v.Rows[0].Text)
	}

	// The green-again line, in words.
	var green string
	for _, e := range app.Events.Recent("acme/app", events.KeepPerRepo) {
		if e.Kind == events.MainGreen {
			green = eventTextAt(e, now)
		}
	}
	if green != "Tests pass on main again. Merging starts again." {
		t.Errorf("main_green: %q", green)
	}
}

// "This week" (#281): each number from its stored source, "–" where there
// is none, and the two links to the Report.
func TestOverviewThisWeek(t *testing.T) {
	t.Parallel()

	app, _ := tokenServer(t)
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	nums := func() []string {
		var out []string
		for _, tl := range app.weekFor(context.Background(), "acme/app").Tiles {
			out = append(out, tl.Num)
		}
		return out
	}
	// Nothing stored yet: nothing is known, so no "0".
	if g := strings.Join(nums(), " "); g != "– – – – – –" {
		t.Fatalf("nothing stored: %s", g)
	}

	app.mu.Lock()
	app.jobs = map[string]*job{"j1": {ID: "j1", Repo: "acme/app", Days: 7, Started: now, Done: true,
		Report: &replay.Report{PullsMerged: 9, SameFileTimes: 2}}}
	app.mu.Unlock()
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 1, At: now.Add(-time.Hour)})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 2, At: now.Add(-48 * time.Hour)})
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 3, At: now.Add(-9 * 24 * time.Hour)}) // older than a week
	f := newFakeStats()
	f.days = []store.StatsDay{{Repo: "acme/app", Day: now.Add(-24 * time.Hour), TasksGivenBack: 2, TasksRanOut: 1,
		MainBreaks: 2, MainRedSeconds: 9000, MainRedSecondsAfterMerge: 7200}}
	// Merged is the stored pull requests' count, as on the Report's Merged
	// tile, not GitHub's 9 (#3266).
	for i := range 4 {
		opened := now.Add(-time.Duration(30+i) * time.Hour)
		f.pulls = append(f.pulls, store.StatsPull{Repo: "acme/app", PR: 10 + i, Opened: opened, Ended: opened.Add(time.Hour), Outcome: stats.OutcomeMerged})
	}
	app.Usage = f
	app.Setup = &fakeSetup{ok: true, checked: now, rows: []setupcheck.Row{{Key: setupcheck.KeyAlerts, State: setupcheck.Done, Count: 3}}}
	// Four pull requests merged in the 7 days: 0.6 a day; too few ended for
	// the numbers that need 5 (design, "Never a number from too little").
	got := app.weekFor(context.Background(), "acme/app").Tiles
	if got[0].Num != "0.6 a day" || got[1].Hint != "Shows after 5 finished pull requests from agents (4 so far)" || got[4].Hint != got[1].Hint {
		t.Errorf("with data: %+v", got)
	}
	if got[5].Label != "Biggest wait, finished changes" || !strings.HasSuffix(got[4].Href, "#mainred") {
		t.Errorf("tiles %+v", got)
	}

	w := app.weekFor(context.Background(), "acme/app")
	if w.ReportHref != "/r/acme/app/report?days=7" {
		t.Errorf("Full report links to %q", w.ReportHref)
	}
}

// The Overview page itself has both cards, outside the live part that
// reloads every 10 seconds.
func TestOverviewPageHasWhatHappenedAndThisWeek(t *testing.T) {
	t.Parallel()

	srv, app, _, c := signedInMergeSite(t)
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 5, At: time.Now()})
	_, page := get(t, c, srv.URL+"/r/acme/app/today?show=merged")
	for _, want := range []string{"<h2 id=\"act-title\">What happened</h2>", "Everything that happened ›", "<h2 id=\"week-title\">Last 7 days</h2>", "Full report</strong>",
		`aria-current="true">✓ Merged`, `">Problems`} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	_, live := get(t, c, srv.URL+"/r/acme/app/live")
	if strings.Contains(live, "What happened") || strings.Contains(live, "Recent activity") {
		t.Error("the live part reloads every 10 seconds and must not hold the filtered list")
	}
}

// #2928: the Overview is one column in one order: the status line (tests on
// main, agents working, Pause as a small action in it), Needs you, Working
// now, Up next, Pull requests on their way, This week, and What happened
// under More. At most 7 blocks, no second row of numbers, and the Pause
// form isn't the first thing on the page.
func TestOverviewOneColumnOrder(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	app.Events.Add(events.Event{Repo: "acme/app", Kind: events.PRMerged, PR: 5, At: time.Now()})
	_, page := get(t, noFollow(), srv.URL+"/r/acme/app/today")
	// The live part is read by the page, so the first paint is the
	// placeholders; the live answer has the cards.
	_, live := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	for _, w := range []string{"Tests on main", "Needs you", "Working now", "Up next", "Pull requests on their way"} {
		if !strings.Contains(live, w) {
			t.Errorf("live part lacks %q:\n%s", w, live)
		}
	}
	inOrder(t, page, `class="today-top"`, `id="pause-block"`, `id="live"`, `id="week-title"`, `id="more"`, `id="act-title"`)
	if strings.Index(page, `id="pause-block"`) < strings.Index(page, `class="today-top"`) {
		t.Error("Pause is before the answer")
	}
	if n := strings.Count(page, "<h2"); n > 7 {
		t.Errorf("%d blocks on the Overview, want at most 7", n)
	}
	for _, gone := range []string{"Last 3 days", `report/part`, `class="tiles" aria-label="Now"`, `aria-label="Summary"`} {
		if strings.Contains(page+live, gone) {
			t.Errorf("the Overview still has %q", gone)
		}
	}
	// Each number once: the week's block has the six headline numbers, once,
	// and a link to the Report.
	if strings.Count(page, `id="week-title"`) != 1 || !strings.Contains(page, "Full report</strong>") || strings.Count(html.UnescapeString(page), "Agents' pull requests merged a day") != 1 {
		t.Errorf("This week isn't one block with one merged number:\n%s", page)
	}
	// What happened keeps a space between the text and its time.
	if !strings.Contains(page, `</a></span> <span class="muted when">`) && !strings.Contains(page, `</span> <span class="muted when">`) {
		t.Errorf("What happened has no space before the time:\n%s", page)
	}
}

// #2928: a waiting item shows once, in Needs you, not also in the status.
func TestOverviewWaitingShownOnce(t *testing.T) {
	t.Parallel()

	team := overviewPull{Number: 32, Title: "Pause", Link: "https://github.com/acme/app/pull/32", People: 2, Needs: "needs 2 people", State: "Waiting for people"}
	short := team
	short.Short, short.Can = true, 1
	for name, p := range map[string]overviewPull{"team": team, "one person": short} {
		in := overviewIn{Over: overview{ForYou: []overviewPull{p}}, Waiting: 1}
		if c := overviewStatus(in); strings.Contains(c.Text, "#32") || strings.Contains(c.Title, "#32") {
			t.Errorf("%s: the status names the item the list names: %+v", name, c)
		}
	}
}

// #2928: the at-once line says how many work and how many may take new
// tasks, and links to where that limit is set.
func TestAgentsLineNamesTheLimit(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		d    liveData
		want string
	}{
		"two of three":  {liveData{Status: route.Status{Agents: 2, Target: 3}}, "2 agents working, up to 3 at once on new tasks."},
		"none":          {liveData{Status: route.Status{Target: 1}}, "No agent working, up to 1 at once on new tasks."},
		"unknown":       {liveData{Status: route.Status{Agents: 1, TargetUnknown: true}}, "1 agent working, how many may take new tasks is unknown for now."},
		"slower":        {liveData{Status: route.Status{Agents: 1, Target: 3, PaceReason: "pull requests are merging slower than usual"}}, "1 agent working, up to 3 at once on new tasks for now: pull requests are merging slower than usual."},
		"more":          {liveData{Status: route.Status{Agents: 1, Target: 3, PaceReason: "pull requests are merging on time, so one more agent can work"}}, "1 agent working, up to 3 at once on new tasks."},
		"below the set": {liveData{Most: 8, Status: route.Status{Agents: 1, Target: 3, PaceReason: "pull requests are merging on time, so one more agent can work"}}, "1 agent working, up to 3 at once on new tasks for now: Mergepace adds one at a time while changes merge on time, up to the 8 you set."},
		"at the set":    {liveData{Most: 3, Status: route.Status{Agents: 2, Target: 3, PaceReason: "pull requests are merging on time, so one more agent can work"}}, "2 agents working, up to 3 at once on new tasks."},
		"no task":       {liveData{LastAgo: "9 hours ago", Status: route.Status{Target: 1, PaceReason: "pull requests are merging slower than usual"}}, "No agent working (last asked for work 9 hours ago): no task is ready to start."},
		"a task waits":  {liveData{Ready: 1, Status: route.Status{Target: 1, PaceReason: "pull requests are merging slower than usual"}}, "No agent working, up to 1 at once on new tasks for now: pull requests are merging slower than usual."},
		"main broken":   {liveData{Status: route.Status{Target: 1, MainRed: true, PaceReason: "the main branch is broken"}}, "No agent working, up to 1 at once on new tasks for now: the main branch is broken."},
		"held back":     {liveData{Status: route.Status{PaceReason: "the main branch is broken"}}, "No agent working. The main branch is broken."},
	} {
		if got := c.d.AgentsLine(); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
	app, _ := boardServer(t)
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", liveData{Repo: "acme/app", Status: route.Status{Agents: 2, Target: 3}})
	if !strings.Contains(rec.Body.String(), `up to 3 at once on new tasks. <a href="/r/acme/app/agents?open=atonce">Change</a>`) {
		t.Errorf("no link to where the limit is set:\n%s", rec.Body.String())
	}
}

// The answer's facts say what runs, from the agents working now (#3136).
func TestAnswerText(t *testing.T) {
	t.Parallel()

	d := liveData{Status: route.Status{Agents: 2, Target: 3}}
	d.Top = &overviewCard{Facts: factsNeeds}
	if got, want := d.AnswerText(), "Everything else carries on without you."; got != want {
		t.Errorf("needs you: %q, want %q", got, want)
	}
	d.Top = &overviewCard{Facts: factsYes}
	if got, want := d.AnswerText(), "Tests pass on main. 2 agents working, up to 3 at once."; got != want {
		t.Errorf("yes: %q, want %q", got, want)
	}
	d = liveData{Top: &overviewCard{Facts: factsNeeds}}
	if got, want := d.AnswerText(), "Tests pass on main. No agent working."; got != want {
		t.Errorf("no agent: %q, want %q", got, want)
	}
	// Never that tests pass where none ran, or nobody can say (#1771).
	for want, st := range map[string]route.Status{
		"No tests have run on main yet. No agent working.":              {MainUntested: true},
		"Can't tell right now if tests pass on main. No agent working.": {MainUnread: true},
	} {
		for _, facts := range []string{factsNeeds, factsYes} {
			if got := (liveData{Status: st, Top: &overviewCard{Facts: facts}}).AnswerText(); got != want {
				t.Errorf("%s: %q, want %q", facts, got, want)
			}
		}
	}
	// A draft doesn't move by itself; tests that run do.
	d.Over.Pulls = []overviewPull{{Number: 1, Phase: stats.PhaseDraft}}
	if got, want := d.AnswerText(), "Tests pass on main. No agent working."; got != want {
		t.Errorf("a draft: %q, want %q", got, want)
	}
	d.Over.Pulls[0].Phase = stats.PhaseTests
	if got, want := d.AnswerText(), "Everything else carries on without you."; got != want {
		t.Errorf("tests running: %q, want %q", got, want)
	}
}

// The status card's answer draws the "last asked for work" time as a live
// time, never as the raw marks (#4134).
func TestStatusCardDrawsLastAskedAsLiveTime(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := time.Now()
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", liveData{Repo: "acme/app", Label: "x", Top: &overviewCard{Facts: factsYes, Title: "Yes."},
		LastAgo: agoMark(now.Add(-33*time.Minute), now)})
	body := rec.Body.String()
	if strings.ContainsAny(body, "\uE000\uE001\uE002") {
		t.Errorf("a raw ago mark reached the page:\n%s", body)
	}
	if !strings.Contains(body, `data-ago>33 minutes ago</time>`) || !strings.Contains(body, "last asked for work <time") {
		t.Errorf("last asked isn't a live time:\n%s", body)
	}
}

// Issues assigned or labelled for another agent show under Working now,
// with who has them (#3520).
func TestOverviewShowsTakenTasks(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	d := liveData{Repo: "acme/app", Status: route.Status{Taken: []route.TakenTask{
		{Task: "#7", Title: "Fix <b>it</b>", HeldBy: "octocat"},
		{Task: "#8", HeldBy: "jules", Label: true},
	}}}
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", d)
	body := rec.Body.String()
	for _, want := range []string{`href="/r/acme/app/task/%237">Fix &lt;b&gt;it&lt;/b&gt;</a>`, "#7 · taken by octocat", "A task with no title yet, #8", `taken by the &#34;jules&#34; label`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "No agent is working here") {
		t.Errorf("the empty card shows with taken tasks:\n%s", body)
	}
}

// Without scripts, a removed launcher comes back to the Agents page with
// ?launcher=removed: the page says so (#3520).
func TestAgentsPageShowsRemovedNotice(t *testing.T) {
	t.Parallel()

	_, srv := boardServer(t)
	_, body := getTeam(t, noFollow(), srv.URL+"/r/acme/app/agents?launcher=removed")
	if !strings.Contains(html.UnescapeString(body), launcherRemovedNotice("")) {
		t.Errorf("the page lacks the removed notice:\n%s", body)
	}
}

// Today's states (design, "After launch" › Today): each has its answer
// sentence and at most one button, and the first that applies wins.
func TestTodayStates(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name          string
		in            todayIn
		title, text   string
		action, href  string
		none, instead bool
	}{
		{name: "all clear: no state card", in: todayIn{Repo: "acme/app"}, none: true},
		{name: "watch only", in: todayIn{Repo: "acme/app", Watch: true, WouldMerge: 3, NoAgent: true},
			title: "Watching only: agents get no tasks", text: "In the last 24 hours it would have merged 3 pull requests. Mergepace's check holds nothing."},
		{name: "watch only, nothing yet", in: todayIn{Repo: "acme/app", Watch: true},
			title: "Watching only: agents get no tasks", text: "Mergepace's check holds nothing."},
		{name: "no agent", in: todayIn{Repo: "acme/app", NoAgent: true, Tasks: 1},
			title: "No agent is connected", text: "Connect a routine, a computer or your CI, and Mergepace starts it when there is work. In a chat app, you tell it to take a task. 1 task waits.", action: "Connect an agent", href: "/r/acme/app/agents?open=addagent"},
		{name: "budget reached", in: todayIn{Repo: "acme/app", Reached: true, Quiet: "07:00 UTC", Tasks: 3},
			title: "No new agents start: a usage budget is used up", text: "Agents at work finish. New ones start when the budget has room again. 3 tasks wait.",
			action: "Change the budget", href: "/r/acme/app/agents?open=budget"},
		{name: "quiet hours", in: todayIn{Repo: "acme/app", Quiet: "07:00 UTC", Tasks: 2},
			title: "Quiet hours until 07:00 UTC", text: "No agent starts at these hours, as set on Agents. 2 tasks wait.",
			action: "Change quiet hours", href: "/r/acme/app/agents?open=hours"},
		{name: "read-only", in: todayIn{Repo: "acme/app", ReadOnly: true, Waiting: 4}, instead: true,
			title: "4 things need an admin", text: "You can see this repository but not change it. Ask an admin of this repository."},
		{name: "read-only with nothing waiting", in: todayIn{Repo: "acme/app", ReadOnly: true}, none: true},
	} {
		got := todayState(tc.in)
		if tc.none {
			if got != nil {
				t.Errorf("%s: got %+v, want no card", tc.name, got)
			}
			continue
		}
		if got == nil || got.Title != tc.title || got.Text != tc.text || got.Action != tc.action || got.ActionHref != tc.href || got.Instead != tc.instead {
			t.Errorf("%s: got %+v, want %q / %q / %q %q", tc.name, got, tc.title, tc.text, tc.action, tc.href)
		}
	}
}

// The state card shows under the answer, and takes the place of "Nothing needs you"
// and of "N things need you" only when it says so; Watch only's "Turn on"
// is a Needs-you item that opens Setup's "Agents take tasks" card.
func TestTodayStateCardsRender(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	_ = srv
	render := func(d liveData) string {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", d)
		return rec.Body.String()
	}
	clear := overviewStatus(overviewIn{Change: "/r/acme/app/agents?open=atonce", Repo: "acme/app"})
	if clear.Title != "Nothing needs you" {
		t.Fatalf("answer %q", clear.Title)
	}
	d := liveData{Repo: "acme/app", Top: &clear, Status: route.Status{Target: 2}, MainAgo: "3 min ago"}
	d.State = todayState(todayIn{Repo: "acme/app", Watch: true})
	d.TurnOn = &turnOnNeed{Mode: settings.ModeHandOut}
	body := render(d)
	for _, want := range []string{"Watching only: agents get no tasks", ">Turn on</button>"} {
		if !strings.Contains(body, want) {
			t.Errorf("Watch only lacks %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "Nothing needs you") {
		t.Errorf("Watch only still says all clear:\n%s", body)
	}
	// Without the right to change it, no Turn on.
	d.TurnOn = nil
	if body := render(d); strings.Contains(body, ">Turn on</") {
		t.Errorf("Turn on for someone who can't:\n%s", body)
	}

	// No agent: its one button is filled when the answer is hidden.
	d.State = todayState(todayIn{Repo: "acme/app", NoAgent: true})
	if body := render(d); !strings.Contains(body, `class="button primary" href="/r/acme/app/agents?open=addagent">Connect an agent</a>`) {
		t.Errorf("no agent lacks its button:\n%s", body)
	}

	// Things need you and the state doesn't replace that: both show. The
	// count is Needs you's own (one item here: Watching only).
	needs := overviewStatus(overviewIn{Waiting: 2, Change: "x"})
	d.Top, d.State, d.TurnOn = &needs, todayState(todayIn{Repo: "acme/app", Quiet: "07:00 UTC"}), &turnOnNeed{}
	if body := render(d); !strings.Contains(body, "1 thing needs you") || !strings.Contains(body, "Quiet hours until 07:00 UTC") {
		t.Errorf("quiet hours hid the count:\n%s", body)
	}
	// Read-only stands in for the count; a broken main always shows.
	d.State = todayState(todayIn{Repo: "acme/app", ReadOnly: true, Waiting: 2})
	if body := render(d); strings.Contains(body, "2 things need you") || !strings.Contains(body, "2 things need an admin") {
		t.Errorf("read-only:\n%s", body)
	}
	red := overviewStatus(overviewIn{Over: overview{MainRed: &overviewMainRed{}}})
	d.Top = &red
	if body := render(d); !strings.Contains(body, "Tests are failing on main") || !strings.Contains(body, "only the fix for main may merge") {
		t.Errorf("main broken hidden:\n%s", body)
	}
}
