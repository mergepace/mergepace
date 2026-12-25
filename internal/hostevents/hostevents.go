// Package hostevents acts on what happens to a change of a connected
// repository (docs/design/hosts): it is recorded, a merge ends the tasks it
// finishes, and one closed without merging stops its agents. The events come
// from the hosts' webhooks (internal/hosthooks).
package hostevents

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

const (
	// recentFor is how old a step may be and still end tasks or claims: an
	// event can be sent again long after, when its task is open once more.
	// aheadMax is how far ahead the host's clock may be.
	recentFor, aheadMax = 3 * 24 * time.Hour, 10 * time.Minute
	// endFor bounds ending a merged change's tasks: the host waits for the
	// answer.
	endFor = 8 * time.Second
)

// Claims are the agents' claims (*lease.Store).
type Claims interface {
	ReleaseTaskEnded(repo, task, kind, reason string) (int, error)
	MarkEnded(repo, task, reason string) (int, error)
	DropEnded(repo, task, reason string) (int, error)
}

// Fixes is told which tasks a merge ends, so an app error's fix is watched
// after its deploy.
type Fixes interface {
	ErrorFixMerged(ctx context.Context, repo string, refs []string, commit string, at time.Time) error
}

// Handler acts on the steps of changes.
type Handler struct {
	Claims Claims
	// EndMerged ends the tasks with these refs, those that exist
	// (route.Router.EndMerged): safe to repeat.
	EndMerged func(ctx context.Context, repo string, refs []string) ([]string, error)
	// Fixed is Fixes, asked before the tasks end.
	Fixed func(ctx context.Context, repo string, refs []string, commit string, at time.Time) error
	// Record keeps the step for the pages, the stats and the merge brake.
	Record func(ctx context.Context, repo string, number int, step codehost.Step)
	Now    func() time.Time // nil: time.Now
	Log    *slog.Logger
}

// Arrived acts on what happened to change number of repo. An error means the
// tasks or claims couldn't be ended, and the event should come again: nothing
// is done twice then.
func (h Handler) Arrived(ctx context.Context, repo string, number int, step codehost.Step) error {
	h.Record(ctx, repo, number, step)
	// Anyone can open a change from a fork and name a task in it.
	if step.FromFork || !h.recent(step.At) {
		return nil
	}
	switch step.What {
	case codehost.StepMerged:
		return h.merged(ctx, repo, step)
	case codehost.StepClosed:
		return h.branch(repo, step.Head, func() (int, error) {
			return h.Claims.MarkEnded(repo, step.Head, lease.EndPRClosed)
		})
	case codehost.StepReopened:
		return h.branch(repo, step.Head, func() (int, error) {
			return h.Claims.DropEnded(repo, step.Head, lease.EndPRClosed)
		})
	}
	return nil
}

// recent says whether a step at at may still end something.
func (h Handler) recent(at time.Time) bool {
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	return !at.IsZero() && at.After(now().Add(-recentFor)) && at.Before(now().Add(aheadMax))
}

// branch changes the claims held under the change's own branch.
func (h Handler) branch(repo, branch string, change func() (int, error)) error {
	if branch == "" {
		return nil
	}
	n, err := change()
	if err == nil && n > 0 {
		h.Log.Info("host events: a change's claims changed", "repo", repo, "task", branch)
	}
	return err
}

// merged ends the claims under the change's branch and, for a merge into the
// default branch, the tasks its text says it finishes.
func (h Handler) merged(ctx context.Context, repo string, step codehost.Step) error {
	err := h.branch(repo, step.Head, func() (int, error) {
		return h.Claims.ReleaseTaskEnded(repo, step.Head, "done", lease.EndPRMerged)
	})
	refs := route.ClosingRefs(step.Body)
	if step.DefaultBranch == "" || step.Base != step.DefaultBranch || len(refs) == 0 {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, endFor)
	defer cancel()
	// A host may not send an event again by itself, so a failure is tried once
	// more here.
	end := h.end(ctx, repo, refs, step)
	if end != nil && ctx.Err() == nil {
		end = h.end(ctx, repo, refs, step)
	}
	return errors.Join(err, end)
}

func (h Handler) end(ctx context.Context, repo string, refs []string, step codehost.Step) error {
	// Before its task is done: how it was made is still on it.
	if err := h.Fixed(ctx, repo, refs, step.MergeCommit, step.At); err != nil {
		return err
	}
	released, err := h.EndMerged(ctx, repo, refs)
	for _, ref := range released {
		h.Log.Info("host events: claim released", "repo", repo, "task", ref)
	}
	return err
}
