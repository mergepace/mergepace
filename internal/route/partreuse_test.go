package route

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/github"
)

// partCounts counts the git host reads of each snapshot part.
type partCounts struct {
	*fake
	cmu                         sync.Mutex
	repo, pulls, recent, queued int
	runs                        int
}

func (c *partCounts) bump(n *int) {
	c.cmu.Lock()
	*n++
	c.cmu.Unlock()
}

func (c *partCounts) DefaultBranch(ctx context.Context, o, n string) (string, error) {
	c.bump(&c.repo)
	return c.fake.DefaultBranch(ctx, o, n)
}
func (c *partCounts) OpenPulls(ctx context.Context, o, n string) ([]github.PullRequest, error) {
	c.bump(&c.pulls)
	return c.fake.OpenPulls(ctx, o, n)
}

func (f *partCounts) OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error) {
	return github.NeutralPulls(f.OpenPulls(ctx, owner, name))
}
func (c *partCounts) PullsActiveSince(ctx context.Context, o, n string, t time.Time) ([]github.PullRequest, error) {
	c.bump(&c.recent)
	return c.fake.PullsActiveSince(ctx, o, n, t)
}

func (f *partCounts) ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error) {
	return github.NeutralPulls(f.PullsActiveSince(ctx, owner, name, since))
}
func (c *partCounts) QueuedRuns(ctx context.Context, o, n string) (int, error) {
	c.bump(&c.queued)
	return c.fake.QueuedRuns(ctx, o, n)
}
func (c *partCounts) CIRuns(ctx context.Context, o, n, b string, k int) ([]codehost.Run, error) {
	c.bump(&c.runs)
	return c.fake.CIRuns(ctx, o, n, b, k)
}

// got is the reads since the last call, as repo, pulls, recent, queued, runs.
func (c *partCounts) got() [5]int {
	c.cmu.Lock()
	defer c.cmu.Unlock()
	g := [5]int{c.repo, c.pulls, c.recent, c.queued, c.runs}
	c.repo, c.pulls, c.recent, c.queued, c.runs = 0, 0, 0, 0, 0
	return g
}

func partRouter(t *testing.T) (*Router, *partCounts, func(time.Duration)) {
	t.Helper()
	pc := &partCounts{fake: baseFake()}
	r, move := reuseRouter(t, pc.fake)
	r.Src = pc
	return r, pc, move
}

func (r *Router) dispatchRun(t *testing.T) {
	t.Helper()
	dispatchStatus(t, r)
}

func carried(n int, at time.Time) *github.PullRequest {
	return &github.PullRequest{Number: n, State: "open", UpdatedAt: at, CreatedAt: at}
}

// Webhooks arriving: a dispatcher run reads only the parts they changed
// (#3811). A pull request carried by one is patched in, a workflow_run
// reads the CI queue and main's runs only.
func TestDispatchReadsOnlyChangedParts(t *testing.T) {
	t.Parallel()
	r, pc, move := partRouter(t)
	r.dispatchRun(t)
	if g := pc.got(); g != [5]int{1, 1, 1, 1, 1} {
		t.Fatalf("first read = %v, want every part once", g)
	}
	move(2 * time.Minute)
	r.Changed("acme/app", Change{Pull: neutralOf(*carried(8, now.Add(2*time.Minute)))})
	move(15 * time.Second)
	r.dispatchRun(t)
	if g := pc.got(); g != [5]int{} {
		t.Errorf("pull_request change: reads = %v, want none (patched in)", g)
	}
	pulls, err := r.OpenPulls(Dispatch(context.Background()), "acme/app")
	if err != nil || len(pulls) != 2 {
		t.Errorf("open = %v, %v, want the carried pull request in", pulls, err)
	}
	move(time.Minute)
	r.Changed("acme/app", Change{Queue: true, Main: true})
	move(15 * time.Second)
	r.dispatchRun(t)
	if g := pc.got(); g != [5]int{0, 0, 0, 1, 1} {
		t.Errorf("workflow_run change: reads = %v, want the queue and main's runs only", g)
	}
}

// An unchanged part is read again once it is 10 minutes old, while
// changes keep arriving.
func TestDispatchRereadsAtBackstopAge(t *testing.T) {
	t.Parallel()
	r, pc, move := partRouter(t)
	r.dispatchRun(t)
	pc.got()
	for range 4 { // a change every 2 minutes: 8 minutes
		move(2 * time.Minute)
		r.Changed("acme/app", Change{Queue: true})
		r.dispatchRun(t)
	}
	if g := pc.got(); g[0]+g[1]+g[2]+g[4] != 0 {
		t.Errorf("within 10 minutes: reads = %v, want the queue only", g)
	}
	move(2*time.Minute + time.Second) // the first read is now over 10 minutes old
	r.Changed("acme/app", Change{Queue: true})
	r.dispatchRun(t)
	if g := pc.got(); g != [5]int{1, 1, 1, 1, 1} {
		t.Errorf("reads = %v, want every part once", g)
	}
}

// With no change for 15 minutes, parts older than CacheFor are read as
// before; the next change brings the longer reuse back.
func TestDispatchFailsSafeWithoutWebhooks(t *testing.T) {
	t.Parallel()
	r, pc, move := partRouter(t)
	r.Changed("acme/app", Change{Queue: true})
	r.dispatchRun(t)
	pc.got()
	move(16 * time.Minute)
	r.dispatchRun(t)
	if g := pc.got(); g != [5]int{1, 1, 1, 1, 1} {
		t.Errorf("silent webhooks: reads = %v, want every part", g)
	}
	move(2 * time.Minute)
	r.Changed("acme/app", Change{Queue: true})
	r.dispatchRun(t)
	if g := pc.got(); g != [5]int{0, 0, 0, 1, 0} {
		t.Errorf("after a change: reads = %v, want the queue only", g)
	}
}

// A decision keeps CacheFor, also while a dispatcher read with the longer
// reuse is in flight.
func TestDecisionKeepsCacheForDuringDispatchRead(t *testing.T) {
	t.Parallel()
	r, pc, move := partRouter(t)
	r.Changed("acme/app", Change{Queue: true})
	r.dispatchRun(t)
	pc.got()
	move(2 * time.Minute)
	r.Changed("acme/app", Change{Queue: true})
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	pc.fake.mu.Lock()
	pc.fake.during = nil
	pc.fake.mu.Unlock()
	r.Src = &gateQueue{partCounts: pc, started: started, release: release, once: &once}
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.dispatchRun(t)
	}()
	<-started // the dispatcher's read is in flight
	if _, err := r.Next(context.Background(), "acme/app", "octo/builder-1"); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-done
	g := pc.got()
	if g[0] != 1 || g[1] != 1 || g[2] != 1 {
		t.Errorf("decision reads = %v, want info, pulls and recent read again (older than CacheFor)", g)
	}
}

// gateQueue holds the first QueuedRuns call until released.
type gateQueue struct {
	*partCounts
	started, release chan struct{}
	once             *sync.Once
}

func (g *gateQueue) QueuedRuns(ctx context.Context, o, n string) (int, error) {
	first := false
	g.once.Do(func() { first = true })
	if first {
		close(g.started)
		<-g.release
	}
	return g.partCounts.QueuedRuns(ctx, o, n)
}

// Invalidate (a released claim, a saved setting) still makes the next
// dispatcher run read every part.
func TestInvalidateStillReadsEveryPart(t *testing.T) {
	t.Parallel()
	r, pc, move := partRouter(t)
	r.Changed("acme/app", Change{Queue: true})
	r.dispatchRun(t)
	pc.got()
	move(2 * time.Minute)
	r.Invalidate("acme/app")
	r.dispatchRun(t)
	if g := pc.got(); g != [5]int{1, 1, 1, 1, 1} {
		t.Errorf("after Invalidate: reads = %v, want every part", g)
	}
}

// Counted calls in an hour of events: 10 pushes (a main run and the queue
// change) and 30 workflow_run events, a dispatcher run after each burst.
func TestDispatchCallsPerHour(t *testing.T) {
	t.Parallel()
	r, pc, move := partRouter(t)
	r.dispatchRun(t)
	pc.got()
	total := 0
	for i := range 40 {
		move(90 * time.Second)
		if i%4 == 0 {
			r.Changed("acme/app", Change{Queue: true, Main: true}) // a push
		} else {
			r.Changed("acme/app", Change{Queue: true}) // a workflow_run
		}
		r.dispatchRun(t)
		g := pc.got()
		for _, n := range g {
			total += n
		}
	}
	t.Logf("40 events in an hour: %d counted calls", total)
	if total > 40*2+3*5 { // a change's own parts, plus a full re-read every 10 minutes
		t.Errorf("%d calls, want at most %d", total, 40*2+3*5)
	}
}
