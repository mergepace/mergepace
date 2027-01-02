package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/stuck"
)

// A question on a task and "Fix what blocks" the same task are one problem:
// Needs you lists one line, which says what else waits for it (#1810).
func TestNeedRowsOneLinePerCause(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "o/r", Stuck: []stuckLine{
		{Item: stuck.Item{Kind: stuck.WaitingNotTask, Ref: "#7", Why: "It waits for #7."}},
		{Item: stuck.Item{Kind: stuck.NeedsAnswer, Ref: "#7", Why: "Two answers are needed."}},
		{Item: stuck.Item{Kind: stuck.WaitingNotTask, Ref: "#8", Why: "It waits for #8."}},
	}}
	rows := d.NeedRows()
	var seven, eight int
	for _, r := range rows {
		switch r.Cause {
		case "task #7":
			seven++
			if !strings.Contains(string(r.LineHTML)+r.Line, "1 more waits for this") {
				t.Errorf("line %q / %q", r.Line, r.LineHTML)
			}
		case "task #8":
			eight++
		}
	}
	if seven != 1 || eight != 1 {
		t.Errorf("rows for #7: %d, for #8: %d", seven, eight)
	}
}
