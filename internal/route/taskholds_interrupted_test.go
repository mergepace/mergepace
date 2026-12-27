package route

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
)

// A task whose runs stop is never set aside for it, however often, while
// each run pushes something new; interrupted.Most stops in a row with
// nothing new pushed set it aside for a person (#1467): next_task passes
// over it and says why, claim_task refuses it, its files are free, and
// Hand it out again starts it over.
func TestInterruptedSetAsideOnlyWithNothingNew(t *testing.T) {
	t.Parallel()
	at := now
	m, g := &memStops{}, &giveBacksFake{}
	r := stopsRouter(t, stopsFake(), m, g, &at)
	for i := range interrupted.Most + 1 {
		stopRun(t, r, &at, "octo/b1", "#21", []string{"b/**"}, fmt.Sprintf("head-%d", i))
	}
	if res := next(t, r, "octo/b2"); res.Task == nil || res.Task.Ref != "#21" {
		t.Fatalf("after %d stops each with a new push: %+v, want #21 handed out", interrupted.Most+1, res)
	}
	ctx := WithHolder(context.Background(), "account:1")
	if err := r.Leases.Release(r.Leases.Active("acme/app", at)[0].ID); err != nil {
		t.Fatal(err)
	}
	at = at.Add(10 * time.Minute)

	r = stopsRouter(t, stopsFake(), &memStops{}, &giveBacksFake{}, &at)
	for i := range interrupted.Most - 1 {
		stopRun(t, r, &at, "octo/b1", "#21", []string{"b/**"}, "")
		if aside, err := r.GivenBack(ctx, "acme/app", "#21"); err != nil || aside {
			t.Fatalf("after %d stops: set aside %v, %v; want not", i+1, aside, err)
		}
	}
	stopRun(t, r, &at, "octo/b1", "#21", []string{"b/**"}, "")
	res := next(t, r, "octo/b3")
	if res.Task == nil || res.Task.Ref != "#20" {
		t.Fatalf("after %d stops with nothing new: %+v, want #20 instead", interrupted.Most, res)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if aside, err := r.GivenBack(ctx, "acme/app", "#21"); err != nil || !aside {
		t.Fatalf("GivenBack = %v, %v; want true", aside, err)
	}
	got, err := r.Claim(ctx, "acme/app", "octo/b4", "#21", []string{"b/**"})
	if err != nil || got.Status != Wait || !strings.Contains(got.Reason, "its runs stopped 3 times") {
		t.Fatalf("claim of #21: %+v %v, want it refused as set aside", got, err)
	}
	if len(got.Skipped) != 1 || got.Skipped[0].Kind != SkipGivenBack || !strings.Contains(got.Skipped[0].With, "stopped 3 times in a row with nothing new pushed") {
		t.Fatalf("skips of #21: %+v", got.Skipped)
	}
	// Its files are free for another task.
	got, err = r.Claim(ctx, "acme/app", "octo/b4", "#22", []string{"b/x.go"})
	if err != nil || got.Status != Assigned {
		t.Fatalf("claim of #22: %+v %v, want b/x.go free", got, err)
	}
	if err := r.Leases.Release(got.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if err := r.HandOutAgain(ctx, "acme/app", "#21"); err != nil {
		t.Fatal(err)
	}
	if aside, err := r.GivenBack(ctx, "acme/app", "#21"); err != nil || aside {
		t.Fatalf("handed out again: GivenBack = %v, %v; want false", aside, err)
	}
}

// A claim given back by its builder (counted as given back) ends the
// task's interrupted state: its files are no longer kept for it.
func TestGiveBackEndsInterrupted(t *testing.T) {
	t.Parallel()
	at := now
	m, g := &memStops{}, &giveBacksFake{}
	r := stopsRouter(t, stopsFake(), m, g, &at)
	stopRun(t, r, &at, "octo/b1", "#21", []string{"b/**"}, "")
	res := next(t, r, "octo/b2")
	if res.Task == nil || res.Task.Ref != "#21" {
		t.Fatalf("next: %+v, want #21", res)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if n := g.count("#21"); n != 1 {
		t.Fatalf("%d give-backs counted, want 1", n)
	}
	if list := m.stops.List("acme/app", 10); len(list) != 0 {
		t.Fatalf("stops %+v after a give-back, want none", list)
	}
}
