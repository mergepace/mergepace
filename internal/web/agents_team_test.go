package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentplan"
)

// onTeam is a redirect's address on the Team page: some buttons still send
// the browser to the old /agents address, which then redirects there.
func onTeam(loc string) string { return strings.Replace(loc, "/agents", "/team", 1) }

// The Team page (was the Agents tab) keeps the app design's order (mockup
// Team.dc.html): your agents right now (each agent's rows folded under
// them), Add an agent, Needs you, How many agents at once, People, then
// Advanced with who works here and the access keys; the tabs read
// Today · Team · Rules.
func TestTeamPageOrder(t *testing.T) {
	t.Parallel()

	srv, _, _, c := signedInMergeSite(t)
	_, b := get(t, c, srv.URL+"/r/acme/app/team")
	inOrder(t, b, `<h1>Team</h1>`, `id="agents-now-title">Your agents right now</h2>`, `<h2 id="yours">Agents by role</h2>`, `<h2 id="needs">Needs you</h2>`,
		`id="add">Add an agent</h2>`, `<h2 id="usage-title">How many agents at once?</h2>`,
		`id="team-advanced"`, `<h2 id="team-title">Who works here</h2>`,
		`<h2 id="more-title">More</h2>`, `<h2 id="keys">Access keys</h2>`)
	inOrder(t, b, `href="/r/acme/app/today"`, `href="/r/acme/app/team" aria-current="page">Team</a>`, `href="/r/acme/app/merging"`)
	if !strings.Contains(b, "<title>Team for acme/app · Mergepace</title>") || strings.Contains(b, ">Agents</a>") {
		t.Errorf("the page or its tab is still called Agents:\n%s", b)
	}
}

// Old links to the Agents tab land on the same Team section: the query is
// kept, and the browser keeps the #section.
func TestOldAgentsAddressRedirectsToTeam(t *testing.T) {
	t.Parallel()

	srv, _, _, c := signedInMergeSite(t)
	nc := *c
	nc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	for from, to := range map[string]string{
		"/r/acme/app/agents":                       "/r/acme/app/team",
		"/r/acme/app/agents?where=ci":              "/r/acme/app/team?where=ci",
		"/r/acme/app/agents?team=full_team#team":   "/r/acme/app/team?team=full_team",
		"/r/acme/app/agents?add=routine#add":       "/r/acme/app/team?add=routine",
		"/r/acme/app/agents?launcher=paused#yours": "/r/acme/app/team?launcher=paused",
	} {
		resp, err := nc.Get(srv.URL + from)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != to {
			t.Errorf("%s: %d to %q, want %q", from, resp.StatusCode, resp.Header.Get("Location"), to)
		}
	}
}

// The answer card says who is working and the first thing to fix, and
// has the page's one filled button.
func TestTeamAnswerCard(t *testing.T) {
	t.Parallel()

	rows := func(rs ...agentRow) pageData { return pageData{AgentRows: rs} }
	for _, tc := range []struct {
		name  string
		d     pageData
		count string
		prob  string
		empty bool
	}{
		{"no agent yet", pageData{}, "", "", true},
		{"starting", pageData{AgentsStarting: 1}, "", "", false},
		{"counts", rows(
			agentRow{Name: "a", Status: statusWorking}, agentRow{Name: "b", Status: statusWorking},
			agentRow{Name: "c", Status: statusWaiting}, agentRow{Name: "d", Status: statusQuiet},
			agentRow{Name: "old", Status: statusQuiet, Older: true}), "2 working, 1 waiting, 1 quiet", "", false},
		{"a launcher stopped", rows(
			agentRow{Name: "a", Status: statusWorking},
			agentRow{Name: "l-1", Label: "Reviewer · standard", Status: statusStopped, Class: "bad", IsLauncher: true}),
			"1 working", "Reviewer · standard: stopped starting.", false},
	} {
		got := tc.d.TeamCard()
		if got.Counts != tc.count || got.Problem != tc.prob || got.Empty != tc.empty {
			t.Errorf("%s: %+v, want counts %q, problem %q, empty %v", tc.name, got, tc.count, tc.prob, tc.empty)
		}
	}
}

// Launchers' rows are under How agents start, not Agents by role, and the
// older agents are under More.
func TestTeamSplitsLaunchersFromAgents(t *testing.T) {
	t.Parallel()

	d := pageData{AgentRows: []agentRow{
		{Name: "octo/b", Status: statusQuiet},
		{Name: "l-1", Status: statusQuiet, IsLauncher: true},
		{Name: "octo/old", Status: statusQuiet, Older: true},
	}}
	d.AgentGroups = []agentGroup{{Title: "Builders", Rows: d.AgentRows}}
	if g := d.RoleGroups(); len(g) != 1 || len(g[0].Rows) != 1 || g[0].Rows[0].Name != "octo/b" {
		t.Errorf("Agents by role: %+v", g)
	}
	if s := d.StartRows(); len(s) != 1 || s[0].Name != "l-1" {
		t.Errorf("How agents start: %+v", s)
	}
	if o := d.OlderRows(); len(o) != 1 || o[0].Name != "octo/old" {
		t.Errorf("Older agents: %+v", o)
	}
}

// #4136: the status card is the shared one, "Needs you" is rows with a
// pill, and each role says what it needs and has, with Add a builder where
// one is missing.
func TestTeamOnSharedComponents(t *testing.T) {
	t.Parallel()

	d := pageData{Repo: "acme/app", AgentRows: []agentRow{
		{Name: "octo/a", Status: statusWorking}, {Name: "octo/b", Status: statusQuiet},
		{Name: "octo/p", Status: statusQuiet, Paused: true},
		{Name: "octo/old", Status: statusQuiet, Older: true},
	}}
	rev := agentRow{Name: "octo/r", Status: statusQuiet}
	d.AgentRows = append(d.AgentRows, rev)
	d.AgentGroups = []agentGroup{{Title: "Builders", Rows: d.AgentRows[:4]}, {Title: "Reviewers", Rows: []agentRow{rev}}}
	d.Add.Roles = []roleNeed{{Role: "builder", Need: 3, Have: 1, Short: 1}, {Role: "reviewer", Need: 2, Have: 1}, {Role: "planner"}}
	d.Add.Plan = []planLine{{Text: "Builders: 1 working of 3 needed", Gap: true, Add: "/r/acme/app/team?add=routine#add"}, {Text: "Reviewers: nothing waits for a review"}}

	st := d.TeamStatus()
	if st.ID != "team-answer" || st.Title != "1 working, 3 quiet" || st.Action == nil || !st.Action.Primary || st.Action.Href != "/r/acme/app/team?add=1#add" {
		t.Errorf("status card: %+v %+v", st, st.Action)
	}
	d.Add.Open = true
	if h := d.TeamStatus().Action.Href; h != "#add" {
		t.Errorf("Add an agent with its form open goes to %q, want #add", h)
	}

	secs := d.RoleSections()
	if len(secs) != 2 || secs[0].Title != "Builders" || secs[0].Line != "2 agents · 1 working; 2 more would help · 1 missing" || len(secs[0].Rows) != 2 || secs[0].AddLabel != "Add a builder" || secs[0].Add == "" {
		t.Errorf("Builders: %+v", secs)
	}
	if secs[1].Title != "Reviewers" || secs[1].Line != "1 working; 1 more would help" || secs[1].Add != "" || len(secs[1].Rows) != 1 {
		t.Errorf("Reviewers: %+v", secs[1])
	}
	for _, s := range secs {
		for _, r := range s.Rows {
			if r.Paused || r.Older {
				t.Errorf("%s is listed by role although it is paused or older", r.Name)
			}
		}
	}
	if p := d.PausedRows(); len(p) != 1 || p[0].Name != "octo/p" {
		t.Errorf("paused agents (under More): %+v", p)
	}
	rows := d.NeedsRows()
	if len(rows) != 1 || rows[0].Pill == nil || rows[0].Pill.Tone != toneWarn || rows[0].Action == nil || rows[0].Action.Label != "Add" {
		t.Errorf("Needs you rows: %+v", rows)
	}
	// The button is on this page: the words don't send anyone to it.
	plan := agentplan.Make(agentplan.Facts{PaceTarget: 5, FreeTasks: 2, FreeTiers: []string{"standard", "standard"}})
	d = pageData{Add: addAgentsData{Plan: []planLine{{Text: plan.Builders.Text, Gap: true, Add: "/r/acme/app/team?add=1#add"}}}}
	if rows := d.NeedsRows(); len(rows) != 1 || rows[0].Title != "Builders: 0 working of 2 needed. No builder launcher" {
		t.Errorf("a missing builder on Team: %+v", rows)
	}
}

// Add an agent's long text is on the page only when asked for or while no
// agent has called in, and the older agents stay in their fold.
func TestTeamPageStaysShort(t *testing.T) {
	t.Parallel()

	srv, _, _, c := signedInMergeSite(t)
	_, b := get(t, c, srv.URL+"/r/acme/app/team")
	if !strings.Contains(b, `id="add-agent-box"`) {
		t.Errorf("no agent has called in, and Add an agent isn't there:\n%s", b)
	}
}
