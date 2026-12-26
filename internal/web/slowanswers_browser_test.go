package web

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
)

// TestSlowAnswersStayPutBrowser opens Setup and Rules in a real browser while
// the code host answers late (e2e/slowanswers.mjs), at 390 and 1280 px: from the
// first paint on, no button or link on screen moves by more than 8 px
// (#841). It runs only with MERGEPACE_E2E=1 (e2e/README.md).
func TestSlowAnswersStayPutBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()

	for _, width := range []string{"390", "1280"} {
		t.Run("setup "+width, func(t *testing.T) { slowSetup(t, width) })
		t.Run("merging "+width, func(t *testing.T) { slowMerging(t, width) })
	}
}

func slowSetup(t *testing.T, width string) {
	t.Helper()
	{
		t.Parallel()
		site := newHeldSetupSite(t, setupFastRows())
		site.page(t, "") // the person's last answer is kept, as after an earlier visit
		site.hold()
		site.later()
		site.clock(waitedAlready)
		runAnswers(t, site.srv, site.browser, "/settings?repo=acme/app&open=setup", width, site.release)
	}
}

func slowMerging(t *testing.T, width string) {
	t.Helper()
	{
		t.Parallel()
		srv, app, _, c := signedInMergeSite(t)
		app.rulesFlights.keep = 0
		app.rulesWait = noWait
		inner := app.GitHub.HTTP.Transport
		if inner == nil {
			inner = http.DefaultTransport
		}
		host := &heldHost{inner: inner, release: make(chan struct{}), armed: make(chan struct{})}
		app.GitHub.HTTP.Transport = host
		get(t, c, srv.URL+"/r/acme/app/agents")
		app.WaitTeamReads()
		app.forgetRequire("acme/app")
		forgetKeptAccess(app)
		close(host.armed)
		runAnswers(t, srv, c, "/r/acme/app/merging", width, func() { close(host.release) })
	}
}

// runAnswers runs e2e/slowanswers.mjs on one page of srv, signed in as c's person;
// release is called once, when the browser has its first paint.
func runAnswers(t *testing.T, srv *httptest.Server, c *http.Client, path, width string, release func()) {
	t.Helper()
	base, _ := url.Parse(srv.URL)
	var cookies []string
	for _, k := range c.Jar.Cookies(base) {
		cookies = append(cookies, k.Name+"="+k.Value)
	}
	var once sync.Once
	asked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		once.Do(release)
	}))
	t.Cleanup(asked.Close)
	pages, _ := json.Marshal([]string{path})
	runE2E(t, "slowanswers.mjs", "E2E_BASE="+srv.URL, "E2E_PAGES="+string(pages), "E2E_WIDTH="+width, "E2E_COOKIE="+strings.Join(cookies, "; "), "E2E_RELEASE="+asked.URL)
}
