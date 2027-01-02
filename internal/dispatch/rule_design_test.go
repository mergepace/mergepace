package dispatch

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/prompts"
)

// designHarness is a harness with a planner connection and the planner on.
func designHarness(t *testing.T) *harness {
	t.Helper()
	h := newHarness(t)
	h.addLauncher("l-planner00001", "acme/app", launcher.RolePlanner)
	h.kind.answer("l-planner00001", launcher.Outcome{Result: launcher.ResultSent})
	h.facts.PlannerLevel = config.PlannerQuestions
	return h
}

func (h *harness) design(issue int) SetupResult {
	h.t.Helper()
	res, err := h.runner.StartDesign(context.Background(), "acme/app", DesignRequest{Issue: issue})
	if err != nil {
		h.t.Fatal(err)
	}
	return res
}

// A press records one planner start with rule design and the issue as its
// task, sends it through the connection, and one design per issue works at
// a time: another issue's press still starts.
func TestStartDesignRecordsOnePlannerStart(t *testing.T) {
	t.Parallel()
	h := designHarness(t)
	res := h.design(12)
	if res.Status != SetupStarted || res.StartID == "" {
		t.Fatalf("answer %+v, want started", res)
	}
	made := h.store.made(0)
	if len(made) != 1 {
		t.Fatalf("starts recorded: %+v", made)
	}
	s := made[0]
	if s.Role != launcher.RolePlanner || s.Rule != "design" || s.Task != "#12" || s.ID != res.StartID || s.Result != launcher.ResultSent {
		t.Fatalf("start recorded: %+v", s)
	}
	if !strings.Contains(s.Reason, "#12") {
		t.Fatalf("reason %q doesn't name the issue", s.Reason)
	}
	// The same issue while it works: nothing starts.
	h.clock.Add(time.Minute)
	if res := h.design(12); res.Status != SetupIsWorking {
		t.Fatalf("second press: %+v, want working", res)
	}
	// Another issue has its own run.
	if res := h.design(13); res.Status != SetupStarted {
		t.Fatalf("another issue: %+v, want started", res)
	}
	if got := len(h.store.made(0)); got != 2 {
		t.Fatalf("%d starts recorded, want 2", got)
	}
}

// The path and the person's words travel in the reason and read back as
// they were written, each on one line.
func TestDesignReasonRoundTrips(t *testing.T) {
	t.Parallel()
	h := designHarness(t)
	_, err := h.runner.StartDesign(context.Background(), "acme/app", DesignRequest{Issue: 7, Path: "docs/design/x/README.md", Asked: "Make it\nshorter.\r\nAnswer 1: B"})
	if err != nil {
		t.Fatal(err)
	}
	made := h.store.made(0)
	if len(made) != 1 {
		t.Fatalf("starts recorded: %+v", made)
	}
	path, asked := ParseDesignReason(made[0].Reason)
	if path != "docs/design/x/README.md" || asked != "Make it shorter. Answer 1: B" {
		t.Fatalf("read back %q, %q", path, asked)
	}
	if p, a := ParseDesignReason("Mergepace started you: a person asked for a design for #7 in acme/app."); p != "" || a != "" {
		t.Fatalf("a first version has no path or words, got %q, %q", p, a)
	}
}

// A design counts in the day's starts and in planner_daily, each stopping
// the press; a planner run that wrote tasks counts in neither of the
// planner's, and a start of another role doesn't count in planner_daily.
func TestStartDesignCountsInTheLimits(t *testing.T) {
	t.Parallel()
	t.Run("planner_daily", func(t *testing.T) {
		t.Parallel()
		h := designHarness(t)
		h.facts.PlannerDaily = 2
		h.addStart("s-plan0000001", "l-planner00001", launcher.RolePlanner, 3*time.Hour, launcher.ResultSent)
		h.addStart("s-plan0000002", "l-planner00001", launcher.RolePlanner, 2*time.Hour, launcher.ResultSent)
		for i := range h.store.starts {
			h.store.starts[i].Rule = "planner"
			h.store.starts[i].Ended = start0.Add(-time.Hour)
		}
		if res := h.design(5); res.Status != SetupBudget {
			t.Fatalf("answer %+v, want budget", res)
		}
		if len(h.store.made(2)) != 0 {
			t.Fatal("a design started at the planner's limit")
		}
		// A day later they have left the window.
		h.clock.Add(BudgetWindow)
		if res := h.design(5); res.Status != SetupStarted {
			t.Fatalf("a day later: %+v", res)
		}
	})
	t.Run("a design is one of the starts the limit counts", func(t *testing.T) {
		t.Parallel()
		h := designHarness(t)
		h.facts.PlannerDaily = 1
		if res := h.design(5); res.Status != SetupStarted {
			t.Fatalf("first: %+v", res)
		}
		h.store.mu.Lock()
		h.store.starts[0].Ended = h.clock.Now()
		h.store.mu.Unlock()
		h.clock.Add(time.Minute)
		if res := h.design(6); res.Status != SetupBudget {
			t.Fatalf("second: %+v, want budget", res)
		}
	})
	t.Run("the day's starts", func(t *testing.T) {
		t.Parallel()
		h := designHarness(t)
		h.facts.DailyStarts = 1
		h.addStart("s-old000000a", "l-planner00001", launcher.RoleBuilder, 3*time.Hour, launcher.ResultSent)
		if res := h.design(5); res.Status != SetupBudget {
			t.Fatalf("answer %+v, want budget", res)
		}
	})
}

// Without a connection for the planner, with the planner off, paused, or
// with the lock held elsewhere, nothing starts and the answer says which.
func TestStartDesignRefusals(t *testing.T) {
	t.Parallel()
	t.Run("no planner connection", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
		h.facts.PlannerLevel = config.PlannerQuestions
		if res := h.design(5); res.Status != SetupNoConnection {
			t.Fatalf("answer %+v", res)
		}
	})
	t.Run("the planner is off", func(t *testing.T) {
		t.Parallel()
		h := designHarness(t)
		h.facts.PlannerLevel = config.PlannerOff
		res := h.design(5)
		if res.Status != SetupPaused || res.Detail == "" {
			t.Fatalf("answer %+v", res)
		}
		if len(h.store.made(0)) != 0 || len(h.kind.Calls()) != 0 {
			t.Fatal("something started")
		}
	})
	t.Run("paused", func(t *testing.T) {
		t.Parallel()
		h := designHarness(t)
		h.runner.Hold = func(string) (string, HoldCode) { return "Starts are paused.", "" }
		if res := h.design(5); res.Status != SetupPaused || res.Detail != "Starts are paused." {
			t.Fatalf("answer %+v", res)
		}
	})
	t.Run("lock held", func(t *testing.T) {
		t.Parallel()
		h := designHarness(t)
		h.store.locked = map[string]bool{"acme/app": true}
		if res := h.design(5); res.Status != SetupBusy {
			t.Fatalf("answer %+v", res)
		}
	})
	t.Run("no issue", func(t *testing.T) {
		t.Parallel()
		h := designHarness(t)
		if _, err := h.runner.StartDesign(context.Background(), "acme/app", DesignRequest{}); err == nil {
			t.Fatal("a design start without an issue was accepted")
		}
	})
}

// The dispatcher never makes this start by itself, whatever waits.
func TestRunNeverStartsDesign(t *testing.T) {
	t.Parallel()
	h := designHarness(t)
	h.facts.PlannerLevel = config.PlannerAll
	h.runner.Run(context.Background(), "acme/app")
	for _, s := range h.store.made(0) {
		if s.Rule == "design" {
			t.Fatalf("the dispatcher started a design run: %+v", s)
		}
	}
	for _, r := range Rules() {
		if r.Rule == RuleDesign {
			t.Fatal("Decide has a rule for designs; only a person's press starts one")
		}
	}
}

// A running design holds the planner's other starts back, as any planner
// run does, and counts among the planner's starts of the day.
func TestDecideWaitsForARunningDesign(t *testing.T) {
	t.Parallel()
	now := start0
	f := Facts{Now: now, RepoFacts: RepoFacts{Repo: "acme/app", PlannerLevel: config.PlannerQuestions,
		Questions: []PlannerQuestion{{Ref: "#3", At: now.Add(-time.Hour)}}},
		StartFacts: StartFacts{Launchers: map[Role]int{RolePlanner: 1}}}
	f.Starts = []Start{{ID: "s-design00001", Role: RolePlanner, Rule: RuleDesign, Task: "#9", At: now.Add(-time.Minute)}}
	d := Decide(f)
	for _, s := range d.Starts {
		if s.Role == RolePlanner {
			t.Fatalf("a planner started while a design works: %+v", s)
		}
	}
}

// designdraft.StartRule (which propose_change checks) is the same word:
// internal/web's TestDesignRuleIsOneWord.
func TestRuleDesignIsThePromptsRule(t *testing.T) {
	t.Parallel()
	if string(RuleDesign) != prompts.DesignRule {
		t.Fatalf("RuleDesign %q, prompts.DesignRule %q", RuleDesign, prompts.DesignRule)
	}
}
