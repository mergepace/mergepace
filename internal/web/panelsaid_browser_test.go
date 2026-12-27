package web

import (
	"os"
	"testing"
)

// TestPanelSaysItBrowser presses buttons in side panels in a real browser
// (e2e/panelsaid.mjs): what failed, or was saved, is said in the panel and has
// the focus; Pause and Go away on Today; the shade behind a panel; and a
// phone's tabs. It runs only with MERGEPACE_E2E=1 (e2e/README.md).
func TestPanelSaysItBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	p := newPanelSite(t)
	runE2E(t, "panelsaid.mjs", "E2E_BASE="+p.srv.URL, "E2E_COOKIE="+cookieLine(p.srv.URL, p.c))
}
