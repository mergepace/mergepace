package web

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// widenSite is workspaceDocsSite with Confluence connected for FABRIKAM:
// it may read the space OPS and serves acme/app.
func widenSite(t *testing.T) (*levelPageSite, *fakeConnections, *refsDB) {
	t.Helper()
	o, db, refs := workspaceDocsSite(t)
	add := map[string][]string{"act": {"docs-save"}, "integration": {"confluence"}, "option:url": {"https://acme.atlassian.net/wiki"},
		"option:email": {"bot@example.com"}, "scope:spaces": {"OPS"}, "repo": {"acme/app"}, "secret:token": {"confluence-fake-value-5678"}}
	if code, page := o.post("/w/fabrikam/settings", add); code != http.StatusOK {
		t.Fatalf("connect: %d %s", code, page)
	}
	return o, db, refs
}

const engPage = "https://acme.atlassian.net/wiki/spaces/ENG/pages/12345/Handbook"

func spacesOf(t *testing.T, db *fakeConnections) string {
	t.Helper()
	db.mu.Lock()
	defer db.mu.Unlock()
	c, ok := db.find("org", "github.com:50", "confluence")
	if !ok {
		t.Fatal("the connection is gone")
	}
	return c.Scope["spaces"]
}

// A document the workspace's connection can't read yet, added on the
// workspace's Rules, is asked about in the same step: "Let it read this
// document" lists what gets looser, and one press saves both the document
// and the one entry the source reads from its address. Nothing is saved
// before that press.
func TestLetItReadThisDocumentOnWorkspaceRules(t *testing.T) {
	t.Parallel()
	o, db, _ := widenSite(t)
	add := levelRulesForm("0", "rv", "0", "new_ref_source", "confluence", "new_ref_address", engPage, "new_ref_title", "Handbook")
	code, page := o.post("/w/fabrikam/rules", add)
	if code != http.StatusOK || len(o.fl.savesMade()) != 0 || spacesOf(t, db) != "OPS" {
		t.Fatalf("asked: %d, %d saves, spaces %q\n%s", code, len(o.fl.savesMade()), spacesOf(t, db), page)
	}
	wantIn(t, "asked", page, "Confluence can't read this document yet.", "Confluence for this workspace may also read spaces: ENG.", "Let Mergepace read the space ENG")
	add.Set("confirm", rulesConfirm(t, page))
	code, page = o.post("/w/fabrikam/rules", add)
	if code != http.StatusOK || spacesOf(t, db) != "OPS\nENG" {
		t.Fatalf("let it read: %d, spaces %q\n%s", code, spacesOf(t, db), page)
	}
	saves := o.fl.savesMade()
	if len(saves) != 1 {
		t.Fatalf("%d saves, want the document saved once", len(saves))
	}
	refs, _ := saves[0].changes[0].Value.([]agentrules.Reference)
	if len(refs) != 1 || refs[0].Address != engPage {
		t.Errorf("saved %+v, want the page", refs)
	}
	// A document it reads now is added with no question.
	other := levelRulesForm("0", "rv", "1", "new_ref_source", "confluence", "new_ref_address", "ENG:777", "new_ref_title", "Runbook")
	if code, page := o.post("/w/fabrikam/rules", other); code != http.StatusOK || strings.Contains(page, "Let Mergepace read") || len(o.fl.savesMade()) != 2 {
		t.Errorf("inside the connection: %d, %d saves", code, len(o.fl.savesMade()))
	}
}

// A repository's admin who may not widen the workspace's connection (here:
// the workspace can't be told) reads "Ask an admin of the workspace.", and
// a post from them, with a key or without, saves nothing and widens
// nothing.
func TestLetItReadThisDocumentRefusedToOthers(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	conns := &fakeConnections{rows: map[string]store.Connection{"c-1": {ID: "c-1", Level: "org", LevelID: "github.com:5", Integration: "confluence",
		Options: map[string]string{"url": "https://acme.atlassian.net/wiki"}, Scope: map[string]string{"spaces": "OPS"},
		MayServe: []string{"acme/app"}, SealedSecret: []byte("sealed")}}}
	app.Connections = conns
	app.Launch.Store = &fakeRefs{}
	before := settingsNow(context.Background(), app, "acme/app")
	for _, confirm := range []string{"", "anything"} {
		form := url.Values{"action": {agentRulesAddDoc}, "v": {agentRulesVersion(before)}, knowledge.WhereField: {"confluence"}, knowledge.AddressField: {engPage}, "confirm": {confirm}}
		code, page := postPage(t, c, srv.URL, "/r/acme/app/rules/agent-rules", form)
		if code != http.StatusForbidden || !strings.Contains(page, "Confluence can&#39;t read this document yet. Ask an admin of the workspace.") || strings.Contains(page, "Let Mergepace read") {
			t.Errorf("confirm %q: %d\n%s", confirm, code, page)
		}
	}
	after := settingsNow(context.Background(), app, "acme/app")
	if len(after.AgentReferences) != 0 || conns.rows["c-1"].Scope["spaces"] != "OPS" {
		t.Errorf("saved %+v, spaces %q", after.AgentReferences, conns.rows["c-1"].Scope["spaces"])
	}
}

// When the connection can't be widened after all, the document is taken
// off again: both or neither.
func TestLetItReadThisDocumentBothOrNeither(t *testing.T) {
	t.Parallel()
	o, db, _ := widenSite(t)
	add := levelRulesForm("0", "rv", "0", "new_ref_source", "confluence", "new_ref_address", engPage, "new_ref_title", "Handbook")
	_, page := o.post("/w/fabrikam/rules", add)
	add.Set("confirm", rulesConfirm(t, page))
	o.app.Connections = failingUpdate{db} // the widening's save fails
	code, page := o.post("/w/fabrikam/rules", add)
	saves := o.fl.savesMade()
	if code < 400 || !strings.Contains(page, "Nothing was saved.") || len(saves) != 2 {
		t.Fatalf("refused: %d, %d saves\n%s", code, len(saves), page)
	}
	// The put-back saves the references as they were before: none set at
	// the workspace, so the level above's again, with no document.
	if c := saves[1].changes[0]; c.Setting != levels.References || c.Op != store.UseParent || c.Value != nil {
		t.Errorf("the put-back saved %+v, want the references as before (none set here)", c)
	}
}

// failingUpdate is a connection store whose updates fail.
type failingUpdate struct{ *fakeConnections }

func (failingUpdate) UpdateConnection(context.Context, store.Connection) (bool, error) {
	return false, errors.New("the database is down")
}

// Never from an agent or the API: the workspace's integrations API refuses
// a call with an access key, so a widening can't be sent without the step.
func TestLetItReadThisDocumentNeverByKey(t *testing.T) {
	t.Parallel()
	o, db, _ := widenSite(t)
	req, _ := http.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer mpk_agent")
	ans := callWorkspaceIntegration(o.app, req, "fabrikam", "confluence", http.MethodPut, map[string]any{"scope": map[string]string{"spaces": "OPS\nENG"}}, 0, o.app.putIntegration)
	if ans.Code != http.StatusForbidden || spacesOf(t, db) != "OPS" {
		t.Errorf("with a key: %d, spaces %q", ans.Code, spacesOf(t, db))
	}
}

// The connection's form lists what it may read, by the title of a document
// on Rules where one is known, each with Remove; Remove saves it without
// that entry, and one that lists nothing says it reads nothing.
func TestConnectionListsWhatItReads(t *testing.T) {
	t.Parallel()
	o, db, refs := widenSite(t)
	refs.repo = []store.StoredReference{{Reference: agentrules.Reference{Source: "confluence", Address: "OPS:12", Title: "Ops runbook"}}}
	_, page := o.get("/w/fabrikam/knowledge?open=d6&connect=confluence")
	wantIn(t, "listed", page, "What Confluence may read", "Ops runbook", "Spaces: OPS", `aria-label="Remove OPS"`, `name="act" value="docs-unread"`)
	code, page := o.post("/w/fabrikam/settings", map[string][]string{"act": {"docs-unread"}, "integration": {"confluence"}, "key": {"spaces"}, "entry": {"OPS"}})
	if code != http.StatusOK || spacesOf(t, db) != "" {
		t.Fatalf("remove: %d, spaces %q\n%s", code, spacesOf(t, db), page)
	}
	wantIn(t, "removed", page, "Confluence for FABRIKAM no longer reads OPS.")
	_, page = o.get("/w/fabrikam/knowledge?open=d6&connect=confluence")
	wantIn(t, "empty", page, "Confluence reads nothing yet. Add a document on Rules, and let it read it there.")
	if code, _ := o.post("/w/fabrikam/settings", map[string][]string{"act": {"docs-unread"}, "integration": {"confluence"}, "key": {"spaces"}, "entry": {"OPS"}}); code != http.StatusConflict {
		t.Errorf("removing what isn't there: %d, want 409", code)
	}
}

// A source whose documents are picked in its own chooser (Google Docs with
// Connect with Google) points to that chooser instead: only it gives
// access, so the step is never offered and nothing is saved.
func TestLetItReadThisDocumentPicksInTheChooserInstead(t *testing.T) {
	t.Parallel()
	o, db, _ := widenSite(t)
	spec := (&sources.Confluence{}).Spec()
	spec.SignIn = &integration.SignIn{Label: "Connect with the source", More: "Choose pages in the source"}
	o.app.DocSignIns = &docsignin.Handler{Apps: []docsignin.App{{Spec: spec}}}
	add := levelRulesForm("0", "rv", "0", "new_ref_source", "confluence", "new_ref_address", engPage, "new_ref_title", "Handbook")
	code, page := o.post("/w/fabrikam/rules", add)
	if code != http.StatusUnprocessableEntity || len(o.fl.savesMade()) != 0 || spacesOf(t, db) != "OPS" {
		t.Fatalf("%d, %d saves, spaces %q", code, len(o.fl.savesMade()), spacesOf(t, db))
	}
	wantIn(t, "the chooser", page, "A workspace admin can pick it with Choose pages in the source, under the workspace's Knowledge › Documents.")
	wantNotIn(t, "no step", page, "Let Mergepace read")
}

// repoWidenSite is widenSite with acme/app's own Rules page: acme/app's
// code account is FABRIKAM's, so its workspace is told (slug fabrikam,
// level ID github.com:50). Another workspace's connection also lists
// acme/app in "may serve", with other options: the step must neither read
// nor change it.
func repoWidenSite(t *testing.T) (*levelPageSite, *fakeConnections) {
	t.Helper()
	o, db, _ := widenSite(t)
	db.mu.Lock()
	if db.rows == nil {
		db.rows = map[string]store.Connection{}
	}
	db.rows["c-other"] = store.Connection{ID: "c-other", Level: "org", LevelID: "github.com:40", Integration: "confluence",
		Options: map[string]string{"url": "https://other.atlassian.net/wiki"}, Scope: map[string]string{"spaces": "ENG"},
		MayServe: []string{"acme/app"}, SealedSecret: []byte("sealed")}
	db.mu.Unlock()
	o.app.Settings = &settings.Store{Base: o.app.Config}
	o.h.(*http.ServeMux).Handle("POST /r/{owner}/{name}/rules/agent-rules", o.app.settingsUI(o.app.saveAgentRules))
	return o, db
}

// repoAddDoc is the repository Rules' post adding engPage.
func repoAddDoc(o *levelPageSite, confirm string) url.Values {
	before := settingsNow(context.Background(), o.app, "acme/app")
	return url.Values{"action": {agentRulesAddDoc}, "v": {agentRulesVersion(before)}, knowledge.WhereField: {"confluence"},
		knowledge.AddressField: {engPage}, "confirm": {confirm}}
}

// otherConn is the other workspace's connection as it is now.
func otherConn(t *testing.T, db *fakeConnections) store.Connection {
	t.Helper()
	db.mu.Lock()
	defer db.mu.Unlock()
	c, ok := db.find("org", "github.com:40", "confluence")
	if !ok {
		t.Fatal("the other workspace's connection is gone")
	}
	return c
}

// On a repository's Rules, the step reads and widens the connection of
// the repository's own workspace, the one its documents are read through:
// a workspace admin is asked, then the document and the entry are both
// saved, and another workspace's connection serving the repository is
// left as it was.
func TestLetItReadThisDocumentOnRepoRules(t *testing.T) {
	t.Parallel()
	o, db := repoWidenSite(t)
	code, page := o.post("/r/acme/app/rules/agent-rules", repoAddDoc(o, ""))
	if code != http.StatusConflict || spacesOf(t, db) != "OPS" || len(settingsNow(context.Background(), o.app, "acme/app").AgentReferences) != 0 {
		t.Fatalf("asked: %d, spaces %q\n%s", code, spacesOf(t, db), page)
	}
	wantIn(t, "asked", page, "Confluence can't read this document yet.", "Confluence for this workspace may also read spaces: ENG.", "Let Mergepace read the space ENG")
	code, page = o.post("/r/acme/app/rules/agent-rules", repoAddDoc(o, confirmOf(t, page)))
	if code >= 300 || spacesOf(t, db) != "OPS\nENG" {
		t.Fatalf("let it read: %d, spaces %q\n%s", code, spacesOf(t, db), page)
	}
	refs := settingsNow(context.Background(), o.app, "acme/app").AgentReferences
	if len(refs) != 1 || refs[0].Address != engPage {
		t.Errorf("saved %+v, want the page", refs)
	}
	if c := otherConn(t, db); c.Options["url"] != "https://other.atlassian.net/wiki" || c.Scope["spaces"] != "ENG" {
		t.Errorf("the other workspace's connection changed: %+v", c)
	}
}

// When the widening's save fails on a repository's Rules, the document is
// taken off again: both or neither.
func TestLetItReadThisDocumentOnRepoRulesBothOrNeither(t *testing.T) {
	t.Parallel()
	o, db := repoWidenSite(t)
	_, page := o.post("/r/acme/app/rules/agent-rules", repoAddDoc(o, ""))
	confirm := confirmOf(t, page)
	o.app.Connections = failingUpdate{db}
	code, page := o.post("/r/acme/app/rules/agent-rules", repoAddDoc(o, confirm))
	if code < 400 || !strings.Contains(page, "Nothing was saved.") || spacesOf(t, db) != "OPS" {
		t.Fatalf("refused: %d, spaces %q\n%s", code, spacesOf(t, db), page)
	}
	if refs := settingsNow(context.Background(), o.app, "acme/app").AgentReferences; len(refs) != 0 {
		t.Errorf("the document stayed: %+v", refs)
	}
}

// A repository admin who isn't an admin of its workspace reads "Ask an
// admin of the workspace.", and their post saves nothing and widens
// neither connection.
func TestLetItReadThisDocumentOnRepoRulesRefusedToRepoAdmins(t *testing.T) {
	t.Parallel()
	o, db := repoWidenSite(t)
	// Admin of acme/app, but a member of acme, and the workspace also holds
	// another code account whose repositories octo is admin of none of.
	o.role(acmeMember, http.StatusOK)
	ol := o.app.levelsStore().(keptChains).LevelsStore.(*orgPageLevels)
	ws, _, err := ol.WorkspaceBySlug(t.Context(), "fabrikam", o.app.Now())
	if err != nil {
		t.Fatal(err)
	}
	ol.add(ws, workspaces.Account{Host: "github.com", OwnerID: "60"})
	for _, confirm := range []string{"", "anything"} {
		code, page := o.post("/r/acme/app/rules/agent-rules", repoAddDoc(o, confirm))
		if code != http.StatusForbidden || !strings.Contains(page, "Confluence can't read this document yet. Ask an admin of the workspace.") || strings.Contains(page, "Let Mergepace read") {
			t.Errorf("confirm %q: %d\n%s", confirm, code, page)
		}
	}
	if refs := settingsNow(context.Background(), o.app, "acme/app").AgentReferences; len(refs) != 0 || spacesOf(t, db) != "OPS" {
		t.Errorf("saved %+v, spaces %q", refs, spacesOf(t, db))
	}
	if c := otherConn(t, db); c.Scope["spaces"] != "ENG" || c.Options["url"] != "https://other.atlassian.net/wiki" {
		t.Errorf("the other workspace's connection changed: %+v", c)
	}
}

// The step's answers are taken only for the connection it read: a slug
// whose workspace is another level ID answers a conflict and changes
// nothing, and a conflict is refused with the API's own words, not "Ask an
// admin of the workspace."
func TestLetItReadThisDocumentOnlyTheConnectionRead(t *testing.T) {
	t.Parallel()
	o, db := repoWidenSite(t)
	r := o.signedIn(httptest.NewRequest(http.MethodGet, "/", nil))
	d := &docWiden{levelID: "github.com:40"}
	body := map[string]any{"options": map[string]string{"url": "https://other.atlassian.net/wiki"}, "scope": map[string]string{"spaces": "ENG"}}
	if ans := callWorkspaceIntegration(o.app, r, "fabrikam", "confluence", http.MethodPut, body, access.Connect, d.onlyAt(o.app.putIntegration)); ans.Code != http.StatusConflict || spacesOf(t, db) != "OPS" {
		t.Fatalf("another workspace's slug: %d, spaces %q", ans.Code, spacesOf(t, db))
	}
	var code int
	var said string
	refused := &docWiden{Widening: docconnect.Widening{Title: "Confluence"}, why: integrationsMoved, code: http.StatusConflict}
	if _, ok := widenOrRefuse(refused, "")(func(c int, why string) { code, said = c, why }); ok || code != http.StatusConflict || said != "Nothing was saved. "+integrationsMoved {
		t.Errorf("a conflict: ok %v, %d %q", ok, code, said)
	}
}

// docsKind is a source whose key can list what it sees.
type docsKind interface {
	integration.Connectable
	sources.Placer
}

// triedDocs is a source whose service answers as told: what its key can see,
// and what reading what was picked comes to.
type triedDocs struct {
	docsKind
	seen []sources.PlaceSeen
	err  error
	mu   sync.Mutex
	got  []integration.Connection
}

func (d *triedDocs) Test(_ context.Context, c integration.Connection) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.got = append(d.got, c)
	return "Read " + strings.ReplaceAll(c.Scope[d.Spec().Scope[0].Key], "\n", ", ") + ".", d.err
}

func (d *triedDocs) Places(_ context.Context, c integration.Connection) ([]sources.PlaceSeen, error) {
	return d.seen, d.err
}

// answerHeader is h keeping the headers of its next answer.
func answerHeader(h http.Handler) (http.Handler, http.Header) {
	kept := http.Header{}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(w, r)
		maps.Copy(kept, w.Header())
	}), kept
}

// Connect tries what the form would read before it saves it: nothing is
// saved when that fails, why stands beside the button, and a page that asked
// in place keeps its form, the key too. The list of what the key can see
// comes from the key alone, and taking access away needs no try.
func TestWorkspaceDocumentsTriedBeforeSaving(t *testing.T) {
	t.Parallel()
	o, db, refs := workspaceDocsSite(t)
	app := &triedDocs{docsKind: &sources.Confluence{}, seen: []sources.PlaceSeen{{Entry: "ENG", Title: "Engineering"}, {Entry: "HR", Title: "People"}}}
	o.app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(o.app.Connectables, app)
	fake := "confluence-fake-value-5678"
	typed := func(more ...string) url.Values {
		v := form("act", "docs-save", "integration", "confluence", "option:url", "https://acme.atlassian.net/wiki", "option:email", "bot@example.com", "secret:token", fake)
		for i := 0; i < len(more); i += 2 {
			v[more[i]] = append(v[more[i]], more[i+1])
		}
		return v
	}
	hx := func(v url.Values) (http.Header, string) {
		t.Helper()
		var h http.Header
		o.h, h = answerHeader(o.h)
		_, body := o.postHX("/w/fabrikam/settings", v)
		if strings.Contains(body, fake) {
			t.Fatal("the key is shown")
		}
		return h, body
	}

	look := typed("scope:spaces", "HR")
	look.Set("act", "docs-look")
	_, body := hx(look)
	wantIn(t, "to tick", body, `name="scope:spaces" value="ENG"> Engineering`, `name="scope:spaces" value="HR" checked> People`, `hx-swap-oob="true"`)

	app.err = errors.New("Confluence has no space NOPE that the token can see.")
	h, body := hx(typed("scope:spaces", "NOPE", "repo", "acme/app"))
	wantIn(t, "refused", body, "Nothing was saved. Confluence has no space NOPE", `role="alert"`)
	if len(db.rows) != 0 || h.Get("HX-Retarget") != "" {
		t.Fatalf("saved %d rows, answered in %q", len(db.rows), h.Get("HX-Retarget"))
	}

	app.err = nil
	h, body = hx(typed("scope:spaces", "ENG", "scope:spaces", "HR", "repo", "acme/app"))
	wantIn(t, "saved", body, "Saved Confluence for FABRIKAM. Read ENG, HR.", `aria-label="Change Confluence"`)
	if c, ok := db.find("org", "github.com:50", "confluence"); !ok || c.Scope["spaces"] != "ENG\nHR" || h.Get("HX-Retarget") != "#documents" {
		t.Fatalf("saved: %+v %v", c, ok)
	}
	if got := app.got[len(app.got)-1]; got.Secrets["token"] != fake {
		t.Error("the typed key wasn't the one tried")
	}

	// A service that is down keeps nobody from taking a repository off, and
	// the answer says what stops there.
	refs.repo = []store.StoredReference{{Reference: agentrules.Reference{Source: "confluence", Address: "ENG:1"}}}
	app.err = errors.New("Confluence answered with status 503.")
	off := typed("scope:spaces", "ENG")
	off.Del("secret:token")
	_, body = hx(off)
	wantIn(t, "taken off", body, "Saved Confluence for FABRIKAM.", "No repository may use it yet", "1 document in acme/app stops being read.")
	// The saved key is never sent to another address.
	tried := len(app.got)
	moved := typed("scope:spaces", "ENG")
	moved.Del("secret:token")
	moved.Set("option:url", "https://other.atlassian.net/wiki")
	if _, body = hx(moved); !strings.Contains(body, "a saved one is never sent to a new address") || len(app.got) != tried {
		t.Errorf("moved: %s", body)
	}
}

// A link to a page of an app that isn't connected asks for the app's key and
// nothing else: the site and what may be read come from the link. One press
// tries it, connects the app for this repository and adds the page; a key
// that doesn't work saves nothing. A second app on the same site takes the
// account over.
func TestConnectAnAppFromALink(t *testing.T) {
	t.Parallel()
	o, db, _ := workspaceDocsSite(t)
	app := &triedDocs{docsKind: &sources.Confluence{}}
	o.app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(o.app.Connectables, app)
	integration.RegisterConnectableIn(o.app.Connectables, &triedDocs{docsKind: &jira.Jira{}})
	o.app.Settings = &settings.Store{Base: o.app.Config}
	o.h.(*http.ServeMux).Handle("POST /r/{owner}/{name}/rules/agent-rules", o.app.settingsUI(o.app.saveAgentRules))
	refs := func() []agentrules.Reference {
		return settingsNow(context.Background(), o.app, "acme/app").AgentReferences
	}
	add := func(address string, more ...string) url.Values {
		v := form(append([]string{"action", agentRulesAddDoc, "v", agentRulesVersion(settingsNow(context.Background(), o.app, "acme/app")), knowledge.WhereField, knowledge.WhereAny, knowledge.AddressField, address}, more...)...)
		return v
	}
	fake := "confluence-fake-value-5678"

	_, page := o.postHX("/r/acme/app/rules/agent-rules", add(engPage))
	wantIn(t, "asks for the key", page, "This page is in Confluence. Connect Confluence to read it: Mergepace then reads only the space ENG, for acme/app.",
		`name="option:email"`, `name="secret:token"`, "https://id.atlassian.com/manage-profile/security/api-tokens", "Connect Confluence and add it", `name="connect" value="confluence"`, `value="`+engPage+`"`)
	wantNotIn(t, "asks nothing the link says", page, `name="option:url"`, `name="scope:spaces"`, "Which app, if it is in one")

	key := []string{"connect", "confluence", "option:email", "bot@example.com", "secret:token", fake}
	app.err = errors.New("Confluence refused the email and key.")
	_, page = o.postHX("/r/acme/app/rules/agent-rules", add(engPage, key...))
	if len(db.rows) != 0 || len(refs()) != 0 || !strings.Contains(page, "Nothing was saved. Confluence refused the email and key.") || strings.Contains(page, fake) {
		t.Fatalf("a key that doesn't work: %d rows, %+v\n%s", len(db.rows), refs(), page)
	}

	app.err = nil
	_, page = o.postHX("/r/acme/app/rules/agent-rules", add(engPage, key...))
	c, ok := db.find("org", "github.com:50", "confluence")
	if !ok || c.Options["url"] != "https://acme.atlassian.net/wiki" || c.Scope["spaces"] != "ENG" || strings.Join(c.MayServe, ",") != "acme/app" || c.SealedSecret == nil {
		t.Fatalf("connected: %+v %v\n%s", c, ok, page)
	}
	if got := refs(); len(got) != 1 || got[0].Source != "confluence" || got[0].Address != engPage {
		t.Errorf("added %+v", got)
	}

	issue := "https://acme.atlassian.net/browse/MOB-7"
	_, page = o.postHX("/r/acme/app/rules/agent-rules", add(issue))
	wantIn(t, "the same account", page, "Mergepace can read it with the account you connected for Confluence, so there is nothing to type.")
	wantNotIn(t, "the same account", page, `name="secret:token"`)
	o.postHX("/r/acme/app/rules/agent-rules", add(issue, "connect", jira.Name))
	if j, ok := db.find("org", "github.com:50", jira.Name); !ok || j.Scope["projects"] != "MOB" || j.Options["email"] != "bot@example.com" || len(refs()) != 2 {
		t.Errorf("Jira: %+v %v, %+v", j, ok, refs())
	}

	// Connected, but not for this repository: one press lets it.
	c.MayServe = nil
	db.mu.Lock()
	db.rows[c.ID] = c
	db.mu.Unlock()
	other := "https://acme.atlassian.net/wiki/spaces/OPS/pages/9/Rota"
	_, page = o.postHX("/r/acme/app/rules/agent-rules", add(other))
	wantIn(t, "let it", page, "which your workspace connected, but not for acme/app yet", "Let it use Confluence and add it")
	o.postHX("/r/acme/app/rules/agent-rules", add(other, "connect", "confluence"))
	if c, _ := db.find("org", "github.com:50", "confluence"); strings.Join(c.MayServe, ",") != "acme/app" || c.Scope["spaces"] != "ENG\nOPS" || len(refs()) != 3 {
		t.Errorf("let: %+v, %+v", c, refs())
	}
}
