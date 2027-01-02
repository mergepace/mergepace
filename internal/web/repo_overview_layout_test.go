package web

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// Issue #1879: with reviewers and fixers running alongside builders, the
// Overview's tile and All repositories count the same agents (claims and
// the runs Mergepace started), and neither compares them with the builder
// pace target ("8 of 3").
func TestAgentsWorkingSameEverywhere(t *testing.T) {
	t.Parallel()

	s, _ := orgSite(t)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	s.Launch.Store = db
	now := time.Now()
	ctx := context.Background()
	if _, err := s.Router.Status(ctx, "acme/app"); err != nil { // the router holds acme/app
		t.Fatal(err)
	}
	if _, err := s.Router.Leases.Grant("acme/app", "builder-1", "#9", []string{"a.go"}, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	mk := func(id string, role launcher.Role, pr int) launcher.Start {
		return launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l-1", Role: role, Rule: "build", PR: pr,
			At: now.Add(-time.Minute), Result: launcher.ResultSent, CalledIn: now.Add(-30 * time.Second)}
	}
	db.starts = []launcher.Start{
		mk("s-aaaaaaaaaa", launcher.RoleReviewer, 12),
		mk("s-bbbbbbbbbb", launcher.RoleReviewer, 14),
		mk("s-cccccccccc", launcher.RoleBuilder, 12), // a fixer
		mk("s-dddddddddd", launcher.RoleBuilder, 0),
	}
	st, err := s.Router.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	st = s.withRunning(ctx, "acme/app", st)
	if st.Agents != 5 {
		t.Fatalf("overview counts %d agents (%+v), want 5: 1 claim, 2 reviewers, 1 fixer, 1 builder", st.Agents, st.Running)
	}
	rec := httptest.NewRecorder()
	s.render(rec, "repo", "live", liveData{Repo: "acme/app", Status: st, RunningLine: runningLine(st.Running)})
	if body := rec.Body.String(); !strings.Contains(body, "5 agents working") || strings.Contains(body, "<small>of") {
		t.Fatalf("tile: want one number, 5, and no \"of\"\n%s", body)
	}

	o := s.orgPage(ctx, []string{"acme/app"})
	var row orgRow
	for _, g := range o.Groups {
		for _, r := range g.Rows {
			if r.Name == "acme/app" {
				row = r
			}
		}
	}
	if row.Agents != "5" || o.Agents != 5 {
		t.Fatalf("home row %q, total %d: want 5, as on the Overview", row.Agents, o.Agents)
	}
}

// #1465: "Most agents at once" holding a free task for 30 minutes is a
// banner with "Change on Agents" for admins (#3136), linking to Agents ›
// How much agents may do, with no select and nothing posted from the
// Overview. Held for less, or by pacing below it (no code), there is no
// banner.
func TestOverviewMostAgentsBanner(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	now := time.Now()
	mostAgentsHeld(app, now.Add(-45*time.Minute))
	code, body := get(t, noFollow(), site.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("page: %d", code)
	}
	for _, want := range []string{
		"Work in acme/app has waited 45 min: acme/app has as many agents working or starting as “Most agents at once” allows (3)",
		`<a class="button" href="/r/acme/app/agents?open=atonce">Change it</a>`,
	} {
		if !strings.Contains(body, html.EscapeString(want)) && !strings.Contains(body, want) {
			t.Errorf("page doesn't show %q", want)
		}
	}
	for _, not := range []string{"Raise the limit", `<select name="max_agents">`, `value="most_agents"`} {
		if strings.Contains(body, not) {
			t.Errorf("page shows %q", not)
		}
	}

	app.live.WG.Wait() // the page's background read is done before Held changes

	// Not an admin: the banner says who raises it, and where.
	got := app.limitBanners(context.Background(), "acme/app", false)
	if len(got) != 1 || got[0].Change || !strings.HasSuffix(got[0].Detail, "To allow more, an admin raises “Agents at once” on the Agents page.") {
		t.Fatalf("banners for someone who isn't an admin: %+v", got)
	}

	// Held for less than 30 minutes: no banner yet.
	mostAgentsHeld(app, now.Add(-10*time.Minute))
	if got := app.limitBanners(context.Background(), "acme/app", true); len(got) != 0 {
		t.Fatalf("banners after 10 min: %+v", got)
	}
	// Pacing below "Most agents at once": the hold has no code, no banner.
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: "Enough agents are working or starting (2, target 2): no new builder is started.", Since: now.Add(-3 * time.Hour)}}
	}
	if got := app.limitBanners(context.Background(), "acme/app", true); len(got) != 0 {
		t.Fatalf("banners for pacing: %+v", got)
	}
}

// #2134 (decided on #2122, item 5): a start_approved hold, even one held
// for hours on a pull request whose rule needs 2 reviewer agents, makes no
// Overview banner: the board's Stuck now says it, with the fixes.
func TestOverviewStartApprovedNoBanner(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	now := time.Now()
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "passing",
		Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent, Reviewers: 2}, Needs: "Waiting for a review of this commit."}})
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: dispatch.StartApprovedWhy(2, false), Since: now.Add(-3 * time.Hour), Code: dispatch.HeldStartApproved, PR: 2}}
	}
	for _, admin := range []bool{true, false} {
		if got := app.limitBanners(context.Background(), "acme/app", admin); len(got) != 0 {
			t.Errorf("admin %v: banners %+v", admin, got)
		}
	}
	code, body := get(t, noFollow(), site.URL+"/r/acme/app/today")
	if code != http.StatusOK {
		t.Fatalf("page: %d", code)
	}
	if strings.Contains(body, html.EscapeString(dispatch.StartApprovedWhy(2, false))) || strings.Contains(body, "count as one") {
		t.Errorf("the Overview shows the hold:\n%s", body)
	}
}

// At the highest "Most agents at once" allowed there is nothing to raise:
// an admin's banner says the most is reached, with no button.
func TestOverviewMostAgentsAtHighest(t *testing.T) {
	t.Parallel()

	_, app := settingsSite(t)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.MaxAgents = settings.MaxAgents }); err != nil {
		t.Fatal(err)
	}
	mostAgentsHeld(app, time.Now().Add(-45*time.Minute))
	got := app.limitBanners(context.Background(), "acme/app", true)
	if len(got) != 1 || got[0].Change || !strings.HasSuffix(got[0].Detail, "“Most agents at once” is already at its most: wait for an agent to finish.") {
		t.Fatalf("banners: %+v", got)
	}
}

// While a dropped delivery holds the repository at its cap, the Overview's
// brake line gives can_merge's words, not a made-up count of merges (#1766).
func TestBrakeLineDroppedDelivery(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	setBrake(t, app, 5, "")
	app.noteDroppedDelivery("acme/app")
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 42, Head: "abc123", CI: github.ChecksPassing, Checked: time.Now(), byAgent: true, Allowed: true})
	l := app.brakeLineOn(context.Background(), "acme/app", []route.InFlight{{PR: 42}})
	if l == nil || !strings.Contains(l.Before, "Mergepace was too busy to take an update from GitHub about this repository") || strings.Contains(l.Before, "merged in the last hour, the most") {
		t.Fatalf("brake line: %+v", l)
	}
}

// #1965 item 1: the "agents working" tile's sub line with no agent working
// (when the last one asked, then the pace), and with agents working (what
// they do, a full stop, then the pace).
func TestAgentsTilePaceLine(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	tile := func(d liveData) string {
		t.Helper()
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", d)
		return rec.Body.String()
	}
	if body := tile(liveData{Repo: "acme/app", Status: route.Status{Target: 3}, LastAgo: "5 minutes ago"}); !strings.Contains(body, "No agent working (last asked for work 5 minutes ago), up to 3 at once on new tasks.") {
		t.Fatalf("no agent working: want when the last asked, then the pace\n%s", body)
	}
	two := []route.RunningAgent{
		{Role: route.RoleBuilder, Task: "#9", State: route.AgentWorking},
		{Role: route.RoleReviewer, PR: 12, State: route.AgentWorking},
	}
	st := route.Status{Agents: 2, Running: two, Target: 1}
	if body := tile(liveData{Repo: "acme/app", Status: st, RunningLine: runningLine(two)}); !strings.Contains(body, "2 agents working (1 on #9 · 1 reviewing #12), up to 1 at once on new tasks.") {
		t.Fatalf("agents working: want what they do, a full stop, then the pace\n%s", body)
	}
}

// The answer card comes from the worst item: main's tests, then how many
// things need a person, and "Yes." only when nothing does (#3136).
func TestOverviewStatus(t *testing.T) {
	t.Parallel()

	stuckPR := overviewPull{Number: 31, People: 2, Link: "https://github.com/acme/app/pull/31", Short: true, Can: 1}
	teamPR := overviewPull{Number: 32, People: 2}
	red := &overviewMainRed{Since: time.Date(2026, 11, 1, 14, 10, 0, 0, time.UTC), PR: 33, RunLink: "https://github.com/acme/app/actions/runs/1"}
	tests := map[string]struct {
		in    overviewIn
		title string
		tone  string
		text  []string
		link  string
		facts string
	}{
		"red main beats a stuck pull request": {
			in:    overviewIn{Over: overview{MainRed: red, ForYou: []overviewPull{stuckPR}}, Waiting: 1},
			title: "Tests are failing on main", tone: "bad",
			text: []string{"Since Sun Nov 1, 14:10 UTC, after #33 merged.", "only the fix for main may merge"}, link: "See the failing run ↗"},
		"red main with nothing known": {
			in:    overviewIn{Over: overview{MainRed: &overviewMainRed{}}},
			title: "Tests are failing on main", tone: "bad", text: []string{"only the fix for main may merge", "Agents keep working; merges wait for the fix."}},
		"a pull request that can never merge": {
			in:    overviewIn{Over: overview{ForYou: []overviewPull{teamPR, stuckPR}}, Waiting: 2},
			title: "2 things need you", tone: "warn", facts: factsNeeds},
		"one thing needs you": {
			in:    overviewIn{Over: overview{ForYou: []overviewPull{teamPR}}, Waiting: 1, Change: "/r/acme/app/agents?open=atonce"},
			title: "1 thing needs you", tone: "warn", facts: factsNeeds},
		"two things need you": {
			in:    overviewIn{Over: overview{ForYou: []overviewPull{teamPR}}, Waiting: 2},
			title: "2 things need you", tone: "warn", facts: factsNeeds},
		"no tasks": {
			in:    overviewIn{NoTasks: true, Repo: "acme/app", Web: "https://github.com"},
			title: "No tasks yet", tone: "ok", link: "Open issues on GitHub ↗"},
		"yes": {
			in:    overviewIn{},
			title: "Nothing needs you", tone: "ok", facts: factsYes},
	}
	for name, tc := range tests {
		got := overviewStatus(tc.in)
		if got.Title != tc.title || got.Tone != tc.tone || got.LinkText != tc.link || got.Facts != tc.facts {
			t.Errorf("%s: got %+v, want title %q tone %q link %q", name, got, tc.title, tc.tone, tc.link)
		}
		for _, w := range tc.text {
			if !strings.Contains(got.Text, w) {
				t.Errorf("%s: text %q lacks %q", name, got.Text, w)
			}
		}
	}
}

// The Overview's order: status line, Needs you (Stuck now, Needs you),
// Working now, Up next, pull requests on their way. Each list has its
// empty state; a one-person repository gets the one-person text and the
// two links, a team the approve link.
func TestOverviewLayout(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	render := func(d liveData) string {
		rec := httptest.NewRecorder()
		app.render(rec, "repo", "live", d)
		return rec.Body.String()
	}
	inOrderWords := func(body string, words ...string) {
		t.Helper()
		last := -1
		for _, w := range words {
			i := strings.Index(body, w)
			if i < 0 || i < last {
				t.Fatalf("%q missing or out of order:\n%s", w, body)
			}
			last = i
		}
	}
	top := overviewStatus(overviewIn{Change: "/r/acme/app/agents?open=atonce"})
	// The router's last-day median is known, but the live part shows no
	// time to merge: the Overview has one, in "Last N days" (#3223).
	d := liveData{Repo: "acme/app", Label: "agent-ready", Top: &top, Status: route.Status{Target: 2, MergeHours: 2.8}, MainAgo: "3 min ago", Connect: true,
		IssuesURL: "https://github.com/acme/app/issues?q=label"}
	// Everything empty.
	body := render(d)
	inOrderWords(body, "Nothing needs you", "Tests pass on main.", "No agent working", "Working now", "Up next", "Pull requests on their way", "Needs you")
	if lower := strings.ToLower(body); strings.Contains(lower, "time to merge") || strings.Contains(lower, "merges in about") || strings.Contains(body, "2.8 h") {
		t.Errorf("the live part shows a time to merge:\n%s", body)
	}
	for _, w := range []string{"What needs you next shows up here.", "See them on GitHub ↗", "No pull requests are on their way", "No open issues are labelled", "No agent is working here"} {
		if !strings.Contains(body, w) {
			t.Errorf("empty Overview lacks %q:\n%s", w, body)
		}
	}
	if strings.Contains(body, "Waiting for you") || strings.Contains(body, "Stuck now") {
		t.Error("the old list names show")
	}
	if n := primaryButtons(body); n != 1 {
		t.Errorf("%d filled buttons with nothing in Needs you and no agent, want 1 (Add an agent):\n%s", n, body)
	}
	// A pull request that can't merge, a team one, and setup.
	solo := overviewPull{Number: 31, Title: "Limit calls", Link: "https://github.com/acme/app/pull/31", People: 2, Needs: "needs 2 people", State: "Waiting for people", Next: "It needs 2 people to approve it on GitHub.", Short: true, Can: 1, Facts: "Tests pass."}
	team := overviewPull{Number: 32, Title: "Pause", Link: "https://github.com/acme/app/pull/32", People: 2, Needs: "needs 2 people", State: "Waiting for people"}
	d.Over = overview{Pulls: []overviewPull{solo, team}, ForYou: []overviewPull{solo, team}}
	d.Waiting, d.SetupTodo = 3, 1
	st := overviewStatus(overviewIn{Over: d.Over, Waiting: 3})
	d.Top = &st
	d.Connect = true
	body = render(d)
	inOrderWords(body, "2 things need you", "Working now", "Up next", "Pull requests on their way", "Waiting for people", `id="waiting-title"`)
	for _, w := range []string{"doesn't let you approve this one, and only 1 other person can", "Add a reviewer account", "Change the rule", "After 2 people approve, the agent merges it on its next run", "Approve on GitHub ↗", "Finish setup", "1 step left", "Open setup", "Tests pass."} {
		if !strings.Contains(html.UnescapeString(body), w) {
			t.Errorf("Needs you lacks %q:\n%s", w, body)
		}
	}
	// One filled button: the first Needs-you item's on-site action. The
	// off-site "Approve on GitHub" and every other action are outlined,
	// and so is "Add an agent" while something needs you.
	if n := primaryButtons(body); n != 1 || !strings.Contains(body, `<a class="button primary ui-act" href="/r/acme/app/merging?open=z_trusted">Add a reviewer account</a>`) {
		t.Errorf("%d filled buttons, want only Add a reviewer account:\n%s", n, body)
	}
	if strings.Count(body, "Approve on GitHub") != 1 || strings.Count(body, "Add a reviewer account") != 1 {
		t.Errorf("one-person text for the team pull request or the reverse:\n%s", body)
	}
	// Main failing: the failing tile, and the hold text in Working now.
	red := overview{MainRed: &overviewMainRed{PR: 33, RunLink: "https://github.com/acme/app/actions/runs/1"}}
	st = overviewStatus(overviewIn{Over: red})
	d.Top, d.Over, d.Waiting, d.SetupTodo = &st, red, 0, 0
	d.Status.MainRed = true
	body = render(d)
	for _, w := range []string{"Tests are failing on main", "See the failing run ↗", "Tests on main: <strong>failing</strong>", "The next one fixes main first. Merges wait for the fix."} {
		if !strings.Contains(body, w) {
			t.Errorf("red main lacks %q:\n%s", w, body)
		}
	} // Nobody knows whether main's tests pass: the page never says they do.
	d.Status.MainRed = false
	for want, st := range map[string]route.Status{"Tests on main: <strong>none have run yet</strong>": {MainUntested: true},
		"Tests on main: <strong>not known right now</strong>": {MainUnread: true}} {
		d.Status.MainUntested, d.Status.MainUnread = st.MainUntested, st.MainUnread
		if body := render(d); !strings.Contains(body, want) {
			t.Errorf("no %q:\n%s", want, body)
		}
	}

	_ = srv
}

// When the overview can't be read but the router says main is red, the
// status card says so rather than "All good" over a "Failing" tile.
func TestFillOverviewMainRedWithoutOverview(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	app.Router = nil       // the overview can't be read
	app.APIToken = "agent" // agents can get tasks here
	d := liveData{Repo: "acme/app"}
	app.fillOverview(context.Background(), &d, route.Status{MainRed: true, MainFailingLink: "https://github.com/acme/app/actions/runs/9"}, route.Queue{}, nil)
	if d.Top == nil || d.Top.Title != "Tests are failing on main" || d.Top.Link != "https://github.com/acme/app/actions/runs/9" {
		t.Fatalf("card = %+v, want the red-main card with the run link", d.Top)
	}
}

// When the pull requests can't be read, the Overview says so: not "All
// good", not "No pull requests are on their way", and Needs you
// shows that some may wait, without a count (#2563).
func TestOverviewPullsUnread(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	app.Router = nil       // the pull requests can't be read
	app.APIToken = "agent" // agents can get tasks here
	d := liveData{Repo: "acme/app", Label: "agent-ready", Connect: true}
	app.fillOverview(context.Background(), &d, route.Status{}, route.Queue{}, nil)
	if !d.PullsUnread {
		t.Fatal("PullsUnread is false after a failed read")
	}
	if d.Top == nil || d.Top.Tone != "warn" || d.Top.Title != pullsUnreadTitle {
		t.Fatalf("card = %+v, want the couldn't-read card", d.Top)
	}
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", d)
	body := rec.Body.String()
	for _, w := range []string{"Couldn't read pull requests right now", "Some may wait for you", "Needs you", "This page tries again by itself"} {
		if !strings.Contains(body, w) {
			t.Errorf("unread Overview lacks %q:\n%s", w, body)
		}
	}
	for _, w := range []string{"No pull requests are on their way", "All good", `class="count"`} {
		if strings.Contains(body, w) {
			t.Errorf("unread Overview says %q:\n%s", w, body)
		}
	}

	// Main red still comes first.
	d = liveData{Repo: "acme/app"}
	app.fillOverview(context.Background(), &d, route.Status{MainRed: true}, route.Queue{}, nil)
	if d.Top == nil || d.Top.Title != "Tests are failing on main" {
		t.Fatalf("card = %+v, want the red-main card", d.Top)
	}
}

// The whole server's states come first on the status card: its database
// out of reach, then agents unable to get tasks from it (#280; mockup
// states no_database and agents_off).
func TestOverviewServerStates(t *testing.T) {
	t.Parallel()

	red := overview{MainRed: &overviewMainRed{PR: 33, RunLink: "https://github.com/acme/app/actions/runs/1"}}
	c := overviewStatus(overviewIn{Over: red, Waiting: 2, NoDatabase: true, AgentsOff: true})
	if c.Tone != "bad" || c.Title != "Mergepace can't reach its database" || c.Link != "" ||
		c.Text != "It keeps working from memory and tries again every minute. Until it's back, changes to settings are lost on restart, and approvals through Mergepace don't count. Whoever runs this server can check its logs." {
		t.Errorf("no database: %+v", c)
	}
	c = overviewStatus(overviewIn{Over: red, Waiting: 2, AgentsOff: true})
	if c.Tone != "warn" || c.Title != "Agents can't get tasks from this server yet" || c.LinkText != "How ↗" ||
		c.Link != "https://github.com/mergepace/mergepace/blob/main/docs/hosting.md" ||
		c.Text != "Whoever runs it needs to turn on agent access (the MERGEPACE_TOKEN_KEY setting)." {
		t.Errorf("agents off: %+v", c)
	}
	if c = overviewStatus(overviewIn{Over: red}); c.Title != "Tests are failing on main" {
		t.Errorf("neither: %+v", c)
	}

	// fillOverview reads them from the server.
	app, _ := boardServer(t)
	app.Router = nil
	fill := func() *overviewCard {
		d := liveData{Repo: "acme/app"}
		app.fillOverview(context.Background(), &d, route.Status{}, route.Queue{}, nil)
		return d.Top
	}
	if c := fill(); c.Title != agentsOffTitle {
		t.Errorf("no access keys and no shared key: %+v", c)
	}
	app.APIToken = "agent"
	if c := fill(); c.Title == agentsOffTitle || c.Title == noDatabaseTitle {
		t.Errorf("with the shared key and no database set up: %+v", c)
	}
	app.DatabaseReady = func() bool { return false }
	if c := fill(); c.Title != noDatabaseTitle {
		t.Errorf("database away: %+v", c)
	}
	app.DatabaseReady = func() bool { return true }
	if c := fill(); c.Title == noDatabaseTitle {
		t.Errorf("database back: %+v", c)
	}

	// Drawn first, above Needs you.
	no := overviewStatus(overviewIn{NoDatabase: true})
	rec := httptest.NewRecorder()
	app.render(rec, "repo", "live", liveData{Repo: "acme/app", Top: &no, Connect: true})
	body := rec.Body.String()
	if i, j := strings.Index(body, "reach its database"), strings.Index(body, "Needs you"); i < 0 || j < i || !strings.Contains(body, `class="card status bad"`) {
		t.Errorf("the database card isn't first:\n%s", body)
	}
}
