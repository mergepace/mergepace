package web

// A merge train on which a required check never runs (#418): CI there runs
// on pull requests only (a contributor agreement, a title check), so the
// train's commit never gets it and the train could never land.

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// TrainPauseStore keeps why a repository's trains are paused (store.DB's).
// The MergeTrainStore has these methods when the database is it; without
// them such a train still ends, but the next one is built as before.
type TrainPauseStore interface {
	EndMergeTrainMissing(ctx context.Context, repo string, n int, checks []string, at time.Time) (ok bool, err error)
	MergeTrainPaused(ctx context.Context, repo string) (p store.MergeTrainPause, ok bool, err error)
	MoveMergeTrainPause(ctx context.Context, repo, before, after string) error
}

// trainPauses is where pauses are saved; nil when nowhere.
func (s *Server) trainPauses() TrainPauseStore {
	ps, _ := s.trainStore().(TrainPauseStore)
	return ps
}

// trainMissing ends repo's testing train run when all its CI still waits
// for is required checks that never reported on it (HeadSuite.Missing, from
// the read trainCIDone just made): nothing merges from it, trains pause,
// and every pull request in it or waiting for the next one is checked
// again, to merge by itself. A check may come late, so the train first gets
// github.SuiteWait from when it was built, as an app with an empty check
// suite does; its first pull request is checked again then, which reads its
// CI again (trainJoin).
func (s *Server) trainMissing(ctx context.Context, repo string, run mergequeue.Running) {
	if s.GitHub == nil {
		return
	}
	owner, name, _ := strings.Cut(repo, "/")
	hs, ok := s.GitHub.HeadSuites(owner, name, run.Head)
	if !ok || len(hs.Missing) == 0 {
		return
	}
	if until := run.Started.Add(github.SuiteWait); s.Now().Before(until) {
		if prs := run.Numbers(); len(prs) > 0 && s.checksOn() {
			s.scheduleRetry(checkJob{repo: repo, pr: prs[0], at: until})
		}
		return
	}
	if ps := s.trainPauses(); ps != nil {
		ended, err := ps.EndMergeTrainMissing(ctx, repo, run.Number, hs.Missing, s.Now())
		if err != nil {
			s.Log.Warn("merge train: couldn't save that a required check never ran on it; the next check tries again", "repo", repo, "train", run.Number, "err", err)
			return
		}
		if !ended {
			return // another copy ended it, or lands it
		}
	}
	s.Log.Info("merge train: a required check never ran on it, so it ends and its pull requests merge one by one", "repo", repo, "train", run.Number, "checks", hs.Missing)
	// Not ready any more: two that are ready wait for each other instead of
	// being brought up to date (mayCatchUp).
	waiting := s.trainReady(repo, s.Now())
	for _, p := range waiting {
		s.trainUnready(repo, p.Number)
	}
	s.trainEnd(ctx, repo, run, store.MergeTrainMissingCheck)
	s.trainRequeue(repo, run.AllPulls())
	for _, p := range waiting {
		s.queueCheck(repo, p.Number)
	}
}

// trainPaused says whether repo's trains are paused because required checks
// never ran on the last one, and in which words. The pause lifts when the
// base branch requires none of them any more, or when whether CI runs on
// train branches was read at another commit than the train's base (a push
// that may have changed the CI files; one that didn't takes the pause
// along: trainPauseCarried). While neither is known it stays. A pause that
// can't be read counts as one (fail closed), with no words.
func (s *Server) trainPaused(ctx context.Context, repo string) (why string, paused bool) {
	ps := s.trainPauses()
	if ps == nil {
		return "", false
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	p, ok, err := ps.MergeTrainPaused(rctx, repo)
	cancel()
	if err != nil {
		s.trainMarksWarn(repo, "merge train: couldn't read whether trains are paused; no train now", err)
		return "", true
	}
	if !ok || len(p.Checks) == 0 {
		return "", false
	}
	if ci, ok := s.Setup.(SetupTrainCI); ok {
		if at := ci.CICommit(ctx, repo, mergequeue.TrainCIEvent); at != "" && at != p.Base {
			return "", false
		}
	}
	if s.GitHub != nil {
		owner, name, _ := strings.Cut(repo, "/")
		still, err := s.GitHub.StillRequired(integration.WithCaller(ctx, "merge train"), owner, name, p.BaseBranch, p.Checks)
		if err == nil && !still {
			return "", false
		}
	}
	return trainPausedWhy(p), true
}

func trainPausedWhy(p store.MergeTrainPause) string {
	quoted := make([]string, 0, len(p.Checks))
	for _, c := range p.Checks {
		quoted = append(quoted, "“"+c+"”")
	}
	what, it := "The required check "+quoted[0], "it"
	if n := len(quoted); n > 1 {
		what, it = "The required checks "+strings.Join(quoted[:n-1], ", ")+" and "+quoted[n-1], "them"
	}
	return fmt.Sprintf("%s never ran on merge train #%d, so it ended and pull requests merge one by one. To use trains again, run %s on pushes to %s** too, or stop requiring %s.",
		what, p.Number, it, mergequeue.TrainPrefix, it)
}

// trainPauseHolds says whether ans's pull request can't join a train because
// trains are paused, and says so on it.
func (s *Server) trainPauseHolds(ctx context.Context, ans mergeAnswer) bool {
	why, paused := s.trainPaused(ctx, ans.Repo)
	if paused {
		s.noteTrainSkipped(ans.Repo, events.TrainSkipCI)
		if why != "" {
			s.holdMerge(ans, why, time.Time{})
		}
	}
	return paused
}

// trainPauseCarried takes repo's pause along a push from before to after
// that changed no CI file.
func (s *Server) trainPauseCarried(ctx context.Context, repo, before, after string) {
	ps := s.trainPauses()
	if ps == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	defer cancel()
	if err := ps.MoveMergeTrainPause(ctx, repo, before, after); err != nil {
		// Left behind, the pause lifts: the next train ends the same way.
		s.Log.Warn("merge train: couldn't take the pause along a push; one more train may be tried", "repo", repo, "err", err)
	}
}
