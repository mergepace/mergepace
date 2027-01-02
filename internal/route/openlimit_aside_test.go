package route

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
)

// asideLimitRouter has three tasks set aside after review rounds, each
// with an open agent pull request, and a free task #43. The limit is 3
// (3 × "Most agents at once" of 1, the merges an hour not known), so
// counting the set-aside pull requests would hold all new work.
func asideLimitRouter(t *testing.T) *Router {
	t.Helper()
	f := &fake{
		issues: []github.Issue{
			{Number: 40, Title: "One", Body: "Paths: a/x.go", CreatedAt: now.Add(-4 * time.Minute)},
			{Number: 41, Title: "Two", Body: "Paths: b/x.go", CreatedAt: now.Add(-3 * time.Minute)},
			{Number: 42, Title: "Three", Body: "Paths: c/x.go", CreatedAt: now.Add(-2 * time.Minute)},
			{Number: 43, Title: "Free", Body: "Paths: d/x.go", CreatedAt: now.Add(-time.Minute)},
		},
		open: []github.PullRequest{
			samePull(100, "claude/40-a", "claude[bot]", 40),
			samePull(101, "claude/41-b", "claude[bot]", 41),
			samePull(102, "claude/42-c", "claude[bot]", 42),
		},
		files:  map[int][]string{100: {"a/x.go"}, 101: {"b/x.go"}, 102: {"c/x.go"}},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
	}
	r := newRouter(t, f)
	r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 1, 1
	r.Holds = holdsFake{lim: TaskLimits{ReviewRounds: 3}, rounds: map[string]int{"#40": 3, "#41": 3, "#42": 3}}
	return r
}

// Pull requests set aside for a person don't count toward the open limit:
// new work is still handed out, and a claim on it is allowed.
func TestOpenLimitIgnoresSetAside(t *testing.T) {
	t.Parallel()
	r := asideLimitRouter(t)
	res := next(t, r, "builder-1")
	if res.Status != Assigned || res.Task == nil || res.Task.Ref != "#43" {
		t.Fatalf("next_task %+v, want #43 handed out", res)
	}
	r2 := asideLimitRouter(t)
	c, err := r2.Claim(t.Context(), "acme/app", "builder-2", "#43", []string{"d/x.go"})
	if err != nil || c.Status != Assigned {
		t.Fatalf("claim %+v, %v: want assigned", c, err)
	}
}

// When pull requests that wait for a person are among the open ones that
// hold new work, the hold names them.
func TestOpenLimitHoldNamesWaiting(t *testing.T) {
	t.Parallel()
	r := asideLimitRouter(t)
	// A fourth, ordinary pull request plus two set-aside ones: 3 count.
	f := r.Src.(*fake)
	f.open = append(f.open,
		samePull(103, "claude/50-d", "claude[bot]"), samePull(104, "claude/51-e", "claude[bot]"), samePull(105, "claude/52-f", "claude[bot]"))
	f.files[103], f.files[104], f.files[105] = []string{"e/x.go"}, []string{"f/x.go"}, []string{"g/x.go"}
	res := next(t, r, "builder-1")
	if res.Status != Wait || res.Why != PaceReached || !strings.Contains(res.Reason, "3 more wait for a person and don't count: #100, #101, #102") {
		t.Fatalf("next_task %+v, want a hold naming #100, #101, #102", res)
	}
}

// #5: a pull request held because only a person may push its asked changes
// (HeldPersonPushes, a CI file agents never edit) takes no slot of the open
// limit: of 2 open with the limit 2, new work still starts, and the pull
// request stays listed as open.
func TestOpenLimitPersonPushesTakesNoSlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _ := ceilingRouter(t, &upToDateFake{fake: openLimitFake(2), known: true}, thirtyMerges())
	r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 1, 10
	r.HeldReasons = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: "x", Code: dispatch.HeldPersonPushes, PR: 101}}
	}
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Status != Assigned {
		t.Fatalf("got %+v, %v, want new work handed out", res, err)
	}
	st, err := r.Status(ctx, "acme/app")
	if err != nil || len(st.InFlight) != 2 {
		t.Fatalf("status %+v, %v: want both pull requests still listed", st, err)
	}
}

// #1986: a pull request held as a person's to fix (HeldForPerson) takes no
// slot of the open limit either.
func TestOpenLimitForPersonTakesNoSlot(t *testing.T) {
	t.Parallel()
	if !heldForPersonCodes[dispatch.HeldForPerson] {
		t.Fatal("HeldForPerson must take no slot of the open limit")
	}
}
