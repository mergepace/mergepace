package web

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/identity/oidc"
	"github.com/mergepace/mergepace/internal/integration/plans"
	"github.com/mergepace/mergepace/internal/integration/plans/planstest"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/scim"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// setupIdP is a company's sign-in as Test and Save read it: one whose
// address has "bad" in it can't be read, in the adapter's plain words.
type setupIdP struct{ issuer string }

const setupIdPBad = "Your company's sign-in couldn't be read: its address answered 404 Not Found. Check the sign-in address in this sign-in's settings."

func (f setupIdP) SignInLink(context.Context, oidc.Pending) (string, error) {
	if strings.Contains(f.issuer, "bad") {
		return "", errors.New(setupIdPBad)
	}
	return "https://idp.example/authorize", nil
}

func (setupIdP) Finish(context.Context, oidc.Pending, string, string) (oidc.Identity, error) {
	return oidc.Identity{}, errors.New("not used here")
}

// companySetupSite is a peopleSite whose server sets up company
// sign-ins (with setupIdP), acme's code account linked to organization
// FABRIKAM in Mergepace (unless unlinked), and FABRIKAM's ID.
func companySetupSite(t *testing.T, unlinked bool, more ...func(*Server)) (*peopleSite, string) {
	t.Helper()
	var orgID string
	ps := newPeopleSite(t, func(app *Server) {
		db := app.People.(peopleHooked).PeopleStore.(*store.DB)
		sealer, err := secret.NewSealer(testKey)
		if err != nil {
			t.Fatal(err)
		}
		app.Launch.Sealer = sealer
		app.CompanySignIns, app.CompanySetup, app.MoreSignIns.Company = db, db, &oidc.Kind{}
		app.CompanyRequired = db.CompanyRequires()
		app.companyIdPFor = func(c store.CompanySignIn) (companyIdP, error) { return setupIdP{c.Options["issuer"]}, nil }
		for _, f := range more {
			f(app)
		}
		if unlinked {
			return
		}
		ctx, by := context.Background(), workspaces.Person{ID: "1", Login: "owner"}
		o, err := db.MakeWorkspace(ctx, "FABRIKAM", "fabrikam", by)
		if err == nil {
			err = db.LinkWorkspaceSource(ctx, o.ID, workspaces.Account{Host: "github.com", OwnerID: "50", Login: "acme"}, by)
		}
		if err != nil {
			t.Fatal(err)
		}
		orgID = o.ID
	})
	return ps, orgID
}

// companyForm is the form of "Sign in with your company" with issuer, act and
// the rest given as pairs (name, value).
func companyForm(act, issuer string, more ...string) url.Values {
	f := url.Values{"act": {act}, "option:issuer": {issuer}, "option:client_id": {"mergepace-app"}, "option:group_claim": {"groups"}}
	for i := 0; i+1 < len(more); i += 2 {
		f.Set(more[i], more[i+1])
	}
	return f
}

// An owner of the organization on the code host sets up its sign-in on
// the People tab: the fields come from the adapter, Test and Save read
// the provider first and say what's wrong in plain words, the secret is
// sealed and never shown again, and each change is in the audit log.
func TestCompanySignInSetUpOnPeopleTab(t *testing.T) {
	t.Parallel()
	ps, orgID := companySetupSite(t, false)
	ctx := context.Background()

	code, body := ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
	if code != 200 {
		t.Fatalf("tab: %d %s", code, body)
	}
	mustHave(t, "owner's tab", body, "Sign in with your company", "Members of FABRIKAM sign in with GitHub.", "Sign-in address", "Client ID",
		"Allowed tenants", "Client secret", "Groups and other rare settings", "Group claim", `value="groups"`, "/auth/company/callback", "Require this sign-in")
	mustNot(t, "owner's tab", body, `name="required" checked`, "Remove the company sign-in", "OIDC")

	// Test with an address that can't be read: the adapter's words.
	code, body = ps.page("owner", "POST", "/w/acme/people", companyForm("company-test", "https://bad.example.com"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("bad test: %d", code)
	}
	mustHave(t, "bad test", body, "Mergepace couldn&#39;t read your company&#39;s sign-in: Your company&#39;s sign-in couldn&#39;t be read", `value="https://bad.example.com"`)
	code, body = ps.page("owner", "POST", "/w/acme/people", companyForm("company-test", "https://login.example.com/fabrikam"))
	if code != 200 {
		t.Fatalf("test: %d %s", code, body)
	}
	mustHave(t, "test", body, "Mergepace read your company&#39;s sign-in at https://login.example.com/fabrikam. Save to turn it on.")

	// Save needs the secret the first time, and reads the provider first.
	code, body = ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam"))
	if code != http.StatusUnprocessableEntity {
		t.Fatalf("no secret: %d", code)
	}
	mustHave(t, "no secret", body, "Paste the client secret")
	code, _ = ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://bad.example.com", "secret:client_secret", "s3cret-client"))
	if _, ok, _ := ps.db.CompanySignInOf(ctx, orgID); code != http.StatusUnprocessableEntity || ok {
		t.Fatalf("a sign-in that can't be read was saved: %d", code)
	}
	code, body = ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client"))
	if code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	mustHave(t, "save", body, "Saved. Members of FABRIKAM can sign in with Your company.", "Members of FABRIKAM can sign in with Your company (https://login.example.com/fabrikam)",
		"Set by owner", "Paste a new one to replace it", "Remove the company sign-in")
	mustNot(t, "save", body, "s3cret", `name="required" checked`)
	c, ok, err := ps.db.CompanySignInOf(ctx, orgID)
	if err != nil || !ok || c.Required || c.Options["issuer"] != "https://login.example.com/fabrikam" || c.SetBy.Login != "owner" {
		t.Fatalf("saved %+v %v %v", c, ok, err)
	}
	sealer, _ := secret.NewSealer(testKey)
	if plain, err := sealer.OpenContext(ctx, c.Provider, c.SealedSecret); err != nil || plain != "s3cret-client" {
		t.Fatalf("the secret isn't sealed under the provider: %v", err)
	}
	code, out := ps.call("owner", http.MethodGet, companySetupPath+"?org=acme", "")
	if code != 200 || out["secret_set"] != true || out["required"] != false || out["can_change"] != true || strings.Contains(stringOf(out), "s3cret") {
		t.Fatalf("API read: %d %v", code, out)
	}

	// A new client ID without a secret keeps the saved one and the
	// provider config.
	code, _ = ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "option:client_id", "new-app"))
	if again, _, _ := ps.db.CompanySignInOf(ctx, orgID); code != 200 || again.Provider != c.Provider || again.Options["client_id"] != "new-app" ||
		string(again.SealedSecret) != string(c.SealedSecret) {
		t.Fatalf("new client ID: %d %+v", code, again)
	}

	audit, err := ps.db.AuditFor(ctx, levels.Ref{Kind: levels.Org, ID: orgID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	set := 0
	for _, a := range audit {
		if a.What == "company sign-in set" && a.By.Login == "owner" {
			set++
		}
		if strings.Contains(a.Summary, "s3cret") {
			t.Errorf("the audit shows the secret: %q", a.Summary)
		}
	}
	if set != 2 {
		t.Errorf("%d company sign-in changes audited, want 2: %+v", set, audit)
	}
}

// stringOf is v as text, to look for a secret in it.
func stringOf(v map[string]any) string {
	var b strings.Builder
	for k, x := range v {
		b.WriteString(k)
		if m, ok := x.(map[string]any); ok {
			b.WriteString(stringOf(m))
		} else if s, ok := x.(string); ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

// Only an owner on the code host may change it: an Admin or an Owner by
// grant sees which sign-in is set and who to ask, and is refused.
func TestCompanySignInOnlyCodeHostOwners(t *testing.T) {
	t.Parallel()
	ps, orgID := companySetupSite(t, false)
	if code, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"ana"}, "role": {"owner"}}); code != 200 {
		t.Fatalf("grant: %d %s", code, body)
	}
	code, body := ps.page("ana", "GET", "/w/acme/people?open=sso", nil)
	if code != 200 {
		t.Fatalf("ana's tab: %d", code)
	}
	mustHave(t, "Owner by grant", body, "Sign in with your company", "Only an owner of acme on GitHub, signed in with GitHub, can set up or change its company sign-in.")
	mustNot(t, "Owner by grant", body, `id="company-form"`, "Client secret")
	for _, act := range []string{"company-save", "company-test", "company-remove"} {
		code, body = ps.page("ana", "POST", "/w/acme/people", companyForm(act, "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client"))
		if code != http.StatusForbidden {
			t.Errorf("%s by an Owner by grant: %d", act, code)
		}
		mustHave(t, act, body, "Ask the owners of acme on GitHub.")
	}
	if code, out := ps.call("ana", http.MethodPut, companySetupPath+"?org=acme", `{"options": {"issuer": "https://login.example.com/fabrikam", "client_id": "x"}, "client_secret": "s"}`); code != http.StatusForbidden {
		t.Errorf("API save by an Owner by grant: %d %v", code, out)
	}
	if _, ok, _ := ps.db.CompanySignInOf(context.Background(), orgID); ok {
		t.Error("a grant set up the company sign-in")
	}
}

// A session signed in only with a company, or one with no code host
// sign-in, is refused with who can, before anything is read.
func TestCompanySignInRefusesCompanyOnlySessions(t *testing.T) {
	t.Parallel()
	s := &Server{}
	lv := &peopleLevel{call: &levelCall{orgHost: "github.com", orgOwnerID: "50"}, ref: levels.Ref{Kind: levels.Org, ID: "github.com:50", Name: "acme"},
		level: access.Org("github.com:50", "acme"), org: "acme"}
	for name, p := range map[string]peopleCaller{
		"company only":       {u: &auth.User{AccountID: 4, Session: &access.Session{SignIns: []access.SignIn{{Provider: "p"}}}}, company: true},
		"no code host":       {u: &auth.User{ID: 9, AccountID: 4, Session: &access.Session{}}},
		"no session read in": {u: &auth.User{ID: 9, AccountID: 4}},
	} {
		r := httptest.NewRequest(http.MethodPut, companySetupPath, nil)
		w := httptest.NewRecorder()
		if s.mayChangeCompany(w, r, p, lv) || w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), "Sign in with GitHub to change the company sign-in") {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
	}
}

// Without an organization in Mergepace there is nothing to set it on:
// the tab says so and a save is refused.
func TestCompanySignInNeedsAnOrganization(t *testing.T) {
	t.Parallel()
	ps, _ := companySetupSite(t, true)
	_, body := ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
	mustHave(t, "unlinked", body, "Sign in with your company", "acme isn&#39;t part of one yet")
	mustNot(t, "unlinked", body, `id="company-form"`)
	if code, _ := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s")); code != http.StatusConflict {
		t.Errorf("save: %d", code)
	}
}

// Changing the sign-in address or the tenants ends the group grants that
// came through the old one: they are listed first and nothing changes
// until confirmed. Removing it lists them too.
func TestCompanySignInChangeListsEndedGrants(t *testing.T) {
	t.Parallel()
	ps, orgID := companySetupSite(t, false)
	ctx := context.Background()
	if code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client")); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	c, _, _ := ps.db.CompanySignInOf(ctx, orgID)
	if _, err := ps.db.AddGrant(ctx, store.Grant{Level: levels.Org, LevelID: orgID, GranteeKind: store.GranteeGroup, Grantee: "g-eng",
		ProviderConfig: c.Provider, Tenant: "https://login.example.com/fabrikam", Role: store.GrantMember, By: store.Who{ID: "1", Login: "owner"}, At: time.Now()}, store.GrantOwner); err != nil {
		t.Fatal(err)
	}

	code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/new", "option:tenants", "t1"))
	if code != 200 {
		t.Fatalf("change: %d %s", code, body)
	}
	mustHave(t, "change", body, "Ends 1 group grant:", "Group g-eng: Member at the workspace", "Save anyway", "Keep it as it is", `value="https://login.example.com/new"`)
	if again, _, _ := ps.db.CompanySignInOf(ctx, orgID); again.Provider != c.Provider || again.Options["issuer"] != "https://login.example.com/fabrikam" {
		t.Fatalf("changed before it was confirmed: %+v", again)
	}
	code, body = ps.page("owner", "POST", "/w/acme/people", companyForm("company-confirm", "https://login.example.com/new", "option:tenants", "t1"))
	if code != 200 {
		t.Fatalf("confirm: %d %s", code, body)
	}
	again, _, _ := ps.db.CompanySignInOf(ctx, orgID)
	if again.Provider == c.Provider || again.Options["issuer"] != "https://login.example.com/new" {
		t.Fatalf("not changed: %+v", again)
	}
	if _, n, _ := ps.db.CompanyGroupGrants(ctx, c.Provider); n != 0 {
		t.Errorf("%d group grants through the old sign-in outlived the change", n)
	}
	// The saved secret is sealed again under the new provider config.
	sealer, _ := secret.NewSealer(testKey)
	if plain, err := sealer.OpenContext(ctx, again.Provider, again.SealedSecret); err != nil || plain != "s3cret-client" {
		t.Errorf("the secret didn't follow the new provider: %v", err)
	}

	// Removing it: a sign-in with nothing that ends is removed at once.
	code, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"company-remove"}})
	if _, ok, _ := ps.db.CompanySignInOf(ctx, orgID); code != 200 || ok {
		t.Fatalf("remove: %d %v %s", code, ok, body)
	}
	mustHave(t, "remove", body, "Removed. Members of FABRIKAM sign in with GitHub.")
}

// Require this sign-in is off by default; on, a role given in Mergepace
// at the organization counts only with a sign-in through it in the
// session (a GitHub sign-in alone isn't enough); turning it off, or
// removing a sign-in that requires it, says "Looser:" first.
func TestRequireThisSignIn(t *testing.T) {
	t.Parallel()
	ps, orgID := companySetupSite(t, false)
	ctx := context.Background()
	if code, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"ana"}, "role": {"admin"}}); code != 200 {
		t.Fatalf("grant: %d %s", code, body)
	}
	if code, _ := ps.page("ana", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"bob"}, "role": {"viewer"}}); code != 200 {
		t.Fatalf("an Admin by grant gave no role before the sign-in was required: %d", code)
	}

	if code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s")); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	if c, _, _ := ps.db.CompanySignInOf(ctx, orgID); c.Required {
		t.Fatal("Require this sign-in is on by default")
	}
	code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "required", "on"))
	if c, _, _ := ps.db.CompanySignInOf(ctx, orgID); code != 200 || !c.Required {
		t.Fatalf("require: %d %s", code, body)
	}
	mustHave(t, "required", body, `name="required" checked`, "a role given in Mergepace counts only with it")

	// ana's grant doesn't count with GitHub alone now.
	if code, _ := ps.page("ana", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"cat"}, "role": {"viewer"}}); code != http.StatusForbidden {
		t.Errorf("an Admin by grant gave a role without the required sign-in: %d", code)
	}
	if ps.person(peopleOrg, "cat") != nil {
		t.Error("cat got a role")
	}

	// Off: Looser first, nothing changed until confirmed.
	code, body = ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam"))
	if c, _, _ := ps.db.CompanySignInOf(ctx, orgID); code != 200 || !c.Required {
		t.Fatalf("turned off without a confirmation: %d", code)
	}
	mustHave(t, "off", body, "Looser:", "Members of FABRIKAM no longer need to sign in with Your company", "Save anyway")
	code, _ = ps.page("owner", "POST", "/w/acme/people", companyForm("company-confirm", "https://login.example.com/fabrikam"))
	if c, _, _ := ps.db.CompanySignInOf(ctx, orgID); code != 200 || c.Required {
		t.Fatalf("confirm off: %d", code)
	}
	if code, _ := ps.page("ana", "POST", "/w/acme/people", url.Values{"act": {"grant"}, "login": {"cat"}, "role": {"viewer"}}); code != 200 {
		t.Errorf("ana's grant doesn't count again after turning it off: %d", code)
	}

	// Removing a sign-in that requires it says Looser too.
	if code, _ := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "required", "on")); code != 200 {
		t.Fatal(code)
	}
	code, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"company-remove"}})
	if _, ok, _ := ps.db.CompanySignInOf(ctx, orgID); code != 200 || !ok {
		t.Fatalf("removed without a confirmation: %d", code)
	}
	mustHave(t, "remove", body, "Looser:", "Remove it")
	code, _ = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"company-remove"}, "confirm": {"1"}})
	if _, ok, _ := ps.db.CompanySignInOf(ctx, orgID); code != 200 || ok {
		t.Fatalf("confirmed removal: %d %v", code, ok)
	}
}

// A session with the code host carries its sign-ins through the
// organization the check is at, and only those, so a required sign-in
// counts with it there and not at another organization.
func TestGrantSessionKeepsOnlyItsOrganization(t *testing.T) {
	t.Parallel()
	s := &Server{}
	fabrikam := access.Org("0190a000-0000-7000-8000-000000000001", "FABRIKAM")
	beta := access.Org("0190a000-0000-7000-8000-000000000002", "beta")
	u := &auth.User{ID: 9, AccountID: 4, Session: &access.Session{CodeHost: true, SignIns: []access.SignIn{
		{Provider: "p-fabrikam", Org: fabrikam, Tenant: "t1"}, {Provider: "p-beta", Org: beta, Tenant: "t2"}}}}
	got := s.grantSession(context.Background(), u, fabrikam)
	if got == nil || !got.CodeHost || len(got.SignIns) != 1 || got.SignIns[0].Provider != "p-fabrikam" {
		t.Fatalf("at FABRIKAM: %+v", got)
	}
	if got := s.grantSession(context.Background(), u, access.Org("github.com:77", "other")); got != nil {
		t.Errorf("at an organization it didn't sign in through: %+v", got)
	}
	if got := s.grantSession(context.Background(), &auth.User{ID: 9, Session: &access.Session{CodeHost: true}}, fabrikam); got != nil {
		t.Errorf("with GitHub alone: %+v", got)
	}

	// The check counts a grant at FABRIKAM, which requires its sign-in, with
	// it, and not without.
	check := access.Checker{Grants: fixedGrants{{Level: fabrikam, Role: access.Admin}}, Requires: requiresAll{}}
	who := access.Who{AccountID: 9, Account: 4, Via: access.ViaWeb, Session: s.grantSession(context.Background(), u, fabrikam)}
	if ok, why := check.Shown(context.Background(), who, access.GrantMembers, fabrikam); !ok {
		t.Errorf("with the sign-in: %+v", why)
	}
	who.Session = nil
	if ok, _ := check.Shown(context.Background(), who, access.GrantMembers, fabrikam); ok {
		t.Error("a required sign-in's grant counted with GitHub alone")
	}
}

// fixedGrants is the access check's grants: these, for anyone.
type fixedGrants []access.Grant

func (f fixedGrants) Granted(context.Context, access.Who, []access.Level, bool) ([]access.Grant, error) {
	return f, nil
}

// requiresAll has every organization require its sign-in.
type requiresAll struct{}

func (requiresAll) Required(context.Context, access.Level) (bool, error) { return true, nil }

// switchPlans is a plan store whose one plan a test changes, as a
// provider's webhook would: unread makes it fail to read.
type switchPlans struct {
	PlansStore
	mu     sync.Mutex
	plan   plans.Plan
	has    bool
	unread bool
}

func (p *switchPlans) PlanOf(context.Context, string) (plans.Plan, bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.unread {
		return plans.Plan{}, false, context.DeadlineExceeded
	}
	return p.plan, p.has, nil
}

func (p *switchPlans) set(plan plans.Plan, has, unread bool) {
	p.mu.Lock()
	p.plan, p.has, p.unread = plan, has, unread
	p.mu.Unlock()
}

// withPlans sells plans on the server, from store.
func withPlans(store PlansStore) func(*Server) {
	return func(app *Server) { app.Plans = Plans{Provider: planstest.NewFake("whsec"), Store: store} }
}

// On a server that sells plans, setting up a company sign-in for the
// first time needs a plan that includes it: without one the tab says so
// in place of the form with a link to Settings › Plan, and Test and Save
// are refused on the server in plain words, by the page and the API alike;
// a plan that can't be read says to try again; one that includes it, or
// no saved plan at all, answers as its plan says.
func TestCompanySignInNeedsPlanFirstTime(t *testing.T) {
	t.Parallel()
	pl := &switchPlans{plan: plans.Plan{Name: "Small"}, has: true}
	ps, orgID := companySetupSite(t, false, withPlans(pl))
	ctx := context.Background()
	form := func(act string) url.Values {
		return companyForm(act, "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client")
	}
	missing := "acme&#39;s plan doesn&#39;t include company sign-in. An admin of acme can change the plan on Settings › Plan."
	for _, c := range []struct {
		what string
		plan plans.Plan
		has  bool
	}{{"not included", plans.Plan{Name: "Small", AuditLog: true}, true}, {"no saved plan", plans.Plan{}, false}} {
		pl.set(c.plan, c.has, false)
		code, body := ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
		if code != 200 {
			t.Fatalf("%s: tab %d", c.what, code)
		}
		mustHave(t, c.what+" tab", body, "Sign in with your company", missing, "Open Settings › Plan", `href="/settings#plan"`)
		mustNot(t, c.what+" tab", body, `id="company-form"`, "Client secret", "Small")
		for _, act := range []string{"company-test", "company-save"} {
			code, body = ps.page("owner", "POST", "/w/acme/people", form(act))
			if code != http.StatusForbidden {
				t.Errorf("%s: %s = %d; want 403", c.what, act, code)
			}
			mustHave(t, c.what+" "+act, body, missing)
		}
		code, out := ps.call("owner", http.MethodPut, companySetupPath+"?org=acme", `{"options": {"issuer": "https://login.example.com/fabrikam", "client_id": "x"}, "client_secret": "s"}`)
		if code != http.StatusForbidden || !strings.Contains(stringOf(out), "acme's plan doesn't include company sign-in") || out["plan_link"] != "/settings#plan" {
			t.Errorf("%s: API save = %d %v", c.what, code, out)
		}
		code, out = ps.call("owner", http.MethodPost, companySetupPath+"/test?org=acme", `{"options": {"issuer": "https://login.example.com/fabrikam", "client_id": "x"}}`)
		if code != http.StatusForbidden {
			t.Errorf("%s: API test = %d %v", c.what, code, out)
		}
		code, out = ps.call("owner", http.MethodGet, companySetupPath+"?org=acme", "")
		if code != 200 || !strings.Contains(stringOf(out), "doesn't include company sign-in") {
			t.Errorf("%s: API read = %d %v; want not_in_plan", c.what, code, out)
		}
	}
	if _, ok, _ := ps.db.CompanySignInOf(ctx, orgID); ok {
		t.Fatal("a plan without company sign-in set one up")
	}

	// A plan that can't be read: neither yes nor no.
	pl.set(plans.Plan{}, false, true)
	_, body := ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
	mustHave(t, "unread tab", body, "Mergepace couldn&#39;t read acme&#39;s plan just now", "Try again in a minute.")
	mustNot(t, "unread tab", body, `id="company-form"`, "Open Settings › Plan")
	if code, out := ps.call("owner", http.MethodPut, companySetupPath+"?org=acme", `{"options": {"issuer": "https://login.example.com/fabrikam", "client_id": "x"}, "client_secret": "s"}`); code != http.StatusServiceUnavailable || !strings.Contains(stringOf(out), "Try again in a minute") {
		t.Errorf("unread: API save = %d %v", code, out)
	}

	// A plan that includes it: the form, Test and Save.
	pl.set(plans.Plan{Name: "Big", CompanySignIn: true}, true, false)
	code, body := ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
	mustHave(t, "included tab", body, `id="company-form"`)
	mustNot(t, "included tab", body, "include company sign-in")
	if code, body = ps.page("owner", "POST", "/w/acme/people", form("company-test")); code != 200 {
		t.Fatalf("included: test %d %s", code, body)
	}
	if code, body = ps.page("owner", "POST", "/w/acme/people", form("company-save")); code != 200 {
		t.Fatalf("included: save %d %s", code, body)
	}
	if _, ok, _ := ps.db.CompanySignInOf(ctx, orgID); !ok {
		t.Fatal("a plan with company sign-in couldn't set one up")
	}
}

// An organization the server file makes unlimited sets one up with no
// saved plan.
func TestCompanySignInUnlimitedNeedsNoPlan(t *testing.T) {
	t.Parallel()
	l := orglimits.From(config.OrgLimits{Orgs: map[string]config.OrgCaps{"acme": {MergesUnlimited: true}}})
	ps, orgID := companySetupSite(t, false, withPlans(&switchPlans{}), func(app *Server) { app.limits().caps = &l })
	code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client"))
	if _, ok, _ := ps.db.CompanySignInOf(context.Background(), orgID); code != 200 || !ok {
		t.Fatalf("unlimited: save %d %v %s", code, ok, body)
	}
}

// Nobody is locked out: a sign-in set up on a plan that included it keeps
// working when the plan no longer does (or ends). Its Owner can still
// test and change it (a new client secret), "Require this sign-in" stays
// on, and it can be removed.
func TestCompanySignInKeptOnPlanWithout(t *testing.T) {
	t.Parallel()
	pl := &switchPlans{plan: plans.Plan{CompanySignIn: true}, has: true}
	ps, orgID := companySetupSite(t, false, withPlans(pl))
	ctx := context.Background()
	if code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam",
		"secret:client_secret", "s3cret-client", "required", "on")); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	for _, c := range []struct {
		what string
		has  bool
	}{{"plan without it", true}, {"plan ended", false}} {
		pl.set(plans.Plan{}, c.has, false)
		code, body := ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
		if code != 200 {
			t.Fatalf("%s: tab %d", c.what, code)
		}
		mustHave(t, c.what, body, `id="company-form"`, `name="required" checked`, "Remove the company sign-in")
		mustNot(t, c.what, body, "include company sign-in")
		if code, body = ps.page("owner", "POST", "/w/acme/people", companyForm("company-test", "https://login.example.com/fabrikam")); code != 200 {
			t.Errorf("%s: test %d %s", c.what, code, body)
		}
		code, body = ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam",
			"secret:client_secret", "new-secret-"+c.what, "required", "on"))
		if code != 200 {
			t.Fatalf("%s: change %d %s", c.what, code, body)
		}
		saved, ok, err := ps.db.CompanySignInOf(ctx, orgID)
		if err != nil || !ok || !saved.Required {
			t.Fatalf("%s: after a change %+v %v %v; want it kept and required", c.what, saved, ok, err)
		}
	}
	if code, out := ps.call("owner", http.MethodDelete, companySetupPath+"?org=acme&confirm=true", ""); code != 200 {
		t.Fatalf("remove on a plan without it: %d %v", code, out)
	}
	if _, ok, _ := ps.db.CompanySignInOf(ctx, orgID); ok {
		t.Fatal("not removed")
	}
}

// A sign-in set up earlier still signs people in on a plan without
// company sign-in.
func TestCompanySignInStillSignsInOnPlanWithout(t *testing.T) {
	t.Parallel()
	site, _, _ := companySiteOn(t, fakeOAuth(t), nil, withPlans(&switchPlans{plan: plans.Plan{Name: "Small"}, has: true}))
	resp := companySignInFlow(t, site, noFollowT(t), "fabrikam")
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != "/connect" {
		t.Fatalf("sign-in on a plan without it: %d to %q", resp.StatusCode, resp.Header.Get("Location"))
	}
}

// An Owner gives a group of the company a role on the People tab: one the
// sign-in told of, Admin at most. Others see which groups have one, never which
// other groups there are (#1432).
func TestCompanyGroupsOnPeopleTab(t *testing.T) {
	t.Parallel()
	ps, orgID := companySetupSite(t, false)
	ctx := context.Background()
	if code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client")); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	_, body := ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
	mustHave(t, "no groups yet", body, "No group has a role yet.", "Groups to pick from show here once")
	c, _, err := ps.db.CompanySignInOf(ctx, orgID)
	if err != nil {
		t.Fatal(err)
	}
	// Someone in both groups signs in with the company.
	now := time.Now().UTC()
	if _, err := ps.db.SaveSignIn(ctx, auth.SavedSession{ID: "kim-session", Created: now, Expires: now.Add(time.Hour),
		Identity: auth.Identity{Provider: c.Provider, Issuer: "https://login.example.com/fabrikam", Subject: "kim", Display: "Kim"},
		SignIns: []access.SignIn{{Provider: c.Provider, Org: access.Org(orgID, "FABRIKAM"), Tenant: "https://login.example.com/fabrikam", At: now,
			Groups: []string{"Engineering", "Payroll"}}}}, 20); err != nil {
		t.Fatal(err)
	}

	_, body = ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
	mustHave(t, "owner", body, `<option value="Engineering">`, `<option value="Payroll">`)
	_, body = ps.page("bob", "GET", "/w/acme/people?open=sso", nil)
	mustNot(t, "someone else", body, "Payroll", `id="company-group"`)

	give := func(login, group, role string) (int, string) {
		t.Helper()
		return ps.page(login, "POST", "/w/acme/people", url.Values{"act": {"company-group"}, "group": {group}, "role": {role}})
	}
	if code, _ := give("bob", "Engineering", "admin"); code != http.StatusForbidden {
		t.Errorf("someone who isn't an Owner: %d", code)
	}
	ps.call("owner", "POST", "/api/v1/levels/people?"+peopleOrg, `{"login":"ana","role":"admin"}`)
	if code, _ := give("ana", "Engineering", "viewer"); code != http.StatusForbidden {
		t.Errorf("an Admin: %d", code)
	}
	if code, body := give("owner", "Engineering", "owner"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "Owner is given to a person by name") {
		t.Errorf("a group as Owner: %d", code)
	}
	if code, body := give("owner", "Made up", "viewer"); code != http.StatusUnprocessableEntity || !strings.Contains(body, "seen this group yet") {
		t.Errorf("a group never seen: %d", code)
	}
	code, body := give("owner", "Engineering", "member")
	if code != 200 {
		t.Fatalf("give: %d %s", code, body)
	}
	mustHave(t, "given", body, "People in the group have the Member role", "Group Engineering", "Remove the role of group Engineering")
	mustNot(t, "given", body, `<option value="Engineering">`)
	_, body = ps.page("bob", "GET", "/w/acme/people?open=sso", nil)
	mustHave(t, "someone else", body, "Group Engineering")
	mustNot(t, "someone else", body, "Payroll", "Remove the role of group")

	if code, body = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"company-group-remove"}, "group": {"Engineering"}}); code != 200 {
		t.Fatalf("remove: %d %s", code, body)
	}
	mustHave(t, "removed", body, "Removed. People in the group keep any other role", "No group has a role yet.")
	if code, _ = ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"company-group-remove"}, "group": {"Engineering"}}); code != http.StatusNotFound {
		t.Errorf("remove again: %d", code)
	}
}

// "Keep people in sync": an owner turns it on and gets the key once; the
// company calls with it, and the people it turns off are signed out. Nothing
// of it shows, and no call is answered, on a server that doesn't offer it
// (#1432).
func TestCompanySyncOnPeopleTab(t *testing.T) {
	t.Parallel()
	ps, orgID := companySetupSite(t, false, func(s *Server) { s.MoreSignIns.CompanySync = true })
	ctx := context.Background()
	if code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client")); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	act := func(login, act string) (int, string) {
		t.Helper()
		return ps.page(login, "POST", "/w/acme/people", url.Values{"act": {act}})
	}
	if code, _ := act("bob", "company-sync"); code != http.StatusForbidden {
		t.Errorf("someone who isn't an owner: %d", code)
	}
	_, body := ps.page("bob", "GET", "/w/acme/people?open=sso", nil)
	mustNot(t, "someone else", body, "Keep people in sync")
	code, body := act("owner", "company-sync")
	if code != 200 {
		t.Fatalf("turn on: %d %s", code, body)
	}
	mustHave(t, "on", body, "Keep people in sync", "it is shown only this once", ps.site.URL+scim.Path, "The company hasn&#39;t called yet", "Replace the key")
	_, key, _ := strings.Cut(body, `id="sync-key" value="`)
	key, _, _ = strings.Cut(key, `"`)
	_, body = ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
	mustNot(t, "the page again", body, key, `id="sync-key"`)

	call := func(key, method, path, send string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, ps.site.URL+scim.Path+path, strings.NewReader(send))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+key)
		req.Header.Set("Content-Type", "application/scim+json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(b)
	}
	if code, _ := call("mpc_wrong", "GET", "/Users", ""); code != http.StatusUnauthorized {
		t.Errorf("a wrong key: %d", code)
	}
	code, out := call(key, "POST", "/Users", `{"userName":"kim@example.com","externalId":"kim","displayName":"Kim","active":true}`)
	var kim struct{ ID string }
	if err := json.Unmarshal([]byte(out), &kim); err != nil || code != http.StatusCreated {
		t.Fatalf("add kim: %d %s", code, out)
	}
	if code, out := call(key, "POST", "/Groups", `{"displayName":"Engineering","members":[{"value":"`+kim.ID+`"}]}`); code != http.StatusCreated {
		t.Fatalf("add a group: %d %s", code, out)
	}
	c, _, err := ps.db.CompanySignInOf(ctx, orgID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	saved := auth.SavedSession{ID: "kim-session", Created: now, Expires: now.Add(time.Hour),
		Identity: auth.Identity{Provider: c.Provider, Issuer: "https://login.example.com/fabrikam", Subject: "kim", Display: "Kim"},
		SignIns:  []access.SignIn{{Provider: c.Provider, Org: access.Org(orgID, "FABRIKAM"), Tenant: "https://login.example.com/fabrikam", At: now}}}
	if _, err := ps.db.SaveSignIn(ctx, saved, 20); err != nil {
		t.Fatal(err)
	}
	_, body = ps.page("owner", "GET", "/w/acme/people?open=sso", nil)
	mustHave(t, "sent", body, "1 person and 1 group sent", `<option value="Engineering">`, "The company last called")
	if code, out := call(key, "PATCH", "/Users/"+kim.ID, `{"Operations":[{"op":"replace","value":{"active":false}}]}`); code != 200 {
		t.Fatalf("turn kim off: %d %s", code, out)
	}
	if _, in, err := ps.db.LoadSignIn(ctx, "kim-session", now); err != nil || in {
		t.Errorf("kim is still signed in: %v, %v", in, err)
	}

	if code, body = act("owner", "company-sync-stop"); code != 200 {
		t.Fatalf("turn off: %d %s", code, body)
	}
	mustHave(t, "off", body, "Turned off.", "Turn on")
	if code, _ := call(key, "GET", "/Users", ""); code != http.StatusUnauthorized {
		t.Errorf("the key after: %d", code)
	}
}

func TestCompanySyncNotOffered(t *testing.T) {
	t.Parallel()
	ps, _ := companySetupSite(t, false)
	if code, body := ps.page("owner", "POST", "/w/acme/people", companyForm("company-save", "https://login.example.com/fabrikam", "secret:client_secret", "s3cret-client")); code != 200 {
		t.Fatalf("save: %d %s", code, body)
	}
	if code, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"company-sync"}}); code != http.StatusNotFound || strings.Contains(body, "Keep people in sync") {
		t.Errorf("turn on: %d", code)
	}
	if code, _ := ps.call("owner", "POST", companySetupPath+"/sync?"+peopleOrg, ""); code != http.StatusNotFound {
		t.Errorf("turn on by the API: %d", code)
	}
	resp, err := http.Get(ps.site.URL + scim.Path + "/Users")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode == http.StatusOK || strings.Contains(resp.Header.Get("Content-Type"), "scim") {
		t.Errorf("a company's call: %d", resp.StatusCode)
	}
}
