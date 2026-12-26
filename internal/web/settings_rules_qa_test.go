package web

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/levels"
)

// The QA tester on the Merging page: one choice folded under "More roles", in
// force off by default; the address in use is the deploys' until another is
// given; turning it on lists its "Looser:" line first and is logged;
// changing when it runs or turning it off needs no confirmation.
func TestRulesQASetting(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	var logs lockedBuffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	facts := &deployFacts{}
	app.Deploys = facts
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`<fieldset id="qa" >`,
		`<input type="radio" name="qa" value="off" checked form="rules-form">`, `After each deploy`, `Once a day`,
		`<details id="qa-more" open>`, `Add the app's address: the QA tester needs one`} {
		if !strings.Contains(body, want) {
			t.Errorf("no %s", want)
		}
	}
	if roles, qa := strings.Index(body, `<details id="more-roles"`), strings.Index(body, `<fieldset id="qa"`); roles < 0 || qa < strings.Index(body, `<fieldset id="improver"`) ||
		strings.Count(body[roles:qa], "<details") <= strings.Count(body[roles:qa], "</details>") {
		t.Error("the QA tester isn't inside \"More roles\", after the improver")
	}
	if !strings.Contains(body, "improver off · QA tester off") {
		t.Error("the summary doesn't say the QA tester is off")
	}

	// With a deploy fact, its address is the one in use.
	_ = facts.SaveDeployFact(context.Background(), deploy.Fact{Repo: "acme/app", Deployed: true, DeployedAt: time.Now(), URL: "https://staging.example.com/"})
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, "Uses your deploys' address: https://staging.example.com/") || !strings.Contains(body, `<details id="qa-more">`) {
		t.Errorf("the deploys' address isn't shown:\n%s", body)
	}

	// On: "Looser:" first, nothing saved until "Use it".
	v := openRules(t, c, site.URL)
	v.Set("qa", config.QAAfterDeploy)
	resp, body := sendForm(t, c, site.URL, v)
	confirm, action, ok := confirmIn(body)
	if resp.StatusCode != http.StatusConflict || !ok || action != saveAllAction ||
		confirm != "Looser: An agent may use your app and open bug issues about it." {
		t.Fatalf("on: %d, Looser: %q\n%s", resp.StatusCode, confirm, body)
	}
	if got := app.Settings.For("acme/app").Apply(app.Settings.Base).QALevel(); got != config.QAOff {
		t.Fatalf("saved before Use it: %q", got)
	}
	w := pageForm(t, body)
	w.Set("repo", "acme/app")
	w.Set("action", action)
	if resp, body := sendForm(t, c, site.URL, w); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d\n%s", resp.StatusCode, body)
	}
	st, _ := app.Settings.Get("acme/app")
	if st.QA != config.QAAfterDeploy || st.QAURL != "" {
		t.Fatalf("saved %q, %q: the deploys' address must stay unsaved", st.QA, st.QAURL)
	}
	if !strings.Contains(logs.String(), `msg="qa tester change"`) {
		t.Errorf("turning the QA tester on isn't logged:\n%s", logs.String())
	}

	// Another address and once a day: saved at once.
	v = openRules(t, c, site.URL)
	v.Set("qa", config.QADaily)
	v.Set("qa_url", "https://qa.example.com/")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("daily: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.QA != config.QADaily || st.QAURL != "https://qa.example.com/" {
		t.Fatalf("daily: %q, %q", st.QA, st.QAURL)
	}
	_, body = get(t, c, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, "Uses the address you gave: https://qa.example.com/") || !strings.Contains(body, `value="daily" checked`) {
		t.Errorf("the page doesn't show the saved choice:\n%s", body)
	}

	// Emptied: back to the deploys' address. Off: saved at once.
	v = openRules(t, c, site.URL)
	v.Set("qa", config.QAOff)
	v.Set("qa_url", "")
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("off: %d\n%s", resp.StatusCode, body)
	}
	if st, _ := app.Settings.Get("acme/app"); st.QA != config.QAOff || st.QAURL != "" {
		t.Fatalf("off: %q, %q", st.QA, st.QAURL)
	}
}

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
	_, body := get(t, browser, site.URL+"/r/acme/app/rules?open=more")
	if !strings.Contains(body, `<fieldset id="qa" disabled>`) {
		t.Errorf("the QA tester choice isn't disabled for someone who can't save:\n%s", body)
	}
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
