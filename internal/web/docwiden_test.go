package web

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/docsignin"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web/knowledge"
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
	wantIn(t, "asked", page, "Confluence can't read this document yet.", "Confluence for this workspace may also read spaces: ENG.", "Let it read this document")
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
	if code, page := o.post("/w/fabrikam/rules", other); code != http.StatusOK || strings.Contains(page, "Let it read this document") || len(o.fl.savesMade()) != 2 {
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
		if code != http.StatusForbidden || !strings.Contains(page, "Confluence can&#39;t read this document yet. Ask an admin of the workspace.") || strings.Contains(page, "Let it read this document") {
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
	if refs, _ := saves[1].changes[0].Value.([]agentrules.Reference); len(refs) != 0 && saves[1].changes[0].Value != nil {
		t.Errorf("the document stayed: %+v", saves[1].changes[0])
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
	_, page := o.get("/w/fabrikam/defaults?open=d6&connect=confluence")
	wantIn(t, "listed", page, "What Confluence may read", "Ops runbook", "Spaces: OPS", `aria-label="Remove OPS"`, `name="act" value="docs-unread"`)
	code, page := o.post("/w/fabrikam/settings", map[string][]string{"act": {"docs-unread"}, "integration": {"confluence"}, "key": {"spaces"}, "entry": {"OPS"}})
	if code != http.StatusOK || spacesOf(t, db) != "" {
		t.Fatalf("remove: %d, spaces %q\n%s", code, spacesOf(t, db), page)
	}
	wantIn(t, "removed", page, "Confluence for FABRIKAM no longer reads OPS.")
	_, page = o.get("/w/fabrikam/defaults?open=d6&connect=confluence")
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
	wantIn(t, "the chooser", page, "A workspace admin can pick it with Choose pages in the source, under Defaults › Documents.")
	wantNotIn(t, "no step", page, "Let it read this document")
}
