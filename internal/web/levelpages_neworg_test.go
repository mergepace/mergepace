package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// makeNew posts New workspace and returns where it goes.
func makeNew(o *levelPageSite, v url.Values) *httptest.ResponseRecorder {
	r := o.signedIn(httptest.NewRequest(http.MethodPost, newOrgPath, strings.NewReader(v.Encode())))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	return w
}

// New workspace asks its name and where its code is on one page (#681): a
// code account the person owns that is in no workspace, or in the one
// Mergepace made for it and nobody has set up; never one in a workspace
// people use, or one they don't own.
func TestNewOrganization(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", []string{"beta/web", "gamma/x", "used/x", "theirs/x"}, map[string]string{"beta": "60", "gamma": "70", "used": "80", "theirs": "90"})
	for login, id := range map[string]string{"acme": "50", "beta": "60", "gamma": "70", "used": "80", "theirs": "90"} {
		role := "admin"
		if login == "theirs" {
			role = "member"
		}
		o.gh("/orgs/"+login+"/memberships/octo", `{"state":"active","role":"`+role+`","user":{"login":"octo","id":1},"organization":{"login":"`+login+`","id":`+id+`}}`)
	}
	f.setUp = map[string]bool{fabrikamID: true}
	const gammaWS = "0192f0a0-0000-7000-8000-0000000000c1"
	f.add(workspaces.Workspace{ID: gammaWS, Name: "gamma", Slug: "gamma"}, workspaces.Account{Host: "github.com", OwnerID: "70", Login: "gamma"})
	f.add(workspaces.Workspace{ID: "0192f0a0-0000-7000-8000-0000000000c2", Name: "Used", Slug: "used", MadeBy: workspaces.Person{ID: "2"}}, workspaces.Account{Host: "github.com", OwnerID: "80", Login: "used"})

	page := mustGet(t, o, newOrgPath)
	wantIn(t, "form", page, "New workspace", `action="/organizations/new"`, `name="name"`, "Make workspace", "Where's the code?",
		`value="github.com:60" checked`, "GitHub organization beta", `value="github.com:70"`, "Now in workspace gamma, which nobody has set up", `value="skip"`, "Skip for now")
	for _, not := range []string{`value="github.com:50"`, `value="github.com:80"`, `value="github.com:90"`} {
		if strings.Contains(page, not) {
			t.Errorf("the form offers %s", not)
		}
	}

	opens := func(name, code, to string) {
		t.Helper()
		if w := makeNew(o, url.Values{"name": {name}, "code": {code}}); w.Code != http.StatusSeeOther || w.Header().Get("Location") != to {
			t.Fatalf("%s with %s: %d to %q, want %s", name, code, w.Code, w.Header().Get("Location"), to)
		}
	}
	// With a free account: made, linked, and its page opens.
	opens(" Fresh Co ", "github.com:60", "/w/fresh-co")
	if got, ok, _ := f.WorkspaceOfAccount(t.Context(), "github.com", "60"); !ok || got.Name != "Fresh Co" {
		t.Errorf("beta is in %+v", got)
	}
	// With one in the workspace Mergepace made: that one, renamed.
	opens("Second", "github.com:70", "/w/second")
	if got, _, _ := f.WorkspaceOfAccount(t.Context(), "github.com", "70"); got.ID != gammaWS || got.Name != "Second" || got.MadeBy.ID != "1" {
		t.Errorf("gamma is in %+v", got)
	}
	// Ones never offered are refused and nothing is made, whatever is posted.
	for _, code := range []string{"github.com:50", "github.com:70", "github.com:80", "github.com:90", "github.com:12345", "x"} {
		w := makeNew(o, url.Values{"name": {"Sneaky"}, "code": {code}})
		if w.Code != http.StatusConflict {
			t.Errorf("code %s: %d", code, w.Code)
		}
		wantIn(t, "refused "+code, w.Body.String(), "can&#39;t be used for a new workspace", `value="Sneaky"`)
	}
	if code, _ := o.get("/w/sneaky"); code != http.StatusNotFound {
		t.Errorf("/w/sneaky: %d, want 404", code)
	}
	// Skipped: its Linked tab, where code is linked.
	opens("Later", "skip", "/w/later/settings")
	wantIn(t, "none left", mustGet(t, o, newOrgPath), "No GitHub account of yours is free")

	// Empty, or taken (in another case too): the form again, with what to do.
	for name, c := range map[string]struct {
		code int
		want string
	}{"": {http.StatusBadRequest, "needs a name"}, "  ": {http.StatusBadRequest, "needs a name"},
		"fresh co": {http.StatusConflict, "Pick another name"}, "FABRIKAM": {http.StatusConflict, "Pick another name"}} {
		code, page := o.post(newOrgPath, form("name", name))
		if code != c.code {
			t.Errorf("name %q: %d, want %d", name, code, c.code)
		}
		wantIn(t, "refused "+name, page, c.want, `name="name"`)
	}
}

// Over the daily cap, the answer says what to do next and nothing is made.
func TestNewOrganizationOverTheCap(t *testing.T) {
	t.Parallel()
	o, f := newOrgPageSite(t, "", nil, nil)
	f.makeErr = &orglimits.FullError{Kind: orglimits.NewOrgsPerDay}
	code, page := o.post(newOrgPath, form("name", "Late"))
	if code != http.StatusTooManyRequests {
		t.Errorf("over the cap: %d", code)
	}
	wantIn(t, "cap", page, orglimits.BetaFullText, `value="Late"`)
	if code, _ := o.get("/w/late"); code != http.StatusNotFound {
		t.Errorf("/w/late: %d, want 404", code)
	}
}

// Without sign-in on, the page says to sign in; access keys never make
// one; without sign-in off, whoever may edit settings does.
func TestNewOrganizationWhoMay(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "", nil, nil)
	send := func(method string, v url.Values, prep func(*http.Request)) *httptest.ResponseRecorder {
		var body io.Reader
		if v != nil {
			body = strings.NewReader(v.Encode())
		}
		r := httptest.NewRequest(method, newOrgPath, body)
		r.Host = "localhost"
		if v != nil {
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		}
		prep(r)
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, r)
		return w
	}
	if w := send(http.MethodGet, nil, func(*http.Request) {}); w.Code != http.StatusFound || !strings.HasPrefix(w.Header().Get("Location"), "/login") {
		t.Errorf("signed out: %d to %q, want the sign-in page", w.Code, w.Header().Get("Location"))
	}
	if w := send(http.MethodPost, form("name", "Keyed"), func(r *http.Request) { r.Header.Set("Authorization", "Bearer mpa_x") }); w.Code < http.StatusBadRequest {
		t.Errorf("an access key made one: %d", w.Code)
	}
	o.app.Auth = nil
	w := send(http.MethodPost, form("name", "Open"), func(*http.Request) {})
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/open/settings" {
		t.Errorf("without sign-in: %d to %q", w.Code, w.Header().Get("Location"))
	}
}
