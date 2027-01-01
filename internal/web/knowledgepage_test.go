package web

import (
	"context"
	"encoding/json"
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/integration/integrationtest"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// Knowledge (knowledgepage.go): what agents read before every task, as one
// page of rows that open side panels.

var (
	knowledgeRowRe  = regexp.MustCompile(`(?s)<a class="mp-feature" id="feature-([^"]+)".*?</a>`)
	knowledgeSectRe = regexp.MustCompile(`<h2 id="section-[a-z-]+-title">([^<]+)</h2>`)
)

func knowledgeOf(t *testing.T, c *http.Client, site string) string {
	t.Helper()
	code, page := get(t, c, site+"/r/acme/app/knowledge")
	if code != http.StatusOK || !strings.Contains(page, "<h1>Knowledge</h1>") {
		t.Fatalf("Knowledge: %d\n%s", code, page)
	}
	return html.UnescapeString(page)
}

// knowledgeRow is a row of the page, as text, by its panel's ID; "" when
// there is none.
func knowledgeRow(page, id string) string {
	for _, m := range knowledgeRowRe.FindAllStringSubmatch(page, -1) {
		if m[1] == id {
			return panelText(m[0])
		}
	}
	return ""
}

// ownRulesOf saves blocks as acme/app's own rules for agents.
func (p *panelSite) rules(blocks ...agentrules.Block) {
	p.t.Helper()
	if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentRules = blocks }); err != nil {
		p.t.Fatal(err)
	}
}

// raw is an htmx request's answer as sent, for values with quotes in them:
// rawForm reads a form out of it.
func (p *panelSite) raw(method, path string, form url.Values) string {
	p.t.Helper()
	req, _ := http.NewRequest(method, p.srv.URL+"/r/acme/app"+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", p.srv.URL)
	req.Header.Set("HX-Request", "true")
	req.Header.Set("HX-Target", "panel")
	resp, err := p.c.Do(req)
	if err != nil {
		p.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(b), "data-panel=") {
		p.t.Fatalf("%s %s: %d\n%s", method, path, resp.StatusCode, b)
	}
	return string(b)
}

// form is what panel id's form sends as it stands.
func (p *panelSite) form(id string) url.Values {
	p.t.Helper()
	return rawForm(panelForm(p.raw(http.MethodGet, "/panel/"+id, nil)))
}

func rawForm(form url.Values) url.Values {
	for _, vals := range form {
		for i := range vals {
			vals[i] = html.UnescapeString(vals[i])
		}
	}
	return form
}

// press posts a form of a panel at its own address, saying yes to "Looser:".
func (p *panelSite) press(path string, form url.Values) string {
	p.t.Helper()
	body := p.raw(http.MethodPost, path, form)
	if strings.Contains(body, `class="ui-looser"`) {
		body = p.raw(http.MethodPost, path, rawForm(panelUseIt(body)))
	}
	return html.UnescapeString(body)
}

// panelForms are the forms of a panel beside its main one, by their button.
func panelButton(t *testing.T, panel, button string) (path string, form url.Values) {
	t.Helper()
	for _, m := range regexp.MustCompile(`(?s)<form method="post" action="/r/acme/app([^"]+)".*?</form>`).FindAllStringSubmatch(panel, -1) {
		if !strings.Contains(m[0], ">"+button+"</button>") {
			continue
		}
		form = url.Values{}
		for _, f := range regexp.MustCompile(`(?s)<input type="hidden" name="([^"]*)" value="([^"]*)">`).FindAllStringSubmatch(m[0], -1) {
			form.Add(f[1], f[2])
		}
		return m[1], form
	}
	t.Fatalf("no %q button:\n%s", button, panel)
	return "", nil
}

// The page has its four sections in order, under its question, with the tab
// marked; the workspace's and the code host's pages aren't read for it.
func TestKnowledgeSections(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	page := knowledgeOf(t, p.c, p.srv.URL)
	var got []string
	for _, m := range knowledgeSectRe.FindAllStringSubmatch(page, -1) {
		got = append(got, m[1])
	}
	if want := []string{"House rules", "Documents and skills", "Decisions", "Your code"}; !slices.Equal(got, want) {
		t.Fatalf("sections %v, want %v", got, want)
	}
	wantIn(t, "page", page, "What do agents read before every task?", `<a href="/r/acme/app/knowledge" aria-current="page">Knowledge</a>`)
	for id, want := range map[string]string{"r3": "5 basics", "addrule": "", "docs2": "None", "code": "What Mergepace worked out", "files": "Not checked yet"} {
		if row := knowledgeRow(page, id); !strings.Contains(row, want) {
			t.Errorf("row %s says %q, want %q", id, row, want)
		}
	}
}

// Rules, checked rules and the checklist's lines are one list; saving one
// writes its own saved form and leaves the others as they are.
func TestHouseRulesAreOneList(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	told := agentrules.Block{Title: "Small steps", Text: "One change at a time.", Roles: []string{"builder"}}
	checked := agentrules.Block{Title: "Few lines", Text: "Keep it small.", Principle: agentrules.Principle{ID: "p1", CheckedBy: agentrules.ByRule,
		Check: &principles.Check{Kind: principles.MaxLines, Max: 400}, WhenFails: agentrules.BlockMerge, AppliesTo: []string{"cmd/**"}}}
	p.rules(told, checked)
	page := knowledgeOf(t, p.c, p.srv.URL)
	rows := knowledgeRowRe.FindAllStringSubmatch(page, -1)
	toldID := rows[0][1]
	if !strings.HasPrefix(toldID, "rule.") || rows[1][1] != "r1.p1" || rows[2][1] != "r2-0" {
		t.Fatalf("the list isn't one: %v %v %v", rows[0][1], rows[1][1], rows[2][1])
	}
	for id, want := range map[string]string{toldID: "Told", "r1.p1": "Stop the merge", "r2-0": "Only reports"} {
		if row := knowledgeRow(page, id); !strings.Contains(row, want) {
			t.Errorf("%s: %q, want %q", id, row, want)
		}
	}
	// The checked one: only its words change; how it is checked stays.
	form := p.form("r1.p1")
	form.Set("text", "Keep each change small.")
	body := p.press("/rules/principles", form)
	wantIn(t, "saved", body, `data-panel="r1.p1"`, "Saved: “Few lines”", ">Undo</button>", `id="section-house-rules" hx-swap-oob="true"`)
	st := agentSaved(t, p.app)
	want := checked
	want.Text = "Keep each change small."
	if !sameJSON(st.AgentRules, []agentrules.Block{told, want}) || st.PRChecklist != nil {
		t.Fatalf("saved %+v %+v", st.AgentRules, st.PRChecklist)
	}
	// The told one.
	form = p.form(toldID)
	form.Set("rule_text.0", "One step.")
	p.press("/rules/agent-rules", form)
	told.Text = "One step."
	if st = agentSaved(t, p.app); !sameJSON(st.AgentRules, []agentrules.Block{told, want}) || st.PRChecklist != nil {
		t.Fatalf("saved %+v %+v", st.AgentRules, st.PRChecklist)
	}
	// The checklist: its own setting, and nothing of the rules.
	form = p.form("r2")
	form.Set("docs", "0")
	wantIn(t, "checklist", p.press("/settings/merge", form), "Saved: what comes with a change", ">Undo</button>", `data-panel="r2"`)
	if st = settingsNow(context.Background(), p.app, "acme/app"); !sameJSON(st.AgentRules, []agentrules.Block{told, want}) || st.PRChecklist == nil || *st.PRChecklist.Docs || !*st.PRChecklist.Tests || st.PRChecklist.CodeFiles != nil {
		t.Fatalf("saved %+v %+v", st.AgentRules, st.PRChecklist)
	}
}

// Add: the words alone make a told rule; asking for a check offers the one
// that fits first, and saves nothing until the person picks what it does.
func TestAddAHouseRule(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := p.form("addrule")
	if form.Get("check") != "yes" || form.Get("role") != "" {
		t.Fatalf("the form starts at %v", form)
	}
	form.Set("words", "Be kind in reviews. It costs nothing.")
	form.Set("check", "no")
	form.Set("role", "reviewer")
	body := p.press("/rules/agent-rules", form)
	wantIn(t, "told", body, "Saved: “Be kind in reviews” → added", ">Undo</button>", `data-panel="addrule"`)
	st := agentSaved(t, p.app)
	if len(st.AgentRules) != 1 || st.AgentRules[0].IsPrinciple() || st.AgentRules[0].Text != "Be kind in reviews. It costs nothing." || !slices.Equal(st.AgentRules[0].Roles, []string{"reviewer"}) {
		t.Fatalf("told rule: %+v", st.AgentRules)
	}
	form = p.form("addrule")
	form.Set("words", "Never put a password in the code.")
	form.Set("role", "builder")
	body = p.press("/rules/agent-rules", form)
	wantIn(t, "offer", body, "Mergepace can check this by itself", "When the check fails")
	if text := panelText(body); strings.Contains(text, "PRIVATE KEY") {
		t.Errorf("the pattern is on screen: %s", text)
	}
	if st = agentSaved(t, p.app); len(st.AgentRules) != 1 {
		t.Fatalf("saved before the second step: %+v", st.AgentRules)
	}
	next := rawForm(panelForm(p.raw(http.MethodPost, "/rules/agent-rules", form)))
	next.Set("when_fails", "send_back")
	p.press("/rules/principles", next)
	st = agentSaved(t, p.app)
	b := st.AgentRules[1]
	if len(st.AgentRules) != 2 || !b.IsPrinciple() || b.Check.Kind != principles.AddsPattern || !b.Check.Regexp || b.Fails() != agentrules.SendBack || !slices.Equal(b.Roles, []string{"builder"}) {
		t.Fatalf("checked rule: %+v", st.AgentRules)
	}
	// Its pattern is under For engineers.
	if body := p.open("r1." + b.ID); strings.Contains(panelText(body), "PRIVATE KEY") || !strings.Contains(body, "For engineers") {
		t.Errorf("the rule's own panel shows its pattern")
	}
	wantIn(t, "engineers", p.open("check."+b.ID), "PRIVATE KEY", "Text to look for")
	// Undo asks, as removing one always does, then takes it out again.
	path, undo := panelButton(t, p.press("/rules/principles", url.Values{"action": {"save"}, "v": {principlesVersion(st)}, "title": {"T"}, "text": {"T."}, "checked_by": {"reviewer"}}), "Undo")
	p.press(path, undo)
	if st = agentSaved(t, p.app); len(st.AgentRules) != 2 {
		t.Fatalf("Undo left %+v", st.AgentRules)
	}
}

// "Only tell agents" in the second step of Add saves, and so does the form
// that came back because it had no words.
func TestOnlyTellAgentsSaves(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.rules(agentrules.Block{Title: "First", Text: "First."})
	form := p.form("addrule")
	form.Set("words", "Never put a password in the code.")
	path, only := panelButton(t, html.UnescapeString(p.raw(http.MethodPost, "/rules/agent-rules", form)), "Only tell agents")
	wantIn(t, "only tell", p.press(path, only), "Saved: ", "added")
	form = p.form("addrule")
	form.Set("words", "")
	again := p.raw(http.MethodPost, "/rules/agent-rules", form)
	wantIn(t, "no words", again, "Write the rule first")
	form = rawForm(panelForm(again))
	form.Set("words", "Be kind.")
	form.Set("check", "no")
	wantIn(t, "told", p.press("/rules/agent-rules", form), "Saved: ", "added")
	if st := agentSaved(t, p.app); len(st.AgentRules) != 3 || st.AgentRules[1].IsPrinciple() || st.AgentRules[2].IsPrinciple() {
		t.Fatalf("saved %+v", st.AgentRules)
	}
}

// "Use what is set above" asks when the workspace has a line off that the
// repository keeps on, whatever the server says, and Undo puts it back.
func TestChecklistResetAsks(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	on, off := true, false
	p.app.Config.PRChecklist = prchecks.Settings{Tests: &on}
	p.app.Settings.Base.PRChecklist = prchecks.Settings{Tests: &on}
	p.hl.set(&p.hl.org, levelsOrg, levels.PRChecklist, levels.Entry{Value: prchecks.Settings{Tests: &off}})
	p.hl.set(&p.hl.repo, levelsRepo, levels.PRChecklist, levels.Entry{Value: prchecks.Settings{Tests: &on}})
	p.app.LevelsChanged()
	path, reset := panelButton(t, p.open("r2"), "Use what is set above")
	body := p.raw(http.MethodPost, path, reset)
	if !strings.Contains(body, `class="ui-looser"`) || p.form("r2").Get("tests") != "1" {
		t.Fatalf("it didn't ask:\n%s", panelText(body))
	}
	body = p.raw(http.MethodPost, path, rawForm(panelUseIt(body)))
	if got := p.form("r2").Get("tests"); got != "0" {
		t.Fatalf("tests %q after the reset:\n%s", got, panelText(body))
	}
	path, undo := panelButton(t, body, "Undo")
	body = p.press(path, rawForm(undo))
	if got := p.form("r2").Get("tests"); got != "1" {
		t.Fatalf("tests %q after Undo:\n%s", got, panelText(body))
	}
}

// A page the workspace lists shows only while its connection serves this
// repository, as agents get it; else it is counted, not named.
func TestDocumentsNotServedAreOnlyCounted(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	page := agentrules.Reference{Source: "confluence", Address: "ENG:7", Title: "Runbook", AddedBy: "1", MustRead: true}
	p.hl.set(&p.hl.org, levelsOrg, levels.References, levels.Entry{Value: []agentrules.Reference{page}})
	conns := &fakeConnections{}
	p.app.Connections = conns
	p.app.Launch.Store = &fakeRefs{}
	p.app.LevelsChanged()
	p.app.keepRepoFacts("acme/app", true, 5)
	serve := func(repo string) {
		conns.mu.Lock()
		conns.rows = map[string]store.Connection{"c-1": {ID: "c-1", Level: "org", LevelID: "github.com:5", Integration: "confluence",
			Options: map[string]string{"url": "https://acme.atlassian.net/wiki"}, Scope: map[string]string{"spaces": "ENG"}, Audience: store.ConnectionAudienceAdmins, MayServe: []string{repo}, SealedSecret: []byte("sealed")}}
		conns.mu.Unlock()
	}
	serve("acme/other")
	body := p.open("docs2")
	wantIn(t, "not served", body, "1 document from above isn't for this repository")
	wantNotIn(t, "not served", body, "Runbook")
	serve("acme/app")
	body = p.open("docs2")
	wantIn(t, "served", body, "Runbook", "Always read")
	wantNotIn(t, "served", body, "from above isn't")
}

// While the setting can't be read, the files' panel says so and calls
// nothing missing.
func TestFilesPanelWithoutTheSetting(t *testing.T) {
	t.Parallel()
	site, app, c, _ := filesSite(t)
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return nil })
	_, _, body := panelHX(t, c, site, http.MethodGet, "/r/acme/app/panel/files", nil)
	wantIn(t, "files", body, "can't say what is missing")
	if strings.Contains(body, ">Missing<") {
		t.Errorf("a file is called missing:\n%s", panelText(body))
	}
}

// The text agents get about the code is in its panel, and turning it off
// takes it away there and from the row.
func TestAgentsTextIsShown(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	keepTree(t, p.app)
	if row := knowledgeRow(knowledgeOf(t, p.c, p.srv.URL), "code"); !strings.Contains(row, "Mostly Go.") || !strings.Contains(row, "Sent") {
		t.Fatalf("row: %q", row)
	}
	_, text, _ := aboutCodeNow(context.Background(), p.app, "acme/app")
	if body := p.open("code"); text == "" || !strings.Contains(body, text) {
		t.Fatalf("the panel lacks the agents' text %q:\n%s", text, body)
	}
	body := p.save("code", url.Values{"prompts.about_code": {"off"}})
	wantIn(t, "off", body, "Saved: ", aboutCodeOffText)
	wantNotIn(t, "off", body, "Mostly Go.")
	if row := knowledgeRow(knowledgeOf(t, p.c, p.srv.URL), "code"); !strings.Contains(row, "Not sent") {
		t.Errorf("row after off: %q", row)
	}
}

// Must agents read it: off unless somebody says so, a field of its own, and
// taking it off asks "Looser:" first.
func TestDocumentMustBeRead(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := p.form("z_address")
	if form.Get("must") != "off" {
		t.Fatalf("the default is %q", form.Get("must"))
	}
	form.Set("where", "web")
	form.Set("address", "https://docs.example.com/handbook")
	body := p.press("/rules/agent-rules", form)
	wantIn(t, "added", body, "Saved: “handbook” → added")
	st := agentSaved(t, p.app)
	if len(st.AgentReferences) != 1 || st.AgentReferences[0].MustRead || st.AgentReferences[0].Title != "handbook" {
		t.Fatalf("saved %+v", st.AgentReferences)
	}
	id := regexp.MustCompile(`/panel/(doc\.[0-9a-f]+)`).FindStringSubmatch(p.open("docs2"))[1]
	form = p.form(id)
	form.Set("ref_must.0", "on")
	code, _, body := p.hx(http.MethodPost, "/r/acme/app/rules/agent-rules", form)
	if code != http.StatusOK || strings.Contains(body, "ui-looser") || !agentSaved(t, p.app).AgentReferences[0].MustRead {
		t.Fatalf("turning it on is never looser: %d\n%s", code, body)
	}
	form = p.form(id)
	form.Set("ref_must.0", "off")
	body = p.raw(http.MethodPost, "/rules/agent-rules", form)
	if !strings.Contains(body, "Looser: agents no longer must read") || !agentSaved(t, p.app).AgentReferences[0].MustRead {
		t.Fatalf("turning it off didn't ask:\n%s", body)
	}
	if body = p.raw(http.MethodPost, "/rules/agent-rules", rawForm(panelUseIt(body))); agentSaved(t, p.app).AgentReferences[0].MustRead {
		t.Fatalf("the yes button saved nothing:\n%s", body)
	}
	// Removed, Undo puts it back as it was.
	path, remove := panelButton(t, p.open(id), "Remove it")
	was := agentSaved(t, p.app).AgentReferences
	path, undo := panelButton(t, p.press(path, remove), "Undo")
	if left := agentSaved(t, p.app).AgentReferences; len(left) != 0 {
		t.Fatalf("not removed: %+v", left)
	}
	p.press(path, undo)
	if now := agentSaved(t, p.app).AgentReferences; !sameJSON(now, was) {
		t.Fatalf("put back %+v, want %+v", now, was)
	}
}

// One the workspace says must be read shows by whom, with no control.
func TestMustReadFromAboveHasNoControl(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	ref := agentrules.Reference{Source: "web", Address: "https://docs.example.com/a", Title: "Guide", AddedBy: "1"}
	above := ref
	above.MustRead = true
	p.hl.set(&p.hl.org, levelsOrg, levels.References, levels.Entry{Value: []agentrules.Reference{above}})
	p.app.LevelsChanged()
	p.app.keepRepoFacts("acme/app", false, 5)
	if _, _, err := p.app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = []agentrules.Reference{ref} }); err != nil {
		t.Fatal(err)
	}
	list := p.open("docs2")
	wantIn(t, "list", list, "From the workspace.", "Always read")
	body := p.open(regexp.MustCompile(`/panel/(doc\.[0-9a-f]+)`).FindStringSubmatch(list)[1])
	wantIn(t, "document", body, "Agents must always read it. Set by the workspace.")
	wantNotIn(t, "document", body, "ref_must.")
}

// Old addresses lead to the page, the query kept.
func TestKnowledgeOldAddresses(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	for from, want := range map[string]string{
		"/decisions":                           "/knowledge?open=dec",
		"/decisions?done=recorded":             "/knowledge?done=recorded&open=dec",
		"/rules?open=agent-rules":              "/knowledge?open=addrule",
		"/rules?open=agent-rules&changes=7":    "/knowledge?changes=7&open=docs2",
		"/rules?open=principles":               "/knowledge",
		"/rules?open=principles&edit=p3":       "/knowledge?open=r1.p3",
		"/rules?open=checklist":                "/knowledge?open=r2",
		"/rules?open=checklist&from=email&x=1": "/knowledge?from=email&open=r2&x=1",
	} {
		c := *p.c
		c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		resp, err := c.Get(p.srv.URL + "/r/acme/app" + from)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if got := resp.Header.Get("Location"); resp.StatusCode != http.StatusSeeOther || got != "/r/acme/app"+want {
			t.Errorf("%s: %d %q, want %q", from, resp.StatusCode, got, want)
		}
	}
	// A panel named in the page's address is open in it, without script too.
	if page := knowledgeOf(t, p.c, p.srv.URL); strings.Contains(page, "data-panel=") {
		t.Error("a panel is open unasked")
	}
	_, page := get(t, p.c, p.srv.URL+"/r/acme/app/knowledge?open=addrule")
	wantIn(t, "open", page, `data-panel="addrule"`, "Say it in your own words")
}

// What moved is gone from Rules, and Setup has no step for the files.
func TestKnowledgeLeftTheOldPages(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	_, page := get(t, p.c, p.srv.URL+"/r/acme/app/rules?open=more")
	wantNotIn(t, "Rules", page, `id="principles"`, `id="more-agent-rules"`, `id="more-checklist"`, `id="agents-know"`, "about-code", `/decisions"`)
	d := setupRows("https://github.com", "acme/app", "", append(requiredDone(), setupcheck.Row{Key: setupcheck.KeyRepoFiles, State: setupcheck.Optional, Title: "Repository files",
		Files: &setupcheck.RepoFilesFound{Kinds: []setupcheck.RepoFile{{Kind: "agents", Status: setupcheck.FileMissing}}}}), setupCan{Edit: true}, nil)
	d.Repo = "acme/app"
	d.setFlow(nil, true)
	for _, st := range d.Flow {
		if st.Title == "Repository files" {
			t.Error("Setup still has the files' step")
		}
	}
	for _, r := range slices.Concat(d.Todo, d.Done, d.Optional) {
		if r.Key == setupcheck.KeyRepoFiles {
			t.Error("Setup still lists the files")
		}
	}
}

// A member sees every value and why they can't change it; each post is refused.
func TestKnowledgeMember(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.rules(agentrules.Block{Title: "Small steps", Text: "One change at a time."}, reviewerPrinciple("p1", "Clean code", agentrules.Warn))
	p.setPerm("write")
	page := knowledgeOf(t, p.c, p.srv.URL)
	wantIn(t, "page", page, "Small steps", "Clean code")
	told := knowledgeRowRe.FindStringSubmatch(page)[1]
	for _, id := range []string{"addrule", told, "r1.p1", "check.p1", "r2", "z_listfiles", "z_packs", "docs2", "code", "files"} {
		body := p.open(id)
		wantIn(t, id, body, "admins")
		if regexp.MustCompile(`<button type="submit"`).MatchString(body) {
			t.Errorf("%s has a button for a member:\n%s", id, body)
		}
	}
	before := agentSaved(t, p.app)
	for path, form := range map[string]url.Values{
		"/rules/agent-rules": {"action": {"add"}, "words": {"x"}, "check": {"no"}},
		"/rules/principles":  {"action": {"remove"}, "id": {"p1"}},
		"/settings/merge":    {"action": {"checklist_save"}, "tests": {"0"}},
	} {
		_, _, body := p.hx(http.MethodPost, "/r/acme/app"+path, form)
		wantIn(t, path, body, `role="alert"`, "only the repository's admins", "data-panel=")
	}
	if after := agentSaved(t, p.app); !sameJSON(after.AgentRules, before.AgentRules) || after.PRChecklist != nil {
		t.Errorf("a member changed something: %+v", after)
	}
}

// Two people: the later save gets the message in the panel, with the newer
// value, and changes nothing.
func TestKnowledgeStale(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.rules(reviewerPrinciple("p1", "Clean code", agentrules.Warn))
	form := p.form("r1.p1")
	p.rules(reviewerPrinciple("p1", "Cleaner code", agentrules.Warn))
	form.Set("text", "Mine.")
	_, _, body := p.hx(http.MethodPost, "/r/acme/app/rules/principles", form)
	wantIn(t, "stale", body, panelStale, "Cleaner code", `data-panel="r1.p1"`)
	if b := agentSaved(t, p.app).AgentRules[0]; b.Title != "Cleaner code" || b.Text == "Mine." {
		t.Errorf("saved over it: %+v", b)
	}
	// One that is gone says so.
	p.rules()
	wantIn(t, "gone", p.open("r1.p1"), "This rule isn't here any more.")
}

// Without script a panel's form posts, and the page comes back with the panel
// and what happened in it.
func TestKnowledgeWithoutScript(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	form := p.form("addrule")
	form.Set("words", "")
	code, body := agentRulesSend(t, p.c, p.srv.URL, form, false)
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("no words: %d", code)
	}
	wantIn(t, "no words", body, "<h1>Knowledge</h1>", `data-panel="addrule"`, "Write the rule first.")
	form.Set("words", "Be kind.")
	form.Set("check", "no")
	if code, body = agentRulesSend(t, p.c, p.srv.URL, form, false); code != http.StatusOK || !strings.Contains(body, "Be kind") {
		t.Fatalf("add: %d\n%s", code, body)
	}
}

// The page comes from what is saved: with a code host that never answers it
// still shows the rules, the decisions and the code.
func TestKnowledgeAsksTheHostForNothing(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	keepTree(t, p.app)
	p.rules(agentrules.Block{Title: "Small steps", Text: "One change at a time."})
	knowledgeOf(t, p.c, p.srv.URL) // the person's access is known now
	var asked []string
	next := p.app.GitHub.HTTP.Transport
	if next == nil {
		next = http.DefaultTransport
	}
	host := &hostFor{next: next, prefix: "/", answer: func(r *http.Request) (int, string) {
		asked = append(asked, r.URL.Path)
		return http.StatusBadGateway, `{}`
	}}
	gh := *p.app.GitHub.HTTP
	gh.Transport = host
	p.app.GitHub.HTTP = &gh
	page := knowledgeOf(t, p.c, p.srv.URL)
	wantIn(t, "page", page, "Small steps", "Mostly Go.")
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.asked > 0 {
		t.Errorf("the page asked the code host %d times: %q", host.asked, asked)
	}
}

// Without a database or settings the page still says what it can, and why.
func TestKnowledgeWithoutSettings(t *testing.T) {
	t.Parallel()
	srv := appServer(t, "mergepace-x")
	page := knowledgeOf(t, srv.Client(), srv.URL)
	for _, id := range []string{"addrule", "docs2", "dec", "code", "files"} {
		if knowledgeRow(page, id) == "" {
			t.Errorf("no row %s", id)
		}
	}
}

// The files' panel lists what was found, and the one under it makes the task.
func TestKnowledgeFiles(t *testing.T) {
	t.Parallel()
	site, app, c, list := filesSite(t)
	page := knowledgeOf(t, c, site)
	if row := knowledgeRow(page, "files"); !strings.Contains(row, "missing") {
		t.Fatalf("row %q", row)
	}
	_, _, body := panelHX(t, c, site, http.MethodGet, "/r/acme/app/panel/files", nil)
	inOrder(t, body, `href="/r/acme/app/knowledge?open=z_addfiles"`, "Have an agent add them", "Missing", "How much do they matter?")
	if n := strings.Count(body, "Have an agent add them"); n != 1 {
		t.Errorf("offered %d times", n)
	}
	if n := strings.Count(body, `class="primary`) + strings.Count(body, `button primary`); n != 1 {
		t.Errorf("%d filled buttons\n%s", n, body)
	}
	today := liveNow(t, app, c, site)
	if n := strings.Count(today, "4 files are missing"); n != 1 {
		t.Errorf("Today offers it %d times", n)
	}
	_, _, body = panelHX(t, c, site, http.MethodGet, "/r/acme/app/panel/z_addfiles", nil)
	form := panelForm(body)
	form.Set("license", "WTFPL")
	_, _, body = panelHX(t, c, site, http.MethodPost, "/r/acme/app/setup/repo-files", form)
	wantIn(t, "a bad answer", body, "Pick a license from the list", `data-panel="z_addfiles"`)
	form.Set("license", "MIT")
	_, _, body = panelHX(t, c, site, http.MethodPost, "/r/acme/app/setup/repo-files", form)
	wantIn(t, "made", body, "Saved: a task for the files.", "See the task", `data-panel="z_addfiles"`)
	if got := openFilesTasks(t, list); len(got) != 1 {
		t.Fatalf("%d tasks", len(got))
	}
	if today = liveNow(t, app, c, site); strings.Contains(today, "files are missing") {
		t.Error("Today still offers it while an agent adds them")
	}
}

// With no agent to start, the files' panels say what is needed first, and
// Today doesn't offer it.
func TestKnowledgeFilesNeedAnAgent(t *testing.T) {
	t.Parallel()
	site, app, c, _ := filesSite(t)
	app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	for _, id := range []string{"files", "z_addfiles"} {
		_, _, body := panelHX(t, c, site, http.MethodGet, "/r/acme/app/panel/"+id, nil)
		wantIn(t, id, body, "An agent can add the missing files. No agent is connected.", "Connect an agent</a>")
		if strings.Contains(body, `action="/r/acme/app/setup/repo-files"`) || strings.Contains(body, "Have an agent add them</a>") {
			t.Errorf("%s: offered with no agent", id)
		}
	}
	if today := liveNow(t, app, c, site); strings.Contains(today, "files are missing") {
		t.Error("Today offers it with no agent")
	}
}

// The ready-made sets come first while there is no rule: one press adds one,
// they go, and Undo brings them back.
func TestKnowledgeReadyMadeFirst(t *testing.T) {
	t.Parallel()
	srv, _, _, c := signedInMergeSite(t)
	const title = "Start with ready-made rules"
	page := knowledgeOf(t, c, srv.URL)
	inOrder(t, page, "What should agents know?", title, "Security basics", "Tests with code", `id="section-`)
	at := strings.Index(page, `value="tests"`)
	v := regexp.MustCompile(`name="v" value="([^"]*)"`).FindStringSubmatch(page[strings.LastIndex(page[:at], "<form"):])
	form := url.Values{"action": {"pack"}, "pack": {"tests"}, "v": {v[1]}}
	_, _, body := panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/rules/principles", form)
	wantIn(t, "added", body, "Saved: added Tests with code (1 rule).", `<div id="knowledge-first" hx-swap-oob="true"></div>`)
	if strings.Contains(knowledgeOf(t, c, srv.URL), title) {
		t.Error("still offered beside a rule")
	}
}

// Decisions: the panel records one, strikes one, and confirms a comment, and
// a refusal is said in the panel.
func TestKnowledgeDecisions(t *testing.T) {
	t.Parallel()
	srv, app, c, _ := decisionsSite(t, "write")
	fake := newSuggestFake()
	app.Launch.Store = fake
	if err := fake.SaveDecisionSuggestion(context.Background(), store.DecisionSuggestion{Repo: "acme/app", CommentID: 7, Issue: 88, Text: "Old links expire.", Author: "lead", Created: time.Now(), Updated: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if row := knowledgeRow(knowledgeOf(t, c, srv.URL), "dec"); !strings.Contains(row, "1 to confirm") {
		t.Fatalf("row %q", row)
	}
	press := func(path string, form url.Values) string {
		t.Helper()
		code, _, body := panelHX(t, c, srv.URL, http.MethodPost, "/r/acme/app/decisions"+path, form)
		if code != http.StatusOK || !strings.Contains(body, `data-panel="dec"`) {
			t.Fatalf("%s: %d\n%s", path, code, body)
		}
		return body
	}
	wantIn(t, "confirm", press("/confirm", url.Values{"comment": {"7"}}), "Saved: the decision.", "Old links expire.")
	wantIn(t, "record", press("", url.Values{"text": {"Use Postgres"}}), "Saved: the decision.", "Use Postgres", `id="section-decisions" hx-swap-oob="true"`)
	wantIn(t, "too long", press("", url.Values{"text": {strings.Repeat("a", decisions.MaxText+1)}}), `role="alert"`, "at most 1000 characters")
	wantIn(t, "strike", press("/strike", url.Values{"id": {"1"}}), "marked as replaced", "replaced on ")
	settleBackground(t, app) // the page's own reads end before the server changes
	app.Launch.Store = &fakeLaunchers{}
	wantIn(t, "no database", press("", url.Values{"text": {"x"}}), "DATABASE_URL")
}

// pickSite is Knowledge of acme/app whose files are paths, not read yet.
func pickSite(t *testing.T, paths ...string) (*panelSite, *pickerFake) {
	t.Helper()
	p := newPanelSite(t)
	fake := &pickerFake{head: "h1", paths: paths}
	p.app.pickerHost = fake
	return p, fake
}

func (p *panelSite) files(q url.Values) string {
	p.t.Helper()
	code, _, body := p.hx(http.MethodGet, "/r/acme/app/knowledge/files?"+q.Encode(), nil)
	if code != http.StatusOK || !strings.Contains(body, `id="docpick-list"`) {
		p.t.Fatalf("files %v: %d\n%s", q, code, body)
	}
	return body
}

// Documents and skills are picked from the repository's files: the panel never
// waits for the code host, a search keeps what is ticked, and several are
// added in one save with one Undo.
func TestPickDocuments(t *testing.T) {
	t.Parallel()
	p, fake := pickSite(t, "README.md", "docs/a.md", "docs/b.md", "docs/c.md", "docs/d.md", "docs/e.md", "docs/f.md", "docs/g.md", "docs/h.md", "skills/release/SKILL.md", "main.go")
	body := p.open("docs2")
	wantIn(t, "not read yet", body, "Reading the files of acme/app.", `hx-trigger="load"`, "Paste an address")
	if _, _, trees, _ := fake.counts(); trees != 0 {
		t.Fatalf("the panel read the code host %d times", trees)
	}
	list := p.files(url.Values{"in": {"acme/app"}, "read": {"1"}})
	wantIn(t, "list", list, "Showing 8 of 11. Search to find the others.", `value="folder acme/app:docs"`, `value="document acme/app:docs/a.md"`)
	wantNotIn(t, "list", list, "hx-get", "main.go", "SKILL.md")
	body = p.open("docs2")
	wantIn(t, "kept", body, `value="document acme/app:docs/a.md"`)
	wantNotIn(t, "kept", body, "Reading the files")
	if _, _, trees, _ := fake.counts(); trees != 1 {
		t.Fatalf("read %d times, want once", trees)
	}
	list = p.files(url.Values{"in": {"acme/app"}, "find": {"release"}, "pick": {"document acme/app:docs/a.md"}})
	wantIn(t, "search", list, "1 found.", `value="document acme/app:docs/a.md" checked`, `value="skill acme/app:skills/release"`, `name="when.acme/app:skills/release"`)

	form := url.Values{"action": {"add_docs"}, "v": {agentRulesVersion(agentSaved(t, p.app))}, "pick": {"document acme/app:docs/a.md", "skill acme/app:skills/release"}}
	refused := p.press("/rules/agent-rules", form)
	wantIn(t, "a skill with no when", refused, "Say when agents use release.", `data-panel="docs2"`, `value="document acme/app:docs/a.md" checked`)
	form.Set("when.acme/app:skills/release", "Before a release")
	saved := p.press("/rules/agent-rules", form)
	wantIn(t, "added", saved, "Saved: 2 documents → added", ">Undo</button>", "8 more fit.", "Added")
	st := agentSaved(t, p.app)
	if len(st.AgentReferences) != 2 || !st.AgentReferences[1].IsSkill() || st.AgentReferences[1].When != "Before a release" || st.AgentReferences[0].AddedBy == "" {
		t.Fatalf("saved %+v", st.AgentReferences)
	}
	path, undo := panelButton(t, saved, "Undo")
	p.press(path, undo)
	if st = agentSaved(t, p.app); len(st.AgentReferences) != 0 {
		t.Fatalf("Undo left %+v", st.AgentReferences)
	}
	form = url.Values{"action": {"add_docs"}, "v": {"an older one"}, "pick": {"document acme/app:docs/b.md"}}
	wantIn(t, "somebody saved first", p.press("/rules/agent-rules", form), panelStale, `value="document acme/app:docs/b.md" checked`)
	form.Del("pick")
	wantIn(t, "nothing ticked", p.press("/rules/agent-rules", form), "Tick a document first.")
}

// Another repository's files are offered to who can read it; one they can't
// answers as one that isn't there.
func TestPickFromAnotherRepository(t *testing.T) {
	t.Parallel()
	p, fake := pickSite(t, "docs/a.md")
	var said []string
	for _, repo := range []string{"acme/secret", "acme/none", "other/app", "not a repository"} {
		list := p.files(url.Values{"in": {repo}, "read": {"1"}})
		wantIn(t, repo, list, "There's no repository "+repo+" that you can read.")
		said = append(said, strings.ReplaceAll(list, repo, "X"))
	}
	if said[0] != said[1] {
		t.Errorf("one they can't read answers\n%s\none that isn't there\n%s", said[0], said[1])
	}
	if _, _, trees, _ := fake.counts(); trees != 0 {
		t.Errorf("read %d file lists", trees)
	}
}

// A list cut short says so, and one that can't be read leaves the address.
func TestPickWithoutTheWholeList(t *testing.T) {
	t.Parallel()
	p, fake := pickSite(t, "docs/a.md")
	fake.truncated = true
	wantIn(t, "cut", p.files(url.Values{"read": {"1"}}), "Not every file is listed. Paste its address.", "2 found.")
	p, fake = pickSite(t)
	fake.fail = true
	list := p.files(url.Values{"read": {"1"}})
	wantIn(t, "down", list, "Mergepace can't read the files of acme/app just now. Paste an address instead.")
	wantNotIn(t, "down", list, "hx-get")
}

// One box adds everything: a link and a file go on to their address, a
// sentence is asked about once, and then goes on as a rule or a decision with
// what was typed.
func TestKnowledgeBox(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	p.app.Launch.Store = &decisionsFake{}
	page := knowledgeOf(t, p.c, p.srv.URL)
	wantIn(t, "page", page, "What should agents know?", "Browse files and pages")
	if n := strings.Count(page[strings.Index(page, `id="knowledge"`):], `class="primary"`); n != 1 {
		t.Errorf("%d filled buttons, want 1", n)
	}
	add := func(text, as string) string {
		_, _, body := p.hx(http.MethodGet, "/r/acme/app/knowledge/add?"+url.Values{"text": {text}, "as": {as}}.Encode(), nil)
		return body
	}
	wantIn(t, "page", add("docs.example.com/x", ""), `data-panel="z_address"`, `value="https://docs.example.com/x"`, `value="any" checked`)
	wantIn(t, "file", add("docs/a.md", ""), `data-panel="z_address"`, `value="acme/app:docs/a.md"`, `value="any" checked`)
	said := "See https://x.y before a release"
	wantIn(t, "sentence", add(said, ""), `data-panel="addrule"`, said+"</textarea>", "A rule for every change", "A decision we made")
	wantIn(t, "decision", add(said, "decision"), `data-panel="dec"`, said+"</textarea>", "Record it")
	wantIn(t, "recorded", p.press("/decisions", url.Values{"text": {said}, "issue": {"0"}}), `data-panel="dec"`, said)
	rule := p.raw(http.MethodGet, "/knowledge/add?as=rule&text="+url.QueryEscape("Never put a password in the code."), nil)
	wantIn(t, "rule", rule, `data-panel="addrule"`, "Mergepace can check this by itself", "When the check fails")

	// Somebody else saves first: it is asked again, with nothing typed lost.
	form := rawForm(panelForm(rule))
	form.Set("when_fails", "send_back")
	p.rules(reviewerPrinciple("p1", "Clean code", agentrules.Warn))
	body := p.raw(http.MethodPost, "/rules/principles", form)
	wantIn(t, "stale", html.UnescapeString(body), panelStale, "Never put a password in the code.", `value="send_back" checked`)
	p.press("/rules/principles", rawForm(panelForm(body)))
	if st := agentSaved(t, p.app); len(st.AgentRules) != 2 || st.AgentRules[1].Fails() != agentrules.SendBack {
		t.Fatalf("saved %+v", st.AgentRules)
	}
	// Without script the same address leads to the page with the panel open.
	resp, err := p.c.Get(p.srv.URL + "/r/acme/app/knowledge/add?text=" + url.QueryEscape("https://docs.example.com/h"))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	code, page := get(t, p.c, p.srv.URL+resp.Header.Get("Location"))
	if code != http.StatusOK {
		t.Fatalf("without script: %d", code)
	}
	wantIn(t, "without script", html.UnescapeString(page), "<h1>Knowledge</h1>", `data-panel="z_address"`, `value="https://docs.example.com/h"`)
}

// What the repository has already is offered from the kept file list, to who
// may add, until enough is listed or someone says Not now.
func TestKnowledgeFound(t *testing.T) {
	t.Parallel()
	p, fake := pickSite(t, "ARCHITECTURE.md", "SECURITY.md", "skills/release/SKILL.md", "README.md")
	const head = "Already in acme/app"
	wantNotIn(t, "not read yet", knowledgeOf(t, p.c, p.srv.URL), head)
	if _, _, trees, _ := fake.counts(); trees != 0 {
		t.Fatalf("the page read the code host %d times", trees)
	}
	p.files(url.Values{"read": {"1"}})
	page := knowledgeOf(t, p.c, p.srv.URL)
	wantIn(t, "found", page, head, `value="document acme/app:ARCHITECTURE.md" checked`, `value="document acme/app:SECURITY.md" checked`, `value="skill acme/app:skills/release">`)
	if st := agentSaved(t, p.app); len(st.AgentReferences) != 0 {
		t.Fatalf("added by itself: %+v", st.AgentReferences)
	}
	body := p.press("/rules/agent-rules", url.Values{"action": {"add_docs"}, "v": {agentRulesVersion(agentSaved(t, p.app))}, "pick": {"document acme/app:ARCHITECTURE.md"}})
	wantIn(t, "added", body, "→ added", `id="knowledge-found" hx-swap-oob="true"`, "Already in acme/app")
	page = knowledgeOf(t, p.c, p.srv.URL)
	wantIn(t, "the rest", page, head, "SECURITY.md")
	wantNotIn(t, "the rest", page, "document acme/app:ARCHITECTURE.md")

	p.setPerm("write")
	wantNotIn(t, "a member", knowledgeOf(t, p.c, p.srv.URL), head, "What should agents know?")
	if code, _, _ := p.hx(http.MethodPost, "/r/acme/app/knowledge/not-now", nil); code != http.StatusForbidden {
		t.Fatalf("a member hid it: %d", code)
	}
	p.setPerm("admin")
	if code, _, body := p.hx(http.MethodPost, "/r/acme/app/knowledge/not-now", nil); code != http.StatusOK || strings.Contains(body, head) || !strings.Contains(body, `id="knowledge-found"`) {
		t.Fatalf("Not now: %d %s", code, body)
	}
	wantNotIn(t, "after Not now", knowledgeOf(t, p.c, p.srv.URL), head)
	if _, _, trees, _ := fake.counts(); trees != 1 {
		t.Fatalf("read the code host %d times", trees)
	}
}

// A rule that is only told keeps no files: the panel opened from repeated
// review findings carries "Only for these files" beside the choice, and
// app.js hides it while "No, only tell them" is picked (#1702).
func TestAddFromReviewsHidesFilesWhenTold(t *testing.T) {
	t.Parallel()
	p := newPanelSite(t)
	q := knowledge.ReviewsQuery(knowledge.FromReviews{Files: "internal/web/*.go", Pulls: []int{12, 9}})
	code, _, body := p.hx(http.MethodGet, "/r/acme/app/panel/addrule?"+q.Encode(), nil)
	if code != http.StatusOK {
		t.Fatalf("panel: %d\n%s", code, body)
	}
	wantIn(t, "panel", body, `name="check" value="yes" checked`, `name="check" value="no"`, `name="applies_to" value="internal/web/*.go"`, "Only for these files")
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`input[type=radio][name=check]`, `input[name=applies_to]`, `field.hidden = told`, `box.disabled = told`} {
		if !strings.Contains(string(js), want) {
			t.Errorf("app.js lacks %q: the field would stay on a told rule", want)
		}
	}
}

// slugLevels are acme's levels, in the workspace at /w/acme.
type slugLevels struct{ *histLevels }

func (l slugLevels) ReadChain(ctx context.Context, r store.Repository) (store.StoredChain, error) {
	c, err := l.histLevels.ReadChain(ctx, r)
	c.Slug = "acme"
	return c, err
}

// pagesSite is pickSite with acme's Confluence connected, serving acme/app,
// on a fake that answers a search of ENG with the page "Runbook" (and one
// the answer says is in HR, which is never shown).
func pagesSite(t *testing.T) (*panelSite, *integrationtest.Fake, *fakeConnections, func() int) {
	t.Helper()
	p, _ := pickSite(t, "docs/a.md")
	var mu sync.Mutex
	calls := 0
	fake := integrationtest.Start(t, (&sources.Confluence{}).Spec())
	fake.Serve(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"results": []any{
			map[string]any{"id": "7", "title": "Runbook", "space": map[string]any{"key": "ENG"}},
			map[string]any{"id": "9", "title": "Salaries", "space": map[string]any{"key": "HR"}}}})
	})
	sealer, err := secret.NewSealer(testKey)
	if err != nil {
		t.Fatal(err)
	}
	opened, _ := json.Marshal(map[string]string{"token": fake.Secret})
	conns := &fakeConnections{rows: map[string]store.Connection{"c-1": {ID: "c-1", Level: "org", LevelID: "github.com:5", Integration: "confluence",
		Options: map[string]string{"url": fake.URL + "/wiki"}, Scope: map[string]string{"spaces": "ENG"}, Audience: store.ConnectionAudienceAdmins,
		MayServe: []string{"acme/app"}, SealedSecret: sealer.Seal("c-1", string(opened))}}}
	settleBackground(t, p.app)
	p.app.Connections, p.app.Launch.Sealer, p.app.pageClient = conns, sealer, fake.Client
	p.app.Launch.Store = &fakeRefs{}
	p.app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return slugLevels{p.hl} })
	p.app.LevelsChanged()
	p.app.keepRepoFacts("acme/app", true, 5)
	return p, fake, conns, func() int { mu.Lock(); defer mu.Unlock(); return calls }
}

// Pages are picked from a connected app: the panel offers it without asking
// it anything, a search asks once and shows only what the connection may
// read, and a ticked page is saved by its address, never its title.
func TestPickPages(t *testing.T) {
	t.Parallel()
	p, _, _, calls := pagesSite(t)
	body := p.open("docs2")
	wantIn(t, "panel", body, "Where is it?", `value="app:confluence"`, `value="app:notion"`)
	open := p.files(url.Values{"in": {"app:confluence"}})
	wantIn(t, "list", open, "Runbook", `value="page confluence ENG:7"`, "1 found.")
	wantNotIn(t, "list", open, "Salaries", "HR:9")
	if n := calls(); n != 1 {
		t.Fatalf("%d calls for one search, want 1", n)
	}
	form := url.Values{"action": {"add_docs"}, "v": {agentRulesVersion(agentSaved(t, p.app))}, "pick": {"page confluence ENG:7", "page confluence HR:9", "page web https://x.example/"}}
	wantIn(t, "added", p.press("/rules/agent-rules", form), "Saved:")
	refs := agentSaved(t, p.app).AgentReferences
	if len(refs) != 2 || refs[0].Source != "confluence" || refs[0].Address != "ENG:7" || strings.Contains(refs[0].Title, "Runbook") {
		t.Fatalf("saved %+v", refs)
	}
	// What agents get now says so, and a search keeps what is ticked.
	list := p.files(url.Values{"in": {"app:confluence"}, "pick": {"page confluence HR:9"}})
	wantIn(t, "again", list, "Added", `value="page confluence HR:9" checked`)
}

// An app with no connection here offers Connect in a new tab and reads
// again on coming back; a connection gone meanwhile keeps the ticks; Google
// opens its own chooser; a public repository lists nothing. None of them
// asks the app anything.
func TestPickPagesNotConnected(t *testing.T) {
	t.Parallel()
	p, _, conns, calls := pagesSite(t)
	list := p.files(url.Values{"in": {"app:notion"}})
	wantIn(t, "notion", list, "Notion isn't connected for acme/app.", `href="/w/acme/knowledge?open=d6&connect=notion" target="_blank"`, `hx-trigger="focus from:window"`)
	wantIn(t, "google", p.files(url.Values{"in": {"app:googledocs"}}), "own file chooser", "Choose documents in Google")
	conns.mu.Lock()
	conns.rows = nil
	conns.mu.Unlock()
	list = p.files(url.Values{"in": {"app:confluence"}, "pick": {"page confluence ENG:7"}})
	wantIn(t, "gone", list, "Confluence isn't connected for acme/app.", `value="page confluence ENG:7" checked`)
	if n := calls(); n != 0 {
		t.Errorf("%d calls to an app that may not be read", n)
	}
	p, _, _, calls = pagesSite(t)
	p.app.keepRepoFacts("acme/app", false, 5)
	wantIn(t, "public", p.files(url.Values{"in": {"app:confluence"}}), "acme/app is public")
	if n := calls(); n != 0 {
		t.Errorf("%d calls for a public repository", n)
	}
}

// Only someone who may add a document here can list pages.
func TestPickPagesOnlyForAdmins(t *testing.T) {
	t.Parallel()
	p, _, _, calls := pagesSite(t)
	p.setPerm("write")
	code, _, body := p.hx(http.MethodGet, "/r/acme/app/knowledge/files?in=app:confluence", nil)
	if code != http.StatusForbidden || strings.Contains(body, "Runbook") || calls() != 0 {
		t.Errorf("a member listed pages: %d %s (%d calls)", code, body, calls())
	}
}
