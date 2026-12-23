package web

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/ghapp"
)

// panicLock is a check lock whose first take panics (#424).
type panicLock struct {
	fakeCheckLock
	panicked atomic.Bool
}

func (p *panicLock) lock(ctx context.Context, repo string, pr int) (func(), bool, error) {
	if p.panicked.CompareAndSwap(false, true) {
		panic("test: the check lock broke")
	}
	return p.fakeCheckLock.lock(ctx, repo, pr)
}

// checkTries is the tries of #42's queued check, and whether it is queued.
func checkTries(app *Server) (int, bool) {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	j, ok := q.due[checkKey("acme/app", 42)]
	return j.tries, ok
}

// A merge check that panics outside the decision (taking its lock)
// doesn't stop the server, merges nothing and posts nothing; it is queued
// again as a failed try, and the next try posts the check and lets go of
// the lock (#424).
func TestMergeCheckPanicIsTriedAgain(t *testing.T) {
	t.Parallel()

	f := &panicLock{}
	_, app, h := mergeSite(t)
	settleBackground(t, app) // before what the check uses is set
	app.App = ghapp.New(99, testAppKey(t), "http://unused.invalid")
	app.RetryBase = time.Hour // the try after the panic waits for the test
	app.LockChecks(f.lock)

	app.queueCheck("acme/app", 42)
	if err := app.checkNow(context.Background(), []string{checkKey("acme/app", 42)}); err == nil {
		t.Fatal("a check that panicked counted as made")
	}
	if n, ok := checkTries(app); !ok || n != 1 {
		t.Fatalf("queued %v with %d tries: want queued again with 1", ok, n)
	}
	h.mu.Lock()
	posted := len(h.posted)
	h.mu.Unlock()
	if posted != 0 || len(merges(h)) != 0 {
		t.Fatalf("a check that panicked posted %d or merged %v", posted, merges(h))
	}
	if err := app.checkNow(context.Background(), []string{checkKey("acme/app", 42)}); err != nil {
		t.Fatalf("the try after the panic: %v", err)
	}
	h.mu.Lock()
	posted = len(h.posted)
	h.mu.Unlock()
	if posted != 1 {
		t.Fatalf("the try after the panic posted %d checks, want 1", posted)
	}
	if asked, unlocked := f.counts(); asked != 1 || unlocked != 1 {
		t.Fatalf("lock asked %d, let go %d: want 1 and 1", asked, unlocked)
	}
}

// A panic in the middle of a merge decision the rules would allow merges
// nothing and posts nothing, those waiting for the check are let go, and
// the server goes on; the next try merges it, once (#424).
func TestMergeCheckPanicInDecisionMergesNothing(t *testing.T) {
	t.Parallel()

	app, h := approvedSite(t, true)
	settleBackground(t, app) // before what the decision reads is set
	app.RetryBase = time.Hour
	// The settings switch is read in the middle of the decision.
	var broken atomic.Bool
	var tried atomic.Int32
	broken.Store(true)
	app.LevelsDB = func() LevelsStore { return nil }
	app.LevelsOn = func(context.Context) bool {
		if broken.Load() {
			tried.Add(1)
			panic("test: the settings switch broke")
		}
		return false
	}

	app.queueCheck("acme/app", 42)
	err := app.checkNow(context.Background(), []string{checkKey("acme/app", 42)})
	if tried.Load() == 0 {
		t.Fatal("the decision never read the settings switch: the test proves nothing")
	}
	if err == nil {
		t.Fatal("a check that panicked counted as made")
	}
	h.mu.Lock()
	posted := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(posted) != 0 || len(merges(h)) != 0 {
		t.Fatalf("a decision that panicked posted %v or merged %v", posted, merges(h))
	}
	if n, ok := checkTries(app); !ok || n != 1 {
		t.Fatalf("queued %v with %d tries: want queued again with 1", ok, n)
	}

	broken.Store(false)
	if err := app.checkNow(context.Background(), []string{checkKey("acme/app", 42)}); err != nil {
		t.Fatalf("the try after the panic: %v", err)
	}
	if got := merges(h); len(got) != 1 || got[0] != "PUT squash abc123" {
		t.Fatalf("the try after the panic merged %v, want PUT squash abc123", got)
	}
}
