package web

import (
	"context"
	"html"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
)

// #3308: the sheet's steps come from the kind's Spec: each step's copy
// text, link, fields and choices are resolved, and the save step shows
// the four results the Spec words.
func TestSheetStepsFromSpec(t *testing.T) {
	t.Parallel()

	srv, app, _, _, _, _ := routineSite(t)
	_ = srv
	d := &pageData{ConnectorURL: "https://mp.example.com/mcp"}
	k := routineFake{&launcher.Fake{KindName: "routine", Pasted: true}}
	f := &routineForm{ID: "routine", RunsAs: "octo", Serves: "builders and reviewers",
		Fields: []routineField{{Name: "url", Label: "Fire URL"}, {Name: "token", Label: "Token", Secret: true}}}
	got := app.sheetStepsOf(context.Background(), d, k, f)
	if len(got) != 4 {
		t.Fatalf("%d steps, want the Spec's 4", len(got))
	}
	if got[0].Address != d.ConnectorURL || got[0].Copy == nil || got[0].Copy.Value != d.ConnectorURL {
		t.Errorf("step 1: %+v, want the connector address to copy", got[0])
	}
	if c := got[1].Copy; c == nil || c.Value != prompts.SetupLine || c.Label != "Copy the prompt" || got[1].Open == nil || got[1].Open.URL != "https://example.com/routines" {
		t.Errorf("step 2: %+v, want the prompt to copy and the link", got[1])
	}
	if len(got[2].Fields) != 2 || got[2].RunsAs != "octo" || got[2].Serves != f.Serves || !got[2].Tier {
		t.Errorf("step 3: %+v, want both fields and the three choices", got[2])
	}
	if tt := got[3].Test; tt == nil || tt.Failed != "Test failed: the routine refused it" || tt.NoCallBack == "" {
		t.Errorf("step 4: %+v, want the test texts", got[3])
	}
	// Without a connector address (sign-in for it is off) nothing is
	// offered to copy.
	if g := app.sheetStepsOf(context.Background(), &pageData{}, k, f); g[0].Copy != nil || g[0].Address != "" {
		t.Errorf("no connector address, yet step 1 is %+v", g[0])
	}
}

// A kind whose Spec has no Steps still gets a sheet: its details, then
// Save and test; the secret Mergepace makes is shown once, never asked.
func TestSheetDefaultSteps(t *testing.T) {
	t.Parallel()

	_, app, _, _, _, _ := webhookSite(t)
	k := webhookFake{&launcher.Fake{KindName: "hook"}}
	f := &routineForm{ID: "launcher-hook", RunsAs: "octo", Serves: "builders",
		Fields: []routineField{{Name: "url", Label: "Address"}},
		Made:   []routineField{{Name: "signing_secret", Label: "Signing secret"}}}
	got := app.sheetStepsOf(context.Background(), &pageData{}, k, f)
	if len(got) != 2 || len(got[0].Fields) != 1 || got[0].Fields[0].Name != "url" || got[0].RunsAs != "octo" || !got[0].Tier {
		t.Fatalf("steps %+v", got)
	}
	if got[1].Test == nil || got[1].Once != "Signing secret" || !strings.Contains(got[1].Text, "shows it once") {
		t.Errorf("save step %+v", got[1])
	}
	if got[1].Title != "Save and test" {
		t.Errorf("title %q", got[1].Title)
	}
	// A launcher saved at an organization or project has no test: Save.
	f.NoTest = true
	if got = app.sheetStepsOf(context.Background(), &pageData{}, k, f); got[1].Title != "Save" {
		t.Errorf("title at a level %q", got[1].Title)
	}
}

// The page shows the steps in order with the four test results, and no
// step asks for a secret Mergepace makes.
func TestAgentsSheetPage(t *testing.T) {
	t.Parallel()

	srv, app, _, c, _, _ := routineSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	_, page := getTeam(t, c, srv.URL+"/r/acme/app/agents?agent=claude")
	order := []string{"Make one routine", "Paste its Fire URL and token", "Save and test", "After you save, this shows Testing… and then Connected, or what to fix."}
	at := 0
	for _, want := range order {
		i := strings.Index(page[at:], html.EscapeString(want))
		if i < 0 {
			t.Fatalf("%q isn't on the page after the earlier steps:\n%s", want, page)
		}
		at += i
	}
	has(t, page, `data-copy="routine-copy-2"`, "Open the routines ↗", "Starts: builders and reviewers", `aria-label="Which agent?"`)
	// The card says what the Spec's tagline says, not its title, and the
	// panel's title is the card's name, with no step count.
	has(t, page, `<span class="choice-title">A routine on claude.ai</span><span class="choice-line">Test routine in the cloud: started when there is work.</span>`, `<h3 id="routine">Test routine in the cloud</h3>`)
	// The routine's card is the one picked to begin with.
	if !strings.Contains(page, `value="routine" checked`) {
		t.Errorf("the routine's card isn't picked:\n%s", page)
	}
}

// The test shows one line at a time, and a long prompt's box is as tall as
// its text.
func TestSheetTestLineAndRows(t *testing.T) {
	t.Parallel()
	tt := &integration.TestTexts{Testing: "T1", Connected: "C2", Failed: "F3", NoCallBack: "N4"}
	for state, want := range map[string]string{testStateTesting: "T1", testStateConnected: "C2", testStateFailed: "F3", testStateNoCallBack: "N4"} {
		if got := testLine(tt, state); got != want {
			t.Errorf("state %q shows %q, want %q", state, got, want)
		}
	}
	if got := testLine(tt, ""); !strings.Contains(got, "T1") || strings.Contains(got, "F3") || strings.Contains(got, "N4") {
		t.Errorf("before the test: %q", got)
	}
	if n := (sheetCopy{Value: strings.Repeat("x", 600)}).Rows(); n < 10 {
		t.Errorf("a 600-character prompt gets %d rows", n)
	}
	if n := (sheetCopy{Value: "short"}).Rows(); n != 0 {
		t.Errorf("a short text, in a box of one line, gets %d rows", n)
	}
}

// The agent is picked by its name first, and where it runs only when that
// changes the steps. Links from before the names open the same steps.
func TestPickNamedAgent(t *testing.T) {
	t.Parallel()
	app, _, _ := launcherServer(t)
	d := &pageData{Repo: "acme/app", ConnectorURL: "https://x/mcp", TokensOn: true}
	a := &addAgentsData{Routine: &routineForm{ID: "routine", Title: "R"}, Forms: []*routineForm{
		{ID: "launcher-hook", Kind: "hook", Title: "Webhook"}, {ID: "launcher-issue_label", Kind: launcher.KindIssueLabel, Title: "Label"}}}
	names := app.namedAgents(d, a, nil)
	var titles []string
	for _, n := range names {
		titles = append(titles, n.Title)
	}
	if got := strings.Join(titles, ", "); got != "Claude Code, Codex, Grok Build, GitHub Copilot, OpenCode, Google Antigravity, Another agent" {
		t.Errorf("the names are %s", got)
	}
	// Where it is picked it says what it used to be called; the value, and so
	// every old address and saved switch, stays "cursor".
	for _, n := range names {
		if n.Value == "cursor" && (n.pickTitle() != "Grok Build (formerly Cursor)" || n.Preset != "grok" || !n.has(howComputer) || !n.has(howSignIn)) {
			t.Errorf("Grok Build: %q %q, ways %v", n.pickTitle(), n.Preset, n.Ways)
		}
	}
	all, inCI := agentChoices(nil)
	if in := func(l []agentChoice) bool {
		return slices.ContainsFunc(l, func(c agentChoice) bool { return c.Value == "antigravity" })
	}; !in(all) || in(inCI) || inCI[0].Value != "claude" {
		t.Errorf("an agent with no key to sign in with is offered in CI: %v", inCI)
	}
	for _, c := range []struct{ query, form, made, agent, how string }{
		{query: ""}, {query: "how=nope"}, {query: "role=builder&tier=strong"},
		{query: "agent=codex", agent: "codex", how: howSignIn},
		{query: "agent=codex&how=ci", agent: "codex", how: howCI},
		{query: "agent=cursor&how=ci", agent: "cursor", how: howSignIn}, // the way of the agent picked before
		{query: "agent=cursor&how=computer", agent: "cursor", how: howComputer},
		{query: "agent=copilot", agent: "copilot", how: howAssign},
		{query: "agent=opencode", agent: "opencode", how: howComputer},
		{query: "agent=copilot&how=computer", agent: "copilot", how: howComputer},
		{query: "agent=other", agent: agentOther, how: howConnector},
		// Links from before the names.
		{query: "add=routine", agent: "claude", how: "routine"},
		{query: "how=routine", agent: "claude", how: "routine"},
		{query: "how=connector", agent: agentOther, how: howConnector},
		{query: "where=computer", agent: agentOther, how: howComputer},
		{query: "where=computer", made: "codex", agent: "codex", how: howComputer},
		{query: "where=ci", agent: agentOther, how: howCI},
		{query: "where=ci&ci_agent=opencode", agent: "opencode", how: howCI},
		{query: "where=ci&ci_agent=any", agent: agentOther, how: howCI},
		{query: "how=launcher-hook", agent: agentOther, how: "launcher-hook"},
		{query: "agent=antigravity", agent: "antigravity", how: howSignIn},
		{query: "agent=antigravity&how=computer", agent: "antigravity", how: howComputer},
		{query: "agent=antigravity&how=ci", agent: "antigravity", how: howSignIn}, // it can't sign in there
		{query: "how=launcher-issue_label", agent: agentOther, how: "launcher-issue_label"},
		// A refused Save shows its own form.
		{query: "agent=codex", form: "launcher-hook", agent: agentOther, how: "launcher-hook"},
	} {
		q, _ := url.ParseQuery(c.query)
		n, how := pickNamed(names, q, c.form, c.made)
		got := ""
		if n != nil {
			got = n.Value
		}
		if got != c.agent || how != c.how {
			t.Errorf("%q (form %q, made %q) picks %q the way %q, want %q, %q", c.query, c.form, c.made, got, how, c.agent, c.how)
		}
	}
}

// Nothing is picked to begin with. A pick shows that agent's steps alone,
// brings them into view, and asks where it runs only when that matters.
func TestAddAgentByName(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := routineSite(t)
	settleBackground(t, app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	const where = `aria-label="Where does it run?"`
	_, page := getHX(t, c, srv.URL+"/r/acme/app/panel/addagent?role=builder&tier=strong")
	has(t, page, `aria-label="Which agent?"`, `name="agent" value="claude"`, `name="tier" value="strong"`)
	lacks(t, page, where, `id="agent-steps"`, `name="agent" value="claude" checked`)
	_, page = getHX(t, c, srv.URL+"/r/acme/app/panel/addagent?agent=claude")
	has(t, page, `name="agent" value="claude" checked`, where, `name="how" value="routine" checked`, `<h3 id="routine">`, `<h3 id="add-ways" data-show>`, `role="status">Steps for Claude Code are below</p>`, "Waiting for Claude Code to connect…")
	lacks(t, page, `data-autosubmit`, `id="agent-steps" role="group" aria-label="The steps for Claude Code" tabindex="-1" data-show`, `data-focus`)
	// Picking where it runs next brings its steps into view, and the focus stays on the pick.
	_, page = getHX(t, c, srv.URL+"/r/acme/app/panel/addagent?agent=claude&how=routine")
	has(t, page, `aria-label="The steps for Claude Code" tabindex="-1" data-show`, `Steps for Claude Code are below</p>`)
	lacks(t, page, `id="add-ways" data-show`, `data-focus`)
	// Nothing was picked just now (no pick in the request): nothing is announced.
	_, page = getHX(t, c, srv.URL+"/r/acme/app/panel/addagent?role=builder&tier=strong")
	lacks(t, page, "are below</p>")
	_, page = getHX(t, c, srv.URL+"/r/acme/app/panel/addagent?agent=opencode")
	has(t, page, where, `<input type="hidden" name="agent" value="opencode">`)
	lacks(t, page, `<h3 id="routine">`, `<select id="add-agent"`)
	_, page = getHX(t, c, srv.URL+"/r/acme/app/panel/addagent?agent=copilot")
	has(t, page, "assign it to Copilot", "there is nothing to connect")
	_, page = getHX(t, c, srv.URL+"/r/acme/app/panel/addagent?agent=copilot&how=computer")
	// The same setup as the other agents', with no steps of its own.
	has(t, page, `<input type="hidden" name="agent" value="copilot">`)
	lacks(t, page, "This needs the mergepace program on it", "copilot --no-ask-user", "npm install -g @github/copilot\ncopilot login")
}

// The guide's steps for an agent that signs in itself carry this server's
// address, and nothing is asked about where it runs.
func TestAddAgentSignInSteps(t *testing.T) {
	t.Parallel()
	app, _, _ := launcherServer(t)
	d := &pageData{Repo: "acme/app", ConnectorURL: "https://mp.example.com/mcp"}
	for agent, want := range map[string]string{
		"codex":  "codex mcp add mergepace --url https://mp.example.com/mcp",
		"cursor": `"mergepace": { "url": "https://mp.example.com/mcp" }`,

		"antigravity": "https://mp.example.com/mcp",
	} {
		got := app.shortStepsOf(d, namedAgent{Value: agent}, howSignIn)
		if got == nil || len(got.Steps) != 2 || !strings.Contains(got.Steps[0].Copy.Value, want) || got.Steps[1].Copy.Value != "Get your next task from Mergepace in acme/app." {
			t.Errorf("%s: %+v", agent, got)
		}
	}
	got := app.shortStepsOf(d, namedAgent{Value: "codex"}, howSignIn)
	if strings.Contains(got.Steps[0].Copy.Value, "login") || got.IfNot == nil || got.IfNot.Copy.Value != "codex mcp login mergepace" ||
		!strings.HasPrefix(got.Steps[1].Text, "In your copy of the repository, say this to Codex.") || !strings.Contains(got.Steps[1].Text, "Codex asks before it makes a branch and before it pushes. Say yes, for this repository.") {
		t.Errorf("codex: one command, the login under If it doesn't work, and what to say: %+v", got)
	}
}

// The last step says whether the agent has connected, from the agents
// Mergepace saved: one with its name, or one first seen since the steps
// were opened; an agent that was here already is no new one.
func TestAddAgentSeen(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := routineSite(t)
	settleBackground(t, app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	mem := &agents.Memory{}
	app.SeenAgents = &agents.Book{Store: mem}
	opened := app.Now()
	note := func(name string, first time.Time) {
		t.Helper()
		if _, err := mem.NoteAgent(context.Background(), "acme/app", agents.Agent{Name: name, Login: "octo", Via: agents.ViaKey, FirstSeen: first, LastSeen: opened}); err != nil {
			t.Fatal(err)
		}
	}
	seen := func() string {
		app.SeenAgents = &agents.Book{Store: mem} // a list not read yet
		_, part := getHX(t, c, srv.URL+"/r/acme/app/agents/seen?agent=opencode&how=computer&since="+strconv.FormatInt(opened.Unix(), 10))
		return part
	}
	note("octo/builder", opened.Add(-time.Hour))
	has(t, seen(), "Waiting for OpenCode to connect…", `hx-trigger="every 8s"`)
	note("octo/night-shift", opened.Add(time.Minute))
	part := seen()
	has(t, part, "octo/night-shift is connected.")
	lacks(t, part, "hx-get")
}

// #3245: the connector step says "Connector added ✓ as <login>" once
// Mergepace has seen that person's connector call in the repository, and
// not for a call another way or another person.
func TestSheetConnectorSeen(t *testing.T) {
	t.Parallel()

	_, app, _, _, _, _ := routineSite(t)
	mem := &agents.Memory{}
	app.SeenAgents = &agents.Book{Store: mem}
	d := &pageData{Repo: "acme/app", ConnectorURL: "https://mp.example.com/mcp"}
	k := routineFake{&launcher.Fake{KindName: "routine", Pasted: true}}
	f := &routineForm{ID: "routine", RunsAs: "octo"}
	now := time.Now()
	note := func(name, login, via string) {
		t.Helper()
		if _, err := mem.NoteAgent(context.Background(), "acme/app", agents.Agent{Name: name, Login: login, Via: via, FirstSeen: now, LastSeen: now}); err != nil {
			t.Fatal(err)
		}
	}
	if got := app.sheetStepsOf(context.Background(), d, k, f); got[0].Seen != "" {
		t.Errorf("nothing seen, yet step 1 says %q", got[0].Seen)
	}
	note("someone/builder", "other", agents.ViaConnector) // another person's
	note("octo/builder", "octo", agents.ViaKey)           // a key, not the connector
	if got := app.sheetStepsOf(context.Background(), d, k, f); got[0].Seen != "" {
		t.Errorf("only other calls seen, yet step 1 says %q", got[0].Seen)
	}
	note("octo/reviewer", "Octo", agents.ViaConnector)
	if got := app.sheetStepsOf(context.Background(), d, k, f); got[0].Seen != "octo" {
		t.Errorf("connector seen, yet step 1 says %q, want octo", got[0].Seen)
	}
}

// TestAddAgentPickInViewBrowser picks an agent in Add an agent, in a real
// browser (e2e/panelsaid.mjs): the next thing to do is in view and has the
// focus, at 360, 390 and 1280 px, with the keyboard. It runs only with
// MERGEPACE_E2E=1 (e2e/README.md).
func TestAddAgentPickInViewBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	srv, app, _, c, _, _ := routineSite(t)
	settleBackground(t, app)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	runE2E(t, "panelsaid.mjs", "E2E_BASE="+srv.URL, "E2E_COOKIE="+cookieLine(srv.URL, c), "E2E_ADD_AGENT=1")
}
