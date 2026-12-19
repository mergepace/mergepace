package web

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/recovery"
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
//     gates: branch updates on, not given up);
//   - recheck_merge: a green, approved pull request not merged
//     (queueCheck).
//
// pause_connection, run_again, end_claim and start_fixer get no targets
// yet (no saved fact names them here), so they are never offered: the
// helper can't pick what the case doesn't list.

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

// recoveryAct runs candidate c on repo, once: it checks c is still a
// target saved facts show (still), saves the try and counts it in the day
// (refused: nothing runs), then runs it. It returns what was done, in
// plain words, or why it wasn't.
func (s *Server) recoveryAct(ctx context.Context, db RecoveryActions, repo string, c recovery.Candidate, facts recovery.Facts, perDay int, heads map[string]string, still func(recovery.Candidate) bool) (string, bool) {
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
		if !ok || !okRepo || heads[c.Target] == "" {
			return "didn't " + c.String() + ": its head isn't known", false
		}
		// The same gates as the watchdog's own update (updateNoFixer).
		if cfg, err := s.repoConfigChecked(ctx, repo); settingsStop(err) || !cfg.BranchUpdatesOn() || !s.branchUpdatesAllowed(repo) {
			return "didn't " + c.String() + ": branch updates are off here", false
		}
		if _, given := s.branchGivenUp(repo, pr, heads[c.Target]); given {
			return "didn't " + c.String() + ": updating it was given up", false
		}
		if !s.updateMovedBranch(ctx, repo, owner, name, pr, heads[c.Target]) {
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
