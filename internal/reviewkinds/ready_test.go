package reviewkinds

import (
	"go/ast"
	"go/parser"
	"go/token"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestReadyMadeHasTheEightWithinLimits(t *testing.T) {
	t.Parallel()
	want := []string{"Security", "Database", "Design", "Tests", "API compatibility", "Dependencies", "Speed", TryItName}
	var got []string
	for _, k := range ReadyMade() {
		got = append(got, k.Name)
		if k.Text == "" || utf8.RuneCountInString(k.Text) > MaxTextLen {
			t.Errorf("%s: text is empty or over %d characters", k.Name, MaxTextLen)
		}
		if k.Size != SizeStandard && k.Size != SizeStrong {
			t.Errorf("%s: bad size %q", k.Name, k.Size)
		}
		if len(k.Files) != 0 || len(k.Labels) != 0 {
			t.Errorf("%s: ready-made starts with no files until the repository gives them", k.Name)
		}
		// Try the app is advice only at first (docs/design/kinds/tryit.md,
		// "Build order"); the rest start needed.
		if k.Needed() == IsTryIt(k.Name) {
			t.Errorf("%s: needed is %v", k.Name, k.Needed())
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestOffersOnlySecurityFromTheRiskyFiles(t *testing.T) {
	t.Parallel()
	tree := []string{
		"go.mod", "main.go", "main_test.go",
		"db/migrations/001.sql", "web/templates/page.html", "api/openapi.yaml", "README.md",
	}
	offers := Offers(tree)
	if len(offers) != 1 || offers[0].Kind.Name != "Security" {
		t.Fatalf("only Security is filled in by Mergepace itself, from the risky files: %+v", offers)
	}
	o := offers[0]
	if !slices.Contains(o.Kind.Files, "go.mod") || o.Count == 0 {
		t.Errorf("Security should come from the risky files found: %+v", o)
	}
	if err := o.Kind.Validate(); err != nil {
		t.Errorf("an offer must be a kind that can be saved: %v", err)
	}
	if !strings.HasSuffix(o.Reason, ".") || strings.Count(o.Reason, ". ") > 0 {
		t.Errorf("reason must be one sentence: %q", o.Reason)
	}
}

// TestReadyHoldsNoFileNames fails when a file ending, a framework or a folder
// name comes back into ready.go (owner, 2026-12-27: nothing depends on a
// language, a framework or a folder name; an agent proposes the files).
func TestReadyHoldsNoFileNames(t *testing.T) {
	t.Parallel()
	f, err := parser.ParseFile(token.NewFileSet(), "ready.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	ending := regexp.MustCompile(`(^|[^A-Za-z])\.[A-Za-z0-9]{1,8}($|[^A-Za-z0-9 ])|\*|/`)
	known := []string{"migrat", "alembic", "templates", "openapi", "swagger", "proto", "graphql", "package.json", "go.mod", "gemfile", "cargo", "pyproject", "requirements", "gradle", "pom.xml", "composer", "__tests__", "spec", "_test", "test_", ".sql", ".html", ".css"}
	ast.Inspect(f, func(n ast.Node) bool {
		if _, ok := n.(*ast.ImportSpec); ok {
			return false
		}
		lit, ok := n.(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING {
			return true
		}
		v, err := strconv.Unquote(lit.Value)
		if err != nil {
			t.Fatal(err)
		}
		if v != "/" && ending.MatchString(v) { // "/" alone trims a path
			t.Errorf("ready.go holds a file pattern, ending or folder: %q", v)
		}
		for _, k := range known {
			if strings.Contains(strings.ToLower(v), k) {
				t.Errorf("ready.go names %q in %q", k, v)
			}
		}
		return true
	})
}

func TestNoFilesNoOffers(t *testing.T) {
	t.Parallel()
	if got := Offers(nil); len(got) != 0 {
		t.Fatalf("an empty list gives no reason: %+v", got)
	}
}
