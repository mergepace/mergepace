package route

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

// A claim made under a start ID is released once its agent has been silent
// for SilentStartAfter and its task's pull request is open on a head
// pushed after the claim; nothing else is (#542).
func TestReleaseSilentStarts(t *testing.T) {
	ctx := context.Background()
	r := newRouter(t, ownFake()) // #36 closes #35 (a listed agent account's); #7 is alice's, closing #10
	clock := now
	r.Now = func() time.Time { return clock }
	var ended []string
	r.Leases.OnEvent = func(kind string, l lease.Lease) {
		if kind != "granted" {
			ended = append(ended, kind+" "+l.Task)
		}
	}
	grant := func(agent, task string) lease.Lease {
		l, err := r.Leases.Grant("acme/app", agent, task, []string{"x/" + task}, 2*time.Hour, clock)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	start := grant("octo/builder-b-s-7f3c01a9", "#35") // a start's claim; its pull request #36
	grant("alice/builder-x", "#10")                    // not made by a start: keeps its expiry
	grant("octo/builder-d-s-0123abcd", "#12")          // a start's claim with no pull request
	pushed := map[int]time.Time{36: clock.Add(5 * time.Minute), 7: clock.Add(5 * time.Minute)}
	at := func(pr int) time.Time { return pushed[pr] }

	clock = start.Granted.Add(SilentStartAfter - time.Minute)
	if got, err := r.ReleaseSilentStarts(ctx, "acme/app", at); err != nil || len(got) != 0 {
		t.Fatalf("silent 14 min: %v %v", got, err)
	}
	clock = start.Granted.Add(SilentStartAfter)
	got, err := r.ReleaseSilentStarts(ctx, "acme/app", at)
	if err != nil || len(got) != 1 || got[0].ID != start.ID {
		t.Fatalf("silent 15 min: %+v %v, want the claim on #35", got, err)
	}
	if len(ended) != 1 || ended[0] != SilentStartKind+" #35" {
		t.Fatalf("events %v, want one %s for #35", ended, SilentStartKind)
	}
	if n := len(r.Leases.Active("acme/app", clock)); n != 2 {
		t.Fatalf("%d claims left, want 2", n)
	}
}

// The head must be pushed after the claim, and any call from the agent
// keeps the claim.
func TestReleaseSilentStartsNeedsANewHeadAndSilence(t *testing.T) {
	ctx := context.Background()
	r := newRouter(t, ownFake())
	clock := now
	r.Now = func() time.Time { return clock }
	l, err := r.Leases.Grant("acme/app", "octo/builder-b-s-7f3c01a9", "#35", []string{"a.go"}, 2*time.Hour, clock)
	if err != nil {
		t.Fatal(err)
	}
	before := func(int) time.Time { return l.Granted.Add(-time.Minute) }
	unknown := func(int) time.Time { return time.Time{} }
	after := func(int) time.Time { return l.Granted.Add(time.Minute) }
	clock = l.Granted.Add(time.Hour)
	for name, pushed := range map[string]func(int) time.Time{"pushed before the claim": before, "push not known": unknown} {
		if got, _ := r.ReleaseSilentStarts(ctx, "acme/app", pushed); len(got) != 0 {
			t.Fatalf("%s: released %+v", name, got)
		}
	}
	// The agent called 10 minutes ago: not silent.
	if _, err := r.Leases.Seen("acme/app", l.Agent, "", 2*time.Hour, clock.Add(-10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got, _ := r.ReleaseSilentStarts(ctx, "acme/app", after); len(got) != 0 {
		t.Fatalf("called 10 min ago: released %+v", got)
	}
	clock = clock.Add(5 * time.Minute)
	if got, _ := r.ReleaseSilentStarts(ctx, "acme/app", after); len(got) != 1 {
		t.Fatalf("silent 15 min after its last call: released %+v", got)
	}
}

// A start that claims, pushes and opens its pull request, gives the claim
// back and claims the same task again (here through a second server copy
// on the same claims) has handed its work in: once it is silent for
// SilentStartAfter the claim is released, although the head is older than
// the second claim (#2232).
func TestReleaseSilentStartsAfterClaimingAgain(t *testing.T) {
	ctx := context.Background()
	r := newRouter(t, ownFake()) // #36 closes #35
	clock := now
	r.Now = func() time.Time { return clock }
	r2 := newRouter(t, ownFake())
	r2.Leases, r2.Now = r.Leases, r.Now
	var ended []string
	r.Leases.OnEvent = func(kind string, l lease.Lease) {
		if kind != "granted" {
			ended = append(ended, kind+" "+l.Task)
		}
	}
	agent, paths := "octo/builder-b-s-b0b3491a94", []string{"internal/web/merge.go"}
	res, err := r.Claim(ctx, "acme/app", agent, "#35", paths)
	if err != nil || res.Lease == nil {
		t.Fatalf("claim: %+v %v", res, err)
	}
	first := res.Lease.Granted
	headAt := first.Add(4 * time.Minute) // pushed, and #36 opened
	pushed := func(int) time.Time { return headAt }
	clock = headAt.Add(time.Second)
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	// Past the hold on work just handed in (#2258), still within
	// lease.ReleasedFor, so the claim taken again keeps its first grant.
	clock = clock.Add(releaseGrace)
	res, err = r2.Claim(ctx, "acme/app", agent, "#35", paths)
	if err != nil || res.Status != Assigned || res.Lease == nil {
		t.Fatalf("claim again: %+v %v", res, err)
	}
	if !res.Lease.Granted.Equal(first) {
		t.Fatalf("claimed again: granted %v, want the first grant %v", res.Lease.Granted, first)
	}
	ended = nil
	clock = clock.Add(SilentStartAfter - time.Minute)
	if got, _ := r2.ReleaseSilentStarts(ctx, "acme/app", pushed); len(got) != 0 {
		t.Fatalf("silent 14 min: released %+v", got)
	}
	clock = clock.Add(time.Minute)
	got, err := r2.ReleaseSilentStarts(ctx, "acme/app", pushed)
	if err != nil || len(got) != 1 || got[0].ID != res.Lease.ID {
		t.Fatalf("silent 15 min: %+v %v, want the claim taken again", got, err)
	}
	if len(ended) != 1 || ended[0] != SilentStartKind+" #35" {
		t.Fatalf("events %v, want one %s for #35", ended, SilentStartKind)
	}
}

// A claim taken over from another agent counts from the take-over: the
// pull request pushed before it is the other agent's work, so the claim
// isn't released (#2232).
func TestReleaseSilentStartsTakeOverCountsFromTakeOver(t *testing.T) {
	ctx := context.Background()
	r := newRouter(t, ownFake())
	clock := now
	r.Now = func() time.Time { return clock }
	paths := []string{"internal/web/merge.go"}
	res, err := r.Claim(ctx, "acme/app", "octo/builder-b-s-1111aaaa", "#35", paths)
	if err != nil || res.Lease == nil {
		t.Fatalf("claim: %+v %v", res, err)
	}
	headAt := res.Lease.Granted.Add(5 * time.Minute)
	pushed := func(int) time.Time { return headAt }
	clock = res.Lease.Granted.Add(90 * time.Minute) // the first start went quiet
	res, err = r.Claim(ctx, "acme/app", "octo/builder-b-s-2222bbbb", "#35", paths)
	if err != nil || res.Status != Assigned || res.Lease == nil || res.Lease.From == "" {
		t.Fatalf("take over: %+v %v", res, err)
	}
	if !res.Lease.Granted.Equal(clock) {
		t.Fatalf("taken over: granted %v, want %v", res.Lease.Granted, clock)
	}
	clock = clock.Add(SilentStartAfter + time.Minute)
	if got, err := r.ReleaseSilentStarts(ctx, "acme/app", pushed); err != nil || len(got) != 0 {
		t.Fatalf("taken over after the push: released %+v %v", got, err)
	}
}

// A run's final report releases the claims made under its start ID (#6499):
// one with an open pull request quietly, any other as a give-back; another
// agent's claim, and one without a start ID, are untouched.
func TestReleaseEnded(t *testing.T) {
	ctx := context.Background()
	r := newRouter(t, ownFake())
	clock := now
	r.Now = func() time.Time { return clock }
	var kinds []string
	r.Leases.OnEvent = func(kind string, l lease.Lease) {
		if kind != "granted" {
			kinds = append(kinds, kind+" "+l.Task)
		}
	}
	var gaveBack []string
	r.Leases.GaveBack = func(_, task string, _ time.Time) { gaveBack = append(gaveBack, task) }
	grant := func(agent, task string) {
		t.Helper()
		if _, err := r.Leases.Grant("acme/app", agent, task, []string{"x/" + task}, 2*time.Hour, clock); err != nil {
			t.Fatal(err)
		}
	}
	grant("octo/builder-b-s-7f3c01a9", "#35") // its pull request #36 is open
	grant("octo/builder-b-s-7f3c01a9", "#12") // no pull request
	grant("octo/builder-d-s-0123abcd", "#13") // another start's
	grant("alice/builder-x", "#10")           // not made by a start
	if _, err := r.view(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}

	if got := r.ReleaseEnded("acme/app", r.StartClaims("acme/app", "")); len(got) != 0 {
		t.Fatalf("no start ID released %+v", got)
	}
	got := r.ReleaseEnded("acme/app", r.StartClaims("acme/app", "S-7F3C01A9"))
	if len(got) != 2 {
		t.Fatalf("released %+v, want the two claims of the start", got)
	}
	want := map[string]bool{RunEndedKind + " #35": true, "released #12": true}
	for _, k := range kinds {
		delete(want, k)
	}
	if len(want) != 0 {
		t.Fatalf("events %v, missing %v", kinds, want)
	}
	if len(gaveBack) != 1 || gaveBack[0] != "#12" {
		t.Fatalf("give-backs %v, want only #12 (#35 has an open pull request)", gaveBack)
	}
	left := r.Leases.Active("acme/app", clock)
	if len(left) != 2 {
		t.Fatalf("%d claims left, want the other start's and the one without a start ID", len(left))
	}
	if again := r.ReleaseEnded("acme/app", r.StartClaims("acme/app", "s-7f3c01a9")); len(again) != 0 {
		t.Fatalf("a second report released %+v", again)
	}
}

// With no pull requests cached, a claim is released quietly: it is never
// counted as a give-back it might not be.
func TestReleaseEndedWithoutCachedPulls(t *testing.T) {
	r := newRouter(t, ownFake())
	var gaveBack int
	r.Leases.GaveBack = func(string, string, time.Time) { gaveBack++ }
	if _, err := r.Leases.Grant("acme/app", "octo/builder-b-s-7f3c01a9", "#12", []string{"a.go"}, 2*time.Hour, now); err != nil {
		t.Fatal(err)
	}
	if got := r.ReleaseEnded("acme/app", r.StartClaims("acme/app", "s-7f3c01a9")); len(got) != 1 || gaveBack != 0 {
		t.Fatalf("released %+v, give-backs %d, want one claim and no give-back", got, gaveBack)
	}
}
