package weakspot

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/taskform"
)

// Names in every input a task takes; none may come out.
func TestTaskHoldsNoNames(t *testing.T) {
	t.Parallel()
	var days []Day
	for _, ws := range []string{"acme-secret", "globex-secret", "initech-secret"} {
		for _, k := range Kinds() {
			ex := Examples()[k]
			if w := Whats(k); len(w) > 0 {
				ex = w[0]
			}
			d := day(ws, 1, k, ex, 20)
			d.Types, d.Version = []string{"small", "language Go", "secret-type"}, "secret branch/name"
			days = append(days, d, day(ws, 1, k, "secret-file.go", 20))
		}
	}
	found := Decide(days, now)
	if len(found) != len(Kinds()) {
		t.Fatalf("%d found, want one of each of %d kinds", len(found), len(Kinds()))
	}
	for _, f := range found {
		title, body, err := Task(f, append(f.Versions, "abc1234"))
		if err != nil || title == "" || len([]rune(title)) > maxTitle {
			t.Errorf("%v: %q, %v", f.Spot, title, err)
		}
		if strings.Contains(title+body, "secret") {
			t.Errorf("%v: a name reached the task:\n%s", f.Spot, body)
		}
		if !strings.Contains(body, "3 or more workspaces") || !strings.Contains(body, "abc1234") || !strings.Contains(body, "mostly Go") {
			t.Errorf("%v: where, version or type is missing:\n%s", f.Spot, body)
		}
		if got := len(taskform.Read(body).DoneWhen) > 0; got == f.Proposal {
			t.Errorf("%v: is a task %v, a proposal %v", f.Spot, got, f.Proposal)
		}
	}
	b, err := json.Marshal(List(found))
	if err != nil || strings.Contains(string(b), "secret") || len(List(found)) != len(found) {
		t.Errorf("the improver's list: %s, %v", b, err)
	}
	if _, _, err := Task(Found{Spot: Spot{PromiseBroken, "octo/app"}}, nil); err == nil {
		t.Error("a spot nobody knows got a task")
	}
}

func TestWhere(t *testing.T) {
	t.Parallel()
	for want, f := range map[string]Found{
		"3 or more workspaces": {Why: SharedBy3, Workspaces: 9}, "10 workspaces": {Why: SharedBy3, Workspaces: 10},
		"our own workspaces": {Why: OwnWorkspace, Workspaces: 1}, "one or two workspaces": {Why: Private, Workspaces: 2},
	} {
		if got := Where(f); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}

func TestTitlesDiffer(t *testing.T) {
	t.Parallel()
	a := Title(Spot{PressFailed, "POST /r/{owner}/{name}/agents/launchers/{id}/reviewers/more 422"})
	b := Title(Spot{PressFailed, "POST /r/{owner}/{name}/agents/launchers/{id}/reviewers/less 422"})
	if a == b || len([]rune(a)) > maxTitle {
		t.Errorf("%q and %q", a, b)
	}
}

func TestTypes(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		s    Shape
		want []string
	}{
		"nothing known": {Shape{}, nil},
		"a small one":   {Shape{Files: 500, Language: "Go", Settings: true, Host: "Some Host"}, []string{"host Some Host", "language Go", "no_queue", "no_tests", "small"}},
		"a medium one":  {Shape{Files: 501, Tests: true, Settings: true, Queue: true}, []string{"medium", "queue", "tests"}},
		"a large one":   {Shape{Files: 5001, Tests: true, Language: "octo/app"}, []string{"large", "tests"}},
	} {
		got := c.s.Types()
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
		for _, w := range got {
			if TypeWords(w) == "" {
				t.Errorf("%s has no words", w)
			}
		}
	}
}
