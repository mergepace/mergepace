package web

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/savework"
)

// A run that ends still holding a claim may have pushed its work without
// handing it back: a push-only run whose release_claim failed, one that ran
// out of time (#6510; Northwind #1942 was lost this way on 2026-12-13), or
// one whose agent ran out of credits (#1453). When the claim ends, Mergepace
// looks for the branch it named for the task (or the newest numbered one
// after it, <branch>-2 …) on the git host. If one is there with no pull
// request open or merged from it, it is saved as the task's unfinished
// hand-off (route.UnfinishedWhy): its files stay held and the next builder
// continues it. Mergepace never opens a pull request from it itself, even
// with handoff.open_pull_request on: nobody said the work is done. For the
// fix-main claim of a worker's run the branch is the one named for that
// claim, and its pull request is opened as before.
//
// When: before the claim is given back for a run whose worker ends the
// start (/api/v1/work/end) or that sent its final report
// (runend_claims.go), and just after a claim ran out or its run stopped
// calling in (ClaimEvent).
//
// Only Mergepace's own branch names count, never text from the run, so a
// run can't point the hand-off at another branch, and only a branch whose
// head was committed after the claim was granted: one left by an older run
// (its pull request merged or closed since) is never taken for this run's
// work. Anything that can't be read leaves the claim to end as before
// (nothing saved).

// commitTimer reads when a commit was made (*github.Client is one).
type commitTimer interface {
	CommitTime(ctx context.Context, owner, name, sha string) (time.Time, error)
}

// mergedLister reads when a branch's newest merged pull request was merged
// (*github.Client is one).
type mergedLister interface {
	LastMergedFrom(ctx context.Context, owner, name, branch string) (time.Time, bool, error)
}

// endedBranchTries is how many numbered branches (<branch>-2 on) an ended
// run's are looked for.
const endedBranchTries = 4

// saveEndedRunBranch is endedRun for a run whose reason to stop isn't
// known.
func (s *Server) saveEndedRunBranch(ctx context.Context, l lease.Lease) {
	s.endedRun(ctx, l, "")
}

// endedRun saves what l's run left before l is given back: the branch it
// pushed, if any, as its task's hand-off, and its task's interrupted state
// (route.NoteInterrupted, #1467) unless its work was handed in. why is why
// the run stopped (interrupted's Why words, "" when not known).
func (s *Server) endedRun(ctx context.Context, l lease.Lease, why string) {
	w := s.saveEndedBranch(ctx, l)
	if s.Router != nil && s.Router.NoteInterrupted(ctx, l, why, w) {
		s.Events.AddOnce(events.Event{Repo: l.Repo, Kind: events.RunInterrupted, Task: l.Task, Agent: l.Agent,
			Detail: strconv.Itoa(int(s.workLost(ctx, l, w) / time.Minute))}, "run_interrupted|"+l.ID, time.Time{})
	}
}

// workLost is how much of l's work is gone with its run (#1475): from its last
// save, a commit it pushed (w) or a push to its saved branch, to its last call.
// With nothing saved it is all of it, from the claim on.
func (s *Server) workLost(ctx context.Context, l lease.Lease, w route.RunWork) time.Duration {
	saved := l.Granted
	if w.SavedAt.After(saved) {
		saved = w.SavedAt
	}
	if s.BranchPushes != nil {
		b := savework.BranchFor(l.Task, l.ID, l.Granted)
		pushes, err := s.BranchPushes.PushesUnder(ctx, l.Repo, b, s.Now().Add(time.Second), 1)
		if err != nil {
			s.Log.Warn("run ended: couldn't read when its saved branch was pushed", "repo", l.Repo, "task", l.Task, "err", err)
		}
		if b != "" && len(pushes) == 1 && pushes[0].At.After(saved) {
			saved = pushes[0].At
		}
	}
	return max(0, l.LastNews().Sub(saved))
}

// saveEndedBranch saves the branch l's run pushed, if any, as its task's
// hand-off, and says what it found of the run's work.
func (s *Server) saveEndedBranch(ctx context.Context, l lease.Lease) route.RunWork {
	host := s.changeHostOf()
	timer, _ := host.(commitTimer)
	owner, name, ok := strings.Cut(l.Repo, "/")
	if host == nil || timer == nil || !ok || l.Task == "" {
		return route.RunWork{}
	}
	ctx, cancel := context.WithTimeout(ctx, changeTimeout)
	defer cancel()
	var candidates []string
	if l.Task == route.FixMainRef {
		if b := s.Router.FixBranch(l.Repo, l.ID); b != "" {
			candidates = []string{b}
		}
	} else if want, _, _ := s.handoffBranchOK(ctx, l, ""); want != "" {
		// Newest first: a run that found <branch> taken pushed -2, -3 …
		// (a few: a run rarely gets far, and each is a call).
		for i := endedBranchTries + 1; i >= 2; i-- {
			candidates = append(candidates, want+"-"+strconv.Itoa(i))
		}
		candidates = append(candidates, want)
	}
	for _, b := range candidates {
		sha, found, err := host.BranchRef(ctx, owner, name, b)
		if err != nil {
			s.Log.Warn("run ended: couldn't look for its pushed branch", "repo", l.Repo, "task", l.Task, "err", err)
			return route.RunWork{}
		}
		if !found {
			continue
		}
		w := route.RunWork{Head: sha}
		at, err := timer.CommitTime(ctx, owner, name, sha)
		if err != nil || !at.After(l.Granted) {
			if err == nil {
				w.SavedAt = at
			}
			return w // older than this claim (another run's), or unknown
		}
		w.SavedAt = at
		if _, open, err := host.OpenPullFrom(ctx, owner, name, b); err != nil || open {
			w.HandedIn = open
			return w // its pull request is open (it holds the files), or unknown
		}
		if ml, ok := host.(mergedLister); ok && l.Task != route.FixMainRef {
			if at, merged, err := ml.LastMergedFrom(ctx, owner, name, b); err != nil || merged && at.After(l.Granted) {
				w.HandedIn = err == nil
				return w // this run's work is merged already, or unknown
			}
		}
		if msg := saveUnfinished(s, ctx, l, b); msg != "" {
			s.Log.Info("run ended: its pushed branch wasn't saved", "repo", l.Repo, "task", l.Task, "branch", b, "why", msg)
		} else {
			s.Log.Info("run ended: saved its pushed branch as the task's hand-off", "repo", l.Repo, "task", l.Task, "branch", b)
		}
		return w
	}
	return route.RunWork{}
}

// saveUnfinished saves branch b, one Mergepace named for l's task, as its
// unfinished hand-off; for the fix-main claim it opens the fix's pull
// request (saveFixMainHandoff). It says why it didn't, "" when it did.
func saveUnfinished(s *Server, ctx context.Context, l lease.Lease, b string) string {
	if l.Task == route.FixMainRef {
		_, msg := s.saveFixMainHandoff(ctx, l, b)
		return msg
	}
	if err := s.Router.SaveHandoff(ctx, l, b, route.UnfinishedWhy); err != nil {
		return err.Error()
	}
	return ""
}

// mayHaveBranch is the claims whose run may have pushed work to save: those
// on a task, on a server that keeps hand-offs. The fix-main claim isn't one:
// a half-done fix must not get a pull request.
func mayHaveBranch(s *Server, claims []lease.Lease) []lease.Lease {
	if s.Router == nil || s.Router.Handoffs == nil {
		return nil
	}
	var out []lease.Lease
	for _, l := range claims {
		if l.Task != "" && l.Task != route.FixMainRef {
			out = append(out, l)
		}
	}
	return out
}

// saveBranchesOf saves what the runs of claims left (endedRun: the branch
// each pushed, and its task's interrupted state; why is why they stopped),
// in the background (it reads the git host), then calls done. With nothing
// to look for it calls done at once.
func saveBranchesOf(s *Server, claims []lease.Lease, why string, done func()) {
	look := mayHaveBranch(s, claims)
	if len(look) == 0 {
		done()
		return
	}
	s.goBackground("a stopped run's pushed branch", func() {
		ctx, cancel := context.WithTimeout(context.Background(), changeTimeout)
		defer cancel()
		for _, l := range look {
			s.endedRun(ctx, l, why)
		}
		done()
	})
}
