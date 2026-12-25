package web

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"
)

// fakeDeployPace is a deployPacer on a fake clock: after queues what it is
// asked to run, advance runs what has come due; run counts the reads.
type fakeDeployPace struct {
	mu    sync.Mutex
	now   time.Time
	queue []fakeAfter
	reads map[string]int
	p     *deployPacer
}

type fakeAfter struct {
	at time.Time
	f  func()
}

func newFakeDeployPace() *fakeDeployPace {
	f := &fakeDeployPace{now: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC), reads: map[string]int{}}
	f.p = &deployPacer{
		now: func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now },
		after: func(d time.Duration, fn func()) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.queue = append(f.queue, fakeAfter{f.now.Add(d), fn})
		},
		run: func(repo string) { f.mu.Lock(); f.reads[repo]++; f.mu.Unlock() },
	}
	return f
}

// advance moves the clock by d, running what comes due on the way.
func (f *fakeDeployPace) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	var due []func()
	rest := f.queue[:0]
	for _, q := range f.queue {
		if !q.at.After(f.now) {
			due = append(due, q.f)
		} else {
			rest = append(rest, q)
		}
	}
	f.queue = rest
	f.mu.Unlock()
	for _, fn := range due {
		fn()
	}
}

// #3570: three events in a minute make one check, within a minute; only a
// push to the default branch or a finished run on it asks for one.
func TestDeployEventsOneCheckPerBurst(t *testing.T) {
	t.Parallel()
	f := newFakeDeployPace()
	s := &Server{}
	s.per.deployPacer.set(f.p)

	s.noteDeployEvent("pull_request", "opened", "acme/app", "main", "", nil)
	s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/feature", nil)
	s.noteDeployEvent("workflow_run", "requested", "acme/app", "main", "", &checkEvent{HeadBranch: "main"})
	s.noteDeployEvent("workflow_run", "completed", "acme/app", "main", "", &checkEvent{HeadBranch: "feature"})
	f.advance(time.Minute)
	if f.reads["acme/app"] != 0 {
		t.Fatalf("a read for events that say nothing about main: %v", f.reads)
	}

	s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
	f.advance(10 * time.Second)
	s.noteDeployEvent("workflow_run", "completed", "acme/app", "main", "", &checkEvent{HeadBranch: "main"})
	f.advance(10 * time.Second)
	s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
	f.advance(time.Minute)
	if f.reads["acme/app"] != 1 {
		t.Fatalf("three events in a minute made %d checks, want 1", f.reads["acme/app"])
	}
	// A later burst is a new check.
	s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
	f.advance(time.Minute)
	if f.reads["acme/app"] != 2 {
		t.Fatalf("a later push made %d checks in all, want 2", f.reads["acme/app"])
	}
	// A server whose loop isn't running ignores events.
	(&Server{}).noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
}

func TestDeployBackstopEvery(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		idle    time.Duration
		due     bool
		every   time.Duration
		stopped bool
	}{
		{0, false, deployEvery, false},
		{9 * time.Minute, false, deployEvery, false},
		{3 * time.Hour, true, deployEvery, false}, // a deploy due keeps it busy
		{11 * time.Minute, false, 30 * time.Minute, false},
		{time.Hour, false, time.Hour, false},
		{5 * time.Hour, false, time.Hour, false},
		{6 * time.Hour, false, 3 * time.Hour, false},
		{7*24*time.Hour - time.Minute, false, 3 * time.Hour, false},
		{7 * 24 * time.Hour, false, 0, true},
		{7 * 24 * time.Hour, true, 0, true},
	} {
		every, stopped := deployBackstopEvery(c.idle, c.due)
		if every != c.every || stopped != c.stopped {
			t.Errorf("idle %v due %v: %v stopped %v, want %v stopped %v", c.idle, c.due, every, stopped, c.every, c.stopped)
		}
	}
}

// headCounts counts the default-branch head reads (the call every deploy
// check starts with) per repository.
type headCounts struct {
	deployFiles
	n map[string]int
}

func (h *headCounts) DefaultHead(ctx context.Context, owner, name string) (string, string, error) {
	h.mu.Lock()
	h.n[owner+"/"+name]++
	h.mu.Unlock()
	return h.deployFiles.DefaultHead(ctx, owner, name)
}

// #3585: events for 50 repositories in one burst never run more than
// deployReadsInFlight reads at once, every repository is still read once, and
// the debounce gets its jitter.
func TestDeployEventsCapReadsInFlight(t *testing.T) {
	t.Parallel()
	f := newFakeDeployPace()
	var jittered []time.Duration
	f.p.jitter = func(max time.Duration) time.Duration { jittered = append(jittered, max); return max / 2 }
	var mu sync.Mutex
	cur, peak, total := 0, 0, 0
	release := make(chan struct{})
	f.p.run = func(string) {
		mu.Lock()
		cur++
		total++
		peak = max(peak, cur)
		mu.Unlock()
		<-release
		mu.Lock()
		cur--
		mu.Unlock()
	}
	const repos = 50
	for i := 0; i < repos; i++ {
		name := fmt.Sprintf("acme/app%d", i)
		f.p.event(name, true)
		f.p.event(name, true) // the same burst: still one read
	}
	if len(jittered) != repos || jittered[0] != deployJitter {
		t.Fatalf("jitter asked %d times, first %v", len(jittered), jittered[:1])
	}
	f.mu.Lock()
	early := f.queue[0].at.Sub(f.now)
	due := f.queue
	f.queue = nil
	f.mu.Unlock()
	if early != deployDebounce+deployJitter/2 {
		t.Fatalf("check set for %v", early)
	}
	var wg sync.WaitGroup
	for _, q := range due {
		wg.Add(1)
		go func() { defer wg.Done(); q.f() }()
	}
	// Let reads run one at a time until all are done; the peak is checked after.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for finished := false; !finished; {
		select {
		case release <- struct{}{}:
		case <-done:
			finished = true
		}
	}
	if peak > deployReadsInFlight || peak == 0 || total != repos {
		t.Fatalf("peak %d reads at once (cap %d), %d reads for %d repositories", peak, deployReadsInFlight, total, repos)
	}
}
