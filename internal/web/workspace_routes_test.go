package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Every old organization address maps to its workspace address (#231):
// How much is Team, Linked is the workspace's settings, the old settings
// address is Rules, a project's pages keep their project; the owner part
// and anything else are kept as they are.
func TestWorkspaceAddressOf(t *testing.T) {
	t.Parallel()
	const p = "/p/0190a1b2-0000-7000-8000-00000000000a"
	for old, want := range map[string]string{
		"/o/fabrikam":                     "/w/fabrikam",
		"/o/fabrikam/":                    "/w/fabrikam/",
		"/o/fabrikam/rules":               "/w/fabrikam/rules",
		"/o/fabrikam/how-much":            "/w/fabrikam/team",
		"/o/fabrikam/linked":              "/w/fabrikam/settings",
		"/o/fabrikam/settings":            "/w/fabrikam/rules",
		"/o/fabrikam/projects":            "/w/fabrikam/projects",
		"/o/fabrikam/people":              "/w/fabrikam/people",
		"/o/fabrikam/decisions":           "/w/fabrikam/decisions",
		"/o/fabrikam/model-key":           "/w/fabrikam/model-key",
		"/o/fabrikam/name":                "/w/fabrikam/name",
		"/o/fabrikam/delete":              "/w/fabrikam/delete",
		"/o/fabrikam" + p:                 "/w/fabrikam" + p,
		"/o/fabrikam" + p + "/rules":      "/w/fabrikam" + p + "/rules",
		"/o/fabrikam" + p + "/how-much":   "/w/fabrikam" + p + "/team",
		"/o/fabrikam" + p + "/settings":   "/w/fabrikam" + p + "/rules",
		"/o/fabrikam" + p + "/people":     "/w/fabrikam" + p + "/people",
		"/o/Fabrikam/rules":               "/w/Fabrikam/rules",
		"/o/a%20b/how-much":               "/w/a%20b/team",
		"/o/fabrikam/how-much/extra":      "/w/fabrikam/how-much/extra",
		"/o/fabrikam/p/how-much":          "/w/fabrikam/p/how-much",
		"/o/fabrikam/rules/how-much":      "/w/fabrikam/rules/how-much",
		"/o/fabrikam" + p + "/linked":     "/w/fabrikam" + p + "/settings",
		"/o/fabrikam" + p + "/how-much/x": "/w/fabrikam" + p + "/how-much/x",
	} {
		if got, ok := workspaceAddressOf(old); !ok || got != want {
			t.Errorf("%s: %q, %v; want %q", old, got, ok, want)
		}
	}
	for _, notOld := range []string{"/o/", "/o//rules", "/w/fabrikam", "/r/acme/app", "/o"} {
		if got, ok := workspaceAddressOf(notOld); ok {
			t.Errorf("%s: %q, want none", notOld, got)
		}
	}
}

// An old /o/ address redirects to its /w/ page, query kept: a read for
// good (301), a form with its method kept (308); the page it leads to is
// the workspace's, headed "Workspace: <name>".
func TestOldOrgRoutesRedirect(t *testing.T) {
	t.Parallel()
	o, _ := newOrgPageSite(t, "", nil, nil)
	send := func(method, target string) *httptest.ResponseRecorder {
		t.Helper()
		w := httptest.NewRecorder()
		o.h.ServeHTTP(w, o.signedIn(httptest.NewRequest(method, target, nil)))
		return w
	}
	for old, want := range map[string]string{
		"/o/fabrikam":                                 "/w/fabrikam",
		"/o/fabrikam/rules":                           "/w/fabrikam/rules",
		"/o/fabrikam/how-much?change=agents":          "/w/fabrikam/team?change=agents",
		"/o/fabrikam/linked":                          "/w/fabrikam/settings",
		"/o/fabrikam/settings":                        "/w/fabrikam/rules",
		"/o/fabrikam/projects":                        "/w/fabrikam/projects",
		"/o/fabrikam/people":                          "/w/fabrikam/people",
		"/o/fabrikam/p/" + apiProjectID:               "/w/fabrikam/p/" + apiProjectID,
		"/o/fabrikam/p/" + apiProjectID + "/how-much": "/w/fabrikam/p/" + apiProjectID + "/team",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead} {
			w := send(method, old)
			if w.Code != http.StatusMovedPermanently || w.Header().Get("Location") != want {
				t.Errorf("%s %s: %d to %q, want 301 to %s", method, old, w.Code, w.Header().Get("Location"), want)
			}
		}
	}
	if w := send(http.MethodPost, "/o/fabrikam/rules"); w.Code != http.StatusPermanentRedirect || w.Header().Get("Location") != "/w/fabrikam/rules" {
		t.Errorf("POST /o/fabrikam/rules: %d to %q, want 308 to /w/fabrikam/rules", w.Code, w.Header().Get("Location"))
	}
	if w := send(http.MethodGet, "/o/"); w.Code != http.StatusNotFound {
		t.Errorf("GET /o/: %d, want 404", w.Code)
	}
	// Where it leads: the workspace's page.
	w := send(http.MethodGet, "/w/fabrikam/team")
	if page := w.Body.String(); w.Code != http.StatusOK || !strings.Contains(page, "Workspace: FABRIKAM") {
		t.Fatalf("GET /w/fabrikam/team: %d\n%s", w.Code, page)
	}
}

// The old /api/v1/orgs addresses answer as the new /api/v1/workspaces ones
// do, with a Deprecation header and a Link to the new address; the new
// ones carry neither.
func TestOrgsAPIOldAddressDeprecated(t *testing.T) {
	t.Parallel()
	_, h, _, _, _, signedIn := orgsAPISite(t)
	for _, rest := range []string{"", "/fabrikam", "/fabrikam/settings/label", "/nobody"} {
		code, out, hd := levelsCall(t, h, http.MethodGet, workspacesAPI+rest, "", signedIn)
		oldCode, oldOut, oldHd := levelsCall(t, h, http.MethodGet, oldOrgsAPI+rest, "", signedIn)
		if oldCode != code || len(oldOut) != len(out) {
			t.Errorf("%s: old answers %d %v, new %d %v", rest, oldCode, oldOut, code, out)
		}
		if hd.Get("Deprecation") != "" || hd.Get("Link") != "" {
			t.Errorf("%s: the new address is marked deprecated: %v", rest, hd)
		}
		if oldHd.Get("Deprecation") != "@1797724800" {
			t.Errorf("%s: Deprecation %q, want @1797724800", rest, oldHd.Get("Deprecation"))
		}
		if link := oldHd.Get("Link"); link != "<"+workspacesAPI+rest+`>; rel="successor-version"` {
			t.Errorf("%s: Link %q", rest, link)
		}
	}
	code, out, _ := levelsCall(t, h, http.MethodGet, oldOrgsAPI, "", signedIn)
	if list, _ := out["orgs"].([]any); code != http.StatusOK || len(list) != 1 {
		t.Errorf("GET %s: %d %v, want FABRIKAM listed", oldOrgsAPI, code, out)
	}
	// Not signed in: refused as before.
	code, _, hd := levelsCall(t, h, http.MethodGet, oldOrgsAPI, "")
	if code != http.StatusUnauthorized || hd.Get("Deprecation") == "" {
		t.Errorf("not signed in: %d %v", code, hd)
	}
}
