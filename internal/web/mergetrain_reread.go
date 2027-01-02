package web

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
	"github.com/mergepace/mergepace/internal/wording"
)

// A running train's tests read again after a read failed (#1999).
//
// CI finishing on a train's branch is an event (trainCISoon), and the read
// it makes lands or ends the train. When that read fails (the code host's
// limit ran out, the store couldn't be read) no later event comes for tests
// that are done, so the train would stay testing and hold every pull request
// ready to merge behind it. Instead the read is tried again by itself, once:
// at the limit's reset when the code host says when, otherwise after
// trainReadRetry, with the due-work scheduler's growing wait after each
// failure after that (duework: a rate limit waits for its reset and counts
// as no failure). The time is saved on the scheduler (Scheduler.WakeAt), so
// a restart or another server copy keeps it.
//
// It is no timer that reads the code host again and again: the job runs only
// when a read failed, once more when a train has gone unsaved for
// trainStaleFor (trainRunning then ends it, with no read of the code host),
// and once for each repository the scheduler first saves; a run that finds
// nothing testing reads nothing from the code host.

// trainReadJob names the due-work job and its saved rows: keep it.
const trainReadJob = "merge-train-read"

// trainReadRetry is the wait before the first try again when the failed
// read says no reset time (the scheduler's own first back-off).
const trainReadRetry = duework.DefaultBackoff

// trainStuckAfter is the least time a train tests before Stuck shows it;
// with trains that landed lately, twice the time they usually take counts
// when that is longer.
const trainStuckAfter = 30 * time.Minute

// trainReadJobOf is the due-work job over repos (CheckJobs' list). Loop:
// one copy at a time runs a pair, also in always mode.
func (s *Server) trainReadJobOf(repos func(context.Context) ([]string, error)) duework.Job {
	return duework.Job{Name: trainReadJob, Repos: repos, Loop: true, Run: s.runTrainRead}
}

// runTrainRead is one run of the job for repo: it reads the running train
// and its CI again (trainCIRead), and is next due when the train, if it is
// still running, has gone unsaved for too long (trainReadStaleAt). A read
// that fails returns its error: the scheduler tries again after the
// limit's reset or its growing wait, for this repository only.
func (s *Server) runTrainRead(ctx context.Context, repo string, _ time.Time) (time.Time, error) {
	if possible, known := s.trainPossible(repo); (known && !possible) || s.trainStore() == nil {
		return time.Time{}, nil // no train runs here: nothing to read
	}
	if err := s.trainCIRead(background(ctx, "merge train"), repo); err != nil {
		return time.Time{}, err
	}
	return s.trainReadStaleAt(ctx, repo), nil
}

// trainReadStaleAt is when repo's running train, as saved, has gone unsaved
// long enough that trainRunning ends it; zero when none runs or it can't be
// read (the next failed read or build saves a time again).
func (s *Server) trainReadStaleAt(ctx context.Context, repo string) time.Time {
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	t, ok, err := s.trainStore().MergeTrainRunning(rctx, repo)
	if err != nil || !ok {
		return time.Time{}
	}
	if t.State != store.MergeTrainTesting {
		return t.Updated.Add(trainAbandonedFor)
	}
	return t.Updated.Add(trainStaleFor)
}

// trainReadLater saves that repo's running train is read again, after a
// read that failed with err: at the limit's reset when err says when,
// otherwise after trainReadRetry.
func (s *Server) trainReadLater(ctx context.Context, repo string, err error) {
	now := s.Now()
	at := now.Add(trainReadRetry)
	if l, ok := integration.AsLimit(err); ok && l.LimitedUntil().After(now) {
		at = l.LimitedUntil()
	}
	s.trainReadAt(ctx, repo, at)
}

// trainReadAt saves that repo's running train is read again at at (sooner
// if it is due sooner already). Nothing without a scheduler: then the next
// CI event or check of one of its pull requests reads it, as before.
func (s *Server) trainReadAt(ctx context.Context, repo string, at time.Time) {
	if s.Due == nil || !validRepo(repo) {
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	if err := s.Due.WakeAt(wctx, trainReadJob, strings.ToLower(repo), at); err != nil {
		s.Log.Warn("merge train: couldn't save when to read the train again; the next CI event or check reads it", "repo", repo, "err", err)
	}
}

// trainStuckItem is the Stuck row for repo's train that has been testing
// for much longer than its tests take (trainStuckAfter, or twice the time
// trains that landed lately took), read only from what is saved. ok is
// false when there is none, or it can't be read.
func trainStuckItem(ctx context.Context, s *Server, repo string, now time.Time) (stuck.Item, bool) {
	ts := s.trainStore()
	if possible, known := s.trainPossible(repo); (known && !possible) || ts == nil {
		return stuck.Item{}, false
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	t, ok, err := ts.MergeTrainRunning(rctx, repo)
	cancel()
	if err != nil || !ok || t.State != store.MergeTrainTesting || t.Started.IsZero() {
		return stuck.Item{}, false
	}
	typical := trainTypical(ctx, s, repo, now)
	after := max(trainStuckAfter, 2*typical)
	took := now.Sub(t.Started)
	if took < after {
		return stuck.Item{}, false
	}
	run := runningOf(t)
	why := fmt.Sprintf("%s %s been tested together for %s", trainRefs(run.Numbers()), wording.Plural(len(run.Pulls), "has", "have"), wording.Duration(took))
	if typical > 0 {
		why += fmt.Sprintf(", much longer than their tests usually take (%s)", wording.Duration(typical))
	}
	why += ": Mergepace may have missed that their tests finished."
	return stuck.Item{Kind: stuck.Held, Ref: repo, Since: t.Started, Why: why, Fix: trainStuckFix(run, t.Updated, now)}, true
}

// trainStuckFix is what happens next to a train stuck testing: Mergepace
// reads its tests again by itself, pull requests stop waiting for it an hour
// after it started (mergequeue.Running.HoldsSolo), and it ends once it has
// gone unsaved for trainStaleFor.
func trainStuckFix(run mergequeue.Running, updated, now time.Time) string {
	fix := "Nothing to do: Mergepace reads their tests again by itself, then merges them or ends the group."
	if until, holds := run.HoldsSolo(now); holds {
		fix += " Pull requests ready to merge stop waiting for it at " + wording.ResetAt(until, now) + "."
	} else {
		fix += " Pull requests ready to merge no longer wait for it."
	}
	fix += " It ends by itself at " + wording.ResetAt(updated.Add(trainStaleFor), now) + "."
	if run.Branch != "" {
		fix += " If it stays, look at the tests on " + run.Branch + "."
	}
	return fix
}
