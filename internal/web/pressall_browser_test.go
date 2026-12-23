package web

import (
	"encoding/json"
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
			base, _ := url.Parse(srv.URL)
			var cookies []string
			if c.Jar != nil {
				for _, k := range c.Jar.Cookies(base) {
					cookies = append(cookies, k.Name+"="+k.Value)
				}
			}
			runE2E(t, "press.mjs", "E2E_BASE="+srv.URL, "E2E_COOKIE="+strings.Join(cookies, "; "), "E2E_PAGES="+string(pages))
		})
	}
}
