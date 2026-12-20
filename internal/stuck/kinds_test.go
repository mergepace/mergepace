package stuck

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Every string constant a non-test file of this package gives an Item's
// Kind, or passes to add as one, is in Kinds.
func TestKindsListsEveryKind(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	consts := map[string]string{}
	var used []string
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ValueSpec:
				for i, id := range n.Names {
					if i < len(n.Values) {
						if lit, ok := n.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							consts[id.Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			case *ast.KeyValueExpr:
				if k, ok := n.Key.(*ast.Ident); ok && k.Name == "Kind" {
					if v, ok := n.Value.(*ast.Ident); ok {
						used = append(used, v.Name)
					}
				}
			case *ast.CallExpr:
				if fn, ok := n.Fun.(*ast.Ident); ok && fn.Name == "add" && len(n.Args) > 0 {
					if v, ok := n.Args[0].(*ast.Ident); ok {
						used = append(used, v.Name)
					}
				}
			}
			return true
		})
	}
	if len(used) < 20 {
		t.Fatalf("found only %d kinds in use: the test no longer reads the source right", len(used))
	}
	for _, name := range used {
		v, ok := consts[name]
		if !ok {
			continue // a variable, not a kind constant
		}
		if !slices.Contains(Kinds, v) {
			t.Errorf("kind %s (%q) is missing from Kinds", name, v)
		}
	}
}
