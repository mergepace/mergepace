package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/taskcheck"
)

func problemServer(t *testing.T, tree bool) *Server {
	t.Helper()
	s := &Server{Now: time.Now}
	if tree {
		h := &briefHost{t: t, paths: []string{"web/page.go", "web/page_test.go", "README.md"}}
		if _, ok := s.trees().Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
			t.Fatal("tree not read")
		}
	}
	return s
}

func queued(body string, paths []string, after []int, missing ...int) route.Queued {
	return route.Queued{
		Check:        taskcheck.Task{Body: body, Paths: paths, After: after},
		AfterMissing: missing,
	}
}

const goodBody = "Done when:\n- [ ] it works\n"

func lines(n []*uiNotice) string {
	var out []string
	for _, x := range n {
		out = append(out, x.Text)
	}
	return strings.Join(out, " | ")
}

// A file list the host cut short can't say a file is missing.
func TestTaskProblemsNeedTheWholeTree(t *testing.T) {
	t.Parallel()
	s := &Server{Now: time.Now}
	h := &briefHost{t: t, paths: []string{"web/page.go"}, cut: true}
	if _, ok := s.trees().Tree(context.Background(), h, "acme/app", "", time.Time{}); !ok {
		t.Fatal("tree not read")
	}
	if got := s.taskProblems("acme/app", []route.Queued{queued(goodBody, []string{"web/static/app.js", "web/page.go"}, nil)}, nil); got != nil {
		t.Errorf("said %q", lines(got[0]))
	}
}

func TestTaskProblemsLines(t *testing.T) {
	t.Parallel()
	s := problemServer(t, true)
	q := []route.Queued{
		queued(goodBody, []string{"web/page.go", "web/page_test.go"}, nil),
		queued(goodBody, []string{"web/page.go", "web/page_test.go"}, []int{999}, 999),
		queued(goodBody, []string{"web/gone.go"}, nil),
		queued("no checklist", []string{"web/page.go", "web/page_test.go"}, nil),
		queued(goodBody+strings.Repeat("x", taskcheck.LongBody), []string{"web/page.go", "web/page_test.go"}, nil),
		queued(goodBody+"\nPaths: web/gone.go (new)", []string{"web/gone.go"}, nil),
		queued(goodBody, []string{"web/page.go"}, nil),
	}
	got := s.taskProblems("acme/app", q, nil)
	want := []string{
		"",
		"Needs a look: After #999 doesn't exist",
		`Worth a look: web/gone.go matches no file (add "(new)" if the task creates it)`,
		`Needs a look: no "Done when" checklist`,
		"Worth a look: the text is very long for so few files; consider splitting it",
		"",
		"Worth a look: web/page_test.go isn't in Paths (the tests of a listed file)",
	}
	for i, w := range want {
		if g := lines(got[i]); g != w {
			t.Errorf("task %d: %q, want %q", i, g, w)
		}
	}
}

// An After: number that is read-but-unknown only counts when the router
// said it's missing; an unread one gives no problem.
func TestTaskProblemsUnreadAfterIsNotFlagged(t *testing.T) {
	t.Parallel()
	s := problemServer(t, true)
	q := []route.Queued{queued(goodBody, []string{"web/page.go", "web/page_test.go"}, []int{7})}
	if got := s.taskProblems("acme/app", q, nil); got != nil {
		t.Fatalf("flagged an unread number: %v", lines(got[0]))
	}
}

// No cached tree: the Paths check is skipped, and nothing is read.
func TestTaskProblemsNoTreeSkipsPaths(t *testing.T) {
	t.Parallel()
	s := problemServer(t, false)
	q := []route.Queued{queued(goodBody, []string{"web/gone.go"}, nil)}
	if got := s.taskProblems("acme/app", q, nil); got != nil {
		t.Fatalf("flagged a path without a tree: %v", lines(got[0]))
	}
	if _, ok := s.trees().Cached("acme/app"); ok {
		t.Fatal("a tree was read")
	}
}

// A task with no Paths and a suggestion keeps the suggestion only.
func TestTaskProblemsNoPathsWithSuggestion(t *testing.T) {
	t.Parallel()
	s := problemServer(t, true)
	q := []route.Queued{queued(goodBody, nil, nil), queued(goodBody, nil, nil)}
	got := s.taskProblems("acme/app", q, [][]string{{"web/page.go"}, nil})
	if got == nil || got[0] != nil || lines(got[1]) != "Needs a look: no Paths line" {
		t.Fatalf("got %v", got)
	}
}

// Two Paths lines: only the last one counts, and the card says so.
func TestTaskProblemsTwoPathsLines(t *testing.T) {
	t.Parallel()
	s := problemServer(t, false)
	two := goodBody + "Paths: README.md\nPaths: web/page.go\n"
	got := s.taskProblems("acme/app", []route.Queued{queued(two, []string{"web/page.go"}, nil), queued(goodBody+"Paths: web/page.go\n", []string{"web/page.go"}, nil)}, nil)
	if got == nil || !strings.Contains(lines(got[0]), "Two Paths lines: only the last one counts.") {
		t.Fatalf("a task with two Paths lines: got %v", got)
	}
	if got[1] != nil {
		t.Errorf("a task with one Paths line is flagged: %s", lines(got[1]))
	}
}
