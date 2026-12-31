package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// setupRulesPage is the Setup page of acme/app on a site whose checker has
// found nothing else to say.
func setupRulesPage(t *testing.T, c *http.Client, srv *httptest.Server, app *Server) string {
	t.Helper()
	app.Setup = &fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{
		row(setupcheck.KeyInstalled, setupcheck.Done, "Mergepace is installed")}}
	code, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	if code != http.StatusOK {
		t.Fatalf("setup: %d\n%s", code, body)
	}
	return body
}

const starterRow = "Only the basic rules from this server apply here"

// With no organization, project or repository rules, Setup says only the
// starter rules apply and offers adding rules here; the row is a warning
// that never counts against "Setup is done".
func TestSetupRulesRowWhenOnlyStarterRules(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	body := setupRulesPage(t, c, srv, app)
	for _, want := range []string{starterRow, "Add rules here", "/r/acme/app/knowledge?open=addrule"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %q\n%s", want, body)
		}
	}
	if strings.Contains(body, "Set rules for the workspace") {
		t.Error("someone who isn't an organization admin is offered the organization's rules")
	}
	if strings.Contains(body, "Setup (") {
		t.Error("the warning counts against Setup")
	}
	d := setupRows("https://github.com", "acme/app", "", []setupcheck.Row{setupcheck.RulesRow("x")}, setupCan{Edit: true}, nil)
	if d.Problems != 0 || d.Total != 0 || len(d.Optional) != 1 {
		t.Errorf("problems %d, total %d, optional %d: want a warning that counts for nothing", d.Problems, d.Total, len(d.Optional))
	}
}

// The row is gone once any level sets rules.
func TestSetupRulesRowGoneWhenALevelSetsRules(t *testing.T) {
	t.Parallel()
	t.Run("repository", func(t *testing.T) {
		t.Parallel()
		srv, app, _, _, c := undoSite(t)
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
			st.AgentRules = []agentrules.Block{{Title: "Small PRs", Text: "Keep them small."}}
		}); err != nil {
			t.Fatal(err)
		}
		if body := setupRulesPage(t, c, srv, app); strings.Contains(body, starterRow) || strings.Contains(body, "Add rules here") {
			t.Errorf("the row shows with the repository's rules set\n%s", body)
		}
	})
	t.Run("organization", func(t *testing.T) {
		t.Parallel()
		srv, app, _, hl, c := undoSite(t)
		hl.set(&hl.org, levelsOrg, levels.AgentRules, levels.Entry{Value: []agentrules.Block{{Title: "Org rule", Text: "From acme."}}})
		app.keepRepoFacts("acme/app", false, 5) // still acme's, as saved for the levels
		if body := setupRulesPage(t, c, srv, app); strings.Contains(body, starterRow) {
			t.Errorf("the row shows with the organization's rules set\n%s", body)
		}
	})
}

// An admin of the organization may also set the organization's rules.
func TestSetupRulesRowOffersTheOrganizationToItsAdmins(t *testing.T) {
	t.Parallel()
	srv, app, h, _, c := undoSite(t)
	routes := githubtest.Routes{
		"/repos/acme/app/collaborators/octo/permission": `{"permission":"admin","user":{"login":"octo","id":1}}`,
		"/orgs/acme/memberships/octo":                   `{"state":"active","role":"admin","user":{"login":"octo","id":1}}`,
	}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := routes[r.URL.Path]; ok {
			routes.ServeHTTP(w, r)
			return
		}
		h.serve(w, r)
	}))
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	body := setupRulesPage(t, c, srv, app)
	for _, want := range []string{"Set rules for the workspace", `href="/w/acme/knowledge?open=addrule"`, "Add rules here"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %q\n%s", want, body)
		}
	}
}

func unreadableRef(addr, problem string) ([]agentrules.Reference, *fakeRefs) {
	ref := agentrules.Reference{Source: "web", Address: addr, Title: "Handbook", AddedBy: "1"}
	return []agentrules.Reference{ref}, &fakeRefs{LauncherStore: &fakeLaunchers{saved: map[string]launcher.Launcher{}}, repo: []store.StoredReference{{ID: 7, Reference: ref,
		Pinned: agentrules.Pinned{State: agentrules.StateUnreadable, Problem: problem}}}}
}

// An unreadable reference is listed with its saved reason and a link to the
// level that lists it; a reference that reads shows no row.
func TestSetupReferencesRow(t *testing.T) {
	t.Parallel()
	srv, app, _, _, c := undoSite(t)
	refs, saved := unreadableRef("https://docs.example.com/a", "can't read web:https://docs.example.com/a: it answered 404")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = refs }); err != nil {
		t.Fatal(err)
	}
	app.Launch.Store = saved
	body := setupRulesPage(t, c, srv, app)
	for _, want := range []string{"A reference can&#39;t be read", "Can&#39;t read web:https://docs.example.com/a: it answered 404 (this repository)", "Fix the reference", "/r/acme/app/knowledge?open=docs2"} {
		if !strings.Contains(body, want) {
			t.Errorf("setup lacks %q\n%s", want, body)
		}
	}
	if strings.Contains(body, "Setup (") {
		t.Error("the warning counts against Setup")
	}
	saved.repo[0].State = agentrules.StatePinned
	saved.repo[0].Problem = ""
	if body := setupRulesPage(t, c, srv, app); strings.Contains(body, "Fix the reference") {
		t.Errorf("the row shows when every reference reads\n%s", body)
	}
}

// Both rows come from what is saved: after the first look, making them asks
// the code host for nothing.
func TestSetupRulesRowsAskTheHostForNothing(t *testing.T) {
	t.Parallel()
	_, app, h, _, _ := undoSite(t)
	refs, saved := unreadableRef("https://docs.example.com/a", "can't read it")
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.AgentReferences = refs }); err != nil {
		t.Fatal(err)
	}
	app.Launch.Store = saved
	req := httptest.NewRequest(http.MethodGet, "/r/acme/app/setup", nil)
	app.setupRulesRows(req, "acme/app", true) // the first look may read the repository's owner
	before := h.total
	rows, _ := app.setupRulesRows(req, "acme/app", true)
	if len(rows) != 2 {
		t.Fatalf("%d rows, want the rules row and the references row", len(rows))
	}
	if h.total != before {
		t.Errorf("the rows made %d calls to the code host", h.total-before)
	}
}

func TestOnlyServerRules(t *testing.T) {
	t.Parallel()
	server := agentrules.Rule{From: agentrules.From{Level: agentrules.LevelServer, Label: agentrules.StarterLabel}}
	custom := agentrules.Rule{From: agentrules.From{Level: agentrules.LevelServer, Label: "ours"}}
	below := agentrules.Rule{From: agentrules.From{Level: agentrules.LevelRepository}}
	for _, c := range []struct {
		rules []agentrules.Rule
		line  string
		only  bool
	}{
		{nil, "No rules apply here yet.", true},
		{[]agentrules.Rule{server}, "Only the basic rules from this server apply here.", true},
		{[]agentrules.Rule{server, custom}, "Only this server's rules apply here.", true},
		{[]agentrules.Rule{server, below}, "", false},
	} {
		if line, only := onlyServerRules(c.rules); line != c.line || only != c.only {
			t.Errorf("%v: %q, %v; want %q, %v", c.rules, line, only, c.line, c.only)
		}
	}
}
