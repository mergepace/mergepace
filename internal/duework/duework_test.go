package duework

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
)

// testStore is a fresh migrated database (internal/testdb), or skips
// without MERGEPACE_TEST_DATABASE_URL.
func testStore(t *testing.T) *store.DB {
	t.Helper()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	db, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	return db
}

// clock is a fake clock that moves only when told.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Add(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func newScheduler(t *testing.T, st Store, c *clock, holder string, o Options) *Scheduler {
	t.Helper()
	o.Holder, o.Now, o.Log = holder, c.Now, slog.New(slog.DiscardHandler)
	s, err := New(st, o)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func register(t *testing.T, s *Scheduler, j Job) {
	t.Helper()
	if err := s.Register(j); err != nil {
		t.Fatal(err)
	}
}

func repos(list ...string) func(context.Context) ([]string, error) {
	return func(context.Context) ([]string, error) { return list, nil }
}

func ranOf(rep Report) []string {
	var out []string
	for _, r := range rep.Ran {
		out = append(out, r.Job+":"+r.Repo)
	}
	return out
}

func TestParseMode(t *testing.T) {
	t.Parallel()

	for in, want := range map[string]Mode{"": Always, "always": Always, " Requests ": Requests, "requests": Requests} {
		if got, err := ParseMode(in); err != nil || got != want {
			t.Errorf("ParseMode(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	_, err := ParseMode("x")
	if err == nil || err.Error() != `MERGEPACE_BACKGROUND is "x": use always or requests` {
		t.Fatalf("unknown mode: %v", err)
	}
	if m, err := ModeFromEnv(func(k string) string {
		if k != EnvVar {
			t.Errorf("read %s", k)
		}
		return "requests"
	}); m != Requests || err != nil {
		t.Fatalf("from env: %q %v", m, err)
	}
}

func TestPaceNext(t *testing.T) {
	t.Parallel()

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	var p Pace
	for _, c := range []struct {
		quiet time.Duration
		want  time.Duration // 0: stopped
	}{
		{0, DefaultBusy},                  // busy now
		{20 * time.Minute, DefaultBusy},   // quiet a little: still the busy pace
		{2 * time.Hour, 30 * time.Minute}, // slower as it goes quiet
		{48 * time.Hour, DefaultQuiet},    // at most every few hours
		{DefaultStop, 0},                  // a long quiet: stopped
		{-time.Minute, DefaultBusy},       // activity "after" now counts as now
	} {
		got := p.Next(now, now.Add(-c.quiet))
		if c.want == 0 {
			if !got.IsZero() {
				t.Errorf("quiet %v: due at %v, want stopped", c.quiet, got)
			}
			continue
		}
		if got.Sub(now) != c.want {
			t.Errorf("quiet %v: due in %v, want %v", c.quiet, got.Sub(now), c.want)
		}
	}
	if !p.Next(now, time.Time{}).IsZero() {
		t.Error("no activity known, but due")
	}
	custom := Pace{Busy: time.Hour, Quiet: time.Minute, Stop: time.Hour * 5}
	if got := custom.Next(now, now).Sub(now); got != time.Hour {
		t.Errorf("a slowest pace under the fastest: due in %v", got)
	}
}

// New and Register refuse what can't work.
func TestSchedulerRefuses(t *testing.T) {
	t.Parallel()

	if _, err := New(nil, Options{Holder: "a"}); err == nil {
		t.Error("made without a store")
	}
	var st *store.DB
	if _, err := New(st, Options{Holder: " "}); err == nil {
		t.Error("made without a holder")
	}
	s, err := New(st, Options{Holder: "a"})
	if err != nil {
		t.Fatal(err)
	}
	run := func(context.Context, string, time.Time) (time.Time, error) { return time.Time{}, nil }
	if s.Register(Job{Name: "", Run: run}) == nil || s.Register(Job{Name: " x", Run: run}) == nil {
		t.Error("registered a job without a proper name")
	}
	if s.Register(Job{Name: "x"}) == nil {
		t.Error("registered a job with nothing to run")
	}
	if err := s.Register(Job{Name: "x", Run: run}); err != nil {
		t.Fatal(err)
	}
	if s.Register(Job{Name: "x", Run: run}) == nil {
		t.Error("registered a job twice")
	}
	if s.Wake(context.Background(), "y", "acme/app") == nil {
		t.Error("woke a job that isn't registered")
	}
}

// Due longest first; it stops between pairs once the budget is spent or
// MaxRuns ran, and reports what is still due.
func TestRunDueOrderAndBudget(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	c := newClock()
	s := newScheduler(t, db, c, "copy-a", Options{MaxRuns: 4})
	list := []string{"acme/c", "acme/a", "acme/e", "acme/b", "acme/d", "acme/f"}
	// Each pair was due at a different time: acme/a longest.
	if _, _, err := db.SyncDueWork(ctx, "sweep", list, c.Now()); err != nil {
		t.Fatal(err)
	}
	for i, r := range []string{"acme/a", "acme/b", "acme/c", "acme/d", "acme/e", "acme/f"} {
		if err := db.WakeDueWork(ctx, "sweep", r, c.Now().Add(time.Duration(i-10)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	register(t, s, Job{Name: "sweep", Repos: repos(list...), Run: func(_ context.Context, repo string, now time.Time) (time.Time, error) {
		c.Add(time.Minute) // each run takes a minute
		return now.Add(time.Hour), nil
	}})

	rep, err := s.RunDue(ctx, 150*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ranOf(rep), " "); got != "sweep:acme/a sweep:acme/b sweep:acme/c" || rep.Stopped != StopBudget {
		t.Fatalf("ran %s, stopped %s", got, rep.Stopped)
	}
	if len(rep.StillDue) != 3 || rep.StillDue[0].Repo != "acme/d" || rep.More {
		t.Fatalf("still due: %+v more %v", rep.StillDue, rep.More)
	}

	rep, err = s.RunDue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(ranOf(rep), " "); got != "sweep:acme/d sweep:acme/e sweep:acme/f" || rep.Stopped != StopDone || len(rep.StillDue) != 0 {
		t.Fatalf("ran %s, stopped %s, still due %+v", got, rep.Stopped, rep.StillDue)
	}

	// MaxRuns caps one call, however much budget is left.
	c.Add(2 * time.Hour)
	rep, _ = s.RunDue(ctx, 24*time.Hour)
	if len(rep.Ran) != 4 || rep.Stopped != StopMaxRuns || len(rep.StillDue) != 2 {
		t.Fatalf("max runs: ran %v, stopped %s, still due %+v", ranOf(rep), rep.Stopped, rep.StillDue)
	}

	// The read cap: More says there may be more.
	c.Add(2 * time.Hour)
	s2 := newScheduler(t, db, c, "copy-b", Options{MaxRead: 2})
	register(t, s2, Job{Name: "sweep", Repos: repos(list...), Run: func(_ context.Context, _ string, now time.Time) (time.Time, error) {
		return now.Add(time.Hour), nil
	}})
	if rep, _ := s2.RunDue(ctx, time.Hour); len(rep.Ran) != 2 || !rep.More {
		t.Fatalf("read cap: ran %v, more %v", ranOf(rep), rep.More)
	}

	// An ended context stops it before the next pair.
	c.Add(2 * time.Hour)
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	if rep, _ := s2.RunDue(cctx, time.Hour); len(rep.Ran) != 0 || rep.Stopped != StopContext {
		t.Fatalf("ended context: ran %v, stopped %s", ranOf(rep), rep.Stopped)
	}
}

// Each repository runs at its own pace: a busy one comes round sooner
// than a quiet one, a long-quiet one stops until an event wakes it, and
// a server-wide job runs with the repository "".
func TestRunDueOwnPace(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	c := newClock()
	s := newScheduler(t, db, c, "copy-a", Options{})
	start := c.Now()
	last := map[string]time.Time{
		"acme/busy":  start,
		"acme/quiet": start.Add(-8 * time.Hour),
		"acme/gone":  start.Add(-30 * 24 * time.Hour),
	}
	var mu sync.Mutex
	register(t, s, Job{Name: "backstop", Repos: repos("acme/busy", "acme/quiet", "acme/gone"), Run: func(_ context.Context, repo string, now time.Time) (time.Time, error) {
		mu.Lock()
		defer mu.Unlock()
		return Pace{}.Next(now, last[repo]), nil
	}})
	register(t, s, Job{Name: "server", Run: func(_ context.Context, repo string, now time.Time) (time.Time, error) {
		if repo != "" {
			t.Errorf("server-wide job ran for %q", repo)
		}
		return now.Add(time.Hour), nil
	}})

	if rep, err := s.RunDue(ctx, time.Hour); err != nil || len(rep.Ran) != 4 {
		t.Fatalf("first run: %v %v", ranOf(rep), err)
	}
	p, _, _ := db.DuePairOf(ctx, "backstop", "acme/busy")
	if !p.Next.Equal(start.Add(DefaultBusy)) {
		t.Fatalf("busy: next %v", p.Next)
	}
	p, _, _ = db.DuePairOf(ctx, "backstop", "acme/quiet")
	if !p.Next.Equal(start.Add(2 * time.Hour)) {
		t.Fatalf("quiet: next %v", p.Next)
	}
	p, _, _ = db.DuePairOf(ctx, "backstop", "acme/gone")
	if !p.Next.IsZero() {
		t.Fatalf("long quiet: next %v", p.Next)
	}

	c.Add(DefaultBusy)
	if rep, _ := s.RunDue(ctx, time.Hour); strings.Join(ranOf(rep), " ") != "backstop:acme/busy" {
		t.Fatalf("after 10 minutes: %v", ranOf(rep))
	}

	// An event wakes the stopped repository.
	if err := s.Wake(ctx, "backstop", "Acme/Gone"); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	last["acme/gone"] = c.Now()
	mu.Unlock()
	if rep, _ := s.RunDue(ctx, time.Hour); strings.Join(ranOf(rep), " ") != "backstop:acme/gone" {
		t.Fatalf("after the wake: %v", ranOf(rep))
	}
}

// An event that wakes a pair while it runs isn't lost: the pair is due
// again at the next RunDue, even when the run had nothing more to do.
// The run's context ends with its lease.
func TestRunDueKeepsWakeDuringRun(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	c := newClock()
	s := newScheduler(t, db, c, "copy-a", Options{Lease: time.Hour})
	var mu sync.Mutex
	runs, wake := 0, true
	register(t, s, Job{Name: "j", Repos: repos("acme/app"), Run: func(rctx context.Context, repo string, _ time.Time) (time.Time, error) {
		if dl, ok := rctx.Deadline(); !ok || time.Until(dl) > time.Hour {
			t.Errorf("run's context doesn't end with its lease: %v %v", dl, ok)
		}
		mu.Lock()
		defer mu.Unlock()
		runs++
		if wake {
			wake = false
			if err := s.Wake(rctx, "j", repo); err != nil {
				t.Error(err)
			}
		}
		return time.Time{}, nil
	}})
	for range 3 {
		if _, err := s.RunDue(ctx, time.Hour); err != nil {
			t.Fatal(err)
		}
		c.Add(time.Second)
	}
	mu.Lock()
	defer mu.Unlock()
	if runs != 2 {
		t.Fatalf("ran %d times, want 2 (once, then once for the wake)", runs)
	}
	if p, _, _ := db.DuePairOf(ctx, "j", "acme/app"); !p.Next.IsZero() {
		t.Fatalf("not woken again, but due: %+v", p)
	}
}

// A job that fails backs off for that repository only, doubling up to
// MaxBackoff; a wake doesn't cut the back-off short; a run that works
// resets it. A panic counts as a failure.
func TestRunDueBackoff(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	c := newClock()
	s := newScheduler(t, db, c, "copy-a", Options{Backoff: time.Minute, MaxBackoff: 3 * time.Minute})
	var mu sync.Mutex
	failing := true
	register(t, s, Job{Name: "sweep", Repos: repos("acme/bad", "acme/good"), Run: func(_ context.Context, repo string, now time.Time) (time.Time, error) {
		mu.Lock()
		defer mu.Unlock()
		if repo == "acme/bad" && failing {
			return time.Time{}, errors.New("the code host answered 502")
		}
		return now.Add(time.Hour), nil
	}})

	for i, wait := range []time.Duration{time.Minute, 2 * time.Minute, 3 * time.Minute, 3 * time.Minute} {
		rep, err := s.RunDue(ctx, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 && len(rep.Ran) != 2 || i > 0 && strings.Join(ranOf(rep), " ") != "sweep:acme/bad" {
			t.Fatalf("round %d ran %v", i, ranOf(rep))
		}
		p, _, _ := db.DuePairOf(ctx, "sweep", "acme/bad")
		if p.Failures != i+1 || !p.Next.Equal(c.Now().Add(wait)) {
			t.Fatalf("round %d: %+v, want next in %v", i, p, wait)
		}
		if err := s.Wake(ctx, "sweep", "acme/bad"); err != nil {
			t.Fatal(err)
		}
		if rep, _ := s.RunDue(ctx, time.Hour); len(rep.Ran) != 0 {
			t.Fatalf("round %d: ran while backing off: %v", i, ranOf(rep))
		}
		c.Add(wait)
	}
	if p, _, _ := db.DuePairOf(ctx, "sweep", "acme/good"); p.Failures != 0 || !p.Next.After(c.Now()) {
		t.Fatalf("the other repository backed off too: %+v", p)
	}

	mu.Lock()
	failing = false
	mu.Unlock()
	if rep, _ := s.RunDue(ctx, time.Hour); len(rep.Ran) != 1 || rep.Ran[0].Err != nil {
		t.Fatalf("recovered: %+v", rep.Ran)
	}
	if p, _, _ := db.DuePairOf(ctx, "sweep", "acme/bad"); p.Failures != 0 {
		t.Fatalf("a run that worked kept its failures: %+v", p)
	}

	// A panic is a failure, not a crash.
	register(t, s, Job{Name: "boom", Run: func(context.Context, string, time.Time) (time.Time, error) {
		panic("bad value")
	}})
	rep, _ := s.RunDue(ctx, time.Hour)
	if len(rep.Ran) != 1 || rep.Ran[0].Err == nil || rep.Ran[0].Failures != 1 {
		t.Fatalf("panic: %+v", rep.Ran)
	}
}

// A restart resumes from the saved rows: what ran isn't run again before
// it is due, a gone repository's row is dropped, and a pair a stopped
// copy held waits for its lease to end.
func TestRunDueResumesAfterRestart(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	c := newClock()
	var mu sync.Mutex
	runs := map[string]int{}
	job := func(list ...string) Job {
		return Job{Name: "sweep", Repos: repos(list...), Run: func(_ context.Context, repo string, now time.Time) (time.Time, error) {
			mu.Lock()
			runs[repo]++
			mu.Unlock()
			return now.Add(30 * time.Minute), nil
		}}
	}
	first := newScheduler(t, db, c, "copy-1", Options{MaxRuns: 1})
	register(t, first, job("acme/a", "acme/b", "acme/c"))
	if rep, _ := first.RunDue(ctx, time.Hour); strings.Join(ranOf(rep), " ") != "sweep:acme/a" {
		t.Fatalf("first copy: %v", ranOf(rep))
	}
	// The first copy stops while it holds acme/b's lease.
	if ok, _, _ := db.TakeDueWork(ctx, "sweep", "acme/b", "copy-1", c.Now(), c.Now().Add(DefaultLease)); !ok {
		t.Fatal("take acme/b")
	}

	// The restarted copy: acme/a isn't due, acme/b is leased, acme/c runs;
	// acme/old was never listed, acme/c is still listed.
	c.Add(time.Minute)
	second := newScheduler(t, db, c, "copy-2", Options{})
	register(t, second, job("acme/a", "acme/b", "acme/c"))
	if rep, _ := second.RunDue(ctx, time.Hour); strings.Join(ranOf(rep), " ") != "sweep:acme/c" {
		t.Fatalf("after the restart: %v", ranOf(rep))
	}
	c.Add(DefaultLease)
	if rep, _ := second.RunDue(ctx, time.Hour); strings.Join(ranOf(rep), " ") != "sweep:acme/b" {
		t.Fatalf("after the lease ended: %v", ranOf(rep))
	}
	if runs["acme/a"] != 1 || runs["acme/b"] != 1 || runs["acme/c"] != 1 {
		t.Fatalf("runs: %v", runs)
	}

	// acme/c is gone: its row goes at the next read of the job's list.
	third := newScheduler(t, db, c, "copy-3", Options{})
	register(t, third, job("acme/a", "acme/b"))
	if err := third.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.DuePairOf(ctx, "sweep", "acme/c"); ok {
		t.Fatal("a gone repository's row was kept")
	}

	// A job whose list can't be read keeps its rows.
	broken := newScheduler(t, db, c, "copy-4", Options{})
	register(t, broken, Job{Name: "sweep", Repos: func(context.Context) ([]string, error) { return nil, errors.New("no database") },
		Run: func(context.Context, string, time.Time) (time.Time, error) { return time.Time{}, nil }})
	if err := broken.Sync(ctx); err == nil {
		t.Fatal("a list that can't be read synced")
	}
	if _, ok, _ := db.DuePairOf(ctx, "sweep", "acme/a"); !ok {
		t.Fatal("rows dropped when the list couldn't be read")
	}
}

// Two schedulers on one database never run the same (job, repository) at
// once, and between them run each due pair once.
func TestTwoSchedulersNeverRunAPairTwice(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	c := newClock()
	var list []string
	for i := range 20 {
		list = append(list, fmt.Sprintf("acme/r%02d", i))
	}
	var mu sync.Mutex
	active := map[string]int{}
	runs := map[string]int{}
	// The first two runs wait for each other, so both copies are inside a
	// run at once and the second has tried to take pairs the first holds.
	var entered sync.WaitGroup
	entered.Add(2)
	var entries atomic.Int32
	run := func(_ context.Context, repo string, now time.Time) (time.Time, error) {
		mu.Lock()
		active[repo]++
		runs[repo]++
		if active[repo] > 1 {
			t.Errorf("%s ran on two copies at once", repo)
		}
		mu.Unlock()
		if entries.Add(1) <= 2 {
			entered.Done()
			entered.Wait()
		}
		mu.Lock()
		active[repo]--
		mu.Unlock()
		return now.Add(time.Hour), nil
	}
	var copies []*Scheduler
	for _, h := range []string{"copy-a", "copy-b"} {
		s := newScheduler(t, db, c, h, Options{})
		register(t, s, Job{Name: "sweep", Repos: repos(list...), Run: run})
		copies = append(copies, s)
	}
	if err := copies[0].Sync(ctx); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	reps := make([]Report, len(copies))
	for i, s := range copies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rep, err := s.RunDue(ctx, time.Hour)
			if err != nil {
				t.Error(err)
			}
			reps[i] = rep
		}()
	}
	wg.Wait()
	if n := len(reps[0].Ran) + len(reps[1].Ran); n != len(list) {
		t.Fatalf("ran %d pairs between them, want %d", n, len(list))
	}
	for _, r := range list {
		if runs[r] != 1 {
			t.Fatalf("%s ran %d times", r, runs[r])
		}
	}
}
