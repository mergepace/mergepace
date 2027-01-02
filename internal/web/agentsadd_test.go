package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/launcher/label"
	"github.com/mergepace/mergepace/internal/launcher/webhook"
)

// An Add link opens Add an agent at the routine: no role, tier or slots that would open the
// computer worker's form.
func TestAddLink(t *testing.T) {
	t.Parallel()

	l := agentplan.Line{Role: "builder", Missing: 12, MissingTiers: map[string]int{"strong": 1, "light": 2}}
	got := addLink("acme/app", l)
	u, err := url.Parse(got)
	if err != nil || u.Path != "/r/acme/app/agents" || u.Fragment != "" {
		t.Fatalf("link %q", got)
	}
	q := u.Query()
	if q.Get("open") != "addagent" || q.Has("role") || q.Has("tier") || q.Has("slots") {
		t.Errorf("query %v: want open=addagent and no role, tier or slots", q)
	}
	if addLink("acme/app", agentplan.Line{Role: "reviewer"}) != "" {
		t.Error("a line that misses nothing has an Add")
	}
}

// The Agents page shows the plan's line as it is: a light launcher next to
// a strong one starts the standard work (work starts on its tier or a
// stronger one), so nothing is missing (#3364); with no launcher of the
// tier the line itself says what to add.
func TestPlanLineText(t *testing.T) {
	t.Parallel()

	p := agentplan.Make(agentplan.Facts{
		PaceTarget: 3, FreeTasks: 3, FreeTiers: []string{"strong", "standard", "standard"},
		Agents: []agentplan.Agent{
			{Role: "builder", Tiers: []string{"strong"}},
			{Role: "builder", Tiers: []string{"light"}},
		},
	})
	if l := p.Builders; l.Missing != 0 || p.Gap {
		t.Fatalf("plan misses %d %v: want none, the strong launcher starts the standard work", l.Missing, l.MissingTiers)
	}
	p = agentplan.Make(agentplan.Facts{
		PaceTarget: 3, FreeTasks: 3, FreeTiers: []string{"strong", "standard", "standard"},
		Agents: []agentplan.Agent{{Role: "builder", Tiers: []string{"light"}}},
	})
	if l := p.Builders; l.Missing != 3 || !strings.HasSuffix(l.Text, "No strong builder launcher: add one on the Agents tab") {
		t.Errorf("light launcher only: missing %d, text %q", l.Missing, l.Text)
	}
}

func TestSetupBack(t *testing.T) {
	t.Parallel()

	for back, want := range map[string]string{
		"/r/acme/app/agents": "/r/acme/app/agents", "": "", "https://evil.example/r/a/b/agents": "",
		"//evil.example": "", "/r/acme/app/settings": "", "/r/acme/agents": "", "/r/../x/agents": "",
	} {
		if got := setupBack(back); got != want {
			t.Errorf("setupBack(%q) = %q, want %q", back, got, want)
		}
	}
	if got := setupBackOr("/x"); got != "/cli/setup" {
		t.Errorf("setupBackOr: %q", got)
	}
}

// The Agents screen: the plan on top, "Add agents" with its choices, the
// line after Make, Approve coming back to the screen, CI, and other ways.
func TestAgentsScreenAddAgents(t *testing.T) {
	t.Parallel()

	// Other ways come from the registry: one kind there is enough.
	if _, ok := launcher.KindFor("webhook"); !ok {
		launcher.Register(&webhook.Kind{})
	}
	srv, app, h, c := signedInMergeSite(t)
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	now := time.Now()
	app.Now = func() time.Time { return now }
	h.mu.Lock()
	h.perm = "write"
	h.mu.Unlock()
	forgetPerms(app)
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	page := func(q string) string {
		t.Helper()
		code, b := getTeam(t, c, srv.URL+"/r/acme/app/agents"+q)
		if code != http.StatusOK {
			t.Fatalf("agents page: %d", code)
		}
		return b
	}
	has := func(b string, want ...string) {
		t.Helper()
		for _, w := range want {
			if !strings.Contains(b, w) {
				t.Errorf("page lacks %q", w)
			}
		}
	}

	// The top, then the choices: computer first, every agent adapter and Any command.
	b := page("")
	has(b, "Are there enough?", "Where will they run?", "On a computer or server", "In my CI",
		`<option value="claude">`, `<option value="codex">`, `<option value="any">Any command</option>`,
		"Whichever is installed on the machine", "Make the line to copy", "Other ways", "Webhook", `name="back" value="/r/acme/app/agents"`,
		// Its page in the in-app Help, without MERGEPACE_DOCS_URL too (#2990).
		`<a href="/docs/how-to/webhook" rel="noopener noreferrer">Webhook</a>`)

	// "What they do" starts with Build only: a reviewer on the builder's
	// machine can read its keys, so its approvals wouldn't count (#2995).
	has(b, `value="builder" checked`)
	if strings.Contains(b, `value="reviewer" checked`) {
		t.Error("the worker form starts with Review ticked")
	}

	// The plan's Add link opens the box at the routine, not the other ways.
	b = page("?add=routine")
	has(b, `<div id="add-steps">`)
	if strings.Contains(b, `<details id="other-ways" open>`) {
		t.Error("the Add link opened the other ways")
	}

	// An Add link's choices win over the plan.
	b = page("?role=reviewer&tier=strong&slots=3")
	has(b, `value="reviewer" checked`, `value="strong" checked`, `value="3"`)
	if strings.Contains(b, `value="builder" checked`) || strings.Contains(b, `value="light" checked`) {
		t.Error("the Add link's choices include a builder or a light tier")
	}

	// Make: it comes back to this screen, shows the line, then the steps one by one.
	resp, _ := postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup", url.Values{"repo": {"acme/app"}, "role": {"builder"}, "agent": {"any"}, "back": {"/r/acme/app/agents"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/agents?open=addagent&where=computer#setup-lines" {
		t.Fatalf("make: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	b = page("")
	m := setupCodeRe.FindStringSubmatch(b)
	if m == nil {
		t.Fatalf("no code on the screen:\n%s", b)
	}
	has(b, "Run this on the machine", "Step by step, without running a chain of commands", "Copy", "/cli/setup/part?back=")

	// A machine uses the code: Approve is on this screen and comes back to it.
	st, out := post(t, srv.URL+"/api/v1/cli/setup", "", `{"code":"`+m[1]+`","machine":"build-box-1"}`)
	if st != http.StatusOK || out["request"] == nil {
		t.Fatalf("use: %d %v", st, out)
	}
	b = page("")
	has(b, "A machine named build-box-1", "Approve?", `name="back" value="/r/acme/app/agents"`)
	resp, _ = postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup/approve", url.Values{"code": {m[1]}, "do": {"approve"}, "back": {"/r/acme/app/agents"}})
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/r/acme/app/agents?open=addagent&where=computer" {
		t.Fatalf("approve: %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	if _, b = getTeam(t, c, srv.URL+"/r/acme/app/agents"); !strings.Contains(b, "gets its keys within a few seconds") {
		t.Errorf("no status after Approve:\n%s", b)
	}

	// A back address that isn't an Agents screen goes to /cli/setup.
	resp, _ = postSetupForm(t, c, srv.URL, srv.URL+"/cli/setup", url.Values{"repo": {"acme/app"}, "role": {"builder"}, "back": {"https://evil.example/"}})
	if resp.Header.Get("Location") != "/cli/setup#setup-lines" {
		t.Errorf("back to %q", resp.Header.Get("Location"))
	}

	// CI: its steps, no form.
	b = page("?where=ci")
	// Its docs are outside the guide: plain steps, no link into the
	// private repository (#1881).
	has(b, "Your CI starts the agents", "set MERGEPACE_PUBLIC_URL.</p>")
	if strings.Contains(b, privateRepo) || strings.Contains(b, `href="/launchers/`) {
		t.Error("the CI choice links to docs this server doesn't have")
	}
	if strings.Contains(b, "Make the line to copy") {
		t.Error("the CI choice shows the computer's form")
	}

	// Read-only people see the choices but can't make a line.
	h.mu.Lock()
	h.perm = "read"
	h.octo = "read"
	h.mu.Unlock()
	forgetPerms(app)
	b = page("")
	has(b, "Making the line needs write access")
	if strings.Contains(b, "Make the line to copy") {
		t.Error("a read-only person is offered the form")
	}
}

// What "What they do" starts with (#2995): on a computer Build only, with
// no gap or with builder and reviewer gaps, and Review only when a reviewer
// is the only gap; in CI the roles that miss an agent, or both.
func TestStartRoles(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		where                     string
		builderGap, reviewerGap   bool
		wantBuilder, wantReviewer bool
	}{
		{whereComputer, false, false, true, false},
		{whereComputer, true, true, true, false},
		{whereComputer, true, false, true, false},
		{whereComputer, false, true, false, true},
		{whereCI, false, false, true, true},
		{whereCI, true, true, true, true},
		{whereCI, true, false, true, false},
		{whereCI, false, true, false, true},
	} {
		b, r := startRoles(c.where, c.builderGap, c.reviewerGap)
		if b != c.wantBuilder || r != c.wantReviewer {
			t.Errorf("startRoles(%s, builder gap %v, reviewer gap %v) = build %v, review %v; want %v, %v",
				c.where, c.builderGap, c.reviewerGap, b, r, c.wantBuilder, c.wantReviewer)
		}
	}
}

// "Other ways" and the routine's steps link to the kind's page in the
// in-app Help when the guide has it, on a server without MERGEPACE_DOCS_URL
// too.
func TestGuideDocs(t *testing.T) {
	t.Parallel()

	app := &Server{docsSite: &docsSite{pages: map[string]*docPage{"how-to/webhook": {Name: "how-to/webhook"}}}}
	if got := app.guideDocs("docs/launchers/webhook.md"); got != "/docs/how-to/webhook" {
		t.Errorf("in the guide: %q", got)
	}
	if got := app.guideDocs("docs/launchers/other.md"); got != "" {
		t.Errorf("not in the guide, no docs base: %q", got)
	}
	app.DocsBase = "https://docs.example/"
	if got := app.guideDocs("docs/launchers/other.md"); got != "https://docs.example/launchers/other.md" {
		t.Errorf("not in the guide, with a docs base: %q", got)
	}
	if got := app.guideDocs(""); got != "" {
		t.Errorf("no docs: %q", got)
	}
}

// Only kinds with a Spec of one address and at most one secret that says
// what the kind does get a form; workers and code host kinds never do.
func TestFormKindOf(t *testing.T) {
	t.Parallel()

	if _, ok := formKindOf(webhookFake{&launcher.Fake{KindName: "hook"}}); !ok {
		t.Error("a webhook-like kind has no form")
	}
	if _, ok := formKindOf(routineFake{&launcher.Fake{KindName: "routine", Pasted: true}}); !ok {
		t.Error("a routine kind has no form")
	}
	for name, k := range map[string]launcher.Kind{
		"no spec":         &launcher.Fake{KindName: "plain"},
		"worker":          webhookFake{&launcher.Fake{KindName: launcher.KindWorker}},
		"made but pasted": webhookFake{&launcher.Fake{KindName: "hook", Pasted: true}},
		"pasted but made": routineFake{&launcher.Fake{KindName: "routine"}},
		"two options":     twoOptions{&launcher.Fake{KindName: "two"}},
	} {
		if _, ok := formKindOf(k); ok {
			t.Errorf("%s: has a form", name)
		}
	}
}

// The page that shows a new agent's secret once takes the Team address in
// the bar, so a reload asks for Team with a get, not for the post again.
func TestMadeSecretPageReloadsToTeam(t *testing.T) {
	t.Parallel()
	srv, _, _, c, _, _ := webhookSite(t)
	_, _, b := postAgentsForm(t, c, srv.URL, "/r/acme/app/agents/launcher-new", "", url.Values{"kind": {"hook"}, "url": {"https://agents.example.com/start"}})
	has(t, b, `id="made-secret"`, `data-replace-url="/r/acme/app/agents"`)
}

// A kind whose one option is text (a label) has a form too.
func TestFormKindOfTextOption(t *testing.T) {
	t.Parallel()
	k := &label.Kind{}
	fk, ok := formKindOf(k)
	if !ok {
		t.Fatal("a label has no form")
	}
	if d := fk.Spec().Options[0].Default; d != "" {
		t.Errorf("a label filled in, which no agent starts on: %q", d)
	}
}
