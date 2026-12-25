package route

import (
	"context"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/pace"
)

// RunnerWaiter is the optional part of a Source that tells how long CI jobs
// wait for a runner: the queued and started times of the jobs of the runs
// created since a time (a job still queued has a zero Started). The CI
// adapter method of the launch design ("From 1 agent to 1,000 or more",
// step 3). A Source without it, or one that can't read the times, leaves the
// wait unknown, and today's behaviour applies.
type RunnerWaiter interface {
	RunnerWaits(ctx context.Context, owner, name string, since time.Time) ([]pace.JobWait, error)
}

const (
	// runnerWaitEvery is how long one read of the job times is reused:
	// without workflow job events the read costs a call for each of the
	// newest runs (the GitHub client then reads them at most every 10
	// minutes, #3500), so it is spread over time instead of repeating
	// with every snapshot.
	runnerWaitEvery = 5 * time.Minute
	// maxWaitsKept caps the repositories whose last wait a Router remembers.
	maxWaitsKept = 500
)

// waitRead is one repository's runner wait as last read.
type waitRead struct {
	at   time.Time
	wait time.Duration
	ok   bool
	// blocked are the kinds of runner nothing serves, from the same jobs.
	blocked []pace.Blocked
}

// waitsLocked is the runner-wait cache, made on first use; when full it
// gives up the busiest organization's oldest read, never another's (#3508).
// The caller holds r.mu.
func (r *Router) waitsLocked() *listcache.LRU[string, waitRead] {
	if r.waits == nil {
		r.waits = listcache.NewLRU[string, waitRead](maxWaitsKept, maxWaitsKept, repoOwner)
	}
	return r.waits
}

// runnerWait is repo's median wait for a CI runner over the last 30
// minutes, and whether it is known. A read that fails keeps the last answer
// until it is older than the window, and is then unknown (fail open: today's
// behaviour). Reads are reused for runnerWaitEvery.
func (r *Router) runnerWait(ctx context.Context, repo string, now time.Time) (time.Duration, bool) {
	rw, ok := r.SrcOf(repo).(RunnerWaiter)
	if !ok {
		return 0, false
	}
	key := strings.ToLower(repo)
	r.mu.Lock()
	waits := r.waitsLocked()
	r.mu.Unlock()
	last, have := waits.Get(key)
	if have && now.Sub(last.at) < runnerWaitEvery {
		return last.wait, last.ok
	}
	owner, name, _ := strings.Cut(repo, "/")
	jobs, err := rw.RunnerWaits(ctx, owner, name, now.Add(-pace.RunnerWaitWindow))
	if err != nil {
		if have && now.Sub(last.at) < pace.RunnerWaitWindow {
			return last.wait, last.ok
		}
		return 0, false
	}
	wait, known := pace.RunnerWaitOf(jobs, now)
	waits.Put(key, waitRead{at: now, wait: wait, ok: known, blocked: pace.BlockedKinds(jobs, now)})
	return wait, known
}

// RunnerBlocked is the kinds of runner nothing serves in repo, from the last
// read of the job times that the runner wait already makes: it reads nothing
// itself, so a page can ask at any time. A read older than the wait window
// (or none) says nothing.
func (r *Router) RunnerBlocked(repo string, now time.Time) []pace.Blocked {
	r.mu.Lock()
	waits := r.waitsLocked()
	r.mu.Unlock()
	last, have := waits.Get(strings.ToLower(repo))
	if !have || now.Sub(last.at) >= pace.RunnerWaitWindow {
		return nil
	}
	return last.blocked
}

// runnerWaitMinutes is the snapshot's runner wait in minutes; 0 when it
// isn't known.
func (s *snapshot) runnerWaitMinutes() float64 {
	if s == nil || !s.runnerWaitKnown {
		return 0
	}
	return s.runnerWait.Minutes()
}
