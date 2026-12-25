package dispatch

// The runner turns Decide's answer into starts, safely: one run per
// repository at a time (a lock in the database), each start recorded
// before its request is sent, a timeout never retried, and a launcher that
// answered 429 left alone until it may start again. Design:
// docs/design/launch/README.md ("When Mergepace starts an agent", "No
// duplicates", "Budget and limits").

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/safe"
)

// Loop runs repositories until ctx ends: those kicked with Kick, within
// KickDelay, and as a backstop every repository repos returns, at its own
// Offset second and its own pace (backstopEvery: events run a repository,
// the backstop only catches what an event missed). At most MaxRuns run at once, shared
// fairly between organizations (fairSlots), one run per repository at a
// time; a repository kicked while it runs runs once more
// right after. Loop returns once the runs it started have ended.
//
// repos is called with ctx, in the background, so a slow call delays
// neither the ticks nor the shutdown: the first list starts the first
// minute, and a list read later (about refreshBefore ahead of each minute's
// end) is used from the next minute on.
func (r *Runner) Loop(ctx context.Context, repos func(context.Context) []string) {
	if r.Background == duework.Requests {
		// No ticker, no timers: DueJobs' jobs run the same work.
		r.log().Info("dispatch: background work runs from requests; Loop starts no timers")
		return
	}
	second := r.second
	if second <= 0 {
		second = time.Second
	}
	r.mu.Lock()
	if r.loopCtx != nil {
		r.mu.Unlock()
		panic("dispatch: Loop is already running")
	}
	r.loopCtx = ctx
	r.waiting, r.running, r.again = map[string]bool{}, map[string]bool{}, map[string]bool{}
	r.wakes = map[string]*wake{}
	r.slots = newFairSlots(MaxRuns)
	r.mu.Unlock()

	// One read of repos at a time; its answer waits in lists.
	lists := make(chan []string, 1)
	reading := false
	read := func() {
		if reading {
			return
		}
		reading = true
		safe.Go("dispatcher repositories", func() {
			var list []string
			defer func() { lists <- list }() // a panic still answers, with no list
			list = repos(ctx)
		})
	}
	read()

	tick := time.NewTicker(second)
	var minute time.Time
	var buckets [][]string // nil until the first list arrives
	var fresh []string
	haveFresh := false
	next := 0 // buckets[:next] already ran this minute
	for {
		select {
		case <-ctx.Done():
			tick.Stop()
			r.mu.Lock()
			r.loopCtx = nil
			r.mu.Unlock()
			r.stopWakes()
			r.wg.Wait()
			r.releaseKept(true) // so another copy takes over at once
			return
		case list := <-lists:
			reading = false
			if buckets == nil {
				buckets, next, minute = spread(list, second), 0, time.Now()
				continue
			}
			fresh, haveFresh = list, true
		case now := <-tick.C:
			r.releaseKept(false)
			if buckets == nil {
				continue
			}
			el := int(now.Sub(minute) / second)
			for ; next < len(buckets) && next <= el; next++ {
				for _, repo := range buckets[next] {
					r.backstop(repo)
				}
			}
			if el >= len(buckets)-refreshBefore && !haveFresh {
				read()
			}
			if el >= len(buckets) {
				minute = minute.Add(time.Duration(len(buckets)) * second)
				if now.Sub(minute) >= time.Duration(len(buckets))*second {
					minute = now // the loop was held up: start a new minute now
				}
				if haveFresh {
					buckets, haveFresh = spread(fresh, second), false
				}
				next = 0
			}
		}
	}
}

// refreshBefore is how many seconds before a minute's end Loop reads the
// list of repositories for the next minute.
const refreshBefore = 10

// spread puts each repository in the bucket of its Offset's second.
func spread(repos []string, second time.Duration) [][]string {
	buckets := make([][]string, 60)
	seen := make(map[string]bool, len(repos))
	for _, repo := range repos {
		key := strings.ToLower(repo)
		if seen[key] {
			continue
		}
		seen[key] = true
		i := int(Offset(repo) / time.Second)
		buckets[i] = append(buckets[i], repo)
	}
	return buckets
}

// Kick asks for a run of repo within KickDelay; kicks while one is waiting
// become that one run. It does nothing while Loop isn't running (the
// backstop runs the repository within a minute once it is).
func (r *Runner) Kick(repo string) {
	r.touch(repo, false)
	delay := r.KickDelay
	if delay <= 0 {
		delay = KickDelay
	}
	r.schedule(repo, delay)
}

// Delivered notes that a webhook delivery about repo arrived, which keeps
// the backstop at BackstopLive while the repository is busy. It doesn't run
// the repository: call Kick for that (a delivery that changes nothing the
// dispatcher reads needs no run).
func (r *Runner) Delivered(repo string) {
	r.touch(repo, true)
}

// Visited notes that a person opened repo's pages. It does something only
// when the backstop has stopped for repo (quiet for StopAfter): then the
// visit counts as activity and runs repo once, which starts the backstop
// again. For any other repository it reads and runs nothing, so page views
// never add reads for a busy one. It does nothing while Loop isn't running
// or when the pace cap (maxPaced) leaves repo no pace.
func (r *Runner) Visited(repo string) {
	key, now := strings.ToLower(repo), r.now()
	r.mu.Lock()
	p := r.paces[key]
	if p == nil {
		r.mu.Unlock()
		return
	}
	if _, stopped := backstopEvery(*p, now); !stopped {
		r.mu.Unlock()
		return
	}
	p.active = now
	r.mu.Unlock()
	r.schedule(repo, 0)
}

// repoPace is what the backstop knows of one repository.
type repoPace struct {
	lastRun  time.Time // when a run last started
	delivery time.Time // the last webhook delivery; zero: none seen here
	active   time.Time // the last event (kick or delivery) or first sight
	busy     bool      // its last run saw agents, open pull requests or a free task
}

// pace returns key's pace, made on first sight (now is its first activity),
// or nil when the cap is reached (the repository then runs on the fail-safe
// pace). Called with r.mu held.
func (r *Runner) pace(key string, now time.Time) *repoPace {
	return PaceOf(&r.paces, key, now, maxPaced, StopAfter,
		func(p *repoPace) time.Time { return p.active },
		func(now time.Time) *repoPace { return &repoPace{active: now} })
}

// PaceOf returns key's entry in *paces, made by first on first sight (now is
// its first activity), or nil when max entries are held: those quiet for
// stopAfter (by active) are dropped first. The one bounded per-repository
// pace map the backstop sweeps share. Called with the owner's lock held.
func PaceOf[P any](paces *map[string]*P, key string, now time.Time, max int, stopAfter time.Duration, active func(*P) time.Time, first func(time.Time) *P) *P {
	if p := (*paces)[key]; p != nil {
		return p
	}
	if *paces == nil {
		*paces = map[string]*P{}
	}
	if len(*paces) >= max {
		for k, p := range *paces {
			if now.Sub(active(p)) >= stopAfter {
				delete(*paces, k)
			}
		}
		if len(*paces) >= max {
			return nil
		}
	}
	p := first(now)
	(*paces)[key] = p
	return p
}

// touch notes an event for repo: it is active now, and a delivery says
// webhooks arrive.
func (r *Runner) touch(repo string, delivery bool) {
	key, now := strings.ToLower(repo), r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.pace(key, now)
	if p == nil {
		return
	}
	p.active = now
	if delivery {
		p.delivery = now
	}
}

// Names of the jobs DueJobs gives, and of their saved rows: keep them the
// same between versions.
const (
	// JobBackstop is the backstop tick: runs each repository at its own
	// pace (backstopEvery).
	JobBackstop = "dispatch-backstop"
	// JobLaunch is the runs asked for with a delay (Kick, Visited).
	JobLaunch = "dispatch-launch"
	// JobUsage is the wake-ups for held usage (wakeAt).
	JobUsage = "dispatch-usage"
)

// keepDue saves, in requests mode, that repo runs after delay (the saved
// form of schedule's time.AfterFunc): the earliest due time of a
// repository is kept, and the scheduler is woken for it.
func (r *Runner) keepDue(key, repo string, delay time.Duration) {
	at := r.now().Add(max(delay, 0))
	r.mu.Lock()
	if cur, ok := r.kicks[key]; ok && !cur.After(at) {
		r.mu.Unlock()
		return
	}
	if r.kicks == nil {
		r.kicks = map[string]time.Time{}
	}
	if len(r.kicks) >= maxWakes && r.kicks[key].IsZero() {
		r.mu.Unlock()
		return // the backstop still runs the repository
	}
	r.kicks[key] = at
	r.mu.Unlock()
	r.wake(JobLaunch, repo)
}

// wake tells the scheduler, when there is one, that job has work for repo.
func (r *Runner) wake(job, repo string) {
	if r.Wake != nil {
		r.Wake(job, repo)
	}
}

// RepoList is repos as a due-work job's Repos: each repository once, lower
// case, from saved data only.
func RepoList(repos func(context.Context) []string) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		var out []string
		seen := map[string]bool{}
		for _, repo := range repos(ctx) {
			if key := strings.ToLower(repo); !seen[key] {
				seen[key] = true
				out = append(out, key)
			}
		}
		return out, nil
	}
}

// DueJobs are the Runner's background work as due-work jobs, for requests
// mode (it works in any mode, but in Always mode Loop does the same on
// timers: register them in only one). repos lists the repositories to
// run, as Loop's does. Each job is due at its repository's own pace,
// exactly as Loop decides: JobBackstop runs a repository when its pace
// (backstopEvery) says, JobLaunch when a delayed run is due (Kick,
// Visited), JobUsage when held usage frees up (wakeAt).
func (r *Runner) DueJobs(repos func(context.Context) []string) []duework.Job {
	list := RepoList(repos)
	return []duework.Job{
		{Name: JobBackstop, Repos: list, Run: r.backstopDue},
		{Name: JobLaunch, Repos: list, Run: r.launchDue},
		{Name: JobUsage, Repos: list, Run: r.usageDue},
	}
}

// backstopDue is JobBackstop's run: the same decision as backstop, with the
// next due time instead of a tick.
func (r *Runner) backstopDue(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	p := r.pace(key, now)
	if p != nil {
		every, stopped := backstopEvery(*p, now)
		if stopped {
			r.mu.Unlock()
			return time.Time{}, nil // a visit or an event starts it again
		}
		if !p.lastRun.IsZero() && now.Sub(p.lastRun) < every-every/20 {
			next := p.lastRun.Add(every - every/20)
			r.mu.Unlock()
			return next, nil
		}
	}
	r.mu.Unlock()
	err := r.runNow(ctx, repo)
	every := BackstopFallback
	r.mu.Lock()
	if p := r.paces[key]; p != nil {
		if e, stopped := backstopEvery(*p, now); stopped {
			every = 0
		} else {
			every = e - e/20
		}
	}
	r.mu.Unlock()
	if every == 0 {
		return time.Time{}, err
	}
	return now.Add(every), err
}

// launchDue is JobLaunch's run: runs repo when its delayed run is due.
func (r *Runner) launchDue(ctx context.Context, repo string, now time.Time) (time.Time, error) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	at, ok := r.kicks[key]
	if !ok {
		r.mu.Unlock()
		return time.Time{}, nil
	}
	if at.After(now) {
		r.mu.Unlock()
		return at, nil
	}
	delete(r.kicks, key)
	r.mu.Unlock()
	err := r.runNow(ctx, repo)
	r.wake(JobBackstop, repo) // its pace starts again from this run
	r.mu.Lock()
	next := r.kicks[key] // kicked again during the run
	r.mu.Unlock()
	return next, err
}

// runNow runs repo in the caller's goroutine, in its own slot (shared
// fairly between organizations), unless a run of it is already going.
func (r *Runner) runNow(ctx context.Context, repo string) error {
	key, org := strings.ToLower(repo), orgOf(repo)
	r.mu.Lock()
	if r.slots == nil {
		r.slots = newFairSlots(MaxRuns)
	}
	if r.running == nil {
		r.running = map[string]bool{}
	}
	if r.running[key] {
		r.mu.Unlock()
		r.keepDue(key, repo, 0) // runs once more when the one going ends
		return nil
	}
	r.running[key] = true
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		delete(r.running, key)
		r.mu.Unlock()
	}()
	if !r.slots.acquire(ctx, org) {
		return ctx.Err()
	}
	defer r.slots.release(org)
	r.noteRun(key)
	return r.Run(ctx, repo)
}

// noteRun notes that a run of repo starts now.
func (r *Runner) noteRun(key string) {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.pace(key, now); p != nil {
		p.lastRun = now
	}
}

// noteBusy notes whether repo has work going on, from the facts a run read.
func (r *Runner) noteBusy(repo string, f RepoFacts) {
	key, now := strings.ToLower(repo), r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if p := r.pace(key, now); p != nil {
		p.busy = f.ActiveAgents > 0 || f.AgentPulls > 0 || f.FreeTask || f.FreeTasks > 0
	}
}

// backstopEvery is how often the backstop runs a repository with pace p at
// now, or stopped true when it has been quiet for StopAfter. A busy one
// (work going on, or an event in the last BusyFor) is run every BackstopLive
// while deliveries arrive and every BackstopFallback when none has for
// WebhookSilence. A quiet one backs off as it stays quiet: every 30 minutes,
// then hourly, then every 3 hours, whatever the webhooks do.
func backstopEvery(p repoPace, now time.Time) (every time.Duration, stopped bool) {
	idle := now.Sub(p.active)
	if idle >= StopAfter {
		return 0, true
	}
	if p.busy || idle < BusyFor {
		if !p.delivery.IsZero() && now.Sub(p.delivery) < WebhookSilence {
			return BackstopLive, false
		}
		return BackstopFallback, false
	}
	switch {
	case idle < time.Hour:
		return 30 * time.Minute, false
	case idle < 6*time.Hour:
		return time.Hour, false
	}
	return 3 * time.Hour, false
}

// backstop runs repo if its pace says it is due, and reports whether it
// asked for a run. Its tick comes at repo's Offset second each minute, so a
// run is due a little early (a twentieth of the interval) rather than a whole
// minute late.
func (r *Runner) backstop(repo string) bool {
	key, now := strings.ToLower(repo), r.now()
	r.mu.Lock()
	if p := r.pace(key, now); p != nil {
		every, stopped := backstopEvery(*p, now)
		if stopped || (!p.lastRun.IsZero() && now.Sub(p.lastRun) < every-every/20) {
			r.mu.Unlock()
			return false
		}
	}
	r.mu.Unlock()
	r.schedule(repo, 0)
	return true
}

// silenceWake asks for a run when the earliest of starts that still counts as
// running stops counting (StartRunning): a run that went quiet ended without
// any event, so no event would tell.
func (r *Runner) silenceWake(repo string, starts []Start, now time.Time) {
	var at time.Time
	for _, s := range starts {
		if !startRunning(s, false, now) {
			continue
		}
		last := s.At
		if s.LastSeen.After(last) {
			last = s.LastSeen
		}
		window := CallInWindow
		if s.Role == RoleBuilder && StartCalledIn(s) {
			window = IdleGrace
		}
		if end := last.Add(window); at.IsZero() || end.Before(at) {
			at = end
		}
	}
	r.wakeAt(repo, at, now)
}

// schedule runs repo after delay, unless a run is already waiting for it;
// while one runs, it runs again right after.
func (r *Runner) schedule(repo string, delay time.Duration) {
	key := strings.ToLower(repo)
	if r.Background == duework.Requests {
		r.keepDue(key, repo, delay)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.loopCtx == nil || r.loopCtx.Err() != nil {
		return
	}
	switch {
	case r.waiting[key]:
		return
	case r.running[key]:
		r.again[key] = true
		return
	}
	r.waiting[key] = true
	r.wg.Add(1)
	ctx := r.loopCtx
	if delay <= 0 {
		go r.launch(ctx, repo)
		return
	}
	time.AfterFunc(delay, func() { r.launch(ctx, repo) })
}

// launch waits for a free slot, then runs repo, again while it was kicked
// during its run. Each run takes its own slot, so a repository kicked over
// and over takes turns with the other organizations' runs (fairSlots).
func (r *Runner) launch(ctx context.Context, repo string) {
	defer r.wg.Done()
	key, org := strings.ToLower(repo), orgOf(repo)
	for {
		if !r.slots.acquire(ctx, org) {
			r.mu.Lock()
			delete(r.waiting, key)
			delete(r.running, key)
			delete(r.again, key)
			r.mu.Unlock()
			return
		}
		r.markRunning(key)
		r.noteRun(key)
		// A panic in a run is logged and counted; the repository's run
		// ends and the next one starts as usual.
		var err error
		safe.Step(ctx, "dispatcher", func() { err = r.Run(ctx, repo) })
		r.slots.release(org)
		r.logRunErr(ctx, repo, err)
		if !r.runAgain(ctx, key) {
			return
		}
	}
}

// markRunning moves key from waiting to running (deferred unlock).
func (r *Runner) markRunning(key string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.waiting, key)
	r.running[key] = true
}

// runAgain says whether key was kicked during its run; if not, it is no
// longer running (deferred unlock).
func (r *Runner) runAgain(ctx context.Context, key string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.again[key] && ctx.Err() == nil {
		delete(r.again, key)
		return true
	}
	delete(r.again, key)
	delete(r.running, key)
	return false
}

// FactsUnreadError marks a run that couldn't read its repository's facts from
// the git host (down, rate limited, a timeout). Nothing is broken here: the
// run says so as a hold on the repository, and the next event or backstop
// tries again.
type FactsUnreadError struct{ Err error }

func (e *FactsUnreadError) Error() string { return e.Err.Error() }
func (e *FactsUnreadError) Unwrap() error { return e.Err }

// logRunErr logs a run's error: a warning when the git host couldn't be read
// (already shown as a hold), an error for anything else.
func (r *Runner) logRunErr(ctx context.Context, repo string, err error) {
	if err == nil || ctx.Err() != nil {
		return
	}
	var unread *FactsUnreadError
	if errors.As(err, &unread) {
		r.log().Warn("dispatch: run skipped, the repository's facts couldn't be read", "repo", repo, "error", err)
		return
	}
	r.log().Error("dispatch: run failed", "repo", repo, "error", err)
}
