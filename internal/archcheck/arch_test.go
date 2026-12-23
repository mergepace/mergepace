package archcheck

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/testclockcheck/scan"
)

// webDir is the package that only gets smaller, from the repository root.
const webDir = "internal/web"

// source is one Go file, with its path from the repository root.
type source struct {
	name string
	file *ast.File
}

// long is a function over longFunc lines.
type long struct {
	at    string // file: Type.Name
	lines int
}

// counts is what the limits in max.go are about.
type counts struct {
	webFiles, methods, fields int
	globalMaps                []string // file: variable
	longFuncs                 []long   // the shortest first: the newest is likely among them
}

// count counts files, which hold no test files.
func count(fset *token.FileSet, files []source) counts {
	var c counts
	for _, s := range files {
		web := path.Dir(s.name) == webDir
		if web {
			c.webFiles++
		}
		for _, d := range s.file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if web && d.Recv != nil && len(d.Recv.List) > 0 && scan.RecvName(d.Recv.List[0].Type) == "Server" {
					c.methods++
				}
				if n := fset.Position(d.End()).Line - fset.Position(d.Pos()).Line + 1; n > longFunc {
					c.longFuncs = append(c.longFuncs, long{s.name + ": " + scan.FuncName(d), n})
				}
			case *ast.GenDecl:
				for _, spec := range d.Specs {
					switch spec := spec.(type) {
					case *ast.TypeSpec:
						if st, ok := spec.Type.(*ast.StructType); ok && web && spec.Name.Name == "Server" {
							c.fields += fieldCount(st)
						}
					case *ast.ValueSpec:
						for i, id := range spec.Names {
							if isSyncMap(spec.Type) || i < len(spec.Values) && isSyncMap(spec.Values[i]) {
								c.globalMaps = append(c.globalMaps, s.name+": "+id.Name)
							}
						}
					}
				}
			}
		}
	}
	slices.SortFunc(c.longFuncs, func(a, b long) int { return cmp.Or(a.lines-b.lines, strings.Compare(a.at, b.at)) })
	slices.Sort(c.globalMaps)
	return c
}

// fieldCount is the fields of st: each name of a line counts, and an embedded
// type is one.
func fieldCount(st *ast.StructType) int {
	n := 0
	for _, f := range st.Fields.List {
		n += max(len(f.Names), 1)
	}
	return n
}

// isSyncMap says whether e is the type sync.Map or a value of it (sync.Map{},
// &sync.Map{}, new(sync.Map)). nil isn't.
func isSyncMap(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.UnaryExpr:
		return isSyncMap(x.X)
	case *ast.StarExpr:
		return isSyncMap(x.X)
	case *ast.CompositeLit:
		return isSyncMap(x.Type)
	case *ast.CallExpr:
		id, ok := x.Fun.(*ast.Ident)
		return ok && id.Name == "new" && len(x.Args) == 1 && isSyncMap(x.Args[0])
	case *ast.SelectorExpr:
		p, ok := x.X.(*ast.Ident)
		return ok && p.Name == "sync" && x.Sel.Name == "Map"
	}
	return false
}

// limits are the constants of max.go, as one value so the check can be tested
// with others.
type limits struct{ webFiles, methods, fields, globalMaps, longFuncs int }

// over is a line for each count above its limit: what grew, and where the
// code goes instead.
func over(c counts, m limits) []string {
	var out []string
	add := func(n, limit int, what, instead string) {
		if n > limit {
			out = append(out, fmt.Sprintf("%d %s, and the limit is %d. %s", n, what, limit, instead))
		}
	}
	add(c.webFiles, m.webFiles, "source files in "+webDir,
		"It only gets smaller: put new logic in its own package, which takes what it needs as arguments (docs/web-packages.md).")
	add(c.methods, m.methods, "methods on web.Server",
		"Write a function in the package the logic belongs to, and call it from the route (docs/web-packages.md).")
	add(c.fields, m.fields, "fields on web.Server",
		"Keep the state in the package that uses it, behind one field that is there already (docs/web-packages.md).")
	add(len(c.globalMaps), m.globalMaps, "package variables that are a sync.Map",
		"Make it a field of the value the state is about. They are: "+strings.Join(c.globalMaps, ", ")+".")
	names := make([]string, 0, 10)
	for _, f := range c.longFuncs[:min(10, len(c.longFuncs))] {
		names = append(names, fmt.Sprintf("%s (%d)", f.at, f.lines))
	}
	add(len(c.longFuncs), m.longFuncs, fmt.Sprintf("functions over %d lines", longFunc),
		"Split the new one along its steps. The shortest of them, likely the new one among them: "+strings.Join(names, ", ")+".")
	return out
}

// #405: internal/web, its Server, hidden state and long functions only get
// smaller.
func TestSizesOnlyShrink(t *testing.T) {
	t.Parallel()
	const root = "../.."
	fset := token.NewFileSet()
	var files []source
	for _, dir := range []string{"internal", "cmd"} {
		err := scan.WalkGo(root, root+"/"+dir, func(p string) bool { return !strings.HasSuffix(p, "_test.go") }, func(p, rel string) error {
			f, err := parser.ParseFile(fset, p, nil, parser.SkipObjectResolution)
			files = append(files, source{rel, f})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	c := count(fset, files)
	if c.webFiles == 0 || c.methods == 0 || c.fields == 0 {
		t.Fatalf("nothing counted in %s: %d files, %d methods, %d fields", webDir, c.webFiles, c.methods, c.fields)
	}
	for _, line := range over(c, limits{maxWebFiles, maxServerMethods, maxServerFields, maxGlobalMaps, maxLongFuncs}) {
		t.Error(line)
	}
	t.Logf("now: %d files (limit %d), %d methods (%d), %d fields (%d), %d sync.Map variables (%d), %d long functions (%d)",
		c.webFiles, maxWebFiles, c.methods, maxServerMethods, c.fields, maxServerFields, len(c.globalMaps), maxGlobalMaps, len(c.longFuncs), maxLongFuncs)
}

func TestCount(t *testing.T) {
	t.Parallel()
	body := func(lines int) string { return "{" + strings.Repeat("\n", lines-1) + "}\n" }
	fset := token.NewFileSet()
	var files []source
	for name, src := range map[string]string{
		"internal/web/a.go": "package web\ntype Server struct {\n\tA, B int\n\tC string\n\tlog\n}\n" +
			"func (s *Server) One() {}\nfunc (s Server) two() {}\nfunc (o *Other) Three() {}\n" +
			"var states sync.Map // *Server -> state\nvar p, q = &sync.Map{}, 1\nvar n = new(sync.Map)\nvar plain map[string]int\n",
		"internal/web/snap/b.go": "package snap\ntype Server struct{ X int }\nfunc (s *Server) Not() {}\n",
		"internal/route/c.go": "package route\nvar hooks sync.Map\nfunc fits() " + body(longFunc) + "func tooLong() " + body(longFunc+1) +
			"func f() { var inside sync.Map; _ = &inside }\n",
	} {
		f, err := parser.ParseFile(fset, name, src, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, source{name, f})
	}
	c := count(fset, files)
	if c.webFiles != 1 || c.methods != 2 || c.fields != 4 {
		t.Errorf("web: %d files, %d methods, %d fields; want 1, 2 and 4", c.webFiles, c.methods, c.fields)
	}
	if got, want := strings.Join(c.globalMaps, " "), "internal/route/c.go: hooks internal/web/a.go: n internal/web/a.go: p internal/web/a.go: states"; got != want {
		t.Errorf("sync.Map variables %q, want %q", got, want)
	}
	if len(c.longFuncs) != 1 || c.longFuncs[0] != (long{"internal/route/c.go: tooLong", longFunc + 1}) {
		t.Errorf("long functions %v, want only tooLong", c.longFuncs)
	}
}

func TestOver(t *testing.T) {
	t.Parallel()
	c := counts{webFiles: 3, methods: 3, fields: 3, globalMaps: []string{"a", "b", "c"}, longFuncs: []long{{"x.go: a", 151}, {"x.go: b", 152}, {"x.go: c", 900}}}
	for name, tc := range map[string]struct {
		m    limits
		want int
	}{
		"equal":          {limits{3, 3, 3, 3, 3}, 0},
		"under":          {limits{4, 4, 4, 4, 4}, 0},
		"over, each one": {limits{2, 2, 2, 2, 2}, 5},
		"over, only one": {limits{3, 2, 3, 3, 3}, 1},
	} {
		got := over(c, tc.m)
		if len(got) != tc.want {
			t.Errorf("%s: %d lines, want %d: %q", name, len(got), tc.want, got)
		}
		for _, l := range got {
			if !strings.Contains(l, "3 ") || !strings.Contains(l, "the limit is 2") {
				t.Errorf("%s: a line without its numbers: %q", name, l)
			}
		}
	}
}
