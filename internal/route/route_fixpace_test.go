package route

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
)

// #5720: a fix that can start takes the next free place of the pace target
// before new work, and adds no agent beyond the target.
func TestNewWorkLeavesTheFreePlaceToAFix(t *testing.T) {
	f := baseFake()
	f.open = nil
	f.issues = []github.Issue{{Number: 1, Title: "a", Body: "Paths: a/**"}}
	r := newRouter(t, f)
	r.Config.Pace.MinAgents = 1
	r.Config.Pace.MaxAgents = 1
	ctx := WithHolder(context.Background(), "token:A")

	r.NoteFixersReady("acme/app", []string{"feat/fix-branch"})
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Wait || res.Why != PaceReached || res.EmptyWhy() != CauseFixPlace {
		t.Fatalf("new work with a fix waiting for the only place: %+v, want a wait (pace_reached)", res)
	}

	// No fix waits any more: the same call gets the task.
	r.NoteFixersReady("acme/app", nil)
	res, err = r.Next(ctx, "acme/app", "builder-1")
	if err != nil || res.Status != Assigned {
		t.Fatalf("new work with no fix waiting: %+v %v, want assigned", res, err)
	}
}

// A note the dispatcher stopped refreshing reserves nothing.
func TestStaleFixNoteReservesNothing(t *testing.T) {
	r := newRouter(t, baseFake())
	r.NoteFixersReady("acme/app", []string{"feat/fix-branch"})
	if got := r.fixSlots("acme/app", nil); got != 1 {
		t.Fatalf("fresh note keeps %d places, want 1", got)
	}
	later := r.now().Add(fixersWaitingFor + time.Minute)
	r.Now = func() time.Time { return later }
	if got := r.fixSlots("acme/app", nil); got != 0 {
		t.Fatalf("stale note keeps %d places, want 0", got)
	}
}

// #5720: the place kept for a fix is the fix's own. A claim for it (claim_task
// passes no reserve) is assigned, not answered pace_reached, and the total
// stays within the target: the next agent after it waits.
func TestFixClaimTakesTheKeptPlace(t *testing.T) {
	f := baseFake()
	f.open = nil
	f.issues = []github.Issue{{Number: 1, Title: "a", Body: "Paths: a/**"}}
	r := newRouter(t, f)
	r.Config.Pace.MinAgents = 1
	r.Config.Pace.MaxAgents = 1
	ctx := WithHolder(context.Background(), "token:A")

	r.NoteFixersReady("acme/app", []string{"feat/fix-branch"})
	res, err := r.Claim(ctx, "acme/app", "octo/fixer-1", "feat/fix-branch", []string{"b/x.go"})
	if err != nil || res.Status != Assigned {
		t.Fatalf("fix claim with a place kept for it: %+v %v, want assigned", res, err)
	}

	// The target is full now: neither new work nor another claim gets in.
	res, err = r.Next(ctx, "acme/app", "builder-2")
	if err != nil || res.Status != Wait || res.Why != PaceReached || res.EmptyWhy() != CauseMostAgents {
		t.Fatalf("new work after the fix took the place: %+v %v, want a wait (pace_reached)", res, err)
	}
	res, err = r.Claim(ctx, "acme/app", "octo/fixer-2", "feat/other-branch", []string{"c/y.go"})
	if err != nil || res.Status == Assigned {
		t.Fatalf("second claim beyond the target: %+v %v, want refused", res, err)
	}
}

// The place is kept until the fix has its claim, not until the dispatcher
// runs again: with room for one more after it, new work goes on at once.
func TestKeptPlaceEndsWithTheFixsClaim(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	r.NoteFixersReady("acme/app", []string{"#70"})
	if got := r.fixSlots("acme/app", []lease.Lease{{Task: "#12"}}); got != 1 {
		t.Errorf("another task claimed: %d places kept, want 1", got)
	}
	if got := r.fixSlots("acme/app", []lease.Lease{{Task: "#12"}, {Task: "#70"}}); got != 0 {
		t.Errorf("the fix claimed: %d places kept, want 0", got)
	}
	r.NoteFixersReady("acme/app", []string{"#70", "#71"})
	if got := r.fixSlots("acme/app", []lease.Lease{{Task: "#70"}}); got != 1 {
		t.Errorf("a second fix still waits: %d places kept, want 1", got)
	}
}
