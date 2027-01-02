package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
)

// A task whose text says only a person does it reads "Waits for a person to
// do it" on Work, and repo_status names it.
func TestForPersonWords(t *testing.T) {
	t.Parallel()
	q := route.Queued{WaitsFor: route.ForPersonWaits}
	if note, _ := workQueueNote(liveData{}, q, 1); note != "Waits for a person to do it" {
		t.Fatalf("Work says %q", note)
	}
	q.Task.Ref = "#7"
	lines := forPersonLines([]route.Queued{q, {WaitsFor: route.NeedsPersonWaits}})
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "#7 waits for a person to do it") {
		t.Fatalf("repo_status lines %q", lines)
	}
}
