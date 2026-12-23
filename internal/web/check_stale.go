package web

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// Rechecks and stale holds: looking again at pull requests whose rules
// changed, and holding the ones that can no longer be allowed.

// recheckLocked takes repo's recheck lock (LockRechecks). ok is false when
// another copy holds it. When that can't be told (the database is down),
// it goes on: a pull request queued twice is checked twice, which posts
// the same result.
func (s *Server) recheckLocked(ctx context.Context, repo string) (unlock func(), ok bool) {
	q := s.queue()
	q.mu.Lock()
	lock := q.recheckLock
	q.mu.Unlock()
	if lock == nil {
		return func() {}, true
	}
	unlock, ok, err := lock(ctx, repo)
	switch {
	case err != nil:
		s.Log.Debug("rechecks: couldn't tell whether another server copy is queueing them; queueing here", "repo", repo, "err", err)
		return func() {}, true
	case !ok:
		return nil, false
	}
	return unlock, true
}

// holdPosted changes every "may merge" result posted on repo to "in
// progress: the rules changed, checking again", one write each and
// nothing read from the code host, and drops the kept decisions there, so
// nothing merges on an old "yes" before it is checked again: first those
// this copy remembers, then those saved in the database (by any copy,
// before a restart included). It returns the pull requests it held. While
// the database can't be read it holds what it remembers and returns an
// error. A repository that is gone holds nothing more, and its saved
// results are forgotten.
func (s *Server) holdPosted(ctx context.Context, repo string) ([]int, error) {
	s.dropAnswers(repo)
	q := s.queue()
	q.mu.Lock()
	var list []postedCheck
	for _, l := range q.last {
		if strings.EqualFold(l.repo, repo) && l.status == "success" && l.head != "" {
			list = append(list, l)
		}
	}
	q.mu.Unlock()
	var held []int
	done := map[int]string{} // pull request → head held
	for _, l := range list {
		// Its saved result is forgotten below, only as saved before.
		if err := s.holdOne(ctx, l, false, time.Time{}); err != nil {
			if errors.Is(err, errCheckEnded) {
				done[l.pr] = l.head // its saved result is only forgotten
				continue
			}
			if repoGone(err) {
				s.forgetClosedYes(ctx, repo, nil)
				return held, nil
			}
			return held, err
		}
		held = append(held, l.pr)
		done[l.pr] = l.head
	}
	db, on := s.yesStore()
	if !on {
		return held, nil
	}
	if db == nil {
		return held, errYesUnavailable
	}
	for {
		page, err := db.MergeYesIn(ctx, repo, yesPage)
		if err != nil {
			return held, err
		}
		for _, y := range page {
			// Each one is forgotten once held, so the next page starts
			// after it; one this copy just held is only forgotten.
			if h, ok := done[y.PR]; ok && h == y.Head {
				if err := s.forgetYes(ctx, y.Repo, y.PR, y.Head, y.Posted); err != nil {
					return held, err
				}
				continue
			}
			if err := s.holdOne(ctx, savedYes(y), true, y.Posted); err != nil {
				if errors.Is(err, errCheckEnded) {
					continue // forgotten: merged or closed, nothing to hold
				}
				if repoGone(err) {
					s.forgetClosedYes(ctx, repo, nil)
					return held, nil
				}
				return held, err
			}
			held = append(held, y.PR)
			done[y.PR] = y.Head
		}
		if len(page) < yesPage {
			return held, nil
		}
	}
}

// savedYes is a saved "may merge" result as one this copy posted.
func savedYes(y store.MergeYes) postedCheck {
	return postedCheck{repo: y.Repo, pr: y.PR, head: y.Head, status: "success", settings: y.Settings, at: y.Posted}
}

// holdOne posts l's hold (postTried) and records it as what was posted,
// so the next check posts its result, and with forget forgets the saved
// "may merge" result (with upTo set, only one saved at or before it, so
// one saved again meanwhile is kept). It posts nothing while the code host
// refuses the check (offFor), and nothing on a pull request whose check
// ended when it was merged or closed (errCheckEnded): that one never
// merges again on any result. On a repository that is gone (repoGone) it
// tries once.
func (s *Server) holdOne(ctx context.Context, l postedCheck, forget bool, upTo time.Time) error {
	if s.endedOn(ctx, l.repo, l.pr, l.head) {
		if forget {
			if err := s.forgetYes(ctx, l.repo, l.pr, l.head, upTo); err != nil {
				return err
			}
		}
		return errCheckEnded
	}
	run := github.CheckRun{Name: CheckName, HeadSHA: l.head, Status: "in_progress"}
	run.Output.Title = rulesChangedTitle
	run.Output.Summary = "The merge rules or the settings they read changed. Mergepace is checking this pull request again; nothing merges on the earlier result."
	s.addCheckLinks(&run, l.repo, l.pr) // to the pull request's page, as every other result
	if err := s.postTried(ctx, l.repo, run); err != nil {
		if repoGone(err) && forget {
			if ferr := s.forgetYes(ctx, l.repo, l.pr, l.head, upTo); ferr != nil {
				s.Log.Debug("rechecks: couldn't forget a gone repository's result", "repo", l.repo, "pr", l.pr, "err", ferr)
			}
		}
		return err
	}
	key := checkKey(l.repo, l.pr)
	q := s.queue()
	q.mu.Lock()
	if cur, ok := q.last[key]; ok && cur.head == l.head && cur.status == "success" {
		cur.status, cur.key, cur.at = "in_progress", "", s.Now()
		q.last[key] = cur
	}
	q.mu.Unlock()
	s.Log.Info("merge check held: the rules changed", "repo", l.repo, "pr", l.pr)
	if !forget {
		return nil
	}
	return s.forgetYes(ctx, l.repo, l.pr, l.head, upTo)
}

// errCheckEnded: the pull request's check ended when it was merged or
// closed (endCheck), so there is nothing to hold or check again.
var errCheckEnded = errors.New("the pull request was merged or closed")

// postTried posts run on repo as a plain write (no earlier check is
// looked for), trying up to holdTries times with the check's backoff
// between tries. errChecksOff while the code host refuses the check
// (offFor) or can't take it; a repository that is gone (errRepoGone) and
// a refusal, which turns the check off for repo, are tried once.
func (s *Server) postTried(ctx context.Context, repo string, run github.CheckRun) error {
	var err error
	for try := 1; try <= holdTries; try++ {
		if s.offFor(repo) > 0 {
			return errChecksOff
		}
		if err = s.postMergeCheck(ctx, repo, run, true); err == nil {
			return nil
		}
		if errors.Is(err, codehost.ErrUnsupported) {
			return errChecksOff // this code host can't take the check
		}
		if repoGone(err) {
			return fmt.Errorf("%w: %v", errRepoGone, err)
		}
		if checkRefused(err) {
			q := s.queue()
			q.mu.Lock()
			q.off[strings.ToLower(repo)] = s.Now()
			q.mu.Unlock()
			return err
		}
		if try == holdTries {
			return err
		}
		t := time.NewTimer(s.backoff(try))
		select {
		case <-ctx.Done():
			t.Stop()
			return ctx.Err()
		case <-t.C:
		}
	}
	return err
}

// recheckStale holds and queues again each "may merge" result this copy
// posted that was decided on a chain of settings versions older than the
// repository's now: a change saved on another copy, or one whose recheck
// this copy missed. Settings that can't be read now leave it as it is; the
// check itself then says "not yet".
func (s *Server) recheckStale(ctx context.Context) {
	if !s.checksOn() || !s.levelsOn(ctx) {
		return
	}
	q := s.queue()
	q.mu.Lock()
	var list []postedCheck
	for _, l := range q.last {
		if l.status == "success" && l.head != "" && l.settings != "" {
			list = append(list, l)
		}
	}
	q.mu.Unlock()
	s.holdStale(ctx, list, map[string]string{}, false)
}

// recheckStaleSaved is recheckStale for the "may merge" results saved in
// the database, posted by any copy (before a restart included): one page
// of them each time, from where the last one stopped, under each
// repository's recheck lock so two copies don't both hold one.
func (s *Server) recheckStaleSaved(ctx context.Context) {
	if !s.checksOn() || !s.levelsOn(ctx) {
		return
	}
	db, _ := s.yesStore()
	if db == nil {
		return
	}
	q := s.queue()
	q.mu.Lock()
	after := q.yesAfter
	q.mu.Unlock()
	page, err := db.MergeYesAfter(ctx, after.repo, after.pr, yesPage)
	if err != nil {
		s.Log.Warn("rechecks: couldn't read the saved results; trying again later", "err", err)
		return
	}
	next := yesCursor{}
	if len(page) == yesPage {
		last := page[len(page)-1]
		next = yesCursor{repo: strings.ToLower(last.Repo), pr: last.PR}
	}
	q.mu.Lock()
	q.yesAfter = next
	q.mu.Unlock()
	list := make([]postedCheck, 0, len(page))
	for _, y := range page {
		if y.Settings != "" && y.Head != "" {
			list = append(list, savedYes(y))
		}
	}
	s.holdStale(ctx, list, map[string]string{}, true)
}

// yesCursor is where recheckStaleSaved goes on: after this lower-case
// repository's pull request; the start when zero.
type yesCursor struct {
	repo string
	pr   int
}

// holdStale holds and queues each of list decided on settings older than
// its repository's now (now keeps them by repository); with locked (the
// saved ones), under the repository's recheck lock, skipping it while
// another copy has it, and forgetting each saved result only as saved.
func (s *Server) holdStale(ctx context.Context, list []postedCheck, now map[string]string, locked bool) {
	for _, l := range list {
		if ctx.Err() != nil {
			return
		}
		rk := strings.ToLower(l.repo)
		cur, ok := now[rk]
		if !ok {
			lv, err := s.readLevels(ctx, l.repo, s.readRepoID(ctx, l.repo))
			if err == nil && lv != nil {
				cur = lv.key
			}
			now[rk] = cur
		}
		if cur == "" || cur == l.settings {
			continue
		}
		unlock := func() {}
		if locked {
			var ok bool
			if unlock, ok = s.recheckLocked(ctx, l.repo); !ok {
				continue // that copy holds them; the next pass looks again
			}
		}
		upTo := time.Time{}
		if locked {
			upTo = l.at // a saved one: as saved
		}
		err := s.holdOne(ctx, l, true, upTo)
		unlock()
		if repoGone(err) || errors.Is(err, errCheckEnded) {
			continue // nothing there to check again
		}
		if err != nil {
			s.Log.Warn("rechecks: couldn't hold a result decided on older settings; trying again", "repo", l.repo, "pr", l.pr, "err", err)
			continue
		}
		s.queueCheck(l.repo, l.pr)
	}
}

// RecheckStale runs recheckStale every recheckStaleEvery, and
// recheckStaleSaved at once and every recheckSavedEvery, until ctx ends.
func (s *Server) RecheckStale(ctx context.Context) {
	ctx = background(ctx, "settings recheck")
	if !s.checksOn() {
		return
	}
	if s.requestsMode() {
		<-ctx.Done() // no timer: the stale recheck is a job on the scheduler (CheckJobs)
		return
	}
	t := time.NewTicker(recheckStaleEvery)
	defer t.Stop()
	s.recheckStaleSaved(ctx)
	saved := s.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.recheckStale(ctx)
			if now := s.Now(); now.Sub(saved) >= recheckSavedEvery {
				saved = now
				s.recheckStaleSaved(ctx)
			}
		}
	}
}

// RecheckScope is the repositories (owner/name) a queued recheck covers:
// a repository itself, or each installed repository of an organization.
// An organization whose login isn't known covers every installed
// repository (rechecking more is safe; fewer isn't).
func (s *Server) RecheckScope(ctx context.Context, r levels.Recheck) ([]string, error) {
	if r.Kind == levels.Repo {
		if !validRepo(r.Name) {
			return nil, nil // a repository with no name was never checked here
		}
		return []string{r.Name}, nil
	}
	if !s.checksOn() {
		return nil, nil
	}
	all, err := s.App.InstalledRepos(ctx)
	if err != nil {
		return nil, err
	}
	if r.Name == "" {
		return all, nil
	}
	var out []string
	for _, repo := range all {
		if owner, _, _ := strings.Cut(repo, "/"); strings.EqualFold(owner, r.Name) {
			out = append(out, repo)
		}
	}
	return out, nil
}
