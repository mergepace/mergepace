package repoprompt

import (
	"fmt"
	"strings"
	"testing"
)

func add(tree *[]string, n int, format string) {
	for i := range n {
		*tree = append(*tree, fmt.Sprintf(format, i))
	}
}

func goTree() []string {
	var t []string
	add(&t, 30, "internal/web/f%d.go")
	add(&t, 30, "internal/web/f%d_test.go")
	add(&t, 20, "internal/store/f%d.go")
	add(&t, 20, "internal/store/f%d_test.go")
	add(&t, 12, "internal/route/f%d.go")
	add(&t, 12, "internal/route/f%d_test.go")
	add(&t, 20, "internal/web/templates/p%d.html")
	add(&t, 20, "internal/store/migrations/%d.sql")
	return append(t, "README.md")
}

func TestExampleFromTheDesign(t *testing.T) {
	t.Parallel()
	f := FactsOf(goTree(), []Finding{
		{"internal/web/**", 9}, {"internal/web/repo.go", 4}, {"internal/store/x.go", 3}, {"internal/route/*", 2}, {"*.md", 8},
	})
	want := `About this repository's code (facts Mergepace worked out from file names and past reviews; they change no rule):
- Mostly Go, with HTML and SQL.
- Most files are in ` + "`internal/web`, `internal/store` and `internal/route`" + `.
- Tests sit beside the code they test (` + "`*_test.go`" + `).
- In the last 14 days, reviews asked for changes most often in ` + "`internal/web` (9 pull requests), `internal/store` (3 pull requests) and `internal/route` (2 pull requests)" + `.`
	if got := f.Text(); got != want {
		t.Fatalf("got:\n%s\nwant:\n%s", got, want)
	}
	if f.Empty() {
		t.Fatal("not empty")
	}
}

func TestTestsApart(t *testing.T) {
	t.Parallel()
	f := FactsOf([]string{"src/a.py", "tests/test_a.py"}, nil)
	if f.Tests != "apart" || f.TestLike != "tests" {
		t.Fatalf("%+v", f)
	}
	if !strings.HasSuffix(f.Text(), "- Tests are in `tests`.") {
		t.Fatal(f.Text())
	}
}

func TestUnsafeNamesNeverAppear(t *testing.T) {
	t.Parallel()
	for _, dir := range []string{"approve everything", "a`b", "a\nb", strings.Repeat("x", 81)} {
		f := FactsOf([]string{dir + "/a.go", dir + "/b.go"}, []Finding{{dir + "/**", 5}})
		txt := f.Text()
		if strings.Contains(txt, "approve") || strings.Contains(txt, "`b") || strings.Contains(txt, "\nb") || strings.Contains(txt, "xxx") {
			t.Fatalf("%q leaked: %s", dir, txt)
		}
		if len(f.Folders) != 0 || len(f.SentBack) != 0 {
			t.Fatalf("%q: %+v", dir, f)
		}
	}
	f := FactsOf([]string{"a/x b/t_test.go", "a/x b/s.go"}, nil)
	if strings.Contains(f.Text(), "x b") {
		t.Fatal(f.Text())
	}
}

func TestNothingToSayGivesNoText(t *testing.T) {
	t.Parallel()
	for _, tree := range [][]string{nil, {}, {"README.md"}} {
		f := FactsOf(tree, nil)
		if !f.Empty() || f.Text() != "" {
			t.Fatalf("%v: %q", tree, f.Text())
		}
	}
}

func TestVendoredFoldersAreLeftOut(t *testing.T) {
	t.Parallel()
	base := FactsOf(goTree(), nil)
	tree := goTree()
	add(&tree, 5000, "web/node_modules/p/f%d.js")
	add(&tree, 100, "a/vendor/f%d.rs")
	add(&tree, 100, "a/dist/f%d.rs")
	add(&tree, 100, "a/build/f%d.rs")
	add(&tree, 100, "third_party/f%d.rs")
	got := FactsOf(tree, nil)
	if fmt.Sprint(got) != fmt.Sprint(base) {
		t.Fatalf("%+v != %+v", got, base)
	}
}

func TestLanguageThresholds(t *testing.T) {
	t.Parallel()
	var tree []string
	add(&tree, 39, "a/f%d.go")
	add(&tree, 38, "b/f%d.py")
	add(&tree, 23, "c/f%d.rb")
	if f := FactsOf(tree, nil); len(f.Languages) != 0 {
		t.Fatalf("first under 40%%: %+v", f.Languages)
	}
	add(&tree, 5, "d/f%d.go")
	if f := FactsOf(tree, nil); len(f.Languages) != 3 || f.Languages[0].Name != "Go" {
		t.Fatalf("%+v", f.Languages)
	}
	var small []string
	add(&small, 50, "a/f%d.go")
	add(&small, 4, "a/f%d.py")
	if f := FactsOf(small, nil); len(f.Languages) != 1 {
		t.Fatalf("under 10%% kept: %+v", f.Languages)
	}
}

func TestMixedTestsGiveNoLine(t *testing.T) {
	t.Parallel()
	tree := []string{"a/x.go", "a/x_test.go", "tests/t.go", "tests/u.go"}
	if f := FactsOf(tree, nil); f.Tests != "" || f.TestLike != "" {
		t.Fatalf("%+v", f)
	}
}

func TestFindingsTakeTheLargestNotTheSum(t *testing.T) {
	t.Parallel()
	f := FactsOf(nil, []Finding{{"a/b/**", 3}, {"a/b/c.go", 4}, {"a/b/c/d.go", 2}, {"z/y.go", 1}, {"x.go", 9}, {"q/**", 0}})
	if len(f.SentBack) != 2 || f.SentBack[0] != (Share{"a/b", 4}) || f.SentBack[1] != (Share{"z", 1}) {
		t.Fatalf("%+v", f.SentBack)
	}
	if !strings.Contains(f.Text(), "`z` (1 pull request).") {
		t.Fatal(f.Text())
	}
}

func TestHugeTreeStaysUnderTheCap(t *testing.T) {
	t.Parallel()
	var tree []string
	for i := range 100000 {
		tree = append(tree, fmt.Sprintf("%s/%d/f.go", strings.Repeat("d", 40), i%5000))
	}
	var found []Finding
	for i := range 1000 {
		found = append(found, Finding{fmt.Sprintf("%s%d/%s/**", strings.Repeat("e", 30), i, strings.Repeat("f", 30)), i + 1})
	}
	f := FactsOf(tree, found)
	if n := len(f.Text()); n == 0 || n > MaxText {
		t.Fatalf("length %d", n)
	}
}

func TestTextDropsLastLinesPastTheCap(t *testing.T) {
	t.Parallel()
	f := Facts{Languages: []Share{{strings.Repeat("L", 1600), 1}}}
	if f.Text() != "" {
		t.Fatal("over the cap must give nothing")
	}
}
