package web

import (
	"os"
	"testing"

	"github.com/mergepace/mergepace/internal/replay"
)

// TestPanelLoadingBrowser presses a Report row in a real browser while its
// panel's answer is held back (e2e/panelloading.mjs): the panel opens at once
// with its title and "Reading…", a second press asks nothing again, and Close,
// Escape and Back each leave the right address (#1538). It runs only with
// MERGEPACE_E2E=1 (e2e/README.md).
func TestPanelLoadingBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	base, _ := reportSite(t, readyJob(&replay.Report{DefaultBranch: "main"}))
	runE2E(t, "panelloading.mjs", "E2E_BASE="+base)
}
