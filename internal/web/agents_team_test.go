package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/web/agentspage"
)

// onTeam is a redirect's address on the Agents page.
func onTeam(loc string) string { return loc }

// The Agents page holds its three sections, each a list of rows, in the
// design's order (docs/design/lean, "Pages"), and its tab says Agents.
func TestAgentsPageOrder(t *testing.T) {
	t.Parallel()

	j := newJobSite(t, builderAgent("l-a"))
	_, b := get(t, j.c, j.srv.URL+"/r/acme/app/agents")
	// "Now" comes first, then the jobs that are on, the limits and the setup;
	// the jobs that are off are folded after them.
	inOrder(t, b, `<h1>Agents</h1>`, "Who works here, and how much may they do?", ">Now</h2>", "Add an agent", ">Who does what</h2>", `id="feature-builders"`, `id="feature-reviewers"`, `id="feature-docs"`, `id="feature-helper"`,
		">How much</h2>", `id="feature-atonce"`, `id="feature-perfolder"`, `id="feature-hours"`, `id="feature-budget"`, `id="feature-limits"`, ">Set up</h2>", `id="feature-connections"`, `id="feature-keys"`,
		"5 more jobs you can turn on", `id="feature-planner"`, `id="feature-security"`, `id="feature-qa"`, `id="feature-sorter"`, `id="feature-improver"`)
	inOrder(t, b, `href="/r/acme/app/today"`, `href="/r/acme/app/agents" aria-current="page">Agents</a>`, `href="/r/acme/app/merging"`)
	has(t, b, "<title>Agents for acme/app · Mergepace</title>", "1 connection")
	// What the page was before: steppers, folds, More limits, People.
	lacks(t, b, "stepper", "More limits", "How many agents at once?", "team-advanced", `id="people"`, "/agents/limits", "/agents/usage")
}

// A job's panel lists the agents that do it and the connections that start it;
// Builders holds every agent no other job has, and the ones not seen for a
// while come last.
func TestPanelsSplitAgentsByJob(t *testing.T) {
	t.Parallel()

	d := pageData{AgentRows: []agentRow{
		{Name: "octo/b", Slot: "builder · standard"}, {Name: "octo/new"}, {Name: "octo/r", Slot: "reviewer"},
		{Name: "l-1", IsLauncher: true}, {Name: "octo/old", Slot: "builder", Older: true},
	}, AgentsPage: &agentsPageView{Launchers: []launcher.Launcher{{ID: "l-1", Role: launcher.RoleReviewer}}}}
	names := func(rows []agentRow) string {
		var out []string
		for _, r := range rows {
			out = append(out, r.Name)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct{ of, agents, older, conns string }{
		{agentspage.Builders, "octo/b octo/new", "octo/old", ""},
		{"reviewers", "octo/r", "", "l-1"},
		{agentspage.Connections, "", "", "l-1"},
	} {
		d.AgentsPage.Of = c.of
		if a, o, l := names(d.ListAgents()), names(d.ListOlder()), names(d.ListConnections()); a != c.agents || o != c.older || l != c.conns {
			t.Errorf("%s: agents %q, older %q, connections %q", c.of, a, o, l)
		}
	}
}

// What the repository is short of is rows with a pill and Add; the button is
// beside them, so the words don't send anyone to it.
func TestAgentsNeedsRows(t *testing.T) {
	t.Parallel()

	d := pageData{Repo: "acme/app"}
	d.Add.Plan = []planLine{{Text: "Builders: 1 working of 3 needed", Gap: true, Add: "/r/acme/app/agents?open=addagent"}, {Text: "Reviewers: nothing waits for a review"}}
	rows := d.NeedsRows()
	if len(rows) != 1 || rows[0].Pill == nil || rows[0].Pill.Tone != toneWarn || rows[0].Action == nil || rows[0].Action.Label != "Add" {
		t.Errorf("rows: %+v", rows)
	}
	plan := agentplan.Make(agentplan.Facts{PaceTarget: 5, FreeTasks: 2, FreeTiers: []string{"standard", "standard"}})
	d = pageData{Add: addAgentsData{Plan: []planLine{{Text: plan.Builders.Text, Gap: true, Add: "/r/acme/app/agents?open=addagent"}}}}
	if rows := d.NeedsRows(); len(rows) != 1 || rows[0].Title != "Builders: 0 working of 2 needed. No builder launcher" {
		t.Errorf("a missing builder: %+v", rows)
	}
}
