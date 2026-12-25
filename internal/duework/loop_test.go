package duework

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/store"
)

// memStore is a Store in memory, shared by the copies of a test.
type memStore struct {
	mu    sync.Mutex
	pairs map[[2]string]*store.DuePair
	down  bool
	reads int
}

func newMemStore() *memStore { return &memStore{pairs: map[[2]string]*store.DuePair{}} }

var errDown = errors.New("database down")

func (m *memStore) SyncDueWork(_ context.Context, job string, repos []string, now time.Time) (added, dropped int64, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.down {
		return 0, 0, errDown
	}
	for _, r := range repos {
		if k := [2]string{job, r}; m.pairs[k] == nil {
			m.pairs[k] = &store.DuePair{Job: job, Repo: r, Next: now}
			added++
		}
	}
	for k := range m.pairs {
		if k[0] == job && !slices.Contains(repos, k[1]) {
			delete(m.pairs, k)
			dropped++
		}
	}
	return added, dropped, nil
}

func (m *memStore) WakeDueWork(_ context.Context, job, repo string, at time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if p := m.pairs[[2]string{job, repo}]; p != nil && (p.Next.IsZero() || at.Before(p.Next)) {
		p.Next = at
	}
	return nil
}

func (m *memStore) DueWork(_ context.Context, jobs []string, now time.Time, n int) (out []store.DuePair, err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reads++
	if m.down {
		return nil, errDown
	}
	for _, p := range m.pairs {
		if slices.Contains(jobs, p.Job) && m.free(p, now) {
			out = append(out, *p)
		}
	}
	slices.SortFunc(out, func(a, b store.DuePair) int { return a.Next.Compare(b.Next) })
	return out[:min(n, len(out))], nil
}

func (m *memStore) free(p *store.DuePair, now time.Time) bool {
	return !p.Next.IsZero() && !p.Next.After(now) && !p.HeldUntil.After(now)
}

func (m *memStore) TakeDueWork(_ context.Context, job, repo, holder string, now, until time.Time) (bool, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pairs[[2]string{job, repo}]
	if p == nil || !m.free(p, now) {
		return false, 0, nil
	}
	p.Holder, p.HeldUntil, p.Next = holder, until, until
	return true, p.Failures, nil
}

func (m *memStore) DoneDueWork(_ context.Context, job, repo, holder string, ran, next time.Time, failures int) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.pairs[[2]string{job, repo}]
	if p == nil || p.Holder != holder {
		return false, nil
	}
	if failures == 0 && p.Next.Before(p.HeldUntil) && (next.IsZero() || p.Next.Before(next)) {
		next = p.Next // woken while it ran
	}
	p.LastRun, p.Next, p.Failures, p.Holder, p.HeldUntil = ran, next, failures, "", time.Time{}
	return true, nil
}

func loopCopy(t *testing.T, st Store, holder string, jobs ...Job) *Scheduler {
	t.Helper()
	s, err := New(st, Options{Holder: holder, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	for _, j := range jobs {
		register(t, s, j)
	}
	return s
}

// runLoop runs the copies' loops for d.
func runLoop(d time.Duration, copies ...*Scheduler) {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	var wg sync.WaitGroup
	for _, s := range copies {
		wg.Go(func() { s.Loop(ctx, 2, nil) })
	}
	wg.Wait()
}

// The loop runs a job marked Loop at its pace, one copy at a time, and
// leaves the other jobs alone.
func TestLoopRunsAtPaceOnOneCopy(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := newMemStore()
		var mu sync.Mutex
		runs, now, most, other := 0, 0, 0, 0
		job := Job{Name: "sweep", Loop: true, Run: func(_ context.Context, _ string, at time.Time) (time.Time, error) {
			mu.Lock()
			runs++
			now++
			most = max(most, now)
			mu.Unlock()
			time.Sleep(time.Minute)
			mu.Lock()
			now--
			mu.Unlock()
			return at.Add(10 * time.Minute), nil
		}}
		byHand := Job{Name: "by hand", Run: func(context.Context, string, time.Time) (time.Time, error) {
			other++
			return time.Time{}, nil
		}}
		runLoop(time.Hour, loopCopy(t, st, "a", job, byHand), loopCopy(t, st, "b", job, byHand))
		if runs < 5 || runs > 6 || most != 1 {
			t.Fatalf("%d runs in an hour, %d at once; want 5 or 6, one at a time", runs, most)
		}
		if other != 0 {
			t.Fatalf("a job not marked Loop ran %d times", other)
		}
	})
}

// A wake on this copy runs the job at once, not at the next look.
func TestLoopWokenEarly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var ran []time.Time
		s := loopCopy(t, newMemStore(), "a", Job{Name: "sweep", Loop: true, Run: func(_ context.Context, _ string, at time.Time) (time.Time, error) {
			ran = append(ran, at)
			return time.Time{}, nil // nothing due until it is woken
		}})
		start := time.Now()
		time.AfterFunc(20*time.Minute, func() {
			if err := s.Wake(context.Background(), "sweep", ""); err != nil {
				t.Error(err)
			}
		})
		runLoop(time.Hour, s)
		if len(ran) != 2 || ran[1].Sub(start) != 20*time.Minute {
			t.Fatalf("ran at %v, want a second run 20 minutes in", ran)
		}
	})
}

// A slow job takes one worker; the others still run on time.
func TestLoopSlowJobDoesNotBlock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		quick := 0
		s := loopCopy(t, newMemStore(), "a",
			Job{Name: "slow", Loop: true, Run: func(ctx context.Context, _ string, _ time.Time) (time.Time, error) {
				<-ctx.Done() // until its lease ends
				return time.Time{}, ctx.Err()
			}},
			Job{Name: "quick", Loop: true, Run: func(_ context.Context, _ string, at time.Time) (time.Time, error) {
				quick++
				return at.Add(30 * time.Second), nil
			}})
		runLoop(4*time.Minute, s)
		if quick < 5 {
			t.Fatalf("the quick job ran %d times in 4 minutes beside a slow one, want at least 5", quick)
		}
	})
}

// While the database can't be read the loop asks less and less often, and
// goes on by itself once it answers.
func TestLoopBacksOffAndRecovers(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		st := newMemStore()
		st.down = true
		runs := 0
		s := loopCopy(t, st, "a", Job{Name: "sweep", Loop: true, Run: func(_ context.Context, _ string, at time.Time) (time.Time, error) {
			runs++
			return at.Add(time.Hour), nil
		}})
		time.AfterFunc(time.Hour, func() {
			st.mu.Lock()
			defer st.mu.Unlock()
			if st.reads > 70 {
				t.Errorf("%d reads of a database that was down for an hour", st.reads)
			}
			st.down = false
		})
		runLoop(time.Hour+2*loopMost, s)
		if runs != 1 {
			t.Fatalf("%d runs after the database came back, want 1", runs)
		}
	})
}

// While wait says so (an older copy still does the work), nothing runs.
func TestLoopWaits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		var first time.Time
		s := loopCopy(t, newMemStore(), "a", Job{Name: "sweep", Loop: true, Run: func(_ context.Context, _ string, at time.Time) (time.Time, error) {
			if first.IsZero() {
				first = at
			}
			return at.Add(time.Hour), nil
		}})
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
		defer cancel()
		s.Loop(ctx, 2, func(context.Context) (bool, error) {
			switch d := time.Since(start); {
			case d < 5*time.Minute:
				return true, nil
			case d < 10*time.Minute:
				return false, errDown // can't be told: it waits
			}
			return false, nil
		})
		if d := first.Sub(start); first.IsZero() || d < 10*time.Minute || d > 10*time.Minute+loopMost {
			t.Fatalf("first run after %v, want soon after 10 minutes", d)
		}
	})
}

// When its context ends, the loop returns only once its runs have ended.
func TestLoopEndsAfterItsRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ended := false
		s := loopCopy(t, newMemStore(), "a", Job{Name: "slow", Loop: true, Run: func(ctx context.Context, _ string, _ time.Time) (time.Time, error) {
			<-ctx.Done()
			time.Sleep(3 * time.Second)
			ended = true
			return time.Time{}, ctx.Err()
		}})
		runLoop(time.Minute, s)
		if !ended {
			t.Fatal("the loop returned while a run was still going")
		}
	})
}
