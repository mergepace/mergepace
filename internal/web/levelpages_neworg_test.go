package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/orglimits"
)

// New organization asks only a name, makes the organization and opens its
// Linked tab, where Link code is filled.
func TestNewOrganization(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "", []string{"beta/web"}, map[string]string{"beta": "60"})
	o.gh("/orgs/beta/memberships/octo", `{"state":"active","role":"admin","user":{"login":"octo","id":1},"organization":{"login":"beta","id":60}}`)

	page := mustGet(t, o, newOrgPath)
	wantIn(t, "form", page, "New organization", `action="/organizations/new"`, `name="name"`, "Make organization")
	_, formHTML, _ := strings.Cut(page, `action="/organizations/new"`)
	formHTML, _, _ = strings.Cut(formHTML, "</form>")
	if n := strings.Count(formHTML, "<input"); n != 1 {
		t.Errorf("the form has %d fields, want 1 (the name)", n)
	}

	// Made: its Linked tab opens with Link code filled.
	r := o.signedIn(httptest.NewRequest(http.MethodPost, newOrgPath, strings.NewReader(form("name", " Fresh Co ").Encode())))
	r.Host = "localhost"
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	o.h.ServeHTTP(w, r)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/w/fresh-co/settings" {
		t.Fatalf("making it: %d to %q", w.Code, w.Header().Get("Location"))
	}
	linked := mustGet(t, o, "/w/fresh-co/settings")
	wantIn(t, "linked", linked, "Code and work linked to Fresh Co", "Link code", `aria-label="Link GitHub organization beta to Fresh Co"`)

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
