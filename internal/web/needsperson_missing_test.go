package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/route"
)

// A task that waits for one that doesn't exist waits for good, so it is
// under Needs you, with what to correct and no Allow; one that waits for an
// open task, or for one that can't be read, isn't.
func TestATaskWaitingForNothingNeedsYou(t *testing.T) {
	t.Parallel()
	q := []route.Queued{
		{Task: route.Task{Ref: "ENG-5", Title: "a", URL: "https://tracker.example/ENG-5"}, WaitsFor: "ENG-4, ENG-999 (isn't in Tracker: check the number)"},
		{Task: route.Task{Ref: "#6", Number: 6, URL: "https://forge.example/6"}, WaitsFor: "#99 (doesn't exist)", AfterMissing: []int{99}},
		{Task: route.Task{Ref: "ENG-7"}, WaitsFor: "ENG-4"},
		{Task: route.Task{Ref: "ENG-8"}, WaitsFor: "ENG-4 (can't read it)"},
	}
	got := heldRows(changeLinks{}, "acme/app", q)
	want := []heldRow{
		{Ref: "ENG-5", Title: "a", Link: "https://tracker.example/ENG-5", Why: "It waits for a task that isn't there: ENG-999 isn't in Tracker. Correct its After: line.", Fix: true},
		{Ref: "#6", Link: "https://forge.example/6", Why: "It waits for a task that isn't there: #99 doesn't exist. Correct its After: line.", Fix: true},
	}
	if len(got) != len(want) || got[0].Why != want[0].Why || got[1].Why != want[1].Why || !got[0].Fix || got[0].Link != want[0].Link {
		t.Fatalf("got %+v, want %+v", got, want)
	}
	s := problemServer(t, true)
	tool := queued(goodBody, []string{"web/page.go", "web/page_test.go"}, nil)
	tool.WaitsFor = q[0].WaitsFor
	if n := s.taskProblems("acme/app", []route.Queued{tool}, nil); len(n) != 1 || lines(n[0]) != "Needs a look: After: ENG-999 isn't in Tracker" {
		t.Fatalf("the card says %+v", n)
	}
}
