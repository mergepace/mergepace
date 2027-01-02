// Fix and why wording for stuck items: what a person does next, in plain words.

package stuck

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/whoseturn"
	"github.com/mergepace/mergepace/internal/wording"
)

// hostWords is the code host's name as a sentence says it: host (Facts.Host,
// the adapter's title), or "the code host" when none is known, so a line
// never names a vendor the adapter didn't give.
func hostWords(host string) string { return cmp.Or(host, "the code host") }

// OthersMergeFix is the approved_not_merged item's fix for a pull request
// Mergepace doesn't merge itself (PR.OthersMerge) on the code host named
// host (Facts.Host).
func OthersMergeFix(host string) string { return "Merge it on " + hostWords(host) + "." }

// ResumeFix is what to do while everything is paused.
const ResumeFix = "Resume it: an admin presses Resume on the repository's Today page."

// ResumeStartsFix is what to do while only starting agents is paused.
const ResumeStartsFix = "Resume starts: an admin answers No to \"Pause new starts only\", under Agents › Agents at once."

// pauseLoadingFix is a paused hold's fix when the pause can't be read
// (saved settings loading, or the repository's ID can't be checked).
const pauseLoadingFix = "Wait a few minutes: agents start again once Mergepace can read the repository's settings."

// MainBrokenFix is the main_broken hold's fix.
const MainBrokenFix = "Fix the tests on main, or let the fixer Mergepace starts for it finish: until main passes, only that fix merges. Agents keep working meanwhile."

// resumeFix is what to do about pause p (PauseAll or PauseStarts), ""
// when there is none.
func resumeFix(p string) string {
	switch p {
	case PauseAll:
		return ResumeFix
	case PauseStarts:
		return ResumeStartsFix
	}
	return ""
}

// Held codes stuck reads (dispatch.HoldNoLauncher, dispatch.HoldCINotStarted,
// dispatch.HoldBudget, dispatch.HoldHourlyLimit, dispatch.HeldFixMainStalled,
// dispatch.HeldFixMainRefused,
// dispatch.HeldOpenQuestion, dispatch.HeldSilentFixer,
// dispatch.HeldChangesNotFixed, dispatch.HeldChangesAnswered,
// dispatch.HoldWatchOnly, dispatch.HoldCodeHostLimit,
// dispatch.HoldReviewParallel, dispatch.HeldBudgetNear,
// dispatch.HeldStartApproved, dispatch.HeldApprovedNoLine,
// dispatch.HeldReviewStands, dispatch.HeldReviewNotCounted, dispatch.HeldNoChanges,
// dispatch.HeldSendBackRounds, dispatch.HeldReviewRounds,
// dispatch.HoldPaused, dispatch.HeldNeedsPerson,
// dispatch.HoldMainBroken, dispatch.HeldWaitsForMain, dispatch.HeldWaitsForTask, dispatch.HeldPersonPushes,
// dispatch.HoldOrgMergeCap).
const (
	heldNoLauncher       = "no_launcher"
	heldCINotStarted     = "ci_not_started"
	heldBudget           = "budget"
	heldHourlyLimit      = "hourly_limit"
	heldFixMainStalled   = "fix_main_stalled"
	heldFixMainRefused   = "fix_main_refused"
	heldOpenQuestion     = "open_question"
	heldSilentFixer      = "silent_fixer"
	heldChangesNotFixed  = "changes_not_fixed"
	heldChangesAnswered  = "changes_answered"
	heldWatchOnly        = "watch_only"
	heldWatchdog         = "watchdog"
	heldNoReason         = "no_reason"
	heldFactsUnread      = "facts_unread"
	heldCodeHostLimit    = "code_host_limit"
	heldReviewParallel   = "review_parallel"
	heldMostAgents       = "most_agents"
	heldBudgetNear       = "budget_near"
	heldStartApproved    = "start_approved"
	heldApprovedNoLine   = "approved_without_line"
	heldReviewStands     = "review_stands"
	heldReviewNotCounted = "review_not_counted"
	heldNoChanges        = "no_changes"
	heldSendBackRounds   = "send_back_rounds"
	heldReviewRounds     = "review_rounds"
	heldPaused           = "paused"
	heldMainBroken       = "main_broken"
	heldFilesHeld        = "files_held"
	heldFilesUnread      = "files_unread"
	heldRunnerWait       = "runner_wait"
	heldMergeLimit       = "merge_limit"
	heldQuietHours       = "quiet_hours"
	heldPlanLimit        = "plan_limit"
	heldUsageBudget      = "usage_budget"
	heldUsagePace        = "usage_pace"
	heldAgentWorking     = "agent_working"
	heldDailyLimit       = "daily_limit"
	heldWaiting          = "waiting"
	heldNeedsPerson      = "needs_person"
	heldWaitsForMain     = "waits_for_main"
	heldWaitsForTask     = "waits_for_task"
	heldPersonPushes     = "person_pushes"
	heldForPerson        = "for_person"
	heldNotOwned         = "not_owned"
	heldOrgMergeCap      = "org_merge_cap"
)

// filesHeldBy is what holds the files in a files_held reason's why
// ("Waiting for PR #4199: it holds files …", dispatch.FilesHeldWhy), or ""
// when why isn't that sentence. Stuck can't import dispatch, so a test
// keeps this alike.
func filesHeldBy(why string) string {
	rest, ok := strings.CutPrefix(why, "Waiting for ")
	if !ok {
		return ""
	}
	by, _, _ := strings.Cut(rest, ": it holds files #")
	return by
}

// approvedNoLineFix is what a person does about pull request pr (e.g.
// "#12") approved without the `Review on <head>: Approve` line after its
// builder answered the request for changes, once the reviewer started to
// post it didn't (dispatch.HeldApprovedNoLine, #2736): another builder
// would only answer again, so it never says to start one.
func approvedNoLineFix(pr string) string {
	return "If " + cmp.Or(pr, "the pull request") + " can merge, post that line on it yourself; if not, ask for changes again."
}

// reviewStandsFix is what a person does about pull request pr approved
// after its builder answered a person's review asking for changes
// (dispatch.HeldReviewStands, #2739): only that person's newer review
// lifts it, so it never says to start a builder or post a line.
func reviewStandsFix(pr string) string {
	return "Ask whoever asked for changes on " + cmp.Or(pr, "the pull request") + " to review it again; if it still needs changes, fix it yourself."
}

// StartApprovedFix is what to do about a pull request whose head a
// reviewer Mergepace started already approved (dispatch.HeldStartApproved):
// another start would count as the same reviewer.
const StartApprovedFix = StartApprovedFixPerson

// StartApprovedFixPerson is StartApprovedFix when the pull request's
// author is a person's account (#2904): agents push as that person, and
// the code host won't let an author approve their own pull request, so it
// never says to approve it yourself. The Agents page's address follows it
// (withLinks).
const StartApprovedFixPerson = "Pick another account for a reviewer on the Agents page."

// StartApprovedFixFor is StartApprovedFix, or StartApprovedFixPerson when
// the pull request's author is a person's account.
func StartApprovedFixFor(person bool) string {
	if person {
		return StartApprovedFixPerson
	}
	return StartApprovedFix
}

// StartsCountAsOneFix is what to do about a pull request whose rule needs
// 2 or more reviewer agents when a reviewer Mergepace started already
// approved it: Mergepace's own starts count as one reviewer (#1484), so
// they can't meet that rule by themselves (#1778). The Rules page's
// address follows it (rulesLink). One start still counts as one reviewer:
// no rule gets looser.
const StartsCountAsOneFix = StartsCountAsOneFixPerson

// StartsCountAsOneFixPerson is the one fix for it (#3070), the same words
// as the agent plan and the held reason give: no "approve it yourself" (the
// code host refuses an author's own approval, #2904). The Agents page's and the Rules page's addresses follow
// it (withLinks).
const StartsCountAsOneFixPerson = "Pick another account for a reviewer on the Agents page, or lower the rule to 1 reviewer agent."

// StartsCountAsOneFixFor is StartsCountAsOneFix, or
// StartsCountAsOneFixPerson when the pull request's author is a person's
// account.
func StartsCountAsOneFixFor(person bool) string {
	if person {
		return StartsCountAsOneFixPerson
	}
	return StartsCountAsOneFix
}

// startsCountAsOneFix is StartsCountAsOneFix naming pull request pr (e.g.
// "#12"), for a start_approved hold whose pull request's rule needs 2 or
// more reviewer agents (#1778). For a person's pull request it is
// StartsCountAsOneFixPerson, which names no pull request.
func startsCountAsOneFix(pr string, person bool) string {
	if person {
		return StartsCountAsOneFixPerson
	}
	return StartsCountAsOneFix
}

// startsCountAsOneWhy is the sentence a start_approved hold gets in place
// of the dispatcher's when its pull request's rule needs n (2 or more)
// reviewer agents (#1778): the dispatcher's sentence doesn't know the rule.
func startsCountAsOneWhy(pr string, n int) string {
	return fmt.Sprintf("%s needs %d reviewer agents, but Mergepace's own starts count as one.", cmp.Or(pr, "That pull request"), n)
}

// startsCountAsOne is the Why and fix a start_approved hold gets when its
// pull request's rule needs needed (2 or more) reviewer agents (#1778),
// the fix followed by repo's Rules page address (withRules). ok is false
// for any other hold, or a rule needing fewer: then heldFix's words apply.
func startsCountAsOne(h HeldReason, needed int, repo string, person bool) (why, fix string, ok bool) {
	if h.Code != heldStartApproved || needed < 2 {
		return "", "", false
	}
	return startsCountAsOneWhy(h.PR, needed), withStartLinks(startsCountAsOneFix(h.PR, person), repo, person), true
}

// rulesLink comes before the Rules page's address at the end of a fix, for
// API and MCP readers; the page leaves it off (PageFix), as its Rules tab
// is one click away.
const rulesLink = " Rules: "

// withRules is fix followed by repo's Rules page address, when repo is
// known.
func withRules(fix, repo string) string {
	if repo == "" {
		return fix
	}
	return fix + rulesLink + "/r/" + repo + "/merging"
}

// teamLink comes before the Agents page's address at the end of a fix
// that names it, as rulesLink does for the Rules page. oldTeamLink and
// oldAgentsLink are
// the marker saved items from before the Agents tab carry: still read.
const (
	teamLink      = " Open: "
	oldTeamLink   = " Team: "
	teamSuffix    = "/agents?open=connections"
	oldAgentsLink = " Agents: "
)

// withStartLinks is a start_approved fix for a rule that needs 2 or more
// reviewer agents with its links: the Agents page's, then the Rules page's
// (the one fix names both, #3070).
func withStartLinks(fix, repo string, person bool) string {
	return withRules(withAgents(fix, repo), repo)
}

// startApprovedItemFix is StartApprovedFixFor(person) with the Agents page's
// address after it for a person's pull request.
func startApprovedItemFix(person bool, repo string) string {
	if person {
		return withAgents(StartApprovedFixPerson, repo)
	}
	return StartApprovedFix
}

// approvalRefusedFix is what to do about a pull request whose reviewer
// approvals were refused for the account rule (PR.ApprovalRefused); another
// person has to approve it when its author is a person's account, who
// can't approve their own pull request.
func approvalRefusedFix(person bool, repo string) string {
	if person {
		return withAgents("Have someone else approve it on the code host, or fix the reviewer setup on the Agents page.", repo)
	}
	return withAgents("Approve it yourself on the code host, or fix the reviewer setup on the Agents page.", repo)
}

// withAgents is fix followed by repo's Agents page address, when repo is
// known.
func withAgents(fix, repo string) string {
	if repo == "" {
		return fix
	}
	return fix + teamLink + "/r/" + repo + teamSuffix
}

// HeldFix is what to do about held reason h, as Stuck now says it: for the
// Overview's banners about limits holding work back (#883).
func HeldFix(h HeldReason, now time.Time) string { return heldFix(h, now) }

// heldFixPaused is heldFix knowing the repository's pause (Facts.Paused):
// a paused hold's fix says which pause to resume, or to wait when the
// pause can't be read yet.
func heldFixPaused(h HeldReason, now time.Time, paused string) string {
	if h.Code == heldPaused {
		return cmp.Or(resumeFix(paused), pauseLoadingFix)
	}
	return heldFix(h, now)
}

// heldFix is what to do about held reason h, by its code (never by its
// words, which the dispatcher may change), naming its pull request and
// task, and when it ends by itself, when known (now: to leave out today's
// date). Every dispatch hold code has its own fix; only reasons without a
// code reach the last line.
func heldFix(h HeldReason, now time.Time) string {
	pr, task := cmp.Or(h.PR, "that pull request"), "that task"
	if issueRef(h.Task) {
		task = h.Task
	}
	switch h.Code {
	case heldBudget:
		if h.Until.After(now) {
			return "Raise “Agent starts a day” on Agents › How much, or wait until " + wording.ResetAt(h.Until, now) + "."
		}
		return "Raise “Agent starts a day” on Agents › How much, or wait until the oldest start is a day old."
	case heldHourlyLimit:
		return "Nothing to do: Mergepace starts agents again within the hour."
	case heldReviewParallel:
		return "Wait for a reviewer to finish, or raise “How many at once?” under Reviewers on the Agents page."
	case heldMostAgents:
		return "To allow more, an admin raises “Agents at once” on the Agents page."
	case heldFixMainStalled:
		return "Fix " + pr + " yourself, or close it: while it is open Mergepace starts no other fixer for main. Once it is closed, a new fixer is started."
	case heldFixMainRefused:
		return "Close " + pr + ", or move its change to the branch the fix-main task names: while main is broken, only that task's pull request may merge. Mergepace starts a fixer for main meanwhile."
	case heldOpenQuestion:
		return "Answer the question on " + task + " and remove the label: a builder is started at the next run."
	case heldSilentFixer:
		return "If its CI stopped before any test ran, run it again on its Checks tab first. Otherwise check the builder connection on the Agents page, then fix " + cmp.Or(h.PR, "the pull request") + " yourself, or ask for changes again."
	case heldChangesNotFixed:
		return "Read the review and the builders' comments on " + cmp.Or(h.PR, "the pull request") + ". Then fix it yourself, or ask for changes again."
	case heldStartApproved:
		// The hold doesn't say how many reviewer agents the rule needs:
		// Find gives startsCountAsOneFix when its pull request's rule
		// needs 2 or more (#1778).
		return StartApprovedFixFor(h.AuthorPerson)
	case heldApprovedNoLine:
		return approvedNoLineFix(h.PR)
	case heldReviewStands:
		return reviewStandsFix(h.PR)
	case heldReviewNotCounted:
		return reviewNotCountedFix(h.PR)
	case heldNoChanges:
		return NoChangesFix
	case heldWaitsForMain:
		return waitsForMainFix(h.PR)
	case heldWaitsForTask:
		return waitsForTaskFix(h.PR)
	case heldPersonPushes:
		return personPushesFix(h.PR)
	case heldForPerson:
		return forPersonFix(h.PR)
	case heldNotOwned:
		return notOwnedFix(h.PR)
	case heldSendBackRounds:
		return sendBackRoundsFix(h.PR)
	case heldReviewRounds:
		return reviewRoundsFix(h.PR, h.Task)
	case heldChangesAnswered:
		return "It waits for a second review of the same commit: review " + cmp.Or(h.PR, "the pull request") + " yourself, or wait for a reviewer."
	case heldWatchOnly:
		return "Mergepace only watches here. An admin changes that on Merging, under “Who merges”."
	case heldPaused:
		// Which pause it is isn't in the hold: HeldFixPaused knows it.
		return ResumeFix
	case heldMainBroken:
		return MainBrokenFix
	case heldNoLauncher:
		return startBlockedFix(h.Role)
	case heldCINotStarted:
		return fixes[CINotStarted]
	case heldBudgetNear:
		return "Nothing to do yet. If agents will need more starts today, raise “Agent starts a day” on Agents › How much."
	case heldWatchdog:
		return "Mergepace already tried to fix this by itself. Open the pull request or task the line names and fix it yourself, or check the Agents page for why no agent is started."
	case heldNoReason:
		return "This is a bug in Mergepace. Start an agent yourself from the Agents page, and report it."
	case heldFactsUnread:
		return "Nothing to do: Mergepace reads the repository again at the next run. If this stays, check that its connection to the code host works on the Setup page."
	case heldFilesHeld:
		if by := filesHeldBy(h.Why); by != "" {
			if !strings.HasPrefix(by, "PR #") {
				// An agent's claim: it can't be merged or reviewed (#4245).
				return "Nothing to do: a builder starts for " + cmp.Or(h.PR, "that pull request") + " once " + by + " gives its claim back or opens its pull request."
			}
			return "Nothing to do: a builder starts for " + cmp.Or(h.PR, "that pull request") + " once " + by + " is merged or closed. Review or merge it to free its files sooner."
		}
		return "Nothing to do: a builder starts for " + cmp.Or(h.PR, "that pull request") + " once the pull request or agent that holds its files is done."
	case heldAgentWorking:
		return "Nothing to do: Mergepace starts the next agent once the one at work gives its claim back or calls in. If it stays quiet for long, check the Agents page."
	case heldDailyLimit:
		return "Nothing to do: Mergepace starts it again once earlier starts are a day old."
	case heldWaiting:
		return "Nothing to do: Mergepace starts it by itself once what the line names is done."
	case heldNeedsPerson:
		// It doesn't end by itself: only a person releases the task (#4393).
		return "Allow " + task + " on the repository's Today page, or correct its Paths line if Today says it can't be read: a builder is started for " + pr + " at the next run."
	case heldFilesUnread:
		return "Nothing to do: Mergepace reads which files are held again at the next run. If this stays, check that its connection to the code host works on the Setup page."
	case heldRunnerWait:
		return "Nothing to do: Mergepace starts more work once CI jobs stop waiting for a runner. If this stays, add runners for CI."
	case heldMergeLimit:
		return "Nothing to do: more agents would only wait to merge. Merge the open pull requests that are ready, and Mergepace starts more work."
	case heldQuietHours:
		return "Nothing to do: Mergepace starts agents again when quiet hours end. To change them, an admin opens the Agents page."
	case heldPlanLimit:
		return "Wait for the plan's limit to reset: Mergepace starts agents again by itself then. To start sooner, an admin looks at the Agents page."
	case heldUsageBudget:
		return "Wait until the usage budget has room: Mergepace starts the work by itself then. To start sooner, an admin raises the usage budget on the Agents page."
	case heldUsagePace:
		return "Nothing to do: Mergepace spreads new work over the period so a budget lasts; it starts this work by itself soon."
	case heldOrgMergeCap:
		if h.Until.After(now) {
			return "Nothing to do: merges, reviews and fixes go on, and new work starts at the Low pace until the new month at " + wording.ResetAt(h.Until, now) + ". To go faster sooner, change the workspace's plan."
		}
		return "Nothing to do: merges, reviews and fixes go on, and new work starts again by itself once Mergepace can count this month's merges. If this stays, ask whoever runs this server."
	case heldCodeHostLimit:
		if h.Until.After(now) {
			return "Wait for the reset at " + wording.ResetAt(h.Until, now) + ": Mergepace starts agents again by itself then."
		}
		return "Wait for the code host's limit to reset: Mergepace starts agents again by itself then."
	}
	return "Open Agents, then Connections, to see why it didn't start."
}

// issueRef reports whether task is an issue's ref ("#12"): a held task
// can also be a branch name, which a fix doesn't name.
func issueRef(task string) bool {
	n, ok := strings.CutPrefix(task, "#")
	if !ok || n == "" {
		return false
	}
	for _, r := range n {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// groupPaused makes one item of everything in out that waits only for f's
// pause, where the first of them stood: 14 approved pull requests in a
// paused repository are one thing to do. Those are the items whose whole fix
// is to resume; one with another way out ("Or fix it yourself") keeps its own.
func groupPaused(out []Item, f Facts, ago func(time.Time) string) []Item {
	resume := resumeFix(f.Paused)
	first, oldest, newWork := -1, time.Time{}, false
	var pulls, kept []Item
	for _, it := range out {
		if resume == "" || it.Fix != resume {
			kept = append(kept, it)
			continue
		}
		if first < 0 {
			first = len(kept)
		}
		if oldest.IsZero() || it.Since.Before(oldest) {
			oldest = it.Since
		}
		if strings.HasPrefix(it.Ref, "PR #") {
			pulls = append(pulls, it)
		} else {
			newWork = true
		}
	}
	if first < 0 {
		return out
	}
	slices.SortStableFunc(pulls, func(a, b Item) int { return a.Since.Compare(b.Since) })
	g := Item{Kind: PausedWork, Ref: f.Repo, Since: oldest, Fix: resume}
	what := strings.TrimSuffix(pausedWords(f.Paused), ".")
	what = strings.ToUpper(what[:1]) + what[1:]
	if n := len(pulls); n > 0 {
		g.Why = fmt.Sprintf("%s, so %d %s, the oldest for %s.", what, n, wording.Plural(n, "pull request waits", "pull requests wait"), ago(pulls[0].Since))
		for _, p := range pulls {
			g.Refs = append(g.Refs, p.Ref)
		}
		if newWork {
			g.Why += " New work waits too."
		}
	} else {
		g.Why = what + ", so no agent starts new work."
	}
	return slices.Insert(kept, first, g)
}

// pausedWords says which pause p (PauseAll or PauseStarts) holds the
// starts, as the end of a sentence.
func pausedWords(p string) string {
	if p == PauseStarts {
		return "starting agents is paused."
	}
	return "everything is paused."
}

// startBlockedFix is what to do when no launcher can serve role.
func startBlockedFix(role string) string {
	if role == "" {
		return "Fix or add a connection on the Agents page."
	}
	if role == "triage" {
		// Triage starts go only to launchers with the triage role alone
		// (launch design, "Triage").
		return "Add a connection with only the triage role on Agents › Connections."
	}
	return fmt.Sprintf("Fix or add a connection for %ss on the Agents page.", role)
}

// tierOnly is in the why of a no_launcher hold that only the work's tier
// can't be served (dispatch's start: "the work needs a strong agent and
// no reviewer launcher of that tier or stronger is working"): reviewers of
// other tiers may still start, so it doesn't explain every head waiting
// for one. TestBlocksEveryReviewerReadsTheDispatcher keeps it in step.
const tierOnly = ": the work needs a "

// blocksEveryReviewer reports whether h holds back every reviewer: no
// launcher of the role (or none at all) can start one, whatever the tier.
func blocksEveryReviewer(h HeldReason) bool {
	return h.Code == heldNoLauncher && (h.Role == "" || h.Role == "reviewer") && !strings.Contains(h.Why, tierOnly)
}

// reviewWait is a head that waits for a reviewer agent, since when.
type reviewWait struct {
	number int
	since  time.Time
	rules  bool // for a rule the reviewer checks, not a merge rule
}

// waitRefs are the heads in waits as an item's Refs.
func waitRefs(waits []reviewWait) []string {
	var out []string
	for _, w := range waits {
		out = append(out, fmt.Sprintf("PR #%d", w.number))
	}
	return out
}

// noReviewerWhy is the start_blocked item's why when it stands for the
// heads in waits: how many, the longest wait and its pull request, then
// the hold's own why (which names the launchers). waits is sorted, the
// longest first.
func noReviewerWhy(waits []reviewWait, held string, ago func(time.Time) string) string {
	slices.SortStableFunc(waits, func(a, b reviewWait) int {
		return cmp.Or(a.since.Compare(b.since), cmp.Compare(a.number, b.number))
	})
	held = strings.TrimSpace(held)
	if r := []rune(held); len(r) > 0 {
		held = strings.ToLower(string(r[0])) + string(r[1:])
	}
	first := waits[0]
	if len(waits) == 1 {
		return fmt.Sprintf("PR #%d has waited %s for a review: %s", first.number, ago(first.since), held)
	}
	return fmt.Sprintf("%d pull requests wait for a review (oldest %s, PR #%d): %s", len(waits), ago(first.since), first.number, held)
}

// mergeFailedWhy says that Mergepace's merge of ref was refused, with the
// code host's answer.
func mergeFailedWhy(ref, answer, ago string) string {
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return fmt.Sprintf("%s could be merged %s ago; Mergepace tried to merge it and the code host refused.", ref, ago)
	}
	return fmt.Sprintf("%s could be merged %s ago; Mergepace tried to merge it and the code host answered: %s", ref, ago, answer)
}

// conflictFix is what to do about a merge conflict with base.
func conflictFix(base, paused string, starting bool) string {
	if paused != PauseNone {
		return fmt.Sprintf("No builder is started while %s: %s Or merge %s into its branch and fix the conflicts yourself.", strings.TrimSuffix(pausedWords(paused), "."), resumeFix(paused), base)
	}
	if starting {
		return fmt.Sprintf("Mergepace starts a builder to merge %s into its branch and fix the conflicts, one for each new commit. If none comes, check the repository's builder connections on the Agents page and “Agent starts a day” on Agents › How much, or fix it yourself.", base)
	}
	return fmt.Sprintf("Mergepace starts no agents for this repository, so no builder was started: add a builder connection on the Agents page, or merge %s into its branch and fix the conflicts yourself.", base)
}

// conflictLeftFix is what to do about a conflict whose one builder for the
// head, started ago before, left without a push: no other comes.
func conflictLeftFix(base, ago string) string {
	return fmt.Sprintf("The builder Mergepace started %s ago to fix it left without a push, and Mergepace starts one for each commit. No agent will be started for this commit: merge %s into the branch, or close the pull request so its task is handed out again.", ago, base)
}

// reviewNotStartedFix is what to do about a head no reviewer was started
// for or handed.
func reviewNotStartedFix(starting bool) string {
	if starting {
		return "Mergepace starts reviewers up to “How many at once?” under Reviewers on the Agents page (2 unless changed). If none starts, Today says why no agent starts. Check the reviewer connections on the Agents page, or start a reviewer yourself."
	}
	return "Mergepace starts no agents for this repository: add a reviewer connection on the Agents page, or start a reviewer yourself."
}

// failingWhy says that CI fails on ref, and since when nobody has been
// on it: since failing, or since tried, when a builder was started to fix
// it after that. With job (the failed job's name) and url (its page) it
// names the job; without one it says "a CI check", never "tests", since
// a failed check is often not a test (#328).
func failingWhy(ref, failing, tried, job, url string, planned bool) string {
	return whoseturn.GaveUp{Title: ref, Job: job, URL: url, Failing: failing, Tried: tried, NeverTried: tried == "", Planned: planned}.Words()
}

// failingFix is what to do about tests failing on a pull request nobody
// is fixing: tried is true when Mergepace already started a builder for
// its head (it starts one per head).
func failingFix(tried bool, paused string, starting bool) string {
	switch {
	case paused != PauseNone:
		return fmt.Sprintf("No builder is started while %s: %s Or fix it yourself.", strings.TrimSuffix(pausedWords(paused), "."), resumeFix(paused))
	case tried:
		return "Read the builder's comment on the pull request, then push a fix or close the pull request. If the failure isn't from this change, re-run the failed checks. Each new push gets a new builder."
	case starting:
		return "Mergepace starts a builder to fix it, one for each new commit. If none comes, Today says why no agent starts. Check the builder connections on the Agents page, or fix it yourself."
	}
	return "Mergepace starts no agents for this repository, so no builder was started: add a builder connection on the Agents page, or fix it yourself."
}

// checksFix is what to do about agent checks nobody reported on an approved
// pull request nobody is working on (#5607). Mergepace starts one builder
// for each head to run and report them, so the words cover a builder that
// left without a report as well as one not started yet.
func checksFix(paused string, starting bool) string {
	switch {
	case paused != PauseNone:
		return fmt.Sprintf("No builder is started while %s: %s Or run the tests yourself, then push a new commit.", strings.TrimSuffix(pausedWords(paused), "."), resumeFix(paused))
	case starting:
		return "Mergepace starts one builder for each commit to run the checks and report them. If none comes, Today says why no agent starts: check the builder connections on the Agents page. If it left without a report, push a new commit: each one gets a new builder."
	}
	return "Mergepace starts no agents for this repository, so no builder was started: add a builder connection on the Agents page, or run the tests yourself, then push a new commit."
}

// RunnerLostFix is the main_red item's fix when main failed only because
// its CI runner was lost; the run's link follows it.
const RunnerLostFix = "Re-run the run and check the runner:"

// NoRunnerFix is the ci_stopped item's fix when no job of a pull
// request's CI got a runner; the Checks link follows it when known.
// billingHint is the code host adapter's hosted-runner billing advice
// (Facts.BillingHint, e.g. "on X-hosted runners check Settings → Billing");
// empty keeps only the general part.
func NoRunnerFix(billingHint string) string {
	if billingHint == "" {
		return "Fix the runner or billing, then re-run the run."
	}
	return "Fix the runner or billing, then re-run the run: " + billingHint + "; on your own runner check that it is online."
}

// OtherAppFix is the ci_stopped item's fix when only checks from other
// apps that aren't required failed; the Checks link follows it when known.
const OtherAppFix = "A person must look: open the failed check from the pull request's Checks tab, then fix what it reports or run it again."

// otherAppPendingFix is the ci_stopped item's fix when only checks from
// other apps that aren't required still run, long after the head's own CI
// finished; the app's name fills it in, the Checks link follows it when
// known.
const otherAppPendingFix = "Open the pull request's Checks tab and run it again in %s, or remove it from the repository."

// CleanupFix is the ci_stopped item's fix when a pull request's CI failed
// only in a clean-up step; the Checks link follows it when known.
const CleanupFix = "Re-run the run and check the runner: its disk may be full."

// checksLink comes before the Checks page's address at the end of a
// ci_stopped item's fix, for API and MCP readers; the page links the row
// there instead (PageFix).
const checksLink = " Checks: "

// copyTaskFix starts the fix of an item with a task to copy (Item.Copy):
// API and MCP readers get the task after it, the page a Copy box.
const copyTaskFix = "Copy this task and give it to an agent: "

// PageFix is Fix as the Stuck now page shows it: a ci_stopped item's
// Checks address is left off, since its row already links there, and so
// are the Agents page's and the Rules page's addresses of an item that adds
// them (AgentsPage, RulesPage), which the page shows as links instead.
// An item with text to copy (Copy) keeps only the lead-in: the page shows
// the text in a box with a Copy button.
func (i Item) PageFix() string {
	if i.Copy != "" {
		return strings.TrimSuffix(copyTaskFix, " ")
	}
	if i.Kind == CIStopped {
		if fix, _, ok := strings.Cut(i.Fix, checksLink); ok {
			return fix
		}
	}
	fix, _, _ := i.splitLinks()
	return fix
}

// RulesPage is the Rules page address an item's fix ends with, for the
// page to link (#1778): only items that add one (withRules: a pull
// request waiting for reviewer agents Mergepace's own starts can't give,
// and that hold), never words that only look like it. Empty when none.
func (i Item) RulesPage() string {
	_, _, rules := i.splitLinks()
	return rules
}

// AgentsPage is the Agents page address an item's fix names, for the page
// to link (#2904): only a start_approved item for a pull request a person
// opened (withAgents). Empty when none.
func (i Item) AgentsPage() string {
	_, agents, _ := i.splitLinks()
	return agents
}

// splitLinks splits an item's fix into the words and the Agents page and
// Rules page addresses added after them, for the kinds that add them.
func (i Item) splitLinks() (fix, agents, rules string) {
	if i.Kind != ReviewWaiting && i.Kind != Held && i.Kind != ChangesNotFixed {
		return i.Fix, "", ""
	}
	fix = i.Fix
	// "/rules" is where items saved before the Merging page lead.
	for _, suffix := range []string{"/merging", "/rules"} {
		if f, page, ok := cutLink(fix, rulesLink, suffix); ok {
			fix, rules = f, page
			break
		}
	}
	for _, m := range [...][2]string{{teamLink, teamSuffix}, {oldTeamLink, teamSuffix}, {oldTeamLink, "/team#how-agents-start"}, {oldAgentsLink, "/agents"}} {
		if f, page, ok := cutLink(fix, m[0], m[1]); ok {
			fix, agents = f, page
			break
		}
	}
	return fix, agents, rules
}

// cutLink splits off the address after the last marker in fix, when it is
// a repository page ending in suffix with no spaces in it.
func cutLink(fix, marker, suffix string) (words, page string, ok bool) {
	n := strings.LastIndex(fix, marker)
	if n < 0 {
		return fix, "", false
	}
	page = fix[n+len(marker):]
	if !strings.HasPrefix(page, "/r/") || !strings.HasSuffix(page, suffix) || strings.ContainsAny(page, " \t\n") {
		return fix, "", false
	}
	return fix[:n], page, true
}

// changesHolds are the hold codes that say what a pull request's requested
// changes wait for when it isn't a builder, the one that wins first: a
// reviewer Mergepace started approved it (another start counts as the same
// reviewer), approved without the Approve line, a person's review stands,
// or the builder answered.
var changesHolds = []string{heldPersonPushes, heldForPerson, heldStartApproved, heldApprovedNoLine, heldReviewStands, heldChangesAnswered}

// waitsForMainFix is what a person does about pull request pr (e.g. "#12")
// whose failing tests all fail on main too (dispatch.HeldWaitsForMain,
// #4738): nothing, as main's fix is what it waits for.
func waitsForMainFix(pr string) string {
	pr = cmp.Or(pr, "the pull request")
	return "Nothing to do for " + pr + ": once main is fixed, a builder is started for " + pr + " if its tests still fail."
}

// personPushesFix is what a person does about pull request pr (e.g. "#12")
// whose requested changes are in files agents never edit
// (dispatch.HeldPersonPushes, #6137): push the change themselves, as no
// builder is started for it.
func personPushesFix(pr string) string {
	return "Push the requested changes to " + cmp.Or(pr, "the pull request") + " yourself, or ask for them again if they are no longer needed: agents never edit agent rules, .mergepace.yml or CI files, so no builder is started."
}

// forPersonFix is what a person does about pull request pr (e.g. "#12")
// whose task says "For: a person" and that needs a fix (dispatch.HeldForPerson,
// #1986): fix it themselves, as no builder is started for it.
func forPersonFix(pr string) string {
	return "Fix " + cmp.Or(pr, "the pull request") + " yourself: its task says a person does it, so no builder is started. Take the line \"For: a person\" out of the task and a builder is started as usual."
}

// notOwnedFix is what a person does about pull request pr (e.g. "#12")
// that no builder may own: Mergepace's app opened it with no hand-off on
// record, or another bot did (dispatch.HeldNotOwned, #228, #927). No
// builder is started for it.
func notOwnedFix(pr string) string {
	return "Push the fix to " + cmp.Or(pr, "the pull request") + " yourself, or close it (and hand its task out again, if it was a hand-off): no builder is started for it."
}

// NoChangesFix is what a person does about a pull request whose head
// changes no files (dispatch.HeldNoChanges, #1135).
const NoChangesFix = "Close this pull request: its work is already on main, or push again if it should add something."

// reviewNotCountedFix is what a person does about pull request pr (e.g.
// "#12") once reviewers ended on its head without a verdict that counts
// (dispatch.HeldReviewNotCounted, #3077).
func reviewNotCountedFix(pr string) string {
	return "Open " + cmp.Or(pr, "the pull request") + " and read what the reviewers said. Check that their accounts have write access and that their approvals aren't refused (the Agents page), then review it yourself, or push a change: a new commit gets a new review."
}

// sendBackRoundsFix is what a person does about pull request pr (e.g.
// "#12") once its builders were sent back for a failing principle "Most
// review rounds" times (dispatch.HeldSendBackRounds, #3471): no builder is
// started for it again, so it never says to start one.
func sendBackRoundsFix(pr string) string {
	return "Look at it: open " + cmp.Or(pr, "the pull request") + " and its merge rules check, then fix it yourself or close it. A new commit that passes can merge."
}

// reviewRoundsFix is what a person does about task (e.g. "#40") once its
// pull requests got "Most review rounds" requests for changes, the last on
// pull request pr (dispatch.HeldReviewRounds, #316): it is set aside, so
// no agent works on it until a person decides.
func reviewRoundsFix(pr, task string) string {
	return "Read the reviews on " + cmp.Or(pr, "the pull request") + ". Then fix it yourself, split " + cmp.Or(task, "the task") + " into smaller tasks, or hand it out again (Hand it out again on the task, by a person with write access) so agents try once more."
}

// changesNotFixedWhy is the changes_not_fixed item's text for a head with
// no other hold: while paused, it says no builder is started.
func changesNotFixedWhy(ref, ago, paused string) string {
	why := fmt.Sprintf("Changes were asked on %s %s ago, and nothing has been pushed since.", ref, ago)
	if paused != PauseNone {
		why += " No builder is started while " + pausedWords(paused)
	}
	return why
}

// changesNotFixedFix is its fix: "" (the default, start a builder) unless
// paused, then Resume or fix it yourself, as failingFix does.
func changesNotFixedFix(paused string) string {
	if paused == PauseNone {
		return ""
	}
	return fmt.Sprintf("%s Or fix it yourself.", resumeFix(paused))
}

// What to do, per kind.
var fixes = map[string]string{
	ReviewWaiting:    "Start the reviewer, or check it's running.",
	ChangesNotFixed:  "Start a builder; it fixes requested changes first.",
	ChangesUnchecked: "Nothing to do: Mergepace checks again at its next run. Or look at the request yourself.",
	ClaimQuiet:       "The agent may have stopped; the task goes back on the list by itself when its time runs out, and another agent can take it.",
	NoAgent:          "Check that your builders are scheduled or that Mergepace can start them.",
	WaitingDone:      "Add the task label: it was left off when the issue was written.",
	MainRed:          "Fix main first: until its tests pass, merges wait for the fix. Agents keep working.",
	NoMerges:         "Look at the other items under Needs you: nothing merges until they are done.",
	CINotStarted:     "Check why the jobs don't start: no runner has their labels, the branch is on an older workflow, or Actions minutes ran out. Steps: /docs/ci-not-starting on your Mergepace server. Or run CI elsewhere.",
	ChecksMissing:    "Ask the agent that pushed it to run the checks and report them, or push a new commit.",
	MergeFailed:      "Fix what the code host's answer says (branch protection, conflicts, the app's permissions), or merge it yourself. Mergepace tries again every 10 minutes.",
}

// trainFix is what to do about a group being tested together that runs too long: never to
// merge one of its pull requests by hand, which moves the base branch under
// the train, so its tests count for nothing.
func trainFix(branch string) string {
	return "Look at the tests on " + branch + " and run them again if they stopped. Don't merge the pull request by hand: the group's tests would start over."
}

// fixFor is kind's usual fix, with the code host's name (Facts.Host) in the
// lines that name it.
func fixFor(kind, host string) string {
	switch kind {
	case ApprovedNotMerged:
		app := "the code host's app"
		if host != "" {
			app = "the " + host + " App"
		}
		return "Merge it, or tell the reviewer to merge after approving. If the agent's own tool refused the merge command, check on Merging, under “Who merges”, that Mergepace merges, and that " + app + " has Contents and Pull requests: Read and write, or merge it yourself."
	case CIStopped:
		return stoppedFix(host, false, false)
	}
	return fixes[kind]
}

// CIRerunWindow is how long after CI stopped Stuck still says Mergepace runs
// it again. The re-run is asked the moment the code host says the run
// stopped, so past this window (longer than CIStoppedAfter, when the item
// first shows, and a late webhook) no re-run is coming: the run stopped
// before the setting was on, or the saved "re-ran" fact is gone after a
// restart. Then a person runs it.
const CIRerunWindow = time.Hour

// rerunPromised is true while Mergepace can still re-run a stopped run
// itself: the setting is on, the re-run isn't done, and the run stopped
// less than CIRerunWindow before now. Derived from saved facts, nothing new.
func rerunPromised(rerunOn, rerunDone bool, since, now time.Time) bool {
	return rerunOn && !rerunDone && now.Sub(since) < CIRerunWindow
}

// stoppedFix is the fix for a stopped CI run. With ci.rerun_stopped_on_pulls
// on and the run not re-run yet (promised), Mergepace does it once; otherwise a person
// re-runs it, and the line says where to turn the setting on.
func stoppedFix(host string, promised bool, rerunOn bool) string {
	if promised {
		return "Mergepace runs it again once. If it stops again, open the pull request's Checks tab and re-run it, or approve the run if " + hostWords(host) + " is waiting for you."
	}
	fix := "Run it again: open the pull request's Checks tab and re-run the stopped checks, or approve the run if " + hostWords(host) + " is waiting for you."
	if !rerunOn {
		fix += " To have Mergepace run them again once by itself, an admin adds this to .mergepace.yml: `rerun_stopped_on_pulls: true` under `ci:`."
	}
	return fix
}

// setupFailedWhy is the ci_stopped item's line for pull request ref whose
// CI stopped in the setup step step, ago ago, before any test ran (#816).
func setupFailedWhy(ref, step, ago string, promised bool) string {
	return fmt.Sprintf("The tests never ran on %s: CI stopped in the setup step “%s” %s ago, so there is no code to fix and no builder is started for it. %s", ref, step, ago, stoppedNext(promised))
}

// stoppedNext is the item's own sentence about what happens next.
func stoppedNext(promised bool) string {
	if promised {
		return "Mergepace runs it again once."
	}
	return "Run it again."
}

// CIHold says whether items' ci_not_started item holds new work at now:
// it does for CIHoldFor after start, when the hold began (the item's Since
// the first time it held, kept by the caller; zero means the item's own
// Since). The item's Since moves when the oldest waiting head changes, so
// the hold is measured from start, not from it. lapsed is true once that
// time is over and the item still shows: work goes on, and the Setup page
// lists it. The item is the ci_not_started one (zero when there is none).
func CIHold(items []Item, start, now time.Time) (it Item, holds, lapsed bool) {
	for _, i := range items {
		if i.Kind != CINotStarted {
			continue
		}
		from := start
		if from.IsZero() || i.Since.Before(from) {
			from = i.Since
		}
		if now.Sub(from) < CIHoldFor {
			return i, true, false
		}
		return i, false, true
	}
	return Item{}, false, false
}

// CIHoldWhy is the held reason for a ci_not_started item that holds new
// work.
func CIHoldWhy(it Item) string {
	return it.Why + " No new work starts until CI starts again or someone presses “CI is fixed” (at most 6 h); fixing and reviewing go on."
}

// noReviewerHere is why no reviewer comes where nothing starts one
// (Facts.NoReviewer), and NoReviewerFix what to do about it:
// NoReviewerRulesFix where only rules the reviewer checks ask for one.
const (
	noReviewerHere     = "No connection here starts reviewers."
	NoReviewerFix      = "Add an agent that reviews on the Agents page, or start a reviewer yourself. Or pick Balanced or Fast on the Merging page, so fewer changes need one."
	NoReviewerRulesFix = "A rule here needs a reviewer's answer. Add an agent that reviews on the Agents page, or start a reviewer yourself. Or open the rule on the Knowledge page and pick Only warn."
)

// noReviewerFix is what to do about waits, the heads no reviewer comes for.
func noReviewerFix(waits []reviewWait) string {
	if slices.ContainsFunc(waits, func(w reviewWait) bool { return !w.rules }) {
		return NoReviewerFix
	}
	return NoReviewerRulesFix
}
