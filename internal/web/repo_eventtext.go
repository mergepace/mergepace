// This file holds the wording of events for the activity lists.

package web

import (
	"cmp"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/hostlinks"
	landlabel "github.com/mergepace/mergepace/internal/landing"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// givenBackText is a claim_expired event in words (#275): nobody renewed
// the claim, so its task was given back with no news from its agent: "#15
// was given back at 17:10 UTC (no news from laptop-1)". The Agents page's
// detail line says the same.
func givenBackText(e events.Event, now time.Time) string {
	who := "its agent"
	if e.Agent != "" {
		who = whoText(e.Agent)
	}
	at := ""
	if !e.At.IsZero() {
		at = " at " + pastClock(e.At, now)
	}
	return e.Task + " was given back" + at + " (no news from " + who + ")"
}

// pastClock is past time t for a page read at now: "17:10 UTC" when it is
// on now's day (UTC), as the page's script reads it (pastBefore);
// otherwise, or with no now, in full
// (whenText). Pages show both in the viewer's time zone (localTimes).
func pastClock(t, now time.Time) string {
	if !now.IsZero() && t.UTC().Format(time.DateOnly) == now.UTC().Format(time.DateOnly) && t.Sub(now) < pastGrace {
		return t.UTC().Format("15:04") + " UTC"
	}
	return whenText(t)
}

// pullURL is pull request n's page on repo's own code host (changeLinks).
func pullURL(l changeLinks, repo string, n int) string { return l.Pull(repo, n) }

// issueURL is an issue's page on repo's own code host (next to pullURL, so
// the host's addresses are made in one place).
func issueURL(l changeLinks, repo string, n int) string { return l.Issue(repo, n) }

// eventText says what an event means, in words, with its times in full
// (eventTextAt with no now).
func eventText(e events.Event) string { return eventTextAt(e, time.Time{}) }

// eventTextAt says what an event means, in words, for a page read at now:
// a time on now's day reads as a clock alone (pastClock).
func eventTextAt(e events.Event, now time.Time) string {
	pr := fmt.Sprintf("#%d", e.PR)
	who := "An agent"
	switch e.Agent {
	case "":
	case launcherBy:
		// No person is known: only the server's own key may do it.
		who = "Someone using the server's own access key"
	default:
		who = whoText(e.Agent)
	}
	if shown := claimShown(e); shown != "" {
		who = shown
	}
	task := taskText(e.Task)
	switch e.Kind {
	case events.ClaimGranted:
		// "from octo/b1", then "; branch …" on a fix-main claim
		// (route.Router.FixMainDetail), or just "branch …". The branch
		// is in the hover (eventHover), not in the sentence.
		_, rest := route.FixBranchIn(e.Detail)
		if from, ok := strings.CutPrefix(rest, "from "); ok {
			return who + " took " + task + ", taken over from " + whoText(from)
		}
		return who + " took " + task
	case events.ClaimReleased:
		if e.Detail == "takeover" {
			return who + "'s work on " + task + " was taken over"
		}
		if e.Detail == route.SilentStartKind {
			return who + "'s work on " + task + " was given back: its run stopped calling Mergepace after pushing its pull request"
		}
		if e.Detail == route.StalledReason || e.Detail == route.ComputerQuietReason {
			return who + "'s work on " + task + " was given back: " + e.Detail
		}
		if why, ok := strings.CutPrefix(e.Detail, route.GiveBackWhyPrefix); ok {
			return who + " gave back " + task + ": " + why
		}
		return who + " gave back " + task
	case events.ClaimPathsAdded:
		// The files the agent added to its claim (add_files, #2749): the
		// first few, then how many more.
		files := e.Paths.List()
		if e.Paths == events.AllPaths || len(files) == 0 {
			return who + " added files to " + task
		}
		const shown = 5
		text := strings.Join(files[:min(len(files), shown)], ", ")
		if more := len(files) - shown; more > 0 {
			text += fmt.Sprintf(" and %d more", more)
		}
		return who + " added files to " + task + ": " + text
	case events.ClaimDone:
		return who + " finished " + task
	case events.TaskClosed:
		// "no_docs_needed: <why>" (route.CloseDocsTask).
		if why, ok := strings.CutPrefix(e.Detail, route.NoDocsNeeded+":"); ok {
			if why = strings.TrimSpace(why); why != "" {
				return who + " closed " + task + ": no docs needed (" + why + ")"
			}
			return who + " closed " + task + ": no docs needed"
		}
		return who + " closed " + task
	case events.TaskAccepted:
		// A person pressed Accept on a task held as edited after it was
		// labelled (why.go): Agent is their login.
		return who + " accepted " + task + " after it was edited"
	case events.ClaimExpired:
		return givenBackText(e, now)
	case events.HandoffPROpened:
		// Mergepace's own App opened the pull request for a builder's
		// pushed branch (#6510).
		return "Mergepace opened pull request " + pr + " for " + task + " from the builder's pushed branch"
	case events.PROpened:
		if e.Agent == "" {
			return "Pull request " + pr + " opened"
		}
		return who + " opened pull request " + pr
	case events.PRReopened:
		return "Pull request " + pr + " reopened"
	case events.PRMerged:
		return "Pull request " + pr + " merged"
	case events.MergeRecorded:
		return mergeRecordedText(pr, e)
	case events.RiskyMerged:
		return "Pull request " + pr + " touched risky files: the security reviewer may look at it"
	case events.MergeUndone:
		// A person pressed "Undo this merge" (undomerge.go): Agent is
		// their login, "" without sign-in; Detail is the revert's number.
		by := "Someone"
		if e.Agent != "" {
			by = whoText(e.Agent)
		}
		return by + " undid " + pr + ": #" + e.Detail + " reverts it"
	case events.ReferenceMoved:
		// Detail is already a sentence (events.ReferenceMovedDetail); the
		// pusher's login, when known, is the Agent.
		if e.Agent == "" {
			return e.Detail
		}
		return strings.TrimSuffix(e.Detail, ".") + " by " + whoText(e.Agent) + "."
	case events.AutoReverted:
		// Mergepace undid a merge that broke main by itself
		// (autorevert.go): Detail is the revert's number.
		return "Mergepace undid " + pr + ": it broke main. #" + e.Detail + " reverts it"
	case events.AutoRevertSkipped:
		// Detail is why, in Mergepace's own words (autorevert.go); PR is 0
		// when the merge that broke main isn't known.
		if e.PR <= 0 {
			return "Mergepace didn't undo the merge that broke main: " + e.Detail
		}
		return "Mergepace didn't undo " + pr + ": " + e.Detail
	case events.PRClosed:
		return "Pull request " + pr + " closed without merging"
	case events.PRPushed:
		return pr + ": pushed " + short(e.Detail)
	case events.Review:
		verdict, head, _ := strings.Cut(e.Detail, " ")
		if verdict == "changes_asked" {
			return pr + ": " + who + " asked for changes on " + short(head)
		}
		return pr + ": " + who + " approved " + short(head)
	case events.TestsCancelled:
		name, minutes := e.Detail, "0"
		if i := strings.LastIndexByte(e.Detail, ' '); i >= 0 {
			name, minutes = e.Detail[:i], e.Detail[i+1:]
		}
		return pr + ": tests " + name + " stopped after " + minutes + " min"
	case events.CIPassed:
		return "Tests passed on " + pr + " (" + e.Detail + ")"
	case events.CIFailed:
		return "Tests failed on " + pr + " (" + e.Detail + ")"
	case events.MainRed:
		if e.PR != 0 {
			return "The tests on main started failing after " + pr + " merged (commit " + e.Detail + ")"
		}
		return "The tests on main started failing (commit " + e.Detail + ")"
	case events.Flaky:
		commit, job, tests := events.ParseFlaky(e.Detail)
		what := "The CI job " + job
		if len(tests) > 0 {
			what = "The test " + strings.Join(tests, ", ")
		}
		return what + " failed and then passed on the same commit " + commit
	case events.MainGreen:
		return "Tests pass on main again. Merging starts again."
	case events.MergeFalseRed:
		return "Merging started again: main's failure passed when it was run again."
	case events.MergeFailed:
		head, rest, _ := strings.Cut(e.Detail, " ")
		_, answer, _ := strings.Cut(rest, " ")
		return "Mergepace couldn't merge " + pr + " at " + short(head) + ": " + answer
	case events.PRLandLabel:
		c, label := landlabel.Read(e)
		who := cmp.Or(c.By, "Someone")
		if !c.Added {
			return who + " took the label " + label + " off " + pr + ": Mergepace no longer merges it for the label"
		}
		return who + " put the label " + label + " on " + pr + ": Mergepace merges it once your merge rules allow it, if " + who + " has write access or is a listed agent"
	case events.BranchUpdated:
		return "Mergepace merged the base branch into " + pr + " (it was at " + short(e.Detail) + ")"
	case events.PRRerunAfterMain:
		return "Ran " + pr + "'s tests again: they failed while main was broken"
	case events.PRFlakyRerun:
		head, test := events.ParseFlakyRerun(e.Detail)
		what := "a flaky test"
		if test != "" {
			what = "a flaky test (" + test + ")"
		}
		return "Ran " + pr + "'s failed jobs again once on " + short(head) + ": its builder reported " + what
	case events.BuilderAsked:
		return who + " asked for a builder on " + pr + " now"
	case events.CIFixed:
		if e.Agent != "" {
			return who + " said CI is fixed: new work starts again"
		}
		return "Someone said CI is fixed: new work starts again"
	case events.CIHoldStarted:
		return "CI hasn't started: new work is on hold for up to 6 h; fixing and reviewing go on"
	case events.CIHoldEnded:
		return "CI still hasn't started after 6 h: new work goes on, and Setup lists it"
	case events.CIHoldCleared:
		return "CI started again: the hold on new work is over"
	case events.MergeCheck:
		return pr + map[string]string{"success": " is ready to merge", "failure": " can't merge yet", "in_progress": " waits before it can merge"}[e.Detail]
	case events.Approved:
		return who + " approved " + pr + " at " + short(e.Detail)
	case events.KindApproved:
		head, kind, _ := strings.Cut(e.Detail, " ")
		return who + " approved " + pr + " at " + short(head) + " for the " + kind + " review"
	case events.ReviewHandedOut:
		if e.Agent == "" {
			return "A reviewer agent was started for " + pr
		}
		return who + " started reading " + pr
	case events.FixerStarted:
		return "A fixer was started for " + pr
	case events.FixerEnded:
		return "The fixer for " + pr + " stopped without a change"
	case events.ReviewHandoutEnded:
		head, rest, _ := strings.Cut(e.Detail, " ")
		_, why, _ := strings.Cut(rest, " ")
		run := "A reviewer"
		if e.Agent != "" {
			run = who
		}
		on := "its pull requests"
		if e.PR > 0 && head != "-" {
			on = pr + " at " + short(head)
		}
		if why == dispatch.EndNotStarted {
			return "The reviewer for " + on + " didn't start, so another one can be"
		}
		return run + " stopped: " + on + " can go to another reviewer"
	case events.MainFixed:
		if e.Agent != "" {
			return "The tests on main pass again, fixed by " + who
		}
		return "The tests on main pass again"
	case events.ServerVersionChanged:
		return "Mergepace was updated (version " + e.Detail + ")"
	case events.LauncherAdded:
		a, rest := launcherWords(e.Detail)
		if t, ok := setUpAgainText(who, a, rest); ok {
			return t
		}
		return who + " added " + a + rest
	case events.LauncherRemoved:
		a, rest := launcherWords(e.Detail)
		return who + " removed " + a + rest
	case events.LauncherPaused:
		a, rest := launcherWords(e.Detail)
		return who + " paused " + a + rest
	case events.LauncherResumed:
		a, rest := launcherWords(e.Detail)
		return who + " resumed " + a + rest
	case events.LauncherTested:
		a, rest := launcherWords(e.Detail)
		return who + " tested " + a + rest
	case events.LauncherBroken:
		a, rest := launcherWords(e.Detail)
		return upperFirst(a) + " stopped working" + rest
	case events.LauncherFixed:
		a, rest := launcherWords(e.Detail)
		return upperFirst(strings.Replace(a, "a ", "the ", 1)) + " works again" + rest
	case events.UsageReportIgnored:
		return who + " ignored a usage report: " + e.Detail
	case events.LauncherTierChanged:
		a, rest := launcherWords(e.Detail)
		return who + " changed the size of tasks for " + a + rest
	case events.LauncherRolesChanged:
		a, rest := launcherWords(e.Detail)
		if c := rolesChangeOf(e); c.WasRoles != "" {
			line := who + " changed the roles of " + a + " (was " + c.WasRoles + ")"
			switch {
			case c.Counts != "":
				line += ", so " + c.Counts + " now count"
			case c.Looser:
				line += ", so reviewer approvals may now count"
			}
			return line
		}
		return who + " changed the roles of " + a + rest
	case events.LauncherRunsAsChanged:
		a, rest := launcherWords(e.Detail)
		if to, ok := strings.CutPrefix(rest, ": now runs as "); ok && to != "" {
			return who + " set " + a + " to run as " + to
		}
		return who + " set the account " + a + " runs as" + rest
	case events.LauncherSecretReplaced:
		a, rest := launcherWords(e.Detail)
		return who + " replaced the token of " + a + rest
	case events.LauncherAddressChanged:
		c := addressChangeOf(e)
		a, _ := launcherWords(e.Detail)
		if c.Change == "changed" {
			return who + " changed the address of " + a
		}
		return who + " changed the address of " + a + ": " + c.Change
	case events.LauncherRebound:
		a, rest := launcherWords(e.Detail)
		return who + " moved " + a + " from the replaced repository to this one" + rest
	case events.LauncherRunsAsSeen:
		return who + " looked at the connections that were set to run as them"
	case events.LaunchBudgetChanged:
		return who + " changed the daily start budget: " + e.Detail
	case events.LaunchPaused:
		return who + " paused all starts"
	case events.LaunchResumed:
		return who + " resumed starts"
	case eventPaused:
		return who + " paused everything" + pauseUntilText(e.Detail)
	case eventPauseUntil:
		return who + " changed the pause: now" + pauseUntilText(e.Detail)
	case eventResumed:
		if e.Agent == "" {
			return "Everything resumed by itself: the pause's time came"
		}
		return who + " resumed everything"
	case events.AgentPaused, events.AgentResumed:
		return agentPauseText(e)
	case events.AgentAccepted:
		if e.Agent == "" {
			who = "Someone"
		}
		name, n := events.ParseAgentAccepted(e.Detail)
		if n > 0 {
			return who + " accepted " + strconv.Itoa(n) + " agents"
		}
		return who + " accepted agent " + name
	case events.RunStopped:
		return who + " stopped a run: " + e.Detail
	case events.ModeChanged:
		from, to, _ := strings.Cut(e.Detail, " ")
		if e.Agent == newRepoBy {
			return "Mergepace started in " + settings.ModeName(to) + ", as every new repository does"
		}
		return who + " changed what Mergepace does from " + settings.ModeName(from) + " to " + settings.ModeName(to)
	case events.SettingChanged:
		_, change := events.ParseSettingChanged(e.Detail)
		if e.Agent == "" {
			who = "Someone"
		}
		return who + " changed " + change
	case events.ProposalApplied, events.ProposalSkipped:
		_, title := events.ParseProposal(e.Detail)
		if e.Agent == "" {
			who = "Someone"
		}
		if e.Kind == events.ProposalSkipped {
			return who + " skipped the proposal “" + title + "”: not proposed again for 30 days"
		}
		return who + " applied the proposal “" + title + "”"
	case events.ProposalAgreed:
		_, title := events.ParseProposal(e.Detail)
		return "Nobody answered the split “" + title + "” within 24 hours, so Mergepace agreed it: the planner splits the task next"
	case events.ProposalDropped:
		_, title := events.ParseProposal(e.Detail)
		if e.Agent == "" {
			who = "Someone"
		}
		return who + " handed the task out again, so the split “" + title + "” was dropped"
	case events.SecurityFinding:
		// Detail is the severity only (#5351); the finding's words are
		// sealed and never in an event.
		if store.ValidSecurityFindingSeverity(e.Detail) {
			return "A security reviewer run sent a " + e.Detail + " security finding: Mergepace keeps it sealed, for admins only"
		}
		return "A security reviewer run sent a security finding: Mergepace keeps it sealed, for admins only"
	case events.TriageAsked:
		// Task is the issue's ref only: the issue's words are outside text
		// and never in an event.
		return "Someone without write access opened " + e.Task + ": the triage agent may read it"
	case events.WouldHave:
		return "Would have " + e.Detail
	case events.AgentMergedInHandOut:
		return who + ", an agent's account, merged " + pr + " while people merge (Hand out work)"
	case events.WorkerKeyMade:
		return who + " made " + withArticle(e.Detail)
	case events.AwayStarted:
		return who + " turned on away mode " + awayStartedWords(e.Detail)
	case events.AwayEnded:
		return who + " ended away mode"
	case events.AgentForgotten:
		return who + " forgot the agent " + e.Detail
	case events.MergeResumed:
		if e.Detail != "" {
			return who + " resumed merging after " + e.Detail + " broke main"
		}
		return who + " resumed merging after the stop"
	case events.CheckRequired:
		return who + " made GitHub require Mergepace's check"
	case events.WorkerKeyTwice:
		return "One access key was waiting from two places at once: " + e.Detail
	case events.TokenCancelledAll:
		return who + " cancelled every access key here: " + e.Detail
	case events.TokenCancelled:
		return who + " cancelled " + withArticle(e.Detail)
	case events.OperatorFixed:
		if e.Agent == operator.Team {
			return operator.Team + " " + e.Detail
		}
		return who + " " + e.Detail
	case events.CanMerge:
		if canMergeYes(e.Detail) {
			return who + " asked to merge " + pr + ": yes"
		}
		return who + " asked to merge " + pr + ": not yet"
	}
	return e.Kind
}

// agentRoles are the roles Mergepace starts agents in; a name that begins
// with one ("builder-a", "reviewer") reads as that role on the pages.
var agentRoles = []string{"builder", "reviewer", "planner", "deputy"}

// agentShown is how a page names an agent whose program is known (#1800,
// #1938): "Codex (alice)". The person it works for is the login in front of
// its name, else maker, the account that made the key it claimed with (what
// Mergepace saved with the claim, cut by agentname.Program). "" when the
// program isn't known: the caller then shows the agent's name as before. It
// is for showing only: no rule, limit or approval reads it.
func agentShown(program, agent, maker string) string {
	owner := lease.Owner(agent)
	if owner == "" {
		owner = maker
	}
	return agentname.Shown(program, "", owner)
}

// claimShown is who took a claim when its program is known (#1800):
// "Codex (alice)", the person the agent works for being the login in front
// of its name, else the maker of the key it claimed with. "" for every other
// event and for a claim whose program isn't known: those read as before.
func claimShown(e events.Event) string {
	if e.Kind != events.ClaimGranted {
		return ""
	}
	return agentShown(e.Program, e.Agent, e.Maker)
}

// whoText names an agent for a sentence on a page: its role ("Builder")
// when its name begins with one, else its name without the account and
// start ID in front and behind ("laptop-1"); a login that isn't an agent's
// name stays as it is. The full name goes in the hover (eventHover).
func whoText(name string) string {
	base := agentname.Base(name)
	if i := strings.LastIndexByte(base, '/'); i >= 0 && i < len(base)-1 {
		base = base[i+1:]
	}
	low := strings.ToLower(base)
	for _, r := range agentRoles {
		if low == r || strings.HasPrefix(low, r+"-") {
			return upperFirst(r)
		}
	}
	return base
}

// taskLeading is the number a branch name starts with after its last
// slash ("a6e9/307-usage-limit-settings" starts with 307).
var taskLeading = regexp.MustCompile(`^(\d+)(-|$)`)

// taskText names a claim's task for a sentence. A task that is an issue
// ("#307", "mergepace:fix-main") stays; a pull request's branch (the claim
// of a pull request that has no issue) reads in words, with no start ID or
// branch name. The branch is in the hover (eventHover).
func taskText(task string) string {
	if task == "" || strings.HasPrefix(task, "#") || strings.HasPrefix(task, "mergepace:") || !strings.Contains(task, "/") {
		return task
	}
	if m := taskLeading.FindStringSubmatch(task[strings.LastIndexByte(task, '/')+1:]); m != nil {
		return "the branch for #" + m[1]
	}
	return "its pull request's branch"
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// launcherDetail is how a launcher event's Detail starts (describe):
// "l-6b5e (claude_code_task reviewer, api.example.com)", then maybe ": why".
var launcherDetail = regexp.MustCompile(`^\S+ \(\S+ ([^,()]*), [^()]*\)(.*)$`)

// launcherWords says which launcher a launcher event's Detail is about, in
// words ("a reviewer launcher"), and the rest of it (": why"), with no
// launcher ID or address. A Detail it can't read is kept whole, as "a
// launcher" and ": " and the Detail.
func launcherWords(detail string) (what, rest string) {
	m := launcherDetail.FindStringSubmatch(detail)
	if m == nil {
		if detail == "" {
			return "a launcher", ""
		}
		return "a launcher", ": " + detail
	}
	roles := strings.ReplaceAll(strings.TrimSpace(m[1]), "+", " and ")
	what = "a launcher"
	if roles != "" {
		what = "a " + roles + " launcher"
	}
	return what, m[2]
}

// eventHover is what an event's sentence leaves out, for its hover: the
// full agent name (account and start ID), a fix-main branch, a launcher's
// ID and address. Empty when the sentence says it all.
func eventHover(e events.Event) string {
	var parts []string
	if e.Agent != "" && (e.Agent != whoText(e.Agent) || claimShown(e) != "") {
		parts = append(parts, "Account and run: "+e.Agent)
	}
	if t := taskText(e.Task); t != e.Task {
		parts = append(parts, "Task: "+e.Task)
	}
	switch e.Kind {
	case events.ClaimGranted:
		if branch, _ := route.FixBranchIn(e.Detail); branch != "" {
			parts = append(parts, "Branch: "+branch)
		}
		if from, ok := strings.CutPrefix(strings.TrimSpace(stripBranch(e.Detail)), "from "); ok && from != whoText(from) {
			parts = append(parts, "Taken over from: "+from)
		}
	case events.LauncherAdded, events.LauncherRemoved, events.LauncherPaused, events.LauncherResumed, events.LauncherTested,
		events.LauncherBroken, events.LauncherFixed, events.LauncherTierChanged, events.LauncherRolesChanged, events.LauncherRunsAsChanged, events.LauncherSecretReplaced, events.LauncherAddressChanged, events.LauncherRebound:
		if e.Launcher != "" {
			parts = append(parts, "Launcher: "+e.Launcher)
		}
		if m := launcherDetail.FindStringSubmatch(e.Detail); m != nil {
			parts = append(parts, "Details: "+strings.TrimSuffix(e.Detail, m[2]))
		}
	}
	return strings.Join(parts, " · ")
}

// stripBranch is a claim_granted Detail without its branch.
func stripBranch(detail string) string {
	_, rest := route.FixBranchIn(detail)
	return rest
}

// canMergeYes reads a can_merge event's answer: the first word of its
// Detail ("yes" or "not_yet", then the login that asked, if any).
func canMergeYes(detail string) bool {
	d, _, _ := strings.Cut(detail, " ")
	return d == "yes"
}

// mergeRecordedText is a merge's audit entry in one sentence (#4066), e.g.
// "#12 merged at a1b2c3d by Mergepace: Docs (reviewer agent approves), CI
// passed, 1 approval (octo)". What isn't known says so.
func mergeRecordedText(pr string, e events.Event) string {
	m := events.ParseMerge(e.Detail)
	text := pr + " merged"
	if m.Head != "" {
		text += " at " + m.Head
	}
	switch m.By {
	case events.MergedByMergepace():
		text += " by Mergepace"
		if m.ByLabel {
			text += ", because it has the label"
		}
	case events.MergedByAgent():
		text += " by an agent"
	case events.MergedByPerson():
		if e.Agent != "" {
			text += " by " + e.Agent
		} else {
			text += " by a person"
		}
	default:
		text += " (who merged it isn't known)"
	}
	switch {
	case m.Rule == outsideRulesByPerson || m.Rule == outsideRulesByOther:
		text += ", outside Mergepace's rules"
	case m.Rule == "":
		text += ": the rule that allowed it isn't known"
	default:
		text += ": " + m.Rule
	}
	return text + ", " + mergeApprovalsText(m)
}

// mergeApprovalsText is the approvals of a merge's audit entry in words:
// "no approvals", "1 approval (octo)", "3 approvals (a, b and 1 more)" or
// "approvals not known".
func mergeApprovalsText(m events.Merge) string {
	if !m.ApprovalsKnown {
		return "approvals not known"
	}
	n := len(m.Approvals) + m.MoreApprovals
	if n == 0 {
		return "no approvals"
	}
	names := strings.Join(m.Approvals, ", ")
	if m.MoreApprovals > 0 {
		names += fmt.Sprintf(" and %d more", m.MoreApprovals)
	}
	if n == 1 {
		return "1 approval (" + names + ")"
	}
	return fmt.Sprintf("%d approvals (%s)", n, names)
}

// short is the first 7 characters of a commit ID.
func short(sha string) string {
	if len(sha) > 7 {
		return sha[:7]
	}
	return sha
}

type working struct {
	lease.Lease
	URL   string // the issue, when the task is one
	Title string
	// Since is how long ago the agent took the task, in words ("5 minutes
	// ago"); the session name and files go behind "Details".
	Since string
	Left  string
	// Maker is who made the key the claim was made with (holderMaker):
	// shown behind the program when the agent's name has no login.
	Maker string
	// Quiet is "quiet for 1 h" when the agent hasn't been heard from for
	// stuck.ClaimQuietAfter, and "" otherwise; it replaces Left.
	Quiet string
}

// quietText is "quiet for 1 h" for a claim whose agent was last heard from
// at last, once that is stuck.ClaimQuietAfter or more ago: the same words
// and limit as Stuck now and the Agents page.
func quietText(last, now time.Time) string {
	if stuck.Quiet(last, now) {
		return stuck.QuietFor(now.Sub(last))
	}
	return ""
}

// changeLinks makes the addresses of changes and issues on a repository's own
// code host (internal/hostlinks).
type changeLinks = hostlinks.Links

// linksOf is the change links of s's pages (relative addresses on Mergepace's
// own pages).
func linksOf(s *Server) changeLinks {
	l := changeLinks{Web: s.webBase()}
	if s.Router != nil && s.Router.SourceOf != nil {
		l.Elsewhere = func(repo string) any { return sourceElsewhere(s.Router, repo) }
	}
	return l
}

// fullLinksOf is linksOf with full addresses for Mergepace's own pages, for
// text read outside the page (notifications).
func fullLinksOf(s *Server, own string) changeLinks {
	l := linksOf(s)
	l.Own = strings.TrimSuffix(own, "/")
	return l
}
