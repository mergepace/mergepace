package web

import (
	"context"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeDropped keeps the saved dropped statuses of Server.DroppedStatuses.
type fakeDropped struct{ list []store.DroppedStatus }

func (f *fakeDropped) NoteDroppedStatuses(context.Context, string, store.DroppedRead, time.Time) error {
	return nil
}

func (f *fakeDropped) DroppedStatuses(context.Context, string) ([]store.DroppedStatus, error) {
	return f.list, nil
}

func (e ciEnv) setup() string {
	e.t.Helper()
	e.app.Setup = &fakeSetup{rows: []setupcheck.Row{row("installed", setupcheck.Done, "Installed")}, checked: setupChecked, ok: true}
	e.app.LevelsChanged()
	code, body := get(e.t, e.browser, e.site+"/settings?repo=acme/app&open=setup")
	if code != http.StatusOK {
		e.t.Fatalf("Setup page: %d\n%s", code, body)
	}
	return body
}

var droppedButton = regexp.MustCompile(`href="([^"]*ci_name=[^"]*)"`)

// The row shows only when a status was dropped, names it and the account,
// and its button opens the Rules fold with the pair filled in; nothing is
// saved until the fold's own "Looser:" question is confirmed.
func TestSetupDroppedStatusRow(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "admin")
	f := &fakeDropped{}
	e.app.DroppedStatuses = f
	if body := e.setup(); strings.Contains(body, "left out") || strings.Contains(body, "green status from") {
		t.Fatalf("a row with nothing dropped:\n%s", body)
	}
	f.list = []store.DroppedStatus{{Name: "ci", Login: "octo-ci", AccountID: 77}}
	body := e.setup()
	m := droppedButton.FindStringSubmatch(body)
	if !strings.Contains(body, "Mergepace ignored a green status from octo-ci") || m == nil {
		t.Fatalf("no row or button:\n%s", body)
	}
	href := html.UnescapeString(m[1])
	u, err := url.Parse(href)
	if err != nil || u.Path != "/r/acme/app/merging" || u.Query().Get("ci_name") != "ci" || u.Query().Get("ci_by") != "octo-ci" {
		t.Fatalf("button goes to %q", href)
	}
	saves := len(e.fl.savesMade())
	code, page := get(t, e.browser, e.site+href)
	form := panelForm(html.UnescapeString(page))
	if code != http.StatusOK || !strings.Contains(page, `data-panel="z_ts"`) || !strings.HasSuffix(form.Get("ci.trusted_statuses"), "ci: octo-ci") {
		t.Fatalf("the panel isn't open and filled in (%d): %v", code, form)
	}
	if _, ok := e.saved(); ok || len(e.fl.savesMade()) != saves {
		t.Fatal("opening the page saved")
	}
	// Save asks first: the pair is saved only after the yes button.
	if _, _, ask := panelHX(t, e.browser, e.site, http.MethodPost, "/r/acme/app/panel/z_ts", form); !strings.Contains(ask, "Looser:") {
		t.Fatalf("no Looser question:\n%s", ask)
	}
	if _, ok := e.saved(); ok {
		t.Fatal("saved before the yes button")
	}
}

// A pair that is trusted already gets no row, even if it is still saved.
func TestSetupDroppedStatusRowGoneWhenTrusted(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "admin")
	e.app.DroppedStatuses = &fakeDropped{list: []store.DroppedStatus{{Name: "ci", Login: "Octo-CI", AccountID: 77}}}
	e.trust("ci: octo-ci")
	if _, ok := e.saved(); !ok {
		t.Fatal("pair not trusted")
	}
	if body := e.setup(); strings.Contains(body, "green status from") {
		t.Errorf("row for a trusted pair:\n%s", body)
	}
}

// A person who can't change settings sees what was left out but no button.
func TestSetupDroppedStatusRowNeedsAdminForButton(t *testing.T) {
	t.Parallel()
	e := ciEnvOf(t, "write")
	e.app.DroppedStatuses = &fakeDropped{list: []store.DroppedStatus{{Name: "ci", Login: "octo-ci"}}}
	body := e.setup()
	if !strings.Contains(body, "green status from octo-ci") {
		t.Fatalf("no row:\n%s", body)
	}
	if droppedButton.MatchString(body) {
		t.Errorf("a non-admin got the button:\n%s", body)
	}
	e.trust("ci: octo-ci")
	if _, ok := e.saved(); ok {
		t.Error("a non-admin saved")
	}
}

// trust saves line in the Trusted CI statuses panel, as its admin would,
// with the yes button when it asks first.
func (e ciEnv) trust(line string) {
	e.t.Helper()
	e.app.LevelsChanged()
	_, _, body := panelHX(e.t, e.browser, e.site, http.MethodGet, "/r/acme/app/panel/z_ts", nil)
	form := panelForm(body)
	form.Set("ci.trusted_statuses", line)
	if _, _, body = panelHX(e.t, e.browser, e.site, http.MethodPost, "/r/acme/app/panel/z_ts", form); strings.Contains(body, `class="ui-looser"`) {
		panelHX(e.t, e.browser, e.site, http.MethodPost, "/r/acme/app/panel/z_ts", panelUseIt(body))
	}
}
