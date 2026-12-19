package web

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// The UI design ("Rules for every screen"): no page carries its own styles,
// and button and a.button share one shape.
func TestNoPageStylesAndOneButtonShape(t *testing.T) {
	t.Parallel()

	// No template carries inline styles (the report's bars are SVG
	// attributes), so the CSP needn't allow them.
	all, err := filepath.Glob("templates/*.html")
	if err != nil || len(all) == 0 {
		t.Fatalf("templates: %v", err)
	}
	for _, path := range all {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, bad := range []string{"<style", "style="} {
			if strings.Contains(string(b), bad) {
				t.Errorf("%s has %q: move it to static/app.css", path, bad)
			}
		}
	}
	for _, name := range []string{"signin.html", "clilogin.html"} {
		b, err := os.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), `{{template "headcommon"}}`) {
			t.Errorf("%s doesn't use the shared head (headcommon, in layout.html)", name)
		}
		if strings.Contains(string(b), "<link rel=\"stylesheet\"") || strings.Contains(string(b), "<script") {
			t.Errorf("%s loads styles or scripts itself: headcommon does it", name)
		}
	}
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), "button, a.button, summary.button {") {
		t.Error("button and a.button must share one rule")
	}
	// Sign-in after the restyle (#1154): spacing above the password button,
	// and a tall enough GitHub link on phones.
	for _, want := range []string{"body.plain.signin form button { margin-top: 20px; }", "min-height: 48px; border-radius: 10px; background: var(--ink);"} {
		if !strings.Contains(string(css), want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
	for _, want := range []string{"button.primary, a.button.primary", "button.danger, a.button.danger"} {
		if !strings.Contains(string(css), want) {
			t.Errorf("app.css lacks %q", want)
		}
	}
}

// Status colours come from the theme (#3000): a hex colour set directly on
// .bad, .status.* or .tile.bad stays the light theme's in the dark theme,
// where it fails contrast. Hex values belong in the :root blocks only.
func TestStatusColoursUseTheTheme(t *testing.T) {
	t.Parallel()

	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range hexStatusRules(string(css)) {
		t.Errorf("app.css sets a hex colour: %s (use var(--bad), var(--warn), var(--ok) and their -bg, from tokens.css)", r)
	}

	// The check itself: it catches a hex colour on each kind of rule, also
	// inside a media block, and leaves :root and other rules alone.
	sample := `:root { --bad: #b3261e; }
@media (prefers-color-scheme: dark) { :root { --bad: #f2a29c; } .status.ok { color: #8fd6b4; } }
/* .bad { color: #000; } */
.bad { color: #cf222e; }
.status.warn { background: #fdf3e1; color: var(--warn); }
.tile.bad .lbl, .other { border-color: #CF222E; }
.card.status.bad h2::before { background: var(--bad); }
.badge, .status-line { color: #123456; }
.good { color: #1a7f37; }`
	got := hexStatusRules(sample)
	want := []string{".status.ok", ".bad", ".status.warn", ".tile.bad .lbl, .other"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("hexStatusRules = %q, want %q", got, want)
	}
}

var (
	cssComment   = regexp.MustCompile(`(?s)/\*.*?\*/`)
	cssRule      = regexp.MustCompile(`([^{};]+)\{([^{}]*)\}`)
	statusSel    = regexp.MustCompile(`\.(bad|status)(?:[^\w-]|$)`)
	cssHexColour = regexp.MustCompile(`#[0-9a-fA-F]{3,8}\b`)
)

// hexStatusRules returns the selectors of rules outside :root that style
// .bad, .status or .tile.bad with a hex colour.
func hexStatusRules(css string) []string {
	css = cssComment.ReplaceAllString(css, "")
	var out []string
	for _, m := range cssRule.FindAllStringSubmatch(css, -1) {
		sel := strings.TrimSpace(m[1])
		if sel == ":root" || !statusSel.MatchString(sel) {
			continue
		}
		if cssHexColour.MatchString(m[2]) {
			out = append(out, sel)
		}
	}
	return out
}

// Tap targets and steppers (UI design, "Patterns for every page" item 8;
// #3040): every control is at least 44px to tap at every width (checkboxes
// and radios through their label, folds through their summary), no rule
// makes one smaller, and a stepper's −, value and + never wrap apart.
func TestTapTargetsAndSteppers(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	rules := parseCSS(string(b))

	// Outside any @media block, so they hold at 320px and at 1280px.
	tall := map[string]bool{}
	for _, r := range rules {
		if r.media == "" && r.decl["min-height"] == "44px" {
			for _, s := range r.selectors {
				tall[s] = true
			}
		}
	}
	for _, want := range []string{`button`, `a.button`, `summary.button`, `summary`, `select`, `textarea`,
		`label:has(> input[type="checkbox"])`, `label:has(> input[type="radio"])`} {
		if !tall[want] {
			t.Errorf("app.css: %s has no min-height: 44px at every width", want)
		}
	}

	// The tap rule never changes how a page lays out its own labels
	// (#3295 review): a checkbox/radio label's display is set only inside
	// :where(), which has no weight, so the plain pages' one-per-line labels
	// (CLI sign-in, device) and .rule's grid labels win over it.
	var flexLabels bool
	for _, r := range rules {
		d, ok := r.decl["display"]
		if !ok {
			continue
		}
		for _, s := range r.selectors {
			if !strings.Contains(s, `label:has(> input[type="checkbox"])`) && !strings.Contains(s, `label:has(> input[type="radio"])`) {
				continue
			}
			if !strings.HasPrefix(s, ":where(") {
				t.Errorf("app.css: %s sets display: %s with weight, so it overrides a page's own label layout; put it inside :where()", s, d)
			} else if d == "inline-flex" && r.media == "" {
				flexLabels = true
			}
		}
	}
	if !flexLabels {
		t.Error("app.css: no :where(label:has(...)) { display: inline-flex } rule lines up a label's box and text")
	}
	for sel, want := range map[string]string{`body.plain label`: "block", `.rule label`: "grid"} {
		var got bool
		for _, r := range rules {
			for _, s := range r.selectors {
				if s == sel && r.media == "" && r.decl["display"] == want {
					got = true
				}
			}
		}
		if !got {
			t.Errorf("app.css: %s is no longer display: %s at every width", sel, want)
		}
	}

	// No rule, at any width, sets a smaller min-height or a fixed height on
	// a control or a checkbox/radio label.
	control := regexp.MustCompile(`(^|[\s>+~(])(button|summary|select|textarea|label|input(?:\[type="(?:number|text|search|email|url|password)"\])?)([.:\[#\s]|$)`)
	px := regexp.MustCompile(`^(\d+(?:\.\d+)?)px$`)
	for _, r := range rules {
		for _, s := range r.selectors {
			if !control.MatchString(s) {
				continue
			}
			for _, prop := range []string{"min-height", "height"} {
				m := px.FindStringSubmatch(r.decl[prop])
				if m == nil {
					continue
				}
				if n, _ := strconv.ParseFloat(m[1], 64); n < 44 && !strings.Contains(s, `input[type="checkbox"]`) && !strings.Contains(s, `input[type="radio"]`) {
					t.Errorf("app.css: %s sets %s: %s, under 44px", s, prop, r.decl[prop])
				}
			}
		}
	}

	// A stepper stays on one line at every width: the group doesn't wrap,
	// and neither do its buttons and value.
	for _, group := range []string{`.set-control > [role="group"]:has(> strong)`} {
		var nowrap, items bool
		for _, r := range rules {
			if r.media != "" {
				continue
			}
			for _, s := range r.selectors {
				if s == group && r.decl["flex-wrap"] == "nowrap" && strings.HasPrefix(r.decl["display"], "inline-flex") {
					nowrap = true
				}
				if strings.HasPrefix(s, group+" >") && r.decl["white-space"] == "nowrap" && r.decl["flex"] == "none" {
					items = true
				}
			}
		}
		if !nowrap || !items {
			t.Errorf("app.css: stepper %s can wrap (group nowrap %v, items nowrap %v)", group, nowrap, items)
		}
	}
}

// The parser itself: rules inside @media are marked, comments are skipped,
// selectors split on commas outside brackets and parentheses.
func TestParseCSS(t *testing.T) {
	t.Parallel()

	got := parseCSS(`/* a { color: red; } */
a, label:has(> input[type="a,b"]) { min-height: 44px; color: red }
@media (max-width: 599px) { button { min-height: 40px; } }
summary { padding: 0; }`)
	if len(got) != 3 {
		t.Fatalf("got %d rules: %+v", len(got), got)
	}
	if strings.Join(got[0].selectors, "|") != `a|label:has(> input[type="a,b"])` || got[0].decl["min-height"] != "44px" || got[0].decl["color"] != "red" || got[0].media != "" {
		t.Errorf("first rule: %+v", got[0])
	}
	if got[1].media != "@media (max-width: 599px)" || got[1].selectors[0] != "button" || got[1].decl["min-height"] != "40px" {
		t.Errorf("media rule: %+v", got[1])
	}
	if got[2].selectors[0] != "summary" || got[2].media != "" {
		t.Errorf("last rule: %+v", got[2])
	}
}

type parsedRule struct {
	media     string
	selectors []string
	decl      map[string]string
}

// parseCSS reads app.css's rules, one level of @media deep (all it uses).
func parseCSS(css string) []parsedRule {
	css = cssComment.ReplaceAllString(css, "")
	var out []parsedRule
	var walk func(s, media string)
	walk = func(s, media string) {
		for {
			open := strings.IndexByte(s, '{')
			if open < 0 {
				return
			}
			prelude := strings.TrimSpace(s[:open])
			depth, end := 1, open+1
			for ; end < len(s) && depth > 0; end++ {
				switch s[end] {
				case '{':
					depth++
				case '}':
					depth--
				}
			}
			body := s[open+1 : end-1]
			if strings.HasPrefix(prelude, "@") {
				walk(body, prelude)
			} else {
				r := parsedRule{media: media, decl: map[string]string{}}
				for _, sel := range splitTop(prelude, ',') {
					r.selectors = append(r.selectors, strings.TrimSpace(sel))
				}
				for _, d := range splitTop(body, ';') {
					if k, v, ok := strings.Cut(d, ":"); ok {
						r.decl[strings.TrimSpace(k)] = strings.TrimSpace(v)
					}
				}
				out = append(out, r)
			}
			s = s[end:]
		}
	}
	walk(css, "")
	return out
}

// splitTop splits s on sep outside brackets, parentheses and quotes.
func splitTop(s string, sep byte) []string {
	var out []string
	depth, start := 0, 0
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '(' || c == '[':
			depth++
		case c == ')' || c == ']':
			depth--
		case c == sep && depth == 0:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if rest := strings.TrimSpace(s[start:]); rest != "" {
		out = append(out, s[start:])
	}
	return out
}

// A text box with an error gets the same red edge as an input (#3271), and
// the one refresh on Customize leaves a form someone is typing in alone.
func TestTextareaErrorStyleAndSkipIfEditing(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(css), `textarea[aria-invalid="true"] { border-color: var(--bad); }`) {
		t.Error(`app.css must colour textarea[aria-invalid="true"] like input`)
	}
	js, err := os.ReadFile("static/app.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(js), "data-skip-if-editing") || !strings.Contains(string(js), "shouldSwap = false") {
		t.Error("app.js must skip a marked refresh while the form is being typed in")
	}
}

// The sign-in and worker pages use the shared components (#4150): no
// hand-made banner, empty state or table, and every radio is a choice card.
func TestSignInPagesUseSharedComponents(t *testing.T) {
	t.Parallel()

	for _, name := range []string{"signin.html", "clilogin.html"} {
		b, err := os.ReadFile("templates/" + name)
		if err != nil {
			t.Fatal(err)
		}
		src := string(b)
		for _, bad := range []string{`class="problem"`, `class="done"`, `class="ok"`, `class="ask"`, `<table`} {
			if name == "clilogin.html" && bad == `class="ask"` {
				continue // the approve prompt has two forms: no shared piece covers it
			}
			if strings.Contains(src, bad) {
				t.Errorf("%s has a hand-made %s: use the shared notice or table", name, bad)
			}
		}
		if n, c := strings.Count(src, `type="radio"`), strings.Count(src, `<label class="choice"><input type="radio"`); n != c {
			t.Errorf("%s has %d radios and %d choice cards: make each radio a choice card", name, n, c)
		}
	}
}

// Choice cards keep their grid on the plain pages (#4406 review): the plain
// pages' label rules (body.plain label, body.plain.signin label) outweigh
// .choice, so a body.plain label.choice rule at every width, after all of
// them, puts back the grid and drops their margin and font size.
func TestPlainPagesKeepChoiceCards(t *testing.T) {
	t.Parallel()

	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	rules := parseCSS(string(b))
	fix, lastLabel := -1, -1
	for i, r := range rules {
		for _, s := range r.selectors {
			switch {
			case s == "body.plain label.choice":
				if r.media == "" && r.decl["display"] == "grid" && r.decl["margin"] == "0" && r.decl["font-size"] == "inherit" {
					fix = i
				}
			case strings.HasPrefix(s, "body.plain") && strings.HasSuffix(s, " label"):
				lastLabel = i
			}
		}
	}
	if fix < 0 {
		t.Fatal("app.css: no body.plain label.choice { display: grid; margin: 0; font-size: inherit } rule: the role cards on Sign in a worker lose their grid")
	}
	if fix < lastLabel {
		t.Errorf("app.css: body.plain label.choice comes before a body.plain label rule (rule %d before %d), which then wins on a tie", fix, lastLabel)
	}
}

// The page's Content-Security-Policy has no 'unsafe-eval', and htmx builds a
// function from a trigger filter, an hx-on attribute or a js: value, so each
// of them throws EvalError in the browser (#5655). No template may use one.
func TestTemplatesNeedNoEvaluatedText(t *testing.T) {
	t.Parallel()

	bad := regexp.MustCompile(`hx-trigger="[^"]*\[|hx-on[:\-:a-zA-Z]*=|hx-(?:vals|headers)=["']\s*js:`)
	files, err := filepath.Glob("templates/*.html")
	if err != nil || len(files) == 0 {
		t.Fatalf("no templates found: %v", err)
	}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if m := bad.FindString(string(b)); m != "" {
			t.Errorf("%s uses text htmx must evaluate, which the CSP blocks: %s", f, m)
		}
	}
	if !bad.MatchString(`<form hx-trigger="click[detail>0]">`) || !bad.MatchString(`<a hx-on:click="x()">`) || !bad.MatchString(`<a hx-vals='js:{a:1}'>`) {
		t.Fatal("the pattern misses a case it should catch")
	}
}
