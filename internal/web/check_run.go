package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/wording"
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
	if errors.Is(err, errSavedBranch) {
		return 0, checkNotTried // unfinished edits: no check at all, so nothing says they may merge
	}
	var ge *github.Error
	if errors.As(err, &ge) && ge.Status == http.StatusNotFound {
		return 0, checkNotTried // the pull request is gone, or the app was removed
	}
	var undecided *undecidedError
	if err != nil && !errors.As(err, &undecided) {
		if wait, limited := waitLimit(s, repo, pr, err); limited {
			return wait, checkNotTried
		}
		s.Log.Warn("merge check: couldn't read the pull request; trying again", "repo", repo, "pr", pr, "err", err)
		return s.backoff(tries + 1), checkNotTried
	}
	var (
		run  github.CheckRun
		held bool
		prin principleReport
		next string // the check's Next, which its title doesn't always change with
		// watched is the title Watch only's check has in its place ("" out
		// of Watch only): it changes when that one's title doesn't.
		watched string
	)
	if undecided == nil {
		// The rule-checked principles on the head (principlecheck.go),
		// before the decision is kept: a failing Block-merge one keeps
		// Mergepace from merging it. A read that fails posts nothing and
		// tries again, as a decision that can't be read does.
		prin, err = s.checkPrinciples(ctx, ans)
		if err != nil {
			if wait, limited := waitLimit(s, repo, pr, err); limited {
				return wait, checkNotTried
			}
			s.Log.Warn("merge check: couldn't read the changes for the principles; trying again", "repo", repo, "pr", pr, "err", err)
			return s.backoff(tries + 1), checkNotTried
		}
		if prin.holds() {
			ans.Allowed, ans.MergeWith = false, ""
		}
		noteRulesWait(&ans, prin)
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
		d := undecidedDraft(undecided)
		// Watch only holds nothing, this check included. The draft flag was
		// read with the head, so no other read (#2029, #2100).
		watched = watchOnly(s, &d, mergeAnswer{Repo: repo, PR: pr, Head: undecided.head, Draft: undecided.draft}, false, mergeFail(undecided))
		run = s.renderCheck(d, repo, pr)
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
		d := s.checkDraftOf(ans, held)
		prin.Starts = ans.rulesWait && s.reviewerStarts(repo)
		applyPrinciples(&d, &ans, prin)
		// Watch only (mode.go): the check is neutral, never holding a
		// merge. A mode that can't be read keeps the check as it is.
		watched = watchOnly(s, &d, ans, held, "")
		run, next = s.renderCheck(d, repo, pr), d.Message.Next
		s.notWaitedFor(&run, repo) // apps that build nothing here (check_cifinish.go)
	}
	key := checkKey(repo, pr)
	// The settings version is part of what was posted, so a change at any
	// level posts the result again with the version it was decided with.
	sig := run.HeadSHA + "|" + run.Status + "|" + run.Conclusion + "|" + run.Output.Title + "|" + ans.settingsKey
	if held {
		sig += "|held" // the summary changed: post it again
	}
	if next != "" {
		sig += "|next:" + next // who merges it, say: post it again
	}
	if watched != "" {
		sig += "|watched:" + watched // what it would say changed: post it again
	}
	if ps := principleSig(prin); ps != "" {
		sig += "|principles:" + ps // a principle's line changed: post it again
	}
	if cs := checklistSig(ans.checklist); cs != "" {
		sig += "|checklist:" + cs // the checklist changed: post it again
	}
	// Waiting for CI (to finish, or to show up): only an event says when
	// it changes, so it is decided again if none comes (recheckCIWaits).
	ciWait := undecided == nil && waitsForTests(ans)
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
		if wait, limited := waitLimit(s, repo, pr, err); limited {
			return wait, checkNotTried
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

// pausedTitle names the pause in the check's title, when the repository
// is paused and the merge brake holds ans (mainHold: tests failing on
// main, or that can't be told): the pause comes first, as nothing merges
// before the resume, and the brake's reason follows in the text. Only a
// pause that is read counts: one that can't be read changes nothing here
// (the brake's title already holds the check).
func (s *Server) pausedTitle(ans *mergeAnswer) {
	if ans.brake == "" {
		return
	}
	p, _, err := s.pauseChecked(ans.Repo)
	if err != nil || p == nil {
		return
	}
	ans.hold = checkmsg.Paused(p.Until, s.Now(), ans.hold)
	ans.brake = ans.hold.Title()
}

// rateLimited tells GitHub's rate-limit and abuse refusals from missing
// permissions.
func rateLimited(ge *github.Error) bool {
	b := strings.ToLower(ge.Body)
	return strings.Contains(b, "rate limit") || strings.Contains(b, "abuse") || strings.Contains(b, "secondary")
}

// checkRun turns a decision into the check GitHub shows.
func (s *Server) checkRun(ans mergeAnswer) github.CheckRun {
	return s.renderCheck(s.checkDraftOf(ans, s.checkHeld(ans)), ans.Repo, ans.PR)
}

// undecidedDraft is the check for a head the rules can't be applied to
// until something on it changes (undecidable), saying why and what to
// do. It fails (fail closed): GitHub counts a neutral check as passing
// when it is required, so neutral would let anyone merge past it. A
// failure is also settled, so sweep doesn't re-read it every round.
func undecidedDraft(u *undecidedError) checkDraft {
	why := checkmsg.UndecidedOther
	switch {
	case errors.Is(u, github.ErrTooManyReviews):
		why = checkmsg.TooManyReviews
	case errors.Is(u, errTooManyClaims):
		why = checkmsg.TooManyClaims
	case errors.Is(u, errNoDatabase):
		why = checkmsg.NoDatabase
	}
	return checkDraft{head: u.head, Check: checkmsg.Check{Status: "completed", Conclusion: "failure", Message: checkmsg.Undecided(why, u.head, mergeFail(u))}}
}

// addCheckLinks gives a check made without a message (a closed pull
// request's last one) its links (checkLinks), which the posted-check
// comparison leaves out, so a check isn't posted again only for a link.
func (s *Server) addCheckLinks(run *github.CheckRun, repo string, pr int) {
	details, links := s.checkLinks(repo, pr, message.None)
	if details == "" {
		return
	}
	run.DetailsURL = details
	run.Output.Summary += "\n\n" + message.Check(message.Message{Links: links}).Body
}

// splitCheckLinks cuts the links line off the end of run's summary, so
// text can go before it. links is empty when there is none.
func splitCheckLinks(run *github.CheckRun) (body, links string) {
	if run.DetailsURL != "" {
		if i := strings.LastIndex(run.Output.Summary, "\n\n["); i >= 0 && strings.Contains(run.Output.Summary[i:], "]("+run.DetailsURL+")") {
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

// checklistSig is the checklist's lines for the posted-check comparison, so
// a change posts the check again.
func checklistSig(items []prchecks.Item) string {
	keys := make([]string, len(items))
	for i, it := range items {
		keys[i] = string(it.Line)
	}
	return strings.Join(keys, ",")
}

// checkDraft is the check on head while the principles and Watch only
// change its words (internal/checkmsg); renderCheck writes it out once.
type checkDraft struct {
	head string
	checkmsg.Check
}

// ciDidNotFinish is the check's title where no test failed but a job didn't finish (#84).
var ciDidNotFinish = checkmsg.DidNotFinish.Title()

// checkLinks are the check's links, when Mergepace has a public address:
// the pull request's page (also the check's details link), which explains,
// and its rules, which change (#1024).
func (s *Server) checkLinks(repo string, pr int, st message.State) (details string, links []message.Action) {
	if s.Auth == nil {
		return "", nil
	}
	base := s.Auth.PublicURL()
	details = base + whyPRPath(repo, pr)
	return details, []message.Action{
		{Label: checkmsg.LinkLabel(st), URL: details},
		{Label: "See the rules", URL: base + mergingPath(repo)},
	}
}

// renderCheck writes d's message into its check run: the title, the text
// and the links.
func (s *Server) renderCheck(d checkDraft, repo string, pr int) github.CheckRun {
	run := github.CheckRun{Name: CheckName, HeadSHA: d.head, Status: d.Status, Conclusion: d.Conclusion}
	m := d.Message
	run.DetailsURL, m.Links = s.checkLinks(repo, pr, m.State)
	if m.Action != nil {
		// The one link that does Next goes first.
		m.Links = append([]message.Action{*m.Action}, m.Links...)
	}
	out := message.Check(m)
	run.Output.Title, run.Output.Summary = out.Title, out.Body
	return run
}

// checkDraftOf is the check for ans (held: changes asked hold it), worded
// by checkmsg.Build. Who merges a ready one is Mergepace's own merge
// decision (mergesItself), never a second guess.
func (s *Server) checkDraftOf(ans mergeAnswer, held bool) checkDraft {
	in := checkmsg.Input{Head: ans.Head, Allowed: ans.Allowed, Held: held, Draft: ans.Draft,
		WaitsForCI: ans.WaitsForCI, AlertsHold: ans.alertsHold, Tests: checkTests(ans.CI), SuiteWait: github.SuiteWait,
		Brake: ans.brake, Hold: ans.hold, ChecksOnly: ans.ChecksOnly, Outcome: ans.Outcome,
		Reviewers: ans.facts.ReviewerCount(), Approvals: ans.facts.Approvals,
		RuleName: ans.Name, RuleLevel: ruleLevelName(ans), Why: ans.Why, Approved: ans.Approved, Needs: ans.Needs}
	if ans.conflict {
		in.ConflictsWith = baseName(ans.base)
	}
	for _, it := range ans.checklist {
		in.Checklist = append(in.Checklist, it.Text)
	}
	switch {
	case ans.Allowed && !held:
		in.MergesItself = s.mergesItselfFor(&ans)()
	case ans.Allowed:
	case ans.CI == github.ChecksPending:
		in.NotStartedApps = s.emptySuites(ans.Repo, ans.Head)
	case ans.CI == github.ChecksFailing:
		in.FailedJob, in.FailedURL = failedJob(ans.ciFailed, ans.ciFailedMore)
		kind := s.cleanupHead(ans.Repo, ans.PR, ans.Head)
		in.DidNotFinish = kind == notFinished
		if kind == setupFailed {
			// No test ran: the check says so, not "tests failed" (#894).
			in.SetupStep = cleanupApp(s.queue(), ans.Repo, ans.PR, ans.Head, setupFailed)
		}
	}
	if !ans.Allowed {
		in.ChangesAsked = s.changesHeld(ans)
	}
	if !ans.Allowed && ans.Outcome.Kind == mergerule.ReviewerAgent && !in.ChangesAsked {
		in.ReviewerStarts = s.reviewerStarts(ans.Repo)
		in.ReviewerReading = reviewerReading(s.Events, s.Now(), ans.Repo, ans.PR, ans.Head)
	}
	c := checkmsg.Build(in)
	kindsCheck(&c, ans)
	return checkDraft{head: ans.Head, Check: c}
}

// kindsCheck adds to c, the check for ans, one line for each needed kind
// of reviewer its head calls (#1234): "✓ Database: approved", "! Database:
// waiting for its review (2 of its files changed)". When only those kinds
// hold it (the rules allowed it), its first line says what it waits for.
func kindsCheck(c *checkmsg.Check, ans mergeAnswer) {
	for _, l := range ans.kindLines {
		c.Message.Facts = append(c.Message.Facts, couldntTryFact(l, ans.kindAsks))
	}
	kindAsksCheck(c, ans.kindAsks)
	if !ans.kindsHeld {
		return
	}
	c.Status, c.Conclusion = "in_progress", ""
	c.Message.State, c.Message.Action = message.Waiting, nil
	if ans.kindsUnread {
		c.Message.What = "Mergepace can't read the kinds of reviewers"
		c.Message.Why = "Until it can, it doesn't count this pull request as ready."
		c.Message.Next = "Nothing to do. Mergepace checks again soon."
		return
	}
	if asked := approvals.Asked(ans.kindLines); len(asked) > 0 {
		c.Message.What = "the " + wording.AndList(asked) + " " + wording.Plural(len(asked), "reviewer", "reviewers") + " asked for changes"
		c.Message.Why = "This repository needs " + wording.Plural(len(asked), "that kind of reviewer", "those kinds of reviewers") + " to approve changes to " + wording.Plural(len(asked), "its", "their") + " files, on top of the rules."
		c.Message.Next = "Nothing to do. Mergepace starts a builder to fix them; a person with write access may approve it instead."
		return
	}
	waiting := approvals.Waiting(ans.kindLines)
	if couldntTryHeld(c, waiting, ans.kindAsks) {
		return
	}
	c.Message.What = "waiting for the " + wording.AndList(waiting) + " " + wording.Plural(len(waiting), "review", "reviews")
	c.Message.Why = "This repository needs " + wording.Plural(len(waiting), "that kind of reviewer", "those kinds of reviewers") + " to approve changes to " + wording.Plural(len(waiting), "its", "their") + " files, on top of the rules."
	c.Message.Next = "Nothing to do. Mergepace starts " + wording.Plural(len(waiting), "that reviewer", "those reviewers") + "; a person with write access may approve it instead."
}

// kindAsksCheck adds to c the kinds' requests for changes it shows
// (#1514): an advice only kind's as a line of its own, which holds
// nothing, and each one's findings under "For engineers", quoted as the
// outside text they are.
func kindAsksCheck(c *checkmsg.Check, asks []approvals.ChangeRequest) {
	for _, r := range asks {
		if r.CouldntTry {
			couldntTryCheck(c, r)
			continue
		}
		if r.Advice {
			c.Message.Facts = append(c.Message.Facts, message.Fact{Mark: '!', Text: strings.TrimSpace(r.Kind) + ": asked for changes on " + short(r.SHA) + " (advice only: nothing waits for it)"})
		}
		c.Message.Detail = append(c.Message.Detail, "What the "+strings.TrimSpace(r.Kind)+" reviewer asked on "+short(r.SHA)+": "+message.Quote(r.Findings, 600))
	}
}

// checkTests is ci, a code host's sum of the checks on a head, as the
// check words it: TestsUnknown for one it doesn't know.
func checkTests(ci string) checkmsg.Tests {
	return map[string]checkmsg.Tests{github.ChecksNone: checkmsg.TestsNone, github.ChecksPending: checkmsg.TestsRunning,
		github.ChecksPassing: checkmsg.TestsPassed, github.ChecksFailing: checkmsg.TestsFailed, github.ChecksStopped: checkmsg.TestsStopped}[ci]
}

// ruleLevelName is where the rule that decided ans comes from: "this
// repository", "this server's minimum", "organization Acme".
func ruleLevelName(ans mergeAnswer) string {
	switch {
	case ans.DecidedByFloor != nil:
		return levels.SetName(ans.DecidedByFloor.ref)
	case ans.RulesFrom != nil && ans.RulesFrom.Level != string(levels.Repo):
		return levels.SetName(ans.RulesFrom.ref)
	}
	return "this repository"
}

// reviewerStarts says whether Mergepace can start a reviewer agent in
// repo: a connection that isn't paused serves reviewers there. Anything it
// can't read says no, so the check asks a person.
func (s *Server) reviewerStarts(repo string) bool {
	if s.Launch.Store == nil || repo == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), brakeReadFor)
	defer cancel()
	all, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	return err == nil && slices.ContainsFunc(all, func(l launcher.Launcher) bool { return !l.Paused && l.ServesRole(launcher.RoleReviewer) })
}

// reviewerReading says whether a reviewer agent's run holds pull request
// pr of repo at head: a start made for it, or a run handed it
// (handout.go), that no verdict, push or end closed yet. It reads the
// saved events only.
func reviewerReading(log *events.Log, now time.Time, repo string, pr int, head string) bool {
	if log == nil || head == "" {
		return false
	}
	_, ok := dispatch.HandoutFor(dispatch.LiveHandouts(log.KeptLonger(repo), now), pr, head)
	return ok
}

// emptySuites names the apps whose check suites on head have no checks
// yet, when that is all tests wait for (#270), from the last read of head
// (HeadSuite.WaitingFor): no other read is made. "" when that isn't all
// they wait for, or the head wasn't read here lately.
func (s *Server) emptySuites(repo, head string) string {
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
			names = append(names, message.Quote(l, 40))
		}
	}
	if len(names) == 0 || len(names) != len(hs.WaitingFor) {
		return "" // an app with no name: say nothing rather than half
	}
	return wording.AndList(names)
}

// couldntTryLine is the check's line for a kind that couldn't try the
// head: "Try the app: couldn't start it".
func couldntTryLine(kind string) string { return strings.TrimSpace(kind) + ": couldn't start it" }

// couldntTryFact is the check's line for a needed kind's line l: "Try the
// app: couldn't start it" when its reviewer couldn't try the head (asks
// holds one for it), else l's own.
func couldntTryFact(l approvals.KindLine, asks []approvals.ChangeRequest) message.Fact {
	if _, ok := approvals.CouldntTryOf(asks, l.Kind); ok && l.State == approvals.KindWaiting {
		return message.Fact{Mark: '!', Text: couldntTryLine(l.Kind)}
	}
	return message.Fact{Mark: l.Mark(), Text: l.Text()}
}

// couldntTryCheck adds r, a "couldn't try it" the check shows, to c: an
// advice only kind's as a line of its own, which holds nothing, and its
// reason under "For engineers", quoted as the outside text it is.
func couldntTryCheck(c *checkmsg.Check, r approvals.ChangeRequest) {
	if r.Advice {
		c.Message.Facts = append(c.Message.Facts, message.Fact{Mark: '!', Text: couldntTryLine(r.Kind) + " (advice only: nothing waits for it)"})
	}
	c.Message.Detail = append(c.Message.Detail, "Why the "+strings.TrimSpace(r.Kind)+" reviewer couldn't try "+short(r.SHA)+": "+message.Quote(r.Findings, 600))
}

// couldntTryHeld fills c's words when every needed kind that holds the
// head is one whose reviewer couldn't try it (waiting, all names in
// asks): it says so, and that a person may approve instead. It reports
// whether it did.
func couldntTryHeld(c *checkmsg.Check, waiting []string, asks []approvals.ChangeRequest) bool {
	if len(waiting) == 0 {
		return false
	}
	for _, k := range waiting {
		if _, ok := approvals.CouldntTryOf(asks, k); !ok {
			return false
		}
	}
	n := len(waiting)
	c.Message.What = "the " + wording.AndList(waiting) + " " + wording.Plural(n, "reviewer", "reviewers") + " couldn't start the app"
	c.Message.Why = "This repository needs " + wording.Plural(n, "that kind of reviewer", "those kinds of reviewers") + " to approve it, on top of the rules, and " +
		wording.Plural(n, "it", "they") + " couldn't try this commit."
	c.Message.Next = "A person with write access may approve it instead, or connect an agent that can start the app. Today's Needs you has both."
	return true
}
