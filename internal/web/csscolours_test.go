package web

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// Colours in app.css come from the variables at the top (:root and the dark
// :root), so both themes stay one set (#4157). A fixed hex, rgb(), hsl() or
// named colour anywhere else fails here. A box-shadow's black is allowed: a
// shadow is not a theme colour.
func TestCSSNoFixedColours(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range fixedColours(string(b)) {
		t.Errorf("app.css sets a fixed colour outside :root: %s (use a variable from tokens.css)", d)
	}
}

// The check itself: it catches each kind of fixed colour, also inside a media
// block, and leaves the variable blocks, comments, selectors, shadows and
// var() or currentColor values alone.
func TestCSSFixedColourCheck(t *testing.T) {
	t.Parallel()
	sample := `:root { --bg: #fafaf8; }
@media (prefers-color-scheme: dark) { :root { --bg: #121211; } .a { color: #8fd6b4; } }
/* .x { color: #000; } */
.b { color: #cf222e; }
.c { background: rgb(1, 2, 3); border-color: hsl(0 0% 50%); }
.d { color: white; }
.red, .e:not(.red) { color: var(--fg); background: transparent; border: 1px solid currentColor; }
.f { box-shadow: 0 8px 24px rgba(0,0,0,.08); }
a[href="#top"] { fill: url(#arrow); }`
	got := fixedColours(sample)
	want := []string{"color: #8fd6b4", "color: #cf222e", "background: rgb(1, 2, 3)", "border-color: hsl(0 0% 50%)", "color: white"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("fixedColours = %q, want %q", got, want)
	}
}

var (
	cssVarBlock   = regexp.MustCompile(`:root[^{]*\{[^}]*\}`)
	cssBody       = regexp.MustCompile(`\{([^{}]*)\}`)
	cssFixedValue = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b|\b(?:rgba?|hsla?)\(|(?:^|[\s,])(?:white|black|red|green|blue|gray|grey|silver|navy|teal|maroon|orange|yellow|purple|pink|brown|aqua|cyan|lime|olive|fuchsia|magenta|gold|indigo|violet|crimson)(?:[\s,;!]|$)`)
)

// fixedColours returns the declarations in app.css, outside the :root blocks,
// that set a hex, rgb(), hsl() or named colour (box-shadow aside).
func fixedColours(css string) []string {
	css = cssComment.ReplaceAllString(css, "")
	css = cssVarBlock.ReplaceAllString(css, "")
	var out []string
	for _, m := range cssBody.FindAllStringSubmatch(css, -1) {
		for _, decl := range strings.Split(m[1], ";") {
			prop, value, ok := strings.Cut(decl, ":")
			if !ok || strings.TrimSpace(prop) == "box-shadow" {
				continue
			}
			if cssFixedValue.MatchString(value) {
				out = append(out, strings.TrimSpace(decl))
			}
		}
	}
	return out
}
