package web

import (
	"bytes"
	"context"
	"html"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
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

var hrefRe = regexp.MustCompile(`href="([^"]*)"`)

// settingsLinks is the addresses the Settings page's sections lead to.
func settingsLinks(t *testing.T, body string) []string {
	t.Helper()
	i := strings.Index(body, `class="settings-page"`)
	if i < 0 {
		t.Fatalf("no settings page:\n%s", body)
	}
	var out []string
	for _, m := range hrefRe.FindAllStringSubmatch(body[i:], -1) {
		out = append(out, html.UnescapeString(m[1]))
	}
	return out
}

func hasLink(links []string, want string) bool {
	for _, l := range links {
		if l == want {
			return true
		}
	}
	return false
}

// Settings is one page with its sections in the design's order, each a
// section card whose rows lead to what today's pages do; no filled button.
func TestSettingsPageSections(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", nil)
	code, b := get(t, c, site+"/settings?repo=acme/app")
	if code != http.StatusOK {
		t.Fatalf("GET /settings: %d", code)
	}
	if n := strings.Count(b, "<h1"); n != 1 || !strings.Contains(b, ">Settings</h1>") {
		t.Fatalf("want one h1, Settings:\n%s", b)
	}
	inOrder(t, b, `id="notifications-title">Notifications<`, `id="account-title">Account<`, `id="repository-title">Repository<`, `id="help-title">Help<`)
	for _, nav := range []string{`href="#notifications"`, `href="#account"`, `href="#repository"`, `href="#help"`} {
		if !strings.Contains(b, nav) {
			t.Errorf("the section list lacks %s", nav)
		}
	}
	for _, off := range []string{`id="plan-title"`, `id="server-title"`} {
		if strings.Contains(b, off) {
			t.Errorf("shows %s: no plan provider, not a server admin", off)
		}
	}
	page := b[strings.Index(b, `class="settings-page"`):]
	if filledButton.MatchString(page) {
		t.Error("Settings has a filled button; its rows' actions are outlined")
	}
	// The app bar leads here, naming the repository the person is on.
	_, today := get(t, c, site+"/r/acme/app/today")
	if !strings.Contains(today, `href="/settings?repo=acme%2Fapp"`) {
		t.Error("the app bar on a repository's page doesn't lead to its Settings")
	}
}

// Every action of today's account, digest, notifications, stop-using and
// server admin pages is reachable from Settings: each row leads to the
// page that does it, and that page still offers it.
func TestSettingsEveryActionReachable(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", func(s *Server) {
		s.ServerAdmins = []string{"octo"}
		// The daily digest, so its card is on Rules.
		s.Connectables = &integration.Registry[integration.Connectable]{}
		integration.RegisterConnectableIn(s.Connectables, &digest.Webhook{})
	})
	_, b := get(t, c, site+"/settings?repo=acme/app")
	links := settingsLinks(t, b)
	for _, tc := range []struct {
		href string
		want []string
	}{
		{"/notifications", []string{`id="notes"`}},
		{"/account/digest", []string{"Your digest"}},
		{"/r/acme/app/rules?open=more#digest", []string{`id="digest"`, `id="digest-title">Daily digest<`}},
		{"/r/acme/app/today?away=1#away-block", []string{`action="/r/acme/app/away"`, `name="date"`, "Start away mode"}},
		{"/account", []string{"Sign out of this browser", `id="signins"`}},
		{"/account?open=everywhere#everywhere", []string{`id="everywhere"`, "Sign out everywhere"}},
		{"/account?open=delete#delete-account", []string{`id="delete-account"`, "Delete my account"}},
		{"/r/acme/app/report#download", []string{`id="download"`}},
		{"/r/acme/app/stop", []string{`action="/r/acme/app/stop"`}},
		{"/admin/workspaces", []string{"Workspaces on this server"}},
		{"/docs", nil},
		{"/docs/whats-new", nil},
	} {
		if !hasLink(links, tc.href) {
			t.Errorf("Settings doesn't lead to %s; links: %q", tc.href, links)
			continue
		}
		code, page := get(t, c, site+tc.href)
		if code != http.StatusOK {
			t.Errorf("%s: %d", tc.href, code)
			continue
		}
		for _, w := range tc.want {
			if !strings.Contains(page, w) {
				t.Errorf("%s lacks %q", tc.href, w)
			}
		}
	}
	// The two account folds open when Settings names them.
	_, acct := get(t, c, site+"/account?open=delete")
	if !regexp.MustCompile(`id="delete-account"[^>]* open`).MatchString(acct) {
		t.Error("/account?open=delete doesn't open Delete my account")
	}
	_, acct = get(t, c, site+"/account?open=everywhere")
	if !regexp.MustCompile(`id="everywhere"[^>]* open`).MatchString(acct) {
		t.Error("/account?open=everywhere doesn't open Sign out everywhere")
	}
}

// The repository's admin-only rows (stop using, the digest's time, going
// away) are offered only to its admins; a repository the person can't open
// gets no Repository rows at all.
func TestSettingsRepositoryRowsForAdminsOnly(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "write", nil)
	_, b := get(t, c, site+"/settings?repo=acme/app")
	links := settingsLinks(t, b)
	for _, admin := range []string{"/r/acme/app/stop", "/r/acme/app/rules?open=more#digest", "/r/acme/app/today?away=1#away-block"} {
		if hasLink(links, admin) {
			t.Errorf("write access is offered %s", admin)
		}
	}
	if !strings.Contains(b, "Only the repository&#39;s admins") {
		t.Error("write access isn't told who can")
	}
	if !hasLink(links, "/account/digest") || !hasLink(links, "/r/acme/app/report#download") {
		t.Error("write access loses what everyone may do")
	}
	_, b = get(t, c, site+"/settings?repo=other/secret")
	if strings.Contains(b, "other/secret") {
		t.Error("Settings names a repository the person can't open")
	}
	if strings.Contains(b, `href="/r/other/secret`) {
		t.Error("Settings leads into a repository the person can't open")
	}
}

// Plan shows only where a plan provider is set, and its button goes to the
// existing plan page; Server only for a server admin of a self-hosted server.
func TestSettingsPlanAndServerOnlyWhereTheyApply(t *testing.T) {
	t.Parallel()
	site, _, c := settingsPageSite(t, "admin", func(s *Server) {
		p := planRowsServer(nil, "")
		s.Plans, s.OrgCapState = p.Plans, p.OrgCapState
		s.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app"}, nil }
		s.ServerAdmins, s.Hosted = []string{"octo"}, true
	})
	_, b := get(t, c, site+"/settings?repo=acme/app")
	if !strings.Contains(b, `id="plan-title">Plan<`) || !strings.Contains(b, "41 of 50") || !hasLink(settingsLinks(t, b), "/plans/upgrade?repo=acme%2Fapp") {
		t.Errorf("with a plan provider, want Plan with Change plan:\n%s", b)
	}
	if strings.Contains(b, `id="server-title"`) {
		t.Error("the hosted server shows Server")
	}
	inOrder(t, b, `id="account-title"`, `id="plan-title"`, `id="repository-title"`)

	site, _, c = settingsPageSite(t, "admin", func(s *Server) { s.ServerAdmins = []string{"octo"} })
	_, b = get(t, c, site+"/settings")
	if !strings.Contains(b, `id="server-title">Server<`) || !hasLink(settingsLinks(t, b), "/admin/workspaces") {
		t.Error("a self-hosted server's admin lacks Server")
	}
	site, _, c = settingsPageSite(t, "admin", func(s *Server) { s.ServerAdmins = []string{"someone"} })
	if _, b = get(t, c, site+"/settings"); strings.Contains(b, `id="server-title"`) {
		t.Error("someone who isn't a server admin sees Server")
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
	code, page := o.get("/w/fabrikam/defaults?open=d6")
	if code != http.StatusOK {
		t.Fatalf("%d %s", code, page)
	}
	wantIn(t, "the section", page, `id="documents"`, "Documents", "Confluence", "Not connected.", `aria-label="Connect Confluence"`)
	wantNotIn(t, "closed", page, `id="documents-form"`)

	_, page = o.get("/w/fabrikam/defaults?open=d6&connect=confluence")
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
	_, page := o.get("/w/fabrikam/defaults?open=d6&connect=confluence")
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
	_, page := o.get("/w/fabrikam/defaults?open=d6&connect=" + jira.Name)
	wantNotIn(t, "nothing to share yet", page, "Use the same account")

	fake := "atlassian-fake-value-1357"
	add := url.Values{"act": {"docs-save"}, "integration": {"confluence"}, "option:url": {"https://fabrikam.atlassian.net/wiki"},
		"option:email": {"bot@example.com"}, "scope:spaces": {"ENG"}, "repo": {"acme/app"}, "secret:token": {fake}}
	if code, page := o.post("/w/fabrikam/settings", add); code != http.StatusOK {
		t.Fatalf("Confluence: %d %s", code, page)
	}
	_, page = o.get("/w/fabrikam/defaults?open=d6&connect=" + jira.Name)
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
	_, page = o.get("/w/fabrikam/defaults?open=d6&connect=" + jira.Name)
	wantNotIn(t, "connected", page, "Use the same account")
}
