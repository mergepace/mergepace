package web

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// orgsAPIStore is the settings API's store with projects and
// workspaces.
type orgsAPIStore struct {
	*fakeProjects
	*orgPageStore
	// madeErr fails WorkspacesMadeWithNoAccount (under orgPageStore.mu).
	madeErr error
}

// WorkspacesMadeWithNoAccount is the store's list (orgsMadeStore): the
// organizations madeBy made with no code account linked, by name.
func (st *orgsAPIStore) WorkspacesMadeWithNoAccount(_ context.Context, madeBy string, limit int) ([]workspaces.Workspace, error) {
	f := st.orgPageStore
	f.mu.Lock()
	defer f.mu.Unlock()
	if st.madeErr != nil {
		return nil, st.madeErr
	}
	linked := map[string]bool{}
	for _, id := range f.links {
		linked[id] = true
	}
	var out []workspaces.Workspace
	for _, o := range f.orgs {
		if madeBy != "" && o.MadeBy.ID == madeBy && !linked[o.ID] {
			out = append(out, o)
		}
	}
	slices.SortFunc(out, func(a, b workspaces.Workspace) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

// orgsAPISite is ownerLevelsApp with acme (github.com, 50) linked to
// organization FABRIKAM at /api/v1/workspaces/fabrikam, and octo an admin of acme.
func orgsAPISite(t *testing.T) (app *Server, h http.Handler, fp *fakeProjects, f *orgPageStore, answer func(login, body string, status int), signedIn func(*http.Request) *http.Request) {
	t.Helper()
	app, h, fp, f, _, answer, signedIn = orgsAPISiteStore(t)
	return app, h, fp, f, answer, signedIn
}

// orgsAPISiteStore is orgsAPISite with its store.
func orgsAPISiteStore(t *testing.T) (app *Server, h http.Handler, fp *fakeProjects, f *orgPageStore, st *orgsAPIStore, answer func(login, body string, status int), signedIn func(*http.Request) *http.Request) {
	t.Helper()
	app, h, _, answer, signedIn = ownerLevelsApp(t)
	answer("octo", acmeAdmin, http.StatusOK)
	fp = newFakeProjects()
	f = newOrgPageStore()
	f.add(workspaces.Workspace{ID: fabrikamID, Name: "FABRIKAM", Slug: "fabrikam"}, workspaces.Account{Host: "github.com", OwnerID: "50", Login: "acme"})
	st = &orgsAPIStore{fakeProjects: fp, orgPageStore: f}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return st })
	return app, h, fp, f, st, answer, signedIn
}

// The organization's list and its own answer: name, slug, linked code
// accounts and projects.
func TestOrgsAPIListAndOne(t *testing.T) {
	t.Parallel()
	_, h, _, _, _, signedIn := orgsAPISite(t)
	code, out, _ := levelsCall(t, h, http.MethodGet, "/api/v1/workspaces", "", signedIn)
	list, _ := out["orgs"].([]any)
	if code != http.StatusOK || len(list) != 1 {
		t.Fatalf("GET /api/v1/workspaces: %d %v", code, out)
	}
	if o, _ := list[0].(map[string]any); o["id"] != fabrikamID || o["name"] != "FABRIKAM" || o["slug"] != "fabrikam" || o["settings"] != "/api/v1/workspaces/fabrikam/settings/{setting}" {
		t.Errorf("listed: %v", o)
	}
	code, out, _ = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces/fabrikam", "", signedIn)
	if code != http.StatusOK || out["name"] != "FABRIKAM" || out["slug"] != "fabrikam" {
		t.Fatalf("GET /api/v1/workspaces/fabrikam: %d %v", code, out)
	}
	accounts, _ := out["code_accounts"].([]any)
	if len(accounts) != 1 {
		t.Fatalf("code accounts: %v", out["code_accounts"])
	}
	if a, _ := accounts[0].(map[string]any); a["host"] != "github.com" || a["login"] != "acme" {
		t.Errorf("code account: %v", a)
	}
	var names []string
	projects, _ := out["projects"].([]any)
	for _, p := range projects {
		m, _ := p.(map[string]any)
		names = append(names, str(m["name"])+" "+str(m["id"]))
	}
	if strings.Join(names, ", ") != "Client X "+apiProject2ID+", Mobile app "+apiProjectID {
		t.Errorf("projects: %v", names)
	}
	// Not signed in: the sign-in sentence, nothing listed.
	code, out, hd := levelsCall(t, h, http.MethodGet, "/api/v1/workspaces", "")
	problemOK(t, "list, not signed in", code, out, hd, http.StatusUnauthorized, levelSignInText)
}

// The settings routes under the organization answer as the old ?org=
// routes did: read, set, remove, lock preview, lock and restore.
func TestOrgsAPISettings(t *testing.T) {
	t.Parallel()
	_, h, fp, _, _, signedIn := orgsAPISite(t)
	const base = "/api/v1/workspaces/fabrikam/settings/label"
	code, out, _ := levelsCall(t, h, http.MethodGet, base, "", signedIn)
	lv, _ := out["level"].(map[string]any)
	if code != http.StatusOK || out["set"] != false || lv["level"] != "org" || lv["id"] != apiOrg.ID {
		t.Fatalf("GET: %d %v", code, out)
	}
	for i, v := range []string{"one", "two"} {
		if code, out, _ := levelsCall(t, h, http.MethodPut, base, putBody(t, v, float64(i)), signedIn); code != http.StatusOK {
			t.Fatalf("PUT %s: %d %v", v, code, out)
		}
	}
	if got := fp.level(apiOrg).Level.Settings[levels.Label].Value; got != "two" {
		t.Errorf("saved %v at the organization, want two", got)
	}
	code, out, _ = levelsCall(t, h, http.MethodPut, base+"/restore", `{"version": 2}`, signedIn)
	if code != http.StatusOK || out["value"] != "one" || out["version"] != float64(3) {
		t.Fatalf("restore: %d %v", code, out)
	}
	if code, out, _ = levelsCall(t, h, http.MethodDelete, base+"?version=3", "", signedIn); code != http.StatusOK {
		t.Fatalf("DELETE: %d %v", code, out)
	}
	if _, set := fp.level(apiOrg).Level.Settings[levels.Label]; set {
		t.Error("DELETE left the organization's value")
	}
	code, preview, _ := levelsCall(t, h, http.MethodPost, base+"/lock/preview", lockBody(t, "locked", nil), signedIn)
	if code != http.StatusOK {
		t.Fatalf("lock preview: %d %v", code, preview)
	}
	if code, out, _ = levelsCall(t, h, http.MethodPut, base+"/lock", lockBody(t, "locked", preview), signedIn); code != http.StatusOK {
		t.Fatalf("lock: %d %v", code, out)
	}
	if code, out, _ = levelsCall(t, h, http.MethodGet, base, "", signedIn); out["lock"] != "locked" {
		t.Fatalf("lock not kept: %d %v", code, out)
	}
	// The address names the level: a query naming another is refused.
	code, out, hd := levelsCall(t, h, http.MethodGet, base+"?repo=acme/app", "", signedIn)
	problemOK(t, "query", code, out, hd, http.StatusBadRequest, orgsQueryText)
}

// The new routes keep today's checks: tokens are refused, a member who
// isn't admin can't change, and an organization the person can't see is
// answered as one that doesn't exist.
func TestOrgsAPIAccess(t *testing.T) {
	t.Parallel()
	app, h, fp, f, _, signedIn := orgsAPISite(t)
	const base = "/api/v1/workspaces/fabrikam/settings/label"
	for _, target := range []string{"/api/v1/workspaces", "/api/v1/workspaces/fabrikam", base} {
		code, out, hd := levelsCall(t, h, http.MethodGet, target, "", bearer("shared-token"))
		problemOK(t, "token "+target, code, out, hd, http.StatusForbidden, orgsKeyText)
	}
	code, out, hd := levelsCall(t, h, http.MethodPut, base, putBody(t, "x", 0), signedIn, bearer("shared-token"))
	problemOK(t, "token change", code, out, hd, http.StatusForbidden, msgAgentsCantChangeSettings)
	// A member of acme who may only write to acme/app.
	gh := httptest.NewTLSServer(githubtest.Routes{
		"/orgs/acme/memberships/octo":                   acmeMember,
		"/repos/acme/app/collaborators/octo/permission": `{"permission":"write","user":{"login":"octo","id":1}}`,
	})
	t.Cleanup(gh.Close)
	app.GitHub = &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	code, out, hd = levelsCall(t, h, http.MethodPut, base, putBody(t, "x", 0), signedIn)
	if code != http.StatusForbidden || hd.Get("Content-Type") != "application/problem+json" {
		t.Errorf("member: %d %v, want refused", code, out)
	}
	code, out, hd = levelsCall(t, h, http.MethodPut, base, putBody(t, "x", 0))
	problemOK(t, "not signed in", code, out, hd, http.StatusUnauthorized, levelSignInText)
	if n := len(fp.savesMade()); n != 0 {
		t.Fatalf("%d saves made by refused changes", n)
	}
	// An organization with none of the person's code accounts, and one
	// that doesn't exist, answer the same.
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000b2", Name: "Other", Slug: "other"}, workspaces.Account{Host: "github.com", OwnerID: "77", Login: "beta"})
	for _, slug := range []string{"other", "nobody", "Not a slug!"} {
		for _, target := range []string{"/api/v1/workspaces/" + slug, "/api/v1/workspaces/" + slug + "/settings/label"} {
			code, out, hd := levelsCall(t, h, http.MethodGet, strings.ReplaceAll(target, " ", "%20"), "", signedIn)
			problemOK(t, target, code, out, hd, http.StatusNotFound, orgMissingText(slug))
		}
	}
	code, out, _ = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces", "", signedIn)
	if list, _ := out["orgs"].([]any); code != http.StatusOK || len(list) != 1 {
		t.Errorf("list shows an organization the person can't see: %v", out)
	}
}

// The old ?org= routes: GET answers 308 to the organization's route,
// with the rest of the query, until the window ends, then is refused;
// every change is refused naming the new route; an owner in no
// organization is told to link it first; ?repo= works as before.
func TestOrgsAPIOldRoutes(t *testing.T) {
	t.Parallel()
	app, h, fp, f, _, signedIn := orgsAPISite(t)
	now := orgRoutesMovedUntil.Add(-time.Hour)
	app.Now = func() time.Time { return now }

	r := signedIn(httptest.NewRequest(http.MethodGet, "/api/v1/levels/settings/label?org=acme&x=1", nil))
	r.Host = "localhost"
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "/api/v1/workspaces/fabrikam/settings/label?x=1" {
		t.Errorf("GET: %d to %q, want 308 to /api/v1/workspaces/fabrikam/settings/label?x=1", w.Code, w.Header().Get("Location"))
	}
	for _, c := range []struct{ method, path, body, to string }{
		{http.MethodPut, "/api/v1/levels/settings/label?org=acme", putBody(t, "x", 0), "/api/v1/workspaces/fabrikam/settings/label"},
		{http.MethodDelete, "/api/v1/levels/settings/label?org=acme&version=0", "", "/api/v1/workspaces/fabrikam/settings/label?version=0"},
		{http.MethodPost, "/api/v1/levels/settings/label/lock/preview?org=acme", `{"lock":"locked"}`, "/api/v1/workspaces/fabrikam/settings/label/lock/preview"},
		{http.MethodPut, "/api/v1/levels/settings/label/lock?org=acme", `{"lock":"locked","versions":[]}`, "/api/v1/workspaces/fabrikam/settings/label/lock"},
		{http.MethodPut, "/api/v1/levels/settings/label/restore?org=acme", `{"version":1}`, "/api/v1/workspaces/fabrikam/settings/label/restore"},
	} {
		code, out, hd := levelsCall(t, h, c.method, c.path, c.body, signedIn)
		problemOK(t, c.method+" "+c.path, code, out, hd, http.StatusGone, "Organization settings moved: send this "+c.method+" to "+c.to+" instead.")
	}
	if n := len(fp.savesMade()); n != 0 {
		t.Fatalf("%d saves made through the old routes", n)
	}
	// After the window, GET is refused too.
	now = orgRoutesMovedUntil
	code, out, hd := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?org=acme", "", signedIn)
	problemOK(t, "GET after the window", code, out, hd, http.StatusGone, "Organization settings moved: send this GET to /api/v1/workspaces/fabrikam/settings/label instead.")
	// Today's checks come first: a token is refused as before, without
	// learning where the organization moved.
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?org=acme", "", bearer("shared-token"))
	problemOK(t, "token", code, out, hd, http.StatusForbidden, levelKeyOrgText)
	// A repository's level is unchanged.
	if code, out, _ := levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?repo=acme/app", "", signedIn); code != http.StatusOK {
		t.Errorf("?repo=: %d %v", code, out)
	}
	// acme in no organization: link it first, for a read and a change.
	if err := f.UnlinkWorkspaceSource(context.Background(), fabrikamID, workspaces.Account{Host: "github.com", OwnerID: "50"}, workspaces.Person{}); err != nil {
		t.Fatal(err)
	}
	now = orgRoutesMovedUntil.Add(-time.Hour)
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/levels/settings/label?org=acme", "", signedIn)
	problemOK(t, "unlinked GET", code, out, hd, http.StatusNotFound, "acme isn't in an organization in Mergepace. Link it to an organization first.")
	code, out, hd = levelsCall(t, h, http.MethodPut, "/api/v1/levels/settings/label?org=acme", putBody(t, "x", 0), signedIn)
	problemOK(t, "unlinked PUT", code, out, hd, http.StatusNotFound, "acme isn't in an organization in Mergepace. Link it to an organization first.")
}

// An organization with no code account linked (#5781): its maker (its
// only member, as its page checks) reads it, with no code accounts and
// no projects, and finds it listed; anyone else, signed out or with an
// access key gets what an organization that doesn't exist gets, and its
// settings stay not found (it has no level to read).
func TestOrgsAPINoCodeAccount(t *testing.T) {
	t.Parallel()
	_, h, _, f, st, _, signedIn := orgsAPISiteStore(t)
	f.add(workspaces.Workspace{ID: freshID, Name: "A fresh org", Slug: "fresh", MadeBy: workspaces.Person{ID: "1", Login: "octo"}})
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000e5", Name: "Theirs", Slug: "theirs", MadeBy: workspaces.Person{ID: "2", Login: "ana"}})

	code, out, _ := levelsCall(t, h, http.MethodGet, "/api/v1/workspaces/fresh", "", signedIn)
	if code != http.StatusOK || out["id"] != freshID || out["name"] != "A fresh org" || out["slug"] != "fresh" || out["settings"] != "/api/v1/workspaces/fresh/settings/{setting}" {
		t.Fatalf("GET /api/v1/workspaces/fresh by its maker: %d %v", code, out)
	}
	if a, ok := out["code_accounts"].([]any); !ok || len(a) != 0 {
		t.Errorf("code_accounts: %#v, want []", out["code_accounts"])
	}
	if p, ok := out["projects"].([]any); !ok || len(p) != 0 {
		t.Errorf("projects: %#v, want []", out["projects"])
	}
	code, out, _ = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces", "", signedIn)
	var slugs []string
	list, _ := out["orgs"].([]any)
	for _, o := range list {
		m, _ := o.(map[string]any)
		slugs = append(slugs, str(m["slug"]))
	}
	if code != http.StatusOK || strings.Join(slugs, ",") != "fresh,fabrikam" || out["more"] != nil {
		t.Errorf("GET /api/v1/workspaces: %d %v, want fresh,fabrikam", code, out)
	}

	// Not its member: the answer for an organization that doesn't exist,
	// and it isn't listed (above).
	code, out, hd := levelsCall(t, h, http.MethodGet, "/api/v1/workspaces/theirs", "", signedIn)
	problemOK(t, "someone else's", code, out, hd, http.StatusNotFound, orgMissingText("theirs"))
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces/fresh", "")
	problemOK(t, "signed out", code, out, hd, http.StatusUnauthorized, levelSignInText)
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces/fresh", "", bearer("shared-token"))
	problemOK(t, "token", code, out, hd, http.StatusForbidden, orgsKeyText)
	// No level to read: its settings stay not found, even for its maker.
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces/fresh/settings/label", "", signedIn)
	problemOK(t, "settings", code, out, hd, http.StatusNotFound, orgMissingText("fresh"))

	// A read of the list that fails is refused, not answered short.
	f.mu.Lock()
	st.madeErr = errors.New("down")
	f.mu.Unlock()
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces", "", signedIn)
	problemOK(t, "list read fails", code, out, hd, http.StatusServiceUnavailable, levelReadFailedText)
	f.mu.Lock()
	st.madeErr = nil
	f.mu.Unlock()

	// Once a code account is linked, it is read through it as before: a
	// person who can see none of its code accounts doesn't find it, even
	// its maker.
	f.add(workspaces.Workspace{ID: freshID, Name: "Fresh", Slug: "fresh", MadeBy: workspaces.Person{ID: "1", Login: "octo"}}, workspaces.Account{Host: "github.com", OwnerID: "77", Login: "beta"})
	code, out, hd = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces/fresh", "", signedIn)
	problemOK(t, "linked to an account octo can't see", code, out, hd, http.StatusNotFound, orgMissingText("fresh"))
	code, out, _ = levelsCall(t, h, http.MethodGet, "/api/v1/workspaces", "", signedIn)
	if list, _ := out["orgs"].([]any); code != http.StatusOK || len(list) != 1 {
		t.Errorf("listed once linked to an account octo can't see: %d %v", code, out)
	}
}
