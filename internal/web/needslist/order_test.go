package needslist

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/web/ui"
)

func titles(rows []ui.Row) string {
	var out []string
	for _, r := range rows {
		out = append(out, r.Title)
	}
	return strings.Join(out, " ")
}

// What holds up the most comes first, then the oldest, then one of no known
// age; what holds up nothing is last.
func TestOrder(t *testing.T) {
	t.Parallel()
	day := func(d int) time.Time { return time.Date(2026, 12, d, 0, 0, 0, 0, time.UTC) }
	rows := []ui.Row{{Title: "nothing", Since: day(1)}, {Title: "ageless", Holds: 1}, {Title: "new", Holds: 1, Since: day(9)},
		{Title: "old", Holds: 1, Since: day(2)}, {Title: "most", Holds: 4}}
	Order(rows)
	if got := titles(rows); got != "most old new ageless nothing" {
		t.Errorf("order %q", got)
	}
}

// Security comes before everything, whatever it holds up, and never waits for
// "When you have time".
func TestSecurityFirst(t *testing.T) {
	t.Parallel()
	rows := []ui.Row{{Title: "most", Holds: 9}, {Title: "nothing"}, {Title: "alerts", First: true}}
	if Order(rows); titles(rows) != "alerts most nothing" || CanWait(rows[0]) || CanWait(rows[1]) || !CanWait(rows[2]) {
		t.Errorf("order %q", titles(rows))
	}
	if r := OnePerChange([]ui.Row{{Change: 7, Holds: 1}, {Change: 7, First: true}}); len(r) != 1 || !r[0].First {
		t.Errorf("one line for the pull request loses that it is security: %+v", r)
	}
	groups := New([]Item{{ID: "busy", Repo: "acme/app", Holds: 9}, {ID: "idea", Repo: "acme/web"}, {ID: "work", Repo: "acme/web", Holds: 1}, {ID: "alerts", Repo: "acme/web", First: true}}).Groups(nil)
	if g := groups[0]; g.Name != "web" || ids(g.Now()) != "alerts work " || ids(g.Later()) != "idea " {
		t.Errorf("first is %s: now %q, later %q", g.Name, ids(g.Now()), ids(g.Later()))
	}
}

// A pull request has one row, a person's before one Mergepace is on, with
// what the other says and offers.
func TestOnePerChange(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)
	rows := OnePerChange([]ui.Row{
		{Title: "busy", Change: 7, OnIt: true, Since: since, Details: []string{"why"}, Action: &ui.Action{Label: "Run again", Post: "/again"}},
		{Title: "none"}, {Title: "none"},
		{Title: "approve", Change: 7, Holds: 2, Action: &ui.Action{Label: "Approve", Href: "https://x"}},
	})
	if got := titles(rows); got != "approve none none" {
		t.Fatalf("rows %q", got)
	}
	r := rows[0]
	if r.OnIt || r.Holds != 2 || !r.Since.Equal(since) || len(r.Details) != 1 || r.Action.Label != "Approve" || len(r.Also) != 1 || r.Also[0].Label != "Run again" {
		t.Errorf("joined %+v", r)
	}
}

// A ref holds up itself and the tasks that wait for it.
func TestBoardUp(t *testing.T) {
	t.Parallel()
	b := Board{Behind: map[int]int{12: 3}, Tasks: []route.Queued{{Task: route.Task{Ref: "#5"}, WaitsFor: "#4"}, {Task: route.Task{Ref: "#6"}, WaitsFor: "PR #12"}, {Task: route.Task{Ref: "#8"}, WaitsFor: "#4, #45"}}}
	for ref, want := range map[string]int{"PR #12": 4, "#4": 3, "#5": 1, "": 0} {
		if got := b.Up(ref, ref); got != want {
			t.Errorf("%q holds up %d, want %d", ref, got, want)
		}
	}
}

// Rows with one cause are one line, which says what else waits for it; a row
// with an answer wins over one without.
func TestOnePerCause(t *testing.T) {
	t.Parallel()
	rows := []ui.Row{
		{Title: "Fix what blocks #7", Cause: "task #7", Holds: 2, Action: &ui.Action{Label: "Open it"}},
		{Title: "Other", Holds: 1},
		{Title: "Answer the question on #7", Cause: "task #7", Holds: 1, Line: "Which one?", Answers: []*ui.Action{{Label: "Yes"}}},
		{Title: "Third", Cause: "task #7", Holds: 1},
	}
	got := OnePerChange(rows)
	if len(got) != 2 || got[0].Title != "Fix what blocks #7" || got[0].Holds != 2 || got[1].Title != "Other" {
		t.Fatalf("rows %+v", got)
	}
	if !strings.HasSuffix(got[0].Line, "2 more wait for this") || len(got[0].Answers) != 1 {
		t.Errorf("line %q answers %d", got[0].Line, len(got[0].Answers))
	}
	// Rows with no cause stay as they are.
	if n := len(OnePerChange([]ui.Row{{Title: "a"}, {Title: "b"}})); n != 2 {
		t.Errorf("%d rows with no cause", n)
	}
}
