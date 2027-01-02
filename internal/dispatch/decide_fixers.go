package dispatch

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/notify"
)

// fixer is rule 2: one builder for a broken main. None while main is red
// only because CI lost its runners (MainRunnerLost): there is no code to
// fix, and the main_broken hold says to re-run the run.
func (d *decider) fixer() {
	f := d.f
	if !f.MainRed || f.FixMainHeld || f.MainRunnerLost != "" || f.MainDeployOnly {
		return
	}
	if f.MainCIRunning {
		d.holdReason(HeldWaiting, 0, "", "CI is still running on main: a fixer starts if it fails.")
		return
	}
	// One fixer at a time: an earlier fixer holds rule 2 while it is pending
	// or still running (StartRunning), even before it claims the fix-main
	// task (#1923). One that stopped calling in (CallInWindow) no longer
	// holds, so a broken main never waits forever.
	for _, s := range f.Starts {
		if s.Rule != RuleFixMain {
			continue
		}
		if d.pending(s) {
			d.holdReason(HeldAgentWorking, 0, "", "A fixer was started and hasn't called in yet.")
			return
		}
		if calledIn(s) && d.running(s) {
			d.holdReason(HeldAgentWorking, 0, "", "A fixer is already working on main.")
			return
		}
	}
	// Two fixers for this red head ended without claiming anything: the
	// agent behind the launcher can't use Mergepace, so more would only burn
	// starts (#6581). A new head counts from zero.
	if f.MainHead != "" {
		if n, launcher := d.unclaimedStartsFor(RuleFixMain, 0, f.MainHead); n >= MaxUnclaimedStartsPerHead {
			d.holdReason(HeldSilentFixer, 0, FixMainTask, UnclaimedFixMainWhy(n, launcher))
			return
		}
		// Fixers that took the task and left main as red as before: the
		// cause is likely outside the code (a server, a setting), so more
		// would only burn starts, as for any other fix (#6458).
		if _, n := d.fixTries(RuleFixMain, 0, f.MainHead); n >= MaxFixTriesPerHead {
			d.holdReason(HeldSilentFixer, 0, FixMainTask, TriedFixMainWhy(n))
			return
		}
	}
	req := StartRequest{
		Role:   RoleBuilder,
		Rule:   RuleFixMain,
		Head:   f.MainHead,
		Task:   FixMainTask,
		Tier:   TierStandard,
		Reason: fmt.Sprintf("Mergepace started you: main is broken in %s. Take the fix main task and fix it.%s%s", f.Repo, failingNote(f.MainFailed), fixMainFlakyNote(f.Flaky, f.MainFailed)),
	}
	// The task is kept for the agent whose change broke main: start it
	// through its own launcher when that one works. Otherwise any builder
	// is started, and gets the task once the wait ends.
	if f.FixMainLauncher != "" {
		for _, l := range d.f.BuilderLaunchers {
			if strings.EqualFold(l.ID, f.FixMainLauncher) {
				req.Launcher, req.LauncherTier = l.ID, ParseTier(string(l.Tier))
				break
			}
		}
	}
	d.start(req)
}

// UnclaimedFixMainWhy is the held line for a red main whose fixers ended
// without claiming anything (#6581). launcher is the one that started them.
func UnclaimedFixMainWhy(n int, launcher string) string {
	where := "the connection they were started through"
	if launcher != "" {
		where = launcher
	}
	return fmt.Sprintf("%d fixers for main ended without claiming anything: check the agent behind %s, or fix main yourself.", n, where)
}

// TriedFixMainWhy is the held line for a red main that n fixers took and
// couldn't fix.
func TriedFixMainWhy(n int) string {
	return fmt.Sprintf("%d fixers tried to fix main at this commit and it still fails, so none more is started. Open the failing run: if the cause isn't in the code (a server, a setting), fix that and run it again.", n)
}

// neverCame reports whether hand-out h is held by a start whose run never
// called Mergepace, or that called in and then ended or went quiet, now that
// it no longer counts as running (StartRunning). Such a run isn't at work, as the running
// agents (route.Status) show, so its hand-out takes no place among
// "Reviewers at once"; without this, two such starts held every other pull
// request back until their hand-outs ended, and were then started again
// first, being the longest waiting (#1863). A hand-out of a run that called
// in, of a connector session, or of a start not in Starts still counts.
func (d *decider) neverCame(h Handout) bool {
	if h.StartID == "" {
		return false
	}
	for _, s := range d.f.Starts {
		if strings.EqualFold(s.ID, h.StartID) {
			// Not running: it never called in, or it called in and then
			// ended or went quiet past the call-in window (#2794). Either
			// way no reviewer is at work on the head.
			return !d.running(s)
		}
	}
	return false
}

// changesHeld reports whether a review that counts asks for changes on r's
// head: r.ChangesAsked, or a change request on the same pull request (its
// newest verdict, on the current head) from an account with write access.
// can_merge holds such a head (#881), so a builder started to merge it
// could only wait.
func (d *decider) changesHeld(r PRHead) bool {
	if r.ChangesAsked {
		return true
	}
	for _, c := range d.f.ChangesRequested {
		if c.PR == r.PR && c.Writer {
			return true
		}
	}
	return false
}

// merger is rule 4: one builder for a pull request ready to merge, at most
// one start per head, none while changes are asked on it (changesHeld).
// With fixMainOnly (main is broken), only the fix-main pull request counts
// (#693).
func (d *decider) merger(fixMainOnly bool) {
	f := d.f
	for _, r := range f.ReadyToMerge {
		if fixMainOnly && !r.FixMain {
			continue
		}
		if d.changesHeld(r) {
			continue // can_merge says no until a fix is pushed (#1110)
		}
		if d.startedFor(RoleBuilder, RuleMerge, r.PR, r.Head, "") {
			continue
		}
		d.start(StartRequest{
			Role:   RoleBuilder,
			Rule:   RuleMerge,
			PR:     r.PR,
			Head:   r.Head,
			Reason: fmt.Sprintf("Mergepace started you: pull request #%d in %s is ready to merge. Merge it before taking new work.", r.PR, f.Repo),
		})
		return
	}
}

// changes is rule 5: one builder for a review that asked for changes, when
// nobody holds the task and no builder for it is on its way. A builder
// that stopped without pushing a fix is tried again once it called in,
// up to ChangesTries for the review; then a hold says what to do. A review
// its builder answered without pushing, or whose task waits for an answer
// to a question (the question label), starts no builder (#895). Only the
// pull requests which (prs) names count: while main is broken the fix-main
// one is looked at first (#740), then the others (#3939). A builder once
// refused its claim for a broken main (Start.HeldMain, #3561) no longer
// holds one back: a red main refuses no claim now.
func (d *decider) changes(which prs) {
	f := d.f
	for _, c := range f.ChangesRequested {
		if which.skip(c.FixMain) {
			continue
		}
		if c.RoundsUnread {
			d.holdReason(HeldFactsUnread, c.PR, "", fmt.Sprintf("Couldn't read how many review rounds #%d's task had, so no builder is started for it this run; Mergepace reads them again next run.", c.PR))
			continue
		}
		if c.MaxRounds > 0 && c.Rounds >= c.MaxRounds {
			// Set aside after "Most review rounds" (#316): a person
			// splits it, fixes it or hands it out again.
			d.holdReason(HeldReviewRounds, c.PR, c.Task, ReviewRoundsWhy(c.Task, c.Rounds, c.PR))
			continue
		}
		if c.TaskHeld {
			d.holdReason(HeldAgentWorking, c.PR, "", fmt.Sprintf("An agent already holds the task for #%d's requested changes.", c.PR))
			continue
		}
		if d.waitsForAnswer(c.PR, c.Task) {
			continue
		}
		if d.forPerson(c.PR, c.Task, c.FixMain, "Changes asked") {
			continue
		}
		if d.emptyPR(c.PR, c.Task) {
			continue
		}
		if d.personPushes(c) {
			continue
		}
		if d.startApprovedOn(c.PR) {
			if _, _, ok := d.approvedAfterAnswer(c); ok {
				// A reviewer Mergepace started approved it after the
				// answer, and another start would count as the same
				// reviewer: the start_approved hold says what to do, and
				// a builder would only answer again (#2739).
				continue
			}
		}
		if d.reviewStands(c) {
			// Approved after the answer, but a person's review asks for
			// changes: only that person lifts it, so neither a builder
			// nor a reviewer is started (#2739).
			d.holdReason(HeldReviewStands, c.PR, c.Task, ReviewStandsWhy(c.PR))
			continue
		}
		if head, at, ok := d.approvedUnlined(c); ok {
			// Approved without the Approve line: a builder would only
			// answer again. Rule 3 starts one reviewer to post the line;
			// once it ran without lifting the request, a person must
			// (#2736).
			if d.unlinedReviewerDone(c.PR, head, at) {
				d.holdReason(HeldApprovedNoLine, c.PR, c.Task, ApprovedNoLineWhy(c.PR, head))
			} else {
				d.holdReason(HeldChangesAnswered, c.PR, c.Task, fmt.Sprintf("#%d was approved without the `Review on %s: Approve` line that lifts the request for changes: one reviewer is started to post it, not a builder.", c.PR, head))
			}
			continue
		}
		if d.answeredByBuilder(c.PR, c.AnsweredAt) && !d.postedSilentEnd(c.PR, c.ReviewID, c.AnsweredAt) {
			// The builder answered instead of pushing: another builder
			// would only answer again. The head gets a second review
			// (rule 3), or waits for a person.
			d.holdReason(HeldChangesAnswered, c.PR, c.Task, fmt.Sprintf("#%d's builder answered the review without pushing a change: it waits for a second review of the same commit, not for a builder.", c.PR))
			continue
		}
		if d.fixing(c.PR) {
			d.holdReason(HeldAgentWorking, c.PR, "", fmt.Sprintf("A builder for #%d's requested changes is already on its way.", c.PR))
			continue
		}
		if d.waitsForFiles(c.PR) {
			continue
		}
		// The review is on the pull request's current head, so every
		// builder started for it before has stopped without pushing a fix
		// (#845). One that ran is tried again, up to ChangesTries in all;
		// one that never called in may still start (a launcher that timed
		// out), so it isn't.
		if s := d.refusedFor(c.PR, c.ReviewID, func(s Start) bool { return d.refusalStands(s, c.Task) }); s != nil {
			// A builder was refused its claim for a file another open
			// pull request or claim holds, or for its task held for a
			// person: it never tried, so it isn't counted, and the first
			// run after that clears starts one again (#3481, #4393).
			d.refusalHold(*s, c.PR, c.Task)
			continue
		}
		tries, silent := d.changesTries(c.PR, c.ReviewID)
		switch {
		case d.unclaimedChanges(c.PR, c.ReviewID) >= MaxUnclaimedStartsPerHead:
			// Builders that ended without a claim never got to try: their
			// tries mustn't read as an answer and start a reviewer again
			// (noPushAnswer, #6572, #6575).
			d.holdReason(HeldSilentFixer, c.PR, c.Task, UnclaimedChangesWhy(d.unclaimedChanges(c.PR, c.ReviewID), c.PR))
			continue
		case d.refusedTries(c.PR, c.ReviewID) >= MaxRefusedFixStarts:
			d.holdReason(HeldChangesNotFixed, c.PR, c.Task, fmt.Sprintf("%d agents tried to fix the changes asked on #%d, but other work was using its files or enough agents were working. Mergepace won't start another by itself.", d.refusedTries(c.PR, c.ReviewID), c.PR))
			continue
		case silent:
			d.holdReason(HeldSilentFixer, c.PR, c.Task, fmt.Sprintf("The builder started for #%d's requested changes never called Mergepace, so none is started again for that review.", c.PR))
			continue
		}
		// A builder that ended without a fix or an answer: the next start
		// is a strong builder, or a person (decide_silent.go, #6617).
		if handled, started := d.silentFix(c); started {
			return
		} else if handled {
			continue
		}
		if tries >= ChangesTries {
			// No reviewer looks at the same commit again: it can't change
			// the verdict (#6659). The pull request waits for a person.
			d.fixersExhausted(c, tries)
			continue
		}
		d.start(d.changesStart(c))
		return
	}
	d.sendBack(which)
}

// changesStart is rule 5's builder for c's requested changes.
func (d *decider) changesStart(c ChangeRequest) StartRequest {
	reason := fmt.Sprintf("Mergepace started you: a review asked for changes on pull request #%d in %s. Fix what it found.", c.PR, d.f.Repo)
	if d.ciFailingOn(c.PR) {
		reason = fmt.Sprintf("Mergepace started you: a review asked for changes on pull request #%d in %s, and CI is failing on it too. Fix what the review found and what makes CI fail.", c.PR, d.f.Repo)
	}
	return StartRequest{
		Role:     RoleBuilder,
		Rule:     RuleChanges,
		Task:     c.Task,
		PR:       c.PR,
		ReviewID: c.ReviewID,
		Tier:     ParseTier(string(c.Tier)),
		Reason:   reason,
	}
}

// sendBack is rule 5 for principles set to Send back (#3471): one builder
// for a pull request whose head fails one, through the same checks as a
// review that asked for changes, recorded against the head and the
// failing principles (SendBackID), so a head gets one round and its
// builder is tried again up to ChangesTries. At most MaxRounds rounds per
// pull request; after that a HeldSendBackRounds hold puts it in front of
// a person. A pull request a review already asks changes on is left to
// that review's builder: one builder fixes both, and the merge check
// shows it what fails.
func (d *decider) sendBack(which prs) {
	f := d.f
	asked := map[int]bool{}
	for _, c := range f.ChangesRequested {
		asked[c.PR] = true
	}
	for _, b := range f.SendBack {
		if len(b.Failing) == 0 || asked[b.PR] {
			continue
		}
		if which.skip(b.FixMain) {
			continue
		}
		if b.TaskHeld {
			d.holdReason(HeldAgentWorking, b.PR, "", fmt.Sprintf("An agent already has the task for #%d, which breaks a house rule.", b.PR))
			continue
		}
		if d.waitsForAnswer(b.PR, b.Task) || d.emptyPR(b.PR, b.Task) || d.forPerson(b.PR, b.Task, b.FixMain, "A house rule broken") {
			continue
		}
		if d.fixing(b.PR) {
			d.holdReason(HeldAgentWorking, b.PR, "", fmt.Sprintf("A builder for #%d is already on its way.", b.PR))
			continue
		}
		if b.EarlierUnread {
			d.holdReason(HeldFactsUnread, b.PR, "", fmt.Sprintf("Mergepace couldn't read how many times #%d was sent back for a house rule, so it starts no agent for it yet. It reads it again soon.", b.PR))
			continue
		}
		id := SendBackID(b.Head, b.Failing)
		rounds, times := d.sendBackRounds(b, id)
		if rounds >= max(b.MaxRounds, 1) {
			first := b.Failing[0]
			d.holdReason(HeldSendBackRounds, b.PR, b.Task, SendBackRoundsWhy(first, times[first.ID], len(b.Failing)-1, b.PR))
			continue
		}
		if d.waitsForFiles(b.PR) {
			continue
		}
		if s := d.refusedFor(b.PR, id, func(s Start) bool { return d.refusalStands(s, b.Task) }); s != nil {
			d.refusalHold(*s, b.PR, b.Task)
			continue
		}
		tries, silent := d.changesTries(b.PR, id)
		switch {
		case d.refusedTries(b.PR, id) >= MaxRefusedFixStarts:
			d.holdReason(HeldChangesNotFixed, b.PR, b.Task, fmt.Sprintf("%d agents tried to fix the house rules #%d breaks, but other work was using its files or enough agents were working. Mergepace won't start another for that commit by itself.", d.refusedTries(b.PR, id), b.PR))
			continue
		case silent:
			d.holdReason(HeldSilentFixer, b.PR, b.Task, fmt.Sprintf("The agent started to fix the house rules #%d breaks never called Mergepace, so none is started again for that commit.", b.PR))
			continue
		case tries >= ChangesTries:
			d.holdReason(HeldChangesNotFixed, b.PR, b.Task, fmt.Sprintf("%d builders were started to fix #%d's failing principles and none pushed a fix, so none more is started for that commit.", tries, b.PR))
			continue
		}
		d.start(StartRequest{
			Role:     RoleBuilder,
			Rule:     RuleChanges,
			Task:     b.Task,
			PR:       b.PR,
			Head:     b.Head,
			ReviewID: id,
			Tier:     b.Tier,
			Reason:   SendBackReason(f.Repo, b),
		})
		return
	}
}

// sendBackRounds counts the send-back rounds already started for b's pull
// request other than id (each review ID once, from b.Earlier and the
// starts read for this run, leaving out builders refused their claim, who
// never tried), and per principle how many heads it failed on: those
// rounds that named it, and this one.
func (d *decider) sendBackRounds(b SendBack, id string) (rounds int, times map[string]int) {
	seen := map[string]bool{}
	for _, e := range b.Earlier {
		if strings.HasPrefix(e, SendBackIDPrefix) {
			seen[e] = true
		}
	}
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && s.Rule == RuleChanges && s.PR == b.PR && strings.HasPrefix(s.ReviewID, SendBackIDPrefix) && !s.ClaimRefused() && !s.ToldToWait() {
			seen[s.ReviewID] = true
		}
	}
	times = map[string]int{}
	for _, p := range b.Failing {
		times[p.ID] = 1
	}
	for e := range seen {
		if e == id {
			continue
		}
		rounds++
		for _, p := range sendBackIDs(e) {
			if _, ok := times[p]; ok {
				times[p]++
			}
		}
	}
	return rounds, times
}

// SendBackReason is the start reason of a builder sent back to b (one
// line; the launcher cuts it at launcher.MaxReason bytes): which
// principle fails and why, with the file and line, never the matched
// text. The principle's own text is in the rules the builder's answers
// carry, and can_merge lists every principle's result.
func SendBackReason(repo string, b SendBack) string {
	p := b.Failing[0]
	what := p.name()
	if p.Why != "" {
		what += ": " + p.Why
	}
	more := ""
	if n := len(b.Failing) - 1; n > 0 {
		more = fmt.Sprintf(" (and %d more)", n)
	}
	return fmt.Sprintf("Mergepace started you: pull request #%d in %s fails a principle set to Send back%s. Fix it so a new commit passes; can_merge lists what fails. %s", b.PR, repo, more, what)
}

// waitsForAnswer reports whether no builder may be started to fix pull
// request pr because its task carries the question label (Facts.Asked), or
// because that couldn't be read (Facts.AskedUnread, fail closed): a builder
// would be refused its claim (#895). The pull request itself carrying the
// label (Facts.AskedPRs) holds it too, for a pull request with no task
// (#1395); that hold names the pull request as its task, so Stuck now's fix
// says where to answer. The first time per pull request it adds the hold
// saying so.
func (d *decider) waitsForAnswer(pr int, task string) bool {
	f := d.f
	if d.waitsForAfter(pr) {
		return true
	}
	if f.QuestionLabel == "" {
		return false
	}
	var h Hold
	switch {
	case task != "" && f.Asked[task]:
		h = Hold{Reason: HeldOpenQuestion, PR: pr, Task: task,
			Why: fmt.Sprintf("Waiting for an answer on %s: no builder is started for #%d until the %q label is removed from %s.", task, pr, f.QuestionLabel, task)}
	case f.AskedPRs[pr]:
		h = Hold{Reason: HeldOpenQuestion, PR: pr, Task: fmt.Sprintf("#%d", pr),
			Why: fmt.Sprintf("Waiting for an answer on #%d: no builder or reviewer is started for it until the %q label is removed from it.", pr, f.QuestionLabel)}
	case f.AskedUnread:
		h = Hold{Why: fmt.Sprintf("Couldn't read which tasks have the %q label, so no builder is started for #%d this run; Mergepace reads it again next run.", f.QuestionLabel, pr)}
	default:
		return false
	}
	if !d.askedHeld[pr] && !d.quiet {
		d.askedHeld[pr] = true
		d.out.Held = append(d.out.Held, h)
	}
	return true
}

// emptyPR reports whether no builder may be started to fix pull request pr
// because its head changes no files (Facts.NoChanges): there is nothing to
// fix, and Mergepace never closes it itself. The first time per pull request
// it adds the hold saying so (#1135).
func (d *decider) emptyPR(pr int, task string) bool {
	if !d.f.NoChanges[pr] {
		return false
	}
	if !d.emptyHeld[pr] {
		d.emptyHeld[pr] = true
		d.holdReason(HeldNoChanges, pr, task, NoChangesWhy(pr))
	}
	return true
}

// waitsForFiles reports whether no builder may be started to fix pull
// request pr because the files it changes are held by another claim or open
// pull request (Facts.FilesHeld), or because that couldn't be read
// (Facts.FilesUnread, fail closed): a builder would be refused its claim
// (#973). The start happens on the next run after the hold clears. The first
// time per pull request it adds the hold saying so.
func (d *decider) waitsForFiles(pr int) bool {
	f := d.f
	var code HoldCode
	var why string
	switch by, held := f.FilesHeld[pr]; {
	case held:
		code, why = HeldFilesHeld, FilesHeldWhy(by, pr)
	case f.FilesUnread[pr]:
		code, why = HeldFilesUnread, FilesUnreadWhy(pr)
	default:
		return false
	}
	if !d.filesHeld[pr] {
		d.filesHeld[pr] = true
		d.holdReason(code, pr, "", why)
	}
	return true
}

// ChangesTries is how many builders rule 5 starts, one after the other,
// for one review that asked for changes, when each stops without pushing
// a fix (#845). After that the review is set aside for a person, and the
// hold says so.
const ChangesTries = 2

// MaxRefusedFixStarts is how many rule-5 builders, refused their claim
// (Start.HeldBy, HeldMain) and so not counted in ChangesTries, one review
// gets at most (#3481): a backstop, so a refusal the dispatcher reads as
// cleared but the claim doesn't never starts builder after builder.
const MaxRefusedFixStarts = 4

// changesTries counts the builders started for review reviewID on pull
// request pr (rule 5), and says whether one of them never called
// Mergepace. A builder refused its claim for files another open pull
// request held, or for a broken main, never tried, so it isn't counted
// (#3481).
func (d *decider) changesTries(pr int, reviewID string) (tries int, silent bool) {
	for _, s := range d.f.Starts {
		if s.Role != RoleBuilder || s.Rule != RuleChanges || s.PR != pr || s.ReviewID != reviewID {
			continue
		}
		if s.ClaimRefused() || s.ToldToWait() {
			continue
		}
		tries++
		if !s.CalledIn {
			silent = true
		}
	}
	return tries, silent
}

// unclaimedChanges counts the builders started for review reviewID on pull
// request pr (rule 5) whose runs ended without a claim granted and weren't
// refused one (#6575).
func (d *decider) unclaimedChanges(pr int, reviewID string) int {
	n := 0
	for _, s := range d.f.Starts {
		if s.Role != RoleBuilder || s.Rule != RuleChanges || s.PR != pr || s.ReviewID != reviewID {
			continue
		}
		if !s.ClaimGranted && !s.ClaimRefused() && !s.ToldToWait() && !d.running(s) && !d.pending(s) {
			n++
		}
	}
	return n
}

// refusedTries counts the builders started for review reviewID on pull
// request pr (rule 5) whose claim was refused (Start.ClaimRefused) or who were told to wait
// for the pace target and never claimed (Start.ToldToWait, #930).
func (d *decider) refusedTries(pr int, reviewID string) int {
	n := 0
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && s.Rule == RuleChanges && s.PR == pr && s.ReviewID == reviewID && (s.ClaimRefused() || s.ToldToWait()) {
			n++
		}
	}
	return n
}

// waitsForRefusal reports whether no builder may be started to fix pull
// request pr at head (CI failing, a conflict or main moved), whose task is
// task, because a builder already started to fix it at that head, for any
// reason, was refused its claim for a reason that still stands
// (refusalStands): a file an open pull request (#4032) or another agent's
// claim still holds, or its task still held for a person (#4393). Another
// one would be refused the same way, so none starts until that clears
// (the pull request merging or closing, the claim ending, the task being
// allowed: the next run after it starts the fixer): one start per head,
// not one per run up to MaxRefusedFixStarts. The first time per pull
// request it adds the hold saying what it waits for.
func (d *decider) waitsForRefusal(pr int, head, task string) bool {
	var out *Start
	for i, s := range d.f.Starts {
		// A start that names no head (rule 5's, waited for by its review:
		// refusedFor) may be from an older one, so it doesn't count.
		if s.Role != RoleBuilder || !fixRule(s.Rule) || s.PR != pr || s.Head != head || !d.refusalStands(s, task) {
			continue
		}
		if out == nil || s.At.After(out.At) {
			out = &d.f.Starts[i]
		}
	}
	if out == nil {
		return false
	}
	if !d.filesHeld[pr] {
		d.filesHeld[pr] = true
		d.refusalHold(*out, pr, task)
	}
	return true
}

// refusalStands reports whether the refusal kept on start s, made to fix a
// pull request whose task is task, would still refuse a builder started
// now: the open pull request that held its file is still open (prOpen),
// the claim that held it still live (Facts.Claimed), or the task still
// held for a person (Facts.ForPerson). What can't be read counts as still
// standing (fail closed). A broken main isn't one: the rules for a broken
// main hold its fixers already.
func (d *decider) refusalStands(s Start, task string) bool {
	switch {
	case s.HeldBy > 0:
		return d.prOpen(s.HeldBy)
	case s.HeldClaim != "":
		return d.f.Claimed == nil || d.f.Claimed[strings.ToLower(s.HeldClaim)]
	case s.HeldPerson:
		t := strings.ToLower(cmp.Or(s.Task, task))
		return d.f.ForPerson == nil || d.f.ForPerson[t]
	}
	return false
}

// refusalHold adds the hold for pull request pr, whose task is task, whose
// fixer waits for the refusal kept on start s (refusalStands).
func (d *decider) refusalHold(s Start, pr int, task string) {
	switch {
	case s.HeldClaim != "":
		d.holdReason(HeldFilesHeld, pr, "", ClaimHoldsWhy(s.HeldClaim, s.HeldFile, pr))
	case s.HeldPerson:
		task = cmp.Or(s.Task, task)
		d.holdReason(HeldNeedsPerson, pr, task, PersonHoldsWhy(task, pr))
	default:
		d.holdReason(HeldFilesHeld, pr, "", fmt.Sprintf("Waiting for #%d: it holds %s that #%d's fix needs.", s.HeldBy, cmp.Or(s.HeldFile, "a file"), pr))
	}
}

// ClaimHoldsWhy is the hold's sentence when pull request pr's fixer was
// refused its claim because the agent holding task's claim holds file
// ("" when not known), #4393. It reads as FilesHeldWhy does up to "it holds
// files #", so Stuck names the claim (stuck.filesHeldBy).
func ClaimHoldsWhy(task, file string, pr int) string {
	if file != "" {
		file = " (" + file + ")"
	}
	return fmt.Sprintf("Waiting for the agent on %s: it holds files #%d's fix needs%s, so no builder is started for #%d until it gives its claim back.", task, pr, file, pr)
}

// PersonHoldsWhy is the hold's sentence when pull request pr's fixer was
// refused its claim because pr's task is held for a person (#4393). Allowing
// it on Today doesn't release a task whose Paths line can't be read, so the
// sentence doesn't promise that it does.
func PersonHoldsWhy(task string, pr int) string {
	return fmt.Sprintf("The fix for #%d waits: a person has to allow %s on Today first. An agent starts once they do, or once its Paths line is corrected when Today says it can't be read.", pr, cmp.Or(task, "its task"))
}

// refusedFor is the newest builder start for review reviewID on pull
// request pr (rule 5) whose claim was refused and that match keeps, or
// nil.
func (d *decider) refusedFor(pr int, reviewID string, match func(Start) bool) *Start {
	var out *Start
	for i, s := range d.f.Starts {
		if s.Role != RoleBuilder || s.Rule != RuleChanges || s.PR != pr || s.ReviewID != reviewID || !s.ClaimRefused() || !match(s) {
			continue
		}
		if out == nil || s.At.After(out.At) {
			out = &d.f.Starts[i]
		}
	}
	return out
}

// prOpen reports whether pull request pr is open (OpenPRs); not read
// counts as open (fail closed).
func (d *decider) prOpen(pr int) bool {
	return d.f.OpenPRs == nil || d.f.OpenPRs[pr]
}

// answeredByBuilder reports whether at (PRHead.AnsweredAt or
// ChangeRequest.AnsweredAt) counts as pr's builder answering the review
// that asks for changes: only when a builder Mergepace started to fix that
// review called in before it. Every agent may post as the same account, so
// a planner's or a watch's note on the pull request would otherwise read as
// the builder's answer: no builder would be started, and the head would
// wait for a second review that no reviewer gives (#1148). A builder
// started some other way that answers instead of pushing gets a builder
// started for it, up to ChangesTries. Builders used up with no push are
// no answer either (#6659): only a comment posted after one of them called
// in counts, so a reviewer reads text, not "2 tries with no push"
// (fixersExhausted holds the pull request for a person instead).
func (d *decider) answeredByBuilder(pr int, at time.Time) bool {
	if at.IsZero() {
		return false
	}
	review := ""
	for _, c := range d.f.ChangesRequested {
		if c.PR == pr {
			review = c.ReviewID
			break
		}
	}
	// The newest such start that called in before at answered, unless its
	// claim was refused: then at is its "Can't claim this task yet" note,
	// not an answer to the review (#3481).
	var last *Start
	for i, s := range d.f.Starts {
		if s.Role != RoleBuilder || s.Rule != RuleChanges || s.PR != pr || !s.CalledIn {
			continue
		}
		if review != "" && s.ReviewID != review {
			continue
		}
		if !s.At.IsZero() && s.At.After(at) {
			continue
		}
		if last == nil || s.At.After(last.At) {
			last = &d.f.Starts[i]
		}
	}
	return last != nil && !last.ClaimRefused()
}

// approvedUnlined reports whether change request c, a verdict comment
// (not ChangeRequest.ByReview), had its head approved after its builder
// answered (approvedAfterAnswer) while the request still stands, which
// only a newer `Review on <head>: Approve` line lifts (#2736): one
// reviewer is started to post that line. Not for a person's review (only
// they lift it: reviewStands), and not while a start_approved hold stands
// for the pull request: another reviewer started would count as the same
// one, so that hold says what to do instead (#2739).
func (d *decider) approvedUnlined(c ChangeRequest) (head string, at time.Time, ok bool) {
	if c.ByReview || d.startApprovedOn(c.PR) {
		return "", time.Time{}, false
	}
	return d.approvedAfterAnswer(c)
}

// reviewStands reports whether change request c is a person's review (not
// a verdict comment) whose head was approved after its builder answered
// (approvedAfterAnswer): only that person's newer review lifts it, so
// nothing Mergepace starts helps (#2739). Not while a start_approved hold
// stands for the pull request: that hold says what to do.
func (d *decider) reviewStands(c ChangeRequest) bool {
	if !c.ByReview || d.startApprovedOn(c.PR) {
		return false
	}
	_, _, ok := d.approvedAfterAnswer(c)
	return ok
}

// startApprovedOn reports whether pr is in StartApproved: a reviewer
// Mergepace started already approved its head (HeldStartApproved).
func (d *decider) startApprovedOn(pr int) bool {
	for _, a := range d.f.StartApproved {
		if a.PR == pr {
			return true
		}
	}
	return false
}

// approvedAfterAnswer reports whether change request c's head was approved
// through Mergepace (an approved event) after its builder answered the
// review (AnsweredAt) while the request still stands (#2736). The review
// is on the current head, and nothing pushed, merged or closed the pull
// request after the approval, so the approval is on that head too. at is
// the first such approval: a later one (the reviewer started again
// approving once more) doesn't make the head new, so it gets one reviewer
// only.
func (d *decider) approvedAfterAnswer(c ChangeRequest) (head string, at time.Time, ok bool) {
	if c.AnsweredAt.IsZero() || !c.Writer {
		// No answer, or a request that holds nothing (not known to be
		// from an account with write access): nothing to lift.
		return "", time.Time{}, false
	}
	for _, e := range d.f.ReviewEvents {
		h := strings.TrimSpace(e.Detail)
		if e.Kind != events.Approved || e.PR != c.PR || h == "" || !e.At.After(c.AnsweredAt) || !e.At.After(c.ReviewAt) {
			continue
		}
		if head == "" || e.At.Before(at) {
			head, at = h, e.At
		}
	}
	if head == "" {
		return "", time.Time{}, false
	}
	for _, e := range d.f.ReviewEvents {
		if !e.At.Before(at) && prMoved(e, c.PR, head) {
			return "", time.Time{}, false
		}
	}
	return head, at, true
}

// unlinedReviewerDone reports whether the one reviewer rule 3 starts for a
// head approved without the Approve line (approvedUnlined, started at or
// after at) has run: started before this run and no longer running.
func (d *decider) unlinedReviewerDone(pr int, head string, at time.Time) bool {
	for _, s := range d.f.Starts {
		if s.Role == RoleReviewer && s.Rule == RuleReview && s.PR == pr && s.Head == head && !s.At.Before(at) && !d.running(s) {
			return true
		}
	}
	return false
}

// ciFailingOn reports whether pr is in CIFailing (CI failed on its current
// head).
func (d *decider) ciFailingOn(pr int) bool {
	for _, c := range d.f.CIFailing {
		if c.PR == pr {
			return true
		}
	}
	return false
}

// CIFailingTries is how many builders rule ci_failing starts, one after the
// other, for one head whose CI fails, when each stops without a fix (#1046).
const CIFailingTries = 2

// startsFor counts the starts for this role and rule made for the pull
// request at head. A start whose claim was refused for files an open pull
// request held, or for a broken main (Start.ClaimRefused), or that never
// got a claim at all (Start.ClaimGranted: a refusal made before it was
// recorded), never got to try, so it isn't counted (#3818, #3831). A start
// that pushed moved the head, so it belongs to an older head.
func (d *decider) startsFor(role Role, rule Rule, pr int, head string) int {
	n := 0
	for _, s := range d.f.Starts {
		if s.Role == role && s.Rule == rule && s.PR == pr && s.Head == head && s.ClaimGranted {
			n++
		}
	}
	return n
}

// refusedStartsFor counts the starts for this role and rule made for the
// pull request at head that got no claim (refused, recorded or not). Like
// MaxRefusedFixStarts for rule 5, it is a backstop: a refusal the
// dispatcher reads as cleared but the claim doesn't never starts builder
// after builder (#3818).
func (d *decider) refusedStartsFor(role Role, rule Rule, pr int, head string) int {
	n := 0
	for _, s := range d.f.Starts {
		if s.Role == role && s.Rule == rule && s.PR == pr && s.Head == head && !s.ClaimGranted {
			n++
		}
	}
	return n
}

// ciFailing starts one builder for an agent's pull request whose CI failed
// on its head, when nobody holds its task and no builder was started for
// that head: the fix is a new push, so each head gets one try, and one more
// when that builder stopped without pushing (CIFailingTries in all): it may
// have been refused its claim by a file clash that has cleared since (#1046).
// Only the pull requests which (prs) names count: while main is broken
// the fix-main one first (#740: the fix itself may need fixing), then the
// others, but not one whose failure is main's own (mainsFailure, #4738).
func (d *decider) ciFailing(which prs) {
	f := d.f
	for _, c := range f.CIFailing {
		if which.skip(c.FixMain) || d.mainsFailure(c) || d.notMine(c) || d.setupOnly(c) {
			continue
		}
		if d.holdUnclaimedFix(RuleCIFailing, c.PR, c.Head, c.Task) {
			continue
		}
		// CIFailingTries per base: once the base moved since the last
		// tries, one more round, up to MaxFixTriesPerHead (#6458). After
		// the re-run a flaky report asked for failed too, only the tries
		// since it count (#6561).
		rr, reran := d.flakyRerunFor(c)
		triesLeft := d.fixTriesLeft(RuleCIFailing, c.PR, c.Head, CIFailingTries)
		if reran && !rr.going {
			triesLeft = d.fixTriesLeftSince(RuleCIFailing, c.PR, c.Head, CIFailingTries, rr.at)
		}
		// A fixer recovery asked for uses one of the head's remaining tries.
		asked := !triesLeft && d.recoveryFixLeft(c)
		triesLeft = triesLeft || asked
		if c.TaskHeld || d.waitsForAnswer(c.PR, c.Task) || d.emptyPR(c.PR, c.Task) || d.forPerson(c.PR, c.Task, c.FixMain, "Tests failing") || !triesLeft || d.fixing(c.PR) || d.waitsForFiles(c.PR) || d.waitsForRefusal(c.PR, c.Head, c.Task) || d.holdRefusedFix(RuleCIFailing, c.PR, c.Head, c.Task) {
			continue
		}
		if reran && rr.going {
			// The re-run a flaky report asked for runs: no builder for
			// this head until it ends (#6561).
			d.holdReason(HeldWaiting, c.PR, c.Task, FlakyRerunWhy(c.PR, rr.test))
			d.wakeBy(rr.at.Add(FlakyRerunWait))
			continue
		}
		req := d.ciFailingStart(c)
		if c.TrainCheck == "" && d.retriedAfterBase(RuleCIFailing, c.PR, c.Head) {
			req.Reason += baseMovedNote("")
		}
		if reran {
			req.Reason += FlakyRerunFailedNote
		}
		if asked {
			req.Reason += RecoveryFixMark
		}
		d.start(req)
		return
	}
}

// ciFailingStart is rule 6's builder for c's failing CI.
func (d *decider) ciFailingStart(c CIFailure) StartRequest {
	return StartRequest{
		Role:   RoleBuilder,
		Rule:   RuleCIFailing,
		Task:   c.Task,
		PR:     c.PR,
		Head:   c.Head,
		Tier:   ParseTier(string(c.Tier)),
		Reason: ciFailingReason(c, d.f.Repo, d.f.Flaky),
	}
}

// ciFailingReason is the start text of c's builder in repo: for a pull
// request a merge train left out, the check that failed in the train.
func ciFailingReason(c CIFailure, repo string, flaky []FlakyKnown) string {
	if c.TrainCheck != "" {
		return fmt.Sprintf("Mergepace started you: pull request #%d in %s failed when tested together with others: %s failed when it was tested alone on the latest base branch. Merge the base branch into its branch (no rebase, no force-push), fix what makes %s fail and push.",
			c.PR, repo, c.TrainCheck, c.TrainCheck)
	}
	return fmt.Sprintf("Mergepace started you: CI is failing on pull request #%d in %s. Fix it.%s%s", c.PR, repo, failingNote(c.Failed), ciFailingFlakyNote(flaky, c.Failed))
}

// mainsFailure reports whether c's failure is main's, not its own: main
// is broken, c isn't the fix-main pull request, and every test failing on
// c's head also fails on main (FailsAsMain; anything not read says no).
func (d *decider) mainsFailure(c CIFailure) bool {
	return d.f.MainRed && !c.FixMain && FailsAsMain(c.Failed, d.f.MainFailed)
}

// waitsForMain holds, while main is broken, each pull request whose
// failure is main's (mainsFailure): no builder is started for its failing
// CI, and it shows "Waits for main to be fixed" (#4738). A pull request
// whose task is held, that waits for an answer or that changes no files
// isn't one a builder would be started for anyway: its own hold says so.
func (d *decider) waitsForMain() {
	for _, c := range d.f.CIFailing {
		if !d.mainsFailure(c) || c.TaskHeld || d.waitsForAnswer(c.PR, c.Task) || d.emptyPR(c.PR, c.Task) {
			continue
		}
		d.holdReason(HeldWaitsForMain, c.PR, c.Task, WaitsForMainWhy(c.PR))
	}
}

// conflicts starts one builder for an agent's pull request whose head has
// a merge conflict with its base, when nobody holds its task and no builder
// was started for that head: the fix is a new push, so each head gets one
// try, and a conflict still there after it starts one more. A start is
// seen only among the last day's starts (the store's HeadStarts doesn't
// return conflict starts), so a head still conflicted a day later, with
// nothing pushed, gets one more builder. It shares the
// one fixing builder per pull request (fixing) with changes and ciFailing.
// Only the pull requests which (prs) names count: while main is broken the
// fix-main one first (#740), then the others (#3939).
func (d *decider) conflicts(which prs) {
	f := d.f
	for _, c := range f.Conflicts {
		if which.skip(c.FixMain) {
			continue
		}
		if c.TaskHeld || d.waitsForAnswer(c.PR, c.Task) || d.forPerson(c.PR, c.Task, c.FixMain, "A conflict with the base branch") || d.startsFor(RoleBuilder, RuleConflict, c.PR, c.Head) > 0 || d.refusedConflictCapped(c.PR, c.Head) || d.fixing(c.PR) || d.waitsForFiles(c.PR) || d.waitsForRefusal(c.PR, c.Head, c.Task) {
			continue
		}
		d.start(conflictStart(c, f.Repo))
		return
	}
}

// conflictStart is the builder for c's merge conflict, moved base or
// abandoned draft, in repo.
func conflictStart(c Conflict, repo string) StartRequest {
	base := c.Base
	if base == "" {
		base = "its base branch"
	}
	reason := fmt.Sprintf("Mergepace started you: pull request #%d in %s has a merge conflict with `%s`. Merge `%s` into its branch (no rebase, no force-push), fix the conflicts and push.",
		c.PR, repo, base, base)
	if c.Moved {
		reason = fmt.Sprintf("Mergepace started you: pull request #%d in %s is held because `%s` moved under it, so its tests didn't run on the latest `%s`. Merge `%s` into its branch (no rebase, no force-push) and push, so CI runs on the result.",
			c.PR, repo, base, base, base)
	}
	if c.Train != "" {
		// Only on the code host's own conflict with base (#5983's review):
		// the pull requests it clashed with in the train are on base by
		// now, so merging base shows the clash.
		reason = fmt.Sprintf("Mergepace started you: pull request #%d in %s has a merge conflict with `%s`. It was left out when pull requests were tested together, because it %s. Merge `%s` into its branch (no rebase, no force-push), fix the conflicts and push.",
			c.PR, repo, base, c.Train, base)
	}
	if c.Abandoned {
		reason = fmt.Sprintf("Mergepace started you: pull request #%d in %s is an unfinished draft that nobody has worked on for a while. Continue PR #%d on its own branch: finish the task, push to that branch and mark it ready for review. Don't open a second pull request.",
			c.PR, repo, c.PR)
	}
	return StartRequest{
		Role:   RoleBuilder,
		Rule:   RuleConflict,
		Task:   c.Task,
		PR:     c.PR,
		Head:   c.Head,
		Tier:   ParseTier(string(c.Tier)),
		Reason: reason,
	}
}

// checks starts one builder to run and report the agent checks on the head
// of an agent pull request whose tests pass and that waits only for them,
// when nobody holds its task and no builder is on it (#5607). A builder
// that left without a report is followed by one more (ChecksTries), and a
// base that moved since gives another round, up to MaxFixTriesPerHead
// (#6458): a green pull request never waits with nobody to report. It shares the one fixing builder per pull request
// (fixing) with changes, ciFailing and conflicts, which go first.
func (d *decider) checks(which prs) {
	f := d.f
	for _, c := range f.ChecksMissing {
		if which.skip(c.FixMain) {
			continue
		}
		if d.holdUnclaimedFix(RuleChecks, c.PR, c.Head, c.Task) {
			continue
		}
		// ChecksTries per base, up to MaxFixTriesPerHead (#6458): one that
		// left without a report is followed by one more, and a moved base
		// gives another round.
		if c.TaskHeld || d.waitsForAnswer(c.PR, c.Task) || d.forPerson(c.PR, c.Task, c.FixMain, "Checks missing") || !d.fixTriesLeft(RuleChecks, c.PR, c.Head, ChecksTries) || d.fixing(c.PR) || d.waitsForFiles(c.PR) || d.waitsForRefusal(c.PR, c.Head, c.Task) || d.holdRefusedFix(RuleChecks, c.PR, c.Head, c.Task) {
			continue
		}
		d.start(checksStart(c, f.Repo))
		return
	}
}

// checksStart is the builder that runs and reports c's agent checks, in
// repo.
func checksStart(c ChecksMissing, repo string) StartRequest {
	return StartRequest{
		Role:   RoleBuilder,
		Rule:   RuleChecks,
		Task:   c.Task,
		PR:     c.PR,
		Head:   c.Head,
		Tier:   ParseTier(string(c.Tier)),
		Reason: fmt.Sprintf("Mergepace started you: pull request #%d in %s is approved and its tests pass, and it waits only for the agent checks on its latest commit. Run the checks on that commit and report them (report_checks, or with the CLI: mergepace report-checks --repo %s --pr %d --head %s --check \"<name>=<passed|failed|skipped>\", one --check each).", c.PR, repo, repo, c.PR, c.Head),
	}
}

// FixMainStalledPrefix starts the held sentence fixMainStalled gives for a
// fix-main pull request that isn't moving (stuck reads it, #740).
const FixMainStalledPrefix = "Main is broken, and its fix, PR #"

// fixMainStalled names, while main is broken, each fix-main pull request
// that needs fixing (requested changes, failing CI or a merge conflict) with
// nobody on it: nobody holds its task and no builder is on its way, because
// one already tried that review or head, or none could be started. While
// it is open no other fixer is started, so it must not wait unseen (#740).
// The sentence stays the same from run to run, so the stuck list dates it
// from the first run that saw it.
func (d *decider) fixMainStalled() {
	f := d.f
	seen := map[int]bool{}
	note := func(pr int, held bool, what string) {
		if seen[pr] || held || d.fixing(pr) {
			seen[pr] = true
			return
		}
		seen[pr] = true
		d.out.Held = append(d.out.Held, Hold{Why: fmt.Sprintf("%s%d, isn't moving: %s, and no builder is on it.", FixMainStalledPrefix, pr, what), Reason: HeldFixMainStalled, PR: pr})
	}
	for _, c := range f.ChangesRequested {
		if c.FixMain {
			note(c.PR, c.TaskHeld, "a review asked for changes on it")
		}
	}
	for _, c := range f.CIFailing {
		if c.FixMain {
			note(c.PR, c.TaskHeld, "CI is failing on it")
		}
	}
	for _, c := range f.Conflicts {
		if c.FixMain {
			note(c.PR, c.TaskHeld, "it has a merge conflict with its base branch")
		}
	}
}

// FixMainRefusedPrefix starts the held sentence fixMainRefused gives.
const FixMainRefusedPrefix = "Main is broken, and PR #"

// fixMainRefused names, while main is broken, each open pull request that
// says it fixes main but isn't the pull request of a fix-main task
// Mergepace handed out (FixMainRefused, #3061): it can't merge while main
// is red, and it doesn't stop a fixer from being started, so a person
// knows why it waits. The sentence stays the same from run to run, so the
// stuck list dates it from the first run that saw it.
func (d *decider) fixMainRefused() {
	seen := map[int]bool{}
	for _, pr := range d.f.FixMainRefused {
		if pr <= 0 || seen[pr] {
			continue
		}
		seen[pr] = true
		d.holdReason(HeldFixMainRefused, pr, "", fmt.Sprintf("%s%d says it fixes it, but it isn't on the branch Mergepace gave the fix-main task, so it can't merge while main is broken.", FixMainRefusedPrefix, pr))
	}
}

// changesTask is the task of pull request pr's requested changes
// (ChangesRequested), or "" when there are none.
func (d *decider) changesTask(pr int) string {
	for _, c := range d.f.ChangesRequested {
		if c.PR == pr {
			return c.Task
		}
	}
	return ""
}

// fixing reports whether a builder is already on its way to pull request
// pr for requested changes, failing CI or a merge conflict (changes,
// ciFailing, conflicts): started in this run, or started for it and still
// running (it may not have claimed the task yet), or whose agent holds a
// live claim (Claiming, #880). A pull request with more than one of these
// gets one builder at a time.
func (d *decider) fixing(pr int) bool {
	for _, s := range d.out.Starts {
		if s.Role == RoleBuilder && s.PR == pr && fixRule(s.Rule) {
			return true
		}
	}
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && s.PR == pr && fixRule(s.Rule) && (d.running(s) || d.claiming(s)) {
			return true
		}
	}
	return false
}

// claiming reports whether s's agent holds a live claim (Claiming).
func (d *decider) claiming(s Start) bool {
	return s.ID != "" && d.f.Claiming[strings.ToLower(s.ID)]
}

// fixRule reports whether rule starts a builder to fix a pull request.
func fixRule(rule Rule) bool {
	return rule == RuleChanges || rule == RuleCIFailing || rule == RuleConflict || rule == RuleChecks
}

// builderWithin reports whether a builder was started less than d ago.
func (d *decider) builderWithin(dur time.Duration) bool {
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && d.f.Now.Sub(s.At) < dur {
			return true
		}
	}
	return false
}

// builderSinceMerge reports whether any builder was started at or after the
// last merge (this run included). With no merge known, any builder start
// counts. A start whose run has ended (StartRunning) while no agent pull
// request is open ended without work, so it doesn't count (#1417). Nor does
// one whose run stopped before its task was done (stopped): another agent
// takes that task over now, not after the next merge.
func (d *decider) builderSinceMerge() bool {
	for _, s := range d.f.Starts {
		if s.Role != RoleBuilder || s.At.Before(d.f.LastMerge) || d.stopped(s) {
			continue
		}
		if d.f.AgentPulls == 0 && !d.running(s) {
			continue
		}
		return true
	}
	for _, s := range d.out.Starts {
		if s.Role == RoleBuilder {
			return true
		}
	}
	return false
}

// resetAt is when a hold ends by itself, as hold texts say it: "15:04
// UTC" when that is today (UTC), "11 Nov 15:04 UTC" otherwise: the
// notifications' helper, so both say it alike (Stuck keeps a twin).
var resetAt = notify.ResetAt

// refusedConflictCapped reports whether too many conflict builders got no
// claim for this head (see refusedFixCapped).
func (d *decider) refusedConflictCapped(pr int, head string) bool {
	capped, _, _ := d.refusedFixCapped(RuleConflict, pr, head)
	return capped
}
