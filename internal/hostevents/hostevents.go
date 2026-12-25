// Package hostevents acts on what happens to a change of a connected
// repository (docs/design/hosts): it is recorded, a merge ends the tasks it
// finishes, and one closed without merging stops its agents. The events come
// from the hosts' webhooks (internal/hosthooks). Tasks is also how a merge on
// the main host ends its tasks.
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

// Tasks ends the tasks that merged changes finish, on any host.
type Tasks struct {
	// EndMerged ends the tasks with these refs, those that exist
	// (route.Router.EndMerged): safe to repeat.
	EndMerged func(ctx context.Context, repo string, refs []string) ([]string, error)
	Fixes     Fixes // nil: nobody is told
	Log       *slog.Logger
}

// Merge is a merged change, as far as its tasks need it. The caller has checked
// it isn't from a fork: anyone can open one and name a task in it.
type Merge struct {
	Number              int
	Base, DefaultBranch string // DefaultBranch "" (not known) ends nothing
	Body, Commit        string
	At                  time.Time
}

// End ends the tasks m's text says it finishes ("Done LIN-482":
// route.ClosingRefs), when it merged into the default branch: their claims are
// released and the source that owns each is told it is done. Only refs of tasks
// or claims that exist count. An error means it couldn't be told (the settings
// or a task source couldn't be read), and the event should come again.
func (t Tasks) End(ctx context.Context, repo string, m Merge) error {
	if m.DefaultBranch == "" || m.Base != m.DefaultBranch {
		return nil
	}
	refs := route.ClosingRefs(m.Body)
	if len(refs) == 0 {
		return nil
	}
	// Before its task is done: how it was made is still on it.
	if t.Fixes != nil {
		if err := t.Fixes.ErrorFixMerged(ctx, repo, refs, m.Commit, m.At); err != nil {
			return fmt.Errorf("couldn't watch a merged fix of an app error: %w", err)
		}
	}
	released, err := t.EndMerged(ctx, repo, refs)
	for _, ref := range released {
		t.Log.Info("claim released", "repo", repo, "task", ref, "pr", m.Number, "event", "merged")
	}
	return err
}

// Handler acts on the steps of changes.
type Handler struct {
	Claims Claims
	Tasks  Tasks
	// Record keeps the step for the pages, the stats and the merge brake.
	Record func(ctx context.Context, repo string, number int, step codehost.Step)
	// Closed is told the text of a change closed without merging.
	Closed func(ctx context.Context, repo, body string)
	Now    func() time.Time
	Log    *slog.Logger
}

// Arrived acts on what happened to change number of repo. An error means the
// tasks or claims of a merge couldn't be ended, and the event should come
// again: nothing is done twice then.
func (h Handler) Arrived(ctx context.Context, repo string, number int, step codehost.Step) error {
	h.Record(ctx, repo, number, step)
	if step.FromFork || !h.recent(step.At) {
		return nil
	}
	switch step.What {
	case codehost.StepMerged:
		return h.merged(ctx, repo, number, step)
	case codehost.StepClosed:
		h.Closed(ctx, repo, step.Body)
		h.mark(repo, step.Head, h.Claims.MarkEnded)
	case codehost.StepReopened:
		h.mark(repo, step.Head, h.Claims.DropEnded)
	}
	return nil
}

// recent says whether a step at at may still end something.
func (h Handler) recent(at time.Time) bool {
	now := h.Now()
	return at.After(now.Add(-recentFor)) && at.Before(now.Add(aheadMax))
}

// mark has set say, or take back, that the change of branch closed. A failure is
// only logged: its agent then works on, or is still told to stop, as before.
func (h Handler) mark(repo, branch string, set func(repo, task, reason string) (int, error)) {
	if branch == "" {
		return
	}
	if n, err := set(repo, branch, lease.EndPRClosed); err != nil {
		h.Log.Warn("host events: couldn't change a change's claims", "repo", repo, "task", branch, "err", err)
	} else if n > 0 {
		h.Log.Info("host events: a change's claims changed", "repo", repo, "task", branch)
	}
}

// merged ends the claims under the change's branch, and its tasks.
func (h Handler) merged(ctx context.Context, repo string, number int, step codehost.Step) error {
	var claims error
	if step.Head != "" {
		_, claims = h.Claims.ReleaseTaskEnded(repo, step.Head, "done", lease.EndPRMerged)
	}
	ctx, cancel := context.WithTimeout(ctx, endFor)
	defer cancel()
	m := Merge{Number: number, Base: step.Base, DefaultBranch: step.DefaultBranch, Body: step.Body, Commit: step.MergeCommit, At: step.At}
	// A host may not send an event again by itself, so a failure is tried once
	// more here.
	err := h.Tasks.End(ctx, repo, m)
	if err != nil && ctx.Err() == nil {
		err = h.Tasks.End(ctx, repo, m)
	}
	return errors.Join(claims, err)
}
