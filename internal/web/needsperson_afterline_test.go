package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// A task held because a line can't be read names that line wherever it
// waits for a person: under Needs you, its title, repo_status and Work.
func TestHeldTaskNamesTheLineToCorrect(t *testing.T) {
	t.Parallel()
	after := taskhelp.AfterUnread("the login one")
	both := taskhelp.AlsoAfterUnread("and their files", "the login one")
	for _, c := range []struct {
		name              string
		unread            route.PathsUnread
		why, title, board string
	}{
		{"Paths", "and their files", heldWhyFix, "1 task needs its Paths line corrected", "Its list of files can't be read"},
		{"saved before the line was kept", "", heldWhyFix, "1 task needs its Paths line corrected", "Its list of files can't be read"},
		{"After", after, heldWhyAfter, "1 task needs its After: line corrected", "Its After: line can't be read"},
		{"both", both, heldWhyBoth, "1 task needs its Paths line and After: line corrected", "Its Paths and After: lines can't be read"},
	} {
		q := route.Queued{Task: route.Task{Ref: "#5", Title: "Odd", PathsUnread: c.unread}, WaitsFor: route.NeedsFixWaits}
		rows := heldRowsWith(changeLinks{}, "acme/app", []route.Queued{q}, nil)
		if len(rows) != 1 || !rows[0].Fix || rows[0].Why != c.why {
			t.Errorf("%s: rows %+v, want why %q", c.name, rows, c.why)
			continue
		}
		if got := (liveData{Held: rows}).HeldTitle(); got != c.title {
			t.Errorf("%s: title %q, want %q", c.name, got, c.title)
		}
		if got := heldTaskLines(rows); len(got) != 1 || !strings.Contains(got[0], rows[0].fixLine()+" can't be read. Correct it on the issue.") {
			t.Errorf("%s: lines %q", c.name, got)
		}
		b := buildWorkBoard(workIn{d: liveData{Queue: []route.Queued{q}}})
		if len(b.Columns) == 0 || len(b.Columns[0].Cards) != 1 || !strings.HasPrefix(b.Columns[0].Cards[0].Note, "#5 · "+c.board) {
			t.Errorf("%s: board %+v, want %q", c.name, b.Columns, c.board)
		}
	}
	gone := heldRowsWith(changeLinks{}, "acme/app", []route.Queued{{Task: route.Task{Ref: "#5"}, WaitsFor: "#9", AfterMissing: []int{9}}}, nil)
	if got := heldTaskLines(gone); len(got) != 1 || got[0] != "#5 isn't handed out: it waits for a task that isn't there: #9 doesn't exist. Correct its After: line." {
		t.Errorf("a task that isn't there: %q", got)
	}
	mixed := liveData{Held: []heldRow{{Ref: "#5", Fix: true}, {Ref: "#6", Fix: true, FixLine: afterLine}}}
	if got := mixed.HeldTitle(); got != "2 tasks need their Paths or After: line corrected" {
		t.Errorf("two lines: %q", got)
	}
}
