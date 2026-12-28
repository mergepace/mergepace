package web

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
)

// reviewIsIn says the review of ans's head is done, or the rules need none:
// the fresh-base hold is then the last thing between it and merging, so
// catching up with main (a builder, or Mergepace's own branch update) is
// worth the CI run it starts (#5056). A head still waiting for a reviewer
// isn't: its hold may be older than the review (a base change ends the
// approvals given before it), and the update would only restart its CI.
// A held answer counts only when it was allowed before the hold (brake and
// wasAllowed): a brake on an unreviewed head says nothing of its review
// (#5480). A head waiting only for agent checks has its reviews in
// (ChecksOnly). One a rule still waits for a review on doesn't (rulesWait).
func reviewIsIn(ans mergeAnswer) bool {
	return !ans.rulesWait && (ans.Allowed || ans.ChecksOnly || (ans.brake != "" && ans.wasAllowed))
}

// testsRunReviewIn says the tests of ans's head are still running and the
// review its rules ask for is in (#5805): it isn't allowed yet, so reviewIsIn
// is false, yet it waits for its tests and not for a review. Failing tests
// are not running ones.
func testsRunReviewIn(ans mergeAnswer) bool {
	return ans.CI == github.ChecksPending && !ans.Allowed && ans.reviewInOnceGreen
}

// startApprovedOn reports whether evs hold an approval through Mergepace of
// pull request pr at head by a run Mergepace started (a name ending in a
// start ID; only a reviewer start may approve). Mergepace's reviewer starts
// take a stable name of their own choosing ("reviewer-s-…"), and two start
// IDs of one name count as one reviewer (agentname.Same; docs/merge-rules.md),
// so a reviewer started for that head again would add nothing (#1484):
// none is started. Another reviewer (a session with another name, its own
// access key, or a person) still can approve it. An approval given at or
// before the pull request's base branch last changed was about another
// diff and no longer counts (#1631), so it holds nothing (#1841):
// baseChangedSince(at) says whether the base changed at or after at. It is
// asked only for an approval that would hold the head, so a pull request
// with none reads no timeline; nil keeps every approval.
func startApprovedOn(evs []events.Event, pr int, head string, baseChangedSince func(at time.Time) bool) bool {
	return len(startApprovals(evs, pr, head, baseChangedSince)) > 0
}

// maxApprovingStarts bounds the starts startApprovals names for one head.
const maxApprovingStarts = 5

// startApprovals is startApprovedOn's approvals by their start IDs (lower
// case, each once, at most maxApprovingStarts, in the events' order): the
// runs Mergepace started that approved pull request pr at head.
func startApprovals(evs []events.Event, pr int, head string, baseChangedSince func(at time.Time) bool) []string {
	var out []string
	for _, e := range evs {
		if e.Kind != events.Approved || e.PR != pr || !strings.EqualFold(strings.TrimSpace(e.Detail), head) {
			continue
		}
		_, id, ok := launcher.StartIDFromAgent(strings.TrimSpace(e.Agent))
		if !ok {
			continue
		}
		id = strings.ToLower(strings.TrimSpace(id))
		if slices.Contains(out, id) || (baseChangedSince != nil && baseChangedSince(e.At)) {
			continue
		}
		out = append(out, id)
		if len(out) >= maxApprovingStarts {
			break
		}
	}
	return out
}

// approvingLaunchers are the IDs of the launchers that made starts (each
// once): the launchers whose reviewer runs approved a head (#2879). nil
// when one of the starts can't be read, isn't found, or names no launcher,
// so the decider starts no other launcher for the head (fail closed: it is
// held as before). A start capped out by maxApprovingStarts is never
// named, so with that many the head is held too.
func (s *Server) approvingLaunchers(ctx context.Context, repo string, starts []string) []string {
	if len(starts) == 0 || len(starts) >= maxApprovingStarts {
		return nil
	}
	var out []string
	for _, id := range starts {
		st, found, err := s.readStart(ctx, repo, id)
		if err != nil || !found || strings.TrimSpace(st.LauncherID) == "" {
			return nil
		}
		if !slices.Contains(out, st.LauncherID) {
			out = append(out, st.LauncherID)
		}
	}
	return out
}

// reviewNeed is what the dispatcher, Stuck and the agent plan all read about
// whether a pull request's head still needs a reviewer start (#4323).
type reviewNeed struct {
	// Approving are the starts whose runs approved the head (startApprovals).
	Approving []string
	// Through are the launchers those runs came through (approvingLaunchers):
	// nil when any of them can't be told (fail closed).
	Through []string
	// Reviewing: a reviewer run through another launcher works on the head
	// now, so it is being reviewed: no start, hold or "needs a reviewer".
	Reviewing bool
}

// Approved says a run Mergepace started already approved the head: a reviewer
// of the same launcher started again would be the same reviewer (#1484).
func (n reviewNeed) Approved() bool { return len(n.Approving) > 0 }

// Held says no reviewer is started for the head and nobody is reviewing it:
// approved by Mergepace's own starts, with no other launcher's run on it.
func (n reviewNeed) Held() bool { return n.Approved() && !n.Reviewing }

// reviewNeedOn reads reviewNeed for pull request pr at head: the one
// decision the dispatcher, Stuck and the agent plan share. evs are the kept
// events; updated is the pull request's updated_at (read only when an
// approval is found; zero keeps nothing); caller names the reader in the
// warning when the base branch's timeline can't be read; reads is a run's
// shared timeline reads (nil elsewhere). It reads the starts only for a head
// a run Mergepace started approved, and only when every approving launcher
// is known.
func (s *Server) reviewNeedOn(ctx context.Context, repo string, evs []events.Event, pr int, head, caller string, updated func() time.Time, reads *baseChangeReads) reviewNeed {
	if !startApprovedOn(evs, pr, head, nil) {
		return reviewNeed{}
	}
	var at time.Time
	if updated != nil {
		at = updated()
	}
	n := reviewNeed{Approving: startApprovals(evs, pr, head, s.dispatchBaseChangesAt(ctx, repo, pr, head, at, caller, reads))}
	if !n.Approved() {
		return n
	}
	n.Through = s.approvingLaunchers(ctx, repo, n.Approving)
	n.Reviewing = len(n.Through) > 0 && s.reviewingThrough(ctx, repo, pr, head, n.Through)
	return n
}

// reviewingThrough reports whether a reviewer start for pr at head, through
// a launcher not in through, still runs (dispatch.StartRunning, with the
// call-ins the server has seen). Starts the launcher refused or limited
// don't count; starts that can't be read count as none.
func (s *Server) reviewingThrough(ctx context.Context, repo string, pr int, head string, through []string) bool {
	db, ok := s.Launch.Store.(headStarter)
	if !ok {
		return false
	}
	starts, err := db.HeadStarts(ctx, repo, []string{head})
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("couldn't read the reviewer starts of a head; it counts as not being reviewed", "repo", repo, "pr", pr, "err", err)
		}
		return false
	}
	for _, st := range starts {
		if st.Role != launcher.RoleReviewer || st.Rule != string(dispatch.RuleReview) || st.PR != pr || !strings.EqualFold(st.Head, head) ||
			st.Result == launcher.ResultFailed || st.Result == launcher.ResultLimited || st.LauncherID == "" ||
			slices.ContainsFunc(through, func(id string) bool { return strings.EqualFold(id, st.LauncherID) }) {
			continue
		}
		d := dispatch.Start{Role: dispatch.RoleReviewer, At: st.At, CalledIn: !st.CalledIn.IsZero(), LastSeen: st.CalledIn, Ended: !st.Ended.IsZero()}
		if at, ok := s.Launch.callIns.lastSeen(repo, st.ID); ok && at.After(d.LastSeen) {
			d.LastSeen = at
		}
		if dispatch.StartRunning(d, s.Now()) {
			return true
		}
	}
	return false
}
