package setupcheck

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// fakeHost lists repos and fills facts; a repo in fail gives an error and
// no facts. It records the order of reads, how many ran at once at most,
// and checks that one repository is never read twice at once.
type fakeHost struct {
	mu       sync.Mutex
	repos    []string
	fail     map[string]bool
	reads    []string
	inFlight map[string]bool
	running  int // reads in flight now
	most     int // most reads in flight at once
	overlap  bool
	hold     chan struct{}     // when set, Read waits for it (or ctx)
	onRepos  func()            // when set, called on each listing
	onRead   func(repo string) // when set, called in each read (one at a time)
	open     map[string]int    // open security alerts by repository
	off      map[string]bool   // repositories whose alerts are off
}

func (h *fakeHost) Name() string { return "GitHub" }

func (h *fakeHost) Repos(context.Context) ([]string, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.onRepos != nil {
		h.onRepos()
	}
	return append([]string(nil), h.repos...), nil
}

// inFlightNow says how many reads are in flight.
func (h *fakeHost) inFlightNow() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.running
}

func (h *fakeHost) Read(ctx context.Context, repo string, f *Facts) error {
	h.mu.Lock()
	if h.inFlight == nil {
		h.inFlight = map[string]bool{}
	}
	if h.inFlight[repo] {
		h.overlap = true
	}
	h.inFlight[repo] = true
	h.running++
	h.most = max(h.most, h.running)
	h.reads = append(h.reads, repo)
	fail, hold, onRead := h.fail[repo], h.hold, h.onRead
	open, off := h.open[repo], h.off[repo]
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.inFlight[repo] = false
		h.running--
		h.mu.Unlock()
	}()
	if hold != nil {
		select {
		case <-hold:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if onRead != nil {
		onRead(repo)
	}
	if fail {
		return errors.New("GitHub answered 502")
	}
	f.Installed, f.CanPostCheck = Yes, Yes
	f.Pulls, f.PullsRead = tenPulls("test"), true
	f.Alerts, f.OpenAlerts = Yes, open
	if off {
		f.Alerts = No
	}
	f.LabelExists, f.Labelled = Yes, Count(2)
	f.FailedToday = Count(0)
	f.Require = Required
	return nil
}

type fakeSettings struct{}

func (fakeSettings) For(string) (string, string) { return "agent-ready", "Mergepace" }
func (fakeSettings) CheckPosted(string) Check    { return NotRead }
func (fakeSettings) Database() Database          { return DatabaseOK }

// noStart makes r's first round start at once (unless a test set Start).
func noStart(r *Runner) {
	if r.Start == nil {
		r.Start = func(time.Duration) time.Duration { return 0 }
	}
}

var runAt = time.Date(2026, 11, 1, 15, 0, 0, 0, time.UTC)

// runRounds runs r until it has waited n times, and returns the waits.
// Each wait is passed to the optional onWait first.
func runRounds(t *testing.T, r *Runner, n int, onWait ...func(time.Duration)) []time.Duration {
	t.Helper()
	noStart(r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var waits []time.Duration
	var wmu sync.Mutex // a repository waiting for its saved check to age waits concurrently
	r.After = func(d time.Duration) <-chan time.Time {
		wmu.Lock()
		defer wmu.Unlock()
		waits = append(waits, d)
		for _, f := range onWait {
			f(d)
		}
		if len(waits) >= n {
			cancel()
			return make(chan time.Time) // never: Run ends on ctx
		}
		ch := make(chan time.Time, 1)
		ch <- runAt
		return ch
	}
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Run didn't stop")
	}
	wmu.Lock()
	defer wmu.Unlock()
	return waits
}

// fakeClock is a clock that only moves when a read moves it (Advance), so
// a check's time is what its read says, and the waits Run asks for show
// how it spreads the starts. It cuts each round's waits apart (on each
// listing) and stops Run after stopAfter rounds.
type fakeClock struct {
	mu        sync.Mutex
	now       time.Time
	waits     []time.Duration
	marks     []int // index in waits where each round starts
	stopAfter int
	cancel    func()
	stopped   bool
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = append(c.waits, d)
	if c.stopped {
		return make(chan time.Time) // never: Run ends on ctx
	}
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

// listed marks a new round, and stops Run once stopAfter rounds are done.
func (c *fakeClock) listed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.marks = append(c.marks, len(c.waits))
	if len(c.marks) > c.stopAfter && !c.stopped {
		c.stopped = true
		c.cancel()
	}
}

// round returns round i's waits (from 0).
func (c *fakeClock) round(i int) []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.waits[c.marks[i]:c.marks[i+1]]...)
}

// startFor starts r running for rounds rounds on c, and returns what waits
// for Run to stop (and fails if it doesn't).
func startFor(t *testing.T, r *Runner, h *fakeHost, c *fakeClock, rounds int) (wait func()) {
	t.Helper()
	noStart(r)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c.stopAfter, c.cancel = rounds, cancel
	r.Now, r.After = c.Now, c.After
	h.onRepos = c.listed
	done := make(chan struct{})
	go func() { r.Run(ctx); close(done) }()
	return func() {
		t.Helper()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("Run didn't stop")
		}
	}
}

// runFor runs r for rounds rounds on c, and fails if Run doesn't stop.
func runFor(t *testing.T, r *Runner, h *fakeHost, c *fakeClock, rounds int) {
	t.Helper()
	startFor(t, r, h, c, rounds)()
}

// logBuffer collects log lines from any goroutine.
type logBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *logBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *logBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func (b *logBuffer) logger() *slog.Logger {
	return slog.New(slog.NewTextHandler(b, nil))
}

// manualClock moves only when Advance says so.
type manualClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *manualClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *manualClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// readCount is how many reads have started.
func (h *fakeHost) readCount() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.reads)
}

// waitUntil lets every goroutine in the test's synctest bubble settle, then
// checks cond: what it waits for has happened by then, or never will.
func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	synctest.Wait()
	if !cond() {
		t.Fatalf("never happened: %s", what)
	}
}

// gate is an After whose waits end when the test lets them.
type gate struct {
	mu    sync.Mutex
	waits []time.Duration
	chans []chan time.Time
}

func (g *gate) After(d time.Duration) <-chan time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	ch := make(chan time.Time, 1)
	g.waits = append(g.waits, d)
	g.chans = append(g.chans, ch)
	return ch
}

func (g *gate) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.waits)
}

// release ends every wait started so far.
func (g *gate) release() {
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, ch := range g.chans {
		ch <- time.Time{}
	}
	g.chans = nil
}
