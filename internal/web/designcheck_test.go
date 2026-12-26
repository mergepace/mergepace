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

// designPages are the pages the page checks open, in a test server with one
// repository (acme/app).
var designPages = []string{"/", "/r/acme/app/today", "/r/acme/app/agents", "/r/acme/app/agents?open=builders", "/r/acme/app/agents?open=qa", "/r/acme/app/agents?open=sorter", "/r/acme/app/agents?open=connections", "/r/acme/app/agents?open=addagent", "/r/acme/app/agents?open=keys", "/r/acme/app/agents?open=z_known", "/r/acme/app/agents?open=z_team", "/r/acme/app/rules", "/r/acme/app/report", "/r/acme/app/report?open=rp1", "/r/acme/app/report?open=rp2", "/r/acme/app/report?open=rp3", "/r/acme/app/report?open=rp4", "/r/acme/app/report?open=rp5", "/r/acme/app/report?open=rp6", "/r/acme/app/report?open=rp7", "/r/acme/app/tasks", "/r/acme/app/tasks?open=acme/app/pr/7", "/r/acme/app/tasks?open=webhook", "/r/acme/app/tasks?open=errors", "/r/acme/app/knowledge", "/r/acme/app/security", "/r/acme/app/digest", "/r/acme/app/history", "/r/acme/app/rules/customize", "/r/acme/app/rules/loaded", "/r/acme/app/task/%2341", "/r/acme/app/pr/7",
	"/w/acme", "/w/acme/rules", "/w/acme/people", "/w/acme/projects", "/w/acme/team", "/o/acme/settings",
	"/find", "/find?q=budget&in=acme/app", "/needs", "/settings", "/settings?repo=acme/app", "/settings?repo=acme/app&open=told", "/settings?repo=acme/app&open=changes", "/settings?repo=acme/app&open=setup", "/settings?repo=acme/app&open=data", "/settings?repo=acme/app&open=leave", "/settings?open=signin", "/settings?open=help", "/admin", "/admin/workspaces", "/admin/log", "/admin/server", "/admin/weak-spots", "/dev/parts", "/dev/messages"}

// knownWords are "Never on screen" words pages still show today, page by
// page. Each page's own App issue removes its line; this list only shrinks:
// a word listed here that the page no longer shows fails the test, so the
// line is removed in the same pull request.
var knownWords = map[string][]string{
	"/r/acme/app/rules":           {"claim", "Paths", "fresh base"},
	"/r/acme/app/rules/customize": {"Paths"},
	"/r/acme/app/rules/loaded":    {"Paths"},
	"/admin/workspaces":           {"launcher"},
}

var (
	engineerFold = regexp.MustCompile(`(?s)<details\b[^>]*>\s*<summary[^>]*>\s*For engineers.*?</details>`)
	pageMarkup   = regexp.MustCompile(`(?s)<script.*?</script>|<style.*?</style>|<[^>]*>`)
	filledButton = regexp.MustCompile(`<(?:button|a|summary)\b[^>]*class="[^"]*\bprimary\b`)
)

// shownWords is the "Never on screen" words a page shows, outside a "For
// engineers" fold.
func shownWords(page string) []string {
	text := pageMarkup.ReplaceAllString(engineerFold.ReplaceAllString(page, ""), " ")
	var out []string
	for _, w := range neverOnScreen {
		if regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(w) + `s?\b`).MatchString(text) {
			out = append(out, w)
		}
	}
	return out
}

// Every page: one h1, at most one filled button, and plain words outside the
// "For engineers" fold (docs/design/app, "Keeping later work on this
// design", item 3).
func TestPagesFollowTheDesign(t *testing.T) {
	t.Parallel()
	srv := appServer(t, "mergepace-x")
	for _, p := range designPages {
		code, body := get(t, srv.Client(), srv.URL+p)
		if code != 200 {
			t.Errorf("%s: %d", p, code)
			continue
		}
		if n := strings.Count(body, "<h1"); n != 1 {
			t.Errorf("%s has %d h1, want 1", p, n)
		}
		// The gallery shows parts side by side (a needs-you item and a
		// dialog each have their one filled button), so it is exempt.
		if n := len(filledButton.FindAllString(body, -1)); n > 1 && p != "/dev/parts" && p != "/dev/messages" {
			t.Errorf("%s has %d filled buttons, want at most 1", p, n)
		}
		known := map[string]bool{}
		for _, w := range knownWords[p] {
			known[w] = true
		}
		for _, w := range shownWords(body) {
			if !known[w] {
				t.Errorf("%s shows %q, a word the design keeps off screen (or inside a \"For engineers\" fold)", p, w)
			}
			delete(known, w)
		}
		for w := range known {
			t.Errorf("%s no longer shows %q: remove it from knownWords", p, w)
		}
	}
}

// The words check skips the "For engineers" fold and markup, and finds the
// words in text.
func TestFilledButtonCheck(t *testing.T) {
	t.Parallel()
	page := `<button class="primary">A</button><a class="button primary" href="/">B</a><summary class="button primary">C</summary><button class="secondary">D</button>`
	if n := len(filledButton.FindAllString(page, -1)); n != 3 {
		t.Errorf("found %d filled buttons, want 3 (button, link, summary)", n)
	}
}

func TestShownWordsCheck(t *testing.T) {
	t.Parallel()
	page := `<p class="claim-x">Mergepace hands out tasks.</p><details class="ui-fold"><summary>For engineers: files</summary>Paths: internal/x</details><p>The launcher started.</p>`
	if got := strings.Join(shownWords(page), ","); got != "launcher" {
		t.Errorf("shownWords = %q, want launcher only", got)
	}
}
