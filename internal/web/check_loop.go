package web

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/safe"
)

// sweep queues the pull requests whose last check was green or waiting,
// of those this server copy posted a check on (SweepOpenPulls reads the
// others from the code host).
func (s *Server) sweep() {
	q := s.queue()
	now := s.Now()
	var jobs []checkJob
	q.mu.Lock()
	for repo, m := range q.answers.byRepo {
		for pr, a := range m {
			if now.Sub(a.at) > checkKeep {
				q.answers.del(repo, pr)
			}
		}
	}
	for k, a := range q.since {
		if now.Sub(a.at) > checkKeep {
			delete(q.since, k)
		}
	}
	for k, b := range q.built {
		if now.Sub(b.at) > checkKeep {
			delete(q.built, k)
		}
	}
	for k, b := range q.sendBack {
		if now.Sub(b.at) > checkKeep {
			delete(q.sendBack, k)
		}
	}
	for k, l := range q.last {
		if now.Sub(l.at) > checkKeep {
			delete(q.last, k)
			continue
		}
		// A failure or an ended check (merged or closed) waits for an event.
		if l.status != "failure" && !l.ended() && len(jobs) < checkSweep && !s.checkedSinceEvent(l, now) {
			jobs = append(jobs, checkJob{repo: l.repo, pr: l.pr, at: now})
		}
	}
	q.mu.Unlock()
	for _, j := range jobs {
		s.forgetPR(j.repo, j.pr)
		s.schedule(j)
	}
}

// checkedSinceEvent reports whether l, a pull request's last check, came
// on its head after its last event and is younger than sweepBackstop: only
// an event no webhook reports could change it, so no sweep checks it yet.
// Called with q.mu held.
func (s *Server) checkedSinceEvent(l postedCheck, now time.Time) bool {
	at := l.decided
	if at.IsZero() {
		at = l.at
	}
	ev, seen := s.queue().events[checkKey(l.repo, l.pr)]
	return seen && !ev.After(at) && now.Sub(at) < l.quietFor(now)
}

// recheckCIWaits queues the pull requests whose last check here waits for
// CI and had no event and no check for ciWaitEvery (at most checkSweep of
// them a call), so a lost "CI finished" event can't leave the check, and
// the kept decision reviewers are handed out from, waiting (#3622). It
// isn't an event, and reads nothing itself: each pull request is due on
// its own time, so the checks it queues are spread out.
func (s *Server) recheckCIWaits() {
	q := s.queue()
	now := s.Now()
	var jobs []checkJob
	q.mu.Lock()
	for k, l := range q.last {
		if len(jobs) >= checkSweep {
			break
		}
		if l.ciSince.IsZero() || q.running[k] {
			continue
		}
		if _, queued := q.due[k]; queued {
			continue
		}
		at := l.checkedAt()
		if ev, ok := q.events[k]; ok && ev.After(at) {
			at = ev // an event since: quiet from then
		}
		if d := now.Sub(at); d >= 0 && d >= q.ciWaitQuietLocked(k, l, now) {
			jobs = append(jobs, checkJob{repo: l.repo, pr: l.pr, at: now})
		}
	}
	jobs = q.savedCIWaitsLocked(jobs, now)
	q.mu.Unlock()
	for _, j := range jobs {
		s.forgetPR(j.repo, j.pr)
		s.put(j, true) // not an event; a sooner job queued meanwhile keeps its time
	}
}

// savedCIWaitsLocked adds to jobs (up to checkSweep) the pull requests
// whose saved check, made by an earlier copy or before a restart and not
// replaced by one here, waits for CI and had no event for its pace
// (savedPull.pace): after a restart that lost the "CI finished" event,
// the start and the sweep skip such a check while it is fresh, so without
// this nothing decides it again until the sweep next lists its repository
// (#4). Each is queued once: its saved check is dropped from memory, so
// the sweep checks it from then on as any other. Called with q.mu held.
func (q *checkQueue) savedCIWaitsLocked(jobs []checkJob, now time.Time) []checkJob {
	for k, v := range q.facts.saved {
		if len(jobs) >= checkSweep {
			break
		}
		if v.ciSince.IsZero() || v.failed || v.repo == "" || v.pr <= 0 || q.running[k] {
			continue
		}
		if _, ok := q.last[k]; ok {
			continue // checked here since: recheckCIWaits looks at that one
		}
		if _, queued := q.due[k]; queued {
			continue
		}
		at := v.checked
		if v.event.After(at) {
			at = v.event
		}
		if ev, ok := q.events[k]; ok && ev.After(at) {
			at = ev
		}
		if d := now.Sub(at); d >= 0 && d >= v.pace(now, 0) {
			jobs = append(jobs, checkJob{repo: v.repo, pr: v.pr, at: now})
			delete(q.facts.saved, k)
		}
	}
	return jobs
}

// noteCIDone notes that CI said it finished on repo's pull request pr (a
// completed check run, suite or workflow run), for ciWaitQuietLocked.
func (s *Server) noteCIDone(repo string, pr int) {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.ciDone == nil {
		q.ciDone = listcache.NewLRU[string, time.Time](checkQueued, checkQueued, ownerOf)
	}
	q.ciDone.Put(checkKey(repo, pr), now)
}

// ciWaitQuietLocked is how long l, the last check of key, may stand with no
// event before recheckCIWaits decides it again: l.quietFor, or
// ciDoneRecheck while it still waits for CI within ciDoneFor of CI saying
// it finished (#4). Called with q.mu held.
func (q *checkQueue) ciWaitQuietLocked(key string, l postedCheck, now time.Time) time.Duration {
	quiet := l.quietFor(now)
	if l.ciSince.IsZero() || q.ciDone == nil {
		return quiet
	}
	if done, ok := q.ciDone.Get(key); ok && !done.After(now) && now.Sub(done) < ciDoneFor {
		return min(quiet, ciDoneRecheck)
	}
	return quiet
}

// background names a loop that reads the git host on its own and runs its
// calls at Background priority: Report > GitHub calls shows them by name,
// and they pause when the hourly budget runs low (#3502). Merge checks the
// loop queues keep their own name and Urgent priority.
func background(ctx context.Context, name string) context.Context {
	return integration.WithPriority(integration.WithCaller(ctx, name), integration.Background)
}

// StartChecks runs the merge rules check until ctx ends. In requests mode
// (MERGEPACE_BACKGROUND=requests, #4895) it starts no timer: the check
// queue, the sweep and the stale recheck are jobs on the due-work
// scheduler (CheckJobs), run by a tick or a request, and StartChecks only
// marks the queue as running until ctx ends.
func (s *Server) StartChecks(ctx context.Context) {
	if !s.checksOn() {
		return
	}
	q := s.queue()
	q.mu.Lock()
	q.ctx = ctx
	q.looping = true
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.looping = false
		q.mu.Unlock()
		s.checkEnded() // nothing runs here now: those waiting stop
	}()
	if s.requestsMode() {
		<-ctx.Done()
		return
	}
	slots := make(chan struct{}, checkWorkers)
	// Return only after every check worker has ended, so none logs, writes
	// or calls the git host after the context ends (#4070). Deferred after
	// the one above, so it runs first.
	var workers sync.WaitGroup
	defer workers.Wait()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	timers := newCheckTimers(s.Now())
	if !s.NoStartupChecks {
		safe.Go("merge check: startup", func() { s.startupChecks(ctx) })
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		case <-q.wake:
		}
		now := s.Now()
		s.checkTimers(ctx, &timers, now)
		for _, j := range s.takeReady(now) {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				return
			}
			workers.Add(1)
			safe.Go("merge check worker", func() {
				defer workers.Done()
				defer func() { <-slots }()
				s.checkWorker(ctx, j)
			})
		}
	}
}

// checkTimers is when each of the check loop's own looks last ran.
type checkTimers struct {
	swept, braked, watched, ciWaited, factsSaved time.Time
}

// savedRunOr is when the due-work pair ctx belongs to last ran (any copy),
// or def when it never did or the saved time is in the future.
func savedRunOr(ctx context.Context, def time.Time) time.Time {
	if last := duework.LastRun(ctx); !last.IsZero() && (def.IsZero() || !last.After(def)) {
		return last
	}
	return def
}

func newCheckTimers(now time.Time) checkTimers {
	return checkTimers{swept: now, braked: now, watched: now, ciWaited: now, factsSaved: now}
}

// checkTimers runs the looks of the check loop that are due at now: the
// sweep of this copy's own checks, the CI waits, the sweep facts' save,
// the brake and the watch sweep. The loop calls it each second, and in
// requests mode the queue job each run (runChecksJob).
func (s *Server) checkTimers(ctx context.Context, t *checkTimers, now time.Time) {
	every := s.checkRound()
	if now.Sub(t.swept) >= every {
		t.swept = now
		safe.Step(ctx, "merge check sweep", s.sweep)
	}
	if now.Sub(t.ciWaited) >= ciWaitScan {
		t.ciWaited = now
		safe.Step(ctx, "merge check CI waits", s.recheckCIWaits)
	}
	if now.Sub(t.factsSaved) >= sweepSaveEvery {
		// The sweep's changed facts, in one write per repository
		// (#3697); main saves the rest at shutdown.
		t.factsSaved = now
		s.saveSweepFactsSoon(ctx)
	}
	if now.Sub(t.braked) >= brakeRecheckEvery {
		t.braked = now
		// Apart from the loop: it may read the git host.
		s.brakeBackground(ctx, "")
	}
	if now.Sub(t.watched) >= watchSweepEvery {
		t.watched = now
		// Apart from the loop: it reads the git host (mode.go).
		s.startWatchSweep(ctx)
	}
}

// takeReady takes the queued checks due at now, at most checkWorkers,
// and marks each as running. One check per pull request at a time: a job
// whose pull request is being checked waits for that check to end.
func (s *Server) takeReady(now time.Time) []checkJob {
	q := s.queue()
	var ready []checkJob
	q.mu.Lock()
	defer q.mu.Unlock()
	for k, j := range q.due {
		if !j.at.After(now) && !q.running[k] && len(ready) < checkWorkers {
			ready = append(ready, j)
			delete(q.due, k)
			q.running[k] = true
		}
	}
	return ready
}

// checkWorker makes one check j that takeReady took, and queues it again
// when it must be tried later.
func (s *Server) checkWorker(ctx context.Context, j checkJob) {
	// Its turn in the queue ends even when the check panics, so a
	// pull request is never left marked running and those waiting for
	// it (waitChecked) are let go.
	defer s.checkDone(j)
	var passed, mine bool
	var retry time.Duration
	if safe.Do("merge check", func() { passed, mine, retry = s.checkTurn(ctx, j) }) {
		// Nothing was merged on a check that panicked (fail closed):
		// it is tried again later, counted as a failure.
		mine, retry = true, s.backoff(j.tries+1)
	}
	if passed {
		return
	}
	if at, limited := s.queue().limitedFor(checkKey(j.repo, j.pr), s.Now()); mine && retry > 0 && limited {
		// The code host's rate limit refused it: it waits for the reset,
		// which is no failed try (#2011).
		j.at = at
		s.scheduleRetry(j)
		return
	}
	// Queued again (if it is) before it stops running, so
	// one waiting for it (waitChecked) never sees it gone in
	// between.
	if !mine {
		// Another server copy is checking it, or leads its
		// repository and it couldn't be passed there, or who
		// leads can't be told: decide again after a wait,
		// without counting a failure.
		j.at = s.Now().Add(checkBusyRetry)
		s.scheduleRetry(j)
	} else if retry > 0 && j.tries+1 >= maxTries {
		s.Log.Warn("merge check: giving up for now; the next event about it tries again", "repo", j.repo, "pr", j.pr)
	} else if retry > 0 {
		j.tries++
		j.at = s.Now().Add(retry)
		s.scheduleRetry(j)
	}
}

// checkTurn is one try of j's check: passed when it was passed to the
// server copy that leads j's repository, mine when it ran here, and retry
// when it should run again after that wait. Decided only on the
// repository's leader (leader.go): another copy's check is passed to it;
// while who leads can't be told, it waits (fail closed).
func (s *Server) checkTurn(ctx context.Context, j checkJob) (passed, mine bool, retry time.Duration) {
	c, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	lead := s.leadOf(c, j.repo)
	if lead == leadElsewhere && s.passCheck(c, j) {
		return true, false, 0
	}
	if lead != leadHere {
		return false, false, 0
	}
	c = s.withLead(c, j.repo)
	unlock, mine := s.checkLocked(c, j)
	if !mine {
		return false, false, 0
	}
	defer unlock()
	return false, true, s.runCheck(c, j.repo, j.pr, j.tries)
}

// checkDone is the end of j's turn in the check queue: it no longer runs,
// and those waiting for it are woken.
func (s *Server) checkDone(j checkJob) {
	q := s.queue()
	q.mu.Lock()
	delete(q.running, checkKey(j.repo, j.pr))
	q.mu.Unlock()
	s.checkEnded()
	select {
	case q.wake <- struct{}{}: // a job may be waiting for this one
	default:
	}
}

// checkEnded wakes those waiting for checks to end (waitChecked).
func (s *Server) checkEnded() {
	q := s.queue()
	q.mu.Lock()
	if q.ran != nil {
		close(q.ran)
		q.ran = nil
	}
	q.mu.Unlock()
}

// maxTries is how many times in a row a failing check is tried before it
// waits for the next event or sweep.
const maxTries = 8

// backoff is how long to wait after the n-th failure: 30 s, doubling, at
// most 10 minutes.
func (s *Server) backoff(n int) time.Duration {
	d := s.RetryBase
	if d == 0 {
		d = 30 * time.Second
	}
	for i := 1; i < n && d < 10*time.Minute; i++ {
		d *= 2
	}
	return min(d, 10*time.Minute)
}

// checkLimitSpread spreads the merge checks that waited for one rate limit
// over the minute after it resets, as the background jobs that waited are
// (duework), so they don't all ask the code host at once.
const checkLimitSpread = time.Minute

// checkLimitMost is the longest a merge check waits for a rate limit before
// it is tried again: a reset further away is looked at again then.
const checkLimitMost = time.Hour

// limitedAt says when a check the code host's rate limit refused with err,
// at now, goes on: at a random moment of the checkLimitSpread after the
// reset (at most checkLimitMost away). limited is false when err is no
// limit still in force.
func limitedAt(err error, now time.Time) (at time.Time, limited bool) {
	l, ok := integration.AsLimit(err)
	if !ok || !l.LimitedUntil().After(now) {
		return time.Time{}, false
	}
	return now.Add(min(l.LimitedUntil().Sub(now), checkLimitMost) + rand.N(checkLimitSpread)), true
}

// waitLimit notes that repo's pull request pr's check waits for the rate
// limit err says is used up: it returns how long, and until then the queue
// brings it no sooner (putFrom, checkNow), and the wait counts as no failed
// try (checkWorker). limited is false when err is no limit in force. A
// function, not a Server method (docs/web-packages.md).
//
// Kept in memory only: the code host's client keeps the limit in memory
// too, and after a restart one refused call learns it again.
func waitLimit(s *Server, repo string, pr int, err error) (wait time.Duration, limited bool) {
	now := s.Now()
	at, limited := limitedAt(err, now)
	if !limited {
		return 0, false
	}
	at = s.queue().holdForLimit(checkKey(repo, pr), at)
	s.Log.Warn("merge check waits for the code host's API limit to reset; it goes on by itself at retry_at", "repo", repo, "pr", pr, "retry_at", at.UTC().Format(time.RFC3339), "err", err)
	return at.Sub(now), true
}

// holdForLimit keeps key's check from going on before at (a later time
// already kept stays: its place after the reset), and returns when it goes
// on.
func (q *checkQueue) holdForLimit(key string, at time.Time) time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.limited == nil {
		q.limited = listcache.NewLRU[string, time.Time](checkQueued, checkQueued, ownerOf)
	}
	if old, ok := q.limited.Get(key); ok && old.After(at) {
		at = old
	}
	q.limited.Put(key, at)
	return at
}

// limitedFor is when key's check goes on after a rate limit (waitLimit),
// if that is still ahead at now.
func (q *checkQueue) limitedFor(key string, now time.Time) (time.Time, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.limitedLocked(key, now)
}

// limitedLocked is limitedFor with q.mu held; one whose
// time has come is forgotten.
func (q *checkQueue) limitedLocked(key string, now time.Time) (time.Time, bool) {
	if q.limited == nil {
		return time.Time{}, false
	}
	at, ok := q.limited.Get(key)
	if !ok {
		return time.Time{}, false
	}
	if !at.After(now) {
		q.limited.Delete(key)
		return time.Time{}, false
	}
	return at, true
}

// checkOff reports whether GitHub refused this repository's check lately.
func (s *Server) checkOff(repo string) bool { return s.offFor(repo) > 0 }

// offFor is how long until this repository's checks are tried again.
func (s *Server) offFor(repo string) time.Duration {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	at, ok := q.off[strings.ToLower(repo)]
	if !ok {
		return 0
	}
	return max(0, checkOffFor-s.Now().Sub(at))
}

// Requests mode (#4895, part 5: #4902). With no timer, no wait between
// requests and nothing in memory that outlives a request, the merge check
// timers are jobs on the due-work scheduler (internal/duework), listed by
// CheckJobs for main to register:
//   - checkQueueJob (server-wide): the one-second tick of StartChecks. It
//     runs this copy's own looks (checkTimers) and the queued checks that
//     are due, and is due again when the next one is, or after
//     checkQueueBackstop. A check queued on this copy wakes it (wakeChecks).
//     The queue lives in the memory of the copy that queued the check, so
//     it runs on that copy's turn at the lease: other copies take it too,
//     and one that has nothing queued returns at once.
//   - checkSweepJob (each installed repository): one repository's part of
//     the sweep round (sweepRepo), at that repository's own pace
//     (paceEvery): sooner while it is busy, slower as it goes quiet, and
//     not at all (until an event, an agent call or a visit wakes it,
//     wakeSweep, from any copy) after a week of quiet. A repository with more agent pull
//     requests than one run queues is due again at once, and goes on from
//     where it stopped (sweepPos).
//   - checkStaleJob (server-wide): the stale recheck (RecheckStale).
//
// The recheck's wait for its checks (waitChecked, recheckWaitMost) and the
// queue-room looks (queueRoomEvery) are no timers here: the checks run
// inside the recheck (checkNow), and a full queue leaves the recheck
// queued for later (errCheckQueueFull). The retries of one call inside a
// run (listForRecheck, holdOne) are waits within it and stay.
const (
	checkQueueJob = "merge-check-queue"
	checkSweepJob = "merge-check-sweep"
	checkStaleJob = "merge-check-stale"

	// checkQueueBackstop is when the queue job runs again with nothing
	// queued: the tick's own cadence, for the looks of checkTimers.
	checkQueueBackstop = time.Minute
	// checkSweepMinWait keeps a sweep job from being due again sooner.
	checkSweepMinWait = time.Minute
	// checkWakeEvery is the least time between two wakes of one
	// repository's sweep job from one copy.
	checkWakeEvery = time.Minute
)

// CheckJobs are the merge check's due-work jobs (see above). In always mode
// only the sweep is registered (Loop), and the loops run the rest. repos
// lists the repositories the sweep runs for, from what is saved: it must
// not call another service (duework.Job.Repos), as the Runner's DueJobs.
func (s *Server) CheckJobs(repos func(context.Context) ([]string, error)) []duework.Job {
	list := func(ctx context.Context) ([]string, error) {
		if !s.checksOn() {
			return nil, nil
		}
		all, err := repos(ctx)
		if err != nil {
			return nil, err
		}
		out := make([]string, 0, len(all))
		seen := map[string]bool{}
		for _, r := range all {
			if key := strings.ToLower(r); validRepo(r) && !seen[key] {
				seen[key] = true
				out = append(out, key)
			}
		}
		return out, nil
	}
	return []duework.Job{
		{Name: checkQueueJob, Run: s.runChecksJob},
		{Name: checkSweepJob, Repos: list, Run: s.runSweepJob, Loop: true},
		{Name: checkStaleJob, Run: s.runStaleJob},
		// A running train's tests read again after a read failed (#1999).
		trainReadJobOf(s, list),
	}
}

// wakeChecks makes the queue job due at at, when a check is queued for
// then, sooner than this copy last asked for it to run: a burst of events
// asks once. The time is saved (Scheduler.WakeAt), so a check queued for
// later (the end of a CI wait, a retry) runs then with no event and no
// earlier run that finds nothing due.
func (s *Server) wakeChecks(at time.Time) {
	if !s.requestsMode() || s.Due == nil {
		return
	}
	q := s.queue()
	q.mu.Lock()
	if !q.queueNext.IsZero() && !at.Before(q.queueNext) {
		q.mu.Unlock()
		return
	}
	q.queueNext = at
	q.mu.Unlock()
	if now := s.Now(); at.Before(now) {
		at = now
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Due.WakeAt(ctx, checkQueueJob, "", at); err != nil {
		s.Log.Debug("merge check: couldn't wake the check queue; the next tick runs it", "err", err)
	}
}

// wakeSweep makes repo's sweep job due on an event, an agent call or a
// visit. Nothing in memory says whether the job had stopped for quiet: the
// saved row does, and a wake brings its next time forward whether the job
// had stopped or not (a job that isn't due on its own pace then only
// reschedules itself, runSweepJob). So any copy can bring a stopped
// repository back, also after a restart. A burst of events makes one wake
// per checkWakeEvery on this copy.
func (s *Server) wakeSweep(repo string) {
	if s.Due == nil {
		return
	}
	q := s.queue()
	rk := strings.ToLower(repo)
	now := s.Now()
	q.mu.Lock()
	if q.sweepWoke == nil {
		q.sweepWoke = listcache.NewLRU[string, time.Time](repoSweepMax, repoSweepMax, ownerOf)
	}
	if at, ok := q.sweepWoke.Get(rk); ok && now.Sub(at) < checkWakeEvery {
		q.mu.Unlock()
		return
	}
	q.sweepWoke.Put(rk, now)
	q.mu.Unlock()
	s.wakeJob(checkSweepJob, rk)
}

func (s *Server) wakeJob(job, repo string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Due.Wake(ctx, job, repo); err != nil {
		s.Log.Debug("merge check: couldn't wake a background job; the next tick runs it", "job", job, "err", err)
	}
}

// runChecksJob is checkQueueJob's run.
func (s *Server) runChecksJob(ctx context.Context, _ string, now time.Time) (time.Time, error) {
	if !s.checksOn() {
		return time.Time{}, nil
	}
	q := s.queue()
	q.mu.Lock()
	if !q.timersSet {
		// From the pair's saved last run, not from now: a copy that lives
		// less than a minute would never run its looks otherwise (#5036).
		q.timers, q.timersSet = newCheckTimers(savedRunOr(ctx, now)), true
	}
	t := q.timers
	q.mu.Unlock()
	s.checkTimers(ctx, &t, now)
	q.mu.Lock()
	q.timers = t
	q.mu.Unlock()
	s.runDueChecks(ctx)
	next := now.Add(checkQueueBackstop)
	q.mu.Lock()
	for _, j := range q.due {
		if j.at.Before(next) {
			next = j.at
		}
	}
	q.queueNext = next
	q.mu.Unlock()
	return next, ctx.Err()
}

// runDueChecks makes every queued check that is due now, a batch of at
// most checkWorkers at a time, and returns when they have all ended
// (nothing is left running after a request's reply).
func (s *Server) runDueChecks(ctx context.Context) {
	for ctx.Err() == nil {
		ready := s.takeReady(s.Now())
		if len(ready) == 0 {
			return
		}
		var workers sync.WaitGroup
		for _, j := range ready {
			workers.Add(1)
			safe.Go("merge check worker", func() {
				defer workers.Done()
				s.checkWorker(ctx, j)
			})
		}
		workers.Wait()
	}
}

// checkNow runs the queued checks of keys (checkKey) now, whatever time
// they were queued for, and reports errChecksNotRun when one is queued
// again for later (a failing check, or one another copy is making).
func (s *Server) checkNow(ctx context.Context, keys []string) error {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	for _, k := range keys {
		if _, limited := q.limitedLocked(k, now); limited {
			continue // waits for the rate limit to reset: asking now can't work
		}
		if j, ok := q.due[k]; ok && j.at.After(now) {
			j.at = now
			q.due[k] = j
		}
	}
	q.mu.Unlock()
	s.runDueChecks(ctx)
	left := 0
	q.mu.Lock()
	for _, k := range keys {
		if _, due := q.due[k]; due || q.running[k] {
			left++
		}
	}
	q.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if left > 0 {
		return fmt.Errorf("%w: %d left", errChecksNotRun, left)
	}
	return nil
}

// runSweepJob is checkSweepJob's run for repo (lower case): the sweep's
// part for one repository, when it is due on its own pace.
func (s *Server) runSweepJob(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	if !s.checksOn() || !validRepo(repo) {
		return time.Time{}, nil
	}
	ctx = background(ctx, "merge check sweep")
	q := s.queue()
	s.loadSweepFacts(ctx, repo) // once per repository: its saved pace and checks (#3697)
	if s.sweepRepoDue(repo) {
		_, cut, err := s.sweepRepo(ctx, repo, checkSweep)
		if err != nil {
			return time.Time{}, err // backs off for this repository only
		}
		if serr := s.SaveSweepFacts(ctx); serr != nil && ctx.Err() == nil {
			s.Log.Debug("merge check sweep: couldn't save its facts; trying again", "err", serr)
		}
		if cut {
			return now, nil // the rest is queued from where this stopped (sweepPos)
		}
	}
	round := s.checkRound()
	q.mu.Lock()
	var p repoSweep
	if cur := s.repoSweepLocked(q, repo, now); cur != nil {
		p = *cur
	} else {
		p = repoSweep{active: now, busy: true}
	}
	every, stopped := paceEvery(p, now, round)
	if stopped {
		q.mu.Unlock()
		return time.Time{}, nil // an event, an agent call or a visit wakes it (wakeSweep)
	}
	q.mu.Unlock()
	next := now.Add(every)
	if !p.listed.IsZero() && p.listed.Add(every).After(now) {
		next = p.listed.Add(every)
	}
	if soonest := now.Add(checkSweepMinWait); next.Before(soonest) {
		next = soonest
	}
	return next, nil
}

// runStaleJob is checkStaleJob's run: RecheckStale's two looks, each at
// its own pace.
func (s *Server) runStaleJob(ctx context.Context, _ string, now time.Time) (time.Time, error) {
	if !s.checksOn() {
		return time.Time{}, nil
	}
	ctx = background(ctx, "settings recheck")
	s.recheckStale(ctx)
	q := s.queue()
	q.mu.Lock()
	if q.savedAt.IsZero() {
		q.savedAt = savedRunOr(ctx, time.Time{}) // a new copy goes on from the last run (#5036)
	}
	saved := q.savedAt.IsZero() || now.Sub(q.savedAt) >= recheckSavedEvery
	if saved {
		q.savedAt = now
	}
	q.mu.Unlock()
	if saved {
		s.recheckStaleSaved(ctx)
	}
	return now.Add(recheckStaleEvery), ctx.Err()
}
