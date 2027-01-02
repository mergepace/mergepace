package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/safe"
)

// checksOn reports whether Mergepace posts its check: it needs the GitHub
// App (checks are written with installation tokens).
func (s *Server) checksOn() bool { return s.App != nil }

func (s *Server) queue() *checkQueue {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.checks == nil {
		s.checks = &checkQueue{due: map[string]checkJob{}, running: map[string]bool{}, off: map[string]time.Time{},
			last: map[string]postedCheck{}, force: listcache.NewLRU[string, bool](checkQueued, checkQueued, ownerOf), phases: listcache.NewLRU[string, seenPhase](phasesMax, phasesMax, phaseOwner), wake: make(chan struct{}, 1), lookups: make(chan struct{}, 4),
			listing: map[string]bool{}, ctx: context.Background()}
	}
	return s.checks
}

// queueCheck asks for pull request pr of repo to be checked again soon.
func (s *Server) queueCheck(repo string, pr int) { s.queueCheckAfter(repo, pr, checkDelay) }

// HostEvent checks the change an event of a repository on another host is about.
// The host names no change for the runs of a branch: then it is the open ones
// with that commit.
func HostEvent(s *Server, repo string, about codehost.Event) {
	s.noteRepoActive(repo)
	switch {
	case about.Change > 0:
		s.queueCheck(repo, about.Change)
	case about.SHA != "":
		s.goBackground("merge check: a commit's changes", func() {
			open, err := s.openPulls(context.Background(), repo)
			if err != nil {
				s.Log.Warn("merge check: finding a commit's changes", "repo", repo, "err", err)
				return
			}
			for _, c := range open {
				if c.HeadSHA == about.SHA {
					s.queueCICheck(repo, c.Number)
				}
			}
		})
	}
}

// queueCICheck is queueCheck for an event from CI: a run's jobs finish one
// after another, so it waits for the burst to end (checkBurst).
func (s *Server) queueCICheck(repo string, pr int) { s.queueCheckAfter(repo, pr, checkBurst) }

func (s *Server) queueCheckAfter(repo string, pr int, delay time.Duration) {
	s.dropAnswer(repo, pr) // the pull request changed: its kept decision is old
	if !s.checksOn() || pr <= 0 || !validRepo(repo) {
		return
	}
	s.forgetPR(repo, pr)
	if s.CheckDelay != 0 {
		delay = s.CheckDelay
	}
	s.putFrom(checkJob{repo: repo, pr: pr, at: s.Now().Add(delay)}, false, true)
}

// recheckHold asks for pull request pr's check to be posted again soon
// because whether it is on hold changed (checkHeld reads the dispatcher's
// reading when the check runs). Unlike queueCheck, the pull request didn't
// change, so its kept decision stays for the dispatcher.
func (s *Server) recheckHold(repo string, pr int) {
	if !s.checksOn() || pr <= 0 || !validRepo(repo) {
		return
	}
	delay := s.CheckDelay
	if delay == 0 {
		delay = checkDelay
	}
	s.schedule(checkJob{repo: repo, pr: pr, at: s.Now().Add(delay)})
}

func checkKey(repo string, pr int) string { return strings.ToLower(repo) + "#" + fmt.Sprint(pr) }

// schedule puts j in the queue (a later event for the same pull request
// moves it; it is never run twice at once).
func (s *Server) schedule(j checkJob) { s.put(j, false) }

// scheduleRetry puts j back in the queue to try again at j.at, after its
// check couldn't run or failed. A job for the same pull request queued
// meanwhile for sooner (a new event while it ran) keeps its sooner time.
func (s *Server) scheduleRetry(j checkJob) { s.put(j, true) }

// put is schedule and scheduleRetry: keepSooner keeps a queued job's time
// when it is sooner than j's. It reports false when the queue was full
// and j was dropped.
func (s *Server) put(j checkJob, keepSooner bool) bool {
	return s.putFrom(j, keepSooner, false)
}

// putFrom is put; event says j comes from a real event (a webhook, an
// approval, a merge: queueCheckAfter, queueCheckWait), not a retry, the
// sweeps or another timer of our own, which makes the repository busy for the sweep's pace and the
// pull request's last check old (noteEvent).
func (s *Server) putFrom(j checkJob, keepSooner, event bool) bool {
	q := s.queue()
	key := checkKey(j.repo, j.pr)
	q.mu.Lock()
	if event {
		s.noteEventLocked(j.repo, j.pr)
	}
	if j.first.IsZero() {
		j.first = s.Now()
	}
	j.event = j.event || event
	if old, ok := q.due[key]; ok {
		j.event = j.event || old.event
		if old.tries > j.tries {
			j.tries = old.tries
		}
		if !old.first.IsZero() {
			j.first = old.first
		}
		if !keepSooner && j.at.After(j.first.Add(checkBurstMax)) {
			j.at = j.first.Add(checkBurstMax) // a burst never holds a check back for long
		}
		if keepSooner && old.at.Before(j.at) {
			j.at = old.at
		}
	} else if len(q.due) >= checkQueued {
		logIt := s.Now().Sub(q.fullLog) > time.Minute
		if logIt {
			q.fullLog = s.Now()
		}
		q.mu.Unlock()
		if logIt {
			s.Log.Warn("merge check: too many pull requests waiting; later ones wait for their next event", "repo", j.repo)
		}
		return false
	}
	if at, limited := q.limitedLocked(key, s.Now()); limited && j.at.Before(at) {
		j.at = at // waits for the rate limit to reset: an event can't make it ask sooner
	}
	q.due[key] = j
	q.mu.Unlock()
	select {
	case q.wake <- struct{}{}:
	default:
	}
	s.wakeChecks(j.at)
	if event {
		s.wakeSweep(j.repo)
	}
	return true
}

// mainTurned is what follows main_red or main_green being recorded for
// repo: cached decisions are dropped, its open pull requests checked again
// and the pull requests the brake held there looked at again
// (brakeRecheck, this repository only), once, rather than at the next
// sweep.
func (s *Server) mainTurned(repo string) {
	s.afterBrake(repo)
	q := s.queue()
	q.mu.Lock()
	ctx := q.ctx
	q.mu.Unlock()
	if ctx != nil {
		s.brakeBackground(ctx, repo)
	}
}

// brakeBackground runs brakeRecheck in the background and counts it in the
// queue until it ends, so SettleChecks doesn't return while it still reads
// the git host (its calls would fall in this window or the next).
func (s *Server) brakeBackground(ctx context.Context, repo string) {
	q := s.queue()
	q.mu.Lock()
	q.brakes++
	q.mu.Unlock()
	s.goBackground("merge brake", func() {
		defer func() {
			q.mu.Lock()
			q.brakes--
			q.mu.Unlock()
			s.checkEnded()
		}()
		s.brakeRecheck(ctx, repo)
	})
}

// queueRepoChecks checks every open pull request of repo again soon (its
// rules or its security alerts changed, or the server just started). It
// waits for a free lookup slot and retries a failed listing, so the
// re-check isn't lost.
func (s *Server) queueRepoChecks(repo string) { s.queueRepoChecksFor(repo, false) }

// queueRepoChecksFor is queueRepoChecks; startup says the server just
// started: the pull requests are then queued spread over time and not as
// events (queueStartupCheck).
func (s *Server) queueRepoChecksFor(repo string, startup bool) {
	s.dropAnswers(repo) // the rules or the alerts changed
	if !s.checksOn() || !validRepo(repo) {
		return
	}
	q := s.queue()
	key := strings.ToLower(repo)
	q.mu.Lock()
	if q.listing[key] {
		q.mu.Unlock()
		return // already being listed
	}
	q.listing[key] = true
	stop := q.ctx
	q.mu.Unlock()
	safe.Go("merge check: listing", func() {
		defer func() {
			q.mu.Lock()
			delete(q.listing, key)
			q.mu.Unlock()
		}()
		for try := 1; try <= 5; try++ {
			if try > 1 {
				select {
				case <-time.After(s.backoff(try - 1)):
				case <-stop.Done():
					return
				}
			}
			select {
			case q.lookups <- struct{}{}:
			case <-stop.Done():
				return
			}
			var prs []codehost.Change
			err := errListPanicked
			// The slot is given back even when the listing panics.
			safe.Do("merge check: listing", func() { prs, err = s.openPulls(stop, repo) })
			<-q.lookups
			s.drainLookups()
			if err != nil {
				s.Log.Warn("merge check: listing open pull requests; trying again", "repo", repo, "err", err)
				continue
			}
			if startup {
				s.loadSweepFacts(stop, repo)
			}
			var kept []int
			for i, p := range prs {
				if i == checkSweep {
					break
				}
				if startup {
					if s.savedFresh(repo, p) {
						kept = append(kept, p.Number)
						continue // checked on this head by an earlier copy, within its pace (#3697)
					}
					s.queueStartupCheck(repo, p.Number)
				} else {
					s.queueCheck(repo, p.Number)
				}
			}
			if startup {
				s.reconcileHeld(stop, repo, kept) // reconcile.go
			}
			return
		}
	})
}

// errListPanicked is a listing of open pull requests that panicked: tried
// again as for any failed listing.
var errListPanicked = errors.New("listing open pull requests panicked")

// forgetPosted makes the next check of a pull request post its result
// even if unchanged (someone asked to re-run it), including when a check is
// being made right now.
func (s *Server) forgetPosted(repo string, pr int) {
	q := s.queue()
	q.mu.Lock()
	q.force.Put(checkKey(repo, pr), true) // full: the oldest of the busiest organization goes
	q.mu.Unlock()
}

// queueCommitChecks checks the open pull requests whose head is sha. The
// pull requests found for a commit are kept for commitPullsFor, so a burst
// of CI status events on it makes one lookup. An empty answer isn't kept:
// CI often reports on a commit before its pull request is opened, or
// before the code host links the new head to it, so the next event looks
// again. The lookup is a merge check's call: urgent, so it is made even
// when the budget is nearly used up.
func (s *Server) queueCommitChecks(repo, sha string) {
	s.dropHeadAnswers(repo, sha) // CI changed: decisions for that commit are old
	if !s.checksOn() || sha == "" || !validRepo(repo) {
		return
	}
	q := s.queue()
	key := strings.ToLower(repo) + "@" + sha
	now := s.Now()
	q.mu.Lock()
	if c, ok := q.commits[key]; ok && commitFresh(now, c.at) {
		q.mu.Unlock()
		if c.busy {
			return // the lookup being made queues what it finds after this event
		}
		for _, n := range c.prs {
			s.queueCICheck(repo, n)
		}
		return
	}
	select {
	case q.lookups <- struct{}{}:
	default:
		q.waitLookupLocked(key, repo, sha) // busy: looked up as soon as a slot frees
		q.mu.Unlock()
		return
	}
	s.startLookupLocked(q, repo, sha, key, now)
}

// waitLookupLocked keeps repo@sha to look up when a slot frees (q.mu held):
// one entry per commit, so a burst on one head makes one read, and at most
// checkQueued, the oldest dropped first (the sweep catches those up).
func (q *checkQueue) waitLookupLocked(key, repo, sha string) {
	for _, w := range q.waiting {
		if w.key == key {
			return
		}
	}
	if len(q.waiting) >= checkQueued {
		q.waiting = q.waiting[1:]
	}
	q.waiting = append(q.waiting, waitingLookup{key: key, repo: repo, sha: sha})
}

// drainLookups starts the commit lookups that waited for a slot, as many
// as there are slots free. Call it after giving a slot back.
func (s *Server) drainLookups() {
	q := s.queue()
	for {
		q.mu.Lock()
		if len(q.waiting) == 0 {
			q.mu.Unlock()
			return
		}
		select {
		case q.lookups <- struct{}{}:
		default:
			q.mu.Unlock()
			return // still busy: the next slot to free comes back here
		}
		w := q.waiting[0]
		q.waiting = q.waiting[1:]
		now := s.Now()
		if c, ok := q.commits[w.key]; ok && commitFresh(now, c.at) {
			q.mu.Unlock() // an event since found it
			<-q.lookups
			if !c.busy {
				for _, n := range c.prs {
					s.queueCICheck(w.repo, n)
				}
			}
			continue
		}
		s.startLookupLocked(q, w.repo, w.sha, w.key, now)
	}
}

// startLookupLocked looks up the pull requests of repo@sha in the
// background, with a lookup slot already held, and unlocks q.mu.
func (s *Server) startLookupLocked(q *checkQueue, repo, sha, key string, now time.Time) {
	q.keepCommitLocked(key, commitPulls{at: now, busy: true}, now)
	q.mu.Unlock()
	s.goBackground("merge check lookup", func() {
		defer func() {
			<-q.lookups
			s.drainLookups()
		}()
		found := false
		defer func() {
			if found {
				return
			}
			q.mu.Lock() // not found: the next event looks again
			if c, ok := q.commits[key]; ok && c.busy && c.at.Equal(now) {
				delete(q.commits, key)
			}
			q.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(integration.WithPriority(integration.WithCaller(context.Background(), "merge check"), integration.Urgent), 30*time.Second)
		defer cancel()
		owner, name, _ := strings.Cut(repo, "/")
		prs, err := s.GitHub.PullsForCommit(ctx, owner, name, sha)
		if err != nil {
			s.Log.Warn("merge check: finding pull requests for a commit", "repo", repo, "err", err)
			return
		}
		found = len(prs) > 0 // none yet: not kept, the next event looks again
		if found {
			q.mu.Lock()
			if c, ok := q.commits[key]; ok && c.busy && c.at.Equal(now) {
				q.commits[key] = commitPulls{at: now, prs: prs}
			}
			q.mu.Unlock()
		}
		for _, n := range prs {
			s.queueCICheck(repo, n)
		}
	})
}

// notePullHeadLocked adds pr to the pull requests kept for repo@sha, when
// a check decided pr on head sha (q.mu held): a kept lookup made before the
// pull request showed up then still queues it. Nothing is kept anew.
func (q *checkQueue) notePullHeadLocked(repo, sha string, pr int) {
	if sha == "" {
		return
	}
	key := strings.ToLower(repo) + "@" + sha
	c, ok := q.commits[key]
	if !ok || c.busy || slices.Contains(c.prs, pr) {
		return // a lookup in flight finds it, or it's already listed
	}
	c.prs = append(slices.Clone(c.prs), pr)
	q.commits[key] = c
}

// commitFresh reports whether pull requests found for a commit at at are
// still kept at now. A time after now (the clock went back) isn't.
func commitFresh(now, at time.Time) bool {
	d := now.Sub(at)
	return d >= 0 && d < commitPullsFor
}

// keepCommitLocked keeps c for key (q.mu held). At checkQueued commits,
// those no longer fresh go first, then the oldest.
func (q *checkQueue) keepCommitLocked(key string, c commitPulls, now time.Time) {
	if q.commits == nil {
		q.commits = map[string]commitPulls{}
	}
	if _, ok := q.commits[key]; !ok && len(q.commits) >= checkQueued {
		for k, o := range q.commits {
			if !commitFresh(now, o.at) {
				delete(q.commits, k)
			}
		}
		for len(q.commits) >= checkQueued {
			oldest, first := "", true
			var at time.Time
			for k, o := range q.commits {
				if first || o.at.Before(at) {
					oldest, at, first = k, o.at, false
				}
			}
			delete(q.commits, oldest)
		}
	}
	q.commits[key] = c
}
