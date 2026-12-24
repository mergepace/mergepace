package web

// A pull request Mergepace's merge train leaves gets a builder (#5975;
// docs/design/launch, "Merge train when the code host has no queue":
// "Building a train" and "Red train"). The train saves why it left it, at
// the exact head it had (MergeTrainStore.SaveMergeTrainLeft): the check
// that failed when it was tested alone ("failed in train: <check>"), or
// the pull requests in the train it conflicts with ("conflicts with #N in
// the train"). The dispatcher reads those saved leavings with its facts
// (trainFixFacts):
//   - a failed check starts a ci_failing builder at once, with that rule's
//     limits (one builder per pull request at a time, the tries per head,
//     none while its task is held);
//   - a conflict starts its builder once the clash is on the default
//     branch, that is when the code host says the pull request conflicts
//     with it (the conflict rule, one start per head), and the saved words
//     then name the clash in the start text. Before that the other pull
//     request isn't on the default branch, so a builder would have nothing
//     to merge, and its start would use up the head's one conflict start
//     for the real conflict that comes when the train lands.
// Saved, so a restart or another server copy still starts it; the leaving
// is an event, so the dispatcher runs at once (no timer).

import (
	"context"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// trainLeftFor is how long a saved leaving can start a builder: a pull
// request still on that head after a week gets no new one from it (its
// own CI, conflicts and reviews still start them).
const trainLeftFor = 7 * 24 * time.Hour

// trainFix is the train kind for repo with its fix start: a pull request
// of pulls (their exact heads) the train leaves is marked left on its head
// and saved with the reason, check naming the check that failed ("" for a
// conflict).
func (s *Server) trainFix(repo string, pulls []mergequeue.TrainPull, check string) mergequeue.Train {
	heads := make(map[int]string, len(pulls))
	for _, p := range pulls {
		heads[p.Number] = p.Head
	}
	return mergequeue.Train{Host: s.trainHost(), Fix: func(ctx context.Context, pr int, why string) {
		s.trainLeftOut(ctx, repo, pr, heads[pr], check, why)
	}}
}

// readyPulls is ready's pull requests at their heads.
func readyPulls(ready []mergequeue.Ready) []mergequeue.TrainPull {
	out := make([]mergequeue.TrainPull, len(ready))
	for i, r := range ready {
		out[i] = mergequeue.TrainPull{Number: r.Number, Head: r.Head}
	}
	return out
}

// trainSaveLeft saves that a train left pull request pr of repo out at
// head, for why (check: the check that failed, "" for a conflict), and
// runs the dispatcher, which starts its builder (trainFixFacts). Not saved
// (no store, or the save failed: logged), no builder is started for it;
// its own CI and conflicts still start one as without trains.
func (s *Server) trainSaveLeft(ctx context.Context, repo string, pr int, head, check, why string) {
	ts := s.trainStore()
	if ts == nil || head == "" {
		return
	}
	now := s.Now()
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	err := ts.SaveMergeTrainLeft(sctx, repo, store.MergeTrainLeft{PR: pr, Head: head, Check: check, Why: why, At: now}, now.Add(-trainLeftFor))
	cancel()
	if err != nil {
		s.Log.Warn("merge train: couldn't save why a pull request left the train, so no builder is started for that", "repo", repo, "pr", pr, "err", err)
		return
	}
	s.Launch.kickIfLaunchers(repo)
}

// trainFixFacts adds to f the pull requests of open that a train left out
// on their current head (saved: trainSaveLeft) for a failed check, to
// CIFailing (TrainCheck) for the dispatcher to start a builder for: only
// one a builder could own, not a draft, and not one f already lists there
// (its own failing CI starts the builder then). A conflict is never added:
// its words go on the code host's own conflict f lists for that pull
// request on that head (trainConflictWords). Nothing is read from the code
// host but the task of a pull request not read before (failingTask). Saved
// leavings that can't be read add nothing (logged): no builder is started
// from them this run.
func (s *Server) trainFixFacts(ctx context.Context, repo, owner, name, defaultBranch string, open []github.PullRequest, cfg config.Config, fixWait map[string]bool, fixMain map[int]bool, f *dispatch.RepoFacts) {
	ts := s.trainStore()
	if ts == nil {
		return
	}
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), trainSavedFor)
	left, err := ts.MergeTrainLeftOut(rctx, repo, s.Now().Add(-trainLeftFor))
	cancel()
	if err != nil {
		s.Log.Warn("dispatch: couldn't read the pull requests a merge train left out; trying next time", "repo", repo, "err", err)
		return
	}
	if len(left) == 0 {
		return
	}
	pulls := make(map[int]github.PullRequest, len(open))
	for _, p := range open {
		pulls[p.Number] = p
	}
	failing := map[int]bool{}
	for _, c := range f.CIFailing {
		failing[c.PR] = true
	}
	for _, l := range left {
		p, ok := pulls[l.PR]
		if !ok || p.Head.SHA != l.Head || p.Draft || !s.builderMayOwnPull(ctx, repo, p, defaultBranch, cfg) {
			continue
		}
		if l.Check == "" {
			trainConflictWords(f.Conflicts, l)
			continue
		}
		if failing[l.PR] {
			continue
		}
		task, err := s.failingTask(ctx, repo, owner, name, p)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			s.Log.Warn("dispatch: couldn't read the task of a pull request a merge train left out; trying next time", "repo", repo, "pr", p.Number, "err", err)
			continue
		}
		tier := dispatch.ParseTier(s.Router.CachedTier(repo, task))
		if ans, _, ok := s.keptDecision(repo, p.Number); ok && ans.Head == l.Head && ans.risky {
			tier = dispatch.TierStrong
		}
		failing[l.PR] = true
		f.CIFailing = append(f.CIFailing, dispatch.CIFailure{PR: p.Number, Head: l.Head, Task: task, TaskHeld: fixHeld(fixWait, task, fixMain[p.Number]), Tier: tier, FixMain: fixMain[p.Number], TrainCheck: l.Check})
	}
}

// trainConflictWords puts why a train left l's pull request out (l.Why) on
// the code host's conflict with its base in conflicts for that pull
// request on l's head, so the conflict builder's start text names the
// clash. A moved base or an abandoned draft isn't such a conflict, and
// nothing is added when the code host lists none: until the pull request
// it clashes with is on the default branch, a builder has nothing to
// merge.
func trainConflictWords(conflicts []dispatch.Conflict, l store.MergeTrainLeft) {
	for i, c := range conflicts {
		if c.PR == l.PR && c.Head == l.Head && !c.Moved && !c.Abandoned {
			conflicts[i].Train = l.Why
		}
	}
}

// trainFailureKept says whether c is a pull request a train left out for a
// failed check (TrainCheck): its own CI may be green, so freshCIFailing
// keeps it without reading its CI again. While main is red it counts as
// its own failure (mainsFailure sees no failed jobs for it), which is
// right: trains stop while main is red, and the check failed on a train
// built from a green main.
func trainFailureKept(c dispatch.CIFailure) bool { return c.TrainCheck != "" }
