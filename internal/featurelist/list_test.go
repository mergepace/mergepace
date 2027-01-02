package featurelist_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/mergepace/mergepace/internal/featurelist"
	"github.com/mergepace/mergepace/internal/levels"
)

// Every setting of internal/levels is saved by exactly one feature.
func TestEverySettingHasOnePlace(t *testing.T) {
	t.Parallel()
	places := map[levels.Setting][]string{}
	for _, f := range featurelist.All() {
		for _, s := range f.Settings {
			if _, ok := levels.Lookup(s); !ok {
				t.Errorf("%s saves %q, which isn't a setting", f.ID, s)
			}
			places[s] = append(places[s], f.ID)
		}
	}
	for _, d := range levels.Defs() {
		if p := places[d.Setting]; len(p) != 1 {
			t.Errorf("%s (%s) is in %d features %v, want 1: give it a place in internal/featurelist", d.Setting, d.Name, len(p), p)
		}
	}
	if of, ok := featurelist.ByID("z_trains"); !ok || of.Of != "speed" || !slices.Contains(of.Settings, levels.TrainsAtOnce) {
		t.Errorf("merge.trains_at_once should be under Speed, got %+v", of)
	}
}

// Every page action the web package registers is answered for by exactly one
// feature, and no feature names one that doesn't exist.
func TestEveryPageActionHasAPlace(t *testing.T) {
	t.Parallel()
	have := map[string][]string{}
	for _, f := range featurelist.All() {
		for _, route := range f.Routes {
			have[route] = append(have[route], f.ID)
		}
	}
	routes := pageActions(t)
	if len(routes) < 100 {
		t.Fatalf("found only %d page actions in internal/web: the test reads them wrongly", len(routes))
	}
	for _, route := range routes {
		if _, ok := have[route]; !ok { // a code host's own address
			if named := route[:strings.LastIndex(route, "/")+1] + "{provider}"; have[named] != nil {
				route = named
			}
		}
		if p := have[route]; len(p) != 1 {
			t.Errorf("%s is answered for by %d features %v, want 1: give it a place in internal/featurelist", route, len(p), p)
		}
		delete(have, route)
	}
	for route, ids := range have {
		t.Errorf("%v name %s, which internal/web doesn't register", ids, route)
	}
}

// panelRoute is a panel's own save (internal/web/panels): it belongs to every
// feature with a panel, so to none alone.
var panelRoute = regexp.MustCompile(`/panel/\{id\}$`)

// pageActions reads the "POST …" patterns internal/web registers under /r/,
// /w/, /account and /notifications: literals and constants, put together.
func pageActions(t *testing.T) []string {
	t.Helper()
	fset := token.NewFileSet()
	files, err := filepath.Glob("../web/*.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("reading internal/web: %v, %d files", err, len(files))
	}
	web, consts := []*ast.File{}, map[string]ast.Expr{}
	read := func(name, prefix string) *ast.File {
		if strings.HasSuffix(name, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if v, ok := n.(*ast.ValueSpec); ok {
				for i, value := range v.Values {
					consts[prefix+v.Names[i].Name] = value
				}
			}
			return true
		})
		return f
	}
	for _, name := range files {
		if f := read(name, ""); f != nil {
			web = append(web, f)
		}
	}
	for _, pkg := range []string{"auth", "groupconnect", "hosthooks"} { // whose constants name routes
		names, err := filepath.Glob("../" + pkg + "/*.go")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			read(name, pkg+".")
		}
	}
	local := map[string]ast.Expr{} // what the function read now defines
	var text func(e ast.Expr) (string, bool)
	text = func(e ast.Expr) (string, bool) {
		switch e := e.(type) {
		case *ast.BasicLit:
			s, err := strconv.Unquote(e.Value)
			return s, err == nil && e.Kind == token.STRING
		case *ast.BinaryExpr:
			a, ok1 := text(e.X)
			b, ok2 := text(e.Y)
			return a + b, ok1 && ok2 && e.Op == token.ADD
		case *ast.ParenExpr:
			return text(e.X)
		case *ast.Ident:
			v, ok := local[e.Name]
			if !ok {
				v, ok = consts[e.Name]
			}
			if !ok {
				return "", false
			}
			return text(v)
		case *ast.SelectorExpr:
			if p, ok := e.X.(*ast.Ident); ok && consts[p.Name+"."+e.Sel.Name] != nil {
				return text(consts[p.Name+"."+e.Sel.Name])
			}
		}
		return "", false
	}
	var out []string
	for _, f := range web {
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncDecl:
				clear(local)
			case *ast.AssignStmt:
				if v, ok := n.Lhs[0].(*ast.Ident); ok && n.Tok == token.DEFINE && len(n.Lhs) == 1 {
					local[v.Name] = n.Rhs[0]
				}
			}
			c, ok := n.(*ast.CallExpr)
			if !ok || len(c.Args) < 2 {
				return true
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Handle" && sel.Sel.Name != "HandleFunc") {
				return true
			}
			first := c.Args[0]
			for {
				b, ok := first.(*ast.BinaryExpr)
				if !ok {
					break
				}
				first = b.X
			}
			lead, _ := text(first)
			if !strings.HasPrefix(lead, "POST ") {
				return true
			}
			p, ok := text(c.Args[0])
			if !ok {
				t.Errorf("%s: can't read this route's address", fset.Position(c.Pos()))
				return true
			}
			for _, under := range []string{"/r/", "/w/", "/account", "/notifications"} {
				if strings.HasPrefix(p, "POST "+under) && !panelRoute.MatchString(p) && !slices.Contains(out, p) {
					out = append(out, p)
				}
			}
			return true
		})
	}
	slices.Sort(out)
	return out
}

// neverOnScreen is the design's "Never on screen" list, read from
// internal/web's designcheck_test.go so there is one.
func neverOnScreen(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("../web/designcheck_test.go")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^var neverOnScreen = \[\]string\{(.*)\}$`).FindSubmatch(src)
	if m == nil {
		t.Fatal("internal/web/designcheck_test.go has no neverOnScreen list")
	}
	var out []string
	for _, q := range regexp.MustCompile(`"[^"]+"`).FindAllString(string(m[1]), -1) {
		s, _ := strconv.Unquote(q)
		out = append(out, s)
	}
	return out
}

func TestEveryFeatureHasPlainWords(t *testing.T) {
	t.Parallel()
	never := neverOnScreen(t)
	seen := map[string]bool{}
	for _, f := range featurelist.All() {
		if f.ID == "" || seen[f.ID] {
			t.Errorf("%q: every feature has an ID of its own", f.ID)
		}
		seen[f.ID] = true
		if f.Name == "" || f.Line == "" || f.Page == "" || f.Section == "" || len(f.Words) == 0 {
			t.Errorf("%s: name, line, page, section and words are needed: %+v", f.ID, f)
		}
		if n := utf8.RuneCountInString(f.Line); n > 80 {
			t.Errorf("%s: its line has %d characters, at most 80: %q", f.ID, n, f.Line)
		}
		shown := []string{f.Name, f.Line, f.Section, f.About, f.Cost, f.Needs}
		for _, a := range f.Asks {
			shown = append(shown, a.Text)
			if a.Field != nil {
				shown = append(shown, a.Field.Label, a.Field.Unit)
			}
			for _, c := range a.Choices {
				shown = append(shown, c.Name, c.Line)
			}
		}
		for _, text := range shown {
			for _, word := range never {
				if regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(word) + `s?\b`).MatchString(text) {
					t.Errorf("%s shows %q, a word the design keeps off screen: %q", f.ID, word, text)
				}
			}
			if strings.ContainsAny(text, "—–;") {
				t.Errorf("%s: plain sentences only: %q", f.ID, text)
			}
		}
	}
}

func TestAtMostFourChoices(t *testing.T) {
	t.Parallel()
	for _, f := range featurelist.All() {
		for _, a := range f.Asks {
			if len(a.Choices) > 4 {
				t.Errorf("%s asks %q with %d choices, at most 4", f.ID, a.Text, len(a.Choices))
			}
			if len(a.Choices) == 0 && a.Field == nil {
				t.Errorf("%s asks %q with nothing to pick or type", f.ID, a.Text)
			}
			if !slices.Contains(f.Keys, a.Key) && !slices.Contains(f.Settings, levels.Setting(a.Key)) {
				t.Errorf("%s asks about %q, which isn't among its settings or keys", f.ID, a.Key)
			}
			for i, c := range a.Choices {
				if c.Name == "" || c.Value == "" || slices.ContainsFunc(a.Choices[:i], func(x featurelist.Choice) bool { return x.Value == c.Value || x.Name == c.Name }) {
					t.Errorf("%s: choice %+v needs a value and a name of its own", f.ID, c)
				}
				if a.Key == f.Switch && c.Value == "off" {
					t.Errorf("%s: off is the Turn off button, not a choice", f.ID)
				}
			}
		}
		if f.Switch != "" && !slices.ContainsFunc(f.Asks, func(a featurelist.Ask) bool { return a.Key == f.Switch }) {
			t.Errorf("%s turns on with %q, which it doesn't ask", f.ID, f.Switch)
		}
	}
}

// Every rare value is under a feature with a row, and shows there.
func TestRareValuesAreUnderTheirFeature(t *testing.T) {
	t.Parallel()
	rows := map[string]bool{}
	for _, p := range pages(t) {
		for _, s := range featurelist.Sections(p) {
			for _, f := range s.Features {
				if rows[f.ID] {
					t.Errorf("%s shows on two pages", f.ID)
				}
				rows[f.ID] = true
			}
		}
	}
	for _, f := range featurelist.All() {
		switch {
		case f.Of != "" && !rows[f.Of]:
			t.Errorf("%s is under %s, which has no row", f.ID, f.Of)
		case f.Of != "" && !slices.ContainsFunc(featurelist.Rare(f.Of), func(r featurelist.Feature) bool { return r.ID == f.ID }):
			t.Errorf("%s doesn't show under %s", f.ID, f.Of)
		case f.Of == "" && !f.Each && !rows[f.ID]:
			t.Errorf("%s has no row on %s", f.ID, f.Page)
		}
		for _, id := range f.Holds {
			if held, ok := featurelist.ByID(id); !ok || len(held.Settings)+len(held.Keys) == 0 {
				t.Errorf("%s holds %s, which saves nothing", f.ID, id)
			}
		}
	}
}

func pages(t *testing.T) []featurelist.Page {
	t.Helper()
	var out []featurelist.Page
	for _, f := range featurelist.All() {
		if !slices.Contains(out, f.Page) {
			out = append(out, f.Page)
		}
	}
	return out
}

// The list names no code host or task tool: the page puts the names in, and
// no gap stays open.
func TestNamesArePutIn(t *testing.T) {
	t.Parallel()
	open := regexp.MustCompile(`\{(host|hostkey|trackers)\}`)
	n := featurelist.Names{Host: "Codehost", HostKey: "codehost", Trackers: "One, Two or Three"}
	for _, f := range featurelist.All() {
		f = f.For(n)
		text := []string{f.Name, f.Line, f.About, f.Cost, f.Needs, strings.Join(f.Keys, " "), strings.Join(f.Words, " ")}
		for _, a := range f.Asks {
			text = append(text, a.Key, a.Text)
			for _, c := range a.Choices {
				text = append(text, c.Value, c.Name, c.Line)
			}
		}
		for _, s := range text {
			if open.MatchString(s) {
				t.Errorf("%s still says %q", f.ID, s)
			}
		}
		if utf8.RuneCountInString(f.Line) > 80 {
			t.Errorf("%s: its line is over 80 characters with the names in: %q", f.ID, f.Line)
		}
	}
	f, _ := featurelist.ByID("enforce")
	if got := f.For(n).Name; got != "Enforced on Codehost" {
		t.Errorf("enforce is %q", got)
	}
	if f, _ := featurelist.ByID("enforce"); f.Name != "Enforced on {host}" {
		t.Errorf("For changed the list: %q", f.Name)
	}
}

// The first setup's rows: each turns on a feature of the list, stands under a
// row before it, and the issue sorter is never one.
func TestOffers(t *testing.T) {
	t.Parallel()
	offers := featurelist.Offers()
	if len(offers) != 8 {
		t.Fatalf("%d rows, want the design's 8", len(offers))
	}
	seen := map[string]bool{}
	for _, o := range offers {
		if seen[o.ID] {
			t.Errorf("%s is there twice", o.ID)
		}
		seen[o.ID] = true
		if _, ok := featurelist.ByID(o.Feature); !ok {
			t.Errorf("%s turns on %q, which isn't a feature", o.ID, o.Feature)
		}
		if o.Of != "" && !seen[o.Of] {
			t.Errorf("%s stands under %q, which isn't a row before it", o.ID, o.Of)
		}
		if o.Name == "" || o.Cost == "" {
			t.Errorf("%s needs a name and a cost", o.ID)
		}
		if o.Feature == "sorter" {
			t.Errorf("%s offers the issue sorter, which needs an agent of its own", o.ID)
		}
	}
}

// The Agents page's settings say what they do (#1818): no "weighted tokens",
// no "rests", and a job that is off says what to press.
func TestAgentsSettingsSayWhatTheyDo(t *testing.T) {
	t.Parallel()
	for id, want := range map[string]string{
		"budget":    "The most tokens your agents may use in a day or a week.",
		"perfolder": "When a folder has this many open changes, new tasks there wait.",
		"z_skip":    "Tasks that can't start",
		"z_nostart": "Agents already working carry on.",
		"z_mw":      "When this many agents already wait, the next one is told to try later.",
		"z_checks":  "After this, you get Mergepace's own explanation, without AI.",
		"planner":   "First connect an agent for this job: press Add an agent and pick Planner.",
		"qa":        "First connect an agent for this job: press Add an agent and pick QA tester.",
	} {
		f, ok := featurelist.ByID(id)
		if !ok {
			t.Errorf("%s: no such feature", id)
			continue
		}
		if !slices.Contains([]string{f.Name, f.Line, f.Needs}, want) {
			t.Errorf("%s: want %q among its name, line and needs, got %q, %q, %q", id, want, f.Name, f.Line, f.Needs)
		}
	}
	if f, _ := featurelist.ByID("z_leftover"); !strings.Contains(f.About, "also work that never merged") {
		t.Errorf("Delete leftover branches says %q", f.About)
	}
}

// A choice that answers nothing alone says what it is.
func TestChoicesSayWhatTheyAre(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ id, key, bare string }{
		{"planner", "planner", "Everything"},
		{"helper", "recovery.helper", "Mergepace's"},
	} {
		f, ok := featurelist.ByID(c.id)
		if !ok {
			t.Fatalf("no feature %q", c.id)
		}
		found := false
		for _, a := range f.Asks {
			if a.Key != c.key {
				continue
			}
			found = true
			for _, o := range a.Choices {
				if o.Name == c.bare {
					t.Errorf("%s option %q is a bare word: say what it is", c.key, o.Name)
				}
			}
		}
		if !found {
			t.Errorf("%s has no ask %q", c.id, c.key)
		}
	}
}
