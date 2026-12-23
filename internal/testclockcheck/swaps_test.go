package testclockcheck

import (
	"go/ast"
	"go/token"
	"strings"
)

// parsedFile is one Go file of a package, with its path from the repository
// root.
type parsedFile struct {
	Name string
	File *ast.File
}

// pkgVars returns the package-level variables declared in the files, by name.
func pkgVars(files []parsedFile) map[string]bool {
	vars := map[string]bool{}
	for _, pf := range files {
		for _, d := range pf.File.Decls {
			gd, ok := d.(*ast.GenDecl)
			if !ok || gd.Tok != token.VAR {
				continue
			}
			for _, s := range gd.Specs {
				for _, id := range s.(*ast.ValueSpec).Names {
					vars[id.Name] = true
				}
			}
		}
	}
	return vars
}

// assignedVar returns the package-level variable that e assigns to ("" if
// none). A name declared inside the function (it has a local object) does not
// count.
//
//lint:ignore SA1019 the check reads only syntax, without type information, so it needs ast.Object to tell a local name from a package-level one
func assignedVar(e ast.Expr, vars map[string]bool, topLevel map[*ast.Object]bool) string {
	id, ok := e.(*ast.Ident)
	if !ok || id.Name == "_" || !vars[id.Name] {
		return ""
	}
	if id.Obj != nil && !topLevel[id.Obj] {
		return ""
	}
	return id.Name
}

// scanSwaps finds tests that assign a package-level variable (the swap rule
// in AGENTS.md): a parallel test must not, and any other test must restore it
// with t.Cleanup. files are all the Go files of one package.
func scanSwaps(files []parsedFile) []finding {
	vars := pkgVars(files)
	if len(vars) == 0 {
		return nil
	}
	var out []finding
	for _, pf := range files {
		if !strings.HasSuffix(pf.Name, "_test.go") {
			continue
		}
		//lint:ignore SA1019 same reason as assignedVar: syntax only, no type information
		topLevel := map[*ast.Object]bool{}
		for _, d := range pf.File.Decls {
			if gd, ok := d.(*ast.GenDecl); ok && gd.Tok == token.VAR {
				for _, s := range gd.Specs {
					for _, id := range s.(*ast.ValueSpec).Names {
						if id.Obj != nil {
							topLevel[id.Obj] = true
						}
					}
				}
			}
		}
		for _, d := range pf.File.Decls {
			fd, ok := d.(*ast.FuncDecl)
			if !ok || fd.Recv != nil || fd.Body == nil || !strings.HasPrefix(fd.Name.Name, "Test") || fd.Name.Name == "TestMain" {
				continue
			}
			var assigned string
			parallel, cleanup := false, false
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					if x.Tok != token.DEFINE {
						for _, l := range x.Lhs {
							if v := assignedVar(l, vars, topLevel); v != "" && assigned == "" {
								assigned = v
							}
						}
					}
				case *ast.IncDecStmt:
					if v := assignedVar(x.X, vars, topLevel); v != "" && assigned == "" {
						assigned = v
					}
				case *ast.CallExpr:
					if sel, ok := x.Fun.(*ast.SelectorExpr); ok {
						switch sel.Sel.Name {
						case "Parallel":
							parallel = true
						case "Cleanup":
							cleanup = true
						}
					}
				}
				return true
			})
			switch {
			case assigned != "" && parallel:
				out = append(out, finding{pf.Name, fd.Name.Name, "is parallel and assigns the package-level variable " + assigned + ": a parallel test never swaps shared state"})
			case assigned != "" && !cleanup:
				out = append(out, finding{pf.Name, fd.Name.Name, "assigns the package-level variable " + assigned + " without restoring it in t.Cleanup"})
			}
		}
	}
	return out
}
