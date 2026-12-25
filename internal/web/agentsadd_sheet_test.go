package web

import (
	"context"
	"github.com/mergepace/mergepace/internal/agents"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
	"html"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"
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

	srv, _, _, c, _, _ := routineSite(t)
	_, page := get(t, c, srv.URL+"/r/acme/app/team")
	order := []string{"Make one routine", "Paste its Fire URL and token", "Save and test", "After you save, this shows Testing… and then Connected, or what to fix."}
	at := 0
	for _, want := range order {
		i := strings.Index(page[at:], html.EscapeString(want))
		if i < 0 {
			t.Fatalf("%q isn't on the page after the earlier steps:\n%s", want, page)
		}
		at += i
	}
	has(t, page, `data-copy="routine-copy-2"`, "Open the routines ↗", "Starts: builders and reviewers", `aria-label="How should agents start?"`)
	// The card says what the Spec's tagline says, not its title, and the
	// panel's title is the card's name, with no step count.
	has(t, page, `<span class="choice-title">A scheduled routine</span><span class="choice-line">Test routine in the cloud: started when there is work.</span>`, `<h3 id="routine">Test routine in the cloud</h3>`)
	// The routine's card is the one picked to begin with.
	if !regexp.MustCompile(`value="routine" checked`).MatchString(page) {
		t.Errorf("the routine's card isn't picked:\n%s", page)
	}
	// Add an agent comes right after your agents right now (mockup
	// Team.dc.html), before How many at once.
	inOrder(t, page, `id="agents-now"`, `id="add-agent-box"`, `id="how-many"`)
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
	if n := (sheetCopy{Value: "short"}).Rows(); n != 1 {
		t.Errorf("a short text gets %d rows", n)
	}
}

// A picked way shows alone: ?how= picks it, an unknown one falls back to
// the first card.
func TestAddMethodsPick(t *testing.T) {
	t.Parallel()
	a := &addAgentsData{Open: true, Routine: &routineForm{ID: "routine", Title: "R"}, Forms: []*routineForm{{ID: "launcher-hook", Title: "Webhook"}}}
	d := &pageData{ConnectorURL: "https://x/mcp", TokensOn: true}
	for how, want := range map[string]string{"": "routine", "launcher-hook": "launcher-hook", "connector": "connector", "ci": "ci", "nope": "routine"} {
		ms, got := addMethods(d, a, url.Values{"how": {how}})
		if got != want {
			t.Errorf("how=%q picks %q, want %q", how, got, want)
		}
		on := 0
		for _, c := range ms.Items {
			if c.On {
				on++
				if c.Value != want {
					t.Errorf("how=%q marks %q", how, c.Value)
				}
			}
		}
		if on != 1 {
			t.Errorf("how=%q marks %d cards", how, on)
		}
	}
	if ms, _ := addMethods(d, &addAgentsData{}, nil); ms != nil {
		t.Error("no routine, yet there are cards")
	}
}

// A card shows as picked only while its steps show: a marked card whose
// steps are hidden can't be pressed to open them (#1082).
func TestAddMethodsMarkedOnlyWithSteps(t *testing.T) {
	t.Parallel()
	srv, app, _, c, _, _ := routineSite(t)
	settleBackground(t, app)
	seen := &agents.Memory{}
	if _, err := seen.NoteAgent(context.Background(), "acme/app", agents.Agent{Name: "octo/builder", Via: agents.ViaKey, FirstSeen: time.Now(), LastSeen: time.Now()}); err != nil {
		t.Fatal(err)
	}
	app.SeenAgents = &agents.Book{Store: seen}
	marked := regexp.MustCompile(`name="how" value="([^"]*)" checked`)
	for query, want := range map[string]string{"": "", "?add=1": "routine", "?how=routine": "routine"} {
		_, page := get(t, c, srv.URL+"/r/acme/app/team"+query)
		if !strings.Contains(page, `name="how" value="routine"`) {
			t.Fatalf("%q: no cards", query)
		}
		got := ""
		if m := marked.FindStringSubmatch(page); m != nil {
			got = m[1]
		}
		if got != want {
			t.Errorf("%q marks %q, want %q", query, got, want)
		}
		if steps := strings.Contains(page, `id="add-steps"`); steps != (want != "") {
			t.Errorf("%q: steps show %v with %q marked", query, steps, got)
		}
	}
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
