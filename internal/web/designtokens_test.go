package web

import (
	"io/fs"
	"os"
	"regexp"
	"strings"
	"testing"
)

// The app and mergepace.com share one palette (docs/design/app, "Look"):
// palette.css declares it with the website's values, light only, because the
// website copies the file as it is.
func TestTokensHaveWebsitePalette(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/palette.css")
	if err != nil {
		t.Fatal(err)
	}
	css := string(b)
	if strings.Contains(css, "@media") {
		t.Error("palette.css changes with the theme; dark values belong in tokens.css")
	}
	tok := cssTokens(css)
	want := map[string]string{
		"--pine": "#10241E", "--paper": "#F2F4F3", "--panel": "#E3E9E6", "--line": "#CBD3CF",
		"--go": "#1F6F5C", "--go-bright": "#3FBF8F", "--hold": "#D9961A", "--stop": "#B8432F",
		"--muted": "#4A5E57", "--body": "#33463F",
	}
	for k, v := range want {
		if !strings.EqualFold(tok[k], v) {
			t.Errorf("palette.css %s = %q, want %s", k, tok[k], v)
		}
	}
}

// Every colour lives in tokens.css; app.css only uses the variables.
func TestAppCSSHasNoColours(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := cssComment.ReplaceAllString(string(b), "")
	if m := regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`).FindAllString(css, -1); len(m) > 0 {
		t.Errorf("app.css has colour literals %v: define them in tokens.css", m)
	}
	for _, f := range []string{"static/palette.css", "static/tokens.css"} {
		t2, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range fixedColours(string(t2)) {
			t.Errorf("%s sets a colour outside :root: %s", f, d)
		}
	}
}

// Pages link palette.css, then tokens.css, then app.css, so each can use the
// variables of the one before.
func TestLayoutLinksTokensBeforeApp(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("templates/layout.html")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	pal, tok, app := strings.Index(s, `{{static "palette.css"}}`), strings.Index(s, `{{static "tokens.css"}}`), strings.Index(s, `{{static "app.css"}}`)
	if pal < 0 || tok < pal || app < tok {
		t.Errorf("layout.html must link palette.css (at %d), tokens.css (at %d), app.css (at %d) in that order", pal, tok, app)
	}
}

// Fonts are self-hosted: every url() in palette.css is an embedded file.
func TestTokenFontFilesExist(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/palette.css")
	if err != nil {
		t.Fatal(err)
	}
	urls := regexp.MustCompile(`url\(([^)]+)\)`).FindAllStringSubmatch(string(b), -1)
	if len(urls) == 0 {
		t.Fatal("palette.css loads no fonts")
	}
	static, _ := fs.Sub(staticFS, "static")
	for _, u := range urls {
		name := strings.Trim(u[1], `"'`)
		if strings.Contains(name, "//") {
			t.Errorf("font %s comes from another site", name)
			continue
		}
		if _, err := fs.Stat(static, name); err != nil {
			t.Errorf("font %s is not in static/: %v", name, err)
		}
	}
}

// templateColour finds a fixed colour in a template: a hex, rgb() or hsl()
// value in an inline SVG's fill, stroke or stop-color, or in a style value.
var templateColour = regexp.MustCompile(`(?i)(?:fill|stroke|stop-color|color|background(?:-color)?)\s*[=:]\s*["']?\s*(?:#[0-9a-f]{3,8}\b|(?:rgb|hsl)a?\()`)

// Templates set no colours of their own: every colour comes from
// palette.css and tokens.css, so light and dark stay one set.
func TestTemplatesHaveNoColourLiterals(t *testing.T) {
	t.Parallel()
	names, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil || len(names) == 0 {
		t.Fatalf("no templates: %v", err)
	}
	for _, n := range names {
		b, err := fs.ReadFile(templateFS, n)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range templateColour.FindAllString(string(b), -1) {
			t.Errorf("%s sets a fixed colour %q: use a class whose colour comes from tokens.css", n, m)
		}
	}
}

// The check itself catches each kind and leaves links and ids alone.
func TestTemplateColourCheck(t *testing.T) {
	t.Parallel()
	sample := `<rect fill="#1f6f5c"/><path stroke='#FFF'/><stop stop-color="rgb(1,2,3)"/><p data-x="color: hsl(0 0% 0%)">` +
		`<a href="#add">x</a><svg><use href="#face"/></svg><rect fill="currentColor"/>`
	if got := templateColour.FindAllString(sample, -1); len(got) != 4 {
		t.Errorf("found %q, want the 4 colours and not the links", got)
	}
}

// Headings and big numbers use the display face (docs/design/app, "Look").
func TestHeadingsUseDisplayType(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := cssComment.ReplaceAllString(string(b), "")
	for _, sel := range []string{"h1, h2, h3", ".ui-row-side strong"} {
		re := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(sel) + `\s*\{[^}]*font-family:\s*var\(--display\)`)
		if !re.MatchString(css) {
			t.Errorf("app.css: %q should set font-family: var(--display)", sel)
		}
	}
}
