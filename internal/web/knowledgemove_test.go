package web

import (
	"context"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/web/knowledge"
)

// scopeSite is repeatedSite with acme/app's Knowledge page and the posts of
// its panels: acme/app has smallRule and styleRef of its own.
func scopeSite(t *testing.T) (*levelPageSite, *moveLevels) {
	t.Helper()
	o, ml := repeatedSite(t, map[string]func(*settings.Settings){
		"acme/app": func(st *settings.Settings) {
			st.AgentRules = []agentrules.Block{smallRule}
			st.AgentReferences = []agentrules.Reference{styleRef}
		},
	})
	o.app.Launch.Store = &refsDB{} // saved references, so a document can move
	mux := o.h.(*http.ServeMux)
	mux.Handle("GET /r/{owner}/{name}/knowledge", o.app.ui(leanPage(o.app, drawKnowledge)))
	mux.Handle("POST /r/{owner}/{name}/rules/agent-rules", o.app.settingsUI(o.app.saveAgentRules))
	mux.Handle("POST /r/{owner}/{name}/knowledge/move", o.app.settingsUI(knowledgeMove(o.app)))
	return o, ml
}

// workspaceRules is the workspace's own told rules, as saved.
func workspaceRules(t *testing.T, o *levelPageSite) []agentrules.Block {
	t.Helper()
	c, _, _ := o.app.readOrgCall(t.Context(), httptestSignedIn(o), "acme")
	if c == nil {
		t.Fatal("the workspace's level can't be read")
	}
	own, _ := c.own.Level.Settings[levels.AgentRules].Value.([]agentrules.Block)
	return own
}

// httptestSignedIn is a request of octo's, for reads the handlers make.
func httptestSignedIn(o *levelPageSite) *http.Request {
	r, _ := http.NewRequest(http.MethodGet, "http://localhost/", nil)
	return o.signedIn(r)
}

var knowledgeMoveForm = regexp.MustCompile(`(?s)<form[^>]*action="/r/acme/app/knowledge/move"[^>]*>(.*?)</form>`)

// knowledgeMoveFields is the fields of the first move (or Undo) form on page.
func knowledgeMoveFields(t *testing.T, page string) url.Values {
	t.Helper()
	m := knowledgeMoveForm.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no move on the page:\n%s", page)
	}
	form := url.Values{}
	for _, f := range regexp.MustCompile(`name="([a-z_.]+)" value="([^"]*)"`).FindAllStringSubmatch(m[1], -1) {
		form.Add(f[1], f[2])
	}
	return form
}

// "Who gets it?" in Add a house rule: this repository first, everyone in
// the workspace with how many repositories it reaches; saving for everyone
// adds it to the workspace's own and leaves the repository's as it was.
func TestAddForEveryone(t *testing.T) {
	t.Parallel()
	o, _ := scopeSite(t)
	o.app.keepVisibility("acme/app", true) // kept from a read or a webhook; the others aren't known, so count as public
	code, page := o.get("/r/acme/app/knowledge?open=addrule")
	if code != http.StatusOK {
		t.Fatalf("got %d\n%s", code, page)
	}
	wantIn(t, "add panel", page, "Who gets it?", `value="here" checked`, "Only acme/app", "Everyone in acme",
		"4 repositories. On the 3 public ones, only people and agents with write access get it.")
	before := settingsNow(t.Context(), o.app, "acme/app")
	code, page = o.post("/r/acme/app/rules/agent-rules", url.Values{"action": {agentRulesAdd}, "v": {agentRulesVersion(before)},
		knowledge.WordsField: {"Never log an email address."}, knowledge.CheckField: {"no"}, knowledge.ScopeField: {knowledge.ScopeAll}})
	if code != http.StatusOK || !strings.Contains(page, "Added for everyone in acme.") {
		t.Fatalf("got %d\n%s", code, page)
	}
	own := workspaceRules(t, o)
	if len(own) != 1 || own[0].Text != "Never log an email address." {
		t.Fatalf("the workspace has %+v", own)
	}
	if after := settingsNow(t.Context(), o.app, "acme/app"); len(after.AgentRules) != 1 {
		t.Fatalf("the repository's rules changed: %+v", after.AgentRules)
	}
}

// Someone who may not change what everyone gets isn't offered it: one line
// says who can, and a post for everyone anyway saves nothing anywhere.
func TestAddForEveryoneRefused(t *testing.T) {
	t.Parallel()
	o, _ := scopeSite(t)
	o.role(acmeMember, http.StatusOK)
	_, page := o.get("/r/acme/app/knowledge?open=addrule")
	if strings.Contains(page, "Everyone in acme") || !strings.Contains(page, "Only acme/app gets it. To give it to everyone in acme, ask an owner of acme on GitHub.") {
		t.Fatalf("a member was offered everyone:\n%s", page)
	}
	before := settingsNow(t.Context(), o.app, "acme/app")
	for _, who := range []string{knowledge.ScopeAll, "acme"} {
		code, page := o.post("/r/acme/app/rules/agent-rules", url.Values{"action": {agentRulesAdd}, "v": {agentRulesVersion(before)},
			knowledge.WordsField: {"Never log an email address."}, knowledge.CheckField: {"no"}, knowledge.ScopeField: {who}})
		if code == http.StatusOK || !strings.Contains(page, "Nothing was saved") {
			t.Fatalf("%s: got %d\n%s", who, code, page)
		}
	}
	if len(workspaceRules(t, o)) != 0 || len(settingsNow(t.Context(), o.app, "acme/app").AgentRules) != 1 {
		t.Fatal("a refused post saved something")
	}
}

// Give it to everyone moves one of the repository's own rules in one save:
// added to the workspace's, removed here. Its Undo moves it back.
func TestMoveToEveryoneAndUndo(t *testing.T) {
	t.Parallel()
	o, ml := scopeSite(t)
	id := knowledge.Of(knowledge.ToldID, knowledge.Print(smallRule))
	_, page := o.get("/r/acme/app/knowledge?open=" + id)
	wantIn(t, "rule panel", page, "Give it to everyone in acme")
	code, page := o.post("/r/acme/app/knowledge/move", knowledgeMoveFields(t, page))
	if code != http.StatusOK || !strings.Contains(page, "Moved the rule “Small PRs” to everyone in acme.") {
		t.Fatalf("got %d\n%s", code, page)
	}
	if n := len(ml.moved()); n != 1 {
		t.Fatalf("%d saves, want one", n)
	}
	if own := workspaceRules(t, o); len(own) != 1 || own[0].Title != smallRule.Title {
		t.Fatalf("the workspace has %+v", own)
	}
	if st := settingsNow(t.Context(), o.app, "acme/app"); len(st.AgentRules) != 0 || len(st.AgentReferences) != 1 {
		t.Fatalf("the repository still has %+v", st.AgentRules)
	}
	undo := knowledgeMoveFields(t, page)
	if undo.Get(knowledge.MoveBack) == "" {
		t.Fatalf("no Undo:\n%s", page)
	}
	code, page = o.post("/r/acme/app/knowledge/move", undo)
	if code == http.StatusOK && strings.Contains(page, `name="confirm"`) { // taking it from everyone asks first
		_, after, _ := strings.Cut(page, `name="confirm" value="`)
		key, _, _ := strings.Cut(after, `">`) // the lines quote the rule's title
		undo.Set("confirm", key)
		code, page = o.post("/r/acme/app/knowledge/move", undo)
	}
	if code != http.StatusOK || !strings.Contains(page, "back here from everyone in acme.") {
		t.Fatalf("undo: got %d\n%s", code, page)
	}
	if len(workspaceRules(t, o)) != 0 || len(settingsNow(t.Context(), o.app, "acme/app").AgentRules) != 1 || len(ml.moved()) != 2 {
		t.Fatal("the Undo didn't put it back in one save")
	}
}

// A move of something that changed since it was read, or by someone who
// may not change what everyone gets, moves nothing.
func TestMoveRefused(t *testing.T) {
	t.Parallel()
	o, ml := scopeSite(t)
	_, page := o.get("/r/acme/app/knowledge?open=" + knowledge.Of(knowledge.ToldID, knowledge.Print(smallRule)))
	form := knowledgeMoveFields(t, page)
	stale := url.Values{}
	for k, v := range form {
		stale[k] = v
	}
	stale.Set(knowledge.MovePrint, "other")
	if code, page := o.post("/r/acme/app/knowledge/move", stale); code != http.StatusConflict || !strings.Contains(page, "Nothing was moved") {
		t.Fatalf("stale: got %d\n%s", code, page)
	}
	o.role(acmeMember, http.StatusOK)
	if code, page := o.post("/r/acme/app/knowledge/move", form); code != http.StatusForbidden || !strings.Contains(page, "Nothing was moved") {
		t.Fatalf("member: got %d\n%s", code, page)
	}
	if len(ml.moved()) != 0 || len(workspaceRules(t, o)) != 0 {
		t.Fatal("a refused move moved")
	}
}

// A document moves the same way, in one save.
func TestMoveDocumentToEveryone(t *testing.T) {
	t.Parallel()
	o, ml := scopeSite(t)
	_, page := o.get("/r/acme/app/knowledge?open=" + knowledge.DocKey(styleRef))
	code, page := o.post("/r/acme/app/knowledge/move", knowledgeMoveFields(t, page))
	if code != http.StatusOK || !strings.Contains(page, "Moved the document “Style guide” to everyone in acme.") {
		t.Fatalf("got %d\n%s", code, page)
	}
	if st := settingsNow(t.Context(), o.app, "acme/app"); len(st.AgentReferences) != 0 || len(ml.moved()) != 1 {
		t.Fatalf("the repository still has %+v", st.AgentReferences)
	}
}

// decisionScopeSite is wsDecisionSite with acme/app's Knowledge page, in
// workspace FABRIKAM with acme/b, and the posts of its Decisions panel.
func decisionScopeSite(t *testing.T) (*levelPageSite, *wsDecisionsFake) {
	t.Helper()
	o, f := wsDecisionSite(t)
	o.app.Settings = &settings.Store{Base: config.Default()}
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app", "acme/b"}, nil }
	mux := o.h.(*http.ServeMux)
	mux.Handle("GET /r/{owner}/{name}/knowledge", o.app.ui(leanPage(o.app, drawKnowledge)))
	mux.Handle("POST /r/{owner}/{name}/decisions", o.app.settingsUI(o.app.recordDecisionPage))
	mux.Handle("POST /r/{owner}/{name}/decisions/move", o.app.settingsUI(o.app.moveDecisionPage))
	o.app.Events = &events.Log{} // before the first request
	return o, f
}

// A decision recorded on a repository's page for everyone is the
// workspace's own; one that answers this repository's question stays here.
func TestDecisionForEveryone(t *testing.T) {
	t.Parallel()
	o, f := decisionScopeSite(t)
	_, page := o.get("/r/acme/app/knowledge?open=dec")
	wantIn(t, "decisions panel", page, "Who gets it?", "Only acme/app", "Everyone in FABRIKAM", "2 repositories.")

	code, page := o.post("/r/acme/app/decisions", form("text", "Use Postgres, not MySQL", "issue", "4", knowledge.ScopeField, knowledge.ScopeAll))
	if code != http.StatusUnprocessableEntity || !strings.Contains(page, "is for acme/app only") {
		t.Fatalf("with a question: %d\n%s", code, page)
	}
	code, page = o.post("/r/acme/app/decisions", form("text", "Use Postgres, not MySQL", knowledge.ScopeField, knowledge.ScopeAll))
	if code != http.StatusOK && code != http.StatusSeeOther {
		t.Fatalf("record: %d\n%s", code, page)
	}
	list, _ := f.WorkspaceDecisions(context.Background(), fabrikamID, 10)
	if len(list) != 1 || list[0].Text != "Use Postgres, not MySQL" || list[0].Repo != "" {
		t.Fatalf("the workspace has %+v", list)
	}
}

// Add a document asks who gets it too; for everyone it is the workspace's.
func TestAddDocumentForEveryone(t *testing.T) {
	t.Parallel()
	o, _ := scopeSite(t)
	_, page := o.get("/r/acme/app/knowledge?open=docs2")
	wantIn(t, "documents panel", page, "Who gets it?", "Everyone in acme", "4 repositories.")
	before := settingsNow(t.Context(), o.app, "acme/app")
	code, page := o.post("/r/acme/app/rules/agent-rules", url.Values{"action": {agentRulesAddDoc}, "v": {agentRulesVersion(before)},
		knowledge.WhereField: {knowledge.WhereAny}, knowledge.AddressField: {"https://docs.example.com/handbook"}, knowledge.ScopeField: {knowledge.ScopeAll}})
	if code != http.StatusOK || !strings.Contains(page, "Added for everyone in acme.") {
		t.Fatalf("got %d\n%s", code, page)
	}
	c, _, _ := o.app.readOrgCall(t.Context(), httptestSignedIn(o), "acme")
	refs, _ := c.own.Level.Settings[levels.References].Value.([]agentrules.Reference)
	if len(refs) != 1 || refs[0].Address != "https://docs.example.com/handbook" || refs[0].AddedBy == "" {
		t.Fatalf("the workspace has %+v", refs)
	}
	if after := settingsNow(t.Context(), o.app, "acme/app"); len(after.AgentReferences) != 1 {
		t.Fatalf("the repository's documents changed: %+v", after.AgentReferences)
	}
}

var decisionMoveForm = regexp.MustCompile(`(?s)<form[^>]*action="/r/acme/app/decisions/move"[^>]*>(.*?)</form>`)

// decisionMoveFields is the fields of the first decision move (or its
// Undo) on page.
func decisionMoveFields(t *testing.T, page string) url.Values {
	t.Helper()
	m := decisionMoveForm.FindStringSubmatch(page)
	if m == nil {
		t.Fatalf("no move of a decision on the page:\n%s", page)
	}
	form := url.Values{}
	for _, f := range regexp.MustCompile(`name="([a-z_.]+)" value="([^"]*)"`).FindAllStringSubmatch(m[1], -1) {
		form.Add(f[1], f[2])
	}
	return form
}

// saveRepoDecision records one of acme/app's decisions in f, answering
// issue.
func saveRepoDecision(t *testing.T, f *wsDecisionsFake, text string, issue int) decisions.Decision {
	t.Helper()
	d, err := f.SaveDecision(context.Background(), decisions.Decision{Repo: "acme/app", Issue: issue, Text: text, Who: "alex",
		When: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// #1752: Give it to everyone on one of the repository's decisions moves it
// to the workspace in one save, keeping its words, issue, who and when;
// who moved it is in the history. Its Undo moves it back in one save too,
// and a second press of the same Undo moves nothing.
func TestDecisionMoveToEveryoneAndUndo(t *testing.T) {
	t.Parallel()
	o, f := decisionScopeSite(t)
	d := saveRepoDecision(t, f, "Use Postgres, not MySQL", 4)
	_, page := o.get("/r/acme/app/knowledge?open=dec")
	wantIn(t, "decisions panel", page, "Give it to everyone in FABRIKAM")
	code, page := o.postHX("/r/acme/app/decisions/move", decisionMoveFields(t, page))
	if code != http.StatusOK || !strings.Contains(page, "Moved the decision to everyone in FABRIKAM.") {
		t.Fatalf("move: %d\n%s", code, page)
	}
	f.mu.Lock()
	got, moves := f.rows[0], f.moves
	f.mu.Unlock()
	if moves != 1 || got.ID != d.ID || got.Workspace != fabrikamID || got.Repo != "" || got.Issue != 4 || got.Text != d.Text || got.Who != "alex" || !got.When.Equal(d.When) {
		t.Fatalf("after %d moves: %+v", moves, got)
	}
	if ev := o.app.Events.Recent("acme/app", 10); len(ev) != 1 || ev[0].Agent != "octo" || !strings.Contains(ev[0].Detail, "Decision moved: Use Postgres, not MySQL (answers #4) (to everyone in FABRIKAM)") {
		t.Fatalf("history: %+v", ev)
	}

	undo := decisionMoveFields(t, page)
	if undo.Get(knowledge.MoveBack) == "" {
		t.Fatalf("no Undo:\n%s", page)
	}
	code, page = o.postHX("/r/acme/app/decisions/move", undo)
	if code != http.StatusOK || !strings.Contains(page, "Moved the decision back here from everyone in FABRIKAM.") {
		t.Fatalf("undo: %d\n%s", code, page)
	}
	f.mu.Lock()
	got, moves = f.rows[0], f.moves
	f.mu.Unlock()
	if moves != 2 || got.Workspace != "" || got.Repo != "acme/app" || got.Issue != 4 {
		t.Fatalf("after the Undo: %+v", got)
	}
	code, page = o.post("/r/acme/app/decisions/move", undo) // without script, the page with the panel open
	if code != http.StatusConflict || !strings.Contains(page, "struck or moved since you opened this") {
		t.Fatalf("the same Undo again: %d\n%s", code, page)
	}
	if ev := o.app.Events.Recent("acme/app", 10); len(ev) != 2 {
		t.Fatalf("history after the Undo: %+v", ev)
	}
}

// #1752: a decision struck since the panel opened, or one over the limit
// of the place it goes to, moves nothing, each saying what to do next.
func TestDecisionMoveRefused(t *testing.T) {
	t.Parallel()
	o, f := decisionScopeSite(t)
	saveRepoDecision(t, f, "Use Postgres", 0)
	_, page := o.get("/r/acme/app/knowledge?open=dec")
	form := decisionMoveFields(t, page)

	f.mu.Lock()
	f.full = true
	f.mu.Unlock()
	if code, page := o.post("/r/acme/app/decisions/move", form); code != http.StatusConflict ||
		!strings.Contains(page, "Everyone in FABRIKAM already has 5,000 decisions, the most that is kept. Strike one there that no longer holds") {
		t.Fatalf("full: %d\n%s", code, page)
	}
	f.mu.Lock()
	f.full = false
	f.rows[0] = f.rows[0].Strike("octo", f.rows[0].When)
	f.mu.Unlock()
	if code, page := o.post("/r/acme/app/decisions/move", form); code != http.StatusConflict || !strings.Contains(page, "struck or moved since you opened this. Close this") {
		t.Fatalf("struck: %d\n%s", code, page)
	}
	if code, _ := o.post("/r/acme/app/decisions/move", url.Values{"id": {"x"}}); code != http.StatusBadRequest {
		t.Fatalf("no id: %d", code)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moves != 0 || f.rows[0].Workspace != "" {
		t.Fatalf("a refused move moved: %+v", f.rows)
	}
}

// #1752: someone with write access who may not change the workspace's
// rules isn't offered the move, sees who to ask, and a post anyway moves
// nothing. When whether they may can't be read at the save, nothing moves
// either: the check is asked again, fresh, and in doubt it fails.
func TestDecisionMoveNeedsTheWorkspacesAdmins(t *testing.T) {
	t.Parallel()
	o, f := decisionScopeSite(t)
	d := saveRepoDecision(t, f, "Use Postgres", 0)
	form := url.Values{"id": {itoa64(d.ID)}}

	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	_, page := o.get("/r/acme/app/knowledge?open=dec")
	if strings.Contains(page, "Give it to everyone") || !strings.Contains(page, "Only acme/app gets it. To give it to everyone in FABRIKAM, ask") {
		t.Fatalf("a member with write access:\n%s", page)
	}
	if code, page := o.post("/r/acme/app/decisions/move", form); code != http.StatusForbidden || !strings.Contains(page, "Nothing was moved") {
		t.Fatalf("member: %d\n%s", code, page)
	}
	o.perm("admin")
	o.role(acmeAdmin, http.StatusBadGateway) // the code host doesn't answer who may
	if code, page := o.post("/r/acme/app/decisions/move", form); code != http.StatusServiceUnavailable || !strings.Contains(page, "Nothing was moved") {
		t.Fatalf("not known: %d\n%s", code, page)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.moves != 0 {
		t.Fatalf("a refused move moved: %+v", f.rows)
	}
}
