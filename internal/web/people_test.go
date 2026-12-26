package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/access"
	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/invitemail"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/notifier"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// peopleUsers are the code host accounts of the People API's tests, by
// login: owner owns acme on the code host; the others are its members.
// dan never signs in; nobody has the login ghost.
var peopleUsers = map[string]int64{"owner": 1, "ana": 2, "bob": 3, "cat": 4, "dan": 5}

// peopleHost is the code host for the People API's tests: sign-in for
// each of peopleUsers (code "c-<login>"), their accounts, and who owns
// acme. While noMembers is set, the code host refuses to say who owns
// acme.
func peopleHost(t *testing.T, noMembers *atomic.Bool, noWrite *sync.Map) *httptest.Server {
	t.Helper()
	routes := githubtest.Routes{"/repos/acme/app/installation": `{"id":7,"account":{"login":"acme","id":50}}`,
		// The app's list of repositories: acme/app.
		"/app/installations":                 `[{"id":7,"account":{"login":"acme"}}]`,
		"/app/installations/7/access_tokens": `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`,
		"/installation/repositories":         `{"repositories":[{"full_name":"acme/app"}]}`}
	routes["/repos/acme/app"] = `{"full_name":"acme/app","id":99,"owner":{"login":"acme","id":50}}`
	routes["/orgs/acme/members"] = fmt.Sprintf(`[{"login":"owner","id":%d}]`, peopleUsers["owner"])
	routes["/repos/acme/app/collaborators"] = fmt.Sprintf(`[{"login":"owner","id":%d,"permissions":{"admin":true}},{"login":"ana","id":%d}]`, peopleUsers["owner"], peopleUsers["ana"])
	for login, id := range peopleUsers {
		role := "member"
		if login == "owner" {
			role = "admin"
		}
		routes["/repos/acme/app/collaborators/"+login+"/permission"] = `{"permission":"write"}`
		routes["/users/"+login] = fmt.Sprintf(`{"login":%q,"id":%d}`, login, id)
		routes["/orgs/acme/memberships/"+login] = fmt.Sprintf(
			`{"state":"active","role":%q,"user":{"login":%q,"id":%d},"organization":{"login":"acme","id":50}}`, role, login, id)
	}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if noMembers.Load() && strings.Contains(r.URL.Path, "/memberships/") {
			http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
			return
		}
		if login, ok := strings.CutSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/app/collaborators/"), "/permission"); ok {
			if _, only := noWrite.Load(login); only {
				fmt.Fprintf(w, `{"permission":"read","user":{"login":%q,"id":%d}}`, login, peopleUsers[login])
				return
			}
		}
		// Sign-in: the code names the person, and their token says who
		// they are.
		r.ParseForm()
		answers := githubtest.Routes{}
		if login, ok := strings.CutPrefix(r.Form.Get("code"), "c-"); ok && peopleUsers[login] != 0 {
			answers["/login/oauth/access_token"] = `{"access_token":"ghu_` + login + `","expires_in":28800}`
		} else {
			answers["/login/oauth/access_token"] = `{"error":"bad_verification_code"}`
		}
		if login, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ghu_"); ok && peopleUsers[login] != 0 {
			answers["/user"] = routes["/users/"+login]
		}
		if _, ok := answers[r.URL.Path]; ok {
			answers.ServeHTTP(w, r)
			return
		}
		routes.ServeHTTP(w, r)
	}))
	t.Cleanup(gh.Close)
	return gh
}

// peopleSite is a server with sign-in with GitHub, its sessions and the
// People API's grants in db, acme (with project "Mobile app") and every
// person seeing acme/app, but those made blind.
type peopleSite struct {
	t    *testing.T
	site *httptest.Server
	db   *store.DB
	// browsers is each person's signed-in browser, by login.
	browsers map[string]*http.Client
	// noMembers, while set, has the code host refuse to say who owns acme.
	noMembers atomic.Bool
	// listAs is who reads the list for person ("" for owner).
	listAs string
	// blind is the logins who can open no repository on the code host
	// (set with blind before their first call).
	blind sync.Map
	// noWrite is the logins who can only read acme/app on the code host.
	noWrite sync.Map
	// beforeMake, when set, runs as an invite link is being made: after
	// the request's checks, before the database makes it.
	beforeMake atomic.Pointer[func()]
	// owned and ownedReads: see peopleHooked.
	owned      sync.Map
	ownedReads atomic.Int64
}

// peopleHooked is the People API's store with peopleSite's beforeMake.
type peopleHooked struct {
	PeopleStore
	before *atomic.Pointer[func()]
	// owned is what OwnedBy answers by account ID (nil: the database's);
	// ownedReads counts the calls.
	owned      *sync.Map
	ownedReads *atomic.Int64
}

func (h peopleHooked) OwnedBy(ctx context.Context, a store.Account, theirs bool) (store.Owned, error) {
	h.ownedReads.Add(1)
	if v, ok := h.owned.Load(a.ID); ok {
		return v.(store.Owned), nil
	}
	return store.Owned{}, nil
}

func (h peopleHooked) MakeInvite(ctx context.Context, level levels.Kind, levelID, role string, by store.Who, now time.Time) (store.Invite, string, error) {
	if f := h.before.Load(); f != nil {
		(*f)()
	}
	return h.PeopleStore.MakeInvite(ctx, level, levelID, role, by, now)
}

// makeBlind has login open no repository on the code host: only a role
// given in Mergepace shows them acme's levels.
func (ps *peopleSite) makeBlind(login string) { ps.blind.Store(login, true) }

// newPeopleSite starts a peopleSite; prep, when given, changes the server
// before it starts.
func newPeopleSite(t *testing.T, prep ...func(*Server)) *peopleSite {
	t.Helper()
	db := sharedDB(t)
	ps := &peopleSite{t: t, db: db, browsers: map[string]*http.Client{}}
	gh := peopleHost(t, &ps.noMembers, &ps.noWrite)
	client := &github.Client{BaseURL: gh.URL, HTTP: gh.Client()}
	app, err := New(client, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.App = ghapp.New(1, testAppKey(t), gh.URL)
	app.App.HTTP = gh.Client()
	_, fl := levelsAPIServer(t, app)
	// The pages of acme and its project (the People API reads the same
	// levels).
	pl := &projectPageLevels{pageLevels: &pageLevels{apiLevels: fl, ownerID: "50"}}
	pl.setRepos("acme/app")
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return pl })
	app.listReposFn = func(_ context.Context, r *http.Request) ([]string, error) {
		if u := app.Auth.Current(r); u != nil {
			if _, blind := ps.blind.Load(u.Login); blind {
				return []string{}, nil
			}
		}
		return []string{"acme/app"}, nil
	}
	app.People = peopleHooked{PeopleStore: db, before: &ps.beforeMake, owned: &ps.owned, ownedReads: &ps.ownedReads}
	app.Router = nil // the Agents page shows its People section without a plan to read
	app.Settings = &settings.Store{Base: app.Config}
	site := httptest.NewUnstartedServer(nil)
	a, err := auth.New(auth.Config{ClientID: "cid", ClientSecret: "sec", PublicURL: "http://" + site.Listener.Addr().String(),
		GitHubURL: gh.URL, APIURL: gh.URL, HTTP: gh.Client()})
	if err != nil {
		t.Fatal(err)
	}
	sealer, _ := secret.NewSealer(testKey)
	a.UseDatabase(func() auth.Backend { return db }, sealer)
	app.Auth = a
	for _, f := range prep {
		f(app)
	}
	mountApp(t, site, app)
	site.Start()
	t.Cleanup(site.Close)
	ps.site = site
	for _, login := range []string{"owner", "ana", "bob", "cat"} {
		ps.browsers[login] = ps.signIn(login)
	}
	return ps
}

// signIn signs login in from a new browser.
func (ps *peopleSite) signIn(login string) *http.Client {
	ps.t.Helper()
	c := noFollowT(ps.t)
	resp, err := c.Get(ps.site.URL + "/login/github?next=" + url.QueryEscape("/account"))
	if err != nil {
		ps.t.Fatal(err)
	}
	resp.Body.Close()
	loc, _ := url.Parse(resp.Header.Get("Location"))
	resp, err = c.Get(ps.site.URL + "/auth/callback?code=c-" + login + "&state=" + loc.Query().Get("state"))
	if err != nil {
		ps.t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusFound {
		ps.t.Fatalf("sign-in as %s: %d", login, resp.StatusCode)
	}
	return c
}

// call sends one request from login's browser ("" for none) to the
// site, same-origin, and decodes the JSON answer. prep changes the request
// before it is sent.
func (ps *peopleSite) call(login, method, path, body string, prep ...func(*http.Request)) (int, map[string]any) {
	ps.t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	r, err := http.NewRequest(method, ps.site.URL+path, rd)
	if err != nil {
		ps.t.Fatal(err)
	}
	r.Header.Set("Origin", ps.site.URL)
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	for _, p := range prep {
		p(r)
	}
	c := noFollowT(ps.t)
	if login != "" {
		c = ps.browsers[login]
	}
	resp, err := c.Do(r)
	if err != nil {
		ps.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	out := map[string]any{}
	if err := json.Unmarshal(raw, &out); err != nil {
		ps.t.Fatalf("%s %s as %q: %d, not JSON: %s", method, path, login, resp.StatusCode, raw)
	}
	return resp.StatusCode, out
}

// person is login's entry in the level's list of people (nil when none).
func (ps *peopleSite) person(q, login string) map[string]any {
	ps.t.Helper()
	as := ps.listAs
	if as == "" {
		as = "owner"
	}
	code, out := ps.call(as, http.MethodGet, "/api/v1/levels/people?"+q, "")
	if code != http.StatusOK {
		ps.t.Fatalf("list: %d %v", code, out)
	}
	list, _ := out["people"].([]any)
	for _, x := range list {
		if m, _ := x.(map[string]any); m["name"] == login {
			return m
		}
	}
	return nil
}

const (
	peopleOrg    = "org=acme"
	askAdmins    = "Only an Admin or Owner of acme can give or remove the Member and Viewer roles. Ask an Admin or Owner of acme: ana or the owners of acme on GitHub."
	askAdminsDan = "Only an Admin or Owner of acme can give or remove the Member and Viewer roles. Ask an Admin or Owner of acme: ana, dan or the owners of acme on GitHub."
	askAdminsAll = "Only an Admin or Owner of acme can give or remove the Member and Viewer roles. Ask an Admin or Owner of acme: ana, cat, dan or the owners of acme on GitHub."
	askOwners    = "Only an Owner of acme can give or remove the Admin and Owner roles. Ask an Owner of acme: the owners of acme on GitHub."
	askOwnersDan = "Only an Owner of acme can give or remove the Admin and Owner roles. Ask an Owner of acme: dan or the owners of acme on GitHub."
)

// Each People route works for the role that may use it and is refused,
// saying who can, for the others: the code host's owners are Owners; an
// Admin by grant gives and removes Member and Viewer only, and can't touch
// an Owner's grant; a Member or Viewer can't change anything. A login that
// never signed in gets the grant under its own account, which its first
// sign-in then finds (#4364).
func TestPeopleWhoMayDoWhat(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	project := "project=" + apiProjectID
	grant := func(login, role string) string { return fmt.Sprintf(`{"login":%q,"role":%q}`, login, role) }

	steps := []struct {
		name, as, method, path, body string
		code                         int
		detail                       string
	}{
		{"owner gives ana Admin", "owner", "POST", "/api/v1/levels/people?" + peopleOrg, grant("ana", "admin"), 200, ""},
		{"owner gives bob Member", "owner", "POST", "/api/v1/levels/people?" + peopleOrg, grant("bob", "member"), 200, ""},
		{"an Admin gives Viewer", "ana", "POST", "/api/v1/levels/people?" + peopleOrg, grant("cat", "viewer"), 200, ""},
		{"an Admin can't give Admin", "ana", "POST", "/api/v1/levels/people?" + peopleOrg, grant("cat", "admin"), 403, askOwners},
		{"a Member can't give a role", "bob", "POST", "/api/v1/levels/people?" + peopleOrg, grant("cat", "member"), 403, askAdmins},
		{"a Viewer can't give a role", "cat", "POST", "/api/v1/levels/people?" + peopleOrg, grant("dan", "viewer"), 403, askAdmins},
		{"owner gives dan, never signed in, Owner", "owner", "POST", "/api/v1/levels/people?" + peopleOrg, grant("dan", "owner"), 200, ""},
		{"an Admin can't lower an Owner", "ana", "POST", "/api/v1/levels/people?" + peopleOrg, grant("dan", "viewer"), 403, askOwnersDan},
		{"a login nobody has", "owner", "POST", "/api/v1/levels/people?" + peopleOrg, grant("ghost", "member"), 422, "GitHub has no account ghost. Check the login and try again."},
		{"a role that isn't one", "owner", "POST", "/api/v1/levels/people?" + peopleOrg, grant("cat", "boss"), 422, peopleRoleText},
		{"a repository isn't a level for roles", "owner", "POST", "/api/v1/levels/people?repo=acme/app", grant("cat", "member"), 400, peopleLevelText},
		{"a project takes no role (#808)", "owner", "POST", "/api/v1/levels/people?" + project, grant("cat", "viewer"), 410, store.ErrProjectNoRoles.Error()},
		{"nor lists one", "owner", "GET", "/api/v1/levels/people?" + project, "", 410, store.ErrProjectNoRoles.Error()},
		{"nor an invite", "owner", "POST", "/api/v1/levels/people/invites?" + project, `{"role":"viewer"}`, 410, store.ErrProjectNoRoles.Error()},
		{"an Admin makes a Member link", "ana", "POST", "/api/v1/levels/people/invites?" + peopleOrg, `{"role":"member"}`, 201, ""},
		{"an Admin can't make an Admin link", "ana", "POST", "/api/v1/levels/people/invites?" + peopleOrg, `{"role":"admin"}`, 403, askOwnersDan},
		{"a Member can't make a link", "bob", "POST", "/api/v1/levels/people/invites?" + peopleOrg, `{}`, 403, askAdminsDan},
		{"nobody makes an Owner link", "owner", "POST", "/api/v1/levels/people/invites?" + peopleOrg, `{"role":"owner"}`, 422, "An invite link gives viewer, member or admin. Give Owner to a named login instead."},
	}
	for _, st := range steps {
		code, out := ps.call(st.as, st.method, st.path, st.body)
		if code != st.code || (st.detail != "" && out["detail"] != st.detail) {
			t.Errorf("%s: %d %v; want %d %q", st.name, code, out, st.code, st.detail)
		}
	}

	// dan's grant is under an account of their own, which their first
	// sign-in finds: they are an Owner by grant from then on.
	dan := ps.person(peopleOrg, "dan")
	if dan == nil || dan["role"] != "owner" || dan["why"] != "granted by owner" {
		t.Fatalf("dan: %v", dan)
	}
	ps.browsers["dan"] = ps.signIn("dan")
	code, out := ps.call("dan", http.MethodGet, "/api/v1/levels/people?"+peopleOrg, "")
	you, _ := out["you"].(map[string]any)
	if code != 200 || you["role"] != "owner" || you["from"] != "grant" {
		t.Fatalf("dan signed in: %d %v", code, out)
	}
	if code, out := ps.call("dan", "POST", "/api/v1/levels/people?"+peopleOrg, grant("cat", "admin")); code != 200 || out["was"] != "viewer" {
		t.Fatalf("an Owner by grant gives Admin: %d %v", code, out)
	}

	// Removing: a Member can't; an Admin can't remove an Owner's grant but
	// can a Member's; a grant that isn't there is said so.
	bob, _ := ps.person(peopleOrg, "bob")["account"].(string)
	danID, _ := dan["account"].(string)
	for _, st := range []struct {
		name, as, account string
		code              int
		detail            string
	}{
		{"a Member can't remove", "bob", bob, 403, askAdminsAll},
		{"an Admin can't remove an Owner", "ana", danID, 403, askOwnersDan},
		{"an Admin removes a Member", "ana", bob, 200, ""},
		{"nothing left to remove", "ana", bob, 404, peopleNoGrantText},
		{"not an account", "ana", "bob", 400, peopleAccountText},
	} {
		code, out := ps.call(st.as, http.MethodDelete, "/api/v1/levels/people?"+peopleOrg+"&account="+st.account, "")
		if code != st.code || (st.detail != "" && out["detail"] != st.detail) {
			t.Errorf("%s: %d %v; want %d %q", st.name, code, out, st.code, st.detail)
		}
	}
	if ps.person(peopleOrg, "bob") != nil || ps.person(peopleOrg, "dan") == nil {
		t.Fatal("after removing: bob should be gone and dan kept")
	}
}

// When the code host can't say who owns the organization, a grant that
// allows a change still does, and nothing else is allowed (fail closed).
func TestPeopleWhenTheCodeHostCantAnswer(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	if code, out := ps.call("owner", "POST", "/api/v1/levels/people?"+peopleOrg, `{"login":"ana","role":"admin"}`); code != 200 {
		t.Fatalf("give ana Admin: %d %v", code, out)
	}
	ps.noMembers.Store(true)
	ps.listAs = "ana"
	if code, out := ps.call("ana", "POST", "/api/v1/levels/people?"+peopleOrg, `{"login":"cat","role":"viewer"}`); code != 200 {
		t.Errorf("an Admin by grant gives Viewer: %d %v", code, out)
	}
	if code, out := ps.call("ana", http.MethodGet, "/api/v1/levels/people?"+peopleOrg, ""); code != 200 || fmt.Sprint(out["you"]) != "map[can_give:[viewer member] can_invite:[viewer member] from:grant role:admin]" {
		t.Errorf("ana's list: %d %v", code, out)
	}
	code, out := ps.call("owner", "POST", "/api/v1/levels/people?"+peopleOrg, `{"login":"bob","role":"admin"}`)
	if code == 200 || ps.person(peopleOrg, "bob") != nil {
		t.Errorf("the code host's owner, unconfirmed, gave a role: %d %v", code, out)
	}
	code, out = ps.call("ana", "POST", "/api/v1/levels/people?"+peopleOrg, `{"login":"bob","role":"admin"}`)
	if code == 200 || ps.person(peopleOrg, "bob") != nil {
		t.Errorf("an Admin by grant gave Admin while the code host can't answer: %d %v", code, out)
	}
}

// The list says who has which role and why, and your own; open invite
// links show only to those who may give roles, and never carry a token.
func TestPeopleList(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	for _, b := range []string{`{"login":"ana","role":"admin"}`, `{"login":"bob"}`} {
		if code, out := ps.call("owner", "POST", "/api/v1/levels/people?"+peopleOrg, b); code != 200 {
			t.Fatalf("give %s: %d %v", b, code, out)
		}
	}
	if code, out := ps.call("ana", "POST", "/api/v1/levels/people/invites?"+peopleOrg, `{}`); code != 201 {
		t.Fatalf("invite: %d %v", code, out)
	}
	code, out := ps.call("owner", http.MethodGet, "/api/v1/levels/people?"+peopleOrg, "")
	if code != 200 {
		t.Fatalf("list: %d %v", code, out)
	}
	you, _ := out["you"].(map[string]any)
	if you["role"] != "owner" || you["from"] != "code_host" || fmt.Sprint(you["can_give"]) != "[viewer member admin owner]" ||
		fmt.Sprint(you["can_invite"]) != "[viewer member admin]" {
		t.Errorf("owner's own role: %v", you)
	}
	ch, _ := out["code_host"].(map[string]any)
	if ch["who"] != "The owners of acme on GitHub" || ch["change"] != "Change on GitHub" {
		t.Errorf("code host role: %v", ch)
	}
	bob := ps.person(peopleOrg, "bob")
	if bob == nil || bob["role"] != "member" || bob["why"] != "granted by owner" || bob["by"] != "owner" {
		t.Errorf("bob (role left out: Member): %v", bob)
	}
	invites, _ := out["invites"].([]any)
	if len(invites) != 1 {
		t.Fatalf("invites: %v", out["invites"])
	}
	inv, _ := invites[0].(map[string]any)
	if inv["role"] != "member" || inv["by"] != "ana" || strings.Contains(fmt.Sprint(out), "mpi_") {
		t.Errorf("invite listed: %v", inv)
	}

	code, out = ps.call("bob", http.MethodGet, "/api/v1/levels/people?"+peopleOrg, "")
	you, _ = out["you"].(map[string]any)
	if code != 200 || you["role"] != "member" || you["from"] != "grant" || fmt.Sprint(you["can_give"]) != "[]" {
		t.Errorf("bob's own role: %d %v", code, out)
	}
	if _, there := out["invites"]; there {
		t.Errorf("a Member sees the invite links: %v", out["invites"])
	}
	code, out = ps.call("cat", http.MethodGet, "/api/v1/levels/people?"+peopleOrg, "")
	you, _ = out["you"].(map[string]any)
	if code != 200 || you["role"] != "" || you["from"] != "" {
		t.Errorf("cat, with no role at acme: %d %v", code, out)
	}
}

// An invite link is returned once, works once (for the first person who
// accepts it), and can be withdrawn by an Admin; each step, and each
// grant, is in the audit log.
func TestPeopleInvitesAndAudit(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	if code, out := ps.call("owner", "POST", "/api/v1/levels/people?"+peopleOrg, `{"login":"ana","role":"admin"}`); code != 200 {
		t.Fatalf("give ana Admin: %d %v", code, out)
	}
	code, out := ps.call("owner", "POST", "/api/v1/levels/people/invites?"+peopleOrg, `{"role":"admin"}`)
	link, _ := out["link"].(string)
	prefix := ps.site.URL + invitePath + "#mpi_"
	if code != 201 || !strings.HasPrefix(link, prefix) {
		t.Fatalf("make: %d %v", code, out)
	}
	token := strings.TrimPrefix(link, ps.site.URL+invitePath+"#")
	accept := `{"token":"` + token + `"}`

	code, out = ps.call("bob", "POST", "/api/v1/invites/accept", accept)
	lvl, _ := out["level"].(map[string]any)
	if code != 200 || out["role"] != "admin" || lvl["level"] != "org" || lvl["id"] != apiOrg.ID {
		t.Fatalf("bob accepts: %d %v", code, out)
	}
	if code, out := ps.call("cat", "POST", "/api/v1/invites/accept", accept); code != http.StatusGone || out["detail"] != store.ErrInviteUsed.Error() {
		t.Fatalf("cat accepts the same link: %d %v", code, out)
	}
	if code, out := ps.call("cat", "POST", "/api/v1/invites/accept", `{"token":"mpi_nothing"}`); code != http.StatusNotFound || out["detail"] != store.ErrInviteUnknown.Error() {
		t.Fatalf("a link nobody made: %d %v", code, out)
	}
	if p := ps.person(peopleOrg, "bob"); p == nil || p["role"] != "admin" {
		t.Fatalf("bob after accepting: %v", p)
	}

	// Withdrawing: a Viewer can't; an Admin can; then it can't be accepted.
	code, out = ps.call("ana", "POST", "/api/v1/levels/people/invites?"+peopleOrg, `{"role":"viewer"}`)
	inv, _ := out["invite"].(map[string]any)
	id := fmt.Sprint(inv["id"])
	second := strings.TrimPrefix(fmt.Sprint(out["link"]), ps.site.URL+invitePath+"#")
	if code != 201 {
		t.Fatalf("second invite: %d %v", code, out)
	}
	if code, out := ps.call("cat", http.MethodDelete, "/api/v1/levels/people/invites/"+id+"?"+peopleOrg, ""); code != 403 {
		t.Fatalf("cat withdraws: %d %v", code, out)
	}
	if code, out := ps.call("ana", http.MethodDelete, "/api/v1/levels/people/invites/"+id+"?"+peopleOrg, ""); code != 200 || out["withdrawn"] != true {
		t.Fatalf("ana withdraws: %d %v", code, out)
	}
	if code, out := ps.call("ana", http.MethodDelete, "/api/v1/levels/people/invites/"+id+"?"+peopleOrg, ""); code != 404 || out["detail"] != peopleNoInviteText {
		t.Fatalf("withdraw again: %d %v", code, out)
	}
	if code, out := ps.call("cat", "POST", "/api/v1/invites/accept", `{"token":"`+second+`"}`); code != http.StatusGone || out["detail"] != store.ErrInviteWithdrawn.Error() {
		t.Fatalf("accept a withdrawn link: %d %v", code, out)
	}
	bobID, _ := ps.person(peopleOrg, "bob")["account"].(string)
	if code, out := ps.call("owner", http.MethodDelete, "/api/v1/levels/people?"+peopleOrg+"&account="+bobID, ""); code != 200 {
		t.Fatalf("remove bob: %d %v", code, out)
	}

	list, err := ps.db.AuditFor(context.Background(), levels.Ref{Kind: levels.Org, ID: apiOrg.ID}, 0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, a := range list {
		got = append(got, a.What+" by "+a.By.Login)
	}
	want := []string{"role removed by owner", "invite withdrawn by ana", "invite made by ana", "invite accepted by bob",
		"invite made by owner", "role given by owner"}
	if strings.Join(got, ", ") != strings.Join(want, ", ") {
		t.Fatalf("audit: %v\nwant %v", got, want)
	}
}

// The preview names what an open invite link gives before Join: the
// level, the role and how many repositories its role shows. It changes
// nothing (the link still works once), needs the token, and a link that
// isn't open is refused in the same words as accepting it (#4615).
func TestPeopleInvitePreview(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	ctx := context.Background()
	// Before Mergepace knows the organization's name, its repositories
	// can't be counted, so no number shows.
	code, out := ps.call("owner", "POST", "/api/v1/levels/people/invites?"+peopleOrg, `{"role":"viewer"}`)
	if code != 201 {
		t.Fatalf("make: %d %v", code, out)
	}
	unnamed := strings.TrimPrefix(fmt.Sprint(out["link"]), ps.site.URL+invitePath+"#")
	code, out = ps.call("cat", "POST", "/api/v1/invites/preview", `{"token":"`+unnamed+`"}`)
	if _, has := out["repos"]; code != 200 || has || out["join"] != "Join this workspace as Viewer" ||
		out["sees"] != "You'll see settings, stats and task titles of its repositories." {
		t.Fatalf("preview without the name: %d %v", code, out)
	}
	if _, err := ps.db.RenameHostOrg(ctx, "github.com", "50", "", "acme"); err != nil {
		t.Fatal(err)
	}
	for _, repo := range []string{"acme/app", "acme/api", "acme/web"} {
		if _, err := ps.db.TakeOnRepo(ctx, repo, time.Now(), false); err != nil {
			t.Fatal(err)
		}
	}
	code, out = ps.call("owner", "POST", "/api/v1/levels/people/invites?"+peopleOrg, `{"role":"member"}`)
	if code != 201 {
		t.Fatalf("make: %d %v", code, out)
	}
	token := strings.TrimPrefix(fmt.Sprint(out["link"]), ps.site.URL+invitePath+"#")
	body := `{"token":"` + token + `"}`

	for range 2 {
		code, out = ps.call("cat", "POST", "/api/v1/invites/preview", body)
		lvl, _ := out["level"].(map[string]any)
		if code != 200 || out["role"] != "member" || out["repos"] != float64(3) || lvl["level"] != "org" || lvl["id"] != workspaceIDOf(t, ps.db) ||
			out["join"] != "Join acme as Member" || out["sees"] != "You'll see settings, stats and task titles of 3 repositories." {
			t.Fatalf("preview: %d %v", code, out)
		}
	}
	if grants, err := ps.db.LevelGrants(ctx, levels.Org, apiOrg.ID); err != nil || len(grants) != 0 {
		t.Fatalf("a preview gave a role: %v %v", grants, err)
	}
	if code, out := ps.call("cat", "POST", "/api/v1/invites/preview", `{}`); code != http.StatusBadRequest || out["detail"] != peopleTokenText {
		t.Fatalf("no token: %d %v", code, out)
	}
	if code, out := ps.call("cat", "POST", "/api/v1/invites/preview", `{"token":"mpi_nothing"}`); code != http.StatusNotFound || out["detail"] != store.ErrInviteUnknown.Error() {
		t.Fatalf("a link nobody made: %d %v", code, out)
	}
	if code, out := ps.call("cat", "POST", "/api/v1/invites/accept", body); code != 200 || out["role"] != "member" {
		t.Fatalf("accept after the preview: %d %v", code, out)
	}
	if code, out := ps.call("bob", "POST", "/api/v1/invites/preview", body); code != http.StatusGone || out["detail"] != store.ErrInviteUsed.Error() {
		t.Fatalf("preview a used link: %d %v", code, out)
	}
}

// No write route takes an agent key, the shared token or a connector
// session (all sent as a bearer token), nor a form from another site or
// a browser that isn't signed in; nothing changes.
func TestPeopleOnlyFromAPersonsSignIn(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	routes := []struct{ method, path, body string }{
		{"GET", "/api/v1/levels/people?" + peopleOrg, ""},
		{"POST", "/api/v1/levels/people?" + peopleOrg, `{"login":"cat","role":"member"}`},
		{"DELETE", "/api/v1/levels/people?" + peopleOrg + "&account=1", ""},
		{"POST", "/api/v1/levels/people/invites?" + peopleOrg, `{"role":"member"}`},
		{"DELETE", "/api/v1/levels/people/invites/1?" + peopleOrg, ""},
		{"POST", "/api/v1/invites/preview", `{"token":"mpi_x"}`},
		{"POST", "/api/v1/invites/accept", `{"token":"mpi_x"}`},
	}
	for _, rt := range routes {
		for _, token := range []string{"shared-token", "mpt_abc", "mpc_connector"} {
			code, out := ps.call("owner", rt.method, rt.path, rt.body, func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token) })
			if code != http.StatusForbidden || out["detail"] != peopleAgentsText {
				t.Errorf("%s %s with %s: %d %v", rt.method, rt.path, token, code, out)
			}
		}
		if code, out := ps.call("", rt.method, rt.path, rt.body); code != http.StatusUnauthorized {
			t.Errorf("%s %s not signed in: %d %v", rt.method, rt.path, code, out)
		}
	}
	// A change sent from another site is refused before anything else.
	r, _ := http.NewRequest("POST", ps.site.URL+"/api/v1/levels/people?"+peopleOrg, strings.NewReader(`{"login":"cat"}`))
	r.Header.Set("Origin", "https://evil.example")
	resp, err := ps.browsers["owner"].Do(r)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("another site's form: %d", resp.StatusCode)
	}
	grants, err := ps.db.LevelGrants(context.Background(), levels.Org, apiOrg.ID)
	if err != nil || len(grants) != 0 {
		t.Fatalf("refused calls changed grants: %v %v", grants, err)
	}
	if list, _ := ps.db.AuditFor(context.Background(), levels.Ref{Kind: levels.Org, ID: apiOrg.ID}, 0); len(list) != 0 {
		t.Fatalf("refused calls were audited: %v", list)
	}
}

// Without a database, or without sign-in with GitHub, the People API says
// what's needed.
func TestPeopleNeeds(t *testing.T) {
	t.Parallel()
	app := &Server{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: time.Now}
	mux := http.NewServeMux()
	app.peopleRoutes(mux)
	code, out, _ := levelsCall(t, mux, http.MethodGet, "/api/v1/levels/people?org=acme", "")
	if code != http.StatusServiceUnavailable || out["detail"] != peopleNoSignInText {
		t.Errorf("no sign-in: %d %v", code, out)
	}
	_, _, signin := signinApp(t)
	app.Auth = signin.Auth
	code, out, _ = levelsCall(t, mux, http.MethodGet, "/api/v1/levels/people?org=acme", "")
	if code != http.StatusServiceUnavailable || out["detail"] != peopleNoDBText {
		t.Errorf("no database: %d %v", code, out)
	}
}

// Make an invite link from a person whose account is deleted after the
// request was signed in, before the link is saved, is refused: no link,
// none saved, and the answer says the account is gone and to sign in
// again (#4772).
func TestPeopleInviteMakerDeletedMeanwhile(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	ctx := context.Background()
	deleted := func() {
		if _, err := ps.db.DeleteAccount(ctx, store.Account{ID: peopleUsers["owner"], Login: "owner"}); err != nil {
			t.Error(err)
		}
	}
	ps.beforeMake.Store(&deleted)
	code, out := ps.call("owner", "POST", "/api/v1/levels/people/invites?"+peopleOrg, `{"role":"member"}`)
	if code != http.StatusUnauthorized || out["detail"] != store.ErrInviteMakerGone.Error() || out["link"] != nil {
		t.Errorf("make: %d %v, want 401 saying the account is gone", code, out)
	}
	if list, err := ps.db.OpenInvites(ctx, levels.Org, apiOrg.ID, time.Now()); err != nil || len(list) != 0 {
		t.Errorf("open invites: %v %v, want none", list, err)
	}
}

// What a person owns here: their launchers, keys and connections at this
// level and its repositories, counted and listed; others' and other levels'
// aren't; a list that hit its cap says how many more; no secret or key
// shows; one OwnedBy per person; and who can see the list is who can see
// the people.
func TestPeopleOwns(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	for _, b := range []string{`{"login":"bob"}`, `{"login":"ana","role":"viewer"}`} {
		if code, out := ps.call("owner", "POST", "/api/v1/levels/people?"+peopleOrg, b); code != 200 {
			t.Fatalf("give %s: %d %v", b, code, out)
		}
	}
	bob := ps.person(peopleOrg, "bob")
	id, _ := strconv.ParseInt(bob["account"].(string), 10, 64)
	now := time.Now().UTC()
	ps.owned.Store(id, store.Owned{
		Launchers: []launcher.Launcher{
			{ID: "l-org", Level: launcher.LevelOrg, LevelKey: "github.com:50", Repo: "acme", Kind: "webhook", Role: launcher.RoleBuilder, Sealed: []byte("sealed-secret")},
			{ID: "l-other-org", Level: launcher.LevelOrg, LevelKey: "github.com:99", Repo: "zed", Kind: "webhook", Role: launcher.RoleBuilder},
			{ID: "l-shared", Level: launcher.LevelShared, LevelKey: "github.com:50", Repo: "acme", Kind: "claudecode", Role: launcher.RoleReviewer},
			{ID: "l-app", Level: launcher.LevelRepo, Repo: "acme/app", Kind: "webhook", Role: launcher.RoleBuilder, Roles: []launcher.Role{launcher.RoleBuilder, launcher.RoleReviewer}},
			{ID: "l-web", Level: launcher.LevelRepo, Repo: "acme/web", Kind: "webhook", Role: launcher.RoleBuilder},
			{ID: "l-zed", Level: launcher.LevelRepo, Repo: "zed/app", Kind: "webhook", Role: launcher.RoleBuilder},
		},
		LaunchersTotal: 6,
		Keys: []store.OwnedKey{
			{ID: "n-1", Repo: "acme/app", Name: "ci", Made: now},
			{ID: "n-2", Repo: "acme/web", Made: now, RepoOwned: true},
			{ID: "n-3", Repo: "zed/app", Made: now},
		},
		KeysTotal: 250,
		Connections: []store.OwnedConnection{
			{ID: "c-org", Level: "org", LevelID: "github.com:50", Integration: "linear"},
			{ID: "c-project", Level: "project", LevelID: apiProjectID, Integration: "jira"},
			{ID: "c-other", Level: "org", LevelID: "github.com:99", Integration: "linear"},
			{ID: "c-app", Level: "repo", LevelID: "k", Integration: "linear", Repo: "acme/app"},
			{ID: "c-zed", Level: "repo", LevelID: "z", Integration: "linear", Repo: "zed/app"},
		},
		ConnectionsTotal: 5,
	})
	ids := func(q string, list string) string {
		var out []string
		o, _ := ps.person(q, "bob")["owns"].(map[string]any)
		for _, x := range o[list].([]any) {
			out = append(out, x.(map[string]any)["id"].(string))
		}
		return strings.Join(out, ",")
	}
	reads := ps.ownedReads.Load()
	// A launcher shared by repositories (once a project's, #806) is
	// listed on its organization.
	if got := ids(peopleOrg, "launchers"); got != "l-org,l-shared,l-app,l-web" {
		t.Errorf("org launchers: %s", got)
	}
	if got := ids(peopleOrg, "keys"); got != "n-1,n-2" {
		t.Errorf("org keys: %s", got)
	}
	if got := ids(peopleOrg, "connections"); got != "c-org,c-app" {
		t.Errorf("org connections: %s", got)
	}
	// Two people with roles: one OwnedBy each, not one per item.
	if n := ps.ownedReads.Load() - reads; n != 3*2 { // three lists by person() above, two people each
		t.Errorf("OwnedBy reads: %d, want 6 (2 people × 3 views)", n)
	}
	o, _ := ps.person(peopleOrg, "bob")["owns"].(map[string]any)
	if o["keys_more"] != float64(247) || o["launchers_more"] != nil {
		t.Errorf("caps: keys_more %v, launchers_more %v", o["keys_more"], o["launchers_more"])
	}
	// Nothing secret in the answer; others own nothing.
	_, raw := ps.call("owner", http.MethodGet, "/api/v1/levels/people?"+peopleOrg, "")
	if s := fmt.Sprint(raw); strings.Contains(s, "sealed-secret") {
		t.Errorf("a secret in the answer: %s", s)
	}
	if ana, _ := ps.person(peopleOrg, "ana")["owns"].(map[string]any); len(ana["launchers"].([]any)) != 0 {
		t.Errorf("ana's: %v", ana)
	}
	// A Viewer sees it too; an agent key never gets here (it is refused
	// like the rest of the People API).
	ps.listAs = "ana"
	if got := ids(peopleOrg, "keys"); got != "n-1,n-2" {
		t.Errorf("a Viewer's list of keys: %s", got)
	}
	if code, _ := ps.call("", http.MethodGet, "/api/v1/levels/people?"+peopleOrg, ""); code == 200 {
		t.Errorf("signed out: %d", code)
	}
}

// accountGrantsOf answers grants for account only, and counts its reads.
type accountGrantsOf struct {
	PeopleStore
	account int64
	grants  []store.Grant
	reads   *int
}

func (a accountGrantsOf) AccountGrants(_ context.Context, account int64, _ []levels.Ref) ([]store.Grant, error) {
	*a.reads++
	if account != a.account {
		return nil, nil
	}
	return a.grants, nil
}

// A session signed in only with its company counts its account's grants
// at that organization (by its Mergepace account, #5171), not at another
// organization, and has no code host role, so actions only a code host
// role allows stay refused. A GitHub session's grants count as before.
func TestCompanyOnlySessionGrants(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	acme, beta := access.Org("gh:50", "acme"), access.Org("gh:60", "beta")
	reads := 0
	db := accountGrantsOf{account: 42, reads: &reads, grants: []store.Grant{
		{Level: levels.Org, LevelID: "gh:50", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantAdmin},
		{Level: levels.Org, LevelID: "gh:60", GranteeKind: store.GranteeAccount, Grantee: "42", Role: store.GrantOwner},
	}}
	company := &auth.User{AccountID: 42, Session: &access.Session{SignIns: []access.SignIn{{Provider: "p-acme", Org: acme, Tenant: "t1"}}}}
	caller := peopleCaller{u: company, db: db}
	check := access.Checker{Roles: codeHostRoles{}, Grants: accountGrants{db: db, u: company}}
	for _, a := range []access.Action{access.See, access.GrantMembers, access.TightenSettings} {
		if ok, why := check.Can(ctx, caller.who(), a, acme); !ok || why.Grant != access.Admin {
			t.Errorf("%v at acme: %v %+v", a, ok, why)
		}
	}
	if ok, _ := check.Can(ctx, caller.who(), access.See, beta); ok {
		t.Error("a grant at another organization counted for a company sign-in at acme")
	}
	for _, a := range []access.Action{access.EditSettings, access.Work} {
		if ok, why := check.Can(ctx, caller.who(), a, acme); ok || !why.SignIn.CodeHost {
			t.Errorf("%v (code host only) for a company sign-in: %v %+v", a, ok, why)
		}
	}

	// Someone else's account never reads these grants.
	reads = 0
	other := access.Who{Account: 7, Via: access.ViaWeb, Session: company.Session}
	if got, err := (accountGrants{db: db, u: company}).Granted(ctx, other, []access.Level{acme}, true); err != nil || len(got) != 0 || reads != 0 {
		t.Fatalf("another account's call: %v %v, %d reads", got, err, reads)
	}

	// A GitHub session: unchanged.
	gh := &auth.User{Login: "ana", ID: 1, AccountID: 42, Session: &access.Session{CodeHost: true}}
	ghCheck := access.Checker{Roles: fixedRole(access.None), Grants: accountGrants{db: db, u: gh}}
	if ok, why := ghCheck.Can(ctx, peopleCaller{u: gh, db: db}.who(), access.See, beta); !ok || why.Grant != access.Owner {
		t.Fatalf("a GitHub session's grant at beta: %v %+v", ok, why)
	}
}

// fixedRole is a code host role source that answers role everywhere.
type fixedRole access.Role

func (f fixedRole) Role(context.Context, access.Who, access.Level, bool) (access.Role, error) {
	return access.Role(f), nil
}

// inviteOutbox is a mail server for the tests: it keeps each message, and
// refuses addresses at refused.example.
type inviteOutbox struct {
	notifier.Notifier
	mu   sync.Mutex
	sent map[string]notifier.Message
}

func (o *inviteOutbox) On() bool { return true }

func (o *inviteOutbox) Send(_ context.Context, to string, m notifier.Message) error {
	if strings.HasSuffix(to, "@refused.example") {
		return errors.New("the mail server refused the recipient")
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	o.sent[to] = m
	return nil
}

func (o *inviteOutbox) to(address string) (notifier.Message, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	m, ok := o.sent[address]
	return m, ok
}

// withOutbox gives a peopleSite an email notifier, and writes its log to
// log.
func withOutbox(o *inviteOutbox, log io.Writer) func(*Server) {
	return func(app *Server) {
		app.AlertEmail = &AlertEmail{Notifier: o}
		app.Launch.Sealer, _ = secret.NewSealer(testKey)
		app.Log = slog.New(slog.NewTextHandler(log, nil))
	}
}

// An invite by email is the invite link, sent: each address gets its own
// link, which works once and gives the role; the answer never has a link,
// the log never an address, and the address is gone once the invite is
// used. One that couldn't be sent is withdrawn (#655).
func TestInviteByEmail(t *testing.T) {
	t.Parallel()
	o, log := &inviteOutbox{sent: map[string]notifier.Message{}}, &lockedLog{}
	ps := newPeopleSite(t, withOutbox(o, log))
	const invites = "/api/v1/levels/people/invites?" + peopleOrg
	open := func() (emails []string) {
		_, list := ps.call("owner", "GET", "/api/v1/levels/people?"+peopleOrg, "")
		if list["can_email"] != true {
			t.Fatalf("can_email: %v", list["can_email"])
		}
		for _, x := range list["invites"].([]any) {
			e, _ := x.(map[string]any)["email"].(string)
			emails = append(emails, e)
		}
		return emails
	}

	code, out := ps.call("owner", "POST", invites, `{"role":"viewer","emails":["cat@example.com","x@refused.example","Cat@example.com"]}`)
	if code != http.StatusCreated || fmt.Sprint(out["sent"], out["failed"]) != "[cat@example.com] [x@refused.example]" {
		t.Fatalf("send: %d %v", code, out)
	}
	if out["link"] != nil || strings.Contains(fmt.Sprint(out), "mpi_") {
		t.Errorf("the answer has a link: %v", out)
	}
	if got := open(); fmt.Sprint(got) != "[cat@example.com]" {
		t.Errorf("open: %v, want only the one that was sent", got)
	}
	m, _ := o.to("cat@example.com")
	mustHave(t, "email", m.Body, "owner invited you", `the workspace "acme"`, "Viewer role", ps.site.URL+"/invite#mpi_")

	// The same address again, or a role the person may not give.
	code, out = ps.call("owner", "POST", invites, `{"emails":["CAT@example.com"]}`)
	if code != http.StatusConflict || !strings.Contains(fmt.Sprint(out["detail"]), "already has an open invite") {
		t.Errorf("again: %d %v", code, out)
	}
	if code, _ = ps.call("cat", "POST", invites, `{"emails":["dan@example.com"]}`); code != http.StatusForbidden {
		t.Errorf("without a role: %d", code)
	}
	ps.call("owner", "POST", "/api/v1/levels/people?"+peopleOrg, `{"login":"ana","role":"admin"}`)
	if code, _ = ps.call("ana", "POST", invites, `{"role":"admin","emails":["dan@example.com"]}`); code != http.StatusForbidden {
		t.Errorf("an Admin inviting an Admin: %d", code)
	}
	if code, _ = ps.call("owner", "POST", invites, `{"role":"owner","emails":["dan@example.com"]}`); code != http.StatusUnprocessableEntity {
		t.Errorf("inviting an Owner: %d", code)
	}
	if _, sent := o.to("dan@example.com"); sent {
		t.Error("a refused invite was emailed")
	}
	for _, bad := range []string{`[]`, `["no"]`} {
		if code, _ = ps.call("owner", "POST", invites, `{"emails":`+bad+`}`); code != http.StatusUnprocessableEntity {
			t.Errorf("emails %s: %d", bad, code)
		}
	}
	if code, out = ps.call("owner", "POST", invites, `{"emails":["y@refused.example"]}`); code != http.StatusServiceUnavailable || out["detail"] != peopleNotSentText {
		t.Errorf("none could be sent: %d %v", code, out)
	}

	// The link joins; then the address is gone.
	_, token, _ := strings.Cut(m.Body, "/invite#")
	token, _, _ = strings.Cut(token, "\n")
	if code, out = ps.call("cat", "POST", "/api/v1/invites/accept", `{"token":"`+token+`"}`); code != 200 {
		t.Fatalf("accept: %d %v", code, out)
	}
	if got := open(); len(got) != 0 {
		t.Errorf("open after joining: %v", got)
	}
	for _, secret := range []string{"example.com", "refused.example", "mpi_"} {
		if log.count(secret) != 0 {
			t.Errorf("the log has %q", secret)
		}
	}
	if log.count("an invite's email wasn't sent") != 2 {
		t.Error("the log doesn't say which emails failed")
	}

	// A project takes no invite (#808): nothing is sent.
	if code, out = ps.call("owner", "POST", "/api/v1/levels/people/invites?project="+apiProjectID, `{"emails":["p@example.com"]}`); code != http.StatusGone {
		t.Fatalf("project: %d %v", code, out)
	}
	if _, sent := o.to("p@example.com"); sent {
		t.Error("an invite of a project was emailed")
	}
}

// Without an email notifier nothing about email shows, and asking for it
// is refused (#655).
func TestInviteByEmailOff(t *testing.T) {
	t.Parallel()
	ps := newPeopleSite(t)
	code, out := ps.call("owner", "POST", "/api/v1/levels/people/invites?"+peopleOrg, `{"emails":["cat@example.com"]}`)
	if code != http.StatusConflict || out["detail"] != invitemail.ErrOff.Error() {
		t.Errorf("%d %v", code, out)
	}
	_, body := ps.page("owner", "GET", "/w/acme/people?open=people", nil)
	mustHave(t, "tab", body, `id="invite"`, "Make an invite link")
	mustNot(t, "tab", body, "invite-emails", "invite-email")
}

// blockedOutbox is a mail server that answers only once release is
// closed: then it refuses addresses at refused.example.
type blockedOutbox struct {
	inviteOutbox
	release chan struct{}
}

func (o *blockedOutbox) Send(ctx context.Context, to string, m notifier.Message) error {
	<-o.release
	return o.inviteOutbox.Send(ctx, to, m)
}

// A mail server that doesn't answer never keeps the person waiting: the
// form answers that the emails are still going out, and once they are,
// the invite sent stays and the one that couldn't be sent is withdrawn
// (#729).
func TestInviteByEmailSlowMailServer(t *testing.T) {
	t.Parallel()
	o := &blockedOutbox{inviteOutbox: inviteOutbox{sent: map[string]notifier.Message{}}, release: make(chan struct{})}
	var app *Server
	ps := newPeopleSite(t, withOutbox(&o.inviteOutbox, io.Discard), func(s *Server) {
		app = s
		s.AlertEmail = &AlertEmail{Notifier: o, inviteWait: noWait}
	})
	released := false
	release := func() {
		if !released {
			released = true
			close(o.release)
		}
	}
	t.Cleanup(func() { release(); _ = app.WaitBackground(context.Background()) })

	code, out := ps.call("owner", "POST", "/api/v1/levels/people/invites?"+peopleOrg, `{"emails":["cat@example.com","x@refused.example"]}`)
	if code != http.StatusAccepted || fmt.Sprint(out["sending"]) != "[cat@example.com x@refused.example]" ||
		out["note"] != invitemail.Sending([]string{"cat@example.com", "x@refused.example"}) {
		t.Fatalf("send: %d %v", code, out)
	}
	if strings.Contains(fmt.Sprint(out), "mpi_") {
		t.Errorf("the answer has a link: %v", out)
	}
	_, body := ps.page("owner", "POST", "/w/acme/people", url.Values{"act": {"invite-email"}, "role": {"member"}, "emails": {"dan@example.com"}})
	mustHave(t, "page", body, "Sending to dan@example.com; each one that can")

	release()
	settleBackground(t, app)
	_, list := ps.call("owner", "GET", "/api/v1/levels/people?"+peopleOrg, "")
	var open []string
	for _, x := range list["invites"].([]any) {
		e, _ := x.(map[string]any)["email"].(string)
		open = append(open, e)
	}
	if sort.Strings(open); fmt.Sprint(open) != "[cat@example.com dan@example.com]" {
		t.Errorf("open after sending: %v, want the refused one withdrawn", open)
	}
}

// Two sends at once to one address make one invite (#961).
func TestInviteByEmailSameAddressAtOnce(t *testing.T) {
	t.Parallel()
	o, log := &inviteOutbox{sent: map[string]notifier.Message{}}, &lockedLog{}
	ps := newPeopleSite(t, withOutbox(o, log))
	const invites = "/api/v1/levels/people/invites?" + peopleOrg
	codes := make([]int, 4)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			codes[i], _ = ps.call("owner", "POST", invites, `{"role":"viewer","emails":["cat@example.com"]}`)
		})
	}
	wg.Wait()
	made := 0
	for _, c := range codes {
		if c == http.StatusCreated {
			made++
		} else if c != http.StatusConflict {
			t.Errorf("unexpected answer %d", c)
		}
	}
	if made != 1 {
		t.Errorf("%d sends made an invite for one address, want 1 (%v)", made, codes)
	}
}

// workspaceIDOf is the ID of the workspace acme is in.
func workspaceIDOf(t *testing.T, db *store.DB) string {
	t.Helper()
	o, ok, err := db.WorkspaceOfAccount(t.Context(), "github.com", "50")
	if err != nil || !ok {
		t.Fatalf("workspace of acme: %v, %v", ok, err)
	}
	return o.ID
}

// People lists who has access from the code host to those who may give roles:
// from what is saved, read behind the page, and again once the host says that
// someone's access changed. Someone with a role given here too is one row.
func TestPeopleFromTheCodeHost(t *testing.T) {
	t.Parallel()
	var app *Server
	ps := newPeopleSite(t, func(s *Server) {
		app = s
		s.People = s.People.(peopleHooked).PeopleStore
	})
	if _, err := ps.db.RenameHostOrg(t.Context(), "github.com", "50", "", "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := ps.db.TakeOnRepo(t.Context(), "acme/app", time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if code, out := ps.call("owner", "POST", "/api/v1/levels/people?"+peopleOrg, `{"login":"ana","role":"viewer"}`); code >= 300 {
		t.Fatalf("give ana a role: %d %v", code, out)
	}
	list := func(login string) map[string]any {
		t.Helper()
		code, out := ps.call(login, "GET", "/api/v1/levels/people?"+peopleOrg, "")
		if code != http.StatusOK {
			t.Fatalf("list as %s: %d %v", login, code, out)
		}
		app.waitBackground()
		l, _ := out["from_code_hosts"].(map[string]any)
		return l
	}
	if l := list("bob"); l != nil {
		t.Errorf("someone who may not give roles got %v", l)
	}
	if l := list("owner"); l == nil || l["reading"] != true || l["read"] != nil {
		t.Errorf("first visit: %v", l)
	}
	l := list("owner")
	if got := fmt.Sprint(l["people"]); l["reading"] != nil || got != "[map[host:github.com name:owner role:owner why:owner of acme on GitHub]]" {
		t.Errorf("second visit: %v", l)
	}
	_, page := ps.page("owner", "GET", "/w/acme/people", nil)
	mustHave(t, "page", page, "owner of acme on GitHub", "granted by owner; can write to 1 repository on GitHub", ">Member<", `id="hosts-note"`)
	// GitHub's words that someone's access changed mark that account's list.
	marks := &hostMarks{DB: ps.db}
	app.People = marks
	var p webhookPayload
	if err := json.Unmarshal([]byte(`{"action":"member_removed","organization":{"id":50,"login":"acme"}}`), &p); err != nil {
		t.Fatal(err)
	}
	app.accessEvent(t.Context(), "organization", &p)
	if want := app.GitHub.Host() + " 50"; marks.got != want {
		t.Errorf("marked %q, want %q", marks.got, want)
	}
	app.People = ps.db
	if err := ps.db.HostPeopleChanged(t.Context(), "github.com", "50", app.Now()); err != nil {
		t.Fatal(err)
	}
	if l := list("owner"); l["reading"] != true || l["people"] == nil {
		t.Errorf("after the host's event: %v", l)
	}
}

// hostMarks keeps what HostPeopleChanged was told.
type hostMarks struct {
	*store.DB
	got string
}

func (m *hostMarks) HostPeopleChanged(_ context.Context, host, ownerID string, _ time.Time) error {
	m.got = host + " " + ownerID
	return nil
}

// countingGroups counts reads of a company's groups.
type countingGroups struct {
	CompanySetupStore
	reads atomic.Int32
}

func (c *countingGroups) CompanyGroups(context.Context, string) ([]store.CompanyGroup, error) {
	c.reads.Add(1)
	return []store.CompanyGroup{{ID: "g1", Name: "Engineering"}, {ID: "g2", Name: "Payroll"}}, nil
}

// A page with many group roles reads the company's groups once per provider.
func TestPeopleReadsCompanyGroupsOncePerProvider(t *testing.T) {
	t.Parallel()
	cg := &countingGroups{}
	s := &Server{CompanySetup: cg, Log: slog.New(slog.DiscardHandler)}
	names := companyGroupNames{}
	for _, g := range []store.Grant{
		{Grantee: "g1", ProviderConfig: "p1"}, {Grantee: "g2", ProviderConfig: "p1"}, {Grantee: "g1", ProviderConfig: "p1"},
	} {
		if got := names.nameOf(t.Context(), s, g); got == "" {
			t.Errorf("no name for %s", g.Grantee)
		}
	}
	if n := cg.reads.Load(); n != 1 {
		t.Errorf("%d reads for one provider, want 1", n)
	}
	names.nameOf(t.Context(), s, store.Grant{Grantee: "g1", ProviderConfig: "p2"})
	if n := cg.reads.Load(); n != 2 {
		t.Errorf("%d reads for two providers, want 2", n)
	}
}
