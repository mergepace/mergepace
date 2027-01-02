package dispatch

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/wording"
)

// FilesHeldWhy is the HeldFilesHeld hold's sentence: pull request pr's fixer
// waits for by (a pull request such as "PR #20", or an agent's claim).
// Stuck reads by back from it (stuck.filesHeldBy; a test keeps them alike):
// stuck can't import this package.
func FilesHeldWhy(by string, pr int) string {
	return fmt.Sprintf("Waiting for %s: it holds files #%d changes, so no builder is started for #%d until it is done.", by, pr, pr)
}

// SecondReviewerWhy is the HeldChangesAnswered hold's sentence for pull
// request pr when its rule still needs a second reviewer agent (#4245).
func SecondReviewerWhy(pr int) string {
	return fmt.Sprintf("#%d waits for its second reviewer agent: its builder answered the review without pushing a change, and the first reviewer's approval doesn't settle the rule.", pr)
}

// FilesUnreadWhy is the HeldFilesUnread hold's sentence for pull request pr.
func FilesUnreadWhy(pr int) string {
	return fmt.Sprintf("Couldn't read which files are held, so no builder is started for #%d this run; Mergepace reads it again next run.", pr)
}

// NoChangesWhy is the HeldNoChanges hold's sentence for pull request pr.
func NoChangesWhy(pr int) string {
	return fmt.Sprintf("#%d changes no files: its work is already on main.", pr)
}

// MaxReviewerStarts is how many reviewer starts for one head may end without
// a verdict that counts before no more are made for it (#3077).
const MaxReviewerStarts = 2

// ReviewNotCountedWhy is the HeldReviewNotCounted hold's sentence for pull
// request pr at head: refused is when its newest approval was refused (zero:
// none was).
func ReviewNotCountedWhy(pr int, head string, refused time.Time) string {
	why := fmt.Sprintf("#%d: %d reviewers were started for %s and ended without a verdict that counts, so no other is started for it.", pr, MaxReviewerStarts, wording.ShortSHA(head, 7))
	if !refused.IsZero() {
		why += " The newest approval was refused at " + refused.UTC().Format("2 Jan 15:04 UTC") + "."
	}
	return why
}

// ReviewStandsWhy is the HeldReviewStands hold's sentence for pull request
// pr.
func ReviewStandsWhy(pr int) string {
	return fmt.Sprintf("#%d was approved after its builder answered the review, but the request for changes is a person's review: only a newer review from that person lifts it.", pr)
}

// ApprovedNoLineWhy is the HeldApprovedNoLine hold's sentence for pull
// request pr at head.
func ApprovedNoLineWhy(pr int, head string) string {
	return fmt.Sprintf("The request for changes on #%d stays until a reviewer posts `Review on %s: Approve`: #%d was approved without that line, and the reviewer started again to post it didn't.", pr, head, pr)
}

// StartApprovedWhy is the HeldStartApproved hold's sentence for pull
// request pr. It doesn't say how many reviewer agents the rule needs (the
// dispatcher doesn't know): stuck.Find swaps in its own sentence when the
// rule needs 2 or more (#1778).
//
// person is true when the pull request's author is a person's account:
// agents push as that person, who can't approve their own pull request, so
// it never says to approve it yourself (#2904); nor does the other
// wording, which a one-person repository can't follow either.
func StartApprovedWhy(pr int, _ bool) string {
	return fmt.Sprintf("#%d was approved by a reviewer Mergepace started; another start would count as the same reviewer: pick another account for a reviewer on the Agents page.", pr)
}

// reviewer is rule 3: up to review.parallel reviewers at once, never two
// for the same head (#627). A head counts as taken while a review hand-out
// for it is open (the runner records one for each reviewer start it sends).
// Once that hand-out ends (a verdict, HandoutIdle without one, or its run
// handed another head), the head can be started for again at once
// (docs/design/launch/README.md, "Reviewers per pull request"). Only a
// reviewer start that has no hand-out event, and gave no verdict on the
// head, still holds it, and only for HandoutIdle after it was made. A head
// a review that counts asks changes on (PRHead.ChangesAsked) gets no new
// reviewer: it waits for its builder's push, which gives a new head, unless
// the builder answered the review without pushing (PRHead.AnsweredAt): then
// one reviewer is started to look at that head again (#895). Rule 3
// counts hand-outs, not names: each open hand-out is one reviewer at work
// (but not one whose start's run never came: neverCame), and so is a
// running reviewer start that has none open. The pull request
// that has waited longest is named first (an unknown wait counts as
// longest), after the fix-main pull request (#693). Main being broken
// changes nothing here: reviews go on (#3939).
func (d *decider) reviewer() {
	// After the pull requests' reviews, whichever way they end: the
	// reviewers of each kind, then the already-done checks.
	defer d.doneChecks()
	defer d.reviewKinds()
	f := d.f
	for _, u := range f.UnreadTask {
		d.holdReason(HeldFactsUnread, u.PR, "", fmt.Sprintf("#%d waits for a review, but its task couldn't be read; Mergepace reads it again next run.", u.PR))
	}
	secondWaits := map[int]bool{} // pull requests that wait for a second reviewer agent (#4245)
	var seconds []PRHead          // heads approved by one launcher's run, for another launcher (#2879)
	for _, a := range f.StartApproved {
		if y, ok := d.secondReviewer(a); ok {
			a.through, a.throughTier = y.ID, y.Tier
			seconds = append(seconds, a)
			secondWaits[a.PR] = true
			continue
		}
		d.holdReason(HeldStartApproved, a.PR, "", StartApprovedWhy(a.PR, a.AuthorPerson))
	}
	// A head approved after its builder answered the review, but without
	// the Approve line that alone lifts the request, waits for neither a
	// builder nor a reviewer: one reviewer is started to post that line if
	// it still approves (#2736). That holds whether or not the pull
	// request still waits for a review (an approval that doesn't settle
	// its rule keeps it in WaitingReview), so changes() can promise it.
	type unlinedHead struct {
		head string
		at   time.Time
	}
	unlined := map[int]unlinedHead{}
	stands := map[int]bool{} // a person's review stands: no reviewer helps (#2739)
	for _, c := range f.ChangesRequested {
		if head, at, ok := d.approvedUnlined(c); ok {
			unlined[c.PR] = unlinedHead{head, at}
		} else if d.reviewStands(c) {
			stands[c.PR] = true
		}
	}
	var waiting []PRHead
	inWaiting := map[int]bool{}
	for _, w := range f.WaitingReview {
		inWaiting[w.PR] = true
		if u, ok := unlined[w.PR]; ok && w.ChangesAsked {
			w.Head, w.approvedAt = u.head, u.at
		}
		waiting = append(waiting, w)
	}
	for _, c := range f.ChangesRequested {
		if inWaiting[c.PR] {
			continue
		}
		if u, ok := unlined[c.PR]; ok {
			waiting = append(waiting, PRHead{PR: c.PR, Head: u.head, Strong: c.Tier == TierStrong, TaskHeld: c.TaskHeld, FixMain: c.FixMain,
				WaitingSince: u.at, ChangesAsked: true, AnsweredAt: c.AnsweredAt, approvedAt: u.at})
		}
	}
	waiting = append(waiting, seconds...)
	if len(waiting) == 0 {
		return
	}
	limit := ReviewParallel(f.ReviewParallel)
	taken := map[string]bool{}
	for _, h := range f.Handouts {
		taken[headKey(h.PR, h.Head)] = true
	}
	// Starts that were ever handed a head (open or ended): their hand-out,
	// not their start time, says whether they hold it.
	handed := map[string]bool{}
	for _, e := range f.ReviewEvents {
		if h, ok := parseHandout(e); ok && h.StartID != "" {
			handed[strings.ToLower(h.StartID)] = true
		}
	}
	busy := d.reviewersBusy()
	// The merge line's order (mergequeue.Before, #1166), after the
	// reviewers' own rule: rank keeps pull requests that share files, or
	// with changes asked, oldest first. The facts carry no merge wait yet,
	// so no pull request counts as past it here.
	slices.SortStableFunc(waiting, func(a, b PRHead) int {
		return mergequeue.Before(a.place(), b.place(), d.f.Now, 0)
	})
	// classify says what rule 3 does about head w: reviewSkip (nothing to
	// start, holds added as before), reviewCovered (a reviewer already has
	// it) or reviewStart (it needs a reviewer, again and postLine say why).
	classify := func(w PRHead) (state int, again, postLine bool) {
		if taken[headKey(w.PR, w.Head)] || d.unhandedReviewer(w.PR, w.Head, handed) {
			return reviewCovered, false, false
		}
		if d.waitsForAfter(w.PR) {
			return reviewSkip, false, false
		}
		switch {
		case w.approvedAt.IsZero() && !w.ChangesAsked && w.through == "":
			// No verdict yet: after MaxReviewerStarts reviewers ended
			// without one that counts, a new reviewer would only repeat
			// them (#3077). A new head starts the count again.
			if why := d.reviewsNotCounted(w.PR, w.Head); why != "" {
				d.holdReason(HeldReviewNotCounted, w.PR, "", why)
				return reviewSkip, false, false
			}
		case !w.approvedAt.IsZero():
			// Approved without the Approve line: one reviewer started
			// after that approval, once per head, so it can't loop
			// (#2736). Once it ran, changes() says what a person does.
			if d.reviewerSince(w.PR, w.Head, w.approvedAt) {
				return reviewSkip, false, false
			}
			if d.waitsForAnswer(w.PR, d.changesTask(w.PR)) {
				return reviewSkip, false, false
			}
			postLine = true
		case w.ChangesAsked:
			// A review that counts asks for changes on this head: it
			// waits for its builder's push, not for another reviewer,
			// unless the builder answered it without pushing: then one
			// reviewer looks at the same head again (#895).
			answered, ok := d.noPushAnswer(w.PR, w.AnsweredAt)
			if ok && !stands[w.PR] && d.reviewersOn(w.PR, w.Head) >= MaxReviewersPerHead {
				// Each look again posts a new verdict, a new review, whose
				// builders count from zero: without a cap per head, a head
				// whose builders never push is reviewed again and again
				// (#6572).
				d.holdReason(HeldChangesAnswered, w.PR, "", ReviewedEnoughWhy(d.reviewersOn(w.PR, w.Head), w.PR))
				return reviewSkip, false, false
			}
			if !ok || stands[w.PR] {
				// stands: approved after the answer, but a person's
				// review asks: changes() says only they lift it.
				return reviewSkip, false, false
			}
			if d.reviewerSince(w.PR, w.Head, answered) {
				// That reviewer ran (its hand-out, if any, has ended) and
				// gave no new verdict: one try only.
				if secondWaits[w.PR] {
					// The rule needs a second reviewer agent and none
					// counts yet: that is what still waits (#4245).
					d.holdReason(HeldChangesAnswered, w.PR, "", SecondReviewerWhy(w.PR))
				} else {
					d.holdReason(HeldChangesAnswered, w.PR, "", fmt.Sprintf("#%d's builder answered the review without pushing a change, and the reviewer started to look again gave no new verdict: review #%d yourself, or ask for changes again.", w.PR, w.PR))
				}
				return reviewSkip, false, false
			}
			if d.waitsForAnswer(w.PR, d.changesTask(w.PR)) {
				// The builder asked a question on the task: the answer
				// may change the fix, so the review waits for it too.
				return reviewSkip, false, false
			}
			again = true
		}
		if w.TaskHeld {
			d.holdReason(HeldWaiting, w.PR, "", fmt.Sprintf("#%d's task is still claimed: its review starts once its builder gives the claim back.", w.PR))
			return reviewSkip, false, false
		}
		return reviewStart, again, postLine
	}
	// Each reviewer run reviews up to RunReviews pull requests, so no more
	// reviewers than the heads that need one (covered or to start) divided
	// by that: a head waits for a running one to reach it (#5229). Counted
	// quietly: the holds come from the pass below. 0: not known, one
	// reviewer per head.
	capRuns := limit
	if f.RunReviews > 0 {
		d.quiet = true
		need := 0
		for _, w := range waiting {
			if st, _, _ := classify(w); st != reviewSkip {
				need++
			}
		}
		d.quiet = false
		capRuns = min(limit, (need+f.RunReviews-1)/f.RunReviews)
	}
	for _, w := range waiting {
		state, again, postLine := classify(w)
		if state != reviewStart {
			continue
		}
		if busy >= limit {
			d.holdCode(HoldReviewParallel, Hold{Why: fmt.Sprintf("%s already has %d %s at work (at most %d at once, “How many at once?” under Reviewers on Agents): #%d waits for one of them.",
				f.Repo, busy, wording.Plural(busy, "reviewer", "reviewers"), limit, w.PR), Role: RoleReviewer, PR: w.PR})
			return
		}
		if busy >= capRuns {
			d.holdCode(HoldReviewParallel, Hold{Why: fmt.Sprintf("%d %s at work in %s review up to %d pull requests each: #%d waits for one of them.",
				busy, wording.Plural(busy, "reviewer", "reviewers"), f.Repo, f.RunReviews, w.PR), Role: RoleReviewer, PR: w.PR})
			return
		}
		reason := fmt.Sprintf("Mergepace started you: pull request #%d in %s is waiting for a review. Review the pull requests that are waiting.", w.PR, f.Repo)
		if again {
			reason = fmt.Sprintf("Mergepace started you: the builder of pull request #%d in %s answered its review without pushing a change. Review the same commit again, reading the review and that answer.", w.PR, f.Repo)
		}
		if postLine {
			reason = fmt.Sprintf("Mergepace started you: pull request #%d in %s was approved after its builder answered a request for changes, but the request stays until a reviewer posts `Review on %s: Approve`. Review the same commit again, reading the review and that answer: if you still approve it, post that line as a comment; if not, ask for changes again.", w.PR, f.Repo, w.Head)
		}
		if w.through != "" {
			reason = fmt.Sprintf("Mergepace started you: pull request #%d in %s was approved by one reviewer agent and needs another. Review it on its own.", w.PR, f.Repo)
		}
		d.start(StartRequest{
			Role:         RoleReviewer,
			Rule:         RuleReview,
			PR:           w.PR,
			Head:         w.Head,
			Tier:         reviewTier(w),
			Reason:       reason,
			Launcher:     w.through,
			LauncherTier: w.throughTier,
		})
		return
	}
}

// reviewersBusy is how many reviewers are at work in the repository for
// the "Reviewers at once" limit. Each open hand-out is a reviewer at work,
// except one held by a start whose run never came (neverCame): it keeps
// its head until the hand-out ends, but no reviewer works on it, so it
// holds no place (#1863). A running reviewer start that holds no hand-out
// counts too (a reviewer of one kind never holds one), but one that
// called in counts only for IdleGrace after its last call, as a builder
// with no claim does (#5002): it is waiting for work or ended without a
// report. Reviewer starts this run already made count as well.
func (d *decider) reviewersBusy() int {
	holders := map[string]bool{}
	busy := 0
	for _, h := range d.f.Handouts {
		if h.StartID != "" {
			holders[h.StartID] = true
		}
		if !d.neverCame(h) {
			busy++
		}
	}
	for _, s := range d.f.Starts {
		if s.Role == RoleReviewer && d.running(s) && (s.ID == "" || !holders[s.ID]) && !idle(s, d.f.Now) {
			busy++
		}
	}
	for _, s := range d.out.Starts {
		if s.Role == RoleReviewer {
			busy++
		}
	}
	return busy
}

// reviewKinds starts the reviewers of each kind (docs/design/kinds/
// README.md, "Who reviews what"): for every head waiting for its review
// whose changes call a kind in force (reviewkinds.Called: from the files
// and labels, no model asked; a file list that isn't whole calls every
// needed kind), one reviewer of that kind, once per kind and commit,
// beside the general reviewer and on the same connections. A start of a
// kind ever made for the head covers it, so a kind is never started twice
// for one commit. It waits as the general reviewer does: while the task
// is still claimed, or for its After: tasks; not while a review asks for
// changes on the head (its builder's push gives a new commit). Each start
// counts in "Reviewers at once" and in the day's starts (startAfterTier).
// A strong kind needs a strong reviewer connection: while none works, it
// waits and the hold says so. A kind's review never takes the head's
// hand-out. Heads whose general review is in but a needed kind still waits
// (WaitingKinds, #1234) get their kinds' reviewers the same way.
func (d *decider) reviewKinds() {
	f := d.f
	if len(f.Kinds) == 0 || len(f.WaitingReview)+len(f.WaitingKinds) == 0 {
		return
	}
	limit := ReviewParallel(f.ReviewParallel)
	for _, w := range slices.Concat(f.WaitingReview, f.WaitingKinds) {
		if w.TaskHeld || w.ChangesAsked || d.waitsForAfter(w.PR) {
			continue
		}
		var c reviewkinds.Changes // not known: not whole
		if w.Changes != nil {
			c = *w.Changes
		}
		for _, k := range reviewkinds.Called(f.Kinds, c) {
			if d.kindStarted(w.PR, w.Head, k.Name) || slices.ContainsFunc(f.KindsStay[w.PR], func(n string) bool { return strings.EqualFold(n, strings.TrimSpace(k.Name)) }) {
				continue
			}
			tier := reviewTier(w)
			if k.Size == reviewkinds.SizeStrong {
				tier = TierStrong
			}
			req := StartRequest{Role: RoleReviewer, Rule: RuleReviewKind, PR: w.PR, Head: w.Head, Tier: tier, Kind: k.Name, Reason: kindReason(f.Repo, w, k)}
			if reviewkinds.IsTryIt(k.Name) && d.previewWaits(w) {
				d.holdReason(HeldWaiting, w.PR, "", PreviewWaitWhy(w.PR, f.Previews[w.PR].At.Add(deploy.PreviewWait), f.Now))
				continue
			}
			if tier == TierStrong && !d.strongReviewer() {
				d.holdCode(HoldNoLauncher, d.about(req, Hold{Why: KindNoStrongWhy(k.Name, w.PR)}))
				continue
			}
			if busy := d.reviewersBusy(); busy >= limit {
				d.holdCode(HoldReviewParallel, d.about(req, Hold{Why: fmt.Sprintf("%s already has %d %s at work (at most %d at once, “How many at once?” under Reviewers on Agents): the %s review of #%d waits for one of them.",
					f.Repo, busy, wording.Plural(busy, "reviewer", "reviewers"), limit, k.Name, w.PR)}))
				return
			}
			d.start(req)
		}
	}
}

// previewWaits says whether Try the app's reviewer for head w waits for
// its preview (docs/design/kinds/tryit.md, "How it gets a running app"): a
// deploy of that exact commit is still being made. It waits for the deploy's
// event, which wakes the dispatcher, never for a timer of its own; a preview
// that failed, never started, or didn't come within deploy.PreviewWait
// starts it at once, and its run starts the app itself.
func (d *decider) previewWaits(w PRHead) bool {
	p, ok := d.f.Previews[w.PR]
	return ok && strings.EqualFold(p.Commit, w.Head) && p.Waits(d.f.Now)
}

// PreviewWaitWhy is the hold's line for pull request pr's Try the app
// review while its preview is being made, until at.
func PreviewWaitWhy(pr int, at, now time.Time) string {
	return fmt.Sprintf("Try the app waits for the preview of #%d that is being made: it starts once the preview is ready, and starts the app itself if the preview fails or isn't ready by %s.", pr, wording.ResetAt(at, now))
}

// kindReason is the start text of kind k's reviewer for head w. Try the app
// (docs/design/kinds/tryit.md) is told it starts the app: w comes only from
// WaitingReview or WaitingKinds, which hold heads whose tests passed and
// never a fork's pull request (the web package leaves forks out, and a head
// whose repository can't be told counts as a fork), so its run never starts
// code from someone who can't write to the repository.
func kindReason(repo string, w PRHead, k reviewkinds.Kind) string {
	if reviewkinds.IsTryIt(k.Name) {
		return fmt.Sprintf("Mergepace started you: pull request #%d in %s passed its tests at %s. Try its app at that commit, with the steps in docs/qa.md on the default branch.", w.PR, repo, wording.ShortSHA(w.Head, 7))
	}
	return fmt.Sprintf("Mergepace started you: pull request #%d in %s changes files the %s reviewer reads. Review it for %s only.", w.PR, repo, k.Name, k.Name)
}

// HostFileCap is how many changed files a git host lists for a pull
// request at most (some stop at 3,000): a list that long may be cut
// short, so it isn't whole and calls every needed kind
// (docs/design/kinds/README.md, "Who reviews what").
const HostFileCap = 3000

// KindNoStrongWhy is the hold's sentence for the kind's review of pull
// request pr while no strong reviewer connection works.
func KindNoStrongWhy(kind string, pr int) string {
	return fmt.Sprintf("The %s review of #%d needs a strong agent, and no reviewer connection of that tier is working: it waits for one. Give a reviewer connection the strong tier on the Agents page.", kind, pr)
}

// strongReviewer reports whether a strong reviewer connection is usable now.
func (d *decider) strongReviewer() bool {
	if d.f.LauncherTiers == nil {
		return false // tiers not known: a strong kind waits (fail closed)
	}
	_, ok := launcherTier(d.f.LauncherTiers[RoleReviewer], TierStrong)
	return ok
}

// kindStarted reports whether a reviewer of kind was started for pull
// request pr at head, by an earlier run or this one: a start whose request
// failed or was limited isn't in Facts.Starts, so it is tried again. A start
// that ended with no verdict (no approval, no request for changes) doesn't
// cover the head: the kind may start again, but once MaxReviewerStarts such
// runs ended so, or the run stopped half-way (it is handed out again by its
// own bound), the head counts as started and waits for a new commit, so
// there is no loop (#1934).
func (d *decider) kindStarted(pr int, head, kind string) bool {
	for _, s := range d.out.Starts {
		if s.Rule == RuleReviewKind && s.PR == pr && strings.EqualFold(s.Head, head) && strings.EqualFold(s.Kind, kind) {
			return true
		}
	}
	ended := 0
	for _, s := range d.f.Starts {
		if s.Rule != RuleReviewKind || s.PR != pr || !strings.EqualFold(s.Head, head) || !strings.EqualFold(s.Kind, kind) {
			continue
		}
		if d.running(s) || s.ID == "" || GaveVerdictCounting(d.f.ReviewEvents, Handout{PR: pr, Head: head, StartID: s.ID}, d.f.ReviewCounts) {
			return true
		}
		ended++
	}
	return ended >= MaxReviewerStarts
}

// unhandedReviewer reports whether a reviewer start made for the pull
// request at head less than HandoutIdle ago still holds it although no
// hand-out says so: a start with no hand-out event in the log (handed, by
// lowercased start ID), such as one made before hand-outs were recorded,
// that gave no verdict on the head. A start that has a hand-out event is
// left to its hand-out (Handouts), so a head is free as soon as that ends.
func (d *decider) unhandedReviewer(pr int, head string, handed map[string]bool) bool {
	for _, s := range d.f.Starts {
		if s.Role != RoleReviewer || s.Rule != RuleReview || s.PR != pr || s.Head != head || d.f.Now.Sub(s.At) >= HandoutIdle {
			continue
		}
		if s.ID != "" && (handed[strings.ToLower(s.ID)] || GaveVerdict(d.f.ReviewEvents, Handout{PR: pr, Head: head, StartID: s.ID})) {
			continue
		}
		return true
	}
	return false
}

// reviewsNotCounted reports why no other reviewer is started for pull
// request pr at head, empty when one may be: MaxReviewerStarts reviewer
// starts ended without leaving a verdict on it (ReviewNotCountedWhy), or
// interrupted.Most reviewer runs stopped before giving one
// (ReviewsStoppedWhy). Only starts still in Facts.Starts count.
//
// A review that was interrupted is handed out again at once
// (docs/design/resume/README.md, section 3): a run that called in and then
// stopped (crashed, was killed, ran out of credits or time) without
// sending its final report isn't counted toward MaxReviewerStarts. Its
// own bound, interrupted.Most, keeps a review whose runs always stop
// from starting reviewers forever, as for a builder's task.
func (d *decider) reviewsNotCounted(pr int, head string) string {
	ended, stopped := 0, 0
	for _, s := range d.f.Starts {
		if s.Role != RoleReviewer || s.Rule != RuleReview || s.PR != pr || s.Head != head || d.running(s) {
			continue
		}
		if s.ID != "" && GaveVerdictCounting(d.f.ReviewEvents, Handout{PR: pr, Head: head, StartID: s.ID}, d.f.ReviewCounts) {
			continue
		}
		if reviewStopped(s) {
			stopped++
			continue
		}
		ended++
	}
	switch {
	case ended >= MaxReviewerStarts:
		return ReviewNotCountedWhy(pr, head, d.lastRefusal(pr, d.firstReviewerStart(pr, head)))
	case stopped >= interrupted.Most:
		return ReviewsStoppedWhy(pr, head)
	}
	return ""
}

// reviewStopped says reviewer start s, no longer running, was interrupted:
// its run called in, so it got to work, but never sent its final report.
// A start that never called in (it may never have run) and one that
// reported its end both count toward MaxReviewerStarts as before.
func reviewStopped(s Start) bool { return s.CalledIn && !s.Ended }

// ReviewsStoppedWhy is the HeldReviewNotCounted hold's sentence for pull
// request pr at head when its reviewer runs kept stopping.
func ReviewsStoppedWhy(pr int, head string) string {
	return fmt.Sprintf("#%d: %d reviewer runs for %s stopped before giving a verdict, so no other is started for it.", pr, interrupted.Most, wording.ShortSHA(head, 7))
}

// firstReviewerStart is when the first reviewer start for pull request pr at
// head was made (zero: none in Facts.Starts).
func (d *decider) firstReviewerStart(pr int, head string) time.Time {
	var at time.Time
	for _, s := range d.f.Starts {
		if s.Role == RoleReviewer && s.Rule == RuleReview && s.PR == pr && s.Head == head && (at.IsZero() || s.At.Before(at)) {
			at = s.At
		}
	}
	return at
}

// lastRefusal is when an approval on pull request pr was last refused at or
// after since, the first reviewer start on its current head (zero: none in
// the events kept), so a refusal made on an earlier commit isn't named (#3102).
func (d *decider) lastRefusal(pr int, since time.Time) time.Time {
	var at time.Time
	for _, e := range d.f.ReviewEvents {
		if e.Kind == events.ApproveRefused && e.PR == pr && !e.At.Before(since) && e.At.After(at) {
			at = e.At
		}
	}
	return at
}

// reviewerSince reports whether a reviewer start was made for the pull
// request at head at or after at.
// MaxReviewersPerHead is the most reviewers Mergepace starts for one head
// of a pull request whose review asks for changes, across all of its
// reviews (#6572): after that the head waits for a push or a person.
const MaxReviewersPerHead = 3

// reviewersOn counts the reviewers started for pull request pr at head.
func (d *decider) reviewersOn(pr int, head string) int {
	n := 0
	for _, s := range d.f.Starts {
		if s.Role == RoleReviewer && s.Rule == RuleReview && s.PR == pr && s.Head == head {
			n++
		}
	}
	return n
}

// ReviewedEnoughWhy is the held line for a head reviewed MaxReviewersPerHead
// times whose requested changes still aren't made (#6572).
func ReviewedEnoughWhy(n, pr int) string {
	return fmt.Sprintf("%d reviewers have looked at #%d's current commit and its requested changes still aren't made, so none more is started for it. Push the changes, answer the review on the pull request, or close it.", n, pr)
}

func (d *decider) reviewerSince(pr int, head string, at time.Time) bool {
	for _, s := range d.f.Starts {
		if s.Role == RoleReviewer && s.Rule == RuleReview && s.PR == pr && s.Head == head && !s.At.Before(at) {
			return true
		}
	}
	return false
}

// secondReviewer is the launcher a StartApproved head's next reviewer is
// started through (#2879): a usable reviewer launcher (ReviewerLaunchers)
// that none of the runs that approved it came through (ApprovedThrough)
// and that no reviewer was started through for this head before, so each
// launcher reviews a head at most once and runs of one launcher, which
// count as one reviewer, are never started again for it. For a strong
// head (risky files, a security alert) the strongest such launcher first;
// otherwise the standard one first, then stronger, then weaker. ok is
// false when the head's approving launchers aren't all known or there is
// no such launcher: the head is held as before.
func (d *decider) secondReviewer(a PRHead) (LauncherRef, bool) {
	through := d.f.ApprovedThrough[a.PR]
	if len(through) == 0 {
		return LauncherRef{}, false
	}
	used := map[string]bool{}
	for _, id := range through {
		used[strings.ToLower(id)] = true
	}
	for _, s := range d.f.Starts {
		if s.Role == RoleReviewer && s.PR == a.PR && strings.EqualFold(s.Head, a.Head) && s.Launcher != "" {
			used[strings.ToLower(s.Launcher)] = true
		}
	}
	for _, s := range d.out.Starts {
		if s.Role == RoleReviewer && s.Launcher != "" {
			used[strings.ToLower(s.Launcher)] = true // one start per launcher per run
		}
	}
	order := []Tier{TierStandard, TierStrong, TierLight}
	if a.Strong {
		order = []Tier{TierStrong, TierStandard, TierLight}
	}
	for _, t := range order {
		for _, l := range d.f.ReviewerLaunchers {
			if l.ID != "" && !used[strings.ToLower(l.ID)] && ParseTier(string(l.Tier)) == t {
				return LauncherRef{ID: l.ID, Tier: t}, true
			}
		}
	}
	return LauncherRef{}, false
}

// What reviewer's classify says about a waiting head.
const (
	reviewSkip    = iota // nothing to start for it
	reviewCovered        // a reviewer already has it
	reviewStart          // it needs a reviewer
)

// place is h's place in the merge line for a reviewer start: what it
// unblocks counts only as rank says.
func (h PRHead) place() mergequeue.Place {
	return mergequeue.Place{Number: h.PR, FixMain: h.FixMain, Waiting: h.rank(), Since: h.WaitingSince}
}

// RuleAlreadyDone starts a reviewer to check a task a builder gave back as
// already done (internal/alreadydone, #64): Task is the task's ref.
const RuleAlreadyDone Rule = "already_done"

// DoneCheck is one task a builder gave back as already done that waits for
// a reviewer's verdict: since At (when it was given back), with Reason the
// reviewer's start text.
type DoneCheck struct {
	Task   string
	At     time.Time
	Reason string
}

// doneChecks starts one reviewer for the oldest task in DoneChecks that no
// reviewer start covers: none was started for it since it was given back,
// or the last one is no longer running and is older than
// alreadydone.CheckIdle. After alreadydone.MaxChecks starts none is
// started again: the claim waits out alreadydone.PendingWait and its task
// goes back to the queue by itself (HeldWaiting says when), and the "Reviewers at once" limit
// holds as for reviews. At most one start per run.
func (d *decider) doneChecks() {
	if len(d.f.DoneChecks) == 0 {
		return
	}
	busy := 0
	for _, s := range d.f.Starts {
		if s.Role == RoleReviewer && d.running(s) && !idle(s, d.f.Now) {
			busy++
		}
	}
	for _, c := range d.f.DoneChecks {
		tries, covered := 0, false
		for _, s := range d.f.Starts {
			if s.Role != RoleReviewer || s.Rule != RuleAlreadyDone || !strings.EqualFold(s.Task, c.Task) || s.At.Before(c.At) {
				continue
			}
			tries++
			covered = covered || d.running(s) || d.f.Now.Sub(s.At) < alreadydone.CheckIdle
		}
		if covered {
			continue
		}
		if tries >= alreadydone.MaxChecks {
			d.holdReason(HeldWaiting, 0, c.Task, fmt.Sprintf("%d reviewers were started to check that task %s is already done and none answered: it goes back to the queue at %s, and a builder does it as usual.",
				tries, c.Task, wording.ResetAt(c.At.Add(alreadydone.PendingWait), d.f.Now)))
			continue
		}
		if limit := ReviewParallel(d.f.ReviewParallel); busy >= limit {
			d.holdCode(HoldReviewParallel, Hold{Why: fmt.Sprintf("%s already has %d %s at work (at most %d at once, “How many at once?” under Reviewers on Agents): the check that task %s is already done waits for one of them.",
				d.f.Repo, busy, wording.Plural(busy, "reviewer", "reviewers"), limit, c.Task), Role: RoleReviewer, Task: c.Task})
			return
		}
		d.start(StartRequest{Role: RoleReviewer, Rule: RuleAlreadyDone, Task: c.Task, Reason: c.Reason})
		return
	}
}
