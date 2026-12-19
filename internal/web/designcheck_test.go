package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// Checks that keep pages on the app design (docs/design/app, "Keeping later
// work on this design"): they run over every built-in template.

func templateSources(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	names, err := fs.Glob(templateFS, "templates/*.html")
	if err != nil || len(names) == 0 {
		t.Fatalf("no templates: %v", err)
	}
	for _, n := range names {
		b, err := fs.ReadFile(templateFS, n)
		if err != nil {
			t.Fatal(err)
		}
		out[n] = string(b)
	}
	return out
}

// No inline styles: looks come from the shared parts and app.css, so every
// page stays one look in light and dark.
func TestTemplatesHaveNoInlineStyles(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`\sstyle=`)
	for n, src := range templateSources(t) {
		if re.MatchString(src) {
			t.Errorf("%s sets an inline style: use a part or a class in app.css", n)
		}
	}
}

// Every drawing says what it shows, or is hidden because the text beside it
// says it all.
func TestTemplateSVGsAreLabelledOrHidden(t *testing.T) {
	t.Parallel()
	re := regexp.MustCompile(`<svg\b[^>]*>`)
	for n, src := range templateSources(t) {
		for _, tag := range re.FindAllString(src, -1) {
			if !strings.Contains(tag, `aria-hidden="true"`) && !(strings.Contains(tag, `role="img"`) && strings.Contains(tag, "aria-label=")) {
				t.Errorf("%s: %s needs role=\"img\" with an aria-label, or aria-hidden=\"true\"", n, tag)
			}
		}
	}
}

// neverOnScreen is the design's "Never on screen" list.
var neverOnScreen = []string{"claim", "Paths", "head", "launcher", "set-aside", "host client", "start ID", "starter rules", "fresh base", "train", "tier"}

// The shared parts and their gallery use plain words only (the pages move
// to them issue by issue; each page's own App issue extends this list).
func TestPartsUsePlainWords(t *testing.T) {
	t.Parallel()
	src := templateSources(t)
	tags := regexp.MustCompile(`<[^>]*>|\{\{[^}]*\}\}`)
	for _, n := range []string{"templates/parts.html", "templates/devparts.html"} {
		text, ok := src[n]
		if !ok {
			t.Errorf("%s is missing", n)
			continue
		}
		text = tags.ReplaceAllString(text, " ")
		for _, w := range neverOnScreen {
			if regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(w) + `s?\b`).MatchString(text) {
				t.Errorf("%s shows %q, a word the design keeps off screen", n, w)
			}
		}
	}
}
