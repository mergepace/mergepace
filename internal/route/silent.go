package route

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
)

// Claims of silent starts (#542; launch design, "Mergepace runs the team",
// part 3): a claim made under a start ID outlives the run that made it when
// the run ends without giving it back. Such a claim is released once its
// agent (the name with that start ID) hasn't called Mergepace for
// SilentStartAfter and its task's pull request is open on a head pushed
// after the claim: the work was handed in, and the claim only keeps the
// task's files busy. Claims not made by a start keep their expiry.
//
// "After the claim" is after the agent first held the task (Lease.Granted):
// a start that gives its claim back and claims the same task again a
// moment later keeps its first grant time, so the pull request it opened
// in between still counts (#2232); a claim taken over from another agent
// counts from the take-over.

// SilentStartAfter is how long a start's claim goes without a call from
// its agent before it may be released.
const SilentStartAfter = 15 * time.Minute

// SilentStartKind is the lease event kind (lease.Store.OnEvent) of a claim
// released this way; the event log records it as claim_released with this
// reason.
const SilentStartKind = "start_silent"

// ReleaseSilentStarts releases repo's claims of silent starts and returns
// them. pushed gives when an open pull request's current head was pushed
// (zero: not known, and that pull request doesn't count). The pull
// requests are the router's view (cached like Status), so it costs no
// extra read of the git host.
func (r *Router) ReleaseSilentStarts(ctx context.Context, repo string, pushed func(pr int) time.Time) ([]lease.Lease, error) {
	now := r.now()
	quiet := now.Add(-SilentStartAfter)
	var silent []lease.Lease
	for _, l := range r.Leases.Active(repo, now) {
		if _, _, ok := launcher.StartIDFromAgent(l.Agent); ok && !l.LastNews().After(quiet) {
			silent = append(silent, l)
		}
	}
	if len(silent) == 0 {
		return nil, nil // nothing to read
	}
	snap, err := r.view(ctx, repo)
	if err != nil {
		return nil, hostErr(err)
	}
	var out []lease.Lease
	for _, l := range silent {
		handedIn := false
		for pr := range ownPulls(snap, l.Task, l.Agent) {
			if at := pushed(pr); !at.IsZero() && at.After(l.Granted) {
				handedIn = true
				break
			}
		}
		if !handedIn {
			continue
		}
		ok, err := r.Leases.ReleaseQuiet(l.ID, quiet, SilentStartKind)
		if err != nil {
			return out, err
		}
		if ok {
			out = append(out, l)
		}
	}
	return out, nil
}

// RunEndedKind is the lease event kind of a claim released because its
// start's run sent its final report (ReleaseEnded); the event log
// records it as claim_released with this detail.
const RunEndedKind = "run_ended"

// RunEndedWhy is the reason noted with a give-back of a claim whose run
// ended while no pull request was open: the task page reads it as "Run
// ended", not "Handed in" (internal/why).
const RunEndedWhy = "its run ended"

// StartClaims is the claims repo has now that were made under startID.
func (r *Router) StartClaims(repo, startID string) []lease.Lease {
	startID = strings.ToLower(strings.TrimSpace(startID))
	if startID == "" {
		return nil
	}
	var out []lease.Lease
	for _, l := range r.Leases.Active(repo, r.now()) {
		if _, id, ok := launcher.StartIDFromAgent(l.Agent); ok && id == startID {
			out = append(out, l)
		}
	}
	return out
}

// ReleaseEnded releases claims, those of a run that has just ended (#6499;
// StartClaims), and returns the ones it released. Only the claims given
// are touched: another agent's, any made without a start ID, and one the
// run's start made since, keep their expiry.
//
//   - A claim whose task has an open pull request of its own is released
//     as ReleaseSilentStarts does: quietly, not counted as a give-back.
//   - Any other is released as an ordinary give-back (lease.Store.Release:
//     the release mark, the give-back count and the task's hold).
//   - A claim given back with its pushed branch is already gone (the
//     hand-off is saved with the task, handoff.go), so it is kept as is.
//
// The pull requests are read from the router's cached view only, so a run's
// report never waits on the git host. With none cached the claim is
// released quietly: an open pull request can't be ruled out, and a
// give-back it would wrongly count is the stricter error.
func (r *Router) ReleaseEnded(repo string, claims []lease.Lease) []lease.Lease {
	now := r.now()
	snap := r.cachedSnapshot(repo)
	var out []lease.Lease
	for _, l := range claims {
		open := snap == nil || len(ownPulls(snap, l.Task, l.Agent)) > 0
		if open {
			if ok, err := r.Leases.ReleaseQuiet(l.ID, now, RunEndedKind); err != nil {
				r.logger().Warn("route: couldn't release the claim of a run that ended", "repo", repo, "task", l.Task, "err", err)
			} else if ok {
				out = append(out, l)
			}
			continue
		}
		r.NoteGiveBackWhy(repo, l.Task, RunEndedWhy)
		if err := r.Leases.Release(l.ID); err != nil {
			if !errors.Is(err, lease.ErrNotFound) {
				r.logger().Warn("route: couldn't release the claim of a run that ended", "repo", repo, "task", l.Task, "err", err)
			}
			continue
		}
		out = append(out, l)
	}
	return out
}
