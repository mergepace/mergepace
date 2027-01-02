package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentswitch"
	"github.com/mergepace/mergepace/internal/agentswitch/agentswitchtest"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/claudecode"
)

// turnOff gives app switches with the agents names off.
func turnOff(t *testing.T, app *Server, names ...string) *agentswitch.Switches {
	t.Helper()
	app.Launch.Agents = agentswitch.New(new(agentswitchtest.Facts).Open, app.Now)
	for _, n := range names {
		if err := app.Launch.Agents.Turn(context.Background(), n, true, "It closed"); err != nil {
			t.Fatal(err)
		}
	}
	return app.Launch.Agents
}

// An agent that is off isn't offered, on a computer or in CI, and every
// agent "Which agent?" names has a switch.
func TestAgentOffIsNotOffered(t *testing.T) {
	t.Parallel()
	app, _, _ := launcherServer(t)
	turnOff(t, app, "codex", "cursor")
	off := agentsOff(context.Background(), app)
	d := &pageData{Repo: "acme/app", ConnectorURL: "https://x/mcp", TokensOn: true}
	a := &addAgentsData{Routine: &routineForm{ID: "routine", Title: "R"}}
	var titles, switched []string
	for _, n := range app.namedAgents(d, a, off) {
		titles = append(titles, n.Title)
	}
	for _, g := range switchedAgents(app) {
		switched = append(switched, g.Title)
	}
	if got := strings.Join(titles, ", "); got != "Claude Code, GitHub Copilot, OpenCode, Google Antigravity, Another agent" {
		t.Errorf("offered: %s", got)
	}
	if got := strings.Join(switched, ", "); got != "Claude Code, Codex, Grok Build, GitHub Copilot, OpenCode, Google Antigravity" {
		t.Errorf("with a switch: %s", got)
	}
	all, inCI := agentChoices(off)
	for _, c := range append(all, inCI...) {
		if c.Value == "codex" {
			t.Error("Codex is offered for a computer or CI")
		}
	}
	// Naming it all the same is refused.
	v := &addAgentsData{}
	app.PublicURL = "https://mergepace.example"
	app.ciFile(context.Background(), "acme/app", url.Values{"ci_agent": {"codex"}}, v)
	if v.CI.File != "" || !strings.Contains(v.CI.Err, "turned Codex off for everyone") {
		t.Errorf("CI file for Codex: %q, %d bytes", v.CI.Err, len(v.CI.File))
	}
}

// A connection of an agent that is off can't be added, and one that exists
// starts nothing, not even a test; it isn't broken, and turned on again it
// starts as before.
func TestAgentOffStopsItsConnections(t *testing.T) {
	t.Parallel()
	app, api, db := launcherServer(t)
	kinds := new(launcher.Registry)
	kinds.Register(&claudecode.Kind{})
	kinds.Register(&launcher.Fake{KindName: "made"})
	app.Launch.Kinds = kinds
	switches := turnOff(t, app, "claude")
	ctx := context.Background()

	code, body := call(t, http.MethodPost, api, sharedToken, `{"repo":"acme/app","kind":"`+claudecode.Name+`","url":"https://api.anthropic.com/v1/claude_code/routines/trig_1/fire","secret":"sk-1"}`)
	if code != http.StatusConflict || !strings.Contains(body, "turned Claude Code off for everyone") || len(db.saved) != 0 {
		t.Fatalf("adding one: %d %s", code, body)
	}

	mine := launcher.Launcher{ID: "l1", Repo: "acme/app", Kind: claudecode.Name, Role: launcher.RoleBuilder}
	other := launcher.Launcher{ID: "l2", Repo: "acme/app", Kind: "made", Role: launcher.RoleBuilder}
	db.saved["l1"], db.saved["l2"] = mine, other
	stopped := LaunchersStopped(app)
	gone := stopped(ctx, "acme/app", []launcher.Launcher{mine, other})
	if len(gone) != 1 || !strings.HasPrefix(gone["l1"], "stopped: whoever runs this server turned Claude Code off") {
		t.Errorf("stopped: %v", gone)
	}
	if _, _, terr := app.startTest(ctx, mine, launcher.RoleBuilder); terr == nil || !strings.Contains(terr.msg, "Nothing was started: ") {
		t.Errorf("a test start: %+v", terr)
	}
	rows := app.launcherStatuses(ctx, "acme/app", app.Now())
	for _, r := range rows {
		if r.Name == "l1" && (r.Status != statusStopped || !strings.HasPrefix(r.Detail, "Stopped: whoever runs this server") || r.SetUpAgain != "") {
			t.Errorf("its row: %+v", r)
		}
		if r.Name == "l2" && r.Status == statusStopped {
			t.Errorf("another agent's row: %+v", r)
		}
	}
	if len(rows) != 2 || db.saved["l1"].Broken != "" {
		t.Errorf("%d rows, broken %q", len(rows), db.saved["l1"].Broken)
	}

	if err := switches.Turn(ctx, "claude", false, ""); err != nil {
		t.Fatal(err)
	}
	if gone := stopped(ctx, "acme/app", []launcher.Launcher{mine, other}); len(gone) != 0 {
		t.Errorf("turned on again: %v", gone)
	}
}

// A worker whose agent is off waits on and gets nothing, and its line says
// why. One whose program doesn't name its agent works as before.
func TestAgentOffGivesItsWorkersNothing(t *testing.T) {
	t.Parallel()
	app, srv, _ := workHubServer(t)
	turnOff(t, app, "codex")
	app.WaitLength = time.Second
	wtok, _ := worker(t, app, "builder")
	kind := workerKind{app}

	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard&agent_name=codex", wtok)
	waiting(app, 1)
	if kind.Available("acme/app", "builder", "standard") {
		t.Error("a worker that runs Codex is available")
	}
	if lines := app.waitingWorkers("acme/app"); len(lines) != 1 || !strings.Contains(lines[0].Agent, "turned Codex off for everyone") || lines[0].Run != "" {
		t.Errorf("its line: %+v", lines)
	}
	if out := <-got; out["start"] != nil {
		t.Errorf("it was given %v", out)
	}
	for _, q := range []string{"&agent_name=claude", ""} {
		got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard"+q, wtok)
		waiting(app, 1)
		if !kind.Available("acme/app", "builder", "standard") {
			t.Errorf("a worker with %q isn't available", q)
		}
		<-got
	}
}

// The switches on This server, in the real server: a press asks first, with
// a reason, and the agent is off for everyone at once.
func TestAgentSwitchesOnThisServer(t *testing.T) {
	t.Parallel()
	app, site, c, db := operatorReportSite(t, "/", "x")
	app.Launch.Store = db
	turnOff(t, app)
	_, page := get(t, c, site.URL+"/admin/server")
	inOrder(t, page, "Agents</h3>", "Claude Code", `action="/admin/server/agent/claude"`, `name="to" value="off"`, `name="why"`, "Turn Claude Code off</button>", "Google Antigravity")
	wantIn(t, "the first agent's row", between(page, `<div class="agent-row">`, `<div class="agent-row">`), `id="agent-claude"`, `action="/admin/server/agent/claude"`)
	res, err := c.PostForm(site.URL+"/admin/server/agent/antigravity", url.Values{"to": {"off"}, "why": {"closed"}})
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	_, page = get(t, c, site.URL+"/admin/server?turned=antigravity")
	inOrder(t, page, "Google Antigravity is off for everyone", "Agents</h3>", "It closed, or is about to.", `name="to" value="on"`, "Turn Google Antigravity on</button>")
	if agentStopped(context.Background(), app, "antigravity") == "" {
		t.Error("it can still start")
	}
}
