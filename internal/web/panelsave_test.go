package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// Without settings at levels, the repository keeps the panel's values itself.
// Two parts of one setting (what comes with a change) are saved as one value
// under the first part's key, and Undo puts every part back, not only that
// one.
func TestPanelUndoPutsEveryPartBackWithoutLevels(t *testing.T) {
	t.Parallel()
	srv, app, h, c := signedInMergeSite(t)
	p := &panelSite{t: t, srv: srv, app: app, h: h, c: c}
	const path = "/r/acme/app/panel/r2"
	shown := func() (tests, docs bool) { // as the repository keeps them; unset is on
		st, _ := app.Settings.Get("acme/app")
		c := st.PRChecklist
		if c == nil {
			return true, true
		}
		return c.Tests == nil || *c.Tests, c.Docs == nil || *c.Docs
	}
	if tests, docs := shown(); !tests || !docs {
		t.Fatalf("before: tests %v, docs %v; want both on", tests, docs)
	}
	press := func(form url.Values) string {
		t.Helper()
		code, _, body := p.hx(http.MethodPost, path, form)
		if strings.Contains(body, `class="ui-looser"`) {
			code, _, body = p.hx(http.MethodPost, path, panelUseIt(body))
		}
		if code != http.StatusOK || !strings.Contains(body, "Saved: ") {
			t.Fatalf("not saved: %d\n%s", code, panelText(body))
		}
		return body
	}
	on := shortHash("on")
	body := press(url.Values{"pr_checklist.tests": {"off"}, "pr_checklist.docs": {"off"}, "v.pr_checklist.tests": {on}, "v.pr_checklist.docs": {on}})
	if tests, docs := shown(); tests || docs {
		t.Fatalf("saved: tests %v, docs %v; want both off", tests, docs)
	}
	undo := panelUndoRe.FindStringSubmatch(body)
	if undo == nil {
		t.Fatalf("no Undo:\n%s", panelText(body))
	}
	if back := press(url.Values{"undo": {undo[1]}}); !strings.Contains(back, "Saved: back as it was") {
		t.Fatalf("Undo:\n%s", panelText(back))
	}
	if tests, docs := shown(); !tests || !docs {
		t.Errorf("after Undo: tests %v, docs %v; want both back on", tests, docs)
	}
}
