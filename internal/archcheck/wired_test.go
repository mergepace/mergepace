package archcheck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// wiredPkg is one package of the module, read without its tests.
type wiredPkg struct {
	path  string
	types *types.Package
	info  *types.Info
	files []*ast.File
}

// goPackage is what `go list` says of a package.
type goPackage struct {
	ImportPath, Dir, Export string
	GoFiles                 []string
	Module                  *struct{ Main bool }
}

// loadModule type-checks every package of the module, without tests, the
// ones a package imports before it. The module's own packages are
// type-checked here from source, so only the packages outside it (the
// standard library and other modules) need export data: asking `go list
// -export` for the module too would compile every package a change
// touches, and everything that imports it, only to throw the result away
// (88s on CI for a change to internal/store, against a 60s budget).
func loadModule(root string) (*token.FileSet, []wiredPkg, error) {
	all, err := goList(root, "-deps", "-json=ImportPath,Dir,GoFiles,Module", "./...")
	if err != nil {
		return nil, nil, err
	}
	var own []goPackage
	var outsidePaths []string
	for _, p := range all {
		if p.Module != nil && p.Module.Main {
			own = append(own, p)
		} else {
			outsidePaths = append(outsidePaths, p.ImportPath)
		}
	}
	exports := map[string]string{}
	if len(outsidePaths) > 0 {
		outsidePkgs, err := goList(root, append([]string{"-export", "-json=ImportPath,Export"}, outsidePaths...)...)
		if err != nil {
			return nil, nil, err
		}
		for _, p := range outsidePkgs {
			exports[p.ImportPath] = p.Export
		}
	}
	fset := token.NewFileSet()
	parsed := make([][]*ast.File, len(own))
	errs := make([]error, len(own))
	var wg sync.WaitGroup
	for i, p := range own {
		wg.Go(func() {
			for _, f := range p.GoFiles {
				file, err := parser.ParseFile(fset, filepath.Join(p.Dir, f), nil, parser.ParseComments|parser.SkipObjectResolution)
				if err != nil {
					errs[i] = err
					return
				}
				parsed[i] = append(parsed[i], file)
			}
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, nil, err
	}
	outside := importer.ForCompiler(fset, "gc", func(p string) (io.ReadCloser, error) { return os.Open(exports[p]) })
	done := map[string]*types.Package{}
	conf := types.Config{Importer: importFunc(func(p string) (*types.Package, error) {
		if t := done[p]; t != nil {
			return t, nil
		}
		return outside.Import(p)
	})}
	var pkgs []wiredPkg
	for i, p := range own {
		info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Uses: map[*ast.Ident]types.Object{}, Defs: map[*ast.Ident]types.Object{}, Types: map[ast.Expr]types.TypeAndValue{}}
		t, err := conf.Check(p.ImportPath, fset, parsed[i], info)
		if err != nil {
			return nil, nil, err
		}
		done[p.ImportPath] = t
		pkgs = append(pkgs, wiredPkg{p.ImportPath, t, info, parsed[i]})
	}
	return fset, pkgs, nil
}

// goList runs `go list` in root with args and decodes the packages it
// prints.
func goList(root string, args ...string) ([]goPackage, error) {
	cmd := exec.Command("go", append([]string{"list"}, args...)...)
	cmd.Dir = root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list: %w: %s", err, stderr.String())
	}
	var pkgs []goPackage
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p goPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			return pkgs, nil
		} else if err != nil {
			return nil, err
		}
		pkgs = append(pkgs, p)
	}
}

type importFunc func(string) (*types.Package, error)

func (f importFunc) Import(p string) (*types.Package, error) { return f(p) }

// testHelp reports whether a package only helps tests.
func testHelp(p string) bool {
	base := path.Base(p)
	return strings.HasSuffix(base, "test") || strings.HasSuffix(base, "check") || base == "sim" || base == "testdb" || base == "faults"
}

// unwired lists what the module declares and nothing but tests completes:
//   - an interface no type implements (the code that asks for it does
//     nothing);
//   - a hook, a struct field that holds a function or an interface, that is
//     read and never set;
//   - a field of a struct in facts that is read and never set: a rule that
//     asks for it always gets the same answer.
//
// A field whose comment says it is for tests, and a clock, are left out.
func unwired(pkgs []wiredPkg, facts []string) []string {
	var ifaces []*types.TypeName
	var impls []types.Type
	read, set, fields := map[types.Object]bool{}, map[types.Object]bool{}, map[types.Object]string{}
	for _, p := range pkgs {
		scope := p.types.Scope()
		for _, n := range scope.Names() {
			tn, ok := scope.Lookup(n).(*types.TypeName)
			if !ok || tn.IsAlias() || testHelp(p.path) {
				continue
			}
			named, ok := tn.Type().(*types.Named)
			if !ok || named.TypeParams().Len() > 0 {
				continue
			}
			if it, ok := named.Underlying().(*types.Interface); !ok {
				impls = append(impls, types.NewPointer(named))
			} else if it.NumMethods() > 0 && it.IsMethodSet() {
				ifaces = append(ifaces, tn)
			}
		}
		for _, f := range p.files {
			readFields(p, f, facts, read, set, fields)
		}
	}
	var out []string
	for _, tn := range ifaces {
		it := tn.Type().Underlying().(*types.Interface)
		if !slices.ContainsFunc(impls, func(t types.Type) bool { return types.Implements(t, it) }) {
			out = append(out, shortName(tn.Pkg().Path())+"."+tn.Name())
		}
	}
	for o, name := range fields {
		if read[o] && !set[o] {
			out = append(out, name)
		}
	}
	slices.Sort(out)
	return out
}

// readFields notes the fields f declares that unwired is about (fields, by
// name), and those it reads and sets.
func readFields(p wiredPkg, f *ast.File, facts []string, read, set map[types.Object]bool, fields map[types.Object]string) {
	written := map[*ast.SelectorExpr]bool{}
	write := func(e ast.Expr) {
		if s, ok := ast.Unparen(e).(*ast.SelectorExpr); ok && p.info.Selections[s] != nil {
			set[p.info.Selections[s].Obj()] = true
			written[s] = true
		}
	}
	typeName := ""
	ast.Inspect(f, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.TypeSpec:
			typeName = n.Name.Name
			if st, ok := n.Type.(*ast.StructType); ok && !testHelp(p.path) {
				declared(p, st, shortName(p.path)+"."+typeName, facts, fields)
			}
		case *ast.CompositeLit:
			for i, e := range n.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok && p.info.Uses[id] != nil {
						set[p.info.Uses[id]] = true
					}
				} else if st, ok := structOf(p.info.TypeOf(n)); ok && i < st.NumFields() {
					set[st.Field(i)] = true
				}
			}
		case *ast.AssignStmt:
			for _, l := range n.Lhs {
				write(l)
			}
		case *ast.IncDecStmt:
			write(n.X)
		case *ast.UnaryExpr:
			if n.Op == token.AND {
				write(n.X)
			}
		case *ast.SelectorExpr:
			if s := p.info.Selections[n]; s != nil && s.Kind() == types.FieldVal && !written[n] {
				read[s.Obj()] = true
			}
		}
		return true
	})
}

// declared adds st's fields that unwired is about to fields.
func declared(p wiredPkg, st *ast.StructType, name string, facts []string, fields map[types.Object]string) {
	all := slices.Contains(facts, name)
	above := "" // a comment over several fields is about each of them
	for _, fl := range st.Fields.List {
		if fl.Doc != nil || len(fl.Names) == 0 {
			above = fl.Doc.Text()
		}
		if strings.Contains(strings.ToLower(above+fl.Comment.Text()), "test") {
			continue
		}
		for _, id := range fl.Names {
			o := p.info.Defs[id]
			if o == nil {
				continue
			}
			hook := false
			switch t := o.Type().Underlying().(type) {
			case *types.Signature:
				hook = !slices.Contains([]string{"now", "after", "sleep"}, strings.ToLower(id.Name))
			case *types.Interface:
				hook = t.NumMethods() > 0
			}
			if hook || all {
				fields[o] = name + "." + id.Name
			}
		}
	}
}

// structOf is the struct t, or what t points to, is.
func structOf(t types.Type) (*types.Struct, bool) {
	if t == nil {
		return nil, false
	}
	if pt, ok := t.Underlying().(*types.Pointer); ok {
		t = pt.Elem()
	}
	st, ok := t.Underlying().(*types.Struct)
	return st, ok
}

// shortName is a package's path from the repository root, without internal/.
func shortName(p string) string {
	_, rest, _ := strings.Cut(p, "/mergepace/mergepace/")
	return strings.TrimPrefix(rest, "internal/")
}

// ruleFacts are the structs whose every field the server fills.
var ruleFacts = []string{"mergerule.Facts", "dispatch.RepoFacts"}

// readNotWired is notwired.txt: why each name may be unwired.
func readNotWired(t *testing.T) map[string]string {
	t.Helper()
	b, err := os.ReadFile("notwired.txt")
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for line := range strings.Lines(string(b)) {
		if line = strings.TrimSpace(line); line == "" || line[0] == '#' {
			continue
		}
		name, why, _ := strings.Cut(line, ": ")
		if why == "" || out[name] != "" {
			t.Errorf("notwired.txt: %q needs a reason, and one line only", name)
		}
		out[name] = why
	}
	return out
}

// What the module declares, the running server reaches: an interface with no
// implementation, a hook nobody sets or a fact nobody fills is a feature
// that was closed as done and does nothing (owner, 2026-12-24: the check
// after an error's fix is deployed, lessons, an approval rule).
func TestEverythingIsWired(t *testing.T) {
	t.Parallel()
	if raceOn {
		t.Skip("reads the source only, many times slower with -race: the run without it checks the same")
	}
	_, pkgs, err := loadModule("../..")
	if err != nil {
		t.Fatal(err)
	}
	found, notWired := unwired(pkgs, ruleFacts), readNotWired(t)
	for _, name := range found {
		if notWired[name] == "" {
			t.Errorf("%s: nothing outside tests completes it, so the running server does nothing with it. Connect it in this pull request. If another task will, add it to internal/archcheck/notwired.txt with that task's number", name)
		}
	}
	for name := range notWired {
		if !slices.Contains(found, name) {
			t.Errorf("%s is wired now, or gone: take it out of internal/archcheck/notwired.txt", name)
		}
	}
}

// The check itself, on a made-up module.
func TestUnwired(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, src := range map[string]string{
		"go.mod": "module github.com/mergepace/mergepace/x\n\ngo 1.27\n",
		"rule/rule.go": `package rule

type Done interface{ Do() }
type Missing interface{ Never() }
type Facts struct {
	Filled bool
	Never  bool
	Count  int
}
type Hooks struct {
	Set   func()
	Unset func()
	Ask   Missing
	Now   func()
	// Fake and Fake2 are set by tests.
	Fake  func()
	Fake2 func()
}

func Use(f Facts, h Hooks, d any) bool {
	h.Set()
	h.Unset()
	h.Fake()
	h.Fake2()
	h.Now()
	if m, ok := d.(Missing); ok {
		m.Never()
	}
	h.Ask.Never()
	d.(Done).Do()
	f.Count++
	return f.Filled || f.Never || f.Count > 1
}
`,
		"main.go": `package main

import "github.com/mergepace/mergepace/x/rule"

type doer struct{}

func (*doer) Do() {}

func main() { rule.Use(rule.Facts{Filled: true}, rule.Hooks{Set: func() {}}, &doer{}) }
`,
	} {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, pkgs, err := loadModule(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"x/rule.Facts.Never", "x/rule.Hooks.Ask", "x/rule.Hooks.Unset", "x/rule.Missing"}
	if got := unwired(pkgs, []string{"x/rule.Facts"}); !slices.Equal(got, want) {
		t.Errorf("unwired %q, want %q", got, want)
	}
}
