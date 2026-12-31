package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// Every row of the Report opens its panel from saved data: with a code host
// that never answers, each panel still comes, with its title (#1538). Before,
// a panel built the Report with numbers no older than a minute and so waited
// for new ones.
func TestReportPanelsNeverWaitOnTheCodeHost(t *testing.T) {
	t.Parallel()
	base, app := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
	stuck := make(chan struct{})
	ghe := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-stuck:
		}
	}))
	t.Cleanup(ghe.Close)
	t.Cleanup(func() { close(stuck) })
	app.App = ghapp.New(1, mcpAppKey(t), ghe.URL+"/api/v3")
	u, err := url.Parse(base + "/r/acme/app/report?days=7")
	if err != nil {
		t.Fatal(err)
	}
	c := noFollow()
	for _, id := range weekrows.IDs {
		body := reportPanelOf(t, c, u, id) // a broken run waits here for the host
		if !strings.Contains(body, `class="mp-panel"`) || !strings.Contains(body, `id="report-panel"`) {
			t.Errorf("row %s: no panel with its report part:\n%s", id, body)
		}
	}
}

// The script opens a pressed row's panel at once with its title and "Reading…",
// ignores a second press while it loads, and Close takes the request back, so
// its answer doesn't open the panel again. Its browser run is e2e/ (only with
// MERGEPACE_E2E=1); this holds the parts in place.
func TestPanelScriptOpensAtOnce(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(b)
	for _, want := range []string{`data-loading`, `Reading…`, `e.preventDefault(); return; } // a press while it loads`, `htmx.trigger(opener, "htmx:abort")`} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}
