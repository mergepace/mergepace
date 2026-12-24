package route

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// countingChecks counts the BranchChecks reads a router makes.
type countingChecks struct {
	*checksFake
	reads int
}

func (c *countingChecks) CIChecks(ctx context.Context, o, n, b, skip string, a bool) ([]codehost.Run, error) {
	c.reads++
	return c.checksFake.CIChecks(ctx, o, n, b, skip, a)
}

func mainChecksSetup(t *testing.T, head string) (*Router, *countingChecks, *time.Time) {
	t.Helper()
	runs := []codehost.Run{{ID: "1", Name: "ci", Result: codehost.RunPassed, SHA: head, Created: now.Add(-time.Hour)}}
	checks := []codehost.Run{{ID: "2", Kind: codehost.KindStatus, Name: "ci/x", Result: codehost.RunPassed, SHA: head, Created: now.Add(-time.Hour)}}
	r, cf := checksRouter(t, runs, checks)
	cc := &countingChecks{checksFake: cf}
	r.Src = cc
	clock := now
	r.Now = func() time.Time { return clock }
	return r, cc, &clock
}

func TestMainChecksReadOnlyWhenMainMovesOrAnEventSays(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, cc, clock := mainChecksSetup(t, "aaa")
	read := func() int {
		t.Helper()
		runs, err := r.mainRuns(ctx, "acme", "app", "main")
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 2 {
			t.Fatalf("got %d runs, want the workflow run and the status", len(runs))
		}
		return cc.reads
	}
	if got := read(); got != 1 {
		t.Fatalf("first look: %d reads, want 1", got)
	}
	*clock = clock.Add(9 * time.Minute)
	if got := read(); got != 1 {
		t.Fatalf("same head, no event: %d reads, want 1", got)
	}
	// An event about main's head: read again.
	if _, err := r.NoteMainRun(ctx, "acme/app", "main", codehost.Run{ID: "3", Kind: codehost.KindStatus, Name: "ci/x", Result: codehost.RunPassed, SHA: "aaa", Created: *clock}, nil); err != nil {
		t.Fatal(err)
	}
	// The event dropped the kept answer; reading main for it (it seeds main's
	// state) kept a fresh one, so the next look costs nothing more.
	n := cc.reads
	if n != 2 {
		t.Fatalf("after an event: %d reads, want 2", n)
	}
	if got := read(); got != n {
		t.Fatalf("look after the event's read: %d reads, want %d", got, n)
	}
	r.forgetMainChecks("acme/app")
	if got := read(); got != n+1 {
		t.Fatalf("after the answer was dropped: %d reads, want %d", got, n+1)
	}
	n++
	// Backstop.
	*clock = clock.Add(mainChecksBackstop)
	if got := read(); got != n+1 {
		t.Fatalf("after the backstop: %d reads, want %d", got, n+1)
	}
	// Main moves.
	cc.runs = []codehost.Run{{ID: "4", Name: "ci", Result: codehost.RunPassed, SHA: "bbb", Created: clock.Add(-time.Minute)}}
	if got := read(); got != n+2 {
		t.Fatalf("new head: %d reads, want %d", got, n+2)
	}
	// Invalidate drops it too.
	r.Invalidate("acme/app")
	if got := read(); got != n+3 {
		t.Fatalf("after Invalidate: %d reads, want %d", got, n+3)
	}
}

func TestMainChecksFailedReadKeepsNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, cc, _ := mainChecksSetup(t, "aaa")
	cc.checksErr = errors.New("boom")
	for i := 1; i <= 2; i++ {
		if _, err := r.mainRuns(ctx, "acme", "app", "main"); err == nil {
			t.Fatal("a failed read must be an error")
		}
		if cc.reads != i {
			t.Fatalf("%d reads after %d looks, want one each", cc.reads, i)
		}
	}
}

func TestMainChecksRedAtOnceOnAnEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, cc, clock := mainChecksSetup(t, "aaa")
	st, err := r.Status(ctx, "acme/app")
	if err != nil || st.MainRed {
		t.Fatalf("main red %v, err %v: want green", st.MainRed, err)
	}
	cc.checks = []codehost.Run{{ID: "9", Kind: codehost.KindStatus, Name: "ci/x", Result: codehost.RunFailed, Failure: codehost.FailureTests, SHA: "aaa", Created: clock.Add(time.Second)}}
	*clock = clock.Add(time.Minute)
	if _, err := r.NoteMainRun(ctx, "acme/app", "main", cc.checks[0], nil); err != nil {
		t.Fatal(err)
	}
	r.Invalidate("acme/app")
	st, err = r.Status(ctx, "acme/app")
	if err != nil || !st.MainRed {
		t.Fatalf("main red %v, err %v: want red after the status event", st.MainRed, err)
	}
}

func TestMainChecksKeptBounded(t *testing.T) {
	t.Parallel()
	r, cc, _ := mainChecksSetup(t, "aaa")
	for i := 0; i < maxMainChecksKept+20; i++ {
		if _, err := r.mainChecks(context.Background(), cc, "acme", fmt.Sprintf("app%d", i), "main", "h", false); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(r.mainChecksKept); n > maxMainChecksKept {
		t.Fatalf("%d kept, want at most %d", n, maxMainChecksKept)
	}
}

// blockingChecks holds a BranchChecks read until release is closed, so a
// test can make events arrive during it.
type blockingChecks struct {
	*countingChecks
	started chan struct{}
	release chan struct{}
}

func (b *blockingChecks) CIChecks(ctx context.Context, o, n, br, skip string, a bool) ([]codehost.Run, error) {
	close(b.started)
	<-b.release
	return b.countingChecks.CIChecks(ctx, o, n, br, skip, a)
}

// readDuring starts a read of acme/app's main checks, runs during while it
// is in flight, finishes it, and reports whether the answer was kept.
func readDuring(t *testing.T, during func(r *Router)) bool {
	t.Helper()
	r, cc, _ := mainChecksSetup(t, "aaa")
	b := &blockingChecks{countingChecks: cc, started: make(chan struct{}), release: make(chan struct{})}
	done := make(chan error, 1)
	go func() {
		_, err := r.mainChecks(context.Background(), b, "acme", "app", "main", "aaa", false)
		done <- err
	}()
	<-b.started
	during(r)
	close(b.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	_, kept := r.mainChecksKept["acme/app"]
	return kept
}

func TestMainChecksOtherRepositoryEventStillKeepsTheRead(t *testing.T) {
	t.Parallel()
	if !readDuring(t, func(r *Router) {
		for i := 0; i < 5; i++ {
			r.forgetMainChecks(fmt.Sprintf("acme/busy%d", i))
		}
	}) {
		t.Fatal("events about other repositories stopped this repository's answer being kept")
	}
}

func TestMainChecksOwnEventStopsTheRead(t *testing.T) {
	t.Parallel()
	if readDuring(t, func(r *Router) { r.forgetMainChecks("Acme/App") }) {
		t.Fatal("an event about this repository arrived during the read, yet the answer was kept")
	}
}

func TestMainChecksOwnEventStopsTheReadAfterItsCounterWasEvicted(t *testing.T) {
	t.Parallel()
	if readDuring(t, func(r *Router) {
		r.forgetMainChecks("acme/app")
		for i := 0; i < maxMainChecksKept+5; i++ {
			r.forgetMainChecks(fmt.Sprintf("acme/busy%d", i))
		}
		r.mu.Lock()
		n := len(r.mainChecksDropped)
		r.mu.Unlock()
		if n > maxMainChecksKept {
			t.Errorf("%d drop counters, want at most %d", n, maxMainChecksKept)
		}
	}) {
		t.Fatal("the answer was kept after its repository's event, once the counter was evicted")
	}
}

// gatedChecks holds each BranchChecks read until its own gate is closed and
// answers with a run whose ID is the read's number (1, 2, ...), so a test can
// tell which read's answer was kept.
type gatedChecks struct {
	started chan int
	gates   [3]chan struct{}
	calls   int
}

func (g *gatedChecks) CIChecks(ctx context.Context, o, n, br, skip string, a bool) ([]codehost.Run, error) {
	g.calls++
	id := g.calls
	g.started <- id
	<-g.gates[id]
	return []codehost.Run{{ID: strconv.Itoa(id), Name: "ci", Result: codehost.RunPassed, SHA: "aaa"}}, nil
}

func TestMainChecksOlderOverlappingReadIsNotKeptOverANewerOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	r, _, _ := mainChecksSetup(t, "aaa")
	g := &gatedChecks{started: make(chan int)}
	for i := range g.gates {
		g.gates[i] = make(chan struct{})
	}
	read := func() chan error {
		done := make(chan error, 1)
		go func() {
			_, err := r.mainChecks(ctx, g, "acme", "app", "main", "aaa", false)
			done <- err
		}()
		return done
	}
	doneA := read() // read A starts before the event
	if id := <-g.started; id != 1 {
		t.Fatalf("first read is %d", id)
	}
	r.forgetMainChecks("acme/app") // an event after A started
	doneB := read()                // read B starts after it
	if id := <-g.started; id != 2 {
		t.Fatalf("second read is %d", id)
	}
	close(g.gates[2]) // B finishes first and is kept
	if err := <-doneB; err != nil {
		t.Fatal(err)
	}
	close(g.gates[1]) // A finishes last: read before the event, so not kept
	if err := <-doneA; err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	kept, ok := r.mainChecksKept["acme/app"]
	if !ok || len(kept.checks) != 1 || kept.checks[0].ID != "2" {
		t.Fatalf("kept %+v, want the newer read's answer (read 2)", kept)
	}
}
