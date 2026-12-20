package oauth

import (
	"strings"
	"testing"
)

// The OAuth pages use the app's look: palette.css and tokens.css (the colours)
// load before app.css (which only uses them), as on every other page. It
// renders the pages rather than reading their parse trees: html/template
// rewrites a tree the first time it renders, so reading one beside a test
// that renders it was a data race under -race on main.
func TestPagesLinkTokensBeforeApp(t *testing.T) {
	t.Parallel()
	pages := map[string]func(*strings.Builder) error{
		"sign in again": func(b *strings.Builder) error { return signInAgainPage.Execute(b, "/login") },
		"connect": func(b *strings.Builder) error {
			return consentPage.Execute(b, map[string]any{"User": "octo", "App": "app", "Host": "example.test", "Params": map[string]string{}})
		},
	}
	for name, render := range pages {
		var b strings.Builder
		if err := render(&b); err != nil {
			t.Fatalf("%s page: %v", name, err)
		}
		page := b.String()
		pal, tok, app := strings.Index(page, "/static/palette.css"), strings.Index(page, "/static/tokens.css"), strings.Index(page, "/static/app.css")
		if pal < 0 || tok < pal || app < tok {
			t.Errorf("%s page: palette.css (at %d), tokens.css (at %d) and app.css (at %d) must load in that order", name, pal, tok, app)
		}
	}
}
