package web

import (
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/setupcheck"
)

// pressLabelOK presses "Create the label": it goes back to Setup with the
// saved notice.
func pressLabelOK(t *testing.T, c *http.Client, srv string) {
	t.Helper()
	if code, loc, body := press(t, c, srv, "label"); code != http.StatusSeeOther || loc != "/settings?repo=acme/app&open=setup&saved=label" {
		t.Fatalf("label: %d %q\n%s", code, loc, body)
	}
}

// #3812: Create the label says it made the label, on the page it returns to.
func TestSetupCreateLabelSaysSo(t *testing.T) {
	t.Parallel()
	f := &refreshingSetup{fakeSetup: fakeSetup{ok: true, checked: setupChecked, rows: []setupcheck.Row{labelRow(), requireRow("ready")}}}
	srv, _, _, c := setupSite(t, f)
	pressLabelOK(t, c, srv.URL)
	_, body := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup&saved=label")
	if !strings.Contains(body, `<div class="ui-notice" role="status"><p>Created the label `) {
		t.Fatalf("no confirmation after Create the label\n%s", body)
	}
	_, plain := get(t, c, srv.URL+"/settings?repo=acme/app&open=setup")
	if strings.Contains(plain, "Created the label ") {
		t.Fatalf("the confirmation stays on a plain visit\n%s", plain)
	}
}
