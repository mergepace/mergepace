// Package jobwatch notices a background job that stopped running. Each job
// that is expected says how often it runs (Expect) and when it finishes
// (Done); Late names the ones that have not finished for too long. It has no
// clock, no timers, no logging and no server in it: the caller passes the
// time and decides what to do with the answer.
package jobwatch

import (
	"slices"
	"sync"
	"time"
)

const (
	// Factor is how many times its pace a job may go without finishing
	// before it is late.
	Factor = 3
	// MinLate is the least a job may go without finishing before it is
	// late, however fast its pace: a quick job that is slow once is not
	// a problem.
	MinLate = 30 * time.Minute
)

// Late is one job that has not finished for too long.
type Late struct {
	Name string
	// Since is when it last finished, or, when it never has, when it
	// began to be expected.
	Since time.Time
	// Quiet is how long that is, at the time asked.
	Quiet time.Duration
}

type entry struct {
	every time.Duration
	since time.Time // when it began to be expected
	done  time.Time // the last finish, zero when none
}

// Watch holds the expected jobs. The zero value is not ready: use New. It
// is safe for use by several goroutines.
type Watch struct {
	mu   sync.Mutex
	jobs map[string]*entry
}

// New makes an empty Watch.
func New() *Watch { return &Watch{jobs: map[string]*entry{}} }

// Expect says that name should finish about every every, counting from now.
// Calling it again changes the pace and keeps the last finish. A name
// without a pace (every of zero or less) isn't expected: it is dropped.
func (w *Watch) Expect(name string, every time.Duration, now time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if every <= 0 {
		delete(w.jobs, name)
		return
	}
	if e, ok := w.jobs[name]; ok {
		e.every = every
		return
	}
	w.jobs[name] = &entry{every: every, since: now}
}

// Done notes that name finished at at, whether or not it had anything to
// do. A finish before the one already known, or of a job nobody expects, is
// ignored.
func (w *Watch) Done(name string, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if e, ok := w.jobs[name]; ok && at.After(e.done) {
		e.done = at
	}
}

// Names lists the expected jobs, in order.
func (w *Watch) Names() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]string, 0, len(w.jobs))
	for n := range w.jobs {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// Late lists, in order of name, the expected jobs that have not finished
// for Factor times their pace and at least MinLate, as of now.
func (w *Watch) Late(now time.Time) []Late {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []Late
	for name, e := range w.jobs {
		since := e.since
		if e.done.After(since) {
			since = e.done
		}
		limit := max(Factor*e.every, MinLate)
		if quiet := now.Sub(since); quiet >= limit {
			out = append(out, Late{Name: name, Since: since, Quiet: quiet})
		}
	}
	slices.SortFunc(out, func(a, b Late) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	return out
}
