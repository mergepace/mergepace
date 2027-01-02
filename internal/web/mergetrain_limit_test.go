package web

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/stuck"
)

// trainClock is a test clock that moves only when told.
type trainClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *trainClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *trainClock) add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// limitTrainSite is trainSite on clock, with the train read job on a
// scheduler over the saved rows in rows (acme/app's pair saved already).
func limitTrainSite(t *testing.T, clock *trainClock, rows *memDueWork) (*Server, *trainOpsFake, *memTrains) {
	t.Helper()
	app, ops, mem, _ := trainSite(t)
	app.Now = clock.Now
	trainReadScheduler(t, app, clock, rows, "copy-1")
	return app, ops, mem
}

// trainReadScheduler makes a scheduler on rows with only app's train read
// job, for acme/app, as holder, and sets it as app's.
func trainReadScheduler(t *testing.T, app *Server, clock *trainClock, rows *memDueWork, holder string) *duework.Scheduler {
	t.Helper()
	d, err := duework.New(rows, duework.Options{Holder: holder, Now: clock.Now, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	if err := d.Register(trainReadJobOf(app, func(context.Context) ([]string, error) { return []string{"acme/app"}, nil })); err != nil {
		t.Fatal(err)
	}
	if err := d.Sync(context.Background()); err != nil {
		t.Fatal(err)
	}
	app.Due = d
	return d
}

// trainReadNext is when acme/app's train read job is next due, as saved.
func trainReadNext(rows *memDueWork) time.Time {
	rows.mu.Lock()
	defer rows.mu.Unlock()
	if p, ok := rows.pairs[[2]string{trainReadJob, "acme/app"}]; ok {
		return p.Next
	}
	return time.Time{}
}

// A group's tests pass while the code host's limit is used up: the read
// after CI finished fails, and no other event comes. The read is tried again
// by itself once the limit resets, on any server copy (the time is saved),
// and the group lands (#1999).
func TestTrainReadAgainAfterTheLimit(t *testing.T) {
	t.Parallel()
	clock := &trainClock{now: time.Date(2027, 1, 2, 14, 30, 0, 0, time.UTC)}
	rows := newMemDueWork()
	app, ops, mem := limitTrainSite(t, clock, rows)
	// The pair's first run, when it is saved: nothing runs yet.
	if _, err := app.Due.RunDue(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	ready(app, 1, 2)
	r := running(t, mem)
	if next := trainReadNext(rows); !next.Equal(clock.Now().Add(trainStaleFor)) {
		t.Errorf("read again at %v after the build, want when it would be stale (%v)", next, clock.Now().Add(trainStaleFor))
	}

	reset := clock.Now().Add(34 * time.Minute)
	ops.mu.Lock()
	ops.ciState = github.ChecksPassing
	ops.ciErr = &github.RateLimitError{Scope: "installation", Key: "acme", Until: reset}
	ops.mu.Unlock()
	trainCIEvent(t, app, r.Number)
	if landed, _ := ops.got(); len(landed) != 0 {
		t.Fatalf("merged %v while CI couldn't be read", landed)
	}
	if next := trainReadNext(rows); !next.Equal(reset) {
		t.Fatalf("read again at %v, want at the limit's reset %v", next, reset)
	}

	// The limit resets; no event comes. Another copy (or this one after a
	// restart) runs the saved job.
	ops.mu.Lock()
	ops.ciErr = nil
	ops.mu.Unlock()
	clock.add(34 * time.Minute)
	d := trainReadScheduler(t, app, clock, rows, "copy-2")
	rep, err := d.RunDue(context.Background(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Ran) != 1 || rep.Ran[0].Err != nil {
		t.Fatalf("ran %+v, want the train read once, without an error", rep.Ran)
	}
	if landed, _ := ops.got(); !slices.Equal(landed, []int{1, 2}) {
		t.Fatalf("merged %v, want #1 and #2", landed)
	}
	if got := mem.endedWhy(); !slices.Equal(got, []string{"#1 landed"}) {
		t.Errorf("ended %v, want #1 landed", got)
	}
	if next := rep.Ran[0].Next; !next.IsZero() {
		t.Errorf("due again at %v with no train running, want only when woken", next)
	}
}

// A read that fails with no reset time is tried again after the first
// back-off; failing again, the scheduler waits longer for this repository.
func TestTrainReadAgainBacksOff(t *testing.T) {
	t.Parallel()
	clock := &trainClock{now: time.Date(2027, 1, 2, 14, 30, 0, 0, time.UTC)}
	rows := newMemDueWork()
	app, ops, mem := limitTrainSite(t, clock, rows)
	if _, err := app.Due.RunDue(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	ready(app, 1, 2)
	r := running(t, mem)
	ops.mu.Lock()
	ops.ciErr = codehost.ErrNotFound
	ops.mu.Unlock()
	trainCIEvent(t, app, r.Number)
	if next := trainReadNext(rows); !next.Equal(clock.Now().Add(trainReadRetry)) {
		t.Fatalf("read again at %v, want after %v", next, trainReadRetry)
	}
	clock.add(trainReadRetry)
	rep, err := app.Due.RunDue(context.Background(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Ran) != 1 || rep.Ran[0].Err == nil || rep.Ran[0].Failures != 1 || !rep.Ran[0].Next.After(clock.Now()) {
		t.Fatalf("ran %+v, want one failed read that waits before the next", rep.Ran)
	}
	if reads := func() int { ops.mu.Lock(); defer ops.mu.Unlock(); return ops.ciReads }(); reads != 2 {
		t.Errorf("%d reads of CI, want 2: the event's and one more", reads)
	}
}

// Every pull request of a running group closes while the code host can't be
// read (trains' facts unknown): the group ends, and once the host can be
// read again the next group starts (#1999).
func TestTrainEndsWhenItsPullsCloseDuringTheLimit(t *testing.T) {
	t.Parallel()
	app, ops, mem, f := trainSite(t)
	f.AddChange("r1", 4, trainSHA("4"), codehost.Files{Paths: []string{"f4"}})
	ready(app, 1, 2)
	first := running(t, mem)
	ops.mu.Lock()
	ops.on = false // what the code host says can't be read now
	ops.ciErr = &github.RateLimitError{Scope: "installation", Key: "acme", Until: app.Now().Add(time.Hour)}
	ops.mu.Unlock()
	for _, n := range []int{1, 2} {
		trainEvent(t, app, "pull_request", `{"action":"closed","repository":{"full_name":"acme/app"},"pull_request":{"number":`+itoa(n)+`,"head":{"sha":"`+trainSHA(itoa(n))+`"}}}`)
	}
	if got := mem.endedWhy(); len(got) != 1 || !strings.HasPrefix(got[0], "#"+itoa(first.Number)+" ") {
		t.Fatalf("ended %v, want the group with the closed pull requests", got)
	}

	ops.mu.Lock()
	ops.on, ops.ciErr = true, nil
	ops.mu.Unlock()
	ready(app, 3, 4)
	next := running(t, mem)
	if next.Number == first.Number || len(next.Pulls) != 2 || next.Pulls[0].PR != 3 || next.Pulls[1].PR != 4 {
		t.Fatalf("running %+v, want a new group of #3 and #4", next)
	}
}

// A group testing much longer than it should shows under Stuck, with what
// happens next; one testing for a short while doesn't.
func TestTrainStuckTesting(t *testing.T) {
	t.Parallel()
	clock := &trainClock{now: time.Date(2027, 1, 2, 14, 30, 0, 0, time.UTC)}
	app, _, mem, _ := trainSite(t)
	app.Now = clock.Now
	ready(app, 1, 2)
	r := running(t, mem)
	clock.add(10 * time.Minute)
	if it, ok := trainStuckItem(context.Background(), app, "acme/app", clock.Now()); ok {
		t.Fatalf("stuck after 10 minutes: %+v", it)
	}
	clock.add(38 * time.Minute)
	it, ok := trainStuckItem(context.Background(), app, "acme/app", clock.Now())
	if !ok {
		t.Fatal("not stuck after 48 minutes")
	}
	if it.Kind != stuck.Held || !it.Since.Equal(r.Started) || !strings.Contains(it.Why, "#1 and #2 have been tested together for 48 min") {
		t.Errorf("item %+v", it)
	}
	for _, want := range []string{"reads their tests again by itself", "stop waiting for it at 15:30 UTC", "ends by itself at 20:30 UTC", r.Branch} {
		if !strings.Contains(it.Fix, want) {
			t.Errorf("fix %q doesn't say %q", it.Fix, want)
		}
	}
}
