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

// recoveryCallInGrace is how long after its start an agent may take to call
// in before it counts as never called in.
const recoveryCallInGrace = 10 * time.Minute

// recoveryInputs is what the dispatcher's run already read, for the facts
// the safe actions need: nothing here is a new read of the code host.
type recoveryInputs struct {
	held      []dispatch.HeldReason
	findings  []watchdog.Finding
	starts    []launcher.Start // newest first
	launchers []launcher.Launcher
	pulls     []watchdogPull
	now       time.Time
}

// recoveryRefs are the targets recoveryTargets named, for the actions to
// check and run: each pull request's head, and each connection's launcher.
type recoveryRefs struct {
	heads map[string]string // "PR #12" -> head
	conns map[string]string // "connection 2" -> launcher ID
}

// startEnd is how st ended at now, from what the start saved.
func startEnd(st launcher.Start, now time.Time) recovery.End {
	switch {
	case st.Result == launcher.ResultFailed || st.Result == launcher.ResultLimited:
		return recovery.EndRefused
	case !st.Ended.IsZero():
		if st.Ended.Sub(st.At) < agentFailFast {
			return recovery.EndFast
		}
		if st.CalledIn.IsZero() {
			return recovery.EndNoCallIn // ran, ended, never called in
		}
		return recovery.EndDone
	case st.CalledIn.IsZero() && now.Sub(st.At) > recoveryCallInGrace:
		return recovery.EndNoCallIn
	}
	return recovery.EndRunning
}

// kindToken is a launcher's kind as a plain lower-case token, or "".
func kindToken(kind string) string {
	k := strings.ToLower(strings.TrimSpace(kind))
	if k == "" || len(k) > 40 {
		return ""
	}
	for i, r := range k {
		if !(r >= 'a' && r <= 'z' || (i > 0 && (r >= '0' && r <= '9' || r == '_'))) {
			return ""
		}
	}
	return k
}

// recoveryTargets adds the targets saved facts name to facts: the tasks
// set aside (from the dispatcher's holds), the failing heads with no fixer
// coming and the approved pull requests not merged (from the findings), the
// connections (numbered 1.. in launcher ID order, by number and kind only),
// the pull requests whose other-app check is pending (pending says which)
// and the heads that still have a fixer try left. The holds are also added
// as facts, by reason code.
func recoveryTargets(facts *recovery.Facts, in recoveryInputs, pending func(pr int) bool) recoveryRefs {
	refs := recoveryRefs{heads: map[string]string{}, conns: map[string]string{}}
	setCond := func(ref, v string) {
		if facts.Conds == nil {
			facts.Conds = map[string]string{}
		}
		facts.Conds[ref] = v
	}
	for _, h := range in.held {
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
	for _, x := range in.findings {
		if x.PR <= 0 || x.NeedsYou == "" {
			continue // only where the rules' own self-heal was tried
		}
		ref := "PR #" + strconv.Itoa(x.PR)
		if x.Invariant == watchdog.FailingNoFixer && x.Head != "" {
			facts.Behind = append(facts.Behind, ref)
			refs.heads[ref] = x.Head
			setCond(ref, x.Head)
			if recoveryFixerLeft(in.starts, x.PR, x.Head) {
				if facts.FixerLeft == nil {
					facts.FixerLeft = map[string]bool{}
				}
				facts.FixerLeft[ref] = true
			}
		}
	}
	if pending != nil {
		for _, p := range in.pulls {
			if p.pr > 0 && p.head != "" && pending(p.pr) {
				ref := "PR #" + strconv.Itoa(p.pr)
				facts.RunAgainOn = append(facts.RunAgainOn, ref)
				refs.heads[ref] = p.head
				setCond(ref, p.head)
			}
		}
	}
	ls := slices.Clone(in.launchers)
	slices.SortFunc(ls, func(a, b launcher.Launcher) int { return strings.Compare(a.ID, b.ID) })
	for i, l := range ls {
		num := i + 1
		var ends []recovery.End
		for _, st := range in.starts {
			if st.LauncherID == l.ID {
				ends = append(ends, startEnd(st, in.now))
			}
		}
		facts.Connections = append(facts.Connections, recovery.Connection{Num: num, Kind: kindToken(l.Kind), Paused: l.Paused, LastEnds: ends})
		refs.conns["connection "+strconv.Itoa(num)] = l.ID
		setCond("connection "+strconv.Itoa(num), l.ID) // the try follows the launcher, not its number
	}
	return refs
}

// recoveryFixerLeft: head of pr has fewer than dispatch.MaxFixTriesPerHead
// claimed ci_failing builder starts in starts.
func recoveryFixerLeft(starts []launcher.Start, pr int, head string) bool {
	n := 0
	for _, st := range starts {
		if st.Role == launcher.RoleBuilder && st.Rule == string(dispatch.RuleCIFailing) && st.PR == pr && st.Head == head && st.ClaimGranted {
			n++
		}
	}
	return n < dispatch.MaxFixTriesPerHead
}

// recoveryAct runs candidate c on repo, once: it checks c is still a
// target saved facts show (still), saves the try and counts it in the day
// (refused: nothing runs), then runs it. It returns what was done, in
// plain words, or why it wasn't.
func (s *Server) recoveryAct(ctx context.Context, db RecoveryActions, repo string, c recovery.Candidate, facts recovery.Facts, perDay int, refs recoveryRefs, still func(recovery.Candidate) bool) (string, bool) {
	if !still(c) {
		return "didn't " + c.String() + ": it no longer applies", false
	}
	if !s.recoveryTargetHolds(ctx, repo, c, refs) {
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
		if !ok || !okRepo || refs.heads[c.Target] == "" {
			return "didn't " + c.String() + ": its head isn't known", false
		}
		// The same gates as the watchdog's own update (updateNoFixer).
		if cfg, err := s.repoConfigChecked(ctx, repo); settingsStop(err) || !cfg.BranchUpdatesOn() || !s.branchUpdatesAllowed(repo) {
			return "didn't " + c.String() + ": branch updates are off here", false
		}
		if _, given := s.branchGivenUp(repo, pr, refs.heads[c.Target]); given {
			return "didn't " + c.String() + ": updating it was given up", false
		}
		if !s.updateMovedBranch(ctx, repo, owner, name, pr, refs.heads[c.Target]) {
			return "tried to bring " + c.Target + " up to date; it was refused or done already", false
		}
		return "brought " + c.Target + " up to date with its base branch", true
	case recovery.PauseConnection:
		l, found := s.recoveryLauncher(ctx, repo, refs.conns[c.Target])
		if !found {
			return "didn't " + c.String() + ": it no longer applies", false
		}
		done, err := s.setLauncherPausedFound(ctx, l, true, recoveryWho)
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
		return "tried to run the check on " + c.Target + " again: the code host didn't take it", false
	case recovery.StartFixer:
		pr, ok := prOf(c.Target)
		if !ok || refs.heads[c.Target] == "" {
			return "didn't " + c.String() + ": its head isn't known", false
		}
		s.askRecoveryFix(repo, pr, refs.heads[c.Target])
		return "asked for one more fixer on " + c.Target, true
	}
	return "didn't " + c.String() + ": that action isn't on here", false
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
// before its try is saved: the connection still isn't paused, the other
// app's check is still pending at the same head.
func (s *Server) recoveryTargetHolds(ctx context.Context, repo string, c recovery.Candidate, refs recoveryRefs) bool {
	switch c.Action {
	case recovery.PauseConnection:
		l, found := s.recoveryLauncher(ctx, repo, refs.conns[c.Target])
		return found && !l.Paused
	case recovery.RunAgain:
		pr, ok := prOf(c.Target)
		if !ok {
			return false
		}
		head, _, pending := s.otherAppPendingMark(repo, pr)
		return pending && head == refs.heads[c.Target]
	}
	return true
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
