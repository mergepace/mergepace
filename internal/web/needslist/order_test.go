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
