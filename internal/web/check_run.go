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
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/message"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/store"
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
		next string // the check's Next, which its title doesn't always change with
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
		d := undecidedDraft(undecided)
		// Watch only holds nothing, this check included.
		if m, known := s.modeOf(repo); known && m == settings.ModeWatch {
			watchCheck(&d, mergeAnswer{})
			// For the Report's "What Mergepace would have done" (#2029).
			// A draft is skipped, as on the decided path (#2100): the
			// draft flag was read with the head, so no other read.
			s.wouldHold(mergeAnswer{Repo: repo, PR: pr, Head: undecided.head, Why: mergeFail(undecided), Draft: undecided.draft})
		}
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
		applyPrinciples(&d, &ans, prin)
		// Watch only (mode.go): the check is neutral, never holding a
		// merge. A mode that can't be read keeps the check as it is.
		if m, known := s.modeOf(repo); known && m == settings.ModeWatch {
			watchCheck(&d, ans)
			s.wouldHold(ans) // for the Report's "What Mergepace would have done"
		}
		run, next = s.renderCheck(d, repo, pr), d.msg.Next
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
	ans.hold = pausedWords(p.Until, s.Now(), ans.hold)
	ans.brake = ans.hold.title()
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
	d := checkDraft{run: github.CheckRun{Name: CheckName, HeadSHA: u.head, Status: "completed", Conclusion: "failure"}}
	d.msg = message.Message{State: message.CantTell, What: "whether this can merge",
		Why:  "Mergepace couldn't decide on the latest commit, so it doesn't merge it.",
		Next: "Nothing to do. Mergepace decides again on the next push or review."}
	switch {
	case errors.Is(u, github.ErrTooManyReviews):
		d.msg.What = "too many reviews to read"
		d.msg.Why = "It has more than 1,000 reviews, so Mergepace can't read the newest ones."
		d.msg.Next = "Open a new pull request with this change."
	case errors.Is(u, errTooManyClaims):
		d.msg.What = "who built it"
		d.msg.Why = "Too many tasks were taken here while it was open. Mergepace can't tell which agent built it."
		d.msg.Next = "Open a new pull request with this change, and ask for a review there."
	case errors.Is(u, errNoDatabase):
		d.msg.What = "Mergepace's database is down"
		d.msg.Why = "Without its database Mergepace can't tell which agent built it."
		d.msg.Next = "Whoever runs Mergepace sets up its database."
	}
	d.msg.Detail = []string{"Commit " + shortHead(u.head) + ".", "Decided: " + mergeFail(u)}
	return d
}

// undecidedRun is undecidedDraft written out.
func (s *Server) undecidedRun(repo string, pr int, u *undecidedError) github.CheckRun {
	return s.renderCheck(undecidedDraft(u), repo, pr)
}

// addCheckLinks gives a check made without a message (a merged or closed
// pull request's last one) its links, when Mergepace has a public address:
// the details link goes to the pull request's page, and the text ends with
// it and the rules link, one explains and one changes (#1024). Neither
// goes into the posted-check comparison, so a check isn't posted again
// only for a link.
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

// The words of the merge rules check on a pull request (docs/design/
// messages, "Check on a pull request"): a title that is the state word and
// the reason, then why, Next, the facts as a list, the fold "For
// engineers" and the links. The check's status and conclusion are decided
// as before; only its words are made here.

// holdWords is what a hold (the merge brake, the fresh-base rule, a merge
// train, the pause) says on the check: its state word, the reason that
// follows it in the title, why and what next. The hold's other words
// (mergeAnswer.brake, Why, Needs) stay as they are for can_merge, the
// pages and what is saved.
type holdWords struct {
	state message.State
	what  string
	why   string
	next  string
}

// title is the check's title for w.
func (w holdWords) title() string {
	return message.Message{State: w.state, What: w.what}.Title()
}

// set reports whether w says anything.
func (w holdWords) set() bool { return w.state != message.None }

// maxCheckTitle is the longest a check's title may be (the design's limit).
const maxCheckTitle = 60

// fitTitle is the reason written with format (one %s, for name) after
// st's word, with name shortened so the title stays within maxCheckTitle:
// the state and the reason stay whole, the name is cut (design, "Left to
// the builder").
func fitTitle(st message.State, format, name string) string {
	room := maxCheckTitle - len([]rune(message.Message{State: st, What: fmt.Sprintf(format, "")}.Title()))
	return fmt.Sprintf(format, wording.Shorten(name, max(room-1, 1)))
}

// checkDraft is a check run whose words are still a message: the holds and
// the principles change the message, and render writes it out once.
type checkDraft struct {
	run github.CheckRun
	msg message.Message
}

// checkLinkLabel is the words of the link to the pull request's page in
// Mergepace for a check in state st.
func checkLinkLabel(st message.State) string {
	switch st {
	case message.Waiting, message.NeedsPerson, message.CantTell:
		return "Why it waits"
	case message.Blocked:
		return "Why it's blocked"
	}
	return "See it on Mergepace"
}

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
		{Label: checkLinkLabel(st), URL: details},
		{Label: "See the rules", URL: fmt.Sprintf("%s%s/rules?pr=%d", base, repoPath(repo), pr)},
	}
}

// renderCheck writes d's message into its check run: the title, the text and the
// links.
func (s *Server) renderCheck(d checkDraft, repo string, pr int) github.CheckRun {
	run := d.run
	m := d.msg
	run.DetailsURL, m.Links = s.checkLinks(repo, pr, m.State)
	if m.Action != nil {
		// The one link that does Next goes first.
		m.Links = append([]message.Action{*m.Action}, m.Links...)
	}
	out := message.Check(m)
	run.Output.Title, run.Output.Summary = out.Title, out.Body
	return run
}

// shortHead is a commit as messages write it: 7 characters, as code.
func shortHead(sha string) string {
	if sha == "" {
		return ""
	}
	return "`" + wording.ShortSHA(sha, 7) + "`"
}

// checkDraftOf is the check for ans, held saying whether changes asked on
// its head hold it (checkHeld).
func (s *Server) checkDraftOf(ans mergeAnswer, held bool) checkDraft {
	d := checkDraft{run: github.CheckRun{Name: CheckName, HeadSHA: ans.Head}}
	m := &d.msg
	never := ans.Outcome.Kind == mergerule.Never
	switch {
	case ans.Allowed:
		d.run.Status, d.run.Conclusion = "completed", "success"
		m.State = message.Ready
		m.Why = readyWhy(ans)
		m.Next = "A person with write access merges it."
		if s.mergesItselfNow(ans) {
			m.Next = "Nothing to do. Mergepace merges it."
		}
		if held {
			// The rules allow it, and the check says so (Decide never
			// reads Facts.ChangesAsked), but neither Mergepace nor
			// can_merge merges it while changes are asked (#881).
			m.Next = "The agent that built it pushes a fix for the changes asked. Until then Mergepace doesn't merge it."
		}
	case ans.Draft:
		d.run.Status = "in_progress"
		*m = message.Message{State: message.Waiting, What: "it's still a draft",
			Why:  "The rules apply once it's ready for review.",
			Next: "Whoever opened it marks it ready for review."}
	case never && ans.WaitsForCI && ans.CI == github.ChecksPending:
		d.run.Status = "in_progress"
		*m = message.Message{State: message.Waiting, What: "tests are running",
			Why:  "Tests are running on the latest commit.",
			Next: "Nothing to do. Mergepace checks again when they finish."}
		if apps := s.emptySuites(ans.Repo, ans.Head); apps != "" {
			*m = message.Message{State: message.Waiting, What: "tests haven't started",
				Why:  fmt.Sprintf("No checks from %s yet. Mergepace waits up to %d min for them to start.", apps, int(github.SuiteWait/time.Minute)),
				Next: "Nothing to do. Mergepace checks again when they start."}
		}
	case never && ans.WaitsForCI && ans.CI == github.ChecksStopped:
		d.run.Status, d.run.Conclusion = "completed", "failure"
		*m = message.Message{State: message.Blocked, What: "tests were stopped",
			Why:  "A test on the latest commit was cancelled, went stale or waits for a person. Nothing in the code needs a fix.",
			Next: "Someone with write access runs the tests again."}
	case never && ans.WaitsForCI && ans.CI == github.ChecksFailing:
		// Still a failure (it mustn't read as green or waiting), but named
		// for its cause, so it isn't taken for a second failure (#910).
		d.run.Status, d.run.Conclusion = "completed", "failure"
		*m = message.Message{State: message.Blocked, What: "tests failed",
			Why:  "Tests failed on the latest commit.",
			Next: "Whoever built it fixes the failure and pushes, or someone runs the tests again."}
		if job, url := failedJob(ans.ciFailed, ans.ciFailedMore); job != "" {
			m.Why = message.Quote(job, 80) + " failed on the latest commit."
			if url != "" {
				m.Action = &message.Action{Label: "See what failed", URL: url}
			}
		}
		if s.cleanupHead(ans.Repo, ans.PR, ans.Head) == notFinished {
			// A job was cancelled or timed out: nothing failed a test (#84).
			*m = message.Message{State: message.Blocked, What: ciDidNotFinishWhat,
				Why:  "A test job was cancelled or timed out before it finished. Nothing failed.",
				Next: "Someone with write access runs the tests again once."}
		}
	case ans.CI == github.ChecksNone && never && ans.WaitsForCI:
		d.run.Status = "in_progress"
		*m = message.Message{State: message.Waiting, What: "tests haven't started",
			Why:  "No tests have reported on the latest commit yet.",
			Next: "Nothing to do. Mergepace checks again when they start."}
	case never:
		d.run.Status, d.run.Conclusion = "completed", "failure"
		*m = message.Message{State: message.Blocked, What: "your rules say nobody merges this",
			Why:  fmt.Sprintf("The rule “%s” lets nothing merge.", ans.Name),
			Next: "If it should merge, an admin changes the rules."}
	case ans.brake != "":
		d.run.Status = "in_progress"
		w := ans.hold
		if !w.set() {
			// Every hold names its words; one that doesn't still holds.
			w = holdWords{state: message.Waiting, what: "Mergepace holds it for now", why: ans.brake, next: "Nothing to do. Mergepace checks again soon."}
		}
		*m = message.Message{State: w.state, What: w.what, Why: w.why, Next: w.next}
	default:
		d.run.Status = "in_progress"
		*m = s.waitMessage(ans)
	}
	m.Facts = checkFacts(ans, held)
	m.Detail = checkDetail(ans)
	return d
}

// ciDidNotFinishWhat is the check's reason for tests where a job was
// cancelled or timed out and nothing failed a test (#84); ciDidNotFinish
// is its title.
const ciDidNotFinishWhat = "tests didn't finish"

var ciDidNotFinish = message.Message{State: message.Blocked, What: ciDidNotFinishWhat}.Title()

// readyWhy says why ans, which the rules allow, is ready.
func readyWhy(ans mergeAnswer) string {
	tests := "tests passed"
	if ans.CI != github.ChecksPassing {
		tests = "no tests are needed for these files"
	}
	switch ans.Outcome.Kind {
	case mergerule.ReviewerAgent:
		if n := ans.Outcome.ReviewersNeeded(); n > 1 {
			return fmt.Sprintf("%d reviewer agents approved it and %s.", n, tests)
		}
		return "A reviewer agent approved it and " + tests + "."
	case mergerule.People:
		if n := ans.Outcome.PeopleNeeded(); n > 1 {
			return fmt.Sprintf("%d people approved it and %s.", n, tests)
		}
		return "A person approved it and " + tests + "."
	}
	return upperFirst(tests) + ", and the rules let an agent merge it."
}

// waitMessage is the check's words for ans, which waits on what its rule
// asks: approvals, or the agent's own checks.
func (s *Server) waitMessage(ans mergeAnswer) message.Message {
	name := "“" + cmpOr(ans.Name, "Everything else") + "”"
	if ans.ChecksOnly {
		return message.Message{State: message.Waiting, What: "the agent must report its checks",
			Why:  "These rules need the agent's own checks to pass on the latest commit.",
			Next: "The agent that built it reports the checks it ran."}
	}
	switch ans.Outcome.Kind {
	case mergerule.ReviewerAgent:
		need, got := ans.Outcome.ReviewersNeeded(), ans.facts.ReviewerCount()
		m := message.Message{State: message.Waiting, What: "a reviewer agent must approve",
			Why:  "The rule " + name + " needs a reviewer agent's approval.",
			Next: "Nothing to do. Mergepace starts a reviewer agent."}
		if need > 1 {
			m.What = fmt.Sprintf("reviewer agents, %d of %d approved", got, need)
			m.Why = fmt.Sprintf("The rule %s needs %d reviewer agents to approve.", name, need)
			m.Next = "Nothing to do. Mergepace starts reviewer agents."
		}
		if !s.reviewerStarts(ans.Repo) {
			m.State, m.What = message.NeedsPerson, "start a reviewer"
			m.Next = "A person starts a reviewer agent, or a person with write access approves it."
		}
		return m
	case mergerule.People:
		need := ans.Outcome.PeopleNeeded()
		m := message.Message{State: message.NeedsPerson, What: "approve it",
			Why:  "The rule " + name + " needs a person's approval.",
			Next: "A person with write access approves it."}
		if need > 1 {
			m.What = fmt.Sprintf("%d of %d approved", ans.facts.Approvals, need)
			m.Why = fmt.Sprintf("The rule %s needs %d people to approve.", name, need)
			m.Next = "People with write access approve it."
		}
		if ans.Name == "Setup change" {
			m.Why = "Mergepace opened it to change the setup, so a person approves it."
		}
		return m
	}
	return message.Message{State: message.Waiting, What: "the rules aren't met yet",
		Why:  "The rule " + name + " isn't met on the latest commit.",
		Next: "Nothing to do. Mergepace checks again when something changes."}
}

// checkFacts is the check's list: the tests, the approvals the rule asks
// for, and what is asked or missing.
func checkFacts(ans mergeAnswer, held bool) []message.Fact {
	var out []message.Fact
	switch {
	case ans.CI == github.ChecksPassing:
		out = append(out, message.Fact{Mark: '✓', Text: "Tests passed"})
	case ans.CI == github.ChecksNone && ans.Allowed:
		out = append(out, message.Fact{Mark: '✓', Text: "No tests needed"})
	case ans.CI == github.ChecksPending:
		out = append(out, message.Fact{Mark: '!', Text: "Tests: running"})
	case ans.CI == github.ChecksFailing:
		out = append(out, message.Fact{Mark: '✗', Text: "Tests failed"})
	case ans.CI == github.ChecksStopped:
		out = append(out, message.Fact{Mark: '✗', Text: "Tests were stopped"})
	case ans.CI == github.ChecksNone:
		out = append(out, message.Fact{Mark: '!', Text: "Tests: not started"})
	}
	if !ans.Draft {
		need, got := ans.Outcome.ReviewersNeeded(), ans.facts.ReviewerCount()
		if ans.Outcome.Kind == mergerule.People {
			need, got = ans.Outcome.PeopleNeeded(), ans.facts.Approvals
		}
		if ans.Allowed {
			got = max(got, need) // it is allowed: what it asks is in
		}
		if need > 0 {
			mark := '!'
			if got >= need {
				mark = '✓'
			}
			out = append(out, message.Fact{Mark: mark, Text: fmt.Sprintf("Approvals: %d of %d", min(got, need), need)})
		}
	}
	if held {
		out = append(out, message.Fact{Mark: '!', Text: "Changes asked on the latest commit"})
	}
	for _, it := range ans.checklist {
		// The checklist only reminds (#6108): it never holds the merge.
		out = append(out, message.Fact{Mark: '!', Text: "Reminder: " + it.Text})
	}
	return out
}

// checkDetail is the fold for engineers: the rule and its level, the
// commit, and the rules' own words. Who approved is left out: the check is
// public, and the task page names them for people who may see it
// (docs/design/messages, "Safety").
func checkDetail(ans mergeAnswer) []string {
	var out []string
	line := ""
	if ans.Name != "" {
		line = fmt.Sprintf("Rule: “%s”, from %s.", ans.Name, ruleLevelName(ans))
	}
	if h := shortHead(ans.Head); h != "" {
		line = strings.TrimSpace(line + " Commit " + h + ".")
	}
	if line != "" {
		out = append(out, line)
	}
	if why := publicWhy(ans); why != "" {
		out = append(out, "Decided: "+why)
	}
	if ans.Needs != "" {
		out = append(out, "Needs: "+ans.Needs)
	}
	if len(ans.checklist) > 0 {
		out = append(out, "The pull request checklist only reminds: it doesn't hold the merge.")
	}
	return out
}

// publicWhy is ans.Why without the sentence that names who approved.
func publicWhy(ans mergeAnswer) string {
	if ans.Approved == "" {
		return strings.TrimSpace(ans.Why)
	}
	return strings.TrimSpace(strings.Replace(ans.Why, ans.Approved, "", 1))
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

// mergesItselfNow says whether Mergepace merges ans itself once it is
// ready, from what is saved only: merging is on, the mode is Full and an
// agent opened it. Anything it can't tell says a person merges it.
func (s *Server) mergesItselfNow(ans mergeAnswer) bool {
	if !ans.byAgent || ans.Repo == "" {
		return false
	}
	if m, known := s.modeOf(ans.Repo); !known || m != settings.ModeFull {
		return false
	}
	ctx, cancel := context.WithTimeout(integration.WithCaller(context.Background(), "merge check"), brakeReadFor)
	defer cancel()
	return s.mergingOn(ctx, ans.Repo)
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
	if err != nil {
		return false
	}
	for _, l := range all {
		if !l.Paused && l.ServesRole(launcher.RoleReviewer) {
			return true
		}
	}
	return false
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

// rulesChangedCheck is a held result's check, posted while the rules or the
// settings they read changed and the pull request is checked again
// (holdOne).
var rulesChangedCheck = message.Message{State: message.Waiting, What: "rules changed, checking again",
	Why:  "The merge rules or the settings they read changed. Nothing merges on the earlier result.",
	Next: "Nothing to do. Mergepace checks this pull request again now."}

// The holds' words on the check (holdWords), one function each, so the
// table test in checktext_test.go reads every one of them.

// mainUnreadWords: whether tests pass on main can't be read (mainHold).
var mainUnreadWords = holdWords{state: message.CantTell, what: "main's tests couldn't be read",
	why:  "Mergepace couldn't read whether tests pass on `main`, so nothing merges until it can.",
	next: "Nothing to do. Mergepace reads `main` again within 1 minute."}

// mainRedWords: tests fail on main (what, "\"ci\" failed") since since;
// unrecognised when the pull request says it fixes main but isn't the
// fix-main task's (#3061).
func mainRedWords(what, since string, unrecognised bool) holdWords {
	w := holdWords{state: message.Waiting, what: "main is broken since " + since,
		why:  what + " on `main`, so only the fix for `main` merges.",
		next: "Nothing to do. Mergepace merges this once tests pass on `main` again."}
	if unrecognised {
		w.why += " This one says it fixes `main`, but it isn't on the branch of the task that fixes it."
		w.next = "Move its change to that task's branch, or close it."
	}
	return w
}

// freshUnreadWords: which pull requests in the same folders go first
// can't be read (freshTake).
var freshUnreadWords = holdWords{state: message.CantTell, what: "which one merges first",
	why:  "Mergepace couldn't read which pull requests in these folders go first. It waits until it can.",
	next: "Nothing to do. Mergepace reads it again within 1 minute."}

// freshFullWords: too many pull requests were let through lately to note
// one more (#4511).
func freshFullWords() holdWords {
	return holdWords{state: message.Waiting, what: "too many merging here at once",
		why:  fmt.Sprintf("%d pull requests here may merge in the next %s, so this one waits its turn.", store.MaxFreshPerRepo, wording.Duration(freshPassFor)),
		next: "Nothing to do. Mergepace looks again within 1 minute."}
}

// freshFirstWords: #other, in the same folders (dirs, all), goes first.
func freshFirstWords(other int, dirs []string, all bool) holdWords {
	return holdWords{state: message.Waiting, what: fmt.Sprintf("#%d merges first", other),
		why:  fmt.Sprintf("#%d changes the same %s and may merge now. Two pull requests in one folder never merge on the same tests.", other, foldersText(dirs, all)),
		next: fmt.Sprintf("Nothing to do yet. Once #%d merges, the branch is updated so tests run with it.", other)}
}

// freshCheckWords: the base branch moved under the pull request in its
// folders, or what changed on it can't be read (freshBase).
func freshCheckWords(v freshVerdict, branch string) holdWords {
	b := "`" + branchName(branch) + "`"
	if branch == "" {
		b = "the base branch"
	}
	if v.unknown {
		return holdWords{state: message.CantTell, what: "what changed on " + branchName(branch),
			why:  "Mergepace couldn't read what changed on " + b + " since the tests ran, so it doesn't merge until it can.",
			next: "Nothing to do. Mergepace reads it again within 1 minute."}
	}
	where := "in " + foldersText(v.dirs, v.all)
	if len(v.dirs) == 0 && v.all {
		where = "in a way that may change any folder"
	}
	return holdWords{state: message.Waiting, what: fitTitle(message.Waiting, "tests must run with the latest %s", branchName(branch)),
		why:  upperFirst(b) + " has changed " + where + " since the tests ran.",
		next: "Update the branch, so tests run on both together."}
}

// trainWords: in the running merge train with others more pull requests,
// on branch; now false while it waits for a later half of a red train.
func trainWords(others int, branch string, now bool) holdWords {
	if !now {
		return holdWords{state: message.Waiting, what: "being tested again in a smaller group",
			why:  "Its group failed its tests, so Mergepace tests it again in a smaller group.",
			next: "Nothing to do. Mergepace merges it once its group's tests pass."}
	}
	w := holdWords{state: message.Waiting, what: "being tested together with " + wording.Count(others, "other", "others"),
		why:  fmt.Sprintf("Its tests run together with %s on `%s`.", wording.Count(others, "other pull request", "other pull requests"), branch),
		next: "Nothing to do. Mergepace merges them once those tests pass."}
	if others < 1 {
		w.what, w.why = "being tested on its own", fmt.Sprintf("Its tests run on `%s` in a group of its own.", branch)
	}
	return w
}

// pausedWords: merging is paused until until (zero: until an admin
// resumes it) while held, another hold, also holds the pull request.
func pausedWords(until, now time.Time, held holdWords) holdWords {
	w := holdWords{state: message.NeedsPerson, what: "merging is paused",
		why: "An admin paused merging in this repository.", next: "An admin resumes merging."}
	if !until.IsZero() {
		at := wording.Time(now, until)
		w = holdWords{state: message.Waiting, what: "merging is paused until " + at,
			why: "An admin paused merging in this repository.", next: "Nothing to do. Merging starts again at " + at + "."}
	}
	if held.set() {
		w.why += " " + held.why
	}
	return w
}

// settingsUnreadWords: the settings at levels the rules use aren't read
// yet (levelsNotYet).
var settingsUnreadWords = holdWords{state: message.CantTell, what: "the settings couldn't be read",
	why:  "Mergepace is still reading the settings these rules use, so nothing merges yet.",
	next: "Nothing to do. Mergepace checks again once they are read."}
