package web

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// Recovery's safe actions in Fix mode (docs/design/recovery/README.md,
// "The safe list"; #163). Each runs through the same function as its
// button or self-heal, after the try is saved and counted in the day
// (TryRecoveryAction), and only on a target saved facts still show as the
// case said. Wired:
//   - hand_out_again: a task the dispatcher holds for its review rounds or
//     for a person (handOutTask, Today's "Hand it out again");
//   - pause_connection: a connection (launcher) whose last starts all
//     ended at once or never called in, from its saved starts
//     (pauseAgentLauncher, the launcher row's Pause); a person resumes it;
//   - update_branch: a failing pull request with no fixer coming, at the
//     head the watchdog named (updateMovedBranch, with the watchdog's own
//     gates: branch updates on, not given up);
//   - recheck_merge: a green, approved pull request not merged
//     (queueCheck).
//
// end_claim waits for #120. run_again and start_fixer get no targets (see
// the question on #163), so they are never offered: the helper can't pick
// what the case doesn't list.

// RecoveryActions is the saved state the actions need (store.DB).
type RecoveryActions interface {
	RecoveryTried(ctx context.Context, repo string, now time.Time) (map[string]bool, error)
	RecoveryActionsToday(ctx context.Context, repo string, now time.Time) (int, error)
	TryRecoveryAction(ctx context.Context, repo, key string, perDay int, now time.Time) (bool, error)
}

// recoveryWho is who the saved records say did an action.
const recoveryWho = "Mergepace (recovery)"

// recoveryTargets adds the targets saved facts name to facts: the tasks
// set aside (from the dispatcher's holds), the failing heads with no fixer
// coming and the approved pull requests not merged (from the findings),
// and returns each pull request's head for update_branch. The holds are
// also added as facts, by reason code.
func recoveryTargets(facts *recovery.Facts, held []dispatch.HeldReason, findings []watchdog.Finding) map[string]string {
	heads := map[string]string{}
	for _, h := range held {
		task := strings.TrimSpace(h.Task)
		switch {
		case task != "":
			facts.Holds = append(facts.Holds, recovery.Hold{Ref: task, Reason: string(h.Code)})
		case h.PR > 0:
			facts.Holds = append(facts.Holds, recovery.Hold{Ref: "PR #" + strconv.Itoa(h.PR), Reason: string(h.Code)})
		}
		if task != "" && (h.Code == dispatch.HeldReviewRounds || h.Code == dispatch.HeldNeedsPerson) {
			facts.SetAside = append(facts.SetAside, task)
		}
	}
	for _, x := range findings {
		if x.PR <= 0 || x.NeedsYou == "" {
			continue // only where the rules' own self-heal was tried
		}
		ref := "PR #" + strconv.Itoa(x.PR)
		if x.Invariant == watchdog.FailingNoFixer && x.Head != "" {
			facts.Behind = append(facts.Behind, ref)
			heads[ref] = x.Head
			if facts.Conds == nil {
				facts.Conds = map[string]string{}
			}
			facts.Conds[ref] = x.Head
		}
	}
	return heads
}

// recoveryLastEnds is how many of a connection's newest starts its case
// line shows: enough for pause_connection's FastEndsToPause.
const recoveryLastEnds = recovery.FastEndsToPause + 2

// recoveryConnections adds repo's connections (its launchers, numbered in
// ID order) and how their newest starts ended, from the saved starts, to
// facts, and returns each "connection N" target's launcher ID. A launcher
// is its own condition: pause_connection is tried once per connection.
// Unreadable, none are added, so pause_connection isn't offered.
func (s *Server) recoveryConnections(ctx context.Context, facts *recovery.Facts, repo string, now time.Time) map[string]string {
	if s.Launch.Store == nil {
		return nil
	}
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil || len(ls) == 0 {
		return nil
	}
	starts, err := s.healthStartsOf(ctx, repo, "", now)
	if err != nil {
		return nil
	}
	slices.SortFunc(ls, func(a, b launcher.Launcher) int { return strings.Compare(a.ID, b.ID) })
	out := map[string]string{}
	for i, l := range ls {
		target := "connection " + strconv.Itoa(i+1)
		facts.Connections = append(facts.Connections, recovery.Connection{
			Num: i + 1, Kind: l.Kind, Paused: l.Paused, Silent: l.Broken != "",
			LastEnds: recoveryEnds(starts, l.ID, now),
		})
		out[target] = l.ID
		if facts.Conds == nil {
			facts.Conds = map[string]string{}
		}
		facts.Conds[target] = l.ID
	}
	return out
}

// recoveryEnds is how launcher id's newest starts ended, newest first, at
// most recoveryLastEnds: running (not called in yet within the call-in
// window, or not ended), never_called_in, ended_at_once (within
// agentFailFast of its start) or done.
func recoveryEnds(starts []launcher.Start, id string, now time.Time) []recovery.End {
	var own []launcher.Start
	for _, st := range starts {
		if st.LauncherID == id {
			own = append(own, st)
		}
	}
	slices.SortStableFunc(own, func(a, b launcher.Start) int { return b.At.Compare(a.At) })
	var out []recovery.End
	for _, st := range own {
		if len(out) == recoveryLastEnds {
			break
		}
		switch {
		case st.CalledIn.IsZero() && now.Sub(st.At) < launcher.CallInWindow, !st.CalledIn.IsZero() && st.Ended.IsZero():
			out = append(out, recovery.EndRunning)
		case st.CalledIn.IsZero():
			out = append(out, recovery.EndNoCallIn)
		case st.Ended.Sub(st.At) < agentFailFast:
			out = append(out, recovery.EndFast)
		default:
			out = append(out, recovery.EndDone)
		}
	}
	return out
}

// endedAtOnce says whether the newest FastEndsToPause of ends all ended
// at once or never called in: pause_connection's condition.
func endedAtOnce(ends []recovery.End) bool {
	if len(ends) < recovery.FastEndsToPause {
		return false
	}
	for _, e := range ends[:recovery.FastEndsToPause] {
		if e != recovery.EndFast && e != recovery.EndNoCallIn {
			return false
		}
	}
	return true
}

// recoveryAct runs candidate c on repo, once: it checks c is still a
// target saved facts show (still), saves the try and counts it in the day
// (refused: nothing runs), then runs it. targets are the targets' saved
// names (a pull request's head, a connection's launcher ID). It returns
// what was done, in plain words, or why it wasn't.
func (s *Server) recoveryAct(ctx context.Context, db RecoveryActions, repo string, c recovery.Candidate, facts recovery.Facts, perDay int, targets map[string]string, still func(recovery.Candidate) bool) (string, bool) {
	if !still(c) {
		return "didn't " + c.String() + ": it no longer applies", false
	}
	ok, err := db.TryRecoveryAction(ctx, repo, facts.Key(c), perDay, s.Now())
	if err != nil {
		return "didn't " + c.String() + ": its try couldn't be saved", false
	}
	if !ok {
		return "didn't " + c.String() + ": tried already, or the day's actions are used up", false
	}
	switch c.Action {
	case recovery.HandOutAgain:
		if e := s.handOutTask(ctx, repo, c.Target, recoveryWho, 0); e != nil {
			return "tried to hand " + c.Target + " out again: " + e.msg, false
		}
		return "handed " + c.Target + " out again", true
	case recovery.PauseConnection:
		l, err := s.pauseAgentLauncher(ctx, repo, targets[c.Target], recoveryWho)
		if err != nil {
			return "tried to pause " + c.Target + "; it couldn't be saved", false
		}
		if l == nil {
			return "tried to pause " + c.Target + "; it was paused already or is gone", false
		}
		return "paused connection " + l.ID + " (its last starts ended at once); resume it on the Agents page", true
	case recovery.RecheckMerge:
		pr, ok := prOf(c.Target)
		if !ok {
			return "didn't " + c.String() + ": not a pull request", false
		}
		s.queueCheck(repo, pr)
		return "checked the merge of " + c.Target + " again", true
	case recovery.UpdateBranch:
		pr, ok := prOf(c.Target)
		owner, name, okRepo := strings.Cut(repo, "/")
		if !ok || !okRepo || targets[c.Target] == "" {
			return "didn't " + c.String() + ": its head isn't known", false
		}
		// The same gates as the watchdog's own update (updateNoFixer).
		if cfg, err := s.repoConfigChecked(ctx, repo); settingsStop(err) || !cfg.BranchUpdatesOn() || !s.branchUpdatesAllowed(repo) {
			return "didn't " + c.String() + ": branch updates are off here", false
		}
		if _, given := s.branchGivenUp(repo, pr, targets[c.Target]); given {
			return "didn't " + c.String() + ": updating it was given up", false
		}
		if !s.updateMovedBranch(ctx, repo, owner, name, pr, targets[c.Target]) {
			return "tried to bring " + c.Target + " up to date; it was refused or done already", false
		}
		return "brought " + c.Target + " up to date with its base branch", true
	}
	return "didn't " + c.String() + ": that action isn't on here", false
}

// prOf reads "PR #12".
func prOf(ref string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(ref, "PR #"))
	return n, err == nil && n > 0 && strings.HasPrefix(ref, "PR #")
}

// recoveryStillFn says whether a candidate still applies, from what the
// dispatcher's last run holds, the findings of this run and the saved
// launchers and starts read again: a task still set aside, a pull request
// still named by a finding, a connection still on whose newest starts
// still all ended at once.
func (s *Server) recoveryStillFn(ctx context.Context, repo string, findings []watchdog.Finding, targets map[string]string) func(recovery.Candidate) bool {
	return func(c recovery.Candidate) bool {
		switch c.Action {
		case recovery.PauseConnection:
			id := targets[c.Target]
			if id == "" || s.Launch.Store == nil {
				return false
			}
			l, found, err := s.findLauncher(ctx, repo, id)
			if err != nil || !found || l.Paused {
				return false
			}
			now := s.Now()
			starts, err := s.healthStartsOf(ctx, repo, id, now)
			return err == nil && endedAtOnce(recoveryEnds(starts, id, now))
		case recovery.HandOutAgain:
			if s.Launch.Held == nil {
				return false
			}
			for _, h := range s.Launch.Held(repo) {
				if strings.TrimSpace(h.Task) == c.Target && (h.Code == dispatch.HeldReviewRounds || h.Code == dispatch.HeldNeedsPerson) {
					return true
				}
			}
			return false
		case recovery.RecheckMerge, recovery.UpdateBranch:
			want := watchdog.ApprovedNotMerged
			if c.Action == recovery.UpdateBranch {
				want = watchdog.FailingNoFixer
			}
			for _, x := range findings {
				if x.Invariant == want && fmt.Sprintf("PR #%d", x.PR) == c.Target {
					return true
				}
			}
		}
		return false
	}
}
