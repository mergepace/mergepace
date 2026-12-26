package web

import (
	"io"
	"log/slog"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
)

// renderPart renders one shared component (#4133) with data.
func renderPart(t *testing.T, name string, data any) string {
	t.Helper()
	app, err := New(nil, config.Default(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	if err := app.pageTemplates("account").ExecuteTemplate(&b, name, data); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func wantAll(t *testing.T, got string, want ...string) {
	t.Helper()
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing %q in:\n%s", w, got)
		}
	}
}

func TestStatusCard(t *testing.T) {
	t.Parallel()
	got := renderPart(t, "statuscard", &uiStatus{
		Tone: toneWarn, Title: "5 things need you", Text: "Everything else runs: tests pass on main.",
		Action: &uiAction{Label: "Pause everything…", Href: "#pause", Primary: true},
		Link:   &uiAction{Label: "Why didn't an agent start?", Href: "/docs/troubleshooting"},
	})
	wantAll(t, got,
		`<section class="status-card warn" role="status" aria-labelledby="status-card-title">`,
		`<h2 id="status-card-title">5 things need you</h2>`,
		`<p>Everything else runs: tests pass on main.</p>`,
		`<a class="button primary ui-act" href="#pause">Pause everything…</a>`,
		`<a href="/docs/troubleshooting">Why didn&#39;t an agent start?</a>`)
	if renderPart(t, "statuscard", (*uiStatus)(nil)) != "" {
		t.Error("a missing status card should render nothing")
	}
}

func TestRows(t *testing.T) {
	t.Parallel()
	got := renderPart(t, "rows", []uiRow{
		{Title: "PR #3021 can't merge: it needs 2 reviewer agents", Href: "/pr/3021",
			Line: "Both reviewers run as one account.", Pill: &uiPill{Text: "Needs you", Tone: toneWarn},
			Action: &uiAction{Label: "Pick an account", Href: "/r/acme/app/agents#reviewers"}},
		{Title: "Agent starts a day 200 → 1,000", Line: "Agents › How much · Thu, 3:02 PM",
			Action: &uiAction{Label: "Undo", Post: "/r/acme/app/settings-change", Fields: []uiField{{Name: "id", Value: "7"}}, Aria: "Undo: agent starts a day 200 → 1,000"}},
		{Title: "Nothing else"},
	})
	wantAll(t, got,
		`<ul class="ui-rows">`,
		`<span class="ui-row-title"><a href="/pr/3021">PR #3021 can&#39;t merge: it needs 2 reviewer agents</a></span>`,
		`<span class="ui-row-line">Both reviewers run as one account.</span>`,
		`<span class="ui-pill warn">Needs you</span>`,
		`<a class="button ui-act" href="/r/acme/app/agents#reviewers">Pick an account</a>`,
		`<form method="post" action="/r/acme/app/settings-change" hx-post="/r/acme/app/settings-change" hx-target="this" hx-swap="outerHTML" hx-sync="this:drop" class="ui-act"><input type="hidden" name="id" value="7"><button type="submit" aria-label="Undo: agent starts a day 200 → 1,000">Undo</button></form>`,
		`<li class="ui-row"><div class="ui-row-main"><span class="ui-row-title">Nothing else</span></div></li>`)
	if strings.Count(got, `class="ui-row-side"`) != 2 {
		t.Errorf("a row with no pill and no action has no side part:\n%s", got)
	}
	if renderPart(t, "rows", []uiRow(nil)) != "" {
		t.Error("no rows should render nothing")
	}
}

// The classes the templates and the choice-card markup use are styled,
// in light and dark alike (colours only from the shared variables).
func TestComponentStyles(t *testing.T) {
	t.Parallel()
	css, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	s := string(css)
	i := strings.Index(s, "/* Shared components (#4133)")
	if i < 0 {
		t.Fatal(`app.css lacks the "Shared components (#4133)" section`)
	}
	for _, sel := range []string{".status-card {", ".status-card.warn {", ".status-card.bad {", ".status-card.ok {", ".ui-rows {", ".ui-row {", ".ui-row-line {", ".ui-pill {", ".choices {", ".choice {", ".choice:has(input:checked) {"} {
		if !strings.Contains(s[i:], sel) {
			t.Errorf("app.css lacks %s", sel)
		}
	}
	for _, line := range strings.Split(s[i:], "\n") {
		if strings.Contains(line, "#") && !strings.Contains(line, "/*") && !strings.HasPrefix(strings.TrimSpace(line), "*") && !strings.Contains(line, "content:") {
			t.Errorf("a component colour is fixed instead of a variable (breaks dark): %s", line)
		}
	}
}

func TestPartTwoComponents(t *testing.T) {
	t.Parallel()
	wantAll(t, renderPart(t, "notice", &uiNotice{Tone: toneBad, Text: "Nothing was saved: the rules changed.", Action: &uiAction{Label: "Reload", Href: "?"}}),
		`<div class="ui-notice bad" role="alert"><p>Nothing was saved: the rules changed.</p><a class="button ui-act" href="?">Reload</a></div>`)
	wantAll(t, renderPart(t, "notice", &uiNotice{Tone: toneOK, Text: "Merging resumed."}), `role="status"`, `<p>Merging resumed.</p></div>`)
	wantAll(t, renderPart(t, "looser", &uiLooser{ID: "most", Lines: []string{"Most agents at once 10 → 20"},
		Use: &uiAction{Label: "Use it", Post: "/r/acme/app/settings", Fields: []uiField{{Name: "confirm", Value: "1"}}, Primary: true}, Keep: &uiAction{Label: "Keep it as it is", Href: "?"}}),
		`<div class="ui-looser" role="group" aria-labelledby="most-title" tabindex="-1" data-focus><p class="ui-looser-title" id="most-title">Looser:</p><ul><li>Most agents at once 10 → 20</li></ul>`,
		`<input type="hidden" name="confirm" value="1"><button type="submit" class="primary">Use it</button>`, `>Keep it as it is</a>`)
	wantAll(t, renderPart(t, "saved", &uiSaved{What: "Agent starts a day 200 → 1,000", Undo: &uiAction{Label: "Undo", Post: "/undo"}}),
		`<div class="ui-saved" role="status"><span>Saved: Agent starts a day 200 → 1,000</span><form method="post" action="/undo"`)
	wantAll(t, renderPart(t, "empty", &uiEmpty{Text: "No agents yet.", Action: &uiAction{Label: "Add an agent", Href: "/agents?open=addagent", Primary: true}}),
		`<div class="ui-empty"><p>No agents yet.</p><p><a class="button primary ui-act" href="/agents?open=addagent">Add an agent</a></p></div>`)
	wantAll(t, renderPart(t, "skeleton", nil), `<ul class="ui-skeleton" aria-busy="true" aria-label="Loading">`)
	got := renderPart(t, "table", &uiTable{Caption: "This week", Head: []string{"Agent", "Merged"}, Rows: textRows([][]string{{"builder-a", "12"}}), Num: []int{1}})
	wantAll(t, got, `<caption>This week</caption>`, `<th scope="col">Agent</th><th scope="col" class="num">Merged</th>`, `<td>builder-a</td><td class="num">12</td>`)
	for _, name := range []string{"notice", "looser", "saved", "empty", "table"} {
		if out := renderPart(t, name, nil); out != "" {
			t.Errorf("%s with no data rendered %q, want nothing", name, out)
		}
	}
}

// The components use the scales (#4146). Fixed colours are checked in
// TestCSSNoFixedColours (csscolours_test.go).
func TestComponentsUseScales(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile("static/app.css")
	if err != nil {
		t.Fatal(err)
	}
	css := regexp.MustCompile(`(?s)/\*.*?\*/`).ReplaceAllString(string(b), "")
	comp := css[strings.Index(css, ".status-card {"):]
	for _, m := range regexp.MustCompile(`(?:^|[;{\s])padding(?:-[a-z]+)?:\s*([^;}]+)`).FindAllStringSubmatch(comp, -1) {
		v := strings.TrimSpace(m[1])
		if v != "0" && !strings.Contains(v, "var(--sp-") {
			t.Errorf("components: padding: %s is off the scale; use --sp-* variables", v)
		}
	}
	for _, m := range regexp.MustCompile(`(font-size|border-radius):\s*([^;}]+)`).FindAllStringSubmatch(comp, -1) {
		if !strings.HasPrefix(strings.TrimSpace(m[2]), "var(--") && m[2] != "50%" {
			t.Errorf("components: %s: %s is off the scale; use a --fs-* or --r-* variable", m[1], m[2])
		}
	}
}

// A row takes a second, quieter action, a title with local times, a New
// mark, data attributes, a note and more content of its own (#4147).
func TestRowExtras(t *testing.T) {
	t.Parallel()
	got := renderPart(t, "row", uiRow{
		Title: "Budget used up until 21 Nov 14:20 UTC.", Times: true, New: true,
		Pill: &uiPill{Text: "! Needs you", Tone: toneWarn}, Data: []uiField{{Name: "kind", Value: "budget"}, {Name: "open", Value: "true"}},
		ID: "r1", Note: uiMsg{}.Bad("It failed."), Extra: "<p>more</p>",
		Also:   []*uiAction{{Label: "Keep it", Post: "/keep", Target: "#notes", Fields: []uiField{{Name: "id", Value: "7"}}}},
		Action: &uiAction{Label: "Open", Href: "/x"},
	})
	wantAll(t, got, `<li class="ui-row" id="r1" data-kind="budget" data-open="true">`, `<span class="ui-pill">New</span>`,
		`<time datetime="`, `ui-notice bad`, `<p>more</p>`, `hx-target="#notes"`, `>Keep it</button>`,
		`ui-pill warn">! Needs you`)
	if strings.Index(got, "Keep it") > strings.Index(got, ">Open</a>") {
		t.Error("the second action must come before the main one")
	}
	plain := renderPart(t, "ui-action", &uiAction{Label: "Go", Post: "/go", Plain: true})
	if strings.Contains(plain, "hx-post") {
		t.Errorf("a plain button posts without htmx: %s", plain)
	}
}

// Setup, Account and Notifications are built from the shared components:
// no hand-made banner, radio list, Looser/Saved/Undo block, empty state or
// table is left in their templates (#4147).
func TestSetupAccountNotificationsUseSharedComponents(t *testing.T) {
	t.Parallel()
	hand := regexp.MustCompile(`<p[^>]*class="[^"]*\b(?:card|problem|ok|error|error-card|empty)\b[^"]*"|<p[^>]*role="(?:alert|status|note)"|<div class="card empty|<ul class="rows|<ul class="card|<table|type="radio"|class="hint">(?:Nothing|Listing|Signing out everywhere needs|Deleting your)|<li><span class="what"|>Undo</button>|>Looser:|<div class="actions"><form`)
	for _, f := range []string{"setup", "account", "notifications"} {
		b, err := templateFS.ReadFile("templates/" + f + ".html")
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if strings.Contains(line, "{{/*") {
				continue
			}
			if m := hand.FindString(line); m != "" {
				t.Errorf("%s.html:%d still builds %q by hand; use the shared component", f, i+1, m)
			}
		}
	}
}

func TestUIActionFormOption(t *testing.T) {
	t.Parallel()
	got := renderPart(t, "ui-action", uiFormAction("Use it", "ask-form", "choice", "use"))
	wantAll(t, got, `<button type="submit" form="ask-form" class="ui-act" name="choice" value="use">Use it</button>`)
	if strings.Contains(got, "<form") {
		t.Errorf("form=\"id\" must not wrap its own form:\n%s", got)
	}
	// Post is ignored when Form is set: no nested form.
	a := uiFormAction("Save", "f", "", "")
	a.Post, a.Primary = "/x", true
	got = renderPart(t, "ui-action", a)
	wantAll(t, got, `<button type="submit" form="f" class="ui-act primary">Save</button>`)
	if strings.Contains(got, "<form") || strings.Contains(got, "name=") {
		t.Errorf("unexpected form or name:\n%s", got)
	}
	// name and value on a button that wraps its own form.
	a = uiPostAction("Keep", "/y")
	a.Name, a.Value = "choice", "keep"
	wantAll(t, renderPart(t, "ui-action", a), `<button type="submit" name="choice" value="keep">Keep</button></form>`)
}

func TestUIActionDanger(t *testing.T) {
	t.Parallel()
	wantAll(t, renderPart(t, "ui-action", &uiAction{Label: "Undo", Href: "/u", Danger: true}), `<a class="button danger ui-act" href="/u">Undo</a>`)
	wantAll(t, renderPart(t, "ui-action", &uiAction{Label: "Remove", Post: "/p", Danger: true}), `<button type="submit" class="danger">Remove</button>`)
	wantAll(t, renderPart(t, "ui-action", &uiAction{Label: "Drop", Post: "/p", Danger: true, Primary: true}), `class="primary danger"`)
	wantAll(t, renderPart(t, "ui-action", &uiAction{Label: "Go", Form: "f", Danger: true}), `class="ui-act danger"`)
	if got := renderPart(t, "ui-action", &uiAction{Label: "Go", Href: "/g"}); strings.Contains(got, "danger") {
		t.Errorf("a plain action is not danger:\n%s", got)
	}
}

func TestUIHelpers(t *testing.T) {
	t.Parallel()
	a := uiPostAction("Undo", "/u", "id", "7", "odd")
	if len(a.Fields) != 1 || a.Fields[0] != (uiField{Name: "id", Value: "7"}) {
		t.Errorf("fields = %v", a.Fields)
	}
	wantAll(t, renderPart(t, "notice", uiToneNotice(toneBad, "No.", nil)), `class="ui-notice bad" role="alert"`, "No.")
	wantAll(t, renderPart(t, "notice", uiToneNotice(toneWarn, "Careful.", a)), `class="ui-notice warn" role="status"`, `<input type="hidden" name="id" value="7">`)
	wantAll(t, renderPart(t, "saved", uiSavedNote("Agent starts 200 → 1,000", a)), "Saved: Agent starts 200 → 1,000", ">Undo</button>")
	got := renderPart(t, "looser", uiLooserAsk("l1", uiPostAction("Use it", "/use"), uiFormAction("Keep", "k", "", ""), "Two", "Three"))
	wantAll(t, got, `aria-labelledby="l1-title"`, "<li>Two</li>", "<li>Three</li>", ">Use it</button>", `form="k"`)
}

// "Looser:" is said once: by the heading, or by the lines themselves.
func TestLooserSaidOnce(t *testing.T) {
	t.Parallel()
	for line, title := range map[string]string{"agents merge": `<p class="ui-looser-title" id="l-title">Looser:</p><ul>`, "Looser: agents merge": `<ul id="l-title">`} {
		got := renderPart(t, "looser", &uiLooser{ID: "l", Lines: []string{line}})
		wantAll(t, got, `aria-labelledby="l-title"`, title+"<li>"+line+"</li>")
	}
}

// A row can hold a value, a stepper and a pill that links, and a choice
// group draws one radio card each (#4194).
func TestRowValueStepperAndChoices(t *testing.T) {
	t.Parallel()
	st := intStepper("most", "Most agents", 4, 1, 10)
	got := renderPart(t, "row", uiRow{Title: "Agents", Value: "Most 4", Stepper: &st, Pill: &uiPill{Text: "From organization acme", Href: "/w/acme/rules"}})
	wantAll(t, got, `<strong>Most 4</strong>`, `class="stepper"`, `<a class="ui-pill" href="/w/acme/rules">From organization acme</a>`)
	got = renderPart(t, "choices", &uiChoices{Name: "preset", Label: "Size", Items: []uiChoice{
		{Value: "small", Title: "Small", Line: "Few agents"}, {Value: "custom", Title: "Custom", On: true, Disabled: true}}})
	wantAll(t, got, `role="radiogroup" aria-label="Size"`, `name="preset" value="small"><span class="choice-title">Small</span><span class="choice-line">Few agents</span>`,
		`value="custom" checked disabled`)
	got = renderPart(t, "looser", &uiLooser{ID: "q", Title: "Nothing is saved yet:", Lines: []string{"a"}})
	wantAll(t, got, `Nothing is saved yet:`)
}

// An action's Include is written as hx-include on its posting form, and
// nothing is written when it is empty (#5586).
func TestActionInclude(t *testing.T) {
	t.Parallel()
	with := renderPart(t, "ui-action", &uiAction{Label: "Use these", Post: "/use", Include: "#card[open] input[name=seen_open]"})
	wantAll(t, with, `hx-sync="this:drop" hx-include="#card[open] input[name=seen_open]" class="ui-act"`)
	if without := renderPart(t, "ui-action", &uiAction{Label: "Use these", Post: "/use"}); strings.Contains(without, "hx-include") {
		t.Errorf("an action with no Include wrote hx-include:\n%s", without)
	}
}

// A row takes a folded Details, a folded block with a "Looser:" question, a
// copy button and one hx-include for every action that posts, as
// parameters (#5580). Details are escaped, so text from outside is never
// markup.
func TestRowOptions(t *testing.T) {
	t.Parallel()
	got := renderPart(t, "row", uiRow{
		Title: "A row", Include: "#more input",
		Details: []string{"Files: a.go <b>x</b>", ""},
		Fold:    &uiFold{Summary: "Let it merge", Looser: uiLooserAsk("fold-1", uiPostAction("Let it merge", "/ok"), nil, "Looser: it can merge.")},
		Also:    []*uiAction{{Label: "Skip", Post: "/skip", Include: "#mine"}},
		Action:  &uiAction{Label: "Apply", Post: "/apply"},
	})
	wantAll(t, got, `<details class="working-details"><summary>Details</summary><span class="path">Files: a.go &lt;b&gt;x&lt;/b&gt;</span></details>`,
		`<details class="ui-fold"><summary>Let it merge</summary>`, `Looser: it can merge.`,
		`hx-include="#mine"`, `hx-post="/apply" hx-target="this" hx-swap="outerHTML" hx-sync="this:drop" hx-include="#more input"`)
	if strings.Count(got, `<span class="path">`) != 1 {
		t.Errorf("an empty detail is drawn:\n%s", got)
	}
	// The row's include reaches the fold's button only if the page sets it
	// there: the question's own actions are the page's.
	link := renderPart(t, "row", uiRow{Title: "Link", Include: "#x", Action: &uiAction{Label: "Open", Href: "/o"}})
	if strings.Contains(link, "hx-include") {
		t.Errorf("a link carries an include:\n%s", link)
	}
	cp := renderPart(t, "ui-action", &uiAction{Label: "Copy", Copy: "box-1", Primary: true})
	wantAll(t, cp, `<button type="button" class="ui-act primary" data-copy="box-1">Copy</button>`)
}

func TestCopyline(t *testing.T) {
	t.Parallel()
	area := renderPart(t, "copyline", map[string]any{"ID": "x1", "Label": "Lines to add", "Text": "a: <b>", "Rows": 2, "Block": true})
	wantAll(t, area,
		`<p class="copyline"><textarea readonly rows="2" id="x1" aria-label="Lines to add">a: &lt;b&gt;</textarea>`,
		`<button type="button" data-copy="x1">Copy</button></p>`)
	line := renderPart(t, "copyline", map[string]any{"ID": "x2", "Label": "Address", "Text": "https://a.b", "ButtonLabel": "Copy the address", "Button": "Take it"})
	wantAll(t, line,
		`<span class="copyline"><input readonly value="https://a.b" aria-label="Address" id="x2">`,
		`<button type="button" data-copy="x2" aria-label="Copy the address">Take it</button></span>`)
	if strings.Contains(line, "autocomplete") {
		t.Error("a plain value should not switch off autofill")
	}
	secret := renderPart(t, "copyline", map[string]any{"ID": "x3", "Label": "Secret", "Text": "s", "Secret": true})
	wantAll(t, secret, `id="x3" autocomplete="off" spellcheck="false">`)
}

// No template writes the copy box by hand (#5388): they all use the partial.
func TestNoHandWrittenCopyline(t *testing.T) {
	t.Parallel()
	entries, err := os.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.Name() == "layout.html" {
			continue
		}
		b, err := os.ReadFile("templates/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `class="copyline"`) {
			t.Errorf("%s writes class=\"copyline\" by hand: use {{template \"copyline\" (dict ...)}}", e.Name())
		}
	}
}
