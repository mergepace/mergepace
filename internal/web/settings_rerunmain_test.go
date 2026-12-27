package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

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
