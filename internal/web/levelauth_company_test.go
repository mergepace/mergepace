package web

import (
	"context"
	"html"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// A save sent with a token reaches nothing, whatever the route: updateHeld
// refuses it before reading or writing anything.
func TestUpdateHeldRefusesAgents(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	r := httptest.NewRequest(http.MethodPost, "/r/acme/app/settings", nil)
	r.Header.Set("Authorization", "Bearer mpt_abc")
	by := app.heldByOf(r)
	if !by.agent {
		t.Fatal("heldByOf: a token isn't marked as an agent")
	}
	called := false
	_, _, err := app.updateHeld(context.Background(), by, "acme/app", func(*settings.Settings) { called = true })
	if code, msg, ok := heldRefused(err, 0); !ok || code != http.StatusForbidden || msg != "Nothing was saved: "+msgAgentsCantChangeSettings || called {
		t.Errorf("token save: %d %q (edit called %v); want 403 with the sentence, nothing run", code, msg, called)
	}
	if by := app.heldByOf(httptest.NewRequest(http.MethodPost, "/r/acme/app/settings", nil)); by.agent {
		t.Error("heldByOf: a page form is marked as an agent")
	}
}

// Every form that changes settings refuses each kind of token with the
// agents' sentence, with or without a session; a cross-site form is
// refused as before.
func TestSettingsFormsRefuseTokens(t *testing.T) {
	t.Parallel()
	srv, _, _, browser := signedInMergeSite(t)
	paths := []string{"settings", "settings/merge", "settings/merge/require", "mode", "rules/customize", "agents/team", "agents/usage"}
	send := func(c *http.Client, path, authz, origin string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, srv.URL+"/r/acme/app/"+path, strings.NewReader("label=agent"))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		if authz != "" {
			req.Header.Set("Authorization", authz)
		}
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	for _, path := range paths {
		for _, token := range []string{"Bearer mpt_abc", "Bearer shared-server-token", "Bearer mcp-sign-in-token"} {
			for name, c := range map[string]*http.Client{"with a session": browser, "without": noFollowT(t)} {
				code, body := send(c, path, token, srv.URL)
				if code != http.StatusForbidden || !strings.Contains(body, msgAgentsCantChangeSettings) {
					t.Errorf("%s, %s %s: %d %q; want 403 with the agents' sentence", path, token, name, code, body)
				}
			}
		}
		if code, body := send(browser, path, "", "https://evil.example"); code != http.StatusForbidden || !strings.Contains(body, "another site") {
			t.Errorf("%s cross-site: %d %q; want refused", path, code, body)
		}
	}
}

// #3247: the refusal names the pages where an admin changes settings.
func TestAgentsCantChangeSettingsNamesThePage(t *testing.T) {
	t.Parallel()
	if !strings.Contains(msgAgentsCantChangeSettings, "Rules page") || strings.Contains(msgAgentsCantChangeSettings, "Settings page") {
		t.Fatalf("message %q", msgAgentsCantChangeSettings)
	}
}

// #4409: the refusal sends people to the Team page (the tab's name now),
// not the Agents page.
func TestAgentsCantChangeSettingsSaysTeamPage(t *testing.T) {
	t.Parallel()
	if !strings.Contains(msgAgentsCantChangeSettings, "Team page") || strings.Contains(msgAgentsCantChangeSettings, "Agents page") {
		t.Errorf("wording: %q", msgAgentsCantChangeSettings)
	}
}

// No save through an organization makes a repository's merge decision
// looser without admin on it (docs/design/orgs, "Roles"): with a second
// code account linked (on another host), the owner of the first may make
// the organization's merge rules stricter but not looser, and the
// refusal names what they aren't admin of. With only their own code
// account linked, they may, as before.
func TestOrgLooserNeedsAdminOnEveryRepository(t *testing.T) {
	t.Parallel()
	h, ol, answer, signedIn := orgsLevelsSite(t, "")
	answer("octo", acmeAdmin, http.StatusOK)
	const mergeURL = "/api/v1/workspaces/fabrikam/settings/merge"
	const perHour = "/api/v1/workspaces/fabrikam/settings/merge.max_per_hour"

	// Its only code account, owned: looser and stricter as before.
	if code, out, _ := levelsCall(t, h, http.MethodPut, mergeURL, putBody(t, answersRules(mergerule.MergeNothing), 0), signedIn); code != http.StatusOK {
		t.Fatalf("one code account, Nothing: %d %v", code, out)
	}
	if code, out, _ := levelsCall(t, h, http.MethodPut, mergeURL, putBody(t, answersRules(mergerule.MergeEverything), 1), signedIn); code != http.StatusOK || len(looserOf(out)) == 0 {
		t.Fatalf("one code account, Nothing → Everything: %d %v", code, out)
	}
	if code, out, _ := levelsCall(t, h, http.MethodPut, mergeURL, putBody(t, answersRules(mergerule.MergeNothing), 2), signedIn); code != http.StatusOK {
		t.Fatalf("one code account, back to Nothing: %d %v", code, out)
	}

	// A GitLab group linked too: octo owns nothing there.
	ol.link(workspaces.Account{Host: "gitlab.example", OwnerID: "7", Login: "acme-gl"})
	saves := len(ol.savesMade())
	code, out, _ := levelsCall(t, h, http.MethodPut, mergeURL, putBody(t, answersRules(mergerule.MergeEverything), 3), signedIn)
	detail, _ := out["detail"].(string)
	if code != http.StatusForbidden || !strings.Contains(detail, "looser") {
		t.Fatalf("two code accounts, Nothing → Everything: %d %v, want refused", code, out)
	}
	if len(ol.savesMade()) != saves {
		t.Fatal("the looser change was saved")
	}
	// Stricter is fine: octo owns a linked code account, so is Owner of
	// the organization, and stricter changes follow the roles.
	if code, out, _ := levelsCall(t, h, http.MethodPut, perHour, putBody(t, 2, 0), signedIn); code != http.StatusOK {
		t.Fatalf("two code accounts, stricter: %d %v", code, out)
	}
	if code, out, _ := levelsCall(t, h, http.MethodPut, perHour, putBody(t, 1, 1), signedIn); code != http.StatusOK {
		t.Fatalf("two code accounts, stricter again: %d %v", code, out)
	}
	if code, out, _ := levelsCall(t, h, http.MethodPut, perHour, putBody(t, 5, 2), signedIn); code != http.StatusForbidden {
		t.Fatalf("two code accounts, 1 → 5 an hour: %d %v, want refused", code, out)
	}
	// Without the role on the code host the page names, nothing.
	answer("octo", acmeMember, http.StatusOK)
	if code, out, _ := levelsCall(t, h, http.MethodPut, perHour, putBody(t, 0, 2), signedIn); code != http.StatusForbidden {
		t.Fatalf("member, stricter: %d %v, want refused", code, out)
	}
}

// The edit check through the organization names the repositories the
// person isn't admin of, reads fresh for a change, and counts the
// organization's maker as its Owner for stricter changes only.
func TestOrgWideEdit(t *testing.T) {
	t.Parallel()
	app, _, _, answer, signedIn := ownerLevelsApp(t)
	ol := &orgsLevels{apiLevels: newAPILevels(), orgsFake: fabrikamOrgs("1")}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return ol })
	ctx := context.Background()
	org := levelTarget{Kind: levels.Org, Owner: "acme", OwnerID: 50, Repo: "acme/app", Host: "github.com", OwnerKey: "50"}
	post := func() *http.Request { return signedIn(httptest.NewRequest(http.MethodPost, "/w/acme/rules", nil)) }

	answer("octo", acmeAdmin, http.StatusOK)
	if got := app.mayEditLevel(ctx, post(), org); !got.OK {
		t.Fatalf("one code account, owned: %+v", got)
	}
	ol.link(workspaces.Account{Host: "gitlab.example", OwnerID: "7", Login: "acme-gl"})
	got := app.mayEditLevel(ctx, post(), org)
	if got.OK || !strings.Contains(got.Why, "the repositories of acme-gl") || strings.Contains(got.Why, "acme/app") {
		t.Fatalf("two code accounts, one owned: %+v", got)
	}
	// An unlinked code account counts alone, as before.
	alone := org
	alone.OwnerKey = "999"
	if got := app.mayEditLevel(ctx, post(), alone); !got.OK {
		t.Errorf("unlinked, owned: %+v", got)
	}
	// Not owner of acme: refused, as before, though octo made FABRIKAM.
	answer("octo", acmeMember, http.StatusOK)
	if got := app.mayEditLevel(ctx, post(), org); got.OK {
		t.Errorf("maker, not admin anywhere: %+v", got)
	}
	// The maker is the organization's Owner: stricter changes only.
	c := &levelCall{ref: apiOrg, target: org, chain: store.StoredChain{Org: &store.StoredLevel{Level: levels.Level{Ref: apiOrg}}}}
	if !app.stricterByGrant(ctx, post(), c) {
		t.Error("maker: no stricter changes")
	}
	ol.org.MadeBy.ID = "2"
	if app.stricterByGrant(ctx, post(), c) {
		t.Error("another account's organization: stricter changes")
	}
}

// Who can make a change a grant can't: with one code account linked, an
// owner of it on the host; with several (or a list that can't be read),
// an admin of every repository it applies to (#5292).
func TestCodeHostRoleWhoSeveralAccounts(t *testing.T) {
	t.Parallel()
	app, _, _, _, _ := ownerLevelsApp(t)
	ol := &orgsLevels{apiLevels: newAPILevels(), orgsFake: fabrikamOrgs("")}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return ol })
	ctx := context.Background()
	newCall := func(kind levels.Kind) *levelCall {
		return &levelCall{ref: levels.Ref{Kind: kind}, repo: "acme/app", orgHost: "github.com", orgOwnerID: "50",
			target: levelTarget{Kind: kind, Owner: "acme"}}
	}
	who := func(kind levels.Kind) string {
		c := newCall(kind)
		app.noteCodeAccounts(ctx, c)
		return codeHostRoleWho(c)
	}

	if got, want := who(levels.Org), "an owner of acme on GitHub"; got != want {
		t.Errorf("one code account: %q, want %q", got, want)
	}
	ol.link(workspaces.Account{Host: "gitlab.example", OwnerID: "7", Login: "acme-gl"})
	const every = "an admin of every repository it applies to"
	for _, k := range []levels.Kind{levels.Org, levels.Project} {
		if got := who(k); got != every {
			t.Errorf("several code accounts at %s: %q, want %q", k, got, every)
		}
	}
	// A repository's own level names its admins, as before.
	if got, want := who(levels.Repo), "an admin of acme/app on GitHub"; got != want {
		t.Errorf("repository: %q, want %q", got, want)
	}
	// The refusal says it too.
	c := newCall(levels.Org)
	app.noteCodeAccounts(ctx, c)
	if got := grantProblem(grantNeedsRoleText, codeHostRoleWho(c)).detail; got != "Only "+every+" can make this change." {
		t.Errorf("refusal: %q", got)
	}
}

// A session signed in only with its company opens its own organization's
// levels and People tab through its grants there (no GitHub token, no code
// host role, no repository list), and gets nothing else: not another
// organization, not a level it has no grant at, and no change.
func TestCompanyOnlySessionOpensItsOrganization(t *testing.T) {
	t.Parallel()
	grants := []store.Grant{
		{Level: levels.Org, LevelID: "github.com:50", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantViewer},
		{Level: levels.Org, LevelID: "github.com:60", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantOwner},
	}
	site, c := companyLevelsSite(t, grants, false)

	for _, path := range []string{
		"/api/v1/workspaces/fabrikam/settings/mode",
		"/api/v1/levels/settings/mode?repo=acme/app",
		"/api/v1/levels/people?org=acme",
	} {
		if code, body := getStatus(t, c, site.URL+path); code != http.StatusOK {
			t.Errorf("GET %s: %d %s", path, code, body)
		}
	}
	// Roles are given on the workspace only (#808).
	if code, body := getStatus(t, c, site.URL+"/api/v1/levels/people?project="+apiProjectID); code != http.StatusGone {
		t.Errorf("GET a project's people: %d %s, want 410", code, body)
	}

	// Another organization: a grant there counts for nothing, as no
	// organization of this sign-in has it.
	for _, path := range []string{
		"/api/v1/levels/settings/mode?org=beta",
		"/api/v1/workspaces/beta/settings/mode",
		"/api/v1/levels/people?org=beta",
		"/api/v1/levels/settings/mode?repo=beta/app",
	} {
		if code, _ := getStatus(t, c, site.URL+path); code != http.StatusNotFound {
			t.Errorf("GET %s: %d, want 404", path, code)
		}
	}

	// Its organization is listed and opens by its slug.
	if code, body := getStatus(t, c, site.URL+"/api/v1/workspaces"); code != http.StatusOK || !strings.Contains(body, `"slug": "fabrikam"`) {
		t.Errorf("GET /api/v1/workspaces: %d %s, want FABRIKAM listed", code, body)
	}
	if code, body := getStatus(t, c, site.URL+"/api/v1/workspaces/fabrikam"); code != http.StatusOK || !strings.Contains(body, `"login": "acme"`) {
		t.Errorf("GET /api/v1/workspaces/fabrikam: %d %s", code, body)
	}

	// A change is refused: reading is all a company-only session does.
	req, _ := http.NewRequest(http.MethodPut, site.URL+"/api/v1/workspaces/fabrikam/settings/mode", strings.NewReader(`{"value":"watch"}`))
	req.Header.Set("Origin", site.URL)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode < 400 {
		t.Errorf("a company-only session changed a setting: %d", resp.StatusCode)
	}
}

// Without a grant at the organization, or signed in through another
// organization's provider, the session sees nothing of it.
func TestCompanyOnlySessionNeedsAGrantAndItsOwnProvider(t *testing.T) {
	t.Parallel()
	ownGrant := []store.Grant{{Level: levels.Org, LevelID: "github.com:50", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantOwner}}
	cases := []struct {
		name   string
		grants []store.Grant
		other  bool
	}{
		{"no grant", []store.Grant{{Level: levels.Org, LevelID: "github.com:60", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantOwner}}, false},
		{"someone else's grant", []store.Grant{{Level: levels.Org, LevelID: "github.com:50", GranteeKind: store.GranteeAccount, Grantee: "7", Role: store.GrantOwner}}, false},
		{"another organization's provider", ownGrant, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			site, c := companyLevelsSite(t, tc.grants, tc.other)
			for _, path := range []string{
				"/api/v1/levels/settings/mode?org=acme",
				"/api/v1/levels/settings/mode?repo=acme/app",
				"/api/v1/levels/people?org=acme",
			} {
				if code, body := getStatus(t, c, site.URL+path); code != http.StatusNotFound {
					t.Errorf("GET %s: %d %s, want 404", path, code, body)
				}
			}
		})
	}
}

// companyScoped names a sign-in by the code account's key, only for the
// organization it was through.
func TestCompanyScoped(t *testing.T) {
	t.Parallel()
	u := &auth.User{AccountID: 42, Session: &access.Session{SignIns: []access.SignIn{
		{Provider: "p-a", Org: access.Org("org-a", "A")},
		{Provider: "p-b", Org: access.Org("org-b", "B")},
	}}}
	accounts := []workspaces.Account{{Host: "github.com", OwnerID: "50", Login: "acme"}}
	got := companyScoped(u, "org-a", accounts)
	if got == nil || len(got.Session.SignIns) != 1 || got.Session.SignIns[0].Org.ID != "github.com:50" || got.Session.SignIns[0].Provider != "p-a" || got.Session.CodeHost {
		t.Fatalf("scoped: %+v", got)
	}
	if companyScoped(u, "org-c", accounts) != nil {
		t.Error("a sign-in through no such organization counted")
	}
	if u.Session.SignIns[0].Org.ID != "org-a" {
		t.Error("the session's own sign-ins were changed")
	}
}

// A session signed in only with its company opens its own organization's
// pages and their tabs, and its projects' pages, by the address of the
// organization's code account or its slug (#5583): read-only, as its
// role given in Mergepace there allows, with the way to change them.
func TestCompanyOnlySessionOpensItsOrganizationPages(t *testing.T) {
	t.Parallel()
	grants := []store.Grant{{Level: levels.Org, LevelID: "github.com:50", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantViewer}}
	site, c := companyLevelsSite(t, grants, false)
	const project = "/w/acme/p/" + apiProjectID
	for path, want := range map[string]string{
		"/w/acme":                   "Workspace: FABRIKAM",
		"/w/acme/rules":             "Rules for every repository here",
		"/w/fabrikam/rules":         "Rules for every repository here",
		"/w/acme/projects":          "Mobile app",
		"/w/acme/team":              "How much agents may do",
		"/w/acme/people":            "Who has which role in workspace FABRIKAM",
		"/w/acme/settings":          "Code and work linked to FABRIKAM",
		project:                     "Project: Mobile app",
		"/w/acme/rules?audit=1&x=1": "Rules for every repository here",
	} {
		code, body := getStatus(t, c, site.URL+path)
		body = html.UnescapeString(body)
		if code != http.StatusOK || !strings.Contains(body, want) {
			t.Errorf("GET %s: %d, want 200 with %q\n%s", path, code, want, body)
			continue
		}
		// Read-only: the way to change it, and no Change on any row. Home has
		// nothing to change.
		if path == "/w/acme" || path == project {
			if strings.Contains(body, "Make a project") || strings.Contains(body, "Invite people") || strings.Contains(body, "Add repositories") || strings.Contains(body, "Rename or delete") {
				t.Errorf("GET %s offers a change", path)
			}
			continue
		}
		if !strings.Contains(body, signInToChangeText) || strings.Contains(body, "?change=") {
			t.Errorf("GET %s: not read-only with the way to change it\n%s", path, body)
		}
	}
	// A project has no tabs (#656): their addresses lead to its page.
	for _, tail := range []string{"/rules", "/team", "/people"} {
		if code, _ := getStatus(t, c, site.URL+project+tail); code != http.StatusMovedPermanently {
			t.Errorf("GET %s%s: %d, want 301", project, tail, code)
		}
	}
	// The old address of the settings goes to Rules, as for everyone.
	if code, _ := getStatus(t, c, site.URL+"/o/acme/settings"); code != http.StatusMovedPermanently {
		t.Errorf("GET /o/acme/settings: %d, want 301", code)
	}
}

// What a company-only session can't open is refused as before (#5583):
// another organization's pages and a repository's ask to sign in; its own
// organization without a role there, or a sign-in through another
// organization's provider, shows nothing; no form is taken; and without
// any session the pages still ask to sign in.
func TestCompanyOnlySessionPagesRefused(t *testing.T) {
	t.Parallel()
	viewer := []store.Grant{
		{Level: levels.Org, LevelID: "github.com:50", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantViewer},
		// beta's grant counts for nothing: no sign-in vouches for it.
		{Level: levels.Org, LevelID: "github.com:60", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantOwner},
	}
	toSignIn := func(t *testing.T, c *http.Client, url string) {
		t.Helper()
		resp, err := c.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if loc := resp.Header.Get("Location"); resp.StatusCode != http.StatusFound || !strings.HasPrefix(loc, "/login?next=") {
			t.Errorf("GET %s: %d to %q, want the sign-in page", url, resp.StatusCode, loc)
		}
	}

	t.Run("another organization and a repository", func(t *testing.T) {
		t.Parallel()
		site, c := companyLevelsSite(t, viewer, false)
		for _, path := range []string{"/w/beta", "/w/beta/people", "/w/beta/p/" + apiProjectID, "/r/acme/app"} {
			toSignIn(t, c, site.URL+path)
		}
	})
	t.Run("signed in through another organization's provider", func(t *testing.T) {
		t.Parallel()
		site, c := companyLevelsSite(t, viewer, true)
		for _, path := range []string{"/w/acme", "/w/acme/people", "/w/acme/p/" + apiProjectID} {
			toSignIn(t, c, site.URL+path)
		}
	})
	t.Run("no role at its own organization", func(t *testing.T) {
		t.Parallel()
		site, c := companyLevelsSite(t, viewer[1:], false)
		for _, path := range []string{"/w/acme", "/w/acme/people", "/w/acme/settings", "/w/acme/p/" + apiProjectID} {
			if code, body := getStatus(t, c, site.URL+path); code != http.StatusNotFound || strings.Contains(body, "FABRIKAM") {
				t.Errorf("GET %s: %d, want 404 showing nothing of it\n%s", path, code, body)
			}
		}
	})
	t.Run("forms", func(t *testing.T) {
		t.Parallel()
		owner := []store.Grant{{Level: levels.Org, LevelID: "github.com:50", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantOwner}}
		site, c := companyLevelsSite(t, owner, false)
		for _, path := range []string{"/w/acme/rules", "/w/acme/people", "/w/acme/name"} {
			req, _ := http.NewRequest(http.MethodPost, site.URL+path, strings.NewReader("setting=mode&act=set&value=watch&v=0"))
			req.Header.Set("Origin", site.URL)
			req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			resp, err := c.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			if resp.StatusCode < 400 {
				t.Errorf("POST %s by a company-only session: %d, want refused", path, resp.StatusCode)
			}
		}
	})
	t.Run("no session", func(t *testing.T) {
		t.Parallel()
		site, _ := companyLevelsSite(t, viewer, false)
		c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
		for _, path := range []string{"/w/acme", "/w/fabrikam/rules", "/w/acme/people", "/w/acme/p/" + apiProjectID} {
			toSignIn(t, c, site.URL+path)
		}
	})
}
