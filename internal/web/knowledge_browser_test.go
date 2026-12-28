package web

import (
	"os"
	"testing"
)

// Adding on Knowledge with the keyboard only, in a real browser
// (e2e/knowledge.mjs): from the box to a saved rule and a recorded decision,
// and from the picker to a saved file.
func TestKnowledgeAddBrowser(t *testing.T) {
	if os.Getenv("MERGEPACE_E2E") != "1" {
		t.Skip("browser test: set MERGEPACE_E2E=1 (see e2e/README.md)")
	}
	t.Parallel()
	p, _ := pickSite(t, "docs/390.md", "docs/1280.md", "README.md")
	p.app.Launch.Store = &decisionsFake{}
	runE2E(t, "knowledge.mjs", "E2E_BASE="+p.srv.URL, "E2E_COOKIE="+cookieLine(p.srv.URL, p.c))
}
