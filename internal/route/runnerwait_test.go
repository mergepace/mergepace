package route

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/pace"
)

// waitFake is a git host that tells job waits.
type waitFake struct {
	*fake
	jobs  []pace.JobWait
	err   error
	reads int
	since time.Time
}

func (f *waitFake) RunnerWaits(_ context.Context, owner, name string, since time.Time) ([]pace.JobWait, error) {
	f.reads++
	f.since = since
	return f.jobs, f.err
}

func TestStatusRunnerWait(t *testing.T) {
	ctx := context.Background()
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	wf := &waitFake{fake: baseFake(), jobs: []pace.JobWait{
		{Created: ago(20), Started: ago(8)}, {Created: ago(20), Started: ago(4)}, {Created: ago(15)}}}
	r := newRouter(t, wf.fake)
	r.Src = wf
	st, err := r.Status(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	// Waits: 12, 16 and a job still queued at 15 minutes: the median is 15.
	if st.RunnerWaitMinutes != 15 {
		t.Fatalf("runner wait %v minutes, want 15", st.RunnerWaitMinutes)
	}
	if want := now.Add(-pace.RunnerWaitWindow); !wf.since.Equal(want) {
		t.Fatalf("asked for jobs since %v, want the last 30 minutes (%v)", wf.since, want)
	}
}

func TestRunnerWaitUnknown(t *testing.T) {
	ctx := context.Background()
	// A git host that can't tell (no RunnerWaiter), or has no jobs: unknown.
	r := newRouter(t, baseFake())
	if st, err := r.Status(ctx, "acme/app"); err != nil || st.RunnerWaitMinutes != 0 {
		t.Fatalf("status %+v, %v: want no runner wait without the method", st, err)
	}
	wf := &waitFake{fake: baseFake()}
	r = newRouter(t, wf.fake)
	r.Src = wf
	if st, err := r.Status(ctx, "acme/app"); err != nil || st.RunnerWaitMinutes != 0 {
		t.Fatalf("status %+v, %v: want no runner wait with no jobs", st, err)
	}
	// A failing read never fails the board: the wait is unknown.
	wf = &waitFake{fake: baseFake(), err: errors.New("down")}
	r = newRouter(t, wf.fake)
	r.Src = wf
	st, err := r.Status(ctx, "acme/app")
	if err != nil || st.RunnerWaitMinutes != 0 {
		t.Fatalf("status %+v, %v: want the board and no runner wait", st, err)
	}
}

// The job times are read again only every runnerWaitEvery, not with every
// snapshot, and a failed read keeps the last answer until it is as old as
// the window.
func TestRunnerWaitReadSpreadOverTime(t *testing.T) {
	ctx := context.Background()
	clock := now
	wf := &waitFake{fake: baseFake(), jobs: []pace.JobWait{{Created: now.Add(-20 * time.Minute), Started: now.Add(-5 * time.Minute)}}}
	r := newRouter(t, wf.fake)
	r.Src = wf
	r.Now = func() time.Time { return clock }
	read := func() float64 {
		t.Helper()
		w, ok := r.runnerWait(ctx, "acme/app", clock)
		if !ok {
			return -1
		}
		return w.Minutes()
	}
	if got := read(); got != 15 || wf.reads != 1 {
		t.Fatalf("wait %v after %d reads, want 15 after 1", got, wf.reads)
	}
	clock = clock.Add(time.Minute)
	if got := read(); got != 15 || wf.reads != 1 {
		t.Fatalf("wait %v after %d reads, want the kept answer", got, wf.reads)
	}
	clock = clock.Add(runnerWaitEvery)
	wf.err = errors.New("down")
	if got := read(); got != 15 || wf.reads != 2 {
		t.Fatalf("wait %v after %d reads, want the last answer kept through a failed read", got, wf.reads)
	}
	clock = clock.Add(pace.RunnerWaitWindow)
	if got := read(); got != -1 {
		t.Fatalf("wait %v, want unknown once the last answer is older than the window", got)
	}
}

// The kinds of runner nothing serves come from the same read of the job
// times as the wait, and nothing is read for them.
func TestRunnerBlockedFromTheSameRead(t *testing.T) {
	ctx := context.Background()
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	wf := &waitFake{fake: baseFake(), jobs: []pace.JobWait{
		{Created: ago(50), Kind: "self-hosted,gpu"}, {Created: ago(45), Kind: "self-hosted,gpu"}, {Created: ago(40), Kind: "self-hosted,gpu"},
		{Created: ago(20), Started: ago(19), Kind: "ubuntu-latest"}}}
	r := newRouter(t, wf.fake)
	r.Src = wf
	if got := r.RunnerBlocked("acme/app", now); got != nil {
		t.Fatalf("before any read: %v", got)
	}
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	reads := wf.reads
	got := r.RunnerBlocked("acme/app", now)
	if len(got) != 1 || got[0].Kind != "self-hosted,gpu" || got[0].Jobs != 3 {
		t.Fatalf("blocked = %v", got)
	}
	if wf.reads != reads {
		t.Fatal("RunnerBlocked read the host")
	}
	if got := r.RunnerBlocked("acme/app", now.Add(pace.RunnerWaitWindow)); got != nil {
		t.Fatalf("an old read still says %v", got)
	}
}
