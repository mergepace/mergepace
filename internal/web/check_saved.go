package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/store"
)

// LockRechecks makes queueing a repository's pull requests after a
// settings change run on one server copy at a time (a database advisory
// lock per repository). Without it (one copy, no database) every recheck
// runs.
func (s *Server) LockRechecks(lock RecheckLock) {
	q := s.queue()
	q.mu.Lock()
	q.recheckLock = lock
	q.mu.Unlock()
}

// errChecksOff is a hold that can't be posted while the code host refuses
// Mergepace's check (offFor): the recheck stays queued for later.
var errChecksOff = errors.New("the code host refuses Mergepace's check for now")

// errRecheckBusy: another server copy is queueing the repository's pull
// requests now. The recheck stays queued and is done again later, since
// that copy's listing may have begun before this change.
var errRecheckBusy = errors.New("another server copy is rechecking this repository now")

// errYesUnavailable: the database that keeps the "may merge" results
// posted isn't connected, so they can't all be found.
var errYesUnavailable = errors.New("the database isn't connected")

// MergeYesStore keeps each "may merge" result the check posted that is
// still the latest on its pull request (the database), so the recheck
// after a change holds every one in scope, whichever server copy posted it
// and after a restart (store.DB).
type MergeYesStore interface {
	SaveMergeYes(ctx context.Context, repo string, pr int, head, settings string) error
	ForgetMergeYes(ctx context.Context, repo string, pr int, head string, upTo time.Time) error
	ForgetMergeYesExcept(ctx context.Context, repo string, open []int) error
	MergeYesIn(ctx context.Context, repo string, limit int) ([]store.MergeYes, error)
	MergeYesAfter(ctx context.Context, repo string, pr, limit int) ([]store.MergeYes, error)
}

// KeepMergeYes makes the check save each "may merge" result in db before
// it posts it. db gives nil while the database isn't connected: then no
// "may merge" is posted (it couldn't be found after a change), the check
// says nothing new and tries again later. Without it (no database) only
// what this copy posted is known.
func (s *Server) KeepMergeYes(db func() MergeYesStore) {
	q := s.queue()
	q.mu.Lock()
	q.yes = db
	q.mu.Unlock()
}

// PostedCheckStore keeps what each pull request's check last posted
// (store.DB), so a restart, a deploy or another server copy doesn't post
// an unchanged result again (#4008).
type PostedCheckStore interface {
	SavePostedCheck(ctx context.Context, c store.PostedCheck) error
	PostedCheckOf(ctx context.Context, repo string, pr int) (store.PostedCheck, bool, error)
}

// KeepPostedChecks makes the check save what it posts in db and read it
// back when this copy has nothing in memory. db gives nil while the
// database isn't connected: then only memory is used, as without it.
func (s *Server) KeepPostedChecks(db func() PostedCheckStore) {
	q := s.queue()
	q.mu.Lock()
	q.posted = db
	q.mu.Unlock()
}

// CheckRunIDStore keeps the check run Mergepace made on each commit
// (store.DB, #2011), so the next post on that commit updates it without
// reading the commit's check runs first, whichever copy posts and after a
// restart. The PostedCheckStore KeepPostedChecks gives has it when it can.
type CheckRunIDStore interface {
	SaveCheckRunID(ctx context.Context, c store.CheckRunID) error
	CheckRunIDOf(ctx context.Context, repo, head string) (store.CheckRunID, bool, error)
	ForgetCheckRunID(ctx context.Context, repo, head string) error
}

// reportByRef posts c on sha of repo (host ID id) with the check run saved
// for that commit, and saves the one it posted. Nothing saved, or a read
// that fails, is a post that looks the run up first, as before.
func reportByRef(ctx context.Context, s *Server, rep codehost.CheckByRef, repo, id, sha string, c codehost.Check) (codehost.CheckState, error) {
	q := s.queue()
	known, err := q.savedRunRef(ctx, repo, sha)
	if err != nil {
		s.Log.Debug("merge check: couldn't read the check run saved for the commit; looking it up", "repo", repo, "err", err)
	}
	prev, posted, err := rep.ReportCheckRef(ctx, id, sha, c, known)
	if err != nil {
		return prev, err
	}
	if err := q.saveRunRef(ctx, repo, sha, codehost.CheckRef{ID: posted, State: c.Valid().State}, s.Now()); err != nil {
		s.Log.Debug("merge check: couldn't save the check run made on the commit; the next post looks it up", "repo", repo, "err", err)
	}
	return prev, nil
}

// runRefStore is the database that keeps check run IDs: nil without one
// (then memory keeps them) or while it isn't connected; on tells which.
func (q *checkQueue) runRefStore() (db CheckRunIDStore, on bool) {
	q.mu.Lock()
	f := q.posted
	q.mu.Unlock()
	if f == nil {
		return nil, false
	}
	p := f()
	if p == nil {
		return nil, true
	}
	db, on = p.(CheckRunIDStore)
	return db, on
}

func runRefKey(repo, sha string) string { return strings.ToLower(repo) + "@" + sha }

// savedRunRef is the check run saved for repo's commit sha: empty when
// none is, or it can't be read now (err says why).
func (q *checkQueue) savedRunRef(ctx context.Context, repo, sha string) (codehost.CheckRef, error) {
	db, on := q.runRefStore()
	if !on {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.runRefs == nil {
			return codehost.CheckRef{}, nil
		}
		r, _ := q.runRefs.Get(runRefKey(repo, sha))
		return r, nil
	}
	if db == nil {
		return codehost.CheckRef{}, errYesUnavailable
	}
	rctx, cancel := context.WithTimeout(ctx, postedReadFor)
	defer cancel()
	c, ok, err := db.CheckRunIDOf(rctx, repo, sha)
	if err != nil || !ok {
		return codehost.CheckRef{}, err
	}
	return codehost.CheckRef{ID: c.Ref, State: codehost.CheckState(c.State)}, nil
}

// saveRunRef saves r as the check run posted on repo's commit sha at now;
// an r with no ID forgets the one saved, so the next post looks it up. A
// save that fails only means one more lookup later.
func (q *checkQueue) saveRunRef(ctx context.Context, repo, sha string, r codehost.CheckRef, now time.Time) error {
	db, on := q.runRefStore()
	if !on {
		q.mu.Lock()
		defer q.mu.Unlock()
		if q.runRefs == nil {
			q.runRefs = listcache.NewLRU[string, codehost.CheckRef](checkQueued, checkQueued, ownerOf)
		}
		if r.ID == "" {
			q.runRefs.Delete(runRefKey(repo, sha))
		} else {
			q.runRefs.Put(runRefKey(repo, sha), r)
		}
		return nil
	}
	if db == nil {
		return errYesUnavailable
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postedReadFor)
	defer cancel()
	if r.ID == "" {
		return db.ForgetCheckRunID(sctx, repo, sha)
	}
	return db.SaveCheckRunID(sctx, store.CheckRunID{Repo: repo, Head: sha, Ref: r.ID, State: string(r.State), Saved: now})
}

// postedReadFor bounds reading or saving a posted check in the database:
// a slow database means posting again, never waiting on it.
const postedReadFor = 2 * time.Second

func (s *Server) postedStore() PostedCheckStore {
	q := s.queue()
	q.mu.Lock()
	f := q.posted
	q.mu.Unlock()
	if f == nil {
		return nil
	}
	return f()
}

// loadPostedCheck fills this copy's memory of what repo#pr's check last
// posted from the database, when memory has none (a restart, a deploy or
// another copy posted it). decided stays zero: this copy didn't decide it.
// A read that fails leaves memory empty, so the result is posted again.
func (s *Server) loadPostedCheck(ctx context.Context, key, repo string, pr int) {
	q := s.queue()
	q.mu.Lock()
	_, ok := q.last[key]
	q.mu.Unlock()
	if ok {
		return
	}
	db := s.postedStore()
	if db == nil {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, postedReadFor)
	c, found, err := db.PostedCheckOf(rctx, repo, pr)
	cancel()
	if err != nil {
		s.Log.Debug("merge check: couldn't read what was posted last; posting again", "repo", repo, "pr", pr, "err", err)
		return
	}
	if !found {
		return
	}
	q.mu.Lock()
	if _, ok := q.last[key]; !ok {
		q.last[key] = postedCheck{repo: repo, pr: pr, head: c.Head, key: c.Sig, status: c.Status, settings: c.Settings, at: c.Posted, ciSince: c.CISince, saved: true}
	}
	q.mu.Unlock()
}

// savePostedCheck saves what was just posted, for other copies and the
// next restart. A failed save only means one more post later.
func (s *Server) savePostedCheck(ctx context.Context, l postedCheck) {
	db := s.postedStore()
	if db == nil {
		return
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), postedReadFor)
	defer cancel()
	if err := db.SavePostedCheck(sctx, store.PostedCheck{Repo: l.repo, PR: l.pr, Head: l.head, Sig: l.key, Status: l.status, Settings: l.settings, Posted: l.at, CISince: l.ciSince}); err != nil {
		s.Log.Debug("merge check: couldn't save what was posted; another copy may post it again", "repo", l.repo, "pr", l.pr, "err", err)
	}
}

// yesStore is the store of "may merge" results: on is false without one
// (KeepMergeYes); db is nil while it isn't connected.
func (s *Server) yesStore() (db MergeYesStore, on bool) {
	q := s.queue()
	q.mu.Lock()
	f := q.yes
	q.mu.Unlock()
	if f == nil {
		return nil, false
	}
	return f(), true
}

// saveYes saves the "may merge" result about to be posted on repo#pr; an
// error means it must not be posted.
func (s *Server) saveYes(ctx context.Context, repo string, pr int, head, settingsKey string) error {
	db, on := s.yesStore()
	if !on {
		return nil
	}
	if db == nil {
		return errYesUnavailable
	}
	return db.SaveMergeYes(ctx, repo, pr, head, settingsKey)
}

// forgetYes removes repo#pr's saved "may merge" result (on head, or any
// when head is ""; with upTo set, only one saved at or before it, so one
// saved again meanwhile is kept), once a result that says otherwise is
// posted or it is held. A row left behind only holds that result again
// later.
func (s *Server) forgetYes(ctx context.Context, repo string, pr int, head string, upTo time.Time) error {
	db, on := s.yesStore()
	if !on {
		return nil
	}
	if db == nil {
		return errYesUnavailable
	}
	return db.ForgetMergeYes(ctx, repo, pr, head, upTo)
}

// Limits of the rechecks.
const (
	// yesPage is how many saved "may merge" results are read at once.
	yesPage = 500
	// recheckListTries is how many times a repository's open pull
	// requests are listed for a recheck before it is left queued.
	recheckListTries = 5
	// recheckSavedEvery is how often each copy looks through the saved
	// "may merge" results for those decided on older settings (posted by
	// any copy, before a restart included).
	recheckSavedEvery = levels.RecheckEvery
)

// errRepoGone: the code host doesn't know the repository any more, or the
// app isn't installed on it: nothing there can merge on Mergepace's check,
// so there is nothing to hold or check again.
var errRepoGone = errors.New("the repository is gone, or the app isn't installed on it")

// repoGone reports whether err says repo is gone or the app was removed
// from it (a 404, or no installation).
func repoGone(err error) bool {
	var ge *github.Error
	return errors.Is(err, errRepoGone) || errors.Is(err, ghapp.ErrNotInstalled) || errors.Is(err, codehost.ErrNotFound) || errors.As(err, &ge) && ge.Status == http.StatusNotFound
}

// RecheckRepos is the whole recheck of repos on one copy: HoldRepos, then
// RequeueRepos.
func (s *Server) RecheckRepos(ctx context.Context, repos []string) error {
	if err := s.HoldRepos(ctx, repos); err != nil {
		return err
	}
	return s.RequeueRepos(ctx, repos)
}

// HoldRepos is the first step of the recheck after a settings change of
// repos (levels.Rechecker.Hold): the "may merge" results posted there are
// held (holdPosted: those this copy remembers and those saved in the
// database, by any copy), and each pull request held is queued for the
// check at once, ahead of the listing (RequeueRepos). A repository that is
// gone holds nothing. An error (a hold not posted, the database not read)
// leaves the recheck queued for later; what was held stays held, so
// nothing merges on the old answer meanwhile.
func (s *Server) HoldRepos(ctx context.Context, repos []string) error {
	if !s.checksOn() {
		return nil
	}
	var firstErr error
	for _, repo := range repos {
		if !validRepo(repo) {
			continue
		}
		held, err := s.holdPosted(ctx, repo)
		for _, pr := range held {
			s.queueCheck(repo, pr) // the listing queues it too, waiting for room if need be
		}
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", repo, err)
		}
	}
	return firstErr
}

// RequeueRepos is the second step (levels.Rechecker.Requeue): under each
// repository's lock, its open pull requests are listed and every one is
// queued for the check, waiting for room in the queue when it is full.
// The listing is retried with the check's backoff. It then waits until
// every check it queued has run here (waitChecked), so the recheck is
// marked done only once they have: the pull requests it held are in this
// copy's memory alone until then, and if this copy stops first (a
// deploy), the recheck stays queued and the next copy lists and checks
// them all again. An error (the listing failed, another copy busy with
// the repository, the checks not run in time) leaves the recheck queued
// for later. A repository that is gone counts as done.
func (s *Server) RequeueRepos(ctx context.Context, repos []string) error {
	if !s.checksOn() {
		return nil
	}
	var firstErr error
	var queued []string
	for _, repo := range repos {
		if !validRepo(repo) {
			continue
		}
		keys, err := s.requeueRepo(ctx, repo)
		queued = append(queued, keys...)
		if err != nil && firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", repo, err)
		}
	}
	if firstErr != nil {
		return firstErr // queued again later anyway: no need to wait
	}
	return s.waitChecked(ctx, queued)
}

// requeueRepo lists repo's open pull requests and queues every one for
// the check, all under repo's recheck lock, and forgets the saved "may
// merge" results of pull requests no longer open (all of them, when repo
// is gone). It returns the queued pull requests' keys (checkKey).
func (s *Server) requeueRepo(ctx context.Context, repo string) ([]string, error) {
	unlock, ok := s.recheckLocked(ctx, repo)
	if !ok {
		return nil, errRecheckBusy
	}
	defer unlock()
	prs, err := s.listForRecheck(ctx, repo)
	if repoGone(err) {
		s.Log.Info("rechecks: the repository is gone, or the app was removed from it; nothing to check", "repo", repo)
		s.forgetClosedYes(ctx, repo, nil)
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	keys := make([]string, 0, len(prs))
	for _, p := range prs {
		if err := s.queueCheckWait(ctx, repo, p.Number); err != nil {
			return keys, err
		}
		keys = append(keys, checkKey(repo, p.Number))
	}
	s.forgetClosedYes(ctx, repo, prs)
	return keys, nil
}

// recheckWaitMost is how long RequeueRepos waits for the checks it
// queued to run: longer than a failing check's tries take in all
// (maxTries, each wait the backoff), so it is reached only when the
// checks keep being queued again.
const recheckWaitMost = time.Hour

// errChecksNotRun: the checks a recheck queued didn't all run within
// recheckWaitMost. The recheck stays queued and is done again later.
var errChecksNotRun = errors.New("the pull requests queued haven't all been checked yet")

// waitChecked waits until none of keys (checkKey) is queued for the check
// or being checked on this copy: each has run, with its result posted, or
// its tries used up (maxTries). A check retried later counts as not run
// yet. When the check queue doesn't run here (no StartChecks: tests, or
// a server that doesn't post the check), nothing would run them, so it
// doesn't wait. It returns ctx's error when ctx ends first, and
// errChecksNotRun when the check queue stops meanwhile (this copy is
// stopping) or after recheckWaitMost.
func (s *Server) waitChecked(ctx context.Context, keys []string) error {
	q := s.queue()
	q.mu.Lock()
	looping := q.looping
	q.mu.Unlock()
	if len(keys) == 0 || !looping {
		return nil
	}
	if s.requestsMode() {
		// No wait: the checks run now, inside this run, and what is
		// left (a failing check tried again later) leaves the recheck
		// queued, as after recheckWaitMost.
		return s.checkNow(ctx, keys)
	}
	most := time.NewTimer(recheckWaitMost)
	defer most.Stop()
	for {
		q.mu.Lock()
		if !q.looping {
			q.mu.Unlock()
			return fmt.Errorf("%w: the checks stopped on this server copy", errChecksNotRun)
		}
		left := keys[:0]
		for _, k := range keys {
			if _, due := q.due[k]; due || q.running[k] {
				left = append(left, k)
			}
		}
		keys = left
		if len(keys) == 0 {
			q.mu.Unlock()
			return nil
		}
		if q.ran == nil {
			q.ran = make(chan struct{})
		}
		ran := q.ran
		q.mu.Unlock()
		// Woken when a queued check ends; also looked at every
		// queueRoomEvery, for a check run outside the queue (Setup's
		// "check again", postCheckNow).
		look := time.NewTimer(queueRoomEvery)
		select {
		case <-ctx.Done():
			look.Stop()
			return ctx.Err()
		case <-most.C:
			look.Stop()
			return fmt.Errorf("%w: %d left", errChecksNotRun, len(keys))
		case <-ran:
			look.Stop()
		case <-look.C:
		}
	}
}

// errCheckQueueFull: the check queue had no room for a pull request a
// recheck queued, and in requests mode nothing waits for room. The
// recheck stays queued and is done again later.
var errCheckQueueFull = errors.New("the check queue is full")

// queueRoomEvery is how often queueCheckWait looks for room in a full
// check queue.
const queueRoomEvery = time.Second

// queueCheckWait is queueCheck, waiting for room while the queue is full
// (a recheck mustn't drop a pull request it was asked to check), until
// ctx ends.
func (s *Server) queueCheckWait(ctx context.Context, repo string, pr int) error {
	s.dropAnswer(repo, pr)
	if !s.checksOn() || pr <= 0 || !validRepo(repo) {
		return nil
	}
	s.forgetPR(repo, pr)
	delay := s.CheckDelay
	if delay == 0 {
		delay = checkDelay
	}
	for !s.putFrom(checkJob{repo: repo, pr: pr, at: s.Now().Add(delay)}, false, true) {
		if s.requestsMode() {
			// No wait for room: nothing runs between requests to make
			// it. The recheck stays queued and is done again later.
			return errCheckQueueFull
		}
		t := time.NewTimer(queueRoomEvery)
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return nil
}

// forgetClosedYes forgets the saved "may merge" results of repo's pull
// requests not in open (its whole open list), so the saved ones stay about
// as many as the open pull requests and a change holds no closed one. One
// saved while the listing ran is kept (store.ForgetMergeYesExcept).
func (s *Server) forgetClosedYes(ctx context.Context, repo string, open []codehost.Change) {
	db, _ := s.yesStore()
	if db == nil || len(open) >= 1000 { // the listing reads at most 1,000: some may be missing
		return
	}
	nums := make([]int, 0, len(open))
	for _, p := range open {
		nums = append(nums, p.Number)
	}
	if err := db.ForgetMergeYesExcept(ctx, repo, nums); err != nil {
		s.Log.Debug("merge check: couldn't forget the results of closed pull requests", "repo", repo, "err", err)
	}
}

// listForRecheck lists repo's open pull requests, waiting for a free
// lookup slot and the check's backoff between tries. A repository that is
// gone isn't tried again (repoGone).
func (s *Server) listForRecheck(ctx context.Context, repo string) ([]codehost.Change, error) {
	q := s.queue()
	var err error
	for try := 1; try <= recheckListTries; try++ {
		if try > 1 {
			t := time.NewTimer(s.backoff(try - 1))
			select {
			case <-ctx.Done():
				t.Stop()
				return nil, ctx.Err()
			case <-t.C:
			}
		}
		select {
		case q.lookups <- struct{}{}:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		var prs []codehost.Change
		prs, err = s.openPulls(ctx, repo)
		<-q.lookups
		s.drainLookups()
		if err == nil || repoGone(err) {
			return prs, err
		}
		s.Log.Warn("rechecks: listing open pull requests; trying again", "repo", repo, "err", err)
	}
	return nil, err
}
