package web

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/recovery/savedfacts"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// Recovery's safe actions in Fix mode (docs/design/recovery/README.md,
// "The safe list"; #163). Each runs through the same function as its
// button or self-heal, after the try is saved and counted in the day
// (TryRecoveryAction), and only on a target saved facts still show as the
// case said. Wired in this part:
//   - hand_out_again: a task the dispatcher holds for its review rounds or
//     for a person (handOutTask, Today's "Hand it out again");
//   - update_branch: a failing pull request with no fixer coming, at the
//     head the watchdog named (updateMovedBranch, with the watchdog's own
//     gates: branch updates on, not given up, no changes asked);
//   - recheck_merge: a green, approved pull request not merged
//     (queueCheck).
//
//   - pause_connection: only pauses (a person resumes), the Agents page's
//     own setLauncherPausedBy;
//   - run_again: the Run again button's rerunOtherApps;
//   - start_fixer: an ask the dispatcher's next run honours
//     (askRecoveryFix), using one of the head's remaining tries.
//
// end_claim gets no targets. An action with no target is never offered:
// the helper can't pick what the case doesn't list.

// RecoveryActions is the saved state the actions need (store.DB).
type RecoveryActions interface {
	RecoveryTried(ctx context.Context, repo string, now time.Time) (map[string]bool, error)
	RecoveryActionsToday(ctx context.Context, repo string, now time.Time) (int, error)
	TryRecoveryAction(ctx context.Context, repo, key string, perDay int, now time.Time) (bool, error)
}

// recoveryWho is who the saved records say did an action.
const recoveryWho = "Mergepace (recovery)"

// recoveryAct runs candidate c on repo, once: it checks c is still a
// target saved facts show (still), saves the try under key and counts it
// in the day (refused: nothing runs), then runs it, done by who (the saved
// records' name: recoveryWho, or operator.Team for an operator's fix,
// #827). It returns what was done, in plain words, or why it wasn't.
func (s *Server) recoveryAct(ctx context.Context, db RecoveryActions, repo string, c recovery.Candidate, key, who string, perDay int, refs savedfacts.Refs, still func(recovery.Candidate) bool) (string, bool) {
	if !still(c) {
		return "didn't " + c.String() + ": it no longer applies", false
	}
	if !s.recoveryTargetHolds(ctx, repo, c, refs) {
		return "didn't " + c.String() + ": it no longer applies", false
	}
	ok, err := db.TryRecoveryAction(ctx, repo, key, perDay, s.Now())
	if err != nil {
		return "didn't " + c.String() + ": its try couldn't be saved", false
	}
	if !ok {
		return "didn't " + c.String() + ": tried already, or the day's actions are used up", false
	}
	switch c.Action {
	case recovery.HandOutAgain:
		if e := s.handOutTask(ctx, repo, c.Target, who, 0); e != nil {
			return "tried to hand " + c.Target + " out again: " + e.msg, false
		}
		return "handed " + c.Target + " out again", true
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
		if !ok || !okRepo || refs.Heads[c.Target] == "" {
			return "didn't " + c.String() + ": its head isn't known", false
		}
		// The same gates as the watchdog's own update (updateNoFixer).
		if changesAskedKept(s, repo, pr, refs.Heads[c.Target]) {
			return "didn't " + c.String() + ": " + changesAskedSkip, false
		}
		if cfg, err := s.repoConfigChecked(ctx, repo); settingsStop(err) || !cfg.BranchUpdatesOn() || !s.branchUpdatesAllowed(repo) {
			return "didn't " + c.String() + ": branch updates are off here", false
		}
		if _, given := s.branchGivenUp(repo, pr, refs.Heads[c.Target]); given {
			return "didn't " + c.String() + ": updating it was given up", false
		}
		if !s.updateMovedBranch(ctx, repo, owner, name, pr, refs.Heads[c.Target]) {
			return "tried to bring " + c.Target + " up to date; it was refused or done already", false
		}
		return "brought " + c.Target + " up to date with its base branch", true
	case recovery.PauseConnection:
		l, found := s.recoveryLauncher(ctx, repo, refs.Conns[c.Target])
		if !found {
			return "didn't " + c.String() + ": it no longer applies", false
		}
		done, err := s.setLauncherPausedFound(ctx, l, true, who)
		if err != nil {
			return "tried to pause " + c.Target + ": it couldn't be saved", false
		}
		if !done {
			return "didn't pause " + c.Target + ": that connection is gone", false
		}
		return "paused " + c.Target, true
	case recovery.RunAgain:
		pr, ok := prOf(c.Target)
		if !ok {
			return "didn't " + c.String() + ": not a pull request", false
		}
		_, _, err := s.rerunOtherApps(ctx, repo, pr)
		switch {
		case err == nil:
			return "asked the other app's check on " + c.Target + " to run again", true
		case errors.Is(err, errRunAgainRecent):
			return "the other app's check on " + c.Target + " was asked to run again a moment ago", true
		case errors.Is(err, errRunAgainNotPending), errors.Is(err, errRunAgainNone):
			return "didn't " + c.String() + ": it no longer applies", false
		}
		return runAgainFailed(c.Target, err), false
	case recovery.StartFixer:
		pr, ok := prOf(c.Target)
		if !ok || refs.Heads[c.Target] == "" {
			return "didn't " + c.String() + ": its head isn't known", false
		}
		s.askRecoveryFix(repo, pr, refs.Heads[c.Target])
		return "asked for one more fixer on " + c.Target, true
	}
	return "didn't " + c.String() + ": that action isn't on here", false
}

// runAgainFailed says why the check on target wasn't asked to run again,
// by whose side it failed: this server can't ask, the code host couldn't be
// reached, or it didn't take the ask.
func runAgainFailed(target string, err error) string {
	switch {
	case errors.Is(err, errRunAgainOff):
		return "didn't run the check on " + target + " again: this server can't ask for a check to run again"
	case errors.Is(err, errRunAgainUnread):
		return "tried to run the check on " + target + " again: the code host couldn't be reached"
	}
	return "tried to run the check on " + target + " again: the code host didn't take it"
}

// recoveryPullHolds re-reads, right before the action, the head saved for
// pull request target (the check Mergepace posted last) and says whether it
// is still the head the case named. Nothing saved to read (no database) leaves
// the run's own findings as the only facts; a saved read that fails, or finds
// no row or another head, counts as changed (fail closed).
func recoveryPullHolds(ctx context.Context, db PostedCheckStore, repo, target, head string) bool {
	if db == nil {
		return true
	}
	pr, ok := prOf(target)
	if !ok {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, postedReadFor)
	defer cancel()
	c, found, err := db.PostedCheckOf(rctx, repo, pr)
	if err != nil || !found {
		return false
	}
	return head == "" || c.Head == head
}

// recoveryLauncher is repo's launcher id, from saved data only (no code
// host read).
func (s *Server) recoveryLauncher(ctx context.Context, repo, id string) (launcher.Launcher, bool) {
	if id == "" || s.Launch.Store == nil {
		return launcher.Launcher{}, false
	}
	ls, err := s.launchersOf(ctx, repo, false)
	if err != nil {
		return launcher.Launcher{}, false
	}
	i := slices.IndexFunc(ls, func(l launcher.Launcher) bool { return l.ID == id })
	if i < 0 {
		return launcher.Launcher{}, false
	}
	return ls[i], true
}

// recoveryTargetHolds re-reads what the action's target stands on, just
// before its try is saved, for every action: the connection still isn't
// paused, the other app's check is still pending at the same head, a task
// is still set aside, a pull request is still at the head the case named.
// What the run found is never trusted alone: the case may have waited for
// the helper.
func (s *Server) recoveryTargetHolds(ctx context.Context, repo string, c recovery.Candidate, refs savedfacts.Refs) bool {
	switch c.Action {
	case recovery.PauseConnection:
		l, found := s.recoveryLauncher(ctx, repo, refs.Conns[c.Target])
		return found && !l.Paused
	case recovery.RunAgain:
		pr, ok := prOf(c.Target)
		if !ok {
			return false
		}
		head, _, pending := s.otherAppPendingMark(repo, pr)
		return pending && head == refs.Heads[c.Target] && recoveryPullHolds(ctx, s.postedStore(), repo, c.Target, refs.Heads[c.Target])
	case recovery.RecheckMerge, recovery.UpdateBranch, recovery.StartFixer:
		return recoveryPullHolds(ctx, s.postedStore(), repo, c.Target, refs.Heads[c.Target])
	}
	return true // hand_out_again: recoveryStillFn reads the dispatcher's held list now
}

// askRecoveryFix keeps an ask for one more fixer on pull request pr at
// head, for the dispatcher's next run to read (takeRecoveryFixes). It is
// held in memory, not saved, because it is for one run only: if it is lost
// (a restart before that run), the check that made it is saved as tried, and
// the stuck pull request is shown to a person as before. It is bounded like
// the other recovery memory.
func (s *Server) askRecoveryFix(repo string, pr int, head string) {
	m := s.recoveryMemory()
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(repo)
	asks, _ := m.fixes.Get(key)
	asks = maps.Clone(asks)
	if asks == nil {
		asks = map[int]string{}
	}
	asks[pr] = head
	m.fixes.Put(key, asks)
}

// takeRecoveryFixes returns repo's fixer asks (pull request -> head) and
// forgets them: each is read by one dispatcher run.
func (s *Server) takeRecoveryFixes(repo string) map[int]string {
	m := s.recoveryMemory()
	m.mu.Lock()
	defer m.mu.Unlock()
	key := strings.ToLower(repo)
	asks, ok := m.fixes.Get(key)
	if !ok {
		return nil
	}
	m.fixes.Delete(key)
	return asks
}

// prOf reads "PR #12".
func prOf(ref string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(ref, "PR #"))
	return n, err == nil && n > 0 && strings.HasPrefix(ref, "PR #")
}

// recoveryStillFn says whether a candidate still applies, from what the
// dispatcher's last run holds and the findings of this run: a task still
// set aside, a pull request still named by a finding.
func (s *Server) recoveryStillFn(repo string, findings []watchdog.Finding) func(recovery.Candidate) bool {
	return func(c recovery.Candidate) bool {
		switch c.Action {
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
		case recovery.RecheckMerge, recovery.UpdateBranch, recovery.StartFixer:
			want := watchdog.ApprovedNotMerged
			if c.Action != recovery.RecheckMerge {
				want = watchdog.FailingNoFixer
			}
			for _, x := range findings {
				if x.Invariant == want && fmt.Sprintf("PR #%d", x.PR) == c.Target && (c.Action != recovery.StartFixer || x.Head != "") {
					return true
				}
			}
		case recovery.PauseConnection, recovery.RunAgain:
			return true // re-read at the target (recoveryTargetHolds)
		}
		return false
	}
}
