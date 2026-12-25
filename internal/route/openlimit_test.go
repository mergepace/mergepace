package route

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
)

// openLimitFake has a free task (#20) and n open agent pull requests; #21
// is a task whose own pull request (#100) is among them.
func openLimitFake(n int) *fake {
	f := baseFake()
	f.issues = []github.Issue{
		{Number: 20, Title: "New work", Body: "Paths: docs/new.md"},
		{Number: 21, Title: "Has a pull request", Body: "Paths: docs/fix.md"},
	}
	f.open = []github.PullRequest{samePull(100, "claude/21-fix", "claude[bot]", 21)}
	f.files = map[int][]string{100: {"docs/fix.md"}}
	for i := 1; i < n; i++ {
		f.open = append(f.open, samePull(100+i, fmt.Sprintf("claude/%d-x", 200+i), "claude[bot]"))
		f.files[100+i] = []string{fmt.Sprintf("other/%d.go", i)}
	}
	return f
}

// At or over the limit (3 × Most agents at once while the merges an hour
// aren't known) no new task is handed out, whatever "Fewest agents" says;
// a fix for an open pull request still is.
func TestOpenLimitHoldsNewWorkNotFixes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r := newRouter(t, openLimitFake(6))
	r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 2, 2 // limit 6
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Wait || res.Why != PaceReached || res.EmptyWhy() != CauseOpenLimit || !strings.Contains(res.Reason, "Too many pull requests are open: 6") || res.Task != nil {
		t.Fatalf("next_task %+v, want a wait for the open pull request limit", res)
	}
	st, err := r.Status(ctx, "acme/app")
	if err != nil || st.OpenLimit != 6 || st.AgentPulls != 6 || !st.OpenPulls().Reached() {
		t.Fatalf("status %+v, %v: want limit 6 reached by 6 open", st, err)
	}
	// A claim on a new task waits too.
	if res, err := r.Claim(ctx, "acme/app", "builder-2", "#20", []string{"docs/new.md"}); err != nil || res.Status != Wait || res.Lease != nil {
		t.Fatalf("claim of new work %+v, %v: want wait", res, err)
	}
	// A fix for an open pull request (its task has one) is handed out.
	if res, err := r.Claim(ctx, "acme/app", "builder-3", "#21", []string{"docs/fix.md"}); err != nil || res.Status != Assigned {
		t.Fatalf("claim of a fix %+v, %v: want assigned", res, err)
	}
}

// One pull request under the limit: new work starts as before.
func TestOpenLimitUnderLimitHandsOut(t *testing.T) {
	t.Parallel()
	r := newRouter(t, openLimitFake(5))
	r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 2, 2
	res, err := r.Next(context.Background(), "acme/app", "builder-1")
	if err != nil || res.Status != Assigned || res.Task.Ref != "#20" {
		t.Fatalf("got %+v, %v: want #20", res, err)
	}
}

// With merges known (30 in 7 days is about 0.18 an hour), the limit is the
// least, 2, so 2 open pull requests hold new work, with the sentence that
// says landing is the limit.
func TestOpenLimitFromMergesAWeek(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := ceilingRouter(t, &upToDateFake{fake: openLimitFake(2), known: true}, thirtyMerges())
	r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 1, 10
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	want := "Landing is the limit: 2 pull requests open, about 2 can merge in 2 hours. New work waits until fewer are open."
	if res.Status != Wait || res.Reason != want {
		t.Fatalf("got %+v, want a wait saying %q", res, want)
	}
}

// A pull request the dispatcher holds for a person takes no slot (#6578): of
// 2 open with the limit 2, one held lets new work start, still counts as
// open on Stuck's side (InFlight), and one an agent is still fixing counts.
func TestOpenLimitHeldForPersonTakesNoSlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	held := func(code dispatch.HoldCode) func(string) []dispatch.HeldReason {
		return func(string) []dispatch.HeldReason { return []dispatch.HeldReason{{Why: "x", Code: code, PR: 101}} }
	}
	for _, c := range []struct {
		name string
		hold func(string) []dispatch.HeldReason
		want string
	}{
		{"changes not fixed", held(dispatch.HeldChangesNotFixed), Assigned},
		{"silent fixer", held(dispatch.HeldSilentFixer), Assigned},
		{"still being fixed", held(dispatch.HeldAgentWorking), Wait},
		{"no hold", nil, Wait},
		{"another pull request", func(string) []dispatch.HeldReason {
			return []dispatch.HeldReason{{Code: dispatch.HeldChangesNotFixed, PR: 999}}
		}, Wait},
	} {
		r, _ := ceilingRouter(t, &upToDateFake{fake: openLimitFake(2), known: true}, thirtyMerges())
		r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 1, 10
		r.HeldReasons = c.hold
		res, err := r.Next(ctx, "acme/app", "builder-1")
		if err != nil || res.Status != c.want {
			t.Fatalf("%s: got %+v, %v, want %v", c.name, res, err, c.want)
		}
		st, err := r.Status(ctx, "acme/app")
		if err != nil || len(st.InFlight) != 2 {
			t.Fatalf("%s: status %+v, %v: want both pull requests still listed", c.name, st, err)
		}
	}
}

// #6590: a worker key's agent name carries no login and the pull request's
// author isn't listed in agents.authors, so only the key's maker (WithOwner)
// tells that the pull request is the task's own: then a fix for it isn't held
// by the open pull request limit nor by its own files, claimed by its issue
// or its branch, while new work still waits.
func TestOpenLimitFixForSomeoneElsesPullIsNotNewWork(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := openLimitFake(6)
	f.open[0] = samePull(100, "claude/21-fix", "team-account", 21) // an agent branch, opened by the account the key was made by
	r := newRouter(t, f)
	r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 2, 2 // limit 6
	// Without knowing whose key asks, its pull request's files stay held.
	if res, err := r.Claim(ctx, "acme/app", "worker-box-s-7f3c01a9b1", "#21", []string{"docs/fix.md"}); err != nil || res.Status == Assigned {
		t.Fatalf("claim without the key's owner: %+v, %v, want refused", res, err)
	}
	owned := WithOwner(ctx, "Team-Account")
	for _, task := range []string{"#21", "claude/21-fix"} {
		res, err := r.Claim(owned, "acme/app", "worker-box-s-7f3c01a9b2", task, []string{"docs/fix.md"})
		if err != nil || res.Status != Assigned {
			t.Fatalf("claim %s of a fix for an open pull request: %+v, %v, want assigned", task, res, err)
		}
		if err := r.Leases.Release(res.Lease.ID); err != nil {
			t.Fatal(err)
		}
	}
	// New work still waits.
	if res, err := r.Claim(owned, "acme/app", "worker-box-s-7f3c01a9b3", "#20", []string{"docs/new.md"}); err != nil || res.Status != Wait {
		t.Fatalf("claim of new work %+v, %v: want wait", res, err)
	}
}

// #239: a pull request held as not owned (only a person can move it) takes
// no slot of the open limit, as a person-pushes hold doesn't; a hold with a
// code Mergepace doesn't know still counts (fail closed).
func TestOpenLimitNotOwnedTakesNoSlot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code dispatch.HoldCode
		want string
	}{
		{"not owned", dispatch.HeldNotOwned, Assigned},
		{"unknown code", dispatch.HoldCode("something_new"), Wait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, _ := ceilingRouter(t, &upToDateFake{fake: openLimitFake(2), known: true}, thirtyMerges())
			r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 1, 10
			r.HeldReasons = func(string) []dispatch.HeldReason {
				return []dispatch.HeldReason{{Why: "x", Code: tc.code, PR: 101}}
			}
			res, err := r.Next(context.Background(), "acme/app", "builder-1")
			if err != nil || res.Status != tc.want {
				t.Fatalf("got %+v, %v, want status %v", res, err, tc.want)
			}
		})
	}
}
