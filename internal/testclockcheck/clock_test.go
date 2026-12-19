package testclockcheck

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/mergepace/mergepace/internal/testclockcheck/scan"
)

// Bounds for what counts as real time.
const (
	sleepBound   = time.Millisecond // a real sleep of this or more
	timeoutBound = 5 * time.Second  // a context timeout shorter than this
)

// finding is one use of real time in a test: file (slash-separated, from
// the repository root), enclosing function, and what it is.
type finding struct{ File, Func, What string }

const useInstead = "Run it inside synctest.Test (fake time; see docs/dev/testing-time.md), use a fake clock, pageWait (internal/web/pagewait.go) for a page's wait, or wait for the event itself; or add a line (package directory, function, reason) to the allow-list: a new line in internal/testclockcheck/allow/<package dir>/<test file>.txt"

// timeNames returns the names the file gives the time package.
func timeNames(f *ast.File) map[string]bool {
	names := map[string]bool{}
	for _, im := range f.Imports {
		if im.Path.Value != `"time"` {
			continue
		}
		n := "time"
		if im.Name != nil {
			n = im.Name.Name
		}
		if n != "_" && n != "." {
			names[n] = true
		}
	}
	return names
}

var unitNS = map[string]float64{
	"Nanosecond": 1, "Microsecond": 1e3, "Millisecond": 1e6,
	"Second": 1e9, "Minute": 60e9, "Hour": 3600e9,
}

// constDuration evaluates a duration written as a constant, such as
// 50 * time.Millisecond or 2*time.Second + 500*time.Millisecond. ok is false
// for anything else (a variable, another call).
func constDuration(e ast.Expr, names map[string]bool) (ns float64, ok bool) {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return constDuration(x.X, names)
	case *ast.BasicLit:
		if x.Kind == token.INT || x.Kind == token.FLOAT {
			v, err := strconv.ParseFloat(strings.ReplaceAll(x.Value, "_", ""), 64)
			return v, err == nil
		}
	case *ast.SelectorExpr:
		if id, isID := x.X.(*ast.Ident); isID && names[id.Name] {
			v, found := unitNS[x.Sel.Name]
			return v, found
		}
	case *ast.CallExpr: // time.Duration(250) * time.Millisecond
		if len(x.Args) == 1 {
			if sel, isSel := x.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "Duration" {
				return constDuration(x.Args[0], names)
			}
		}
	case *ast.BinaryExpr:
		l, lok := constDuration(x.X, names)
		r, rok := constDuration(x.Y, names)
		if !lok || !rok {
			return 0, false
		}
		switch x.Op {
		case token.MUL:
			return l * r, true
		case token.ADD:
			return l + r, true
		case token.SUB:
			return l - r, true
		}
	}
	return 0, false
}

func isTimeCall(c *ast.CallExpr, names map[string]bool, fn string) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != fn {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && names[id.Name] && id.Obj == nil
}

func isPkgCall(c *ast.CallExpr, pkg, fn string) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	if !ok || sel.Sel.Name != fn {
		return false
	}
	id, ok := sel.X.(*ast.Ident)
	return ok && id.Name == pkg
}

func isCompare(op token.Token) bool {
	switch op {
	case token.LSS, token.GTR, token.LEQ, token.GEQ:
		return true
	}
	return false
}

// scanSource returns the real-time uses in the test file called name.
func scanSource(name, src string) ([]finding, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		return nil, err
	}
	names := timeNames(f)
	bubbles := bubbleBodies(f)
	var out []finding
	visit := func(fn string, root ast.Node) {
		add := func(what string) { out = append(out, finding{name, fn, what}) }
		// Names set from time.Now() in this declaration: an elapsed time
		// is a Sub or Since against one of them.
		starts := map[string]bool{}
		ast.Inspect(root, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok || len(as.Lhs) != len(as.Rhs) {
				return true
			}
			for i, r := range as.Rhs {
				if c, ok := r.(*ast.CallExpr); ok && isTimeCall(c, names, "Now") {
					if id, ok := as.Lhs[i].(*ast.Ident); ok {
						starts[id.Name] = true
					}
				}
			}
			return true
		})
		isNowish := func(e ast.Expr) bool {
			switch x := e.(type) {
			case *ast.CallExpr:
				return isTimeCall(x, names, "Now")
			case *ast.Ident:
				return starts[x.Name]
			}
			return false
		}
		elapsed := func(e ast.Expr) bool {
			c, ok := e.(*ast.CallExpr)
			if !ok {
				return false
			}
			if isTimeCall(c, names, "Since") {
				return true
			}
			sel, ok := c.Fun.(*ast.SelectorExpr)
			if !ok || sel.Sel.Name != "Sub" || len(c.Args) != 1 {
				return false
			}
			return isNowish(sel.X) || isNowish(c.Args[0])
		}
		for _, w := range waitFindings(root, names, bubbles) {
			add(w)
		}
		inspectOutside(root, bubbles, func(n ast.Node) {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				if isCompare(x.Op) && (elapsed(x.X) || elapsed(x.Y)) {
					add("compares elapsed time (time.Since or Sub) to a limit")
				}
			case *ast.CallExpr:
				switch {
				case isTimeCall(x, names, "Sleep") && len(x.Args) == 1:
					if d, ok := constDuration(x.Args[0], names); !ok || d >= float64(sleepBound) {
						add("calls time.Sleep (a real wait)")
					}
				case isPkgCall(x, "context", "WithTimeout") && len(x.Args) == 2:
					if d, ok := constDuration(x.Args[1], names); ok && d < float64(timeoutBound) {
						add("sets a context timeout under " + timeoutBound.String())
					}
				case isPkgCall(x, "context", "WithDeadline") && len(x.Args) == 2:
					if a, ok := x.Args[1].(*ast.CallExpr); ok {
						if sel, ok := a.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Add" && len(a.Args) == 1 && isNowish(sel.X) {
							if d, ok := constDuration(a.Args[0], names); ok && d < float64(timeoutBound) {
								add("sets a context deadline under " + timeoutBound.String())
							}
						}
					}
				}
			}
		})
	}
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok {
			visit("(package level)", d)
			continue
		}
		fn := scan.FuncName(fd)
		if fd.Recv == nil && strings.HasPrefix(fd.Name.Name, "Test") && (strings.HasSuffix(fd.Name.Name, "Fast") || strings.HasSuffix(fd.Name.Name, "Quickly")) {
			out = append(out, finding{name, fn, "is named for speed (ends in Fast or Quickly): a test never asserts how fast it is"})
		}
		visit(fn, fd)
	}
	return out, nil
}

// check compares what was found with the allow-list: one line for each use
// not allowed, and one for each entry that matches nothing or has no reason.
func check(found []finding, allow []Entry) []string {
	var bad []string
	used := make([]bool, len(allow))
	for _, e := range allow {
		if strings.TrimSpace(e.Reason) == "" {
			bad = append(bad, fmt.Sprintf("allow-list entry %s %s has no reason (in %s): say why real time is needed or which issue removes it", e.Dir, e.Func, e.where()))
		}
	}
	seen := map[string]bool{}
	for _, c := range found {
		ok := false
		for i, e := range allow {
			if e.Func == c.Func && scan.FileMatches(e.Dir, path.Dir(c.File)) {
				used[i] = true
				ok = true
			}
		}
		if ok {
			continue
		}
		line := fmt.Sprintf("%s, in %s: %s. %s", c.File, c.Func, c.What, useInstead)
		if !seen[line] {
			seen[line] = true
			bad = append(bad, line)
		}
	}
	for i, e := range allow {
		if !used[i] {
			bad = append(bad, fmt.Sprintf("allow-list entry %s %s matches no real-time test any more: remove this line from %s and lower maxAllowed in internal/testclockcheck/max.go by one", e.Dir, e.Func, e.where()))
		}
	}
	sort.Strings(bad)
	return bad
}

// checkCap fails when the allow-list has more entries than max: the list can
// only shrink (#6554). Fewer is fine: lowering max goes with the change that
// removes lines, and two such changes merging at once must not break main.
func checkCap(allow []Entry, max int) []string {
	if len(allow) <= max {
		return nil
	}
	return []string{fmt.Sprintf("the files under %s have %d entries, more than the %d allowed (maxAllowed in internal/testclockcheck/max.go): the allow-list can only shrink. %s, instead of adding a line", allowDir, len(allow), max, strings.SplitN(useInstead, "; or add", 2)[0])}
}

func TestScanSource(t *testing.T) {
	t.Parallel()
	const src = `package p

import (
	"context"
	"testing"
	"time"
	clk "time"
)

func TestSince(t *testing.T) {
	start := time.Now()
	if time.Since(start) > time.Second {
		t.Fatal("slow")
	}
	if clk.Now().Sub(start) < 5 {
		t.Fatal("x")
	}
}

func TestSleeps(t *testing.T) {
	time.Sleep(50 * time.Millisecond)
	time.Sleep(10 * time.Microsecond) // under the bound: fine
	time.Sleep(wait)
}

func TestTimeouts(t *testing.T) {
	context.WithTimeout(ctx, 2*time.Second)
	context.WithTimeout(ctx, time.Minute) // long: fine
	context.WithDeadline(ctx, time.Now().Add(100*time.Millisecond))
}

func TestFast(t *testing.T) {}

func TestPageQuickly(t *testing.T) {}

func TestFine(t *testing.T) {
	a, b := time.Now(), time.Now()
	_ = a.Sub(b) // not compared to a limit
	var fake fakeClock
	if fake.Now().Sub(fake.Start()) > time.Hour {
	}
	context.WithTimeout(ctx, pageWait(x))
}
`
	got, err := scanSource("p/p_test.go", src)
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, g := range got {
		lines = append(lines, g.Func+": "+g.What)
	}
	want := []string{
		"TestSince: compares elapsed time (time.Since or Sub) to a limit",
		"TestSince: compares elapsed time (time.Since or Sub) to a limit",
		"TestSleeps: calls time.Sleep (a real wait)",
		"TestSleeps: calls time.Sleep (a real wait)",
		"TestTimeouts: sets a context timeout under 5s",
		"TestTimeouts: sets a context deadline under 5s",
		"TestFast: is named for speed (ends in Fast or Quickly): a test never asserts how fast it is",
		"TestPageQuickly: is named for speed (ends in Fast or Quickly): a test never asserts how fast it is",
	}
	if strings.Join(lines, "\n") != strings.Join(want, "\n") {
		t.Fatalf("findings:\n%s\nwant:\n%s", strings.Join(lines, "\n"), strings.Join(want, "\n"))
	}
}

func TestCheck(t *testing.T) {
	t.Parallel()
	found := []finding{{"p/a_test.go", "TestF", "calls time.Sleep (a real wait)"}, {"p/a_test.go", "TestG", "x"}}
	if bad := check(found, []Entry{{"p", "TestF", "x", ""}, {"p", "TestG", "y", ""}}); len(bad) != 0 {
		t.Fatalf("all allowed: %v", bad)
	}
	bad := check(found, []Entry{{"p", "TestF", "x", ""}})
	if len(bad) != 1 {
		t.Fatalf("new use: %v", bad)
	}
	for _, want := range []string{"p/a_test.go, in TestG", "fake clock", "pageWait", "synctest.Test"} {
		if !strings.Contains(bad[0], want) {
			t.Fatalf("new use: %q lacks %q", bad[0], want)
		}
	}
	bad = check(found, []Entry{{"p", "TestF", "x", ""}, {"p", "TestG", "y", ""}, {"p", "TestH", "z", ""}})
	if len(bad) != 1 || !strings.Contains(bad[0], "p TestH matches no real-time test") || !strings.Contains(bad[0], "remove this line") {
		t.Fatalf("stale entry: %v", bad)
	}
	bad = check(found, []Entry{{"p", "TestF", " ", ""}, {"p", "TestG", "y", ""}})
	if len(bad) != 1 || !strings.Contains(bad[0], "has no reason") {
		t.Fatalf("no reason: %v", bad)
	}
	if bad := check(found, []Entry{{"*", "TestF", "x", ""}, {"p", "TestG", "y", ""}}); len(bad) != 0 {
		t.Fatalf("pattern entries should allow: %v", bad)
	}
	// The same entry in another package does not allow it.
	if bad := check(found, []Entry{{"q", "TestF", "x", ""}, {"p", "TestG", "y", ""}}); len(bad) != 2 {
		t.Fatalf("other package: %v", bad)
	}
}

// TestMovingATestKeepsItAllowed: an entry names the package, so the same
// test in another file of that package is still allowed; an old entry that
// names a file counts as its directory.
func TestMovingATestKeepsItAllowed(t *testing.T) {
	t.Parallel()
	allow := parseAllowed("internal/web/old_test.go\tTestF\tx\ninternal/route\tTestG\ty\n")
	for _, file := range []string{"internal/web/old_test.go", "internal/web/new_test.go"} {
		found := []finding{{file, "TestF", "w"}, {"internal/route/z_test.go", "TestG", "w"}}
		if bad := check(found, allow); len(bad) != 0 {
			t.Fatalf("%s: %v", file, bad)
		}
	}
}

// TestNoNewRealTimeTests fails on test code that depends on real time and
// isn't on the allow-list.
func TestNoNewRealTimeTests(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	var found []finding
	// Every Go file, grouped by directory and package name, for the swap rule.
	groups := map[string][]parsedFile{}
	fset := token.NewFileSet()
	err := scan.WalkGo(root, root, func(string) bool { return true }, func(p, rel string) error {
		src, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		isTest := strings.HasSuffix(rel, "_test.go")
		if isTest {
			fs, err := scanSource(rel, string(src))
			if err != nil {
				return err
			}
			found = append(found, fs...)
		}
		f, err := parser.ParseFile(fset, rel, src, 0)
		if err != nil {
			return err
		}
		key := path.Dir(rel) + " " + f.Name.Name
		groups[key] = append(groups[key], parsedFile{rel, f})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, files := range groups {
		found = append(found, scanSwaps(files)...)
	}
	for _, line := range append(check(found, Allowed), checkCap(Allowed, maxAllowed)...) {
		t.Error(line)
	}
}

// TestAllowListCanOnlyShrink: one line more than maxAllowed fails the guard;
// removing a fixed test's line and lowering maxAllowed passes.
func TestAllowListCanOnlyShrink(t *testing.T) {
	t.Parallel()
	if bad := checkCap(Allowed, maxAllowed); len(bad) != 0 {
		t.Fatalf("today's list: %v", bad)
	}
	added := append(append([]Entry(nil), Allowed...), Entry{"internal/web", "TestNew", "needs real time", ""})
	bad := checkCap(added, maxAllowed)
	if len(bad) != 1 {
		t.Fatalf("one line added: %v", bad)
	}
	for _, want := range []string{fmt.Sprintf("have %d entries, more than the %d allowed", maxAllowed+1, maxAllowed), "maxAllowed", "can only shrink", "fake clock"} {
		if !strings.Contains(bad[0], want) {
			t.Fatalf("one line added: %q lacks %q", bad[0], want)
		}
	}
	if strings.Contains(bad[0], "add a line") {
		t.Fatalf("one line added: %q still suggests adding a line", bad[0])
	}
	// A list of two lines under a cap of two: removing one line passes under the
	// same cap and under a cap lowered by one; the list stays within its cap.
	two := []Entry{{"internal/web", "TestA", "needs real time", ""}, {"internal/web", "TestB", "needs real time", ""}}
	removed := two[1:]
	if bad := checkCap(removed, len(two)-1); len(bad) != 0 {
		t.Fatalf("one line removed and cap lowered: %v", bad)
	}
	if bad := checkCap(removed, len(two)); len(bad) != 0 {
		t.Fatalf("one line removed, cap not lowered yet: %v", bad)
	}
}

// TestAllowListIsEmpty: nothing is allowed to use real time any more, and the
// cap is 0, so a new real-time test can't be added to a list.
func TestAllowListIsEmpty(t *testing.T) {
	t.Parallel()
	if len(Allowed) != 0 || maxAllowed != 0 {
		t.Fatalf("allow list has %d entries and maxAllowed is %d: both must be 0; give the test a fake clock or an event wait instead", len(Allowed), maxAllowed)
	}
}

// TestAllowFilesAreNamedInMessages: a stale entry or one without a reason
// names the allow file its line is in, so the fix is one file.
func TestAllowFilesAreNamedInMessages(t *testing.T) {
	t.Parallel()
	const file = "internal/testclockcheck/allow/p/a_test.go.txt"
	bad := check(nil, []Entry{{"p", "TestF", "x", file}, {"p", "TestG", " ", file}})
	if len(bad) != 3 {
		t.Fatalf("want 3 messages, got %v", bad)
	}
	for _, line := range bad {
		if !strings.Contains(line, file) {
			t.Errorf("message does not name its file: %s", line)
		}
	}
}

// TestLoadAllowedReadsEveryFile: each file under allow/ is read, nested
// directories included, and every entry says which file it came from.
func TestLoadAllowedReadsEveryFile(t *testing.T) {
	t.Parallel()
	got := loadAllowed(fstest.MapFS{
		"allow/internal/web/a_test.go.txt": {Data: []byte("internal/web\tTestA\tr1\n")},
		"allow/cmd/x/unmapped.txt":         {Data: []byte("cmd/x\tTestB\tr2\ncmd/x\tTestC\tr3\n")},
		"allow/README.md":                  {Data: []byte("ignored")},
	})
	if len(got) != 3 {
		t.Fatalf("want 3 entries, got %v", got)
	}
	for _, e := range got {
		if !strings.HasPrefix(e.File, "internal/testclockcheck/allow/") {
			t.Errorf("entry %v has no file", e)
		}
	}
}

// TestAllowFilesMatchTheirTestFile: an entry's file is named for the test
// file that holds its test, or is unmapped.txt.
func TestAllowFilesMatchTheirTestFile(t *testing.T) {
	t.Parallel()
	for _, e := range Allowed {
		base := strings.TrimSuffix(path.Base(e.File), ".txt")
		if want := path.Join("internal/testclockcheck/allow", e.Dir, base+".txt"); base != "unmapped" && e.File != want {
			t.Errorf("%s: entry %s %s is in the wrong directory, want %s", e.File, e.Dir, e.Func, want)
		}
	}
}
