package github

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/replay"
)

// A neutral run says "failing" and "passed" exactly where GitHub's
// conclusion did, so no decision changes with the words.
func TestNeutralRunKeepsTheVerdict(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"", "success", "failure", "timed_out", "startup_failure", "cancelled", "skipped", "neutral", "action_required", "stale"} {
		r := Run{ID: 7, Status: "completed", Conclusion: c}.Neutral()
		if r.Failing() != replay.IsFailure(c) || (r.Result == codehost.RunPassed) != (c == "success") || (r.Result == "") != (c == "") || r.ID != "7" {
			t.Errorf("%q reads as %+v", c, r)
		}
	}
	for in, want := range map[string]codehost.RunStatus{"": "", "completed": codehost.RunFinished, "in_progress": codehost.RunRunning, "queued": codehost.RunQueued, "waiting": codehost.RunQueued} {
		if got := (Run{Status: in}).Neutral().Status; got != want {
			t.Errorf("status %q reads as %q, want %q", in, got, want)
		}
	}
}

// An attempt says "tests failed", "passed" and "skipped" exactly where
// GitHub's conclusion did; a stale job isn't a skipped one.
func TestNeutralAttemptKeepsTheVerdict(t *testing.T) {
	t.Parallel()
	for _, c := range []string{"", "success", "failure", "timed_out", "startup_failure", "cancelled", "skipped", "neutral", "action_required", "stale"} {
		a := neutralAttempt(7, "test", "completed", c, time.Time{})
		if a.TestsFailed() != (c == "failure" || c == "timed_out") || (a.Result == codehost.RunPassed) != (c == "success") || a.Skipped != (c == "skipped" || c == "neutral") {
			t.Errorf("%q reads as %+v", c, a)
		}
	}
}

// A run ID that isn't GitHub's makes no call.
func TestNeutralRunIDIsChecked(t *testing.T) {
	t.Parallel()
	c := &Client{}
	if res, err := c.RerunCI(context.Background(), "acme/app", "{a-b}"); err == nil || res != codehost.RerunFailed {
		t.Errorf("re-run: %q, %v; want failed", res, err)
	}
	if lost, err := c.CIRunnerLost(context.Background(), "acme", "app", "x", 1); err == nil || lost {
		t.Errorf("runner lost: %v, %v; want an error", lost, err)
	}
}
