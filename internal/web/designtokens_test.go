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
			t.Errorf("tokens.css %s = %q, want %s", k, tok[k], v)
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
