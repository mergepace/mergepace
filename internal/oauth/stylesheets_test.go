package oauth

import (
	"strings"
	"testing"
)

// The OAuth pages use the app's look: palette.css and tokens.css (the colours)
// load before app.css (which only uses them), as on every other page.
// Not parallel: it reads the templates' parse trees, which html/template
// rewrites the first time a page is rendered, so it must not run beside the
// tests that render them (a data race under -race on main).
func TestPagesLinkTokensBeforeApp(t *testing.T) {
	for name, page := range map[string]string{"sign in again": signInAgainPage.Tree.Root.String(), "connect": consentPage.Tree.Root.String()} {
		pal, tok, app := strings.Index(page, "/static/palette.css"), strings.Index(page, "/static/tokens.css"), strings.Index(page, "/static/app.css")
		if pal < 0 || tok < pal || app < tok {
			t.Errorf("%s page: palette.css (at %d), tokens.css (at %d) and app.css (at %d) must load in that order", name, pal, tok, app)
		}
	}
}
