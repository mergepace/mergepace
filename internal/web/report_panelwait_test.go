package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/web/weekrows"
)

// Every row of the Report opens its panel from saved data (#1538): with the
// saved numbers older than a minute, a new read of them that doesn't end and a
// code host that never answers, each panel still comes. Before, a panel asked
// for numbers no older than a minute, so it waited for the new read there and
// then.
func TestReportPanelsNeverWaitOnTheCodeHost(t *testing.T) {
	t.Parallel()
	base, app, c := numbersSite(t)
	var ago atomic.Int64
	app.Now = func() time.Time { return statsNow.Add(time.Duration(ago.Load())) }
	app.frameAfterFn = firedAfter // a wait for a slow read is over at once
	u, err := url.Parse(base + "/r/acme/app/report?days=7")
	if err != nil {
		t.Fatal(err)
	}
	cl := noFollow()
	if _, body := getReport(t, cl, u.String()); strings.Contains(body, "Numbers from") {
		t.Fatalf("a first visit shows old numbers\n%.2000s", mainOf(body))
	}
	settleBackground(t, app)
	ago.Store(int64(5 * time.Minute)) // the saved numbers are now older than reportKeptNow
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
	release := sync.OnceFunc(c.holdReads()) // the new numbers, read behind the panel, wait here
	t.Cleanup(release)
	cl.Timeout = 30 * time.Second // only a broken run waits this long: its panel waits for the held read
	for _, id := range weekrows.IDs {
		body := reportPanelOf(t, cl, u, id) // a broken run waits here for the held read
		if !strings.Contains(body, `class="mp-panel"`) || !strings.Contains(body, `id="report-panel"`) {
			t.Errorf("row %s: no panel with its report part:\n%s", id, body)
		}
	}
	release()
	settleBackground(t, app)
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
	for _, want := range []string{`data-panel-loading`, `Reading…`, `Back while a panel is still loading`, `e.preventDefault(); return; } // a press while it loads`, `htmx.trigger(opener, "htmx:abort")`} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js lacks %q", want)
		}
	}
}
