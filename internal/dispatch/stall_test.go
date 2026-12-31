package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/pace"
)

// The CI hold (ci_not_started) stops new work only: reviewers, mergers and
// fixers still start.
func TestDecideCIHoldStopsNewWorkOnly(t *testing.T) {
	f := base()
	f.FreeTask, f.PaceTarget = true, 3
	f.CIHold = "CI hasn't started for 1 pull request for 40 min (oldest: PR #5). No new work starts …"
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
	f.CIFailing = []CIFailure{{PR: 9, Head: "ccc", Task: "#3"}}
	got := Decide(f)
	rules := map[Rule]bool{}
	for _, s := range got.Starts {
		rules[s.Rule] = true
	}
	if rules[RuleNewWork] {
		t.Fatalf("a builder for new work started under the CI hold: %+v", got.Starts)
	}
	if !rules[RuleReview] || !rules[RuleMerge] || !rules[RuleCIFailing] {
		t.Fatalf("starts %+v, want the reviewer, merger and CI fixer", got.Starts)
	}
	if !codes(got.Held)[Hold{Code: HoldCINotStarted, Role: RoleBuilder}.Key()] {
		t.Fatalf("held %+v, want a ci_not_started hold", got.Held)
	}
	found := false
	for _, h := range got.Held {
		found = found || h.Why == f.CIHold
	}
	if !found {
		t.Fatalf("held %+v, want the hold's reason", got.Held)
	}
	// The hold alone: no builder; without it, the builder starts.
	f = base()
	f.FreeTask, f.PaceTarget = true, 3
	f.CIHold = "CI hasn't started."
	if got := Decide(f); len(got.Starts) != 0 {
		t.Fatalf("starts under the hold: %+v", got.Starts)
	}
	f.CIHold = ""
	got = Decide(f)
	started := false
	for _, s := range got.Starts {
		started = started || s.Rule == RuleNewWork
	}
	if !started {
		t.Fatalf("no builder without the hold: %+v %+v", got.Starts, got.Held)
	}
}

// Held carries each reason's code and role, for Stuck now's start_blocked.
func TestHeldCarriesCodeAndRole(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-reviewer0001", "acme/app", launcher.RoleReviewer)
	h.freeTask() // a builder is wanted, and only a reviewer launcher exists
	h.run()
	var got *HeldReason
	for _, r := range h.runner.Held("acme/app") {
		if r.Code == HoldNoLauncher {
			got = &r
		}
	}
	if got == nil || got.Role != RoleBuilder || got.Since.IsZero() {
		t.Fatalf("held %+v, want a no_launcher reason for builders", h.runner.Held("acme/app"))
	}
	since := got.Since
	h.clock.Add(time.Minute)
	h.freeTask()
	h.run()
	for _, r := range h.runner.Held("acme/app") {
		if r.Code == HoldNoLauncher && !r.Since.Equal(since) {
			t.Fatalf("since moved: %v, want %v", r.Since, since)
		}
	}
}

// A long wait for a CI runner (RunnerWait over pace.RunnerWaitMax) stops new
// work only; reviewers, mergers and fixers still start. At the limit, or
// unknown (0), the builder starts as before.
func TestDecideRunnerWaitStopsNewWorkOnly(t *testing.T) {
	f := base()
	f.FreeTask, f.PaceTarget = true, 3
	f.RunnerWait = 12*time.Minute + 20*time.Second
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}}
	got := Decide(f)
	rules := map[Rule]bool{}
	for _, s := range got.Starts {
		rules[s.Rule] = true
	}
	if rules[RuleNewWork] || !rules[RuleReview] || !rules[RuleMerge] {
		t.Fatalf("starts %+v, want the reviewer and merger but no builder for new work", got.Starts)
	}
	found := false
	for _, h := range got.Held {
		if h.Reason == HeldRunnerWait {
			found = true
			if h.Why != "No new builder: CI jobs wait about 12 min for a runner." || h.Role != RoleBuilder || h.Code != "" {
				t.Fatalf("hold %+v", h)
			}
		}
	}
	if !found {
		t.Fatalf("held %+v, want a runner wait hold", got.Held)
	}
	for _, w := range []time.Duration{0, pace.RunnerWaitMax} {
		f = base()
		f.FreeTask, f.PaceTarget = true, 3
		f.RunnerWait = w
		started := false
		for _, s := range Decide(f).Starts {
			started = started || s.Rule == RuleNewWork
		}
		if !started {
			t.Fatalf("no builder at a runner wait of %v", w)
		}
	}
}

// While merging is the limit (RepoFacts.MergesPerHour) a builder held by
// the pace target says so, and the hold's text doesn't change as agents
// come and go.
func TestDecideMergeLimitHold(t *testing.T) {
	f := base()
	f.FreeTask, f.PaceTarget, f.ActiveAgents, f.MergesPerHour = true, 3, 3, 12
	got := Decide(f)
	for _, s := range got.Starts {
		if s.Rule == RuleNewWork {
			t.Fatalf("a builder started at the target: %+v", got.Starts)
		}
	}
	found := false
	for _, h := range got.Held {
		if h.Reason == HeldMergeLimit {
			found = true
			if h.Why != "About 12 changes merge an hour here, so more agents would only wait to merge." || h.Role != RoleBuilder {
				t.Fatalf("hold %+v", h)
			}
		}
	}
	if !found {
		t.Fatalf("held %+v, want the merge limit hold", got.Held)
	}
	// Not the limit: the usual hold.
	f.MergesPerHour = 0
	for _, h := range Decide(f).Held {
		if h.Reason == HeldMergeLimit || !strings.HasPrefix(h.Why, "Enough agents are working") {
			t.Fatalf("hold %+v, want the usual one", h)
		}
	}
}

// #4631: ready tasks that next_task would hand out none of start no builder
// and give one line saying why. With a free task, no such line.
func TestDecideNothingStartableGivesOneHeldLine(t *testing.T) {
	f := base()
	f.PaceTarget = 3
	f.NothingStartable = "Nothing to start: 4 tasks wait for an Allow, 5 for files of PR #4596"
	got := Decide(f)
	for _, s := range got.Starts {
		if s.Rule == RuleNewWork {
			t.Fatalf("starts %+v, want no builder for new work", got.Starts)
		}
	}
	n := 0
	for _, h := range got.Held {
		if h.Reason == HeldWaiting && h.Why == f.NothingStartable && h.Role == RoleBuilder {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("held %+v, want the line once", got.Held)
	}
	f.FreeTask, f.NothingStartable = true, ""
	for _, h := range Decide(f).Held {
		if strings.HasPrefix(h.Why, "Nothing to start") {
			t.Fatalf("held line with a free task: %+v", h)
		}
	}
}
