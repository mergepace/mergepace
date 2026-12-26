package slowpage

import (
	"context"
	"sync"
	"time"
)

// Waits (#1405): a slow answer says what it waited for. The handler puts a
// Waits in the request's context; the code host client and the database
// driver's tracer call Begin around each call, and the "slow page" line
// reports the totals. Nothing is called or queried for this: Begin only
// notes when a call started and ended. With no Waits in the context (a
// background job, a test) Begin does nothing.

// Kind is what an answer waited for.
type Kind int

const (
	// CodeHost is a call to the git host's API.
	CodeHost Kind = iota
	// Database is a query to the database.
	Database
	kinds
)

// Waits counts one answer's waiting. Calls that run side by side are
// counted once in the time: the time is how long at least one call of the
// kind was open, so it is never more than the answer took. Safe for
// concurrent use.
type Waits struct {
	now  func() time.Time
	mu   sync.Mutex
	done bool
	by   [kinds]waitKind
	// slowest is the longest single code host call, by endpoint pattern.
	slowest     string
	slowestTook time.Duration
}

type waitKind struct {
	calls int
	open  int           // calls begun and not ended
	since time.Time     // when open went from 0 to 1
	total time.Duration // closed stretches with at least one call open
}

type waitsKey struct{}

// NewWaits makes a Waits on the clock now gives.
func NewWaits(now func() time.Time) *Waits { return &Waits{now: now} }

// With returns ctx carrying w.
func With(ctx context.Context, w *Waits) context.Context {
	return context.WithValue(ctx, waitsKey{}, w)
}

// Begin notes the start of a call of kind k and returns the function that
// notes its end. label names the call by its endpoint pattern (never a
// repository, person or address); only the code host's is kept, for the
// slowest call. Call end once: a second call does nothing.
func Begin(ctx context.Context, k Kind, label string) (end func()) {
	w, _ := ctx.Value(waitsKey{}).(*Waits)
	if w == nil || k < 0 || k >= kinds {
		return func() {}
	}
	start := w.now()
	w.mu.Lock()
	if w.done {
		w.mu.Unlock()
		return func() {}
	}
	e := &w.by[k]
	e.calls++
	if e.open == 0 {
		e.since = start
	}
	e.open++
	w.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			now := w.now()
			w.mu.Lock()
			defer w.mu.Unlock()
			e.open--
			if e.open == 0 {
				e.total += now.Sub(e.since)
			}
			if k == CodeHost && label != "" && (w.slowest == "" || now.Sub(start) > w.slowestTook) {
				w.slowest, w.slowestTook = label, now.Sub(start)
			}
		})
	}
}

// Totals is what an answer waited for.
type Totals struct {
	CodeHostCalls int
	CodeHost      time.Duration
	DBQueries     int
	DB            time.Duration
	Slowest       string // the slowest code host call's endpoint pattern
	SlowestTook   time.Duration
}

// finish closes the count at the end of the answer: none begins after.
func (w *Waits) finish(took time.Duration) Totals {
	w.mu.Lock()
	w.done = true
	w.mu.Unlock()
	return w.Totals(took)
}

// Totals is what was waited for so far: calls still open count until now.
// Each time is at most took.
func (w *Waits) Totals(took time.Duration) Totals {
	now := w.now()
	w.mu.Lock()
	defer w.mu.Unlock()
	sum := func(k Kind) (int, time.Duration) {
		e := w.by[k]
		d := e.total
		if e.open > 0 {
			d += now.Sub(e.since)
		}
		return e.calls, min(d, took)
	}
	var t Totals
	t.CodeHostCalls, t.CodeHost = sum(CodeHost)
	t.DBQueries, t.DB = sum(Database)
	t.Slowest, t.SlowestTook = w.slowest, min(w.slowestTook, took)
	return t
}
