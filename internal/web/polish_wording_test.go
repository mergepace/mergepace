package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/stuck"
)

// A task that waits on more than 10 tasks shows its reason once, as its own
// sentence, not "Waits for Waits on more than 10 tasks: …".
func TestWaitTextReasonShownOnce(t *testing.T) {
	t.Parallel()
	const reason = "Waits on more than 10 tasks: list at most 10 on its After lines"
	if got := (liveData{}).WaitText(reason); got != reason {
		t.Errorf("WaitText = %q, want %q", got, reason)
	}
}

// A flaky test's row names the test in the kind's own words, and a very long
// name is cut.
func TestFlakyRowTitleKindWordsAndCut(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("a", 200)
	d := liveData{Repo: "acme/app", Stuck: stuckLines(changeLinks{}, "acme/app", []stuck.Item{
		{Kind: stuck.FlakyTest, Ref: "TestX", Why: "why", Copy: "task"},
		{Kind: stuck.FlakyTest, Ref: long, Why: "why", Copy: "task"},
	})}
	if got := d.stuckRow(0, d.Stuck[0]).Title; got != "Fix a random test failure: TestX" {
		t.Errorf("title = %q", got)
	}
	got := d.stuckRow(1, d.Stuck[1]).Title
	if strings.Contains(got, long) || !strings.HasPrefix(got, "Fix a random test failure: aaa") {
		t.Errorf("long title not cut: %q", got)
	}
}

// Tests that failed in one run are one row, titled by how many (#479).
func TestFlakyTogetherRowTitle(t *testing.T) {
	t.Parallel()
	d := liveData{Repo: "acme/app", Stuck: stuckLines(changeLinks{}, "acme/app", []stuck.Item{{Kind: stuck.FlakyTest, Ref: "3 tests in test", Refs: []string{"TestA", "TestB", "TestC"}}})}
	if got := d.stuckRow(0, d.Stuck[0]).Title; got != "Fix a random test failure: TestA and 2 more tests failed together" {
		t.Fatalf("title %q", got)
	}
}
