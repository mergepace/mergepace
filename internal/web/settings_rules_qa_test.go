package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// A QA tester choice or address Mergepace can't use is refused with what
// to do next, and nothing is saved.
func TestRulesQARefused(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	for _, tc := range []struct{ field, value, want string }{
		{"qa", "hourly", "Pick one of the QA tester choices."},
		{"qa", "", "Pick one of the QA tester choices."},
		{"qa_url", "http://qa.example.com/", "The app&#39;s address must be a full https:// address"},
		{"qa_url", "https://user:pw@qa.example.com/", "with no user name or password"},
		{"qa_url", "https://qa.example.com/ x", "Fix it, or clear it to use your deploys&#39; address."},
	} {
		v := openRules(t, c, site.URL)
		v.Set("label", "ready")
		v.Set(tc.field, tc.value)
		resp, body := sendForm(t, c, site.URL, v)
		if resp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(body, tc.want) {
			t.Errorf("%s=%q: %d, want %q\n%s", tc.field, tc.value, resp.StatusCode, tc.want, body)
		}
		if _, ok := app.Settings.Get("acme/app"); ok {
			t.Fatalf("%s=%q: saved", tc.field, tc.value)
		}
	}
}

// Only admins change the QA tester.
func TestRulesQAOnlyAdmins(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	browser, _ := signIn(t, site, "good")

	v := url.Values{"repo": {"acme/app"}, "action": {saveAllAction}, "label": {"agent-ready"}, "min_agents": {"1"},
		"target_merge_hours": {"2"}, "claim_minutes": {"120"}, "handout": {"1"}, "qa": {config.QADaily}}
	if resp, _ := sendForm(t, browser, site.URL, v); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("write access: %d", resp.StatusCode)
	}
	if _, ok := app.Settings.Get("acme/app"); ok {
		t.Fatal("saved without admin access")
	}
}

// A level's lock on qa is kept on the page: a save that changes it is
// refused with the lock's sentence and nothing is saved.
func TestRulesQALocked(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.Settings.Base.QA = config.QADaily // the server's, so going off isn't looser
	fl := heldLevels(app)
	fl.set(&fl.org, levelsOrg, levels.QA, levels.Entry{Value: config.QADaily, Lock: levels.Locked})
	c := noFollow()
	v := openRules(t, c, site.URL)
	v.Set("qa", config.QAOff)
	resp, body := sendForm(t, c, site.URL, v)
	if resp.StatusCode != http.StatusConflict || !strings.Contains(body, "is locked by the workspace, so this repository can&#39;t change it.") {
		t.Fatalf("locked: %d\n%s", resp.StatusCode, body)
	}
	if _, ok := app.Settings.Get("acme/app"); ok || len(fl.savesMade()) != 0 {
		t.Fatal("saved over a lock")
	}
}
