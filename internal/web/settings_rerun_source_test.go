package web

import (
	"context"
	"strings"
	"testing"
)

// The Rules page says where "Run main's failed jobs again once" comes from,
// and shows it on, read-only and naming the file, when the repository's own
// .mergepace.yml turns it on, from what was saved: no read of the code host
// on the page's request (#29).
func TestRulesRerunFailedOnMainSource(t *testing.T) {
	t.Parallel()
	site, app := settingsSite(t)
	c := noFollow()
	page := func() string {
		_, body := get(t, c, site.URL+"/r/acme/app/rules?open=more")
		return body
	}
	if body := page(); !strings.Contains(body, "Off: the default.") {
		t.Fatalf("default: no \"Off: the default.\"\n%s", body)
	}
	app.statusIssue.putAlerts("acme/app", repoAlerts{RerunFailedOnMain: true, at: app.Now()})
	body := page()
	if !strings.Contains(body, "On: this repository&#39;s .mergepace.yml turns it on.") {
		t.Fatalf("file on: the page doesn't name the file\n%s", body)
	}
	i := strings.Index(body, `id="rerun-failed-on-main"`)
	if i < 0 || !strings.Contains(body[i:i+700], `<input type="checkbox" checked disabled>`) {
		t.Errorf("file on: the box isn't ticked and read-only")
	}
	if strings.Contains(body[i:i+900], `name="rerun_failed_on_main"`) {
		t.Errorf("file on: the box would save a value")
	}
}

// When the settings can't be read the page says off, with the reason, even
// for a file that turns it on: the router counts them as off (#73).
func TestRulesRerunUnreadableLevelsSaysOff(t *testing.T) {
	t.Parallel()
	site, app, fl := levelsOnSite(t)
	app.statusIssue.putAlerts("acme/app", repoAlerts{RerunFailedOnMain: true, at: app.Now()})
	fl.setFail(true)
	src := app.rerunSourceFor(context.Background(), "acme/app")
	if src.On || src.FromFile || !strings.Contains(src.Text, "couldn't be read") {
		t.Fatalf("unreadable settings, file on: %+v", src)
	}
	_ = site
}
