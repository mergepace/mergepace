package web

import (
	"encoding/json"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
)

// TestPressEverythingBrowser presses everything on every page in a real
// browser (e2e/press.mjs), in each world of TestPressEverything. It runs
// only with MERGEPACE_E2E=1 (e2e/README.md).
func TestPressEverythingBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	pages, _ := json.Marshal(pressPages)
	for _, w := range pressWorlds() {
		t.Run(w.name, func(t *testing.T) {
			srv, c := w.make(t)
			runE2E(t, "press.mjs", "E2E_BASE="+srv.URL, "E2E_COOKIE="+cookieLine(srv.URL, c), "E2E_PAGES="+string(pages))
		})
	}
}

// cookieLine is c's cookies for the site at base, as the scripts of e2e/
// take them (E2E_COOKIE); empty for nobody signed in.
func cookieLine(base string, c *http.Client) string {
	u, err := url.Parse(base)
	if err != nil || c.Jar == nil {
		return ""
	}
	var out []string
	for _, k := range c.Jar.Cookies(u) {
		out = append(out, k.Name+"="+k.Value)
	}
	return strings.Join(out, "; ")
}
