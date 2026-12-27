package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

// pickSite is acme/app's Rules page, where the accounts in approvers can
// approve pull requests.
func pickSite(t *testing.T, approvers ...string) (*httptest.Server, *Server) {
	t.Helper()
	srv, app, _ := mergeSite(t)
	app.approversFn = func(context.Context, string, string) ([]string, error) { return approvers, nil }
	return srv, app
}

// levelFields is what Rules sends when level name is picked on page.
func levelFields(t *testing.T, page, name string) url.Values {
	t.Helper()
	top := rulesTopPart(t, page)
	has(t, top, `<input type="hidden" name="page" value="rules">`)
	return url.Values{"page": {rulesLevelPage}, "action": {"answer:" + name}, "v": {rulesVersionOn(t, top)}}
}

// pickLevel picks level name on Rules as the page's script does.
func pickLevel(t *testing.T, site, name string) (*http.Response, string) {
	t.Helper()
	_, page := get(t, noFollow(), site+"/r/acme/app/rules")
	return hxRulesPost(t, noFollow(), site, "/r/acme/app/settings/merge", levelFields(t, page, name))
}

// useIt presses Use it on ask, the question a pick was answered with.
func useIt(t *testing.T, site, ask string) string {
	t.Helper()
	for _, f := range formsOf("the question", ask) {
		if f.label != "Use it" {
			continue
		}
		if !f.hx || f.target != rulesBodyID || f.action != "/r/acme/app/settings/merge" {
			t.Fatalf("Use it: %+v", f)
		}
		_, b := hxRulesPost(t, noFollow(), site, f.action, f.fields)
		return b
	}
	t.Fatalf("no Use it:\n%s", ask)
	return ""
}

// asked fails unless a pick was answered with the question alone, for its
// place under the choice.
func asked(t *testing.T, resp *http.Response, ask string) {
	t.Helper()
	if !isPartialAnswer(resp, ask, "<") || strings.Contains(ask, "rules-gates") || resp.Header.Get("HX-Retarget") != "#level-ask" || resp.Header.Get("HX-Reswap") != "innerHTML" {
		t.Fatalf("not the question alone: %d %v\n%s", resp.StatusCode, resp.Header, ask)
	}
}
