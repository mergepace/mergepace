package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// recoveryFacts is base with a recovery check 7 asking for a start
// through l-conn1, which is usable now.
func recoveryFacts() Facts {
	f := base()
	f.RecoveryStart = &RecoveryAsk{CheckID: 7, Launcher: "l-conn1"}
	f.RecoveryConn = RecoveryConn{ID: "l-conn1", Usable: true}
	return f
}

func recoveryStarts(d Decision) []StartRequest {
	var out []StartRequest
	for _, s := range d.Starts {
		if s.Rule == RuleRecovery {
			out = append(out, s)
		}
	}
	return out
}

func recoveryHolds(d Decision) []Hold {
	var out []Hold
	for _, h := range d.Held {
		if h.Code == HoldRecoveryStart {
			out = append(out, h)
		}
	}
	return out
}

func TestRecoveryStartPinsTheLauncher(t *testing.T) {
	t.Parallel()
	f := recoveryFacts()
	d := Decide(f)
	got := recoveryStarts(d)
	if len(got) != 1 {
		t.Fatalf("recovery starts %+v, want 1", d.Starts)
	}
	s := got[0]
	if s.Role != RoleRecovery || s.Launcher != "l-conn1" || s.Task != "recovery-check:7" || s.PR != 0 {
		t.Fatalf("start %+v", s)
	}
	if id, ok := RecoveryCheckOf(s.Task); !ok || id != 7 {
		t.Fatalf("RecoveryCheckOf(%q) = %d, %v", s.Task, id, ok)
	}
	if h := recoveryHolds(d); len(h) != 0 {
		t.Fatalf("held %+v", h)
	}

	// Already started for this check: not again.
	f.Starts = append(f.Starts, Start{ID: "s-1", Role: RoleRecovery, Rule: RuleRecovery, Task: s.Task, At: ago(time.Minute), Launcher: "l-conn1"})
	if d := Decide(f); len(recoveryStarts(d)) != 0 || len(recoveryHolds(d)) != 0 {
		t.Fatalf("a second start for the same check: %+v, held %+v", d.Starts, d.Held)
	}

	// Not a builder: with free tasks and room, new work starts the same
	// builder beside it as without the ask, at the pace target.
	f = recoveryFacts()
	f.FreeTask, f.FreeTasks, f.PaceTarget = true, 2, 1
	d = Decide(f)
	if len(recoveryStarts(d)) != 1 || len(d.Starts) != 2 || d.Starts[1].Role != RoleBuilder || d.Starts[1].Rule != RuleNewWork {
		t.Fatalf("starts %+v: want 1 recovery and 1 builder", d.Starts)
	}
	f.MaxAgents = 1 // "Most agents at once" counts builders and reviewers only
	if d := Decide(f); len(d.Starts) != 2 {
		t.Fatalf("with most agents 1, starts %+v: want 1 recovery and 1 builder", d.Starts)
	}

	// A check ID that isn't one, or no launcher: nothing.
	for _, ask := range []RecoveryAsk{{CheckID: 0, Launcher: "l-conn1"}, {CheckID: 7}} {
		f := recoveryFacts()
		f.RecoveryStart = &ask
		if d := Decide(f); len(recoveryStarts(d)) != 0 {
			t.Fatalf("ask %+v started %+v", ask, d.Starts)
		}
	}
}

// The runner starts the recovery run through the connection named, not
// the one started longest ago, and records it in the recovery role.
func TestRunRecoveryStartPinsTheLauncher(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	h.addLauncher("l-builder00002", "acme/app", launcher.RoleBuilder)
	h.kind.answer("l-builder00002", launcher.Outcome{Result: launcher.ResultSent})
	h.facts = RepoFacts{RecoveryStart: &RecoveryAsk{CheckID: 7, Launcher: "l-builder00002"}, LastMerge: h.clock.Now().Add(-time.Minute)}
	h.run()

	calls := h.kind.Calls()
	if len(calls) != 1 {
		t.Fatalf("%d starts sent, want 1", len(calls))
	}
	made := h.store.made(0)
	if len(made) != 1 {
		t.Fatalf("starts recorded %+v", made)
	}
	s := made[0]
	if s.LauncherID != "l-builder00002" || s.Role != launcher.RoleRecovery || s.Rule != string(RuleRecovery) || s.Task != "recovery-check:7" {
		t.Fatalf("start recorded %+v", s)
	}
	if r := calls[0].Request; r.Role != launcher.RoleRecovery || r.Task != "recovery-check:7" || r.StartID != s.ID {
		t.Fatalf("request %+v", r)
	}

	// The next run sees it and starts no second one.
	h.clock.Add(time.Minute)
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts after a second run, want 1", n)
	}
	h.checkLogs()
}

func TestRecoveryStartHeldWhenPausedOrLimited(t *testing.T) {
	t.Parallel()
	f := recoveryFacts()
	f.RecoveryConn = RecoveryConn{ID: "l-conn1", Why: "is paused"}
	d := Decide(f)
	if len(recoveryStarts(d)) != 0 {
		t.Fatalf("started %+v through a paused connection", d.Starts)
	}
	h := recoveryHolds(d)
	if len(h) != 1 || !strings.Contains(h[0].Why, "paused") || h[0].Role != RoleRecovery || h[0].Task != "recovery-check:7" {
		t.Fatalf("held %+v", d.Held)
	}
	// Facts about another connection (or none): held, never started.
	f.RecoveryConn = RecoveryConn{ID: "l-other", Usable: true}
	if d := Decide(f); len(recoveryStarts(d)) != 0 || len(recoveryHolds(d)) != 1 {
		t.Fatalf("facts of another connection: starts %+v, held %+v", d.Starts, d.Held)
	}
	f.RecoveryConn = RecoveryConn{}
	if d := Decide(f); len(recoveryStarts(d)) != 0 || len(recoveryHolds(d)) != 1 {
		t.Fatalf("no facts: starts %+v, held %+v", d.Starts, d.Held)
	}
}

func TestRunRecoveryStartHeldWhenPausedOrLimited(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		edit func(h *harness)
		want string
	}{
		{"paused", func(h *harness) { h.store.launchers[1].Paused = true }, "paused"},
		{"limited", func(h *harness) {
			h.store.starts = append(h.store.starts, launcher.Start{ID: "s-0000000009", Repo: "acme/app", LauncherID: "l-conn0000001",
				Role: launcher.RoleBuilder, Rule: string(RuleNewWork), At: h.clock.Now().Add(-time.Minute), Result: launcher.ResultLimited})
		}, "limited"},
		{"near its hourly limit", func(h *harness) {
			h.kind.Limit = 3
			for i := range 3 {
				h.addStart("s-000000001"+string(rune('0'+i)), "l-conn0000001", launcher.RoleBuilder, time.Duration(i+1)*time.Minute, launcher.ResultSent)
			}
		}, "near its hourly limit"},
		{"not this repository's", func(h *harness) {
			h.facts.RecoveryStart.Launcher = "l-elsewhere001"
		}, "isn't one of acme/app's connections"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
			h.addLauncher("l-conn0000001", "acme/app", launcher.RoleBuilder)
			h.facts = RepoFacts{RecoveryStart: &RecoveryAsk{CheckID: 7, Launcher: "l-conn0000001"}, LastMerge: h.clock.Now().Add(-time.Minute)}
			tc.edit(h)
			before := len(h.store.made(0))
			h.run()
			for _, s := range h.store.made(before) {
				if s.Role == launcher.RoleRecovery {
					t.Fatalf("recovery started %+v", s)
				}
			}
			var found *HeldReason
			for _, x := range h.runner.Held("acme/app") {
				if x.Code == HoldRecoveryStart {
					found = &x
				}
			}
			if found == nil || !strings.Contains(found.Why, tc.want) {
				t.Fatalf("held %+v, want a %s hold saying %q", h.runner.Held("acme/app"), HoldRecoveryStart, tc.want)
			}
		})
	}
}

func TestRecoveryStartCountsInTheDay(t *testing.T) {
	t.Parallel()
	// The last start of the day goes to recovery; the builder waits.
	f := recoveryFacts()
	f.FreeTask, f.FreeTasks, f.PaceTarget = true, 2, 2
	f.StartsToday = f.Budget - 1
	d := Decide(f)
	if len(recoveryStarts(d)) != 1 || len(d.Starts) != 1 {
		t.Fatalf("starts %+v: want the recovery start alone", d.Starts)
	}
	budget := false
	for _, h := range d.Held {
		if h.Code == HoldBudget && h.Used == f.Budget {
			budget = true
		}
	}
	if !budget {
		t.Fatalf("held %+v: want the budget hold counting the recovery start", d.Held)
	}

	// No room left: held, with the budget's words.
	f = recoveryFacts()
	f.StartsToday = f.Budget
	d = Decide(f)
	if len(recoveryStarts(d)) != 0 {
		t.Fatalf("started %+v past the budget", d.Starts)
	}
	if h := recoveryHolds(d); len(h) != 1 || !strings.Contains(h[0].Why, "agent starts of the last 24 hours are used") {
		t.Fatalf("held %+v", d.Held)
	}

	// A recorded recovery start counts toward the day like any start.
	if !counts(launcher.Start{Role: launcher.RoleRecovery, Rule: string(RuleRecovery), Result: launcher.ResultSent}, nil) {
		t.Fatal("a recovery start isn't counted in the day")
	}
}

// #171: a recovery start that failed doesn't mark its connection failing:
// the connection's normal starts go on at once, whether the failure was
// answered in this run or is read back from the saved starts.
func TestRunRecoveryStartFailureDoesNotHoldTheConnection(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.addLauncher("l-conn0000001", "acme/app", launcher.RoleBuilder)
	h.kind.answer("l-conn0000001", launcher.Outcome{Result: launcher.ResultFailed, Detail: "500"})
	h.facts = RepoFacts{RecoveryStart: &RecoveryAsk{CheckID: 7, Launcher: "l-conn0000001"}, LastMerge: h.clock.Now().Add(-time.Minute)}
	h.run()
	if made := h.store.made(0); len(made) != 1 || made[0].Role != launcher.RoleRecovery {
		t.Fatalf("starts recorded %+v, want the recovery start", made)
	}
	h.clock.Add(time.Minute)
	h.facts = RepoFacts{LastMerge: h.clock.Now().Add(-2 * time.Minute)}
	h.freeTask()
	h.run()
	if made := h.store.made(1); len(made) != 1 || made[0].Role != launcher.RoleBuilder || made[0].LauncherID != "l-conn0000001" {
		t.Fatalf("after the recovery start failed: %+v, want a builder start through the same connection", made)
	}

	// Read back: a saved failed recovery start holds nothing back either.
	h2 := newHarness(t)
	h2.addLauncher("l-conn0000002", "acme/app", launcher.RoleBuilder)
	h2.addStart("s-00000000e1", "l-conn0000002", launcher.RoleRecovery, time.Minute, launcher.ResultFailed)
	h2.freeTask()
	h2.run()
	if made := h2.store.made(1); len(made) != 1 || made[0].LauncherID != "l-conn0000002" {
		t.Fatalf("with a failed recovery start saved: %+v, want a builder start", made)
	}
}
