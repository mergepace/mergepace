package principles

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func files(paths ...string) []File {
	out := make([]File, len(paths))
	for i, p := range paths {
		out[i] = File{Path: p, Additions: 10, Deletions: 5}
	}
	return out
}

func TestEvaluateKinds(t *testing.T) {
	t.Parallel()
	goPairs := []Pair{{Code: "**/*.go", Test: "**/*_test.go"}}
	cases := []struct {
		name string
		c    Check
		in   Input
		want Outcome
		file string
	}{
		// max_lines: 15 lines per file.
		{"max_lines pass", Check{Kind: MaxLines, Max: 30}, Input{Files: files("a.go", "b.go")}, Pass, ""},
		{"max_lines fail", Check{Kind: MaxLines, Max: 29}, Input{Files: files("a.go", "b.go")}, Fail, ""},
		{"max_lines not touched", Check{Kind: MaxLines, Max: 1, AppliesTo: []string{"internal/**"}}, Input{Files: files("docs/a.md")}, NotTouched, ""},
		{"max_lines except in", Check{Kind: MaxLines, Max: 15, ExceptIn: []string{"gen/**"}}, Input{Files: files("a.go", "gen/b.go")}, Pass, ""},

		{"max_files pass", Check{Kind: MaxFiles, Max: 2}, Input{Files: files("a", "b")}, Pass, ""},
		{"max_files fail", Check{Kind: MaxFiles, Max: 1}, Input{Files: files("a", "b")}, Fail, ""},
		{"max_files not touched", Check{Kind: MaxFiles, Max: 1, AppliesTo: []string{"x/**"}}, Input{Files: files("a", "b")}, NotTouched, ""},
		{"max_files except in", Check{Kind: MaxFiles, Max: 1, ExceptIn: []string{"b"}}, Input{Files: files("a", "b")}, Pass, ""},

		{"touches pass", Check{Kind: Touches, Paths: []string{"go.mod"}}, Input{Files: files("a.go")}, Pass, ""},
		{"touches fail", Check{Kind: Touches, Paths: []string{"go.mod"}}, Input{Files: files("a.go", "go.mod")}, Fail, "go.mod"},
		{"touches fail ignoring case", Check{Kind: Touches, Paths: []string{"GO.mod"}}, Input{Files: files("go.MOD")}, Fail, "go.MOD"},
		{"touches not touched", Check{Kind: Touches, Paths: []string{"go.mod"}, AppliesTo: []string{"web/**"}}, Input{Files: files("go.mod")}, NotTouched, ""},
		{"touches except in", Check{Kind: Touches, Paths: []string{"**/*.sql"}, ExceptIn: []string{"testdata/**"}}, Input{Files: files("a.go", "testdata/x.sql")}, Pass, ""},

		{"only_in pass", Check{Kind: OnlyIn, Paths: []string{"docs/**"}}, Input{Files: files("docs/a.md")}, Pass, ""},
		{"only_in fail", Check{Kind: OnlyIn, Paths: []string{"docs/**"}}, Input{Files: files("docs/a.md", "main.go")}, Fail, "main.go"},
		{"only_in fail on case", Check{Kind: OnlyIn, Paths: []string{"docs/**"}}, Input{Files: files("DOCS/a.md")}, Fail, "DOCS/a.md"},
		{"only_in not touched", Check{Kind: OnlyIn, Paths: []string{"docs/**"}, AppliesTo: []string{"web/**"}}, Input{Files: files("main.go")}, NotTouched, ""},
		{"only_in except in", Check{Kind: OnlyIn, Paths: []string{"docs/**"}, ExceptIn: []string{"README.md"}}, Input{Files: files("docs/a.md", "README.md")}, Pass, ""},

		{"outside_paths pass", Check{Kind: OutsidePaths}, Input{Files: files("internal/x/a.go"), Task: "#12", TaskPaths: []string{"internal/x/**"}}, Pass, ""},
		{"outside_paths names no task", Check{Kind: OutsidePaths}, Input{Files: files("main.go")}, Pass, ""},
		{"outside_paths fail", Check{Kind: OutsidePaths}, Input{Files: files("internal/x/a.go", "main.go"), Task: "#12", TaskPaths: []string{"internal/x/**"}}, Fail, "main.go"},
		{"outside_paths unread", Check{Kind: OutsidePaths}, Input{Files: files("internal/x/a.go"), Task: "#12", TaskPathsUnread: true}, Fail, ""},
		{"outside_paths not touched", Check{Kind: OutsidePaths, AppliesTo: []string{"web/**"}}, Input{Files: files("main.go"), Task: "#12"}, NotTouched, ""},
		{"outside_paths except in", Check{Kind: OutsidePaths, ExceptIn: []string{"go.sum"}}, Input{Files: files("internal/x/a.go", "go.sum"), Task: "#12", TaskPaths: []string{"internal/x/**"}}, Pass, ""},

		{"code_without_tests pass", Check{Kind: CodeWithoutTests}, Input{Files: files("a.go", "a_test.go"), Found: goPairs}, Pass, ""},
		{"code_without_tests no code", Check{Kind: CodeWithoutTests}, Input{Files: files("README.md"), Found: goPairs}, Pass, ""},
		{"code_without_tests fail", Check{Kind: CodeWithoutTests}, Input{Files: files("README.md", "a.go"), Found: goPairs}, Fail, "a.go"},
		{"code_without_tests added pair", Check{Kind: CodeWithoutTests, Pairs: []Pair{{Code: "**/*.rs", Test: "tests/**"}}}, Input{Files: files("src/a.rs"), Found: goPairs}, Fail, "src/a.rs"},
		{"code_without_tests added pair passes", Check{Kind: CodeWithoutTests, Pairs: []Pair{{Code: "**/*.rs", Test: "tests/**"}}}, Input{Files: files("src/a.rs", "tests/a.rs")}, Pass, ""},
		{"code_without_tests not touched", Check{Kind: CodeWithoutTests, AppliesTo: []string{"internal/**"}}, Input{Files: files("cmd/a.go"), Found: goPairs}, NotTouched, ""},
		{"code_without_tests except in", Check{Kind: CodeWithoutTests, ExceptIn: []string{"cmd/**"}}, Input{Files: files("cmd/a.go", "README.md"), Found: goPairs}, Pass, ""},

		{"code_without_docs pass", Check{Kind: CodeWithoutDocs, Paths: []string{"docs/**"}}, Input{Files: files("a.go", "docs/a.md")}, Pass, ""},
		{"code_without_docs fail", Check{Kind: CodeWithoutDocs, Paths: []string{"docs/**"}}, Input{Files: files("a.go")}, Fail, "a.go"},
		{"code_without_docs not touched", Check{Kind: CodeWithoutDocs, Paths: []string{"docs/**"}, AppliesTo: []string{"internal/web/**"}}, Input{Files: files("a.go")}, NotTouched, ""},
		{"code_without_docs except in", Check{Kind: CodeWithoutDocs, Paths: []string{"docs/**"}, AppliesTo: []string{"internal/**"}, ExceptIn: []string{"**/*_test.go"}}, Input{Files: files("internal/a_test.go")}, NotTouched, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := Evaluate(tc.c, tc.in)
			if r.Outcome != tc.want || r.File != tc.file || r.Reason == "" {
				t.Errorf("Evaluate = %+v, want %s on %q with a reason", r, tc.want, tc.file)
			}
		})
	}
}

// A language Mergepace doesn't know never passes as "No code changed": a
// reviewer answers. What is known, by the files found or by the check's own
// pairs, is decided first, as before.
func TestCodeWithoutTestsAsksWhenItCantTell(t *testing.T) {
	t.Parallel()
	goPairs := []Pair{{Code: "**/*.go", Test: "**/*_test.go"}}
	rust := Check{Kind: CodeWithoutTests, Pairs: []Pair{{Code: "**/*.rs", Test: "tests/**"}}}
	any := Check{Kind: CodeWithoutTests}
	cases := []struct {
		name  string
		c     Check
		found []Pair
		files []string
		want  Outcome
		file  string
	}{
		{"a language not listed, nothing found", any, nil, []string{"README.md", "src/lib.rs"}, AskReviewer, "src/lib.rs"},
		{"its tests can't be told either", any, nil, []string{"lib/a.ex", "test/a_test.exs"}, AskReviewer, "lib/a.ex"},
		{"a language not listed beside a known one", any, goPairs, []string{"src/App.kt"}, AskReviewer, "src/App.kt"},
		{"a listed language new to the repository", any, goPairs, []string{"tools/x.py"}, AskReviewer, "tools/x.py"},
		{"a script and a file with no ending", any, goPairs, []string{"Makefile", "run.sh"}, AskReviewer, "Makefile"},
		{"a build file named as text", any, nil, []string{"CMakeLists.txt"}, AskReviewer, "CMakeLists.txt"},
		{"known code still fails", any, goPairs, []string{"src/App.kt", "a.go"}, Fail, "a.go"},
		{"a known test still passes", any, goPairs, []string{"src/App.kt", "a.go", "a_test.go"}, Pass, ""},
		{"the check's own code first", rust, nil, []string{"src/App.kt", "src/lib.rs"}, Fail, "src/lib.rs"},
		{"the check's own tests first", rust, nil, []string{"src/App.kt", "tests/lib.rs"}, Pass, ""},
		{"documents, pictures, settings and data", any, goPairs, []string{"docs/a.rst", "LICENSE", "logo.PNG", ".github/workflows/ci.yml", "go.mod", "go.sum", "Cargo.lock", ".gitignore"}, Pass, ""},
		{"the same with nothing found", any, nil, []string{"README.md", "config.toml"}, Pass, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := Evaluate(tc.c, Input{Files: files(tc.files...), Found: tc.found})
			if r.Outcome != tc.want || r.File != tc.file {
				t.Errorf("Evaluate = %+v, want %s on %q", r, tc.want, tc.file)
			}
			if r.Outcome == AskReviewer && r.Reason != "Mergepace can't tell the tests in these files, so a reviewer checks it" {
				t.Errorf("reason %q", r.Reason)
			}
		})
	}
}

func added(path string, lines ...string) File {
	f := File{Path: path, Additions: len(lines)}
	for i, l := range lines {
		f.Added = append(f.Added, Line{N: i + 1, Text: l})
	}
	return f
}

func TestEvaluateAddsPattern(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		c    Check
		in   []File
		want Outcome
		file string
		line int
	}{
		{"plain pass", Check{Kind: AddsPattern, Pattern: "net/http"}, []File{added("a.go", "import \"fmt\"")}, Pass, "", 0},
		{"plain fail", Check{Kind: AddsPattern, Pattern: "net/http"}, []File{added("a.go", "x", "import \"net/http\"")}, Fail, "a.go", 2},
		{"plain is not a regexp", Check{Kind: AddsPattern, Pattern: "a.c"}, []File{added("a.go", "abc")}, Pass, "", 0},
		{"regexp fail", Check{Kind: AddsPattern, Pattern: `a.c`, Regexp: true}, []File{added("a.go", "abc")}, Fail, "a.go", 1},
		{"not touched", Check{Kind: AddsPattern, Pattern: "net/http", AppliesTo: []string{"web/**"}}, []File{added("a.go", "net/http")}, NotTouched, "", 0},
		{"except in", Check{Kind: AddsPattern, Pattern: "net/http", ExceptIn: []string{"internal/integration/**"}},
			[]File{added("internal/integration/c.go", "net/http"), added("a.go", "x")}, Pass, "", 0},
		{"applies to", Check{Kind: AddsPattern, Pattern: "net/http", AppliesTo: []string{"internal/**"}},
			[]File{added("cmd/a.go", "net/http"), added("internal/web/b.go", "y", "net/http")}, Fail, "internal/web/b.go", 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := Evaluate(tc.c, Input{Files: tc.in})
			if r.Outcome != tc.want || r.File != tc.file || r.Line != tc.line || r.Reason == "" {
				t.Errorf("Evaluate = %+v, want %s at %s:%d with a reason", r, tc.want, tc.file, tc.line)
			}
		})
	}
}

func TestFailClosed(t *testing.T) {
	t.Parallel()
	checks := []Check{
		{Kind: MaxLines, Max: 1000}, {Kind: MaxFiles, Max: 1000}, {Kind: Touches, Paths: []string{"nothing"}},
		{Kind: OnlyIn, Paths: []string{"**"}}, {Kind: OutsidePaths}, {Kind: CodeWithoutTests},
		{Kind: CodeWithoutDocs, Paths: []string{"**"}}, {Kind: AddsPattern, Pattern: "never"},
	}
	for _, c := range checks {
		// Incomplete input fails every kind, even with nothing listed.
		for _, fs := range [][]File{nil, {added("a.go", "x")}} {
			if r := Evaluate(c, Input{Files: fs, Incomplete: true, Task: "#1", TaskPaths: []string{"**"}}); r.Outcome != Fail {
				t.Errorf("%s on incomplete input = %+v, want fail", c.Kind, r)
			}
		}
		// A cut-off patch fails adds_pattern only.
		cut := added("a.go", "x")
		cut.CutOff = true
		r := Evaluate(c, Input{Files: []File{cut}, Task: "#1", TaskPaths: []string{"**"}})
		if c.Kind == AddsPattern {
			if r.Outcome != Fail || r.File != "a.go" {
				t.Errorf("adds_pattern on a cut-off patch = %+v, want fail on a.go", r)
			}
		} else if r.Outcome == Fail {
			t.Errorf("%s on a cut-off patch = %+v, want it not to fail", c.Kind, r)
		}
	}
	// A cut-off patch outside applies to doesn't count.
	cut := added("vendor/a.go", "x")
	cut.CutOff = true
	if r := Evaluate(Check{Kind: AddsPattern, Pattern: "never", ExceptIn: []string{"vendor/**"}}, Input{Files: []File{cut, added("b.go", "y")}}); r.Outcome != Pass {
		t.Errorf("cut-off patch in except in = %+v, want pass", r)
	}
	// An invalid check fails.
	if r := Evaluate(Check{Kind: "no_such"}, Input{Files: files("a")}); r.Outcome != Fail {
		t.Errorf("unknown kind = %+v, want fail", r)
	}
	if r := Evaluate(Check{Kind: AddsPattern, Pattern: "(", Regexp: true}, Input{Files: []File{added("a", "(")}}); r.Outcome != Fail {
		t.Errorf("bad regexp = %+v, want fail", r)
	}
}

func TestAddsPatternScanCap(t *testing.T) {
	t.Parallel()
	c := Check{Kind: AddsPattern, Pattern: "never"}
	big := File{Path: "big.go"}
	for i := range ScanLines {
		big.Added = append(big.Added, Line{N: i + 1, Text: "x"})
	}
	if r := Evaluate(c, Input{Files: []File{big}}); r.Outcome != Pass {
		t.Fatalf("at the line cap = %+v, want pass", r)
	}
	big.Added = append(big.Added, Line{N: ScanLines + 1, Text: "x"})
	if r := Evaluate(c, Input{Files: []File{big}}); r.Outcome != Fail || !strings.HasPrefix(r.Reason, "Too big to check") {
		t.Errorf("over the line cap = %+v, want Too big to check", r)
	}
	var many []File
	for i := range ScanFiles + 1 {
		many = append(many, added(fmt.Sprintf("f%d.go", i), "x"))
	}
	if r := Evaluate(c, Input{Files: many[:ScanFiles]}); r.Outcome != Pass {
		t.Fatalf("at the file cap = %+v, want pass", r)
	}
	if r := Evaluate(c, Input{Files: many}); r.Outcome != Fail || !strings.HasPrefix(r.Reason, "Too big to check") {
		t.Errorf("over the file cap = %+v, want Too big to check", r)
	}
	// Files the check skips don't count toward the cap.
	if r := Evaluate(Check{Kind: AddsPattern, Pattern: "never", ExceptIn: []string{"f1*"}}, Input{Files: many}); r.Outcome != Pass {
		t.Errorf("under the cap after except in = %+v, want pass", r)
	}
	// Checks that read only the file list have no cap.
	if r := Evaluate(Check{Kind: MaxFiles, Max: 1000}, Input{Files: many}); r.Outcome != Pass {
		t.Errorf("max_files over the scan cap = %+v, want pass", r)
	}
}

func TestNoMatchedText(t *testing.T) {
	t.Parallel()
	const secret = "AKIAIOSFODNN7EXAMPLE"
	line := `key := "` + secret + `"`
	for _, c := range []Check{
		{Kind: AddsPattern, Pattern: `AKIA[0-9A-Z]{16}`, Regexp: true},
		{Kind: AddsPattern, Pattern: "IOSFODNN7"},
	} {
		r := Evaluate(c, Input{Files: []File{added("internal/x.go", "ok", line)}})
		if r.Outcome != Fail || r.File != "internal/x.go" || r.Line != 2 {
			t.Fatalf("Evaluate = %+v, want fail at internal/x.go:2", r)
		}
		if s := fmt.Sprintf("%+v %#v", r, r); strings.Contains(s, "AKIA") || strings.Contains(s, "IOSFODNN7") || strings.Contains(s, "key :=") {
			t.Errorf("result holds matched text: %s", s)
		}
	}
	// Errors never quote the pattern either.
	for _, p := range []string{"AKIA" + strings.Repeat("Z", MaxPattern), "AKIA(" + secret} {
		err := Validate(Check{Kind: AddsPattern, Pattern: p, Regexp: true})
		if err == nil || strings.Contains(err.Error(), "AKIA") {
			t.Errorf("Validate error = %v, want one without the text", err)
		}
		r := Evaluate(Check{Kind: AddsPattern, Pattern: p, Regexp: true}, Input{Files: []File{added("a", line)}})
		if r.Outcome != Fail || strings.Contains(r.Reason, "AKIA") {
			t.Errorf("Evaluate = %+v, want fail without the text", r)
		}
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	ok := []Check{
		{Kind: MaxLines, Max: 400}, {Kind: MaxFiles, Max: 20},
		{Kind: Touches, Paths: []string{"go.mod"}}, {Kind: OnlyIn, Paths: []string{"docs/**"}},
		{Kind: OutsidePaths}, {Kind: CodeWithoutTests}, {Kind: CodeWithoutTests, Pairs: []Pair{{"**/*.rs", "tests/**"}}},
		{Kind: CodeWithoutDocs, Paths: []string{"docs/**"}, AppliesTo: []string{"internal/web/**"}},
		{Kind: AddsPattern, Pattern: "net/http", ExceptIn: []string{"internal/integration/**"}},
		{Kind: AddsPattern, Pattern: `(?i)secret\s*=`, Regexp: true},
		{Kind: AddsPattern, Pattern: strings.Repeat("é", MaxPattern)},
	}
	for _, c := range ok {
		if err := Validate(c); err != nil {
			t.Errorf("Validate(%+v) = %v, want nil", c, err)
		}
	}
	bad := map[string]Check{
		"unknown kind":       {Kind: "lines"},
		"no max":             {Kind: MaxLines},
		"max too big":        {Kind: MaxFiles, Max: maxCount + 1},
		"negative max":       {Kind: MaxLines, Max: -1},
		"no paths":           {Kind: Touches},
		"docs without paths": {Kind: CodeWithoutDocs},
		"empty path":         {Kind: OnlyIn, Paths: []string{" "}},
		"leading slash":      {Kind: OnlyIn, Paths: []string{"/docs/**"}},
		"bad glob":           {Kind: Touches, Paths: []string{"a/[b"}},
		"control char":       {Kind: Touches, Paths: []string{"a\x00b"}},
		"too many paths":     {Kind: Touches, Paths: make([]string, MaxPaths+1)},
		"long path":          {Kind: Touches, Paths: []string{strings.Repeat("a", MaxPathLen+1)}},
		"bad applies to":     {Kind: OutsidePaths, AppliesTo: []string{"/x"}},
		"bad except in":      {Kind: OutsidePaths, ExceptIn: []string{"[x"}},
		"half pair":          {Kind: CodeWithoutTests, Pairs: []Pair{{Code: "**/*.rs"}}},
		"bad pair":           {Kind: CodeWithoutTests, Pairs: []Pair{{Code: "[", Test: "x"}}},
		"too many pairs":     {Kind: CodeWithoutTests, Pairs: make([]Pair, MaxPairs+1)},
		"no text":            {Kind: AddsPattern, Pattern: "  "},
		"text too long":      {Kind: AddsPattern, Pattern: strings.Repeat("a", MaxPattern+1)},
		"bad utf8":           {Kind: AddsPattern, Pattern: "\xff"},
		"bad regexp":         {Kind: AddsPattern, Pattern: "a(", Regexp: true},
		"perl lookahead":     {Kind: AddsPattern, Pattern: "a(?=b)", Regexp: true},
		"max on touches":     {Kind: Touches, Paths: []string{"x"}, Max: 3},
		"paths on max":       {Kind: MaxLines, Max: 3, Paths: []string{"x"}},
		"pattern on only_in": {Kind: OnlyIn, Paths: []string{"x"}, Pattern: "y"},
		"regexp flag only":   {Kind: OutsidePaths, Regexp: true},
		"pairs on adds":      {Kind: AddsPattern, Pattern: "x", Pairs: []Pair{{"a", "b"}}},
	}
	for name, c := range bad {
		err := Validate(c)
		if err == nil {
			t.Errorf("%s: Validate = nil, want an error", name)
			continue
		}
		// Plain words that say what to fix: a whole sentence.
		if msg := err.Error(); !strings.HasSuffix(msg, ".") || strings.Contains(msg, "regexp:") {
			t.Errorf("%s: Validate = %q, want a plain sentence", name, msg)
		}
	}
}

func TestFindPatterns(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		tree []string
		want []Pair
	}{
		{"empty", nil, nil},
		{"docs only", []string{"README.md", "docs/a.md"}, nil},
		{"go", []string{"go.mod", "main.go", "internal/a/a_test.go"}, []Pair{{"**/*.go", "**/*_test.go"}}},
		{"go without tests yet", []string{"main.go"}, []Pair{{"**/*.go", "**/*_test.go"}}},
		{"ts with spec files", []string{"src/a.ts", "src/a.spec.ts", "web/b.tsx"}, []Pair{
			{"**/*.ts", "**/*.spec.ts"}, {"**/*.tsx", "**/*.spec.ts"}}},
		{"ts without tests", []string{"src/a.ts"}, []Pair{{"**/*.ts", "**/*.test.ts"}}},
		{"python", []string{"pkg/a.py", "pkg/tests/test_a.py"}, []Pair{
			{"**/*.py", "**/test_*.py"}, {"**/*.py", "**/tests/**/*.py"}}},
		{"two languages", []string{"a.go", "a_test.go", "app/x.rb", "spec/x_spec.rb"}, []Pair{
			{"**/*.go", "**/*_test.go"}, {"**/*.rb", "**/*_spec.rb"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := FindPatterns(tc.tree); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("FindPatterns = %v, want %v", got, tc.want)
			}
		})
	}
	// Found patterns feed code_without_tests.
	found := FindPatterns([]string{"src/a.ts", "src/a.test.ts"})
	if r := Evaluate(Check{Kind: CodeWithoutTests}, Input{Files: files("src/b.ts"), Found: found}); r.Outcome != Fail {
		t.Errorf("ts code without tests = %+v, want fail", r)
	}
	if r := Evaluate(Check{Kind: CodeWithoutTests}, Input{Files: files("src/b.ts", "src/b.test.ts"), Found: found}); r.Outcome != Pass {
		t.Errorf("ts code with tests = %+v, want pass", r)
	}
}

func TestOutsidePathsNamesNoTask(t *testing.T) {
	t.Parallel()
	r := Evaluate(Check{Kind: OutsidePaths}, Input{Files: files("anything.go")})
	if r.Outcome != Pass || r.Reason != "names no task" {
		t.Errorf("Evaluate = %+v, want pass with \"names no task\"", r)
	}
}

// The patterns in force (#3677): the first find is kept as found; after
// that a new code pattern is in force at once, a new test pattern waits
// until an admin accepts it, and an ignored one isn't asked about again.
func TestPatternsMerge(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	goPair := Pair{"**/*.go", "**/*_test.go"}
	first, changed := Patterns{}.Merge([]Pair{goPair, {"**/*.js", "**/*.test.js"}}, false)
	want := Patterns{Code: []string{"**/*.go", "**/*.js"}, Tests: []string{"**/*_test.go", "**/*.test.js"}}
	if !changed || !reflect.DeepEqual(first, want) {
		t.Fatalf("first find = %+v %v, want %+v changed", first, changed, want)
	}
	// Nothing found yet is saved too; the next find isn't a first one
	// (#3787): its code pattern is in force, its test pattern waits.
	none, changed := Patterns{}.Merge(nil, false)
	if !changed || !none.Empty() {
		t.Fatalf("empty first find = %+v %v", none, changed)
	}
	if got, _ := none.Merge([]Pair{goPair}, true); !reflect.DeepEqual(got.Code, []string{"**/*.go"}) || len(got.Tests) != 0 || !reflect.DeepEqual(got.Waiting, []string{"**/*_test.go"}) {
		t.Errorf("find after an empty one = %+v, want the code pattern in force and the test pattern waiting", got)
	}
	// The same find again changes nothing.
	if _, changed := first.Merge([]Pair{goPair}, true); changed {
		t.Error("the same patterns found again changed what is saved")
	}
	// A new test pattern waits; a new code pattern is in force at once.
	next, changed := first.Merge([]Pair{{"**/*.js", "**/*.spec.js"}, {"**/*.py", "**/test_*.py"}}, true)
	if !changed {
		t.Fatal("new patterns didn't change what is saved")
	}
	if !reflect.DeepEqual(next.Code, []string{"**/*.go", "**/*.js", "**/*.py"}) {
		t.Errorf("code = %v, want **/*.py added at once", next.Code)
	}
	if !reflect.DeepEqual(next.Tests, first.Tests) || !reflect.DeepEqual(next.Waiting, []string{"**/*.spec.js", "**/test_*.py"}) {
		t.Errorf("tests %v waiting %v, want the new test patterns waiting", next.Tests, next.Waiting)
	}
	// What code_without_tests reads leaves the waiting ones out.
	in := Input{Files: files("web/a.js", "web/a.spec.js"), Found: next.Pairs()}
	if r := Evaluate(Check{Kind: CodeWithoutTests}, in); r.Outcome != Fail {
		t.Errorf("a waiting test pattern counted: %+v", r)
	}
	if r := Evaluate(Check{Kind: CodeWithoutTests}, Input{Files: files("x/a.py")}); r.Outcome != AskReviewer {
		t.Errorf("python without patterns = %+v", r)
	}
	if r := Evaluate(Check{Kind: CodeWithoutTests}, Input{Files: files("x/a.py", "x/test_a.py"), Found: next.Pairs()}); r.Outcome != Fail {
		t.Errorf("a new code pattern isn't in force, or its waiting test counted: %+v", r)
	}
	// Accepting puts it in force and records who and when.
	acc, ok := next.Accept("**/*.spec.js", "octo", at)
	if !ok || !slices.Contains(acc.Tests, "**/*.spec.js") || slices.Contains(acc.Waiting, "**/*.spec.js") {
		t.Fatalf("accept = %+v %v", acc, ok)
	}
	if d := acc.Decided[len(acc.Decided)-1]; d != (Decision{Test: "**/*.spec.js", Accepted: true, By: "octo", At: at}) {
		t.Errorf("decision = %+v", d)
	}
	if r := Evaluate(Check{Kind: CodeWithoutTests}, Input{Files: files("web/a.js", "web/a.spec.js"), Found: acc.Pairs()}); r.Outcome != Pass {
		t.Errorf("an accepted test pattern didn't count: %+v", r)
	}
	if _, ok := acc.Accept("**/*.spec.js", "octo", at); ok {
		t.Error("accepted a pattern that isn't waiting")
	}
	if _, ok := next.Accept("**/*", "octo", at); ok {
		t.Error("accepted a pattern never found")
	}
	// Ignoring drops it and it isn't asked about again.
	ign, ok := acc.Ignore("**/test_*.py", "octo", at)
	if !ok || len(ign.Waiting) != 0 || slices.Contains(ign.Tests, "**/test_*.py") {
		t.Fatalf("ignore = %+v %v", ign, ok)
	}
	if again, changed := ign.Merge([]Pair{{"**/*.py", "**/test_*.py"}}, true); changed || len(again.Waiting) != 0 {
		t.Errorf("an ignored pattern waits again: %+v", again)
	}
	// A pattern no longer found stays in force.
	if kept, _ := acc.Merge(nil, true); !reflect.DeepEqual(kept.Code, acc.Code) || !reflect.DeepEqual(kept.Tests, acc.Tests) {
		t.Errorf("patterns not found now were dropped: %+v", kept)
	}
	// Merge never changes the patterns it was given.
	if !reflect.DeepEqual(first, want) {
		t.Errorf("Merge changed its receiver: %+v", first)
	}
}

// #3787: a repository whose saved patterns hold no code pattern can still
// fail code_without_tests on the check's own pairs (Rust here, which isn't
// found). JS files arriving later must not make *.test.js count as tests
// for a Rust change before an admin accepts it.
func TestPatternsMergeAfterEmptyWithOwnPairs(t *testing.T) {
	t.Parallel()
	check := Check{Kind: CodeWithoutTests, Pairs: []Pair{{Code: "**/*.rs", Test: "**/tests/**"}}}
	saved, _ := Patterns{}.Merge(FindPatterns([]string{"src/lib.rs", "tests/lib.rs"}), false)
	if !saved.Empty() {
		t.Fatalf("Rust-only first find = %+v, want no code pattern", saved)
	}
	pr := files("src/lib.rs", "web/a.test.js")
	if r := Evaluate(check, Input{Files: pr, Found: saved.Pairs()}); r.Outcome != Fail {
		t.Fatalf("before JS arrives = %+v, want fail", r)
	}
	next, changed := saved.Merge(FindPatterns([]string{"src/lib.rs", "tests/lib.rs", "web/a.js", "web/a.test.js"}), true)
	if !changed || !reflect.DeepEqual(next.Code, []string{"**/*.js"}) || len(next.Tests) != 0 || !reflect.DeepEqual(next.Waiting, []string{"**/*.test.js"}) {
		t.Fatalf("after JS arrives = %+v, want **/*.js in force and **/*.test.js waiting", next)
	}
	if r := Evaluate(check, Input{Files: pr, Found: next.Pairs()}); r.Outcome != Fail {
		t.Errorf("a new test pattern let a Rust change pass before an admin accepted it: %+v", r)
	}
	acc, _ := next.Accept("**/*.test.js", "octo", time.Time{})
	if r := Evaluate(check, Input{Files: pr, Found: acc.Pairs()}); r.Outcome != Pass {
		t.Errorf("once accepted = %+v, want pass", r)
	}
}

// Waiting test patterns are bounded; a code pattern without a test pattern
// in force fails every code change (the "" filler matches no file).
func TestPatternsBounds(t *testing.T) {
	t.Parallel()
	p := Patterns{Code: []string{"**/*.go"}, Tests: []string{"**/*_test.go"}}
	var found []Pair
	for i := range MostWaiting + 5 {
		found = append(found, Pair{"**/*.go", fmt.Sprintf("**/t%d/**", i)})
	}
	next, _ := p.Merge(found, true)
	if len(next.Waiting) != MostWaiting {
		t.Errorf("waiting = %d, want at most %d", len(next.Waiting), MostWaiting)
	}
	for i := range 60 {
		next, _ = next.Merge([]Pair{{"**/*.go", fmt.Sprintf("**/x%d/**", i)}}, true)
		if len(next.Waiting) > 0 {
			next, _ = next.Ignore(next.Waiting[0], "octo", time.Time{})
		}
	}
	if len(next.Decided) > mostDecided {
		t.Errorf("decided = %d, want at most %d", len(next.Decided), mostDecided)
	}
	only := Patterns{Code: []string{"**/*.go"}}
	if r := Evaluate(Check{Kind: CodeWithoutTests}, Input{Files: files("a.go", "a_test.go"), Found: only.Pairs()}); r.Outcome != Fail {
		t.Errorf("code with no test pattern in force = %+v, want fail", r)
	}
}
