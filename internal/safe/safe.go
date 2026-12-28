// Package safe keeps one bad value from taking the whole server down: it runs
// a step of a background loop (or a goroutine's work) so that a panic is
// logged with its stack, counted, and the loop goes on
// with its next step after a short wait.
package safe

import (
	"context"
	"fmt"
	"log/slog"
	"runtime/debug"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// FirstWait is the wait after a step's first panic; each panic in a row
	// doubles it, up to MaxWait. A step that works resets it.
	FirstWait = time.Second
	// MaxWait is the longest wait between steps of a loop that keeps panicking.
	MaxWait = time.Minute
	// Window is how far back Failures counts.
	Window = time.Hour
	// keepMax caps the remembered panic times, so memory stays bounded.
	keepMax = 1000
)

type panicAt struct {
	at   time.Time
	name string
}

// JobFailure is how many times one job panicked in the last Window.
type JobFailure struct {
	Name  string
	Count int
}

// Guard runs steps and remembers how often they panicked. The zero value is
// ready to use; the package-level functions use Default.
type Guard struct {
	// Log gets one error per panic, with the stack. Nil uses slog.Default.
	Log *slog.Logger
	// Now and Sleep are for tests.
	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration)

	logSet atomic.Pointer[slog.Logger] // set by SetLog, safe while steps run
	noWait atomic.Bool                 // set by Fresh: the waits take no time

	mu    sync.Mutex
	times []panicAt            // panics, oldest first, newest keepMax
	row   map[string]int       // panics in a row, per loop name
	last  map[string]time.Time // last panic per name
}

// Default is the guard the server uses.
var Default = &Guard{}

// Step runs fn. If it panics, the panic is logged with its stack, counted and
// recorded, Step waits (a second, doubling for each panic in a row of the
// same name, up to a minute; shorter if ctx ends) and reports true. A step
// that works resets the name's wait. Nothing is left locked by Step itself;
// fn must release its own locks with defer.
func (g *Guard) Step(ctx context.Context, name string, fn func()) (panicked bool) {
	if !g.run(name, fn) {
		g.mu.Lock()
		delete(g.row, name)
		g.mu.Unlock()
		return false
	}
	g.sleep(ctx, g.wait(name))
	return true
}

// Do runs fn with the panic handling of Step, without the wait, and reports
// whether it panicked: for one read or call whose caller must hear that it
// failed.
func (g *Guard) Do(name string, fn func()) (panicked bool) {
	return g.run(name, fn)
}

// Go runs fn in a new goroutine with the panic handling of Step (without the
// wait, since nothing loops).
func (g *Guard) Go(name string, fn func()) {
	go g.run(name, fn)
}

// Restart runs fn until ctx ends, running it again, after Step's wait, each
// time it panics. It's for a loop whose steps can't be wrapped one by one.
// A return from fn ends Restart.
func (g *Guard) Restart(ctx context.Context, name string, fn func(context.Context)) {
	for ctx.Err() == nil {
		if !g.run(name, func() { fn(ctx) }) {
			return
		}
		g.sleep(ctx, g.wait(name))
	}
}

// Failures is how many panics were caught in the last Window.
func (g *Guard) Failures() int {
	n := 0
	for _, j := range g.Jobs() {
		n += j.Count
	}
	return n
}

// Jobs is the panics caught in the last Window, counted per job name, the
// most frequent first (ties by name).
func (g *Guard) Jobs() []JobFailure {
	g.mu.Lock()
	defer g.mu.Unlock()
	cut := g.now().Add(-Window)
	count := map[string]int{}
	for _, p := range g.times {
		if p.at.After(cut) {
			count[p.name]++
		}
	}
	out := make([]JobFailure, 0, len(count))
	for name, n := range count {
		out = append(out, JobFailure{name, n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Name < out[j].Name
	})
	return out
}

func (g *Guard) run(name string, fn func()) (panicked bool) {
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		panicked = true
		stack := debug.Stack()
		g.note(name)
		g.log().Error("background job panicked; going on with the next step",
			"job", name, "panic", fmt.Sprint(v), "stack", string(stack))
	}()
	fn()
	return false
}

func (g *Guard) note(name string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.now()
	if g.row == nil {
		g.row, g.last = map[string]int{}, map[string]time.Time{}
	}
	g.row[name]++
	g.last[name] = now
	g.times = append(g.times, panicAt{now, name})
	if len(g.times) > keepMax {
		g.times = append(g.times[:0], g.times[len(g.times)-keepMax:]...)
	}
}

// wait is how long to wait before name's next step.
func (g *Guard) wait(name string) time.Duration {
	g.mu.Lock()
	defer g.mu.Unlock()
	d := FirstWait
	for i := 1; i < g.row[name] && d < MaxWait; i++ {
		d *= 2
	}
	return min(d, MaxWait)
}

func (g *Guard) sleep(ctx context.Context, d time.Duration) {
	if g.noWait.Load() {
		return
	}
	if g.Sleep != nil {
		g.Sleep(ctx, d)
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
	case <-ctx.Done():
	}
}

func (g *Guard) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

// Fresh makes g forget every panic, and its waits take no time, until back
// runs and gives it what it had. It is for a test that reads Default's
// failures: unlike replacing Default, it is safe while another test's steps
// still run on it.
func (g *Guard) Fresh() (back func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	times, row, last, noWait := g.times, g.row, g.last, g.noWait.Swap(true)
	g.times, g.row, g.last = nil, nil, nil
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.times, g.row, g.last = times, row, last
		g.noWait.Store(noWait)
	}
}

// SetLog replaces Log. Unlike writing Log, it is safe while steps run or
// while another server in the same process sets its own.
func (g *Guard) SetLog(l *slog.Logger) { g.logSet.Store(l) }

func (g *Guard) log() *slog.Logger {
	if l := g.logSet.Load(); l != nil {
		return l
	}
	if g.Log != nil {
		return g.Log
	}
	return slog.Default()
}

// Step runs fn on Default; see Guard.Step. After a panic it waits up to MaxWait
// before returning, so callers that hold a slot keep it for that time.
func Step(ctx context.Context, name string, fn func()) bool { return Default.Step(ctx, name, fn) }

// Do runs fn with Default, as Guard.Do does.
func Do(name string, fn func()) (panicked bool) { return Default.Do(name, fn) }

// Go runs fn in a goroutine on Default; see Guard.Go.
func Go(name string, fn func()) { Default.Go(name, fn) }

// Restart runs fn on Default; see Guard.Restart.
func Restart(ctx context.Context, name string, fn func(context.Context)) {
	Default.Restart(ctx, name, fn)
}

// Failures is Default's count of panics in the last hour.
func Failures() int { return Default.Failures() }

// Jobs is Default's panics in the last hour, per job; see Guard.Jobs.
func Jobs() []JobFailure { return Default.Jobs() }
