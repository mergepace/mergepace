package web

import (
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"testing"
)

// Each address the old Rules page called, as a page of it still open in a
// browser calls it, sends the browser to where its part is now and saves
// nothing (#1487): with script the whole page goes there (HX-Redirect),
// without a redirect. A save the new pages still make at the same address
// is the old page's when it asks for the old page's body back.
func TestOldRulesAddressesLeadOn(t *testing.T) {
	t.Parallel()
	const r, merging = "/r/acme/app", "/r/acme/app/merging"
	for _, c := range []struct {
		method, path string
		form         url.Values
		script       bool
		to           string
	}{
		{method: http.MethodGet, path: r + "/rules", script: true, to: merging},
		{method: http.MethodGet, path: r + "/rules?open=agents", script: true, to: merging + "?open=z_det"},
		{method: http.MethodGet, path: r + "/rules/fold?part=brake", script: true, to: merging},
		{method: http.MethodGet, path: r + "/rules/more", script: true, to: merging},
		{method: http.MethodGet, path: r + "/rules/more", to: merging},
		{method: http.MethodGet, path: r + "/rules/errors", script: true, to: r + "/tasks?open=errors"},
		{method: http.MethodPost, path: r + "/rules/errors", form: url.Values{"act": {"fix"}}, to: r + "/tasks?open=errors"},
		{method: http.MethodPost, path: r + "/rules/agents", form: url.Values{"action": {"save"}, "prefixes": {"bots/"}}, to: merging + "?open=z_det"},
		{method: http.MethodPost, path: r + "/rules/agents", form: url.Values{"action": {"save"}, "prefixes": {"bots/"}}, script: true, to: merging + "?open=z_det"},
		{method: http.MethodPost, path: r + "/rules/ci-statuses", form: url.Values{"act": {"add"}, "name": {"lint"}, "by": {"some-app"}}, to: merging + "?open=z_ts"},
		{method: http.MethodPost, path: r + "/settings", form: goodForm(), to: merging},
		{method: http.MethodPost, path: r + "/settings", form: url.Values{"action": {"reset"}}, script: true, to: merging},
		{method: http.MethodPost, path: r + "/settings", form: url.Values{"action": {"most_agents"}, "max_agents": {"9"}}, to: merging},
		{method: http.MethodPost, path: r + "/settings", form: url.Values{"action": {"one_at_a_time_add"}, "path": {"go.mod"}}, to: merging},
		// A save Work still makes here, sent by the old page.
		{method: http.MethodPost, path: r + "/settings", form: url.Values{"action": {firstAdd}, firstRef: {"12"}}, script: true, to: merging},
		{method: http.MethodPost, path: r + "/settings/merge", form: url.Values{"action": {"save"}, "default_then": {"never"}}, to: merging},
		{method: http.MethodPost, path: r + "/settings/merge", form: url.Values{"action": {"preset:people_approve"}}, script: true, to: merging},
		{method: http.MethodPost, path: r + "/settings/merge", form: url.Values{"action": {"answer:people_approve"}, "page": {"rules"}}, to: merging},
		{method: http.MethodPost, path: r + "/settings/merge", form: url.Values{"action": {"no_tests_add"}, "folder": {"docs/**"}}, to: merging},
		{method: http.MethodPost, path: r + "/settings/merge", form: url.Values{"action": {"confirm_looser"}, "looser_action": {"reset"}}, to: merging},
		{method: http.MethodPost, path: r + "/settings/merge", form: url.Values{"action": {"sources"}, "github_issues": {"off"}}, script: true, to: merging},
		{method: http.MethodPost, path: r + "/rules/undo", form: url.Values{"setting": {"claim_minutes"}, "v": {"1"}}, script: true, to: merging},
		{method: http.MethodPost, path: r + "/rules/agent-checks/not-run", form: url.Values{"pr": {"7"}, "check": {"go test"}, "reason": {"no Docker here"}}, script: true, to: merging},
	} {
		t.Run(c.method+" "+c.path+" "+c.form.Get("action"), func(t *testing.T) {
			t.Parallel()
			p := newPanelSite(t)
			before, _ := p.app.Settings.Get("acme/app")
			code, h := oldRulesCall(t, p, c.method, c.path, c.form, c.script)
			got, want := h.Get("Location"), http.StatusSeeOther
			if c.script {
				got, want = h.Get("HX-Redirect"), http.StatusNoContent
			}
			if code != want || got != c.to {
				t.Errorf("%d to %q, want %d to %q", code, got, want, c.to)
			}
			if after, _ := p.app.Settings.Get("acme/app"); !reflect.DeepEqual(before, after) {
				t.Errorf("saved:\n%+v\nwas\n%+v", after, before)
			}
			if n := len(p.hl.savesMade()); n != 0 {
				t.Errorf("%d saves at levels", n)
			}
		})
	}
}

// oldRulesCall is a call of the old Rules page on p, signed in as its admin:
// with script, as its own buttons asked for its body back.
func oldRulesCall(t *testing.T, p *panelSite, method, path string, form url.Values, script bool) (int, http.Header) {
	t.Helper()
	req, _ := http.NewRequest(method, p.srv.URL+path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", p.srv.URL)
	if script {
		req.Header.Set("HX-Request", "true")
		req.Header.Set("HX-Target", rulesBodyID)
	}
	c := *p.c
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, resp.Header
}
