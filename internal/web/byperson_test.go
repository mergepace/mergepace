package web

import (
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

// notPersonAgents are the Agent values in this package's events that are
// not a person's login (#2592), as written in the source. Any other Agent
// counts as one, so its kind must be marked in events.ByPerson, or "Delete
// my account" leaves the login behind. Add a value here only when it never
// holds the login of someone signed in on the pages.
var notPersonAgents = map[string]string{
	"agent":                "an agent's name",
	"held.Agent":           "an agent's name, from its claim",
	"l.Agent":              "an agent's name, from its claim",
	"note.Login":           "the code host account behind a review comment: an agent's",
	"review.User.Login":    "the code host account behind a review: an agent's",
	"pr.User.Login":        "the code host account behind a pull request: an agent's",
	"healthBy":             `"Mergepace"`,
	"store.DeletedAccount": "no login: the account is gone",
	"proposals.AgreedBy":   `"Mergepace, after 24 hours"`,
}

// Every event this package writes with a person's login in Agent uses a
// kind events.ByPerson marks (#2592), so a new kind that misses it fails
// here, not in a review. The check reads the package's sources.
func TestPageEventsByPerson(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	web := parseDir(t, fset, ".")
	ev := parseDir(t, fset, filepath.Join("..", "events"))
	problems, seen := byPersonProblems(fset, web, ev)
	for _, p := range problems {
		t.Error(p)
	}
	// The check sees the events it is about.
	for _, k := range []string{events.LauncherPaused, events.PausedEverything, events.SettingChanged, "integration_tested"} {
		if !seen[k] {
			t.Errorf("found no %s event written with a person's login: the check reads less than it should", k)
		}
	}
}

// The check fails for a kind not marked, and when it can't tell the kind.
func TestPageEventsByPersonCatches(t *testing.T) {
	t.Parallel()
	fset := token.NewFileSet()
	ev := parseDir(t, fset, filepath.Join("..", "events"))
	src := `package web

import "github.com/mergepace/mergepace/internal/events"

const eventNew = "made_up_kind"

func (s *Server) a(who string) { s.Events.Add(events.Event{Kind: events.ClaimReleased, Agent: who}) }
func (s *Server) b(who string) { s.Events.Add(events.Event{Kind: eventNew, Agent: who}) }
func (s *Server) c(who string, paused bool) {
	kind := events.LaunchPaused
	if !paused {
		kind = events.Review
	}
	s.Events.Add(events.Event{Kind: kind, Agent: who})
}
func (s *Server) d(kind, who string) { s.Events.Add(events.Event{Kind: kind, Agent: who}) }
func (s *Server) e(who string) { s.d(events.TaskAsked, who); s.d(events.ModeChanged, who) }
func (s *Server) f(who string, k func() string) { s.Events.Add(events.Event{Kind: k(), Agent: who}) }
func (s *Server) g(who string) { s.Events.Add(events.Event{Agent: who}) }
func (s *Server) h(agent string) { s.Events.Add(events.Event{Kind: events.ClaimReleased, Agent: agent}) }
func (s *Server) i(who string) { s.Events.Add(events.Event{Kind: events.ModeChanged, Agent: who}) }
`
	f, err := parser.ParseFile(fset, "bad.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	problems, _ := byPersonProblems(fset, []*ast.File{f}, ev)
	want := []string{"claim_released", "made_up_kind", "review", "task_asked", "can't tell", "no Kind"}
	for _, w := range want {
		if !slices.ContainsFunc(problems, func(p string) bool { return strings.Contains(p, w) }) {
			t.Errorf("no problem about %s in %q", w, problems)
		}
	}
	if len(problems) != len(want) {
		t.Errorf("%d problems, want %d: %q", len(problems), len(want), problems)
	}
}

// parseDir parses dir's Go files, tests left out.
func parseDir(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	names, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var out []*ast.File
	for _, n := range names {
		if strings.HasSuffix(n, "_test.go") {
			continue
		}
		b, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, n, b, 0)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, f)
	}
	if len(out) == 0 {
		t.Fatalf("no Go files in %s", dir)
	}
	return out
}

// byPersonProblems lists each events.Event literal in files whose Agent is
// not in notPersonAgents and whose kind is not marked by events.ByPerson,
// or can't be told from the source (fail closed). ev is the events
// package, for its constants. seen has the kinds found with a person.
func byPersonProblems(fset *token.FileSet, files, ev []*ast.File) (problems []string, seen map[string]bool) {
	consts := map[string]ast.Expr{} // "events.X" or this package's "X"
	addConsts(consts, ev, "events.")
	addConsts(consts, files, "")
	funcs := map[string]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok {
				funcs[fd.Name.Name] = fd
			}
		}
	}
	seen = map[string]bool{}
	for _, f := range files {
		for _, d := range f.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Body == nil {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok || source(fset, lit.Type) != "events.Event" {
					return true
				}
				var kind, agent ast.Expr
				for _, el := range lit.Elts {
					kv, ok := el.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					switch source(fset, kv.Key) {
					case "Kind":
						kind = kv.Value
					case "Agent":
						agent = kv.Value
					}
				}
				if agent == nil {
					return true
				}
				if _, ok := notPersonAgents[source(fset, agent)]; ok {
					return true
				}
				at := fset.Position(lit.Pos()).String()
				if kind == nil {
					problems = append(problems, at+": Agent "+source(fset, agent)+" with no Kind: set it in the literal")
					return true
				}
				kinds, ok := kindValues(fset, kind, fd, consts, funcs, files)
				if !ok {
					problems = append(problems, at+": can't tell the kind "+source(fset, kind)+" of an event with Agent "+source(fset, agent)+
						": use an events constant, or a variable set to one")
					return true
				}
				for _, k := range kinds {
					if !events.ByPerson(k) {
						problems = append(problems, at+": "+k+" event with a person's login ("+source(fset, agent)+
							"): mark "+k+" in internal/events/byperson.go, or add the Agent to notPersonAgents if it never is one")
					}
					seen[k] = true
				}
				return true
			})
		}
	}
	return problems, seen
}

// addConsts adds files' constants to m, by prefix+name.
func addConsts(m map[string]ast.Expr, files []*ast.File, prefix string) {
	for _, f := range files {
		for _, d := range f.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, s := range gd.Specs {
				vs := s.(*ast.ValueSpec)
				for i, n := range vs.Names {
					if i < len(vs.Values) {
						m[prefix+n.Name] = vs.Values[i]
					}
				}
			}
		}
	}
}

// constString is e's value when it is a string constant (a literal, or a
// constant naming one).
func constString(fset *token.FileSet, e ast.Expr, consts map[string]ast.Expr, depth int) (string, bool) {
	if depth > 5 {
		return "", false
	}
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			s, err := strconv.Unquote(x.Value)
			return s, err == nil
		}
	case *ast.Ident, *ast.SelectorExpr:
		if v, ok := consts[source(fset, x)]; ok {
			return constString(fset, v, consts, depth+1)
		}
	}
	return "", false
}

// kindValues is every value kind can hold in fd: a constant; a variable
// fd sets only to constants; or a parameter of fd that every call in files
// passes a constant for.
func kindValues(fset *token.FileSet, kind ast.Expr, fd *ast.FuncDecl, consts map[string]ast.Expr, funcs map[string]*ast.FuncDecl, files []*ast.File) ([]string, bool) {
	if v, ok := constString(fset, kind, consts, 0); ok {
		return []string{v}, true
	}
	id, ok := kind.(*ast.Ident)
	if !ok {
		return nil, false
	}
	// A parameter: what each call passes.
	if i := paramIndex(fd, id.Name); i >= 0 {
		var out []string
		calls := 0
		for _, f := range files {
			bad := false
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || calledName(call) != fd.Name.Name || funcs[fd.Name.Name] != fd {
					return true
				}
				calls++
				if i >= len(call.Args) {
					bad = true
					return false
				}
				v, ok := constString(fset, call.Args[i], consts, 0)
				if !ok {
					bad = true
					return false
				}
				out = append(out, v)
				return true
			})
			if bad {
				return nil, false
			}
		}
		return out, calls > 0
	}
	// A local variable: every value it is set to.
	var out []string
	ok = true
	ast.Inspect(fd.Body, func(n ast.Node) bool {
		as, isAssign := n.(*ast.AssignStmt)
		if !isAssign {
			return true
		}
		for i, l := range as.Lhs {
			if li, isID := l.(*ast.Ident); isID && li.Name == id.Name {
				if len(as.Rhs) != len(as.Lhs) {
					ok = false
					continue
				}
				v, isConst := constString(fset, as.Rhs[i], consts, 0)
				if !isConst {
					ok = false
					continue
				}
				out = append(out, v)
			}
		}
		return true
	})
	return out, ok && len(out) > 0
}

// paramIndex is the position of fd's parameter name, or -1.
func paramIndex(fd *ast.FuncDecl, name string) int {
	i := 0
	for _, f := range fd.Type.Params.List {
		for _, n := range f.Names {
			if n.Name == name {
				return i
			}
			i++
		}
		if len(f.Names) == 0 {
			i++
		}
	}
	return -1
}

// calledName is the name of the function or method call calls.
func calledName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// source is e as written.
func source(fset *token.FileSet, e ast.Node) string {
	var b strings.Builder
	if err := printer.Fprint(&b, fset, e); err != nil {
		return ""
	}
	return b.String()
}
