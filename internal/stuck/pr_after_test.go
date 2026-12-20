package stuck

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
)

// #132: a pull request waiting for another task ("After: #129") is a held
// item that says nothing is to be done, never needs_answer.
func TestFindWaitsForTask(t *testing.T) {
	t.Parallel()
	if heldWaitsForTask != string(dispatch.HeldWaitsForTask) {
		t.Fatalf("stuck reads %q, the dispatcher holds with %q", heldWaitsForTask, dispatch.HeldWaitsForTask)
	}
	why := dispatch.WaitsForTaskWhy(103, "#129")
	f := Facts{Now: now, Repo: "acme/app",
		Held: []HeldReason{{Why: why, Since: at(time.Hour), Code: string(dispatch.HeldWaitsForTask), PR: "#103"}}}
	got := Find(f)
	if len(got) != 1 {
		t.Fatalf("items %+v, want only the held item", got)
	}
	i := got[0]
	if i.Kind != Held || i.Kind == NeedsAnswer || i.Why != why || !strings.HasPrefix(i.Why, "Waiting for #129 to merge") || !strings.HasPrefix(i.Fix, "Nothing to do") {
		t.Errorf("item %+v, want a held item, waiting for #129 to merge", i)
	}
	if fix := HeldFix(f.Held[0], now); fix != waitsForTaskFix("#103") {
		t.Errorf("banner fix %q", fix)
	}
}
