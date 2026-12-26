package route

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/alreadydone/alreadydonetest"
)

// doneRouter is giveBackRouter with already-done claims kept in m.
func doneRouter(t *testing.T, g *giveBacksFake, m *alreadydonetest.Mem, clock *time.Time) *Router {
	t.Helper()
	r, _ := giveBackRouter(t, g, clock)
	r.AlreadyDone = m
	return r
}

// giveBackDone has agent take the next task and give it back as already
// done, with proof, then moves the clock on past the hold after a release.
func giveBackDone(t *testing.T, r *Router, clock *time.Time, agent string) string {
	t.Helper()
	res := next(t, r, agent)
	if res.Lease == nil {
		t.Fatalf("%s got no task: %+v", agent, res)
	}
	if err := r.SaveDoneClaim(context.Background(), *res.Lease, "the login page already refuses it", []string{"a/x_test.go"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(10 * time.Minute)
	r.Invalidate("acme/app")
	return res.Task.Ref
}

// A task given back as already done is held for every agent while a
// reviewer checks it: next_task skips it, claim_task refuses it, Up next
// says it waits for a reviewer, and the give-back isn't counted toward
// "given back twice", however often it happens (#64).
func TestAlreadyDoneHeld(t *testing.T) {
	t.Parallel()
	clock := now
	g, m := &giveBacksFake{}, &alreadydonetest.Mem{}
	r := doneRouter(t, g, m, &clock)
	if got := giveBackDone(t, r, &clock, "builder-1"); got != "#40" {
		t.Fatalf("first: %s", got)
	}
	if n := g.count("#40"); n != 0 {
		t.Fatalf("%d give-backs counted for an already-done claim, want 0", n)
	}
	res := next(t, r, "builder-2")
	if res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("held: got %+v, want #41 instead", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#40" || res.Skipped[0].Kind != SkipAlreadyDone || !strings.Contains(res.Skipped[0].With, "a reviewer checks it") {
		t.Fatalf("skips: %+v", res.Skipped)
	}
	for _, agent := range []string{"builder-1", "builder-3"} {
		c, err := r.Claim(context.Background(), "acme/app", agent, "#40", []string{"a/x.go"})
		if err != nil {
			t.Fatal(err)
		}
		if c.Status != Wait || c.Lease != nil || !strings.Contains(c.Reason, "already done") {
			t.Fatalf("claim_task by %s: %+v", agent, c)
		}
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if q.Tasks[0].Ref != "#40" || q.Tasks[0].WaitsFor != AlreadyDoneWaits {
		t.Fatalf("queue: %+v", q.Tasks[0])
	}
	// A reviewer that agrees keeps it held until it is ended.
	if _, err := r.DecideDone(context.Background(), "acme/app", "#40", alreadydone.Verdict{Agent: "reviewer-1", Done: true, Reason: "x_test covers it"}); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(time.Minute)
	if res := next(t, r, "builder-4"); res.Task == nil || res.Task.Ref == "#40" {
		t.Fatalf("confirmed done, it went out again: %+v", res)
	}
	if err := r.EndDoneTask(context.Background(), "acme/app", "#40"); !errors.Is(err, ErrIssueTask) {
		t.Fatalf("EndDoneTask on an issue: %v, want ErrIssueTask", err)
	}
}

// Proof is needed, the agent that said so can't confirm it, and a reviewer
// that disagrees hands the task out again at once with its reason; the
// next already_done give-back of it is then refused, the claim kept.
func TestAlreadyDoneRefused(t *testing.T) {
	t.Parallel()
	clock := now
	g, m := &giveBacksFake{}, &alreadydonetest.Mem{}
	r := doneRouter(t, g, m, &clock)
	res := next(t, r, "builder-1")
	var de *DoneError
	if err := r.SaveDoneClaim(context.Background(), *res.Lease, "it is done", nil); !errors.As(err, &de) || !strings.Contains(de.Msg, "needs proof") {
		t.Fatalf("without proof: %v", err)
	}
	if saved, _ := m.DoneClaims(context.Background(), "acme/app", 10); len(saved) != 0 {
		t.Fatalf("saved without proof: %+v", saved)
	}
	if err := r.SaveDoneClaim(context.Background(), *res.Lease, "it is done", []string{"#12"}); err != nil {
		t.Fatal(err)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DecideDone(context.Background(), "acme/app", "#40", alreadydone.Verdict{Agent: res.Lease.Agent, Done: true, Reason: "yes"}); !errors.Is(err, alreadydone.ErrSameAgent) {
		t.Fatalf("its own agent confirmed it: %v", err)
	}
	if _, err := r.DecideDone(context.Background(), "acme/app", "#40", alreadydone.Verdict{Agent: "reviewer-1", Reason: "the error page is missing"}); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(10 * time.Minute)
	again := next(t, r, "builder-2")
	if again.Task == nil || again.Task.Ref != "#40" || !strings.Contains(again.AlreadyDoneRefused, "`the error page is missing`") {
		t.Fatalf("handed out again: %+v", again)
	}
	if err := r.SaveDoneClaim(context.Background(), *again.Lease, "still done", []string{"#12"}); !errors.As(err, &de) || !strings.Contains(de.Msg, "disagreed") {
		t.Fatalf("a second already_done after a refusal: %v", err)
	}
	if _, err := r.DecideDone(context.Background(), "acme/app", "#40", alreadydone.Verdict{Agent: "reviewer-2", Done: true, Reason: "yes"}); !errors.Is(err, alreadydone.ErrNotPending) {
		t.Fatalf("a second verdict: %v", err)
	}
}

// Claims that can't be read hand nothing out (fail closed), and with no
// store reason already_done is refused, the claim kept.
func TestAlreadyDoneUnread(t *testing.T) {
	t.Parallel()
	clock := now
	m := &alreadydonetest.Mem{Err: errors.New("down")}
	r := doneRouter(t, &giveBacksFake{}, m, &clock)
	if res := next(t, r, "builder-1"); res.Lease != nil {
		t.Fatalf("handed out with the claims unread: %+v", res)
	}
	plain, _ := giveBackRouter(t, &giveBacksFake{}, &clock)
	res := next(t, plain, "builder-1")
	if err := plain.SaveDoneClaim(context.Background(), *res.Lease, "done", []string{"#12"}); !errors.Is(err, ErrNoDoneClaims) {
		t.Fatalf("no store: %v", err)
	}
}
