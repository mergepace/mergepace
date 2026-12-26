package mergequeue

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/integration"
)

// A green train merges (docs/design/launch, "Merge train when the code host
// has no queue", "Green train"): Mergepace merges its pull requests one by
// one, in train order, each at exactly the head the merge rules allowed,
// and after each checks that the base branch holds the same files as the
// train branch did right after that pull request. If anything else moved
// the base branch in between, it stops: the pull requests left go into a
// new train. A red or unfinished train merges nothing. Whatever happens,
// the train ends and its branch is deleted.

// TrainPull is a pull request in a train, as saved: its number, the exact
// head the merge rules allowed (the commit merged into the train), and the
// train branch's head right after it merged in.
type TrainPull struct {
	Number int
	Head   string
	After  string
	// Files are the paths it changes, filled when a red train looks for
	// its likely culprit (Suspect); never saved, nil when not known.
	Files []string
}

// Running is a train as saved while its CI runs: enough for a restart or
// another server copy to land it, or end it, without building it again.
type Running struct {
	Number int
	Branch string
	// BaseBranch is the base branch's name, Base its head the train was
	// made from, and Head the train branch's head: the commit CI tests.
	BaseBranch, Base, Head string
	// Pulls are the pull requests in the train, in train order.
	Pulls []TrainPull
	// Started is when the train was built.
	Started time.Time
	// On is the running train this one is built on (stack.go): its Base is
	// that train's Head. 0 for a train built on the base branch's head.
	On int

	// A red train's split (trainsplit.go), all saved with the train.
	// Halves are the parts still to test after this one, in order.
	Halves [][]TrainPull
	// RetryCheck is the check that failed when this train's one pull
	// request was tested alone before: this run tests it once more. ""
	// when this run isn't a retry.
	RetryCheck string
	// RetryBase and RetryHead are the base branch's head and the pull
	// request's head the failed first run tested, saved with a retry: its
	// pass shows a flaky check only when it tested those same two commits
	// again (#6271). "" on a retry saved before they were: it shows none.
	RetryBase, RetryHead string
	// Blamed are the pull requests that failed alone in this split.
	Blamed []Blamed
	// SplitOf is the red train this one is a half of (the first train of
	// the split); 0 when it isn't a half.
	SplitOf int
	// SplitStarted is when train SplitOf was built, as read with a half;
	// zero when this isn't one, or that train isn't kept any more.
	SplitStarted time.Time
	// RanAgain says this train's failed jobs were run again once, on the
	// same commit, after a failure that was only known flaky tests or lost
	// machines (RunAgain): a second failure goes on to the split. Saved;
	// each half starts with it false.
	RanAgain bool
}

// SoloWait is the longest a running train keeps a pull request that could
// merge by itself waiting, from when the train was built: for the parts of
// a split, from when the split's first train was.
const SoloWait = time.Hour

// HoldsSolo says whether a pull request that could merge by itself waits for
// r at now, and until when at the latest: merging it would move the base
// branch under the train, whose tests then count for nothing (#513). The
// parts of a red train that is being split hold too, or the split would
// lose what it found, but a long split never holds longer than one train:
// the wait counts from the split's first train (#603). A split whose first
// train's start isn't known holds nobody.
func (r Running) HoldsSolo(now time.Time) (until time.Time, holds bool) {
	from := r.Started
	if r.SplitOf > 0 {
		from = r.SplitStarted
	}
	until = from.Add(SoloWait)
	if from.IsZero() || !now.Before(until) {
		return time.Time{}, false
	}
	return until, true
}

// Running is the train b built, to save: baseBranch is the base branch's
// name, at when it was built. Only a train that was made (b.Branch isn't
// "") has one.
func (b Built) Running(baseBranch string, at time.Time) Running {
	r := Running{Number: b.Number, Branch: b.Branch, BaseBranch: baseBranch, Base: b.Base, Head: b.Head, Started: at}
	for i, p := range b.Pulls {
		after := ""
		if i < len(b.Steps) {
			after = b.Steps[i]
		}
		r.Pulls = append(r.Pulls, TrainPull{Number: p.Number, Head: p.Head, After: after})
	}
	return r
}

// Pull is pull request n in the train, if it is in it.
func (r Running) Pull(n int) (TrainPull, bool) {
	i := slices.IndexFunc(r.Pulls, func(p TrainPull) bool { return p.Number == n })
	if i < 0 {
		return TrainPull{}, false
	}
	return r.Pulls[i], true
}

// Moved says whether pull request n is in the train, testing now or in a
// half still to test, at another head than head: a push since it joined
// takes it out. A pull request not in the train hasn't moved in it.
func (r Running) Moved(n int, head string) bool {
	p, ok := r.Pull(n)
	if !ok {
		p, ok = r.Waiting(n)
	}
	return ok && p.Head != head
}

// Numbers are the train's pull requests' numbers, in train order.
func (r Running) Numbers() []int {
	out := make([]int, len(r.Pulls))
	for i, p := range r.Pulls {
		out[i] = p.Number
	}
	return out
}

// complete says whether r holds every commit Land needs, each pull
// request's head a full SHA (the exact commit merged): a saved train missing
// one lands nothing (fail closed).
func (r Running) complete() bool {
	if len(r.Pulls) == 0 || r.Branch == "" || !FullSHA(r.Base) {
		return false
	}
	for _, p := range r.Pulls {
		if p.Number <= 0 || !FullSHA(p.Head) || p.After == "" {
			return false
		}
	}
	return true
}

// Lander merges a train's pull requests on the base branch, for Land.
type Lander interface {
	// BaseHead reads the base branch's head now (a full SHA).
	BaseHead(ctx context.Context) (string, error)
	// Merge merges pull request p into the base branch at exactly p.Head,
	// with the repository's merge method, after every hold Mergepace's own
	// merge has (decided again now): an error when it didn't merge.
	Merge(ctx context.Context, p TrainPull) error
}

// Stop is why Land stopped before every pull request merged; StopNone when
// all did.
type Stop string

const (
	// StopNone: every pull request merged and the base branch holds the
	// train's files.
	StopNone Stop = ""
	// StopNotGreen: the train's CI isn't green (red, or not finished), so
	// nothing merges.
	StopNotGreen Stop = "not_green"
	// StopMoved: something else moved the base branch, so it no longer
	// holds what the train tested.
	StopMoved Stop = "moved"
	// StopHeld: a pull request didn't merge (a hold, the code host
	// refused, or the saved train is incomplete).
	StopHeld Stop = "held"
	// StopUnread: the base branch couldn't be read, so nothing more
	// merges.
	StopUnread Stop = "unread"
)

// Landed is what Land did.
type Landed struct {
	// Merged are the pull requests merged, in order; Left the ones that
	// weren't, which a new train may take.
	Merged, Left []TrainPull
	Stop         Stop
	// Err is the error that stopped it, when one did.
	Err error
}

// ErrTrainIncomplete: the saved train misses a commit Land needs.
var ErrTrainIncomplete = errors.New("the saved merge train misses a commit, so Mergepace merges nothing from it")

// Land merges train r in repository repoID, when green says its CI passed
// on r.Head: each pull request in train order through l, then a check that
// the base branch holds exactly the train's files after it (r.Pulls[i].After).
// It stops at the first pull request that doesn't merge, and when the base
// branch moved by anything else; it merges nothing when the train isn't
// green, the base branch moved since the train was built, or the saved
// train is incomplete. The train ends either way: its branch is deleted.
// The caller holds the repository's train lock.
func (t Train) Land(ctx context.Context, repoID string, r Running, green bool, l Lander) Landed {
	defer t.End(ctx, repoID, r.Branch)
	out := Landed{Left: slices.Clone(r.Pulls)}
	switch {
	case t.Host == nil || !t.Host.Caps().Has(codehost.CapTrain):
		out.Stop, out.Err = StopHeld, codehost.ErrUnsupported
		return out
	case !green:
		out.Stop = StopNotGreen
		return out
	case !r.complete():
		out.Stop, out.Err = StopHeld, ErrTrainIncomplete
		return out
	}
	// The base branch must still be where the train began.
	if stop, err := t.holds(ctx, repoID, l, r.Base); stop != StopNone {
		out.Stop, out.Err = stop, err
		return out
	}
	for i, p := range r.Pulls {
		if err := l.Merge(ctx, p); err != nil {
			out.Stop, out.Err = StopHeld, err
			return out
		}
		out.Merged = append(out.Merged, p)
		out.Left = slices.Clone(r.Pulls[i+1:])
		// Something else may have merged just before: then the base
		// branch isn't what the train tested, and nothing more merges.
		if stop, err := t.holds(ctx, repoID, l, p.After); stop != StopNone {
			out.Stop, out.Err = stop, err
			return out
		}
	}
	return out
}

// holds says whether the base branch's head holds the same files as commit
// want: StopNone when it does, StopMoved when it doesn't, StopUnread when
// either can't be read.
func (t Train) holds(ctx context.Context, repoID string, l Lander, want string) (Stop, error) {
	head, err := l.BaseHead(ctx)
	if err != nil || head == "" {
		if err == nil {
			err = errors.New("the base branch's head is unknown")
		}
		return StopUnread, err
	}
	if head == want {
		return StopNone, nil
	}
	same, err := t.Host.SameTree(ctx, repoID, head, want)
	if err != nil {
		return StopUnread, err
	}
	if !same {
		return StopMoved, nil
	}
	return StopNone, nil
}

// End deletes a train's branch: its train ended. It is best effort, as in
// Build: a branch left behind holds nothing that merges.
func (t Train) End(ctx context.Context, repoID, branch string) {
	if t.Host == nil || branch == "" {
		return
	}
	t.drop(ctx, repoID, branch)
}

// CancelCI stops the CI of train r that is still queued or running, when r
// ended without landing (#936): nothing can merge from it any more, and its
// jobs take runners the next train waits for. Only the runs of r's exact
// head on r's own branch (TrainBranch of its number) are asked for; a train
// whose branch or head isn't known stops nothing (fail closed), and the
// adapter checks the commit is exactly one it can name. A
// host that can't stop runs answers codehost.ErrUnsupported, one that may
// not codehost.ErrCancelNotAllowed. It answers how many runs it stopped.
func (t Train) CancelCI(ctx context.Context, repoID string, r Running) (int, error) {
	if t.Host == nil || r.Number <= 0 || r.Branch != TrainBranch(r.Number) || r.Head == "" {
		return 0, codehost.ErrUnsupported
	}
	return codehost.CancelRuns(ctx, t.Host, repoID, r.Branch, r.Head)
}

// A merge train that ends without landing stops its CI (#936; decision:
// owner, 2026-12-24). The code host doesn't stop a run when its branch is
// deleted, and each train has its own branch, so a repository's own
// "cancel in progress" setting doesn't either: the old run's jobs would
// take runners the next train waits for. Once the end is saved, the caller
// hands the ended train to StopEndedCI: the runs still queued or running on
// that train's own branch, at its exact head, are asked to stop (CancelCI);
// nothing else ever is. A landed train's branch is "" by then, so it is
// left alone.
//
// It runs in the background, once per end, as best effort: a host that
// can't stop runs, a connection that may not (it lacks the permission),
// an error or a slow answer never holds up the next train or a
// merge. Nothing reads the stopped run afterwards: its train ended, so its
// CI event finds another train running, or none, and no pull request has
// the train's commit as its head, so it starts no builder and no re-run.

// StopCIFor caps one ended train's stop of its CI.
const StopCIFor = time.Minute

// StopEndedCI stops the CI still running for train r of repo ("owner/name"
// on h), which just ended without landing, through start (the caller's
// background start, which keeps a panic from stopping the server). Nothing
// starts when h can't stop runs, or r has no branch (a landed train's) or
// head. ctx carries the caller's values only: the stop has its own time
// limit and outlives the caller.
func StopEndedCI(ctx context.Context, h codehost.Host, repo string, r Running, start func(name string, fn func()), log *slog.Logger) {
	if _, ok := h.(codehost.RunCanceller); !ok || r.Branch == "" || r.Head == "" || start == nil {
		return
	}
	ctx = integration.WithCaller(context.WithoutCancel(ctx), "merge train")
	start("merge train: stop an ended train's CI", func() {
		ctx, cancel := context.WithTimeout(ctx, StopCIFor)
		defer cancel()
		info, err := h.Repo(ctx, repo)
		if err != nil || info.ID == "" {
			log.Warn("merge train: couldn't read the repository, so an ended train's CI runs to its end", "repo", repo, "train", r.Number, "err", err)
			return
		}
		n, err := Train{Host: h}.CancelCI(ctx, info.ID, r)
		switch {
		case errors.Is(err, codehost.ErrUnsupported), errors.Is(err, codehost.ErrCancelNotAllowed):
			log.Debug("merge train: an ended train's CI can't be stopped here; it runs to its end", "repo", repo, "train", r.Number, "err", err)
		case err != nil:
			log.Warn("merge train: couldn't stop an ended train's CI; it runs to its end", "repo", repo, "train", r.Number, "stopped", n, "err", err)
		case n > 0:
			log.Info("merge train: stopped an ended train's CI", "repo", repo, "train", r.Number, "runs", n)
		}
	})
}
