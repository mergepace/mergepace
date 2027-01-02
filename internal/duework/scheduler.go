package duework

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/jobwatch"
	"github.com/mergepace/mergepace/internal/problems"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/store"
)

// Store is where the scheduler keeps each (job, repository) pair: a
// *store.DB outside tests.
type Store interface {
	SyncDueWork(ctx context.Context, job string, repos []string, now time.Time) (added, dropped int64, err error)
	WakeDueWork(ctx context.Context, job, repo string, at time.Time) error
	DueWork(ctx context.Context, jobs []string, now time.Time, n int) ([]store.DuePair, error)
	TakeDueWork(ctx context.Context, job, repo, holder string, now, until time.Time) (ok bool, failures int, err error)
	DoneDueWork(ctx context.Context, job, repo, holder string, ran, next time.Time, failures int) (bool, error)
}

var _ Store = (*store.DB)(nil)

type lastRunKey struct{}

// LastRun is when the pair a Job.Run was called for last ended a run, on any
// copy, as saved before this run (zero: it never ran). A job whose own
// timers must not start again on every cold start derives them from it.
func LastRun(ctx context.Context) time.Time {
	t, _ := ctx.Value(lastRunKey{}).(time.Time)
	return t
}

// Job is one kind of background work, run for one repository at a time.
type Job struct {
	// Name names the job, and its saved rows: keep it the same between
	// versions.
	Name string
	// Repos lists the repositories the job runs for, from what is saved
	// (it must not call another service). Pairs of repositories missing
	// from it are dropped. Nil makes a server-wide job: one pair, with
	// the repository "".
	Repos func(ctx context.Context) ([]string, error)
	// Run does the job's work for repo (lower case; "" for a server-wide
	// job) at now, and returns when it is next due for that repository:
	// its own pace (Pace.Next helps), or zero when nothing is due until an
	// event wakes it (Scheduler.Wake). An error makes that repository
	// alone back off. Run must return soon after ctx ends.
	Run func(ctx context.Context, repo string, now time.Time) (next time.Time, err error)
	// Loop marks a job that Loop runs, on a server that has CPU all the
	// time. A job without it is run there by what the server has for it (a
	// loop that follows events on each copy), and on the scheduler only
	// from requests.
	Loop bool
}

// Options are a Scheduler's settings; the zero value of each uses its
// default.
type Options struct {
	// Holder names this server copy in the leases it takes: different
	// for each copy, the same for its whole life. Required.
	Holder string
	// Now is the clock (time.Now when nil): RunDue never waits on it.
	Now func() time.Time
	// Lease is how long a pair is leased while it runs: longer than a
	// run takes. A run's context ends when its lease does. Default
	// DefaultLease.
	Lease time.Duration
	// MaxRuns caps the pairs one RunDue runs. Default DefaultMaxRuns.
	MaxRuns int
	// MaxRead caps the due rows one RunDue reads (at most
	// store.MaxDueWorkRead). Default DefaultMaxRead.
	MaxRead int
	// Backoff is the wait after a pair's first failure in a row; each
	// failure after it doubles it, up to MaxBackoff. Defaults
	// DefaultBackoff and DefaultMaxBackoff.
	Backoff, MaxBackoff time.Duration
	// SyncEvery is how often each job's repositories are read again
	// (Sync). Default DefaultSyncEvery.
	SyncEvery time.Duration
	// Log gets failures (slog.Default when nil).
	Log *slog.Logger
}

// The defaults of Options.
const (
	DefaultLease      = 5 * time.Minute
	DefaultMaxRuns    = 50
	DefaultMaxRead    = 200
	DefaultBackoff    = time.Minute
	DefaultMaxBackoff = time.Hour
	DefaultSyncEvery  = 10 * time.Minute
)

// Scheduler runs the due (job, repository) pairs of the jobs registered
// with it, saved in a Store, so a restart resumes from the saved rows and
// several server copies share the work. It has no timers and starts no
// goroutines: whatever calls RunDue (a tick, a request, a loop) drives it.
type Scheduler struct {
	st    Store
	o     Options
	guard *safe.Guard
	watch *jobwatch.Watch // when each expected job last finished (Expect, Late)

	mu     sync.Mutex
	jobs   map[string]Job
	names  []string
	source map[string]source    // job → where its code is, for the log
	synced map[string]time.Time // job → when its repositories were last read here

	nudge chan struct{} // a wake on this copy: Loop looks at once
}

// New makes a Scheduler on st.
func New(st Store, o Options) (*Scheduler, error) {
	if st == nil {
		return nil, errors.New("due work: no store")
	}
	if strings.TrimSpace(o.Holder) == "" {
		return nil, errors.New("due work: no holder name for this server copy")
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Lease <= 0 {
		o.Lease = DefaultLease
	}
	if o.MaxRuns <= 0 {
		o.MaxRuns = DefaultMaxRuns
	}
	if o.MaxRead <= 0 {
		o.MaxRead = DefaultMaxRead
	}
	o.MaxRead = min(o.MaxRead, store.MaxDueWorkRead)
	if o.Backoff <= 0 {
		o.Backoff = DefaultBackoff
	}
	if o.MaxBackoff <= 0 {
		o.MaxBackoff = DefaultMaxBackoff
	}
	o.MaxBackoff = max(o.MaxBackoff, o.Backoff)
	if o.SyncEvery <= 0 {
		o.SyncEvery = DefaultSyncEvery
	}
	if o.Log == nil {
		o.Log = slog.Default()
	}
	return &Scheduler{st: st, o: o, watch: jobwatch.New(), jobs: map[string]Job{}, source: map[string]source{}, synced: map[string]time.Time{}, nudge: make(chan struct{}, 1),
		// RunDue backs off by itself, and must never sleep in a request.
		guard: &safe.Guard{Log: o.Log, Now: o.Now, Sleep: func(context.Context, time.Duration) {}}}, nil
}

// Register adds j. A job without a name or Run, or with a name already
// registered, is refused.
func (s *Scheduler) Register(j Job) error {
	if strings.TrimSpace(j.Name) == "" || j.Name != strings.TrimSpace(j.Name) {
		return errors.New("due work: a job needs a name without spaces around it")
	}
	if j.Run == nil {
		return fmt.Errorf("due work: job %q has nothing to run", j.Name)
	}
	src := sourceOf(j.Run, 2)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.jobs[j.Name]; ok {
		return fmt.Errorf("due work: job %q is registered twice", j.Name)
	}
	s.jobs[j.Name] = j
	s.source[j.Name] = src
	s.names = append(s.names, j.Name)
	return nil
}

// Wake makes job due now for repo: call it on an event that tells the
// job there is work, so it runs at the next RunDue rather than at its
// pace. A wake while the pair runs makes it due again right after the
// run. A pair backing off after a failure keeps its back-off. repo must
// be one of the job's Repos ("" for a server-wide job): a pair of any
// other repository has no saved pair, so waking it does nothing. A job's
// repository that Sync hasn't saved yet is due when it is saved.
func (s *Scheduler) Wake(ctx context.Context, job, repo string) error {
	return s.WakeAt(ctx, job, repo, s.o.Now())
}

// WakeAt makes job due at at for repo, when that is sooner than it is due
// already: the time is saved, so it holds across a restart and for every
// server copy. It is Wake for work that becomes due at a known time (a
// check that opens when something has been stuck long enough), so the pair
// runs then even if no event arrives; call it again with the same time
// and nothing changes.
func (s *Scheduler) WakeAt(ctx context.Context, job, repo string, at time.Time) error {
	s.mu.Lock()
	_, ok := s.jobs[job]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("due work: no job %q", job)
	}
	if err := s.st.WakeDueWork(ctx, job, repo, at); err != nil {
		return err
	}
	select {
	case s.nudge <- struct{}{}:
	default:
	}
	return nil
}

// Sync reads every job's repositories again and saves them: a new
// repository is due now, a gone one's row is dropped. A job whose list
// can't be read keeps its rows, and is tried again at the next RunDue.
func (s *Scheduler) Sync(ctx context.Context) error {
	return s.sync(ctx, true)
}

// sync reads the repositories of the jobs not read for SyncEvery (all of
// them when all is true).
func (s *Scheduler) sync(ctx context.Context, all bool, only ...string) error {
	now := s.o.Now()
	s.mu.Lock()
	var due []Job
	for _, name := range s.named(only) {
		if at, ok := s.synced[name]; all || !ok || now.Sub(at) >= s.o.SyncEvery {
			due = append(due, s.jobs[name])
		}
	}
	s.mu.Unlock()
	var errs []error
	for _, j := range due {
		if ctx.Err() != nil {
			return errors.Join(append(errs, ctx.Err())...)
		}
		repos := []string{""}
		if j.Repos != nil {
			var err error
			repos, err = j.Repos(ctx)
			if err == nil && ctx.Err() != nil {
				// A list read cut off by ctx can come back empty without an
				// error: syncing it would drop every pair of the job.
				err = ctx.Err()
			}
			if err != nil {
				errs = append(errs, fmt.Errorf("due work: job %q: listing its repositories: %w", j.Name, err))
				continue
			}
		}
		if _, _, err := s.st.SyncDueWork(ctx, j.Name, repos, now); err != nil {
			errs = append(errs, fmt.Errorf("due work: job %q: saving its repositories: %w", j.Name, err))
			continue
		}
		s.mu.Lock()
		s.synced[j.Name] = now
		s.mu.Unlock()
	}
	return errors.Join(errs...)
}

// Pair is one (job, repository) due at Due.
type Pair struct {
	Job  string
	Repo string
	Due  time.Time
}

// Ran is one pair RunDue ran: Err is the run's failure (nil when it
// worked), Next when it is next due (zero: when woken) and Failures its
// failures in a row. A run a service's rate limit refused has its Err, but
// isn't one of the Failures.
type Ran struct {
	Job      string
	Repo     string
	Err      error
	Next     time.Time
	Failures int
}

// Why RunDue stopped.
const (
	StopDone    = "done"     // nothing it read is left to run
	StopBudget  = "budget"   // its time budget is spent
	StopMaxRuns = "max_runs" // it ran Options.MaxRuns pairs
	StopContext = "context"  // its context ended
)

// Report is what one RunDue did: the pairs it ran, the pairs still due
// that it read but didn't run (More: perhaps more past its read cap), and
// why it stopped.
type Report struct {
	Ran      []Ran
	StillDue []Pair
	More     bool
	Stopped  string
}

// RunDue runs due pairs, the one due longest first, until budget (on the
// scheduler's clock, from when it starts) is spent, Options.MaxRuns pairs
// ran, or ctx ends; it checks between pairs, never stopping one mid-run.
// A pair runs only under its lease, so two copies never run it at once,
// and at most once per RunDue. A run that fails backs off for its
// repository only. The error is a failure to read or save the rows, or to
// list a job's repositories; the report is filled either way.
func (s *Scheduler) RunDue(ctx context.Context, budget time.Duration) (Report, error) {
	return s.run(ctx, budget, nil)
}

// RunJobs is RunDue for the named jobs only: for a server that runs its
// other background work on timers, where nothing calls RunDue.
func (s *Scheduler) RunJobs(ctx context.Context, budget time.Duration, names ...string) (Report, error) {
	if len(names) == 0 {
		return Report{Stopped: StopDone}, nil
	}
	return s.run(ctx, budget, names)
}

// run is one run of what is due among only (nil: every job).
func (s *Scheduler) run(ctx context.Context, budget time.Duration, only []string) (Report, error) {
	if ctx.Err() != nil {
		return Report{Stopped: StopContext}, nil
	}
	start := s.o.Now()
	var errs []error
	if err := s.sync(ctx, false, only...); err != nil {
		errs = append(errs, err)
	}
	s.mu.Lock()
	names := s.named(only)
	s.mu.Unlock()
	rep := Report{Stopped: StopDone}
	if len(names) == 0 {
		return rep, errors.Join(errs...)
	}
	list, err := s.st.DueWork(ctx, names, start, s.o.MaxRead)
	if err != nil {
		return rep, errors.Join(append(errs, fmt.Errorf("due work: reading what is due: %w", err))...)
	}
	rep.More = len(list) >= s.o.MaxRead
	for i, p := range list {
		stop := ""
		switch {
		case ctx.Err() != nil:
			stop = StopContext
		case len(rep.Ran) >= s.o.MaxRuns:
			stop = StopMaxRuns
		case s.o.Now().Sub(start) >= budget:
			stop = StopBudget
		}
		if stop != "" {
			rep.Stopped = stop
			for _, q := range list[i:] {
				rep.StillDue = append(rep.StillDue, Pair{Job: q.Job, Repo: q.Repo, Due: q.Next})
			}
			break
		}
		r, ran, err := s.runPair(ctx, p)
		if err != nil {
			errs = append(errs, err)
		}
		if ran {
			rep.Ran = append(rep.Ran, r)
		}
	}
	return rep, errors.Join(errs...)
}

// named is the registered jobs' names, or those of only when it isn't nil
// (s.mu held).
func (s *Scheduler) named(only []string) []string {
	var out []string
	for _, n := range s.names {
		if only == nil || slices.Contains(only, n) {
			out = append(out, n)
		}
	}
	return out
}

// runPair takes p's lease and runs it; ran is false when another copy has
// it (or it isn't due any more), or its job isn't registered here.
func (s *Scheduler) runPair(ctx context.Context, p store.DuePair) (r Ran, ran bool, err error) {
	s.mu.Lock()
	j, ok := s.jobs[p.Job]
	s.mu.Unlock()
	if !ok {
		return Ran{}, false, nil
	}
	now := s.o.Now()
	until := now.Add(s.o.Lease)
	took, failures, err := s.st.TakeDueWork(ctx, p.Job, p.Repo, s.o.Holder, now, until)
	if err != nil {
		return Ran{}, false, fmt.Errorf("due work: job %q: taking its lease: %w", p.Job, err)
	}
	if !took {
		return Ran{}, false, nil
	}
	r = Ran{Job: p.Job, Repo: p.Repo}
	var next time.Time
	// The run ends when its lease does (what is left of it on the
	// scheduler's clock, not a whole lease from after it was saved), so it
	// never overlaps another copy's run of the same pair.
	rctx, rcancel := context.WithTimeout(context.WithValue(ctx, lastRunKey{}, p.LastRun), until.Sub(s.o.Now()))
	panicked := s.guard.Step(rctx, "due work "+p.Job, func() {
		next, r.Err = j.Run(rctx, p.Repo, now)
	})
	rcancel()
	if panicked {
		r.Err = fmt.Errorf("due work: job %q panicked", p.Job)
	}
	end := s.o.Now()
	if r.Err == nil {
		s.watch.Done(p.Job, end) // a run with nothing to do counts too
	}
	if until, limited := s.afterLimit(r.Err, end); limited {
		r.Failures, r.Next = failures, until
		s.o.Log.Warn("background job waits for a service's rate limit to reset; it runs again by itself", "job", p.Job, "repo", p.Repo, "retry_at", r.Next, "err", r.Err)
	} else if r.Err != nil {
		r.Failures = failures + 1
		r.Next = end.Add(s.backoff(r.Failures))
		s.logFailed(p, r)
	} else {
		r.Next = next
	}
	// Saved without ctx's end, so a run that finished is never lost.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if _, err := s.st.DoneDueWork(sctx, p.Job, p.Repo, s.o.Holder, end, r.Next, r.Failures); err != nil {
		return r, true, fmt.Errorf("due work: job %q: saving its run: %w", p.Job, err)
	}
	return r, true, nil
}

// BrokenAfter is how many failures in a row make a background job broken:
// trying again hasn't fixed it.
const BrokenAfter = 5

// logFailed logs a failed run: at Warning while Mergepace tries again, and
// once at Error on the failure that makes the job broken (BrokenAfter in a
// row), so the log says a feature doesn't work without saying it on every
// later try.
func (s *Scheduler) logFailed(p store.DuePair, r Ran) {
	if r.Failures == BrokenAfter {
		s.mu.Lock()
		src := s.source[p.Job]
		s.mu.Unlock()
		s.o.Log.Error("background job keeps failing; it doesn't work until its cause is fixed", "job", p.Job, "repo", p.Repo, "failures", r.Failures, "retry_at", r.Next, "err", r.Err,
			problems.JobFuncKey, src.fn, problems.JobFileKey, src.file)
		return
	}
	s.o.Log.Warn("background job failed; trying it again later for this repository", "job", p.Job, "repo", p.Repo, "failures", r.Failures, "retry_at", r.Next, "err", r.Err)
}

// limitSpread spreads the runs that waited for one rate limit over the
// minute after it resets, so they don't all call the service at once.
const limitSpread = time.Minute

// afterLimit says when a run that ended at end with err runs again, when err
// is a service's rate limit still in force: just after it resets, or after
// MaxBackoff if that is sooner. Such a run waits, it didn't fail: nothing is
// broken, and trying sooner can't work.
func (s *Scheduler) afterLimit(err error, end time.Time) (next time.Time, limited bool) {
	l, ok := integration.AsLimit(err)
	if !ok || !l.LimitedUntil().After(end) {
		return time.Time{}, false
	}
	return end.Add(min(l.LimitedUntil().Sub(end), s.o.MaxBackoff) + rand.N(limitSpread)), true
}

// backoff is the wait after failures failures in a row.
func (s *Scheduler) backoff(failures int) time.Duration {
	d := s.o.Backoff
	for i := 1; i < failures && d < s.o.MaxBackoff; i++ {
		d *= 2
	}
	return min(d, s.o.MaxBackoff)
}

// Expect says that job should finish about every every (zero or less: it is
// not expected), counting from now, for Late. It is for a job that is on
// here: one that is off, or never registered, is never late, whatever it
// was told.
func (s *Scheduler) Expect(job string, every time.Duration) {
	s.watch.Expect(job, every, s.o.Now())
}

// Late lists the expected, registered jobs that have not finished for 3
// times their pace and at least 30 minutes (jobwatch), on any server copy:
// the last finish is the later of this copy's own and the one saved in the
// job's rows (at most MaxRead of them), so a job another copy runs is not
// late here. When the rows can't be read, it answers from this copy's own
// finishes and says so in the error, which the caller may ignore.
func (s *Scheduler) Late(ctx context.Context, now time.Time) ([]jobwatch.Late, error) {
	s.mu.Lock()
	var names []string
	for _, n := range s.watch.Names() {
		if _, ok := s.jobs[n]; ok {
			names = append(names, n)
		}
	}
	s.mu.Unlock()
	if len(names) == 0 {
		return nil, nil
	}
	var err error
	// Every row, due or not: a time far ahead.
	rows, rerr := s.st.DueWork(ctx, names, time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC), s.o.MaxRead)
	if rerr != nil {
		err = fmt.Errorf("due work: reading when jobs last ran: %w", rerr)
	}
	for _, p := range rows {
		if !p.LastRun.IsZero() {
			s.watch.Done(p.Job, p.LastRun)
		}
	}
	var out []jobwatch.Late
	for _, l := range s.watch.Late(now) {
		if slices.Contains(names, l.Name) {
			out = append(out, l)
		}
	}
	return out, err
}

// source is where a job's code is: a function's full name and its file, as
// the runtime tells them.
type source struct{ fn, file string }

// sourceOf is where run is written, so a broken job's issue names the
// job's own file rather than this scheduler (#2008). A method value
// (s.digest) has only a wrapper the compiler wrote, with no file of its
// own: then it is the code that registered the job, skip frames above
// sourceOf.
func sourceOf(run any, skip int) source {
	if f := runtime.FuncForPC(reflect.ValueOf(run).Pointer()); f != nil {
		if file, _ := f.FileLine(f.Entry()); strings.HasSuffix(file, ".go") {
			return source{fn: f.Name(), file: file}
		}
	}
	pc, file, _, ok := runtime.Caller(skip)
	if f := runtime.FuncForPC(pc); ok && f != nil {
		return source{fn: f.Name(), file: file}
	}
	return source{}
}
