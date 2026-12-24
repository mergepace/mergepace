package web

import (
	"context"
	"github.com/mergepace/mergepace/internal/codehost/githubhost"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/store"
)

// The open pull request sweep and each repository's pace: what Mergepace
// reads on a timer as a backstop for webhooks, and what it saves of that.

func (s *Server) SweepOpenPulls(ctx context.Context) {
	ctx = background(ctx, "merge check sweep")
	if !s.checksOn() {
		return
	}
	if s.requestsMode() {
		<-ctx.Done() // no timer: the sweep is a job on the scheduler (CheckJobs)
		return
	}
	every := s.checkRound()
	q := s.queue()
	q.mu.Lock()
	if q.sweepSpread == nil {
		q.sweepSpread = rand.N[time.Duration]
	}
	q.mu.Unlock()
	from := 0
	for round := 0; ; round++ {
		t := time.NewTimer(sweepWait(round, every))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-t.C:
		}
		lctx, cancel := context.WithTimeout(ctx, time.Minute)
		repos, err := s.App.InstalledRepos(lctx)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				s.Log.Warn("merge check sweep: couldn't list the installed repositories; trying again next round", "err", err)
			}
			continue
		}
		from, _ = s.sweepOpenPulls(ctx, repos, from, every/2)
	}
}

// checkRound is how often green or waiting checks are made again: the
// server's CheckEvery, or checkEvery.
func (s *Server) checkRound() time.Duration {
	if s.CheckEvery > 0 {
		return s.CheckEvery
	}
	return checkEvery
}

// sweepWait is how long SweepOpenPulls waits before round (from 0): the
// first within sweepFirstWithin of starting, each later one between half
// and one and a half of every.
func sweepWait(round int, every time.Duration) time.Duration {
	if round == 0 {
		return rand.N(min(sweepFirstWithin, every))
	}
	return every/2 + rand.N(every)
}

// sweepOpenPulls is one round of SweepOpenPulls over repos: it lists the
// open pull requests of at most checkSweep repositories, from index from
// on (wrapping round), with a pause of spread divided among them between
// listings, and queues the agent ones, at most checkSweep. A repository
// whose settings can't be read has all its open pull requests queued. It
// returns where the next round starts, and how many it queued. When the
// cap stops the round early, the next round starts at the first
// repository not fully queued, so the ones after it aren't skipped; a
// round always moves on by at least one repository. A repository cut off
// keeps its place in its own list (sweepPos), so one with checkSweep or
// more agent pull requests gets the rest queued in later rounds. An agent
// pull request whose last check here failed on its current head is queued
// less and less often (sweepBackoff): only an event no webhook reports
// changes it, and those are rare.
func (s *Server) sweepOpenPulls(ctx context.Context, repos []string, from int, spread time.Duration) (next, queued int) {
	if len(repos) == 0 {
		return 0, 0
	}
	n := min(len(repos), checkSweep)
	gap := spread / time.Duration(n)
	from %= len(repos)
	listed := 0
	for i := range n {
		if queued >= checkSweep {
			return (from + i) % len(repos), queued
		}
		repo := repos[(from+i)%len(repos)]
		if !validRepo(repo) {
			continue
		}
		s.loadSweepFacts(ctx, repo) // once per repository: its saved pace and checks (#3697)
		if !s.sweepRepoDue(repo) {
			continue // not listed: it isn't due on its own pace (paceEvery)
		}
		if listed > 0 && gap > 0 {
			t := time.NewTimer(gap)
			select {
			case <-ctx.Done():
				t.Stop()
				return (from + i) % len(repos), queued
			case <-t.C:
			}
		}
		listed++
		done, cut, err := s.sweepRepo(ctx, repo, checkSweep-queued)
		if err != nil {
			continue // logged; tried again next round
		}
		queued += done
		if cut {
			// This repository wasn't fully queued: the next round starts
			// with it, or after it when it began this round.
			return (from + max(i, 1)) % len(repos), queued
		}
	}
	return (from + n) % len(repos), queued
}

// sweepRepo lists repo's open pull requests and queues its agent ones,
// at most most (queueSwept): one repository's part of a sweep round. cut
// is true when most stopped it. A listing that fails is logged and
// returned, and nothing is queued.
func (s *Server) sweepRepo(ctx context.Context, repo string, most int) (done int, cut bool, err error) {
	prs, err := s.openPulls(ctx, repo)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("merge check sweep: listing open pull requests; trying again next round", "repo", repo, "err", err)
		}
		return 0, false, err
	}
	s.forgetClosedYes(ctx, repo, prs)
	// Only the agent lists are read: no found entries (repoConfigSaved).
	cfg, err := s.repoConfigSaved(ctx, repo)
	known := !settingsStop(err)
	var agents []github.PullRequest
	for _, p := range prs {
		if !known || replay.IsAgent(githubhost.ChangeOf(p), cfg) {
			agents = append(agents, p)
		}
	}
	open := make([]int, 0, len(prs))
	for _, p := range prs {
		open = append(open, p.Number)
	}
	s.noteListed(repo, len(agents) > 0, open)
	due, next := s.sweepDue(repo, agents)
	done, cut = s.queueSwept(repo, due, most, next)
	return done, cut, nil
}

const (
	// sweepBackstop is how old a pull request's last check may be before the
	// sweep checks it again though no event came since: only an event no
	// webhook reports (an alert, a reviewer losing access) changes it.
	sweepBackstop = 3 * time.Hour
	// sweepBusyFor is how long after an event a repository counts as busy.
	sweepBusyFor = 10 * time.Minute
	// sweepStopAfter is how long a repository with no event, agent call or
	// page visit may be quiet before the sweep stops listing it, whatever
	// pull requests are open. The next event, agent call or visit starts it
	// again.
	sweepStopAfter = 7 * 24 * time.Hour
	// repoSweepMax caps the repositories and pull requests whose events are
	// remembered; past it, the oldest are dropped.
	repoSweepMax = 10000
)

// repoSweep is what the sweep knows of one repository.
type repoSweep struct {
	listed time.Time // when the sweep last listed its pull requests; zero: never
	active time.Time // the last event, agent call or page visit, or first sight
	busy   bool      // its last listing had agent pull requests
	// notBefore: not listed before then (a repository with nothing saved,
	// spread over a new copy's first round; loadSweepFacts, sweepRepoDue).
	// An event, agent call or page visit clears it.
	notBefore time.Time
}

// paceEvery is how often the sweep lists a repository with pace p at now,
// or stopped true after sweepStopAfter of quiet. A busy one (agent pull
// requests open, or an event in the last sweepBusyFor) is listed every
// round (checkRound); a quiet one backs off: every 30 minutes, then hourly,
// then every 3 hours.
func paceEvery(p repoSweep, now time.Time, round time.Duration) (every time.Duration, stopped bool) {
	idle := now.Sub(p.active)
	switch {
	case idle >= sweepStopAfter:
		return 0, true // whatever pull requests are open (#3533)
	case p.busy || idle < sweepBusyFor:
		return round, false
	case idle < time.Hour:
		return max(30*time.Minute, round), false
	case idle < 6*time.Hour:
		return max(time.Hour, round), false
	}
	return max(3*time.Hour, round), false
}

// SetupPace is how often the Setup checker reads repo: the merge-check
// sweep's own pace for it (every 15 minutes while busy, then 30 minutes,
// hourly and every 3 hours as it goes quiet), or stopped true after a week
// with no event, agent call or page visit (the next one starts it again).
// A repository the sweep hasn't seen yet is busy: its pace starts now.
func (s *Server) SetupPace(repo string) (every time.Duration, stopped bool) {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	p := s.repoSweepLocked(q, strings.ToLower(repo), now)
	if p == nil {
		return s.checkRound(), false
	}
	return paceEvery(*p, now, s.checkRound())
}

// repoSweepLocked returns key's pace, made on first sight, or nil when the
// cap is reached. Called with q.mu held.
func (s *Server) repoSweepLocked(q *checkQueue, key string, now time.Time) *repoSweep {
	return dispatch.PaceOf(&q.paces, key, now, repoSweepMax, sweepStopAfter,
		func(p *repoSweep) time.Time { return p.active },
		func(now time.Time) *repoSweep { return &repoSweep{active: now} })
}

// noteEventLocked notes an event about pull request pr of repo: the
// repository is active (its sweep starts again if it had stopped) and the
// pull request's last check is older than it. Called with q.mu held.
func (s *Server) noteEventLocked(repo string, pr int) {
	q := s.queue()
	now := s.Now()
	if p := s.repoSweepLocked(q, strings.ToLower(repo), now); p != nil {
		p.active = now
		p.notBefore = time.Time{} // an event: due at once
	}
	q.markPullLocked(repo, pr) // its repository with it
	if q.events == nil {
		q.events = map[string]time.Time{}
	}
	if len(q.events) >= repoSweepMax {
		for k, at := range q.events {
			if now.Sub(at) >= checkKeep {
				delete(q.events, k)
			}
		}
		if len(q.events) >= repoSweepMax {
			// Still full: drop the oldest tenth (one pass for many
			// events, not one per event), never the recent ones.
			type kv struct {
				k  string
				at time.Time
			}
			all := make([]kv, 0, len(q.events))
			for k, at := range q.events {
				all = append(all, kv{k, at})
			}
			slices.SortFunc(all, func(a, b kv) int { return a.at.Compare(b.at) })
			for _, e := range all[:len(all)-repoSweepMax*9/10] {
				delete(q.events, e.k)
			}
		}
	}
	q.events[checkKey(repo, pr)] = now
}

// noteRepoActive notes an agent call or a page visit for repo: the
// repository is active for the sweep's pace, and its sweep starts again if
// it had stopped (#3533). It doesn't touch any pull request's last event.
func (s *Server) noteRepoActive(repo string) {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	if p := s.repoSweepLocked(q, strings.ToLower(repo), now); p != nil {
		p.active = now
		p.notBefore = time.Time{} // an agent call or a visit: due at once
		q.markRepoLocked(repo)
	}
	q.mu.Unlock()
	s.wakeSweep(repo)
}

// sweepRepoDue reports whether the sweep lists repo now, on its own pace.
func (s *Server) sweepRepoDue(repo string) bool {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	rk := strings.ToLower(repo)
	_, known := q.paces[rk]
	p := s.repoSweepLocked(q, rk, now)
	if p == nil {
		return true // no pace kept: the busy pace
	}
	round := s.checkRound()
	if spread := q.sweepSpread; spread != nil && !known && p.listed.IsZero() {
		// The sweep itself made this pace (no event, agent call, visit or
		// saved fact came first): list it at a random point of the first
		// round, so a new copy doesn't list every repository at once. An
		// event, agent call or visit makes it due at once (clearNotBefore).
		p.notBefore = now.Add(spread(round))
	}
	every, stopped := paceEvery(*p, now, round)
	if stopped || now.Before(p.notBefore) {
		return false
	}
	// Rounds come between half and one and a half of a round: a repository
	// is due a little early rather than a whole round late.
	return p.listed.IsZero() || now.Sub(p.listed) >= every-round/2
}

// noteListed notes that the sweep listed repo's pull requests, agents of
// which were open or not; open is every open one (the saved facts of the
// others are deleted).
func (s *Server) noteListed(repo string, busy bool, open []int) {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	if p := s.repoSweepLocked(q, strings.ToLower(repo), now); p != nil {
		p.listed, p.busy = now, busy
	}
	if d := q.markRepoLocked(repo); d != nil {
		d.open, d.openKnown = open, true
	}
}

// SweepFactStore keeps the merge-check sweep's facts in the database
// (store.DB), so a new server copy or a restart starts from them (#3697):
// each repository's pace and each open pull request's last check and
// event.
type SweepFactStore interface {
	SweepFacts(ctx context.Context, repo string, most int) (store.SweepRepo, []store.SweepPull, error)
	SaveSweepFacts(ctx context.Context, b store.SweepBatch) error
}

const (
	// sweepSaveEvery is how often the changed sweep facts are saved: one
	// write per repository a round, never on an event's or a check's path.
	sweepSaveEvery = 10 * time.Second
	// sweepFactsWait is how long reading or saving them may take.
	sweepFactsWait = 10 * time.Second
	// sweepDirtyMax caps the changes waiting to be saved; past it they are
	// dropped and every saved pull request's row is deleted at the next
	// save (fail closed: no copy skips a check on facts that may be out of
	// date).
	sweepDirtyMax = repoSweepMax + 10*checkQueued
	// sweepSavedMax caps the saved pull requests' checks kept in memory.
	sweepSavedMax = 10 * checkQueued
)

// sweepFacts is the merge check's side of the saved sweep facts. Guarded
// by checkQueue.mu, except saveMu, held while a save runs.
type sweepFacts struct {
	db SweepFactStore
	// read: the repositories (lower case) whose saved facts were read;
	// bounded by repoSweepMax.
	read *listcache.LRU[string, bool]
	// saved: pull requests' saved last checks ("repo#pr"), used only while
	// no check here replaced them (checkQueue.last); bounded.
	saved map[string]savedPull
	// dirtyRepos: repositories (lower case) whose pace or pull requests
	// changed since the last save, with the open pull requests last listed;
	// dirtyPulls: pull requests whose check or event changed ("repo#pr").
	dirtyRepos map[string]*dirtyRepo
	dirtyPulls map[string]pullRef
	// forgetAll: changes were dropped, so the next save deletes every
	// saved pull request's row.
	forgetAll bool
	saveMu    sync.Mutex
	// start picks where in the first round a repository with nothing
	// saved is listed, below its argument (rand.N; tests set it).
	start func(time.Duration) time.Duration
}

// dirtyRepo is one repository's changes waiting to be saved.
type dirtyRepo struct {
	repo      string
	open      []int
	openKnown bool
}

// pullRef names one pull request.
type pullRef struct {
	repo string
	pr   int
}

// savedPull is a pull request's last check as saved (store.SweepPull).
type savedPull struct {
	// repo and pr name the pull request, as the saved facts were read for
	// it (recheckCIWaits queues one still waiting for CI).
	repo    string
	pr      int
	head    string
	checked time.Time
	ciSince time.Time
	failed  bool
	event   time.Time
}

// pace is how long after its check a saved check may stand with no event:
// as quietFor, but one round for a failure (the sweep tries those again
// soon, sweepDue).
func (v savedPull) pace(now time.Time, round time.Duration) time.Duration {
	switch {
	case v.failed:
		return round
	case !v.ciSince.IsZero():
		return ciWaitEvery(now.Sub(v.ciSince))
	}
	return sweepBackstop
}

// fresh reports whether a pull request whose head is head now needn't be
// checked again because of v: v was decided on that same head, after the
// last event (event, as known here, and v's own), within its pace. A
// saved check of any other head never counts.
func (v savedPull) fresh(head string, event, now time.Time, round time.Duration) bool {
	if head == "" || v.head != head || v.checked.IsZero() || v.event.After(v.checked) || event.After(v.checked) {
		return false
	}
	d := now.Sub(v.checked)
	return d >= 0 && d < v.pace(now, round)
}

// KeepSweepFacts makes the sweep save its facts in db and read them back,
// so a new server copy or a restart doesn't check every open pull request
// again (#3697). Call it before StartChecks. Without it (no database), or
// while db fails, the sweep works from memory alone: a repository it
// knows nothing of gets the busy pace and its pull requests are checked.
func (s *Server) KeepSweepFacts(db SweepFactStore) {
	q := s.queue()
	q.mu.Lock()
	q.facts.db = db
	q.mu.Unlock()
}

// markRepoLocked notes that repo's pace changed, to be saved. Called with
// q.mu held.
func (q *checkQueue) markRepoLocked(repo string) *dirtyRepo {
	f := &q.facts
	if f.db == nil {
		return nil
	}
	rk := strings.ToLower(repo)
	if d := f.dirtyRepos[rk]; d != nil {
		return d
	}
	if f.dirtyRepos == nil {
		f.dirtyRepos = map[string]*dirtyRepo{}
	}
	if len(f.dirtyRepos) >= sweepDirtyMax {
		f.dropDirtyLocked()
	}
	d := &dirtyRepo{repo: repo}
	f.dirtyRepos[rk] = d
	return d
}

// markPullLocked notes that pull request pr of repo had a check or an
// event, to be saved. Called with q.mu held.
func (q *checkQueue) markPullLocked(repo string, pr int) {
	f := &q.facts
	if f.db == nil {
		return
	}
	if len(f.dirtyPulls) >= sweepDirtyMax {
		f.dropDirtyLocked()
	}
	if f.dirtyPulls == nil {
		f.dirtyPulls = map[string]pullRef{}
	}
	f.dirtyPulls[checkKey(repo, pr)] = pullRef{repo: repo, pr: pr}
	q.markRepoLocked(repo)
}

// dropDirtyLocked drops the changes waiting (too many: the database has
// been failing), so the next save deletes every saved pull request's row
// rather than leave one that may miss an event.
func (f *sweepFacts) dropDirtyLocked() {
	f.dirtyRepos, f.dirtyPulls, f.forgetAll = nil, nil, true
}

// noteCheckLocked notes the check just decided on pull request pr of repo
// (checkQueue.last): it replaces the saved one, and is to be saved.
// Called with q.mu held.
func (q *checkQueue) noteCheckLocked(repo string, pr int) {
	delete(q.facts.saved, checkKey(repo, pr))
	q.markPullLocked(repo, pr)
}

// loadSweepFacts reads repo's saved sweep facts, once per repository, and
// merges them with what this copy knows: the later of each time wins. A
// repository with nothing saved is listed at a random point of its first
// round (not all at once on a new copy); one with a saved pull request due
// (an event after its check, or its pace past) is listed at once. When the
// read fails, nothing changes (the busy pace, and every pull request
// checked) and it is read again next time.
func (s *Server) loadSweepFacts(ctx context.Context, repo string) {
	q := s.queue()
	rk := strings.ToLower(repo)
	q.mu.Lock()
	db := q.facts.db
	read := false
	if q.facts.read != nil {
		_, read = q.facts.read.Get(rk)
	}
	q.mu.Unlock()
	if db == nil || read {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, sweepFactsWait)
	saved, pulls, err := db.SweepFacts(rctx, repo, checkQueued)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Debug("merge check sweep: couldn't read the saved facts; working from memory", "repo", repo, "err", err)
		}
		return
	}
	now, round := s.Now(), s.checkRound()
	q.mu.Lock()
	defer q.mu.Unlock()
	f := &q.facts
	if f.read == nil {
		f.read = listcache.NewLRU[string, bool](repoSweepMax, repoSweepMax, ownerOf)
	}
	f.read.Put(rk, true)
	due := false
	for _, sp := range pulls {
		k := checkKey(repo, sp.Number)
		if _, ok := q.last[k]; ok {
			continue // checked here since: that one counts
		}
		v := savedPull{repo: repo, pr: sp.Number, head: sp.Head, checked: sp.CheckedAt, ciSince: sp.CISince, failed: sp.Failed, event: sp.EventAt}
		if !v.fresh(v.head, q.events[k], now, round) {
			due = true
		}
		if f.saved == nil {
			f.saved = map[string]savedPull{}
		}
		if len(f.saved) < sweepSavedMax {
			f.saved[k] = v
		}
	}
	_, known := q.paces[rk]
	p := s.repoSweepLocked(q, rk, now)
	if p == nil {
		return // no pace kept: the busy pace
	}
	switch {
	case !saved.Found:
		if p.listed.IsZero() && p.notBefore.IsZero() {
			// Nothing saved: listed at a random point of the first round,
			// so a new copy doesn't list every such repository at once.
			start := f.start
			if start == nil {
				start = rand.N[time.Duration]
			}
			p.notBefore = now.Add(start(round))
		}
		return
	case !known:
		p.active, p.listed, p.busy = saved.Active, saved.Listed, saved.Busy
	default:
		if saved.Active.After(p.active) {
			p.active = saved.Active
		}
		if saved.Listed.After(p.listed) {
			p.listed, p.busy = saved.Listed, saved.Busy
		}
	}
	if due {
		p.listed = time.Time{} // a saved pull request is due: list it now
	}
}

// savedFreshLocked reports whether pull request p of repo needn't be checked
// again because of its saved last check (savedPull.fresh), when no check
// here replaced it. Called with q.mu held.
func (s *Server) savedFreshLocked(q *checkQueue, repo string, p github.PullRequest, now time.Time) bool {
	k := checkKey(repo, p.Number)
	if _, ok := q.last[k]; ok {
		return false
	}
	v, ok := q.facts.saved[k]
	return ok && v.fresh(p.Head.SHA, q.events[k], now, s.checkRound())
}

// savedFresh is savedFreshLocked, taking q.mu.
func (s *Server) savedFresh(repo string, p github.PullRequest) bool {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	defer q.mu.Unlock()
	return s.savedFreshLocked(q, repo, p, now)
}

// SaveSweepFacts saves the sweep facts changed since the last save: each
// changed repository's pace, its pull requests' last checks and events,
// and which are still open. It deletes repositories quiet past
// sweepStopAfter and keeps the caps. When the save fails, the changes are
// kept to save next time (bounded: sweepDirtyMax). It returns at once
// without KeepSweepFacts or with nothing changed. main calls it at
// shutdown; StartChecks every sweepSaveEvery.
func (s *Server) SaveSweepFacts(ctx context.Context) error {
	q := s.queue()
	q.facts.saveMu.Lock()
	defer q.facts.saveMu.Unlock()
	return s.saveSweepFactsHeld(ctx)
}

// saveSweepFactsSoon runs SaveSweepFacts in the background, unless a save
// is running now.
func (s *Server) saveSweepFactsSoon(ctx context.Context) {
	q := s.queue()
	q.mu.Lock()
	on := q.facts.db != nil
	q.mu.Unlock()
	if !on || !q.facts.saveMu.TryLock() {
		return
	}
	s.goBackground("merge check sweep facts", func() {
		defer q.facts.saveMu.Unlock()
		if err := s.saveSweepFactsHeld(ctx); err != nil && ctx.Err() == nil {
			s.Log.Debug("merge check sweep: couldn't save its facts; trying again", "err", err)
		}
	})
}

// saveSweepFactsHeld is SaveSweepFacts, with facts.saveMu held.
func (s *Server) saveSweepFactsHeld(ctx context.Context) error {
	q := s.queue()
	now := s.Now()
	q.mu.Lock()
	f := &q.facts
	db := f.db
	if db == nil {
		q.mu.Unlock()
		return nil
	}
	repos, pulls, forgetAll := f.dirtyRepos, f.dirtyPulls, f.forgetAll
	f.dirtyRepos, f.dirtyPulls, f.forgetAll = nil, nil, false
	b := store.SweepBatch{ForgetAllPulls: forgetAll, StopBefore: now.Add(-sweepStopAfter), MostRepos: repoSweepMax, MostPulls: checkQueued}
	byRepo := map[string]int{}
	for rk, d := range repos {
		sv := store.SweepSave{Repo: rk, Active: now, Open: d.open, OpenKnown: d.openKnown}
		if p := q.paces[rk]; p != nil {
			sv.Active, sv.Listed, sv.Busy = p.active, p.listed, p.busy
		}
		byRepo[rk] = len(b.Saves)
		b.Saves = append(b.Saves, sv)
	}
	for k, r := range pulls {
		i, ok := byRepo[strings.ToLower(r.repo)]
		if !ok {
			continue // never: a pull request's repository is marked with it
		}
		sp := store.SweepPull{Number: r.pr, EventAt: q.events[k]}
		if l, ok := q.last[k]; ok {
			sp.Head, sp.CheckedAt, sp.CISince, sp.Failed = l.head, l.checkedAt(), l.ciSince, l.status == "failure"
		}
		b.Saves[i].Pulls = append(b.Saves[i].Pulls, sp)
	}
	q.mu.Unlock()
	if len(b.Saves) == 0 && !forgetAll {
		return nil
	}
	sctx, cancel := context.WithTimeout(ctx, sweepFactsWait)
	err := db.SaveSweepFacts(sctx, b)
	cancel()
	if err == nil {
		return nil
	}
	// Not saved: keep the changes for the next save, with any made since.
	q.mu.Lock()
	defer q.mu.Unlock()
	if forgetAll {
		f.forgetAll = true
	}
	for _, r := range pulls {
		q.markPullLocked(r.repo, r.pr)
	}
	for _, d := range repos {
		if cur := q.markRepoLocked(d.repo); cur != nil && !cur.openKnown && d.openKnown {
			cur.open, cur.openKnown = d.open, true
		}
	}
	return err
}

// openPulls lists repo's open pull requests, within a minute.
func (s *Server) openPulls(ctx context.Context, repo string) ([]github.PullRequest, error) {
	owner, name, _ := strings.Cut(repo, "/")
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	return s.GitHub.OpenPulls(ctx, owner, name)
}

// sweepBackoffMax is the most rounds in a row the sweep skips a pull
// request whose check keeps failing on the same head.
const sweepBackoffMax = 7

// sweepFail is how the sweep backs off one pull request whose last check
// here failed on head: it was queued fails times on it, and skips wait
// more rounds.
type sweepFail struct {
	head  string
	fails int
	wait  int
}

// sweepDue is the agent pull requests of repo (prs) a sweep round queues:
// all, except those whose last check here was decided on their listed head
// within half a round (checkRound), which the in-memory sweep and webhooks
// already cover, and those whose last check posted here failed on their
// current head, which are queued in one round, then skipped for 1, 3, then
// sweepBackoffMax rounds each time. Webhooks still queue them at once on
// any change they report. Entries of pull requests no longer open, or no
// longer failing, are dropped, and the whole memory is bounded. next is
// the backoff of each failing pull request in due once it is queued:
// queueSwept keeps it only for those it really queues, so one the round
// cuts off is due again next round.
func (s *Server) sweepDue(repo string, prs []github.PullRequest) (due []github.PullRequest, next map[int]sweepFail) {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	rk := strings.ToLower(repo)
	old := q.sweepFails[rk]
	cur := map[int]sweepFail{}
	now, fresh := s.Now(), s.checkRound()/2
	for _, p := range prs {
		if s.savedFreshLocked(q, repo, p, now) {
			continue // checked on this head by an earlier copy, within its pace (#3697)
		}
		l, ok := q.last[checkKey(repo, p.Number)]
		if ok && p.Head.SHA != "" && l.head == p.Head.SHA && l.status != "failure" {
			// Checked on this head since its last event: only the backstop
			// (an event no webhook reports, or for a check waiting for CI a
			// lost one: quietFor) makes it due again.
			at := l.decided
			if at.IsZero() {
				at = l.at
			}
			if ev, seen := q.events[checkKey(repo, p.Number)]; (!seen || !ev.After(at)) && now.Sub(at) < l.quietFor(now) {
				continue
			}
		}
		if !ok || l.status != "failure" || p.Head.SHA == "" || !strings.HasPrefix(l.key, p.Head.SHA+"|") {
			if ok && p.Head.SHA != "" && l.head == p.Head.SHA && !l.decided.IsZero() {
				if d := now.Sub(l.decided); d >= 0 && d < fresh && !q.events[checkKey(repo, p.Number)].After(l.decided) {
					continue // just decided on this head
				}
			}
			due = append(due, p)
			continue
		}
		f := old[p.Number]
		if f.head != p.Head.SHA {
			f = sweepFail{head: p.Head.SHA}
		}
		if f.wait > 0 {
			f.wait--
			cur[p.Number] = f
			continue
		}
		cur[p.Number] = f
		if next == nil {
			next = map[int]sweepFail{}
		}
		f.fails++
		f.wait = min(1<<f.fails-1, sweepBackoffMax)
		next[p.Number] = f
		due = append(due, p)
	}
	if q.sweepFails == nil || len(q.sweepFails) > checkQueued {
		q.sweepFails = map[string]map[int]sweepFail{}
	}
	if len(cur) == 0 {
		delete(q.sweepFails, rk)
	} else {
		q.sweepFails[rk] = cur
	}
	return due, next
}

// queueSwept queues up to most of prs, repo's agent pull requests in the
// order listed, starting at the place the last round cut repo off
// (sweepPos) and wrapping round. cut is true when most stopped it: repo
// then keeps the place to start at next time. The backoff of each failing
// pull request it queues moves on to next's (sweepDue). It returns how
// many it queued.
func (s *Server) queueSwept(repo string, prs []github.PullRequest, most int, next map[int]sweepFail) (done int, cut bool) {
	q := s.queue()
	rk := strings.ToLower(repo)
	q.mu.Lock()
	start := q.sweepPos[rk]
	q.mu.Unlock()
	if start >= len(prs) {
		start = 0
	}
	var jobs []checkJob
	for k := range prs {
		if len(jobs) >= most {
			cut = true
			start = (start + k) % len(prs)
			break
		}
		p := prs[(start+k)%len(prs)]
		jobs = append(jobs, checkJob{repo: repo, pr: p.Number, at: s.Now()})
	}
	q.mu.Lock()
	if cut {
		if q.sweepPos == nil || len(q.sweepPos) > checkQueued {
			q.sweepPos = map[string]int{}
		}
		q.sweepPos[rk] = start
	} else {
		delete(q.sweepPos, rk)
	}
	for _, j := range jobs {
		f, ok := next[j.pr]
		if !ok {
			continue
		}
		if q.sweepFails == nil {
			q.sweepFails = map[string]map[int]sweepFail{}
		}
		if q.sweepFails[rk] == nil {
			q.sweepFails[rk] = map[int]sweepFail{}
		}
		q.sweepFails[rk][j.pr] = f
	}
	q.mu.Unlock()
	for _, j := range jobs {
		s.forgetPR(j.repo, j.pr)
		s.putFrom(j, false, false) // the sweep isn't an event
	}
	return len(jobs), cut
}
