package route

import (
	"context"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// MaxClosingRefs is the most refs one pull request's text can name for
// ending tasks (tasks design, "Ending tasks"): the rest are not read.
const MaxClosingRefs = taskhelp.MaxClosingRefs

// The reader takes refs as long as the built-in list's longest: a
// compile-time check that the two stay equal (a negative constant can't be
// a uint).
const _ = uint(BuiltinRefMax-taskhelp.RefMax) + uint(taskhelp.RefMax-BuiltinRefMax)

// ClosingRefs is the refs text says it finishes (taskhelp.ClosingRefs, the
// one reader of them). The text is from outside: a ref read here is only a
// candidate. What a merge ends is decided by KnownRefs, which keeps only
// refs that exist.
func ClosingRefs(text string) []string { return taskhelp.ClosingRefs(text) }

// KnownRef is a ref of ClosingRefs that exists in a repository.
type KnownRef struct {
	Ref string
	// Owner is the one enabled task source that owns Ref and has it among
	// its tasks, or nil: a "#" ref (GitHub's, never read here) or a ref
	// only a claim is on.
	Owner TaskSource
	// also are the other sources that have Ref too (a task added to
	// Mergepace's list before its tracker was connected): it ends in each,
	// so it isn't handed out again from there.
	also []TaskSource
	// Claimed says a claim on Ref is in force.
	Claimed bool
}

// KnownRefs keeps, of refs (from ClosingRefs), the ones that exist in repo
// (tasks design, "Ending tasks"), in order: a "#" ref, which GitHub owns,
// as it always has; any other only if an enabled task source owns it and
// has it among its tasks, or a claim on it is in force. So "Fixes the
// login bug" names nothing when no task or claim "the" exists. Only the
// sources that own one of refs are read, each once. An error (the settings
// or a source can't be read) is returned with no refs: nothing is decided
// on half a read. A ConnectedSource that can't be read is passed over for a
// ref another source has, so an outage there never keeps the others' tasks
// open; a ref no other source has may be its own, so that is the error.
func (r *Router) KnownRefs(ctx context.Context, repo string, refs []string) ([]KnownRef, error) {
	var others []string
	for _, ref := range refs {
		if issueNumber(ref) == 0 {
			others = append(others, ref)
		}
	}
	claimed := map[string]bool{}
	owner := map[string]TaskSource{}
	also := map[string][]TaskSource{}
	unread := map[string]error{}
	if len(others) > 0 {
		active, err := r.Leases.ReadActive(repo, r.now())
		if err != nil {
			return nil, err
		}
		for _, l := range active {
			claimed[l.Task] = true
		}
		cfg, err := r.cfg(repo)
		if err != nil {
			return nil, err
		}
		for _, src := range r.taskSources(repo, cfg) {
			var mine []string
			for _, ref := range others {
				if src.Owns(ref) {
					mine = append(mine, ref)
				}
			}
			if len(mine) == 0 {
				continue
			}
			tasks, err := src.Tasks(ctx, repo)
			if _, ok := src.(ConnectedSource); ok && err != nil && ctx.Err() == nil {
				for _, ref := range mine {
					unread[ref] = err
				}
				continue
			}
			if err != nil {
				return nil, err
			}
			has := make(map[string]bool, len(tasks))
			for _, t := range tasks {
				has[t.Ref] = true
			}
			for _, ref := range mine {
				switch {
				case !has[ref]:
				case owner[ref] == nil:
					owner[ref] = src
				default:
					also[ref] = append(also[ref], src)
				}
			}
		}
	}
	for _, ref := range others {
		if err := unread[ref]; err != nil && owner[ref] == nil {
			return nil, err
		}
	}
	var out []KnownRef
	for _, ref := range refs {
		switch {
		case issueNumber(ref) > 0:
			out = append(out, KnownRef{Ref: ref})
		case owner[ref] != nil || claimed[ref]:
			out = append(out, KnownRef{Ref: ref, Owner: owner[ref], also: also[ref], Claimed: claimed[ref]})
		}
	}
	return out, nil
}

// EndMerged ends the tasks a pull request merged into repo's default
// branch names (refs, from ClosingRefs; tasks design, "Ending tasks"):
// for each that exists (KnownRefs), its claims are released as done and
// Done is called on the source that owns it. "#" refs are left alone:
// GitHub closes the issue, and its own issues closed event releases the
// claims (as before), so a "Fixes #7" GitHub links nothing for (in a
// code block or a quote) ends nothing. The caller checks the merge is into
// the default branch and not from a fork. It returns the refs whose claims
// it released; on an error, what was done stays done and the rest can be
// tried again (releasing and Done are both safe to repeat).
func (r *Router) EndMerged(ctx context.Context, repo string, refs []string) ([]string, error) {
	known, err := r.KnownRefs(ctx, repo, refs)
	if err != nil {
		return nil, err
	}
	var released []string
	acted := false
	defer func() {
		if acted {
			r.Invalidate(repo) // a task ended or a claim freed: no older list
		}
	}()
	for _, k := range known {
		if issueNumber(k.Ref) > 0 {
			continue
		}
		if k.Claimed {
			// Its agent is told at its next call that the work merged (#2752).
			n, err := r.Leases.ReleaseTaskEnded(repo, k.Ref, "done", lease.EndPRMerged)
			if err != nil {
				return released, err
			}
			if n > 0 {
				acted = true
				released = append(released, k.Ref)
			}
		}
		if k.Owner != nil {
			acted = true
			var failed error // the first; the task still ends in the sources that answer
			for _, src := range append([]TaskSource{k.Owner}, k.also...) {
				if err := src.Done(ctx, repo, k.Ref); err != nil && failed == nil {
					failed = err
				}
			}
			if failed != nil {
				return released, failed
			}
		}
	}
	return released, nil
}
