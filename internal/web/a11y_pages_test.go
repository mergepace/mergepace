package web

import (
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// a11yPage is one main page the accessibility check renders. The check signs
// in as an admin (the signed-in test site), except the sign-in page.
type a11yPage struct{ name, path string }

var a11yPages = []a11yPage{
	{"All repositories", "/"},
	{"Today", "/r/acme/app/today"},
	{"Agents", "/r/acme/app/agents"},
	{"Rules", "/r/acme/app/rules"},
	{"Change who may merge", "/r/acme/app/rules/merge"},
	{"Set up", "/settings?repo=acme/app&open=setup"},
	{"Report", "/r/acme/app/report"},
	{"Tasks", "/r/acme/app/tasks"},
	{"Needs you", "/needs"},
	{"Settings", "/settings?repo=acme/app"},
	{"Sign-ins", "/settings?open=signin"},
	{"What reaches you", "/settings?open=told"},
	{"Stop using", "/settings?repo=acme/app&open=leave"},
	{"Sign in", "/login"},
}

// a11yKnownProblem is a problem on main today: its page, its rule and the
// element as it is written. The test fails on a problem not listed here, and
// on a line whose problem is gone: remove the line when you fix it. Each
// listed problem also goes in the pull request's Follow-ups.
type a11yKnownProblem struct{ page, rule, element string }

var a11yKnown = []a11yKnownProblem{}

// a11yProblem is one rule a page breaks, and the element it breaks it on.
type a11yProblem struct{ rule, element string }

var (
	a11yNoise  = regexp.MustCompile(`(?is)<!--.*?-->|<(?:script|style)\b.*?</(?:script|style)\s*>`)
	a11yTagRe  = regexp.MustCompile(`(?s)<(/?)([a-zA-Z][a-zA-Z0-9-]*)((?:[^>"']|"[^"]*"|'[^']*')*)>`)
	a11yAttrRe = regexp.MustCompile(`([^\s"'>/=]+)(?:\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'>]+)))?`)
)

// a11yVoid are the elements with no closing tag.
var a11yVoid = map[string]bool{
	"area": true, "base": true, "br": true, "col": true, "embed": true, "hr": true, "img": true,
	"input": true, "link": true, "meta": true, "param": true, "source": true, "track": true,
	"wbr": true, "path": true, "circle": true, "rect": true, "line": true, "polyline": true,
	"polygon": true, "ellipse": true, "use": true, "stop": true,
}

// a11yAttrs reads the attributes of a tag's text, names lower-cased.
func a11yAttrs(s string) map[string]string {
	m := map[string]string{}
	for _, a := range a11yAttrRe.FindAllStringSubmatch(s, -1) {
		m[strings.ToLower(a[1])] = html.UnescapeString(a[2] + a[3] + a[4])
	}
	return m
}

// checkA11y returns the rules a rendered page breaks: a form control with no
// name a screen reader reads (a label, a wrapping label, aria-label or
// aria-labelledby), a button or link with no text or aria-label, an image
// with no alt, an svg with no title or aria-hidden, not one h1, ids that
// repeat, references to ids the page lacks and an html element with no lang.
func checkA11y(doc string) []a11yProblem {
	doc = a11yNoise.ReplaceAllString(doc, "")
	var out []a11yProblem
	add := func(rule, el string) { out = append(out, a11yProblem{rule, el}) }

	type frame struct {
		name, raw string
		attrs     map[string]string
		visible   bool // text, or an image's alt, inside it
		title     bool // an svg's <title>
	}
	type ref struct{ raw, id string }
	type control struct {
		raw, id string
		named   bool
	}
	var (
		stack    []*frame
		ids      = map[string]int{}
		refs     []ref
		labelFor = map[string]bool{}
		controls []control
		nHTML    int
		nH1      int
	)
	closeFrame := func(f *frame) {
		switch f.name {
		case "a", "button":
			if !f.visible && f.attrs["aria-label"] == "" {
				rule := "link-name"
				if f.name == "button" {
					rule = "button-name"
				}
				add(rule, f.raw)
			}
		case "svg":
			if !f.title && f.attrs["aria-hidden"] != "true" && f.attrs["aria-label"] == "" {
				add("svg-name", f.raw)
			}
		}
	}
	markVisible := func() {
		for _, f := range stack {
			f.visible = true
		}
	}

	pos := 0
	for _, m := range a11yTagRe.FindAllStringSubmatchIndex(doc, -1) {
		if strings.TrimSpace(html.UnescapeString(doc[pos:m[0]])) != "" {
			markVisible()
		}
		pos = m[1]
		raw := doc[m[0]:m[1]]
		name := strings.ToLower(doc[m[4]:m[5]])
		attrStr := doc[m[6]:m[7]]

		if doc[m[2]:m[3]] == "/" {
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].name == name {
					for len(stack) > i {
						f := stack[len(stack)-1]
						stack = stack[:len(stack)-1]
						closeFrame(f)
					}
					break
				}
			}
			continue
		}

		attrs := a11yAttrs(attrStr)
		if id, ok := attrs["id"]; ok {
			ids[id]++
		}
		for _, k := range []string{"aria-labelledby", "aria-describedby", "aria-controls"} {
			for _, id := range strings.Fields(attrs[k]) {
				refs = append(refs, ref{raw, id})
			}
		}
		inLabel := false
		for _, f := range stack {
			if f.name == "label" {
				inLabel = true
			}
		}
		named := inLabel || attrs["aria-label"] != "" || attrs["aria-labelledby"] != ""

		switch name {
		case "html":
			nHTML++
			if strings.TrimSpace(attrs["lang"]) == "" {
				add("html-lang", raw)
			}
		case "h1":
			nH1++
		case "img":
			if alt, ok := attrs["alt"]; !ok {
				add("img-alt", raw)
			} else if strings.TrimSpace(alt) != "" {
				markVisible()
			}
		case "title":
			for i := len(stack) - 1; i >= 0; i-- {
				if stack[i].name == "svg" {
					stack[i].title = true
					break
				}
			}
		case "label":
			if f, ok := attrs["for"]; ok {
				labelFor[f] = true
				refs = append(refs, ref{raw, f})
			}
		case "input":
			switch strings.ToLower(attrs["type"]) {
			case "hidden":
			case "submit", "reset", "button", "image":
				if !named && strings.TrimSpace(attrs["value"]) == "" {
					add("button-name", raw)
				}
			default:
				controls = append(controls, control{raw, attrs["id"], named})
			}
		case "select", "textarea":
			controls = append(controls, control{raw, attrs["id"], named})
		}

		if !a11yVoid[name] && !strings.HasSuffix(strings.TrimSpace(attrStr), "/") {
			stack = append(stack, &frame{name: name, raw: raw, attrs: attrs})
		}
	}
	for len(stack) > 0 {
		f := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		closeFrame(f)
	}

	for _, c := range controls {
		if !c.named && !(c.id != "" && labelFor[c.id]) {
			add("control-name", c.raw)
		}
	}
	for _, r := range refs {
		if ids[r.id] == 0 {
			add("dangling-ref", r.raw)
		}
	}
	for id, n := range ids {
		if n > 1 {
			add("duplicate-id", `id="`+id+`"`)
		}
	}
	if nHTML == 0 {
		add("html-lang", "<html>")
	}
	if nH1 != 1 {
		add("h1", fmt.Sprintf("%d <h1> elements, want 1", nH1))
	}
	slices.SortFunc(out, func(a, b a11yProblem) int {
		return strings.Compare(a.rule+" "+a.element, b.rule+" "+b.element)
	})
	return out
}

// TestA11yMainPages renders the main pages and checks each one; a problem
// not in a11yKnown fails, and so does a listed problem that is gone.
func TestA11yMainPages(t *testing.T) {
	t.Parallel()

	srv, _, _, c := signedInMergeSite(t)
	seen := map[a11yKnownProblem]bool{}
	for _, p := range a11yPages {
		client := c
		if p.path == "/login" {
			client = http.DefaultClient
		}
		code, body := get(t, client, srv.URL+p.path)
		a11yCheck(t, seen, p.name, p.path, code, body)
	}
	// The organization's page needs an organization the fake knows: the
	// level pages' site has acme.
	o := newLevelPageSite(t)
	code, body := o.get("/w/acme")
	a11yCheck(t, seen, "Organization", "/w/acme", code, body)

	for _, k := range a11yKnown {
		if !seen[k] {
			t.Errorf("%s: %s on %s is fixed or gone; remove its line from a11yKnown", k.page, k.rule, k.element)
		}
	}
}

// a11yCheck checks one rendered page and records the problems it has.
func a11yCheck(t *testing.T, seen map[a11yKnownProblem]bool, name, path string, code int, body string) {
	t.Helper()
	if code != http.StatusOK {
		t.Errorf("%s (%s) answered %d, want 200", name, path, code)
		return
	}
	for _, pr := range checkA11y(body) {
		k := a11yKnownProblem{name, pr.rule, pr.element}
		seen[k] = true
		if !slices.Contains(a11yKnown, k) {
			t.Errorf("%s (%s): %s on %s; fix it, or list it in a11yKnown and the pull request", name, path, pr.rule, pr.element)
		}
	}
}

// TestA11yCheckerFlagsProblems checks the checker itself on made-up pages:
// each broken page reports its rule, and a correct one reports nothing.
func TestA11yCheckerFlagsProblems(t *testing.T) {
	t.Parallel()

	page := func(body string) string {
		return `<!doctype html><html lang="en"><head><title>T</title></head><body><h1>T</h1>` + body + `</body></html>`
	}
	cases := []struct {
		name string
		doc  string
		want []string
	}{
		{"correct page", page(`<label for="q">Search</label><input id="q"><button>Save</button><a href="/x">Go</a>` +
			`<img src="a.png" alt=""><svg aria-hidden="true"><path d="M0"/></svg><input type="hidden" name="x">`), nil},
		{"unlabelled input", page(`<input type="text">`), []string{"control-name"}},
		{"input in a label", page(`<label>Name <input></label>`), nil},
		{"unlabelled select", page(`<select id="s"></select>`), []string{"control-name"}},
		{"empty button", page(`<button></button>`), []string{"button-name"}},
		{"button named by aria-label", page(`<button aria-label="Close"></button>`), nil},
		{"empty link", page(`<a href="/x"></a>`), []string{"link-name"}},
		{"link with an image alt", page(`<a href="/"><img src="logo.png" alt="Home"></a>`), nil},
		{"image without alt", page(`<img src="a.png">`), []string{"img-alt"}},
		{"svg without text", page(`<svg><path d="M0"/></svg>`), []string{"svg-name"}},
		{"svg with a title", page(`<svg><title>Warning</title><path d="M0"/></svg>`), nil},
		{"dangling reference", page(`<input aria-labelledby="nope">`), []string{"dangling-ref"}},
		{"label for a missing id", page(`<label for="zz">x</label>`), []string{"dangling-ref"}},
		{"duplicate ids", page(`<span id="x"></span><span id="x"></span>`), []string{"duplicate-id"}},
		{"second h1", page(`<h1>Two</h1>`), []string{"h1"}},
		{"no lang on html", `<!doctype html><html><body><h1>T</h1></body></html>`, []string{"html-lang"}},
	}
	for _, tc := range cases {
		var got []string
		for _, p := range checkA11y(tc.doc) {
			got = append(got, p.rule)
		}
		slices.Sort(got)
		want := slices.Clone(tc.want)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s: rules %q, want %q", tc.name, got, want)
		}
	}
}
