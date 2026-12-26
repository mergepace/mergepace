package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// Run main's failed jobs again once on the Merging page (#29): off by
// default, turning it on lists a "Looser:" line first, turning it off saves
// at once, and a value that isn't yes or no saves nothing.
func TestRulesRerunFailedOnMain(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	c := noFollow()
	_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
	for _, want := range []string{`<input type="hidden" name="rerun_failed_on_main" value="no" form="rules-form">`,
		`<input type="checkbox" name="rerun_failed_on_main" value="yes" form="rules-form">`} {
		if !strings.Contains(body, want) {
			t.Errorf("default: no %s", want)
		}
	}
	on := func() bool { return app.Settings.For("acme/app").Apply(app.Settings.Base).CI.RerunFailedOnMain }

	v := openRules(t, c, site.URL)
	v["rerun_failed_on_main"] = []string{"no", "yes"}
	resp, body := sendForm(t, c, site.URL, v)
	confirm, action, ok := confirmIn(body)
	if resp.StatusCode != http.StatusConflict || !ok || !strings.HasPrefix(confirm, "Looser: Mergepace will run main's failed jobs again once") {
		t.Fatalf("on: %d, Looser: %q\n%s", resp.StatusCode, confirm, body)
	}
	if on() {
		t.Fatal("on saved before Use it")
	}
	w := pageForm(t, body)
	w.Set("repo", "acme/app")
	w.Set("action", action)
	if resp, body := sendForm(t, c, site.URL, w); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("Use it: %d\n%s", resp.StatusCode, body)
	}
	if !on() {
		t.Fatal("re-run still off")
	}

	// A value that isn't yes or no saves nothing.
	v = openRules(t, c, site.URL)
	v["rerun_failed_on_main"] = []string{"sometimes"}
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode == http.StatusSeeOther || !on() {
		t.Fatalf("unreadable value: %d, on %v\n%s", resp.StatusCode, on(), body)
	}

	// Off is stricter: saved at once.
	v = openRules(t, c, site.URL)
	v["rerun_failed_on_main"] = []string{"no"}
	if resp, body := sendForm(t, c, site.URL, v); resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("off: %d\n%s", resp.StatusCode, body)
	}
	if on() {
		t.Fatal("re-run still on")
	}
}

// Once the code host refused a re-run, the row says the setting waits for
// the permission and links to where it is granted; nothing is read from the
// code host for it (#29). With the setting off, or never refused, no note.
func TestRulesRerunFailedOnMainNotAllowed(t *testing.T) {
	t.Parallel()

	site, app := settingsSite(t)
	app.Setup = &setupcheck.Runner{Now: time.Now}
	c := noFollow()
	const note = "It waits for a permission"
	page := func() string {
		_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
		return body
	}
	app.RerunRefused(context.Background(), "acme/app", true, app.Now())
	if strings.Contains(page(), note) {
		t.Fatal("the note shows with the setting off")
	}
	settleBackground(t, app)
	app.Router.Config.CI.RerunFailedOnMain = true
	app.Settings.Base.CI.RerunFailedOnMain = true
	body := page()
	if !strings.Contains(body, note) || !strings.Contains(body, `href="/settings?repo=acme/app&amp;open=setup"`) {
		t.Fatalf("no note and link after a refusal:\n%s", body)
	}
	app.RerunRefused(context.Background(), "acme/app", false, app.Now().Add(time.Minute))
	if strings.Contains(page(), note) {
		t.Error("the note stays after a re-run was accepted")
	}
}
