package levels

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// After a change that can change merge decisions, the open pull requests
// in its scope are checked again (docs/design/projects/README.md, "After a
// change: recheck open pull requests"). The save queues a Recheck in the
// database in the same transaction (store), so it outlives a restart; the
// server copy that saved it is woken at once (Rechecker.Kick) and does it.
// Any copy takes what is left after RecheckGrace (the saving copy stopped
// halfway, or restarted). The Rechecker itself reads nothing: the queue,
// the scope and the check are given to it.

// background names the rechecks' reads of the git host ("settings recheck")
// and runs them at Background priority (#3502).
func background(ctx context.Context) context.Context {
	return integration.WithPriority(integration.WithCaller(ctx, "settings recheck"), integration.Background)
}

// Recheck is one queued recheck: the open pull requests of a repository,
// or of every repository of an organization, are checked again. A
// project's rename is queued as its repositories, one each.
type Recheck struct {
	Kind Kind // Org or Repo
	// Key is the level's key (an organization's host and owner ID, a
	// repository's host and repository ID).
	Key string
	// Name is the organization's login, or the repository's owner/name,
	// as they were at the change.
	Name string
	// Version is the settings version counter after the latest change it
	// stands for: done only for that one or an older one.
	Version int64
	Queued  time.Time
}

// ChangesDecisions reports whether a change of setting s can change merge
// decisions, and so needs the recheck. Only settings known never to be read
// by a merge decision say no (how work is handed out and paced, what agents
// are told, the team's roles); any other, one added later included, says
// yes: rechecking more is safe, fewer isn't.
func ChangesDecisions(s Setting) bool {
	switch s {
	case Label, Agents, AimHours, ClaimMinutes, Instructions, Planner, Improver, QA, QAURL, Security, Ideas, BranchName, BranchTypes:
		return false
	}
	return true
}

// RecheckQueue is where rechecks wait (the database).
type RecheckQueue interface {
	// TakeRechecks takes up to limit rechecks queued at least age ago that
	// no copy has taken in the last RecheckLease, oldest first, for this
	// copy for RecheckLease.
	TakeRechecks(ctx context.Context, age time.Duration, limit int) ([]Recheck, error)
	// RenewRechecks keeps those of list still taken, at their version,
	// this copy's for another RecheckLease.
	RenewRechecks(ctx context.Context, list []Recheck) error
	// RecheckDone removes r, unless a newer change queued it again.
	RecheckDone(ctx context.Context, r Recheck) error
}

const (
	// RecheckLease is how long a copy that took a recheck has to do it
	// before another copy may take it; renewed every RecheckLease/3
	// while this copy is still on it.
	RecheckLease = 5 * time.Minute
	// RecheckGrace is how old a recheck is before a copy that didn't save
	// it takes it: the saving copy does it first.
	RecheckGrace = time.Minute
	// RecheckEvery is how often a copy looks for rechecks left over.
	RecheckEvery = time.Minute
	// recheckBatch is the most rechecks taken at once.
	recheckBatch = 50
	// recheckWaiting is the most held rechecks waiting for their
	// listings on one copy; past it one is left for its lease to end.
	recheckWaiting = 4 * recheckBatch
)

// Rechecker does the queued rechecks on one server copy, in two steps:
// first the "may merge" results in scope are held (Hold), for every
// recheck taken, then each one's open pull requests are listed and queued
// for the check (Requeue). Under Run the listings run apart from the
// holds, so a recheck whose listing is slow or keeps failing never delays
// the holds of a later change.
type Rechecker struct {
	// Queue is the database's queue; nil while it isn't connected.
	Queue func() RecheckQueue
	// Scope is the repositories (owner/name) a recheck covers.
	Scope func(ctx context.Context, r Recheck) ([]string, error)
	// Hold turns the posted "may merge" results of repos to "in
	// progress", so nothing merges on them before they are checked again.
	// An error leaves the recheck queued, for another try.
	Hold func(ctx context.Context, repos []string) error
	// Requeue queues the open pull requests of repos for the merge rules
	// check. An error leaves the recheck queued, for another try.
	Requeue func(ctx context.Context, repos []string) error
	Log     *slog.Logger
	// Every is how often to look for rechecks left over (RecheckEvery when
	// zero).
	Every time.Duration
	// RenewEvery is how often the leases of the rechecks this copy is on
	// are renewed (RecheckLease/3 when zero).
	RenewEvery time.Duration
	// Requests is MERGEPACE_BACKGROUND=requests (duework.Requests, #4895):
	// Run starts no ticker and does nothing until ctx ends, and the
	// rechecks are done by Job's Run, which the due-work scheduler runs.
	// This package can't import internal/duework (it imports the store,
	// which imports this package), so Job is given as a plain function with
	// duework.Job's Run signature. Off, Run and Once are unchanged.
	Requests bool
	// Wake, in Requests mode, brings the recheck job forward on the
	// due-work scheduler (duework.Scheduler.Wake of RecheckJobName), so a
	// save's recheck runs at the next tick or request, not at the job's
	// pace (#5126). Kick calls it; it must not wait for long.
	Wake func()

	once sync.Once
	kick chan struct{}
	// kicked, in Requests mode: a save on this copy queued a recheck since
	// the job last ran, so its next run takes what is queued now, without
	// waiting RecheckGrace (as Run does when kicked).
	kicked atomic.Bool

	mu sync.Mutex
	// on is the rechecks held and waiting for, or in, their listing on
	// this copy: their leases are renewed.
	on map[onKey]Recheck
}

// held is a recheck whose results are held, and its repositories.
type held struct {
	rc    Recheck
	repos []string
}

type onKey struct {
	kind    Kind
	key     string
	version int64
}

func keyOf(rc Recheck) onKey { return onKey{rc.Kind, rc.Key, rc.Version} }

func (r *Rechecker) wake() chan struct{} {
	r.once.Do(func() { r.kick = make(chan struct{}, 1) })
	return r.kick
}

// Kick asks this copy to do the rechecks queued now, after its own save.
// It never waits. In Requests mode it wakes the recheck job (Wake), whose
// next run on this copy takes them at once.
func (r *Rechecker) Kick() {
	if r.Requests {
		r.kicked.Store(true)
		if r.Wake != nil {
			r.Wake()
		}
		return
	}
	select {
	case r.wake() <- struct{}{}:
	default:
	}
}

// Run does the rechecks until ctx ends: those left over for RecheckGrace
// first (a copy that stopped halfway, a restart), then those queued just
// now when kicked, and every Every those left over again. The holds run
// here; the listings in a worker of their own, while the leases of what
// this copy is on are renewed.
func (r *Rechecker) Run(ctx context.Context) {
	ctx = background(ctx)
	if r.Requests {
		<-ctx.Done() // no tickers: the scheduler runs RunDue
		return
	}
	every := r.Every
	if every <= 0 {
		every = RecheckEvery
	}
	renewEvery := r.RenewEvery
	if renewEvery <= 0 {
		renewEvery = RecheckLease / 3
	}
	t := time.NewTicker(every)
	defer t.Stop()
	renew := time.NewTicker(renewEvery)
	defer renew.Stop()
	kick := r.wake()
	work := make(chan held, recheckWaiting)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case h := <-work:
				r.requeue(ctx, h)
				r.off(h.rc)
			}
		}
	}()
	pass := func(age time.Duration) {
		for _, h := range r.hold(ctx, age) {
			if !r.track(h.rc) {
				continue // already waiting for its listing here
			}
			select {
			case work <- h:
			default:
				// Too many waiting: left for its lease to end, then
				// taken again (its results are already held).
				r.off(h.rc)
				r.log().Warn("rechecks after a settings change: too many waiting here; one waits for its next try", "level", h.rc.Name)
			}
		}
	}
	pass(RecheckGrace)
	for {
		select {
		case <-ctx.Done():
			return
		case <-kick:
			pass(0)
		case <-t.C:
			pass(RecheckGrace)
		case <-renew.C:
			r.renew(ctx)
		}
	}
}

// Once takes the rechecks queued at least age ago and does them: first
// every one's results are held, then each one's pull requests are
// queued, oldest first, renewing its lease meanwhile, and it is removed
// once both worked. One that fails stays queued; another copy may take it
// once its lease ends. It returns how many were done.
func (r *Rechecker) Once(ctx context.Context, age time.Duration) int {
	ctx = background(ctx)
	done := 0
	for _, h := range r.hold(ctx, age) {
		if ctx.Err() != nil {
			return done
		}
		r.track(h.rc)
		stop := func() {}
		if !r.Requests { // see RunDue: the scheduler's lease covers one copy
			stop = r.renewing(ctx)
		}
		if r.requeue(ctx, h) {
			done++
		}
		stop()
		r.off(h.rc)
	}
	return done
}

// RecheckJobName names the recheck job (a server-wide job: one pair).
const RecheckJobName = "levels-recheck"

// RunDue is the recheck job's Run (duework.Job.Run's signature, #4895):
// in Requests mode the scheduler calls it instead of Run's tickers. It does
// the rechecks left for RecheckGrace or longer, in this call, and is next
// due after RecheckEvery, as Run's timer is today. A recheck queued by a
// save on this copy is brought forward (Kick wakes the job) and taken at
// once, without RecheckGrace, as Run does when kicked.
//
// Unlike Run, it doesn't renew the rechecks' leases while it works: the
// scheduler's lease on this job's one pair already makes it one copy at a
// time, so no other copy takes these rechecks meanwhile, and the lease of
// the rechecks themselves only covers a copy that stopped halfway.
func (r *Rechecker) RunDue(ctx context.Context, _ string, now time.Time) (time.Time, error) {
	age := RecheckGrace
	if r.kicked.Swap(false) {
		age = 0
	}
	r.Once(ctx, age)
	every := r.Every
	if every <= 0 {
		every = RecheckEvery
	}
	return now.Add(every), ctx.Err()
}

// hold takes the rechecks queued at least age ago and holds the results
// of each, oldest first. It returns those held; one whose scope or hold
// failed stays taken until its lease ends, then is taken again.
func (r *Rechecker) hold(ctx context.Context, age time.Duration) []held {
	q := r.queue()
	if q == nil {
		return nil
	}
	var out []held
	for {
		list, err := q.TakeRechecks(ctx, age, recheckBatch)
		if err != nil {
			r.log().Warn("rechecks after a settings change: couldn't read the queue; trying again later", "err", err)
			return out
		}
		for _, rc := range list {
			if ctx.Err() != nil {
				return out
			}
			repos, err := r.Scope(ctx, rc)
			if err == nil {
				err = r.Hold(ctx, repos)
			}
			if err != nil {
				r.log().Warn("rechecks after a settings change: not held; trying again later", "level", rc.Name, "err", err)
				continue
			}
			out = append(out, held{rc, repos})
		}
		if len(list) < recheckBatch {
			return out
		}
	}
}

// requeue queues h's pull requests and marks it done; false when that
// failed (it stays queued).
func (r *Rechecker) requeue(ctx context.Context, h held) bool {
	q := r.queue()
	if q == nil {
		return false
	}
	if err := r.Requeue(ctx, h.repos); err != nil {
		r.log().Warn("rechecks after a settings change: pull requests not queued; trying again later", "level", h.rc.Name, "err", err)
		return false
	}
	if err := q.RecheckDone(ctx, h.rc); err != nil {
		r.log().Warn("rechecks after a settings change: couldn't mark one done; it may run again", "level", h.rc.Name, "err", err)
		return false
	}
	return true
}

func (r *Rechecker) queue() RecheckQueue {
	if r.Queue == nil {
		return nil
	}
	return r.Queue()
}

// track notes that this copy is on rc, so its lease is renewed; false
// when it already was.
func (r *Rechecker) track(rc Recheck) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.on == nil {
		r.on = map[onKey]Recheck{}
	}
	if _, ok := r.on[keyOf(rc)]; ok {
		return false
	}
	r.on[keyOf(rc)] = rc
	return true
}

func (r *Rechecker) off(rc Recheck) {
	r.mu.Lock()
	delete(r.on, keyOf(rc))
	r.mu.Unlock()
}

// renew renews the leases of the rechecks this copy is on.
func (r *Rechecker) renew(ctx context.Context) {
	r.mu.Lock()
	list := make([]Recheck, 0, len(r.on))
	for _, rc := range r.on {
		list = append(list, rc)
	}
	r.mu.Unlock()
	q := r.queue()
	if len(list) == 0 || q == nil {
		return
	}
	if err := q.RenewRechecks(ctx, list); err != nil {
		r.log().Warn("rechecks after a settings change: couldn't renew; another copy may take them over", "err", err)
	}
}

// renewing renews the leases every RenewEvery until stop is called (Once).
func (r *Rechecker) renewing(ctx context.Context) (stop func()) {
	every := r.RenewEvery
	if every <= 0 {
		every = RecheckLease / 3
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(every)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				r.renew(ctx)
			}
		}
	}()
	return func() { cancel(); <-done }
}

func (r *Rechecker) log() *slog.Logger {
	if r.Log == nil {
		return slog.Default()
	}
	return r.Log
}
