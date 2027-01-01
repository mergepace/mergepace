package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"
)

// homeSetupSite is a workspace, acme, whose one repository has 3 Setup steps
// left, seen by an admin.
func homeSetupSite(t *testing.T) *levelPageSite {
	t.Helper()
	o, _ := projectsPageSite(t)
	o.role(acmeAdmin, http.StatusOK)
	o.app.listReposFn = func(context.Context, *http.Request) ([]string, error) { return []string{"acme/app"}, nil }
	o.app.orgLast.put("acme/app", orgRow{Name: "acme/app", Link: "/r/acme/app", Going: goingOK, hasData: true, agents: 2, setupTodo: 3}, nil, time.Now())
	o.h = o.app.Handler() // every page: the panel is the repository's own
	return o
}

// TestHomeSetupBrowser presses a repository's Setup button on a workspace's
// Home in a real browser, at 390 and 1280 px (e2e/homesetup.mjs): its Setup
// opens beside the list at once, and Escape goes back to the button (#1634).
// It runs only with MERGEPACE_E2E=1 (e2e/README.md).
func TestHomeSetupBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	o := homeSetupSite(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = o.signedIn(r)
		r.Host = "localhost"
		o.h.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	runE2E(t, "homesetup.mjs", "E2E_BASE="+srv.URL)
}

// The press on Home finds the repository's Setup panel, and the script knows
// the button as one that opens a panel: "Reading…" shows at once, and a panel
// that can't load opens its page.
func TestHomeSetupButtonOpensPanel(t *testing.T) {
	t.Parallel()
	o := homeSetupSite(t)
	_, page := o.get("/w/acme")
	wantIn(t, "row", between(page, `<li class="has-act">`, "</li>"), `<a class="button ui-act" href="/r/acme/app/setup?open=setup" hx-get="/r/acme/app/panel/setup" hx-target="#panel"`)
	code, panel := o.getHX("/r/acme/app/panel/setup")
	if code != http.StatusOK {
		t.Fatalf("the Setup panel answers %d", code)
	}
	wantIn(t, "panel", panel, `<div id="panel" class="mp-panel"`, `tabindex="-1">Setup</h2>`)
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(js), "+ beside)"); n != 3 {
		t.Errorf("app.js knows the button in %d places, want 3: what opens a panel, its Reading…, and a failed request", n)
	}
}
