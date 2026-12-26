// Package hostevents acts on what happens to a change of a connected
// repository (docs/design/hosts): it is recorded, a merge ends the tasks it
// finishes, and one closed without merging stops its agents. The events come
// from the hosts' webhooks (internal/hosthooks).
package hostevents

import (
	"context"
	"errors"
	"fmt"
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
	// EndMerged and Fixed are as Ends has them.
	EndMerged func(ctx context.Context, repo string, refs []string) ([]string, error)
	Fixed     func(ctx context.Context, repo string, refs []string, commit string, at time.Time) error
	// Record keeps the step for the pages, the stats and the merge brake.
	Record func(ctx context.Context, repo string, number int, step codehost.Step)
	// Closed is told the text of a change closed without merging, as the main host's
	// webhook does (the repository files task it finishes); nil: nobody.
	Closed func(ctx context.Context, repo, body string)
	Now    func() time.Time // nil: time.Now
	Log    *slog.Logger
}

// Arrived acts on what happened to change number of repo. An error means the
// tasks or claims couldn't be ended, and the event should come again: nothing
// is done twice then.
func (h Handler) Arrived(ctx context.Context, repo string, number int, step codehost.Step) error {
	h.Record(ctx, repo, number, step)
	if step.What == codehost.StepClosed && !step.FromFork && step.Head != "" && h.Closed != nil {
		// Like the main host's path, with no check of the time: it is safe to repeat.
		h.Closed(ctx, repo, step.Body)
	}
	// Anyone can open a change from a fork and name a task in it.
	if step.FromFork || !h.recent(step.At) {
		return nil
	}
	switch step.What {
	case codehost.StepMerged:
		return h.merged(ctx, repo, step)
	case codehost.StepClosed:
		h.markOnly(repo, step.Head, "mark", func() (int, error) {
			return h.Claims.MarkEnded(repo, step.Head, lease.EndPRClosed)
		})
	case codehost.StepReopened:
		h.markOnly(repo, step.Head, "unmark", func() (int, error) {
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

// markOnly marks or unmarks a branch's claims and only logs a failure, as
// the main host's webhook does. Nothing gets looser by it (the agent works on, as
// before) and a repeat of the event isn't needed to mend it: the claim ends at
// its own time. Answering with an error would only have the host send the
// event again, over and over, for a mark that doesn't decide anything.
func (h Handler) markOnly(repo, branch, what string, change func() (int, error)) {
	if err := h.branch(repo, branch, change); err != nil {
		h.Log.Warn("host events: couldn't "+what+" a change's claims", "repo", repo, "task", branch, "err", err)
	}
}

// merged ends the claims under the change's branch and, for a merge into the
// default branch, the tasks its text says it finishes.
func (h Handler) merged(ctx context.Context, repo string, step codehost.Step) error {
	err := h.branch(repo, step.Head, func() (int, error) {
		return h.Claims.ReleaseTaskEnded(repo, step.Head, "done", lease.EndPRMerged)
	})
	m := Merge{DefaultBranch: step.DefaultBranch, Base: step.Base, Body: step.Body, Commit: step.MergeCommit, At: step.At}
	if len(m.refs()) == 0 {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, endFor)
	defer cancel()
	ends := Ends{EndMerged: h.EndMerged, Fixed: h.Fixed, Log: h.Log}
	// A host may not send an event again by itself, so a failure is tried once
	// more here.
	end := ends.End(ctx, repo, m)
	if end != nil && ctx.Err() == nil {
		end = ends.End(ctx, repo, m)
	}
	return errors.Join(err, end)
}

// Merge is a change merged into Base: what ending its tasks reads.
type Merge struct {
	// DefaultBranch is the repository's; unknown ("") counts as not Base.
	DefaultBranch, Base string
	// Body is the change's text: only its closing refs are read
	// (route.ClosingRefs).
	Body   string
	Commit string // the merge commit
	At     time.Time
}

// refs are the tasks the merge ends: none unless it went into the default
// branch.
func (m Merge) refs() []string {
	if m.DefaultBranch == "" || m.Base != m.DefaultBranch {
		return nil
	}
	return route.ClosingRefs(m.Body)
}

// Ends are what ending a merged change's tasks asks, for every host (the main host's
// webhook and the connected hosts' alike).
type Ends struct {
	// EndMerged ends the tasks with these refs, those that exist
	// (route.Router.EndMerged): safe to repeat.
	EndMerged func(ctx context.Context, repo string, refs []string) ([]string, error)
	// Fixed is Fixes, asked before the tasks end; nil watches no fix.
	Fixed func(ctx context.Context, repo string, refs []string, commit string, at time.Time) error
	Log   *slog.Logger
}

// End ends the tasks merge m of a change says it finishes ("Done LIN-482"),
// when it merged into the default branch: their claims are released and the
// source that owns each is told it is done. The caller has checked the change
// isn't from a fork. An error: they couldn't be ended (the settings or a task
// source couldn't be read), and it should be tried again; nothing is done
// twice then.
func (e Ends) End(ctx context.Context, repo string, m Merge) error {
	refs := m.refs()
	if len(refs) == 0 {
		return nil
	}
	// Before its task is done: how it was made is still on it.
	if e.Fixed != nil {
		if err := e.Fixed(ctx, repo, refs, m.Commit, m.At); err != nil {
			return fmt.Errorf("app errors: watching a merged fix: %w", err)
		}
	}
	released, err := e.EndMerged(ctx, repo, refs)
	for _, ref := range released {
		e.Log.Info("claim released", "repo", repo, "task", ref)
	}
	return err
}
