package web

import (
	"bytes"
	"context"
	"html"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/agentrules"
	"github.com/mergepace/mergepace/internal/agentrules/sources"
	"github.com/mergepace/mergepace/internal/agentrules/sources/jira"
	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/docconnect"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// settingsPageSite is a signed-in site where octo is permission perm on
// acme/app; change, if set, adjusts the server before its handler is built.
func settingsPageSite(t *testing.T, perm string, change func(*Server)) (site string, app *Server, c *http.Client) {
	t.Helper()
	srv, app, h, c := signedInMergeSite(t)
	h.mu.Lock()
	h.octo = perm
	h.mu.Unlock()
	forgetPerms(app)
	if change != nil {
		change(app)
		mountApp(t, srv, app)
	}
	return srv.URL, app, c
}

// tabAt is the address of a part of acme/app: a page under it, or Setup, a
// panel of Settings.
func tabAt(tab string) string {
	if tab == "/setup" {
		return setupAt("acme/app")
	}
	return "/r/acme/app" + tab
}

var hrefRe = regexp.MustCompile(`href="([^"]*)"`)

// linksIn is the addresses body leads to, from the page's own part on.
func linksIn(t *testing.T, body string) []string {
	t.Helper()
	_, page, ok := strings.Cut(body, `<main id="main"`)
	if !ok {
		t.Fatalf("no page:\n%s", body)
	}
	var out []string
	for _, m := range hrefRe.FindAllStringSubmatch(page, -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

// Settings is one page of rows, each the whole way to its panel: You, the
// repository it was opened from, Help. No filled button.
func TestSettingsPageSections(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", nil)
	code, b := get(t, c, site+"/settings?repo=acme/app")
	if code != http.StatusOK {
		t.Fatalf("GET /settings: %d", code)
	}
	if n := strings.Count(b, "<h1"); n != 1 {
		t.Fatalf("%d h1, want one, Settings:\n%s", n, b)
	}
	inOrder(t, b, ">Settings</h1>", ">You</h2>", `id="feature-told"`, `id="feature-signin"`, `id="feature-delme"`, ">acme/app</h2>",
		`id="feature-changes"`, `id="feature-setup"`, `id="feature-data"`, `id="feature-leave"`, ">Help</h2>", `id="feature-down"`, `id="feature-help"`)
	for _, off := range []string{`id="plan-title"`, "Workspaces on this server"} {
		if strings.Contains(b, off) {
			t.Errorf("shows %s: no plan provider, not a server admin", off)
		}
	}
	_, page, _ := strings.Cut(b, `<main id="main"`)
	if filledButton.MatchString(page) {
		t.Error("Settings has a filled button")
	}
	// The app bar leads here, naming the repository the person is on.
	_, today := get(t, c, site+"/r/acme/app/today")
	if !strings.Contains(today, `href="/settings?repo=acme%2Fapp"`) {
		t.Error("the app bar on a repository's page doesn't lead to its Settings")
	}
}

// Everything the account, digest, setup and stop pages did is in a panel of
// Settings, and what stays elsewhere is one link away.
func TestSettingsEveryActionReachable(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", func(s *Server) {
		s.ServerAdmins = []string{"octo"}
		s.Connectables = &integration.Registry[integration.Connectable]{}
		integration.RegisterConnectableIn(s.Connectables, &digest.Webhook{})
	})
	for id, want := range map[string][]string{
		"told":   {`id="email-me"`, `action="/r/acme/app/digest/settings"`, `href="/r/acme/app/today?away=1#away-block"`, `hx-get="/account/digest/part"`},
		"signin": {"Sign out of this browser", `id="signins"`, `id="everywhere"`, `action="/account/sign-out-everywhere"`},
		"delme":  {`action="/account/delete"`, "This deletes, for good:", `name="confirm"`, `class="danger"`},
		"setup":  {`id="setup-part"`},
		"data":   {`href="/r/acme/app/report.json"`, `href="/r/acme/app/report"`},
		"leave":  {`action="/r/acme/app/stop"`, `class="danger"`, `href="/docs/how-to/uninstall"`},
		"down":   {`href="/docs/how-to/when-mergepace-is-down"`},
		"help":   {`href="/docs"`, `href="/docs/whats-new"`, `href="/admin/workspaces"`},
	} {
		code, page := get(t, c, site+"/settings?repo=acme/app&open="+id)
		p := panelOf(page)
		if code != http.StatusOK || !strings.Contains(p, `data-panel="`+id+`"`) {
			t.Errorf("%s: %d, no panel", id, code)
			continue
		}
		for _, w := range want {
			if !strings.Contains(p, w) {
				t.Errorf("%s lacks %q:\n%s", id, w, p)
			}
		}
		for _, l := range hrefRe.FindAllStringSubmatch(p, -1) {
			if to := html.UnescapeString(l[1]); strings.HasPrefix(to, "/") {
				if code, _ := get(t, c, site+to); code != http.StatusOK && !strings.HasSuffix(to, ".json") {
					t.Errorf("%s leads to %s: %d", id, to, code)
				}
			}
		}
	}
	_, page := get(t, c, site+"/account?open=everywhere")
	if !regexp.MustCompile(`id="everywhere"[^>]* open`).MatchString(page) {
		t.Error("/account?open=everywhere doesn't open Sign out everywhere")
	}
	// Closing a panel about the person keeps the repository's rows.
	_, page = get(t, c, site+"/settings?repo=acme/app&open=told")
	if !strings.Contains(panelOf(page), `href="/settings?repo=acme/app" data-panel-close`) {
		t.Error("Close loses the repository")
	}
}

// What only the repository's admins may do is offered only to them, with why;
// a repository the person can't open is neither named nor led to.
func TestSettingsRepositoryRowsForAdminsOnly(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "write", nil)
	for id, admin := range map[string]string{"leave": `action="/r/acme/app/stop"`, "told": "/r/acme/app/today?away=1", "changes": ">Undo<"} {
		_, b := get(t, c, site+"/settings?repo=acme/app&open="+id)
		if p := panelOf(b); p == "" || strings.Contains(p, admin) {
			t.Errorf("%s: write access is offered %s, or sees no panel:\n%s", id, admin, p)
		}
	}
	_, b := get(t, c, site+"/settings?repo=acme/app&open=leave")
	if !strings.Contains(b, "Only the repository&#39;s admins") {
		t.Error("write access isn't told who can")
	}
	for _, at := range []string{"/settings?repo=other/secret", "/settings?repo=other/secret&open=setup", "/settings?repo=other/secret&open=told"} {
		_, b = get(t, c, site+at)
		if strings.Contains(b, "other/secret") || strings.Contains(b, `id="feature-setup"`) {
			t.Errorf("%s names a repository the person can't open", at)
		}
	}
}

// Plan shows only where a plan provider is set, and its button goes to the
// existing plan page; the server's workspaces only for whoever runs a
// self-hosted server.
func TestSettingsPlanAndServerOnlyWhereTheyApply(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", func(s *Server) {
		p := planRowsServer(nil, "")
		s.Plans, s.OrgCapState = p.Plans, p.OrgCapState
		s.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app"}, nil }
		s.ServerAdmins, s.Hosted = []string{"octo"}, true
	})
	_, b := get(t, c, site+"/settings?repo=acme/app&open=help")
	if !strings.Contains(b, `id="plan-title">Plan<`) || !strings.Contains(b, "41 of 50") || !slices.Contains(linksIn(t, b), "/plans/upgrade?repo=acme%2Fapp") {
		t.Errorf("with a plan provider, want Plan with Change plan:\n%s", b)
	}
	if strings.Contains(b, "/admin/workspaces") {
		t.Error("the hosted server shows its workspaces here")
	}
	inOrder(t, b, `id="feature-delme"`, `id="plan-title"`, `id="feature-changes"`)
	for who, want := range map[string]bool{"octo": true, "someone": false} {
		site, _, c = settingsPageSite(t, "admin", func(s *Server) { s.ServerAdmins = []string{who} })
		if _, b = get(t, c, site+"/settings?open=help"); slices.Contains(linksIn(t, b), "/admin/workspaces") != want {
			t.Errorf("run by %s: its workspaces shown %v, want %v", who, !want, want)
		}
	}
}

// Going away is a dialog opened from Today; while closed the page carries
// only its "Going away?" link, so the page keeps its one filled button.
func TestAwayIsADialogFromToday(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", nil)
	_, b := get(t, c, site+"/r/acme/app/today")
	if !strings.Contains(b, `href="/r/acme/app/today?away=1#away-block"`) || strings.Contains(b, `action="/r/acme/app/away"`) {
		t.Fatal("closed: want the Going away? link and no form")
	}
	_, b = get(t, c, site+"/r/acme/app/today?away=1")
	i := strings.Index(b, `<dialog class="mp-dialog" id="away"`)
	if i < 0 {
		t.Fatalf("open: no dialog:\n%s", b)
	}
	dlg := b[i : i+strings.Index(b[i:], "</dialog>")]
	inOrder(t, dlg, ">Going away?</h2>", "Nothing gets looser", "I'm away until", "While I'm away", `name="pause"`, `name="merge"`, `href="/r/acme/app/today"`, ">Cancel<", `form="away-form"`, ">Start away mode<")
}

// Going away never loosens a rule or a budget: whatever is ticked, the
// saved settings differ only in away mode itself and in the two stricter
// choices it may add.
func TestAwayNeverLoosens(t *testing.T) {
	t.Parallel()
	for _, ticked := range []url.Values{{}, {"pause": {"1"}, "merge": {"1"}}} {
		site, app, c := settingsPageSite(t, "admin", nil)
		// Stricter rules and budgets than the defaults, saved first.
		if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
			st.MaxAgents, st.DailyStarts, st.OnlyKnownAgents, st.StartsPaused = 2, 5, true, true
		}); err != nil {
			t.Fatal(err)
		}
		before := awaySaved(app)
		day := app.Now().UTC().AddDate(0, 0, 5).Format(awayDay)
		form := url.Values{"date": {day}}
		for k, v := range ticked {
			form[k] = v
		}
		if st, _ := postPage(t, c, site, "/r/acme/app/away", form); st != http.StatusSeeOther {
			t.Fatalf("save %v: %d", ticked, st)
		}
		after := awaySaved(app)
		if after.AwayOn(app.Now()) == nil {
			t.Fatalf("%v: away mode isn't on", ticked)
		}
		if len(ticked) > 0 && (after.Paused == nil || after.ModeNow() != settings.ModeHandOut) {
			t.Fatalf("%v: want new work paused and only people merging, got paused %v mode %v", ticked, after.Paused, after.ModeNow())
		}
		if len(ticked) == 0 && (after.Paused != nil || after.ModeNow() != before.ModeNow()) {
			t.Fatalf("nothing ticked changed the pause or the mode")
		}
		for _, st := range []*settings.Settings{&before, &after} {
			st.Away, st.Paused, st.Mode, st.UpdatedBy, st.UpdatedAt = nil, nil, "", "", before.UpdatedAt
		}
		if !reflect.DeepEqual(before, after) {
			t.Fatalf("%v: away mode changed more than itself:\nbefore %+v\nafter  %+v", ticked, before, after)
		}
	}
}

// workspaceDocsSite is Settings › Workspace of FABRIKAM (acme) with Confluence to
// connect, a connection store, a key, acme/app private and acme/site
// public (as kept), and the references db.
func workspaceDocsSite(t *testing.T) (*levelPageSite, *fakeConnections, *refsDB) {
	t.Helper()
	o, _ := newOrgPageSite(t, "", []string{"acme/site", "acme/api"}, nil)
	db := &fakeConnections{}
	o.app.Connectables = &integration.Registry[integration.Connectable]{}
	integration.RegisterConnectableIn(o.app.Connectables, &sources.Confluence{})
	o.app.Connections = db
	sealer, err := secret.NewSealer("documents test key: at least thirty-two characters")
	if err != nil {
		t.Fatal(err)
	}
	o.app.Launch.Sealer = sealer
	refs := &refsDB{}
	o.app.Launch.Store = refs
	o.app.RepoPublic = func(_ context.Context, repo string) (bool, error) { return repo == "acme/site", nil }
	o.app.keepRepoFacts("acme/app", true, 50)
	o.app.keepRepoFacts("acme/site", false, 50)
	return o, db, refs
}

// An admin of the workspace connects Confluence on Settings › Workspace ›
// Documents: the row comes from its Spec, the form asks what the Spec
// lists and which repositories may use it (a public one, or one not known
// to be private, can't be ticked); the token is sealed, never shown again,
// and the row says "Saved", by whom and when. Change keeps the token;
// Disconnect asks first with how many documents on Rules stop being read.
func TestWorkspaceDocumentsConnect(t *testing.T) {
	t.Parallel()
	o, db, refs := workspaceDocsSite(t)
	code, page := o.get("/w/fabrikam/settings")
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, page)
	}
	wantIn(t, "the section", page, `id="documents"`, "Documents", "Confluence", "Not connected.", `aria-label="Connect Confluence"`)
	wantNotIn(t, "closed", page, `id="documents-form"`)

	_, page = o.get("/w/fabrikam/settings?connect=confluence")
	wantIn(t, "the form", page, `id="documents-form"`, `name="option:url"`, `name="option:email"`, `name="scope:spaces"`, `name="secret:token"`,
		"Which repositories may use it", "Select all", `value="acme/app">`, `value="acme/api" disabled> acme/api <span class="hint">Public, so it never gets private pages`,
		`value="acme/site" disabled>`)

	fake := "confluence-fake-value-5678"
	add := url.Values{"act": {"docs-save"}, "integration": {"confluence"}, "option:url": {"https://acme.atlassian.net/wiki"},
		"option:email": {"bot@example.com"}, "scope:spaces": {"ENG\r\nOPS"}, "repo": {"acme/app", "acme/site"}, "secret:token": {fake}}
	code, page = o.post("/w/fabrikam/settings", add)
	if code != http.StatusOK {
		t.Fatalf("connect: %d %s", code, page)
	}
	saved, ok := db.find("org", "github.com:50", "confluence")
	if !ok || saved.Scope["spaces"] != "ENG\nOPS" || strings.Join(saved.MayServe, ",") != "acme/app" || saved.SealedSecret == nil {
		t.Fatalf("saved: %+v %v (the public one is never sent)", saved, ok)
	}
	if strings.Contains(page, fake) || bytes.Contains(saved.SealedSecret, []byte(fake)) {
		t.Fatal("the token is shown or not sealed")
	}
	wantIn(t, "connected", page, "Saved Confluence for FABRIKAM.", "Connected. Spaces: ENG, OPS · 1 repository may use it · not used yet.", "Token: Saved by octo", `aria-label="Change Confluence"`)

	// Change: Select all ticks every private one; an empty token keeps it.
	change := url.Values{"act": {"docs-save"}, "integration": {"confluence"}, "option:url": {"https://acme.atlassian.net/wiki"}, "scope:spaces": {"ENG"}, "all": {"1"}}
	if code, page := o.post("/w/fabrikam/settings", change); code != http.StatusOK || !strings.Contains(page, "Saved Confluence") {
		t.Fatalf("change: %d %s", code, page)
	}
	if got, _ := db.find("org", "github.com:50", "confluence"); got.Scope["spaces"] != "ENG" || strings.Join(got.MayServe, ",") != "acme/app" || got.SealedSecret == nil {
		t.Errorf("changed: %+v", got)
	}
	// A refused save keeps what was typed, never the token.
	bad := url.Values{"act": {"docs-save"}, "integration": {"confluence"}, "option:url": {"not an address"}, "scope:spaces": {"ENG"}, "secret:token": {fake}}
	code, page = o.post("/w/fabrikam/settings", bad)
	if code < 400 || !strings.Contains(page, "Nothing was saved.") || !strings.Contains(page, `value="not an address"`) || strings.Contains(page, fake) {
		t.Errorf("refused: %d", code)
	}

	refs.repo = []store.StoredReference{{Reference: agentrules.Reference{Source: "confluence", Address: "https://acme.atlassian.net/wiki/spaces/ENG/pages/1"}},
		{Reference: agentrules.Reference{Source: "web", Address: "https://docs.example.com"}}}
	code, page = o.post("/w/fabrikam/settings", form("act", "docs-remove", "integration", "confluence"))
	if _, still := db.find("org", "github.com:50", "confluence"); code != http.StatusOK || !still {
		t.Fatalf("disconnect, not confirmed: %d", code)
	}
	wantIn(t, "asked", page, "Disconnect Confluence from FABRIKAM?", "1 document on Rules stops being read", `name="confirm" value="yes"`, "Keep it connected")
	code, page = o.post("/w/fabrikam/settings", form("act", "docs-remove", "integration", "confluence", "confirm", "yes"))
	if _, still := db.find("org", "github.com:50", "confluence"); code != http.StatusOK || still {
		t.Fatalf("disconnect: %d", code)
	}
	wantIn(t, "disconnected", page, "Disconnected Confluence from FABRIKAM.", "Not connected.")
}

// Someone who isn't an admin of the workspace sees the state and no
// button, and a post from them is refused, saving nothing.
func TestWorkspaceDocumentsNotAdmin(t *testing.T) {
	t.Parallel()
	o, db, _ := workspaceDocsSite(t)
	o.role(acmeMember, http.StatusOK)
	o.perm("write")
	_, page := o.get("/w/fabrikam/settings?connect=confluence")
	wantIn(t, "state", page, `id="documents"`, "Confluence", "Not connected.", docsOnlyAdmin)
	wantNotIn(t, "no button", page, `aria-label="Connect Confluence"`, `id="documents-form"`)
	add := url.Values{"act": {"docs-save"}, "integration": {"confluence"}, "option:url": {"https://acme.atlassian.net/wiki"}, "scope:spaces": {"ENG"}}
	if code, _ := o.post("/w/fabrikam/settings", add); code != http.StatusForbidden || len(db.rows) != 0 {
		t.Errorf("a member's post: %d, %d rows", code, len(db.rows))
	}
	if code, _ := o.post("/w/fabrikam/settings", form("act", "docs-save", "integration", "tracker")); code != http.StatusBadRequest {
		t.Errorf("a source a workspace doesn't connect: %d", code)
	}
}

// With Confluence connected, Jira's Connect form offers "Use the same
// account as Confluence", picked already, and shows nothing of that
// account; saving it asks only for the projects and the repositories, and
// what was typed of an account beside it is dropped. Another account is
// one pick away, and a connected Jira's Change form offers nothing.
func TestWorkspaceDocumentsSameAccount(t *testing.T) {
	t.Parallel()
	o, db, _ := workspaceDocsSite(t)
	integration.RegisterConnectableIn(o.app.Connectables, &jira.Jira{})
	_, page := o.get("/w/fabrikam/settings?connect=" + jira.Name)
	wantNotIn(t, "nothing to share yet", page, "Use the same account")

	fake := "atlassian-fake-value-1357"
	add := url.Values{"act": {"docs-save"}, "integration": {"confluence"}, "option:url": {"https://fabrikam.atlassian.net/wiki"},
		"option:email": {"bot@example.com"}, "scope:spaces": {"ENG"}, "repo": {"acme/app"}, "secret:token": {fake}}
	if code, page := o.post("/w/fabrikam/settings", add); code != http.StatusOK {
		t.Fatalf("Confluence: %d %s", code, page)
	}
	_, page = o.get("/w/fabrikam/settings?connect=" + jira.Name)
	wantIn(t, "the offer", page, `name="same_account_as" value="confluence" checked`, "Use the same account as Confluence", "Nothing to type.",
		`name="same_account_as" value=""`, "Use another account", `name="scope:projects"`, "Which repositories may use it")
	form := page[strings.Index(page, `id="documents-form"`):]
	wantNotIn(t, "the account", form, "bot@example.com", "fabrikam.atlassian.net", fake)

	same := url.Values{"act": {"docs-save"}, "integration": {jira.Name}, "same_account_as": {"confluence"}, "scope:projects": {"MOB"},
		"repo": {"acme/app"}, "option:url": {"https://evil.example"}, "option:email": {"x@example.com"}, "secret:token": {"typed-fake-value-0000"}}
	code, page := o.post("/w/fabrikam/settings", same)
	if code != http.StatusOK || !strings.Contains(page, "Saved Jira for FABRIKAM.") || strings.Contains(page, fake) {
		t.Fatalf("the same account: %d %s", code, page)
	}
	j, ok := db.find("org", "github.com:50", jira.Name)
	if !ok || j.Options["url"] != "https://fabrikam.atlassian.net" || j.Options["email"] != "bot@example.com" || j.Scope["projects"] != "MOB" || strings.Join(j.MayServe, ",") != "acme/app" {
		t.Fatalf("saved: %+v %v", j, ok)
	}
	if got, err := docconnect.OpenSecrets(t.Context(), o.app.Launch.Sealer, j); err != nil || got["token"] != fake {
		t.Fatalf("Jira's token isn't Confluence's: %v", err)
	}
	_, page = o.get("/w/fabrikam/settings?connect=" + jira.Name)
	wantNotIn(t, "connected", page, "Use the same account")
}
