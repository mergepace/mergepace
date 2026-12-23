package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
)

// Posting the merge rules check run for one pull request.

// runCheck decides and posts the check for one pull request. It returns
// how long to wait before trying again when it couldn't (0: done).
func (s *Server) runCheck(ctx context.Context, repo string, pr, tries int) time.Duration {
	if wait := max(s.offFor(repo), s.hostWait()); wait > 0 {
		return wait // tried again once GitHub may accept it
	}
	wait, _ := s.postCheck(ctx, repo, pr, tries, true)
	return wait
}

// checkPosted is how postCheck went.
type checkPosted int

const (
	checkNotTried    checkPosted = iota // nothing posted: closed, unchanged, or an error
	checkPostOK                         // GitHub took the check
	checkPostRefused                    // GitHub refused it (403): checks are off for checkOffFor
)

// postCheck is runCheck without waiting out a refusal: "check again" on
// the refused check's card (setup.go) posts at once with it, and only a
// post GitHub takes turns the refusal off. merge says whether to merge
// what the rules allow once the check is posted (or unchanged); "check
// again" posts only (false), so no merge runs inside its request: the
// queue (queueRepoChecks) checks the pull request again after a post that
// worked, and merges then.
func (s *Server) postCheck(ctx context.Context, repo string, pr, tries int, merge bool) (time.Duration, checkPosted) {
	q := s.queue()
	s.forgetPR(repo, pr)
	ans, err := s.decideMerge(ctx, repo, pr)
	if errors.Is(err, errClosed) {
		if err := s.forgetYes(ctx, repo, pr, "", time.Time{}); err != nil {
			s.Log.Debug("merge check: couldn't forget a closed pull request's result", "repo", repo, "pr", pr, "err", err)
		}
		return 0, checkNotTried
	}
	var ge *github.Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return 0, checkNotTried // the pull request is gone, or the app was removed
	}
	var undecided *undecidedError
	if err != nil && !errors.As(err, &undecided) {
		s.Log.Warn("merge check: couldn't read the pull request; trying again", "repo", repo, "pr", pr, "err", err)
		return s.backoff(tries + 1), checkNotTried
	}
	var (
		run  github.CheckRun
		held bool
		prin principleReport
	)
	if undecided == nil {
		// The rule-checked principles on the head (principlecheck.go),
		// before the decision is kept: a failing Block-merge one keeps
		// Mergepace from merging it. A read that fails posts nothing and
		// tries again, as a decision that can't be read does.
		prin, err = s.checkPrinciples(ctx, ans)
		if err != nil {
			s.Log.Warn("merge check: couldn't read the changes for the principles; trying again", "repo", repo, "pr", pr, "err", err)
			return s.backoff(tries + 1), checkNotTried
		}
		if prin.holds() {
			ans.Allowed, ans.MergeWith = false, ""
		}
		// What fails with Send back on this head, for the dispatcher's
		// rule 5 (#3471): none forgets what an earlier head failed.
		s.noteSendBack(repo, pr, ans.Head, prin)
	}
	if undecided != nil {
		// Not decided until something on it changes (#2009): say why on
		// the head, so an earlier check doesn't stay there, and don't
		// try again; the next push or review queues it again. Nothing
		// merges: there is no decision to merge.
		merge = false
		run = s.undecidedRun(repo, pr, undecided)
		// Watch only holds nothing, this check included.
		if m, known := s.modeOf(repo); known && m == settings.ModeWatch {
			watchCheck(&run, mergeAnswer{})
			// For the Report's "What Mergepace would have done" (#2029).
			// A draft is skipped, as on the decided path (#2100): the
			// draft flag was read with the head, so no other read.
			s.wouldHold(mergeAnswer{Repo: repo, PR: pr, Head: undecided.head, Why: mergeFail(undecided), Draft: undecided.draft})
		}
	} else {
		s.keepAnswer(ans)
		s.notePhase(repo, pr, ans.Head, ans.phase) // right after the decision, before posting
		// The brake (mergebrake.go): main red holds the check too; the
		// stop after a bad merge is kept up to date here, so it is
		// noticed while the break is fresh.
		// Then the fresh-base rule (freshbase.go, #3757): an allowed head
		// whose base branch moved under it in its folders waits for CI on
		// the merged result, for people too, as main red does.
		if s.mainHold(ctx, &ans) || s.freshHold(&ans, false) {
			s.pausedTitle(&ans)
		}
		if policy, err := s.policyChecked(ctx, repo); !settingsStop(err) {
			s.mergeStop(repo, policy)
		}
		held = s.checkHeld(ans) // once: the summary and the key below agree
		run = s.checkRunHeld(ans, held)
		s.notWaitedFor(&run, repo) // apps that build nothing here (check_cifinish.go)
		applyPrinciples(&run, &ans, prin)
		// Watch only (mode.go): the check is neutral, never holding a
		// merge. A mode that can't be read keeps the check as it is.
		if m, known := s.modeOf(repo); known && m == settings.ModeWatch {
			watchCheck(&run, ans)
			s.wouldHold(ans) // for the Report's "What Mergepace would have done"
		}
	}
	key := checkKey(repo, pr)
	// The settings version is part of what was posted, so a change at any
	// level posts the result again with the version it was decided with.
	sig := run.HeadSHA + "|" + run.Status + "|" + run.Conclusion + "|" + run.Output.Title + "|" + ans.settingsKey
	if held {
		sig += "|held" // the summary changed: post it again
	}
	if ps := principleSig(prin); ps != "" {
		sig += "|principles:" + ps // a principle's line changed: post it again
	}
	if cs := checklistSig(ans.checklist); cs != "" {
		sig += "|checklist:" + cs // the checklist changed: post it again
	}
	// Waiting for CI (to finish, or to show up): only an event says when
	// it changes, so it is decided again if none comes (recheckCIWaits).
	ciWait := undecided == nil && ans.Outcome.Kind == mergerule.Never && ans.WaitsForCI &&
		(ans.CI == github.ChecksPending || ans.CI == github.ChecksNone)
	if ciWait && ans.CI == github.ChecksPending {
		// Only an empty check suite left: decided again when it stops
		// counting (check_cifinish.go, #169).
		s.suiteWaitWake(ctx, repo, pr, ans.Head)
	}
	now := s.Now()
	s.loadPostedCheck(ctx, key, repo, pr)
	q.mu.Lock()
	q.notePullHeadLocked(repo, run.HeadSHA, pr)
	forced, _ := q.force.Get(key)
	q.force.Delete(key)
	ciSince := time.Time{}
	if ciWait {
		ciSince = now
		if l, ok := q.last[key]; ok && l.head == run.HeadSHA && !l.ciSince.IsZero() && !l.ciSince.After(now) {
			ciSince = l.ciSince // still waiting on the same head: since then
		}
	}
	if l, ok := q.last[key]; ok && l.key == sig && !forced && (now.Sub(l.at) < checkSameFor || (l.saved && now.Sub(l.at) < checkKeep)) {
		l.decided = now // decided again on the same head: the sweep can skip it
		l.ciSince = ciSince
		q.last[key] = l
		q.noteCheckLocked(repo, pr)
		q.mu.Unlock()
		if merge {
			s.mergeIfShared(ctx, ans)
		}
		return 0, checkNotTried
	}
	q.mu.Unlock()
	// A "may merge" result is saved before it is posted, so the recheck
	// after a settings change finds it, whichever copy runs that and
	// after a restart. Not saved, it isn't posted: the check tries again.
	if run.Conclusion == "success" {
		if err := s.saveYes(ctx, repo, pr, run.HeadSHA, ans.settingsKey); err != nil {
			if forced {
				q.mu.Lock()
				q.force.Put(key, true)
				q.mu.Unlock()
			}
			s.Log.Warn("merge check: couldn't note the result in the database, so it isn't posted; trying again", "repo", repo, "pr", pr, "err", err)
			return s.backoff(tries + 1), checkNotTried
		}
	}
	oldVerdict, err := s.postMergeCheckPrevious(ctx, repo, run, false)
	if errors.Is(err, codehost.ErrUnsupported) {
		return 0, checkNotTried // this code host can't take the check: nothing to post
	}
	if err != nil {
		if forced { // not posted: the next try still has to post
			q.mu.Lock()
			q.force.Put(key, true)
			q.mu.Unlock()
		}
		if checkRefused(err) {
			q.mu.Lock()
			q.off[strings.ToLower(repo)] = now
			q.mu.Unlock()
			s.note(ctx, repo, setupcheck.Noted{CheckPosted: setupcheck.No, CheckPostedAt: now}) // Setup says so
			s.Log.Warn("merge check: GitHub refused it; give the app Checks: Read and write", "repo", repo)
			return checkOffFor, checkPostRefused
		}
		s.Log.Warn("merge check: couldn't post it; trying again", "repo", repo, "pr", pr, "err", err)
		return s.backoff(tries + 1), checkNotTried
	}
	status := run.Conclusion
	if status == "" {
		status = run.Status
	}
	// Compare with the verdict posted last. Without one in memory (a
	// restart, or the entry was dropped), compare with what the code host
	// had before this post, so the same verdict isn't logged again.
	before := oldVerdict
	q.mu.Lock()
	if l, ok := q.last[key]; ok {
		before = l.status
	}
	changed := before != status
	delete(q.off, strings.ToLower(repo))
	if len(q.last) > 10*checkQueued {
		q.last = map[string]postedCheck{}
	}
	posted := postedCheck{repo: repo, pr: pr, head: run.HeadSHA, key: sig, status: status, settings: ans.settingsKey, at: now, decided: now, ciSince: ciSince}
	q.last[key] = posted
	q.noteCheckLocked(repo, pr)
	q.mu.Unlock()
	s.savePostedCheck(ctx, posted)
	s.note(ctx, repo, setupcheck.Noted{CheckPosted: setupcheck.Yes, CheckPostedAt: now}) // saved only when it changed
	if status != "success" {
		// No longer "may merge": nothing to hold after a change.
		if err := s.forgetYes(ctx, repo, pr, "", time.Time{}); err != nil {
			s.Log.Debug("merge check: couldn't forget an earlier result in the database; a change may hold it once", "repo", repo, "pr", pr, "err", err)
		}
	}
	if changed {
		s.Events.Add(events.Event{Repo: repo, Kind: events.MergeCheck, PR: pr, Detail: status})
	}
	s.Log.Info("merge check posted", "repo", repo, "pr", pr, "status", run.Status, "conclusion", run.Conclusion)
	// A new decision is kept for the dispatcher (a review may now wait):
	// ask it to run now, not at its next regular run (#2725). Only a check
	// that changed gets here, so the same decision doesn't kick again.
	if undecided == nil {
		s.Launch.kickIfLaunchers(repo)
	}
	// Posted first, so a required merge rules check is green before
	// Mergepace merges (when the repository lets it).
	if merge {
		s.mergeIfShared(ctx, ans)
	}
	return 0, checkPostOK
}

// mergeIfShared is mergeAllowed with what the other server copies
// recorded lately read again first (events.Log.SharedKnown), as
// decideMerge read it: posting the check takes a moment, and a read that
// fails meanwhile holds this merge too (sharedHeld, #1284). Only a "yes"
// is read again; mergeAllowed does nothing with the rest.
func (s *Server) mergeIfShared(ctx context.Context, ans mergeAnswer) {
	if ans.Allowed && !ans.sharedHeld && ans.Head != "" && !s.Events.SharedKnown(ans.Repo) {
		ans.sharedHeld = true
	}
	s.mergeAllowed(ctx, ans)
}

// pausedTitle names the pause in the check's title too, in one line, when
// the repository is paused and the merge brake holds ans (mainHold: tests
// failing on main, or that can't be told), so both reasons nothing merges
// show at once. Only a pause that is read counts: one that can't be read
// changes nothing here (the brake's title already holds the check).
func (s *Server) pausedTitle(ans *mergeAnswer) {
	if ans.brake == "" {
		return
	}
	if p, _, err := s.pauseChecked(ans.Repo); err != nil || p == nil {
		return
	}
	rest := strings.TrimPrefix(ans.brake, "Waiting: ")
	ans.brake = "Waiting: merging is paused here; " + rest
}

// rateLimited tells GitHub's rate-limit and abuse refusals from missing
// permissions.
func rateLimited(ge *github.Error) bool {
	b := strings.ToLower(ge.Body)
	return strings.Contains(b, "rate limit") || strings.Contains(b, "abuse") || strings.Contains(b, "secondary")
}

// ciDidNotFinish is the merge check's title for CI where a job was cancelled
// or timed out and nothing failed a test (#84).
const ciDidNotFinish = "CI didn't finish: re-run once"

// checkRun turns a decision into the check GitHub shows.
func (s *Server) checkRun(ans mergeAnswer) github.CheckRun {
	return s.checkRunHeld(ans, s.checkHeld(ans))
}

// checkRunHeld is checkRun with held, whether it is on hold (checkHeld),
// worked out by the caller.
func (s *Server) checkRunHeld(ans mergeAnswer, held bool) github.CheckRun {
	run := github.CheckRun{Name: CheckName, HeadSHA: ans.Head}
	// failedNote names the failed CI check in the summary (#328).
	var failedNote string
	switch {
	case ans.Allowed:
		run.Status, run.Conclusion = "completed", "success"
		run.Output.Title = "Can be merged: " + lowerFirst(ans.Outcome.Describe())
	case ans.Draft:
		run.Status = "in_progress"
		run.Output.Title = "Waiting: mark it ready for review"
	case ans.Outcome.Kind == mergerule.Never && ans.WaitsForCI && ans.CI == github.ChecksPending:
		run.Status = "in_progress"
		run.Output.Title = "Waiting for CI to finish"
		if t := s.emptySuitesTitle(ans.Repo, ans.Head); t != "" {
			run.Output.Title = t
		}
	case ans.Outcome.Kind == mergerule.Never && ans.WaitsForCI && ans.CI == github.ChecksStopped:
		run.Status, run.Conclusion = "completed", "failure"
		run.Output.Title = ciStopped
	case ans.Outcome.Kind == mergerule.Never && ans.WaitsForCI && ans.CI == github.ChecksFailing:
		// Still a failure (it mustn't read as green or waiting), but named
		// for its cause, so it isn't taken for a second failure (#910).
		run.Status, run.Conclusion = "completed", "failure"
		run.Output.Title = "CI failed: fix it or run it again"
		if job, url := failedJob(ans.ciFailed, ans.ciFailedMore); job != "" {
			run.Output.Title = "CI failed: " + job
			failedNote = "The CI check that failed: " + job + "." + linkNote(url) + " Fix it or run it again."
		}
		if s.cleanupHead(ans.Repo, ans.PR, ans.Head) == notFinished {
			// A job was cancelled or timed out: nothing failed a test (#84).
			run.Output.Title, failedNote = ciDidNotFinish, ""
		}
	case ans.Outcome.Kind == mergerule.Never && ans.WaitsForCI && ans.CI == github.ChecksNone:
		run.Status = "in_progress"
		run.Output.Title = "Waiting: no CI checks on this commit yet"
	case ans.Outcome.Kind == mergerule.Never:
		run.Status, run.Conclusion = "completed", "failure"
		run.Output.Title = "The merge rules don't allow merging this"
	case ans.brake != "":
		run.Status = "in_progress"
		run.Output.Title = ans.brake
	default:
		run.Status = "in_progress"
		run.Output.Title = "Waiting: " + lowerFirst(ans.Outcome.Describe())
	}
	run.Output.Summary = ans.Why
	if failedNote != "" {
		run.Output.Summary += "\n\n" + failedNote
	}
	if ans.Needs != "" {
		run.Output.Summary += "\n\n**Needs:** " + ans.Needs
	}
	if held {
		// The rules allow it, and the check says so (Decide never reads
		// Facts.ChangesAsked), but neither Mergepace nor can_merge merges
		// it while changes are asked (#881): say so.
		run.Output.Summary += "\n\n**On hold:** " + changesAskedWhy(ans.Head) + " Until then Mergepace doesn't merge it."
	}
	run.Output.Summary += checklistText(ans.checklist)
	s.addCheckLinks(&run, ans.Repo, ans.PR)
	return run
}

// emptySuitesTitle is the merge check's title while CI waits only for
// apps whose check suites on head have no checks yet (#270), naming them
// from the last CI read of head (HeadSuite.WaitingFor): no other read is
// made. "" when that isn't all CI waits for, or the head wasn't read here
// lately: the title then stays "Waiting for CI to finish".
func (s *Server) emptySuitesTitle(repo, head string) string {
	if s.GitHub == nil || head == "" {
		return ""
	}
	owner, name, _ := strings.Cut(repo, "/")
	hs, ok := s.GitHub.HeadSuites(owner, name, head)
	if !ok {
		return ""
	}
	var names []string
	for _, a := range hs.WaitingFor {
		if l := a.Label(); l != "" {
			names = append(names, l)
		}
	}
	if len(names) == 0 || len(names) != len(hs.WaitingFor) {
		return "" // an app with no name: say nothing rather than half
	}
	them := "it"
	if len(names) > 1 {
		them = "them"
	}
	return fmt.Sprintf("Waiting up to %d min for %s to start (no checks from %s yet)",
		int(github.SuiteWait/time.Minute), strings.Join(names, ", "), them)
}

// undecidedRun is the check for a head the rules can't be applied to
// until something on it changes (undecidable), saying why and what to
// do. It fails (fail closed): GitHub counts a neutral check as passing
// when it is required, so neutral would let anyone merge past it. A
// failure is also settled, so sweep doesn't re-read it every round.
func (s *Server) undecidedRun(repo string, pr int, u *undecidedError) github.CheckRun {
	run := github.CheckRun{Name: CheckName, HeadSHA: u.head, Status: "completed", Conclusion: "failure"}
	run.Output.Title = "Not decided: Mergepace doesn't merge this"
	switch {
	case errors.Is(u, github.ErrTooManyReviews):
		run.Output.Title = "Not decided: more than 1,000 reviews"
	case errors.Is(u, errTooManyClaims):
		run.Output.Title = "Not decided: can't tell who built it"
	case errors.Is(u, errNoDatabase):
		run.Output.Title = "Not decided: needs the server's database"
	}
	run.Output.Summary = mergeFail(u)
	s.addCheckLinks(&run, repo, pr)
	return run
}

// addCheckLinks gives the check its links, when Mergepace has a public
// address: the details link goes to the pull request's why page, and the
// summary names it ("Why:") before the rules link, one explains and one
// changes (#1024). Neither goes into the posted-check comparison, so a
// check isn't posted again only for a link.
func (s *Server) addCheckLinks(run *github.CheckRun, repo string, pr int) {
	if s.Auth == nil {
		return
	}
	base := s.Auth.PublicURL()
	run.DetailsURL = base + whyPRPath(repo, pr)
	run.Output.Summary += checkWhyLabel + run.DetailsURL +
		"\n\nSee or change the rules: " + fmt.Sprintf("%s%s/rules?pr=%d", base, repoPath(repo), pr)
}

// checkWhyLabel starts the links block addCheckLinks adds to a summary.
const checkWhyLabel = "\n\nWhy: "

// splitCheckLinks cuts the links block addCheckLinks added off the end of
// run's summary, so text can go before it. links is empty when there is none.
func splitCheckLinks(run *github.CheckRun) (body, links string) {
	if run.DetailsURL != "" {
		if i := strings.LastIndex(run.Output.Summary, checkWhyLabel+run.DetailsURL+"\n\n"); i >= 0 {
			return run.Output.Summary[:i], run.Output.Summary[i:]
		}
	}
	return run.Output.Summary, ""
}

// checkHeld reports whether the check allows merging ans's head while
// changes are asked on it (changesHeld), so its summary says Mergepace
// holds it.
func (s *Server) checkHeld(ans mergeAnswer) bool {
	return ans.Allowed && s.changesHeld(ans)
}

func lowerFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToLower(s[:1]) + s[1:]
}

// checklistText is the pull request checklist's part of the check's
// summary (#6108): one line for each thing missing, or "" when nothing is.
// It only reports, and says so: it never changes the check's result.
func checklistText(items []prchecks.Item) string {
	if len(items) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\n**Pull request checklist** (a reminder only: it doesn't hold the merge):")
	for _, it := range items {
		b.WriteString("\n- " + it.Text)
	}
	return b.String()
}

// checklistSig is the checklist's lines for the posted-check comparison, so
// a change posts the check again.
func checklistSig(items []prchecks.Item) string {
	keys := make([]string, len(items))
	for i, it := range items {
		keys[i] = string(it.Line)
	}
	return strings.Join(keys, ",")
}
