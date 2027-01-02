package duework

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/problems"
	"github.com/mergepace/mergepace/internal/store"
)

// A run's context ends no later than its lease, so a copy that is slow
// never runs a pair another copy may take (#4911).
func TestRunEndsWithItsLease(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	// Copy-a's clock moves 20 seconds on every read, so the time between
	// taking the lease and starting the run is known, not a few nanoseconds.
	var mu sync.Mutex
	at := time.Now()
	stepping := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		at = at.Add(20 * time.Second)
		return at
	}
	mk := func(holder string, now func() time.Time) *Scheduler {
		s, err := New(db, Options{Holder: holder, Lease: time.Minute, Now: now, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	a, b := mk("copy-a", stepping), mk("copy-b", time.Now)
	started, release := make(chan time.Time), make(chan struct{})
	register(t, a, Job{Name: "sweep", Repos: repos("acme/app"), Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
		d, ok := ctx.Deadline()
		if !ok {
			t.Error("a run has no deadline: nothing ends it with its lease")
		}
		started <- d
		<-release
		return now.Add(time.Hour), nil
	}})
	bRuns := 0
	register(t, b, Job{Name: "sweep", Repos: repos("acme/app"), Run: func(context.Context, string, time.Time) (time.Time, error) {
		bRuns++
		return time.Time{}, nil
	}})
	// Save the pair first: RunDue reads what is due before it syncs, so
	// on a real clock a pair it saves itself isn't due yet.
	if err := a.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := a.RunDue(ctx, time.Hour); err != nil {
			t.Error(err)
		}
	}()
	var deadline time.Time
	select {
	case deadline = <-started:
	case <-done:
		t.Fatal("copy-a didn't run the pair")
	}
	p, ok, err := db.DuePairOf(ctx, "sweep", "acme/app")
	if err != nil || !ok || p.Holder != "copy-a" {
		t.Fatalf("pair while copy-a runs it: %+v %v %v", p, ok, err)
	}
	// The lease is a minute from when it was taken; the clock has moved on
	// since, so what is left of it is shorter. A run given a whole lease
	// would still have a minute.
	if left := time.Until(deadline); left > 45*time.Second {
		t.Fatalf("the run may go on for %v: past its lease, which has at most 40s left", left)
	}
	// While copy-a runs it, copy-b doesn't.
	if rep, err := b.RunDue(ctx, time.Hour); err != nil || len(rep.Ran) != 0 || bRuns != 0 {
		t.Fatalf("copy-b ran a pair copy-a holds: %+v %v", rep.Ran, err)
	}
	close(release)
	<-done
}

// The failures in a row are those saved when the lease was taken, not those
// DueWork read before another copy failed the pair (#4911).
func TestFailureCountIsReadUnderTheLease(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	c := newClock()
	st := &afterReadStore{Store: db}
	s := newScheduler(t, st, c, "copy-a", Options{})
	register(t, s, Job{Name: "sweep", Repos: repos("acme/app"), Run: func(context.Context, string, time.Time) (time.Time, error) {
		return time.Time{}, errors.New("the code host answered 502")
	}})
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	// Between DueWork and TakeDueWork, copy-b fails the pair five times.
	st.between = func() {
		now := c.Now()
		if ok, _, err := db.TakeDueWork(ctx, "sweep", "acme/app", "copy-b", now, now.Add(time.Minute)); !ok || err != nil {
			t.Errorf("copy-b take: %v %v", ok, err)
		}
		if ok, err := db.DoneDueWork(ctx, "sweep", "acme/app", "copy-b", now, now, 5); !ok || err != nil {
			t.Errorf("copy-b done: %v %v", ok, err)
		}
	}
	rep, err := s.RunDue(ctx, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Ran) != 1 || rep.Ran[0].Failures != 6 {
		t.Fatalf("ran %+v, want its failures 6 (five saved, one more)", rep.Ran)
	}
	if p, _, _ := db.DuePairOf(ctx, "sweep", "acme/app"); p.Failures != 6 {
		t.Fatalf("saved failures %d, want 6", p.Failures)
	}
}

// afterReadStore runs between once, right after the first DueWork read.
type afterReadStore struct {
	Store
	between func()
}

func (a *afterReadStore) TakeDueWork(ctx context.Context, job, repo, holder string, now, until time.Time) (bool, int, error) {
	if f := a.between; f != nil {
		a.between = nil
		f()
	}
	return a.Store.TakeDueWork(ctx, job, repo, holder, now, until)
}

// Waking a repository the job has no pair for makes none (#4911).
func TestWakeOfAnUnknownRepositoryMakesNoRow(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	s := newScheduler(t, db, newClock(), "copy-a", Options{})
	register(t, s, Job{Name: "sweep", Repos: repos("acme/app"), Run: func(context.Context, string, time.Time) (time.Time, error) {
		return time.Time{}, nil
	}})
	if err := s.Wake(ctx, "sweep", "acme/other"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := db.DuePairOf(ctx, "sweep", "acme/other"); ok {
		t.Fatal("waking an unknown repository made a row")
	}
	if rep, err := s.RunDue(ctx, time.Hour); err != nil || len(rep.Ran) != 1 || rep.Ran[0].Repo != "acme/app" {
		t.Fatalf("ran %+v %v, want only acme/app", rep.Ran, err)
	}
}

// A run can read when its pair last ended a run, as saved by the run before
// it (any copy), so its own timers needn't start again at each cold start
// (#5036).
func TestRunSeesTheSavedLastRun(t *testing.T) {
	t.Parallel()
	db := testStore(t)
	ctx := context.Background()
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return at }
	s, err := New(db, Options{Holder: "copy-a", Now: clock, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	var seen []time.Time
	register(t, s, Job{Name: "sweep", Repos: repos("acme/app"), Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
		seen = append(seen, LastRun(ctx))
		return now.Add(time.Minute), nil
	}})
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	first := at
	for i := 0; i < 2; i++ {
		if _, err := s.RunDue(ctx, time.Hour); err != nil {
			t.Fatal(err)
		}
		mu.Lock()
		at = at.Add(2 * time.Minute)
		mu.Unlock()
	}
	if len(seen) != 2 || !seen[0].IsZero() || !seen[1].Equal(first) {
		t.Fatalf("saw last runs %v, want zero then %v", seen, first)
	}
}

// A repository list cut off by the run's context comes back empty without
// an error (a list cache does that): it must not be synced, or every pair of
// the job is dropped until the next sync.
func TestCutOffRepoListIsNotSynced(t *testing.T) {
	t.Parallel()

	st := &syncCounter{}
	s := newScheduler(t, st, newClock(), "copy-a", Options{})
	// The run's context ends while the list is read: cancel it from the read
	// itself, so no real time is involved.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	register(t, s, Job{Name: "sweep", Repos: func(ctx context.Context) ([]string, error) {
		cancel()
		<-ctx.Done()
		return nil, nil
	}, Run: func(context.Context, string, time.Time) (time.Time, error) { return time.Time{}, nil }})
	if err := s.sync(ctx, true); err == nil {
		t.Fatal("a cut-off list read synced without an error")
	}
	if st.calls.Load() != 0 {
		t.Fatal("a cut-off list was synced: the job's pairs would be dropped")
	}
}

// syncCounter is a Store that only counts SyncDueWork calls.
type syncCounter struct {
	Store
	calls atomic.Int32
}

func (c *syncCounter) SyncDueWork(context.Context, string, []string, time.Time) (int64, int64, error) {
	c.calls.Add(1)
	return 0, 0, nil
}

// WakeAt makes a pair due at the time given, not before, keeps the earlier
// time when asked for a later one, and the time is saved: it holds after a
// restart (a new scheduler on the same store) with no event in between.
func TestWakeAtRunsThePairThen(t *testing.T) {
	t.Parallel()

	db := testStore(t)
	ctx := context.Background()
	clk := newClock()
	start := clk.Now()
	runs := 0
	job := Job{Name: "recover", Repos: repos("acme/app"), Run: func(context.Context, string, time.Time) (time.Time, error) {
		runs++
		return time.Time{}, nil
	}}
	s := newScheduler(t, db, clk, "copy-a", Options{})
	register(t, s, job)
	if err := s.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RunDue(ctx, time.Hour); err != nil || runs != 1 {
		t.Fatalf("first run: %d, %v", runs, err)
	}
	at := start.Add(40 * time.Minute)
	for _, when := range []time.Time{at, at.Add(time.Hour)} { // the later time changes nothing
		if err := s.WakeAt(ctx, "recover", "acme/app", when); err != nil {
			t.Fatal(err)
		}
	}
	if p, _, _ := db.DuePairOf(ctx, "recover", "acme/app"); !p.Next.Equal(at) {
		t.Fatalf("saved due time %v, want %v", p.Next, at)
	}
	// A restart: another scheduler on the same saved rows.
	clk.Add(at.Add(-time.Minute).Sub(clk.Now()))
	s2 := newScheduler(t, db, clk, "copy-b", Options{})
	register(t, s2, job)
	if _, err := s2.RunDue(ctx, time.Hour); err != nil || runs != 1 {
		t.Fatalf("before the time: %d runs, %v", runs, err)
	}
	clk.Add(time.Minute)
	if _, err := s2.RunDue(ctx, time.Hour); err != nil || runs != 2 {
		t.Fatalf("at the time: %d runs, %v", runs, err)
	}
	if s.WakeAt(ctx, "nope", "acme/app", at) == nil {
		t.Fatal("an unknown job was woken")
	}
}

// A job that fails is a warning while it is tried again, and one error on
// the failure that makes it broken (BrokenAfter in a row), not on each
// later try.
func TestBrokenJobLogsOneError(t *testing.T) {
	t.Parallel()
	var buf strings.Builder
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	s := &Scheduler{o: Options{Log: log}}
	p := store.DuePair{Job: "job", Repo: "acme/app"}
	var levels []string
	for n := 1; n <= BrokenAfter+2; n++ {
		buf.Reset()
		s.logFailed(p, Ran{Job: "job", Repo: "acme/app", Failures: n, Err: errors.New("boom")})
		line := buf.String()
		switch {
		case strings.Contains(line, "level=ERROR"):
			levels = append(levels, "E")
		case strings.Contains(line, "level=WARN"):
			levels = append(levels, "W")
		default:
			levels = append(levels, "?")
		}
	}
	if got, want := strings.Join(levels, ""), "WWWWEWW"; got != want {
		t.Fatalf("levels by failure = %s, want %s", got, want)
	}
}

// lateStore is a Store of saved rows kept in memory: RunDue and Late need
// nothing else of it.
type lateStore struct {
	mu   sync.Mutex
	rows []store.DuePair
	fail error
}

func (l *lateStore) SyncDueWork(_ context.Context, job string, repos []string, now time.Time) (int64, int64, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range repos {
		l.rows = append(l.rows, store.DuePair{Job: job, Repo: r, Next: now})
	}
	return int64(len(repos)), 0, nil
}
func (l *lateStore) WakeDueWork(context.Context, string, string, time.Time) error { return nil }
func (l *lateStore) DueWork(_ context.Context, jobs []string, now time.Time, _ int) ([]store.DuePair, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail != nil {
		return nil, l.fail
	}
	var out []store.DuePair
	for _, p := range l.rows {
		if slices.Contains(jobs, p.Job) && !p.Next.IsZero() && !p.Next.After(now) {
			out = append(out, p)
		}
	}
	return out, nil
}
func (l *lateStore) TakeDueWork(context.Context, string, string, string, time.Time, time.Time) (bool, int, error) {
	return true, 0, nil
}
func (l *lateStore) DoneDueWork(_ context.Context, job, repo, _ string, ran, next time.Time, _ int) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, p := range l.rows {
		if p.Job == job && p.Repo == repo {
			l.rows[i].LastRun, l.rows[i].Next = ran, next
		}
	}
	return true, nil
}

func lateNames(t *testing.T, s *Scheduler, c *clock) []string {
	t.Helper()
	l, err := s.Late(context.Background(), c.Now())
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, x := range l {
		out = append(out, x.Name)
	}
	return out
}

// A job that never ran once is late after its time: the weekly reports
// that never ran. One that finished, even with nothing to do, is not; one
// that is off (not registered) is never expected.
func TestLateNeverRanAndFinished(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newScheduler(t, &lateStore{}, c, "a", Options{})
	register(t, s, Job{Name: "weekly", Run: func(context.Context, string, time.Time) (time.Time, error) {
		return time.Time{}, nil
	}})
	s.Expect("weekly", 7*24*time.Hour)
	s.Expect("off", time.Hour) // never registered: not on here
	c.Add(21*24*time.Hour - time.Second)
	if got := lateNames(t, s, c); len(got) != 0 {
		t.Fatalf("late too soon: %v", got)
	}
	c.Add(time.Second)
	if got := lateNames(t, s, c); len(got) != 1 || got[0] != "weekly" {
		t.Fatalf("late = %v, want [weekly] and not the one that is off", got)
	}
	if _, err := s.RunDue(context.Background(), time.Minute); err != nil { // syncs, then runs: nothing to do
		t.Fatal(err)
	}
	if _, err := s.RunDue(context.Background(), time.Minute); err != nil {
		t.Fatal(err)
	}
	if got := lateNames(t, s, c); len(got) != 0 {
		t.Fatalf("a run with nothing to do left it late: %v", got)
	}
}

// A failed run is not a finish.
func TestLateFailedRunIsNotAFinish(t *testing.T) {
	t.Parallel()
	c := newClock()
	s := newScheduler(t, &lateStore{}, c, "a", Options{})
	register(t, s, Job{Name: "j", Run: func(_ context.Context, _ string, now time.Time) (time.Time, error) {
		return now, errors.New("broken")
	}})
	s.Expect("j", time.Hour)
	s.RunDue(context.Background(), time.Minute)
	c.Add(3 * time.Hour)
	if got := lateNames(t, s, c); len(got) != 1 {
		t.Fatalf("late = %v", got)
	}
}

// A job another copy runs isn't late here: its last finish is read from the
// saved rows. When they can't be read, this copy's own finishes decide.
func TestLateReadsSavedFinishes(t *testing.T) {
	t.Parallel()
	c := newClock()
	st := &lateStore{}
	s := newScheduler(t, st, c, "b", Options{})
	register(t, s, Job{Name: "j", Repos: repos("acme/x"), Run: func(context.Context, string, time.Time) (time.Time, error) {
		return time.Time{}, nil
	}})
	s.Expect("j", time.Hour)
	c.Add(5 * time.Hour)
	st.rows = []store.DuePair{{Job: "j", Repo: "acme/x", Next: c.Now().Add(time.Hour), LastRun: c.Now().Add(-time.Minute)}}
	if got := lateNames(t, s, c); len(got) != 0 {
		t.Fatalf("another copy's finish was ignored: %v", got)
	}
	// A copy that can't read the rows answers from its own finishes, and
	// says so.
	s2 := newScheduler(t, st, c, "c", Options{})
	register(t, s2, Job{Name: "j", Run: func(context.Context, string, time.Time) (time.Time, error) {
		return time.Time{}, nil
	}})
	s2.Expect("j", time.Hour)
	c.Add(4 * time.Hour)
	st.fail = errors.New("database down")
	l, err := s2.Late(context.Background(), c.Now())
	if err == nil || len(l) != 1 {
		t.Fatalf("late = %v, err = %v", l, err)
	}
}

type methodJob struct{}

func (methodJob) run(context.Context, string, time.Time) (time.Time, error) { return time.Time{}, nil }

// A broken job's issue names the job's own code, not this scheduler, and
// says its cause (#2008).
func TestBrokenJobIssueNamesTheJobsCode(t *testing.T) {
	t.Parallel()
	at := time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)
	c := problems.New(func() time.Time { return at })
	s, err := New(&lateStore{}, Options{Holder: "a", Now: func() time.Time { return at }, Log: slog.New(c.Watch(slog.NewTextHandler(io.Discard, nil)))})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Register(Job{Name: "closure", Run: func(context.Context, string, time.Time) (time.Time, error) { return time.Time{}, nil }}); err != nil {
		t.Fatal(err)
	}
	if err := s.Register(Job{Name: "method", Run: methodJob{}.run}); err != nil {
		t.Fatal(err)
	}
	for range problems.Often {
		for _, job := range []string{"closure", "method"} {
			s.logFailed(store.DuePair{Job: job, Repo: "acme/app"}, Ran{Failures: BrokenAfter, Err: fmt.Errorf("reading acme/app: %w", &integration.Error{Status: 403})})
		}
	}
	got := map[string]problems.Problem{}
	for _, p := range c.Due() {
		got[p.Job] = p
	}
	want := map[string]string{
		"closure": "duework.TestBrokenJobIssueNamesTheJobsCode.func", // the closure itself
		"method":  "duework.TestBrokenJobIssueNamesTheJobsCode",      // a method value's wrapper has no file: where it is registered
	}
	for job, fn := range want {
		p := got[job]
		if p.JobFile != "internal/duework/scheduler_test.go" || strings.TrimRight(p.JobFunc, "0123456789") != fn {
			t.Errorf("job %s: from %q %q, want the job's own code %q", job, p.JobFile, p.JobFunc, fn)
		}
		body := p.Body("abc")
		for _, w := range []string{"in the job `" + job + "`", "Paths: internal/duework/scheduler_test.go", "Cause, from the type of error: refused (401 or 403)."} {
			if !strings.Contains(body, w) {
				t.Errorf("job %s: body lacks %q:\n%s", job, w, body)
			}
		}
		if strings.Contains(body, "acme") {
			t.Errorf("job %s: the repository got into the issue:\n%s", job, body)
		}
	}
}
