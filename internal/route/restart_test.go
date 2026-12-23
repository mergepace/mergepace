package route

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost"
)

// runsFailFirst is a git host whose default branch's runs can't be read
// until ok is set, as right after a restart when the host is slow.
type runsFailFirst struct {
	*fake
	mu    sync.Mutex
	ok    bool
	reads int
}

func (h *runsFailFirst) CIRuns(ctx context.Context, o, n, b string, k int) ([]codehost.Run, error) {
	h.mu.Lock()
	h.reads++
	ok := h.ok
	h.mu.Unlock()
	if !ok {
		return nil, errors.New("runs unavailable")
	}
	return h.fake.CIRuns(ctx, o, n, b, k)
}

// A new server copy with no saved snapshot, whose first read of main's
// runs fails, doesn't treat main as green: no ordinary task goes out until
// main's state is known, and the next hand-out reads it again.
func TestRestartMainUnknownHandsOutNoOrdinaryTask(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.runs = redRuns() // main is really red
	h := &runsFailFirst{fake: f}
	r := newRouter(t, f)
	r.Src = h
	ctx := Fresh(context.Background())

	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task != nil && res.Task.Ref != FixMainRef {
		t.Fatalf("main not known: handed out %+v, want the fix-main task or a wait", res.Task)
	}
	if res.Status != Wait && (res.Task == nil || res.Task.Ref != FixMainRef) {
		t.Fatalf("main not known: %+v", res)
	}

	// Once main's runs can be read, main is red as it is and the answer follows.
	if res.Lease != nil {
		if err := r.Leases.Release(res.Lease.ID); err != nil {
			t.Fatal(err)
		}
	}
	h.mu.Lock()
	h.ok = true
	h.mu.Unlock()
	res, err = r.Next(ctx, "acme/app", "builder-2")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task == nil || res.Task.Ref != FixMainRef {
		t.Fatalf("main red and now known: %+v, want the fix-main task", res)
	}

	// Known now: more hand-outs make no more reads of the runs.
	h.mu.Lock()
	before := h.reads
	h.mu.Unlock()
	for _, a := range []string{"builder-3", "builder-4"} {
		if _, err := r.Next(context.Background(), "acme/app", a); err != nil {
			t.Fatal(err)
		}
	}
	h.mu.Lock()
	after := h.reads
	h.mu.Unlock()
	if after != before {
		t.Fatalf("runs of main read %d more times for later hand-outs, want none", after-before)
	}
}

// An issue a webhook took away (it was closed) isn't handed out again by a
// new server copy, even while the task list read after the restart still
// lists it.
func TestRestartDroppedIssueNotHandedOut(t *testing.T) {
	t.Parallel()
	f := baseFake()
	r, c := checkingRouter(t, f)
	r.DropTask("acme/app", 10)
	c.closed[10] = true // closed on the host, the list still shows it

	// The restart: a new router with none of the first one's memory.
	r2, c2 := checkingRouter(t, f)
	c2.closed[10] = true
	res, err := r2.Next(Fresh(context.Background()), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Task != nil && res.Task.Number == 10 {
		t.Fatalf("handed out #10 again after a restart: %+v", res)
	}
	if len(c2.checked()) > 3 {
		t.Fatalf("checked %d tasks for one hand-out: %v", len(c2.checked()), c2.checks)
	}
}
