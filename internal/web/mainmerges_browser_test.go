package web

import (
	"os"
	"testing"
)

// TestMainMergesFitBrowser measures the newest merges in main's block in a
// real browser (e2e/mainmerges.mjs): a merge over a day old carries a full
// date, which must never squeeze its title into a few letters a line. It runs
// only with MERGEPACE_E2E=1 (e2e/README.md).
func TestMainMergesFitBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	w := newWebTest(t) // no sign-in: the gallery draws the block
	runE2E(t, "mainmerges.mjs", "E2E_BASE="+w.Srv.URL)
}
