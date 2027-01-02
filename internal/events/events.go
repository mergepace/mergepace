// Package events records what happens to work: claims taken and ended,
// pull requests opened and merged, CI results, merge decisions. The log is
// kept in memory and written to the database, so stats per agent and per
// repository can be computed from it.
package events

import (
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Kinds of events.
const (
	ClaimGranted  = "claim_granted"
	ClaimReleased = "claim_released" // the agent gave it back (or its issue was closed as not planned; Detail "start_silent": Mergepace released a silent start's claim)
	ClaimExpired  = "claim_expired"  // nobody renewed it
	ClaimDone     = "claim_done"     // its pull request merged or its issue was completed
	// ClaimPathsAdded: the claim's agent added files to its claim
	// (add_files, #2749). Agent and Task are the claim's; Paths are the
	// files added (not the whole claim), kept as a claim_granted event's
	// are; Detail is the agent's why, if it gave one.
	ClaimPathsAdded = "claim_paths_added"
	PROpened        = "pr_opened"
	PRReopened      = "pr_reopened"
	PRMerged        = "pr_merged"
	PRClosed        = "pr_closed" // closed without merging
	PRPushed        = "pr_pushed" // a pull request's head changed: Detail is the new head commit (12 characters)
	// Review: a reviewer gave a verdict on a pull request (not plain
	// comments, never the review text). Agent is the reviewer's account;
	// Detail is "approved" or "changes_asked", then the commit (12
	// characters).
	Review = "review"
	// TestsCancelled: a test run on a pull request was stopped without a
	// verdict: cancelled (a newer push stops it), stale (superseded or too
	// old) or waiting for a person to approve it (action_required). Detail
	// is the run's name, then the whole minutes it ran.
	TestsCancelled = "tests_cancelled"
	CIPassed       = "ci_passed"
	CIFailed       = "ci_failed"
	MergeCheck     = "merge_check" // Mergepace's check changed verdict: Detail is success, failure or in_progress
	// StuckSeen: a pull request's merge conflict, stopped CI or allowed-but-
	// not-merged decision started or ended on a head (#2848). Stats only
	// (not among the newest events) and kept longer. PR is the pull
	// request; Detail is the head commit, a space, conflict, ci_stopped or
	// allowed, a space, then on or off. Recorded only when it changes, and
	// kept longer (keptLonger), so since when it has lasted survives a
	// restart and is the same on every server copy (ReadStuckSince).
	StuckSeen = "stuck_seen"
	CanMerge  = "can_merge" // an agent asked and the answer changed: Detail is yes or not_yet, then the login that asked, if any
	Approved  = "approved"  // a reviewer agent approved through Mergepace: Detail is the commit
	// KindApproved: a reviewer run of one kind approved through Mergepace
	// (docs/design/kinds/README.md, "Approving"; #1234). Detail is the
	// commit, a space, and the kind. Its own kind, so nothing that reads
	// Approved (hand-outs, holds, fixers) takes it for the general
	// reviewer's approval.
	KindApproved = "kind_approved"
	// ReviewHandedOut: a pull request head was handed to one reviewer run
	// (#664, internal/dispatch's review hand-outs). PR is the pull
	// request; Agent is the run it was handed to ("" for a reviewer start
	// not called in yet); Detail is the head commit (in full), a space, and
	// the run's start ID ("-" for a run Mergepace didn't start). Holder
	// is who it was handed to (Event.Holder).
	ReviewHandedOut = "review_handed_out"
	// ReviewHandoutEnded: review hand-outs ended before their time. Agent
	// is the run's agent name ("" when the start ID names it); PR is the
	// pull request (0: every hand-out of that run); Detail is the head
	// commit ("-": any), a space, the run's start ID ("-" for a run
	// Mergepace didn't start), a space, and why: run_ended (the run sent
	// its final report) or not_started (the launcher refused the start).
	ReviewHandoutEnded = "review_handout_ended"
	// FixerStarted: Mergepace started a builder to fix a pull request (a
	// review asked for changes, CI failed, a merge conflict, or the agent
	// checks). Agent is "Mergepace"; PR and Task are the work's; Detail is
	// "<start ID> <rule>" (FixerDetail). Kept longer, so a task's history
	// still shows it.
	FixerStarted = "fixer_started"
	// FixerEnded: that fixer's run ended and the pull request had no new
	// commit since it started. Same fields and Detail as FixerStarted.
	FixerEnded = "fixer_ended"
	MainFixed  = "main_fixed" // the default branch's CI passes again: Agent is who held the fix-main task, if anyone
	MainRed    = "main_red"   // tests on the default branch start failing: PR is the pull request that broke it, when known; Detail is the commit (12 characters)
	MainGreen  = "main_green" // every test failing on the default branch passes again: Detail is the commit (12 characters)
	// MergeFailed: Mergepace tried to merge a pull request the merge rules
	// allow ("Mergepace merges") and the code host refused. PR is the pull
	// request; Detail is the head commit (12 characters), a space, the
	// code host's status code, a space, and its answer (cut short).
	MergeFailed = "merge_failed"
	// BranchUpdated: Mergepace merged the base branch into a pull request's
	// branch itself, because only that moved under it. PR is the pull
	// request; Detail is the head commit it checked (12 characters).
	BranchUpdated = "branch_updated"
	// PRRerunAfterMain: main turned green again, and Mergepace updated the
	// branch of an agent's pull request whose tests failed while main was
	// red, so its tests run again (#6025). PR is the pull request; Detail
	// is the head commit it updated (12 characters). Recorded once per head.
	PRRerunAfterMain = "pr_rerun_after_main"
	// PRFlakyRerun: a builder reported that a pull request's failing CI is
	// a flaky test that isn't its own (report_checks' flaky, #6561), and
	// Mergepace asked the code host to run the failed jobs of its newest
	// commit again (ci.rerun_reported_flaky_on_pulls). PR is the pull
	// request; Agent is the builder that reported it; Detail is the head
	// commit (12 characters), a space, and the test it named (cut short;
	// the builder's words, shown as data). Recorded once per head and kept
	// longer: the dispatcher reads it (dispatch.FlakyRerunOf) and starts
	// no builder for that head until the re-run ends.
	PRFlakyRerun = "pr_flaky_rerun"
	// CIFixed: a person pressed "CI is fixed" on Stuck now's
	// ci_not_started item, ending its hold on new work. Agent is who
	// (their login; "" without sign-in).
	CIFixed = "ci_fixed"
	// BuilderAsked: an admin pressed "Start a builder on this pull request
	// now" on Today's Needs you, for a stuck agent pull request (#5721).
	// PR is the pull request; Agent is the admin's login. The dispatcher
	// reads it (dispatch.Asked) and starts one builder for that pull
	// request, outside the pace target, within "Most agents at once" and
	// the daily start budget. Kept longer, so a restart or another server
	// copy still knows it.
	BuilderAsked = "builder_asked"
	// CIHoldStarted: ci_not_started began holding new work. Detail is when
	// the hold counts from (the item's Since then, RFC 3339): the 6 hours
	// are measured from it until CI moves (ci_passed) or someone presses
	// "CI is fixed" (ci_fixed), however the item's Since changes.
	CIHoldStarted = "ci_hold_started"
	// CIHoldEnded: ci_not_started held new work for its 6 hours and still
	// shows, so work goes on and Setup lists CI as a problem. Detail is
	// when the hold counted from (RFC 3339). No hold starts again until CI
	// moves or someone presses "CI is fixed".
	CIHoldEnded = "ci_hold_ended"
	// CIHoldCleared: CI moved (a run passed, Detail "ci_passed") after a
	// hold began, so the hold is over. Recorded once, so the end of a hold
	// stays known after the busy ci_passed events leave Recent. Its time is
	// the run's (the ci_passed event's), not when it was recorded.
	CIHoldCleared = "ci_hold_cleared"
	// PRPhase: what an open pull request waits on changed (or its head
	// did), for the stats (docs/design/stats/README.md, "When the phase is
	// recorded"). Detail: "<phase> <head12> <line number> <line kind>", as
	// stats.Timeline reads it. Saved to the database only: never in Recent.
	PRPhase = "pr_phase"
	// TaskHeld: next_task skipped a free task. Task is the task; Detail is
	// "files <blocker>" (a pull request "#12" or the task holding the
	// files) or "after <blocker>" (the task waited for). Stats only.
	TaskHeld = "task_held"
	// TaskSeen: a task was first seen in the router's ready list. Task is
	// the task; At is the time of the read that first listed it. Stats
	// only; repeats are harmless (the timeline ignores them).
	TaskSeen = "task_seen"
	// TaskAsked: what next_task answered an agent. Agent is the full name
	// sent (start ID included); Task is the task when one was given; Detail
	// is "assigned" or the Why code (no_free_task, pace_reached,
	// main_broken, files_in_use). Recorded when the answer changes or
	// after a while. Stats only.
	TaskAsked = "task_asked"
	// StartEmpty: a launcher start's first next_task found no task (#3079),
	// so the start was wasted. Agent is the full name sent (the start ID
	// is its end). Detail is "<tier> <skips>": the start's tier ("-" when
	// not known), then the kinds of skip that kept free tasks from it,
	// comma separated, from tier, files, after, person and leased ("-"
	// when no task was skipped), then up to 5 skipped tasks as
	// "<task>:<kind>:<holder>" (StartEmptyDetail; numbers and fixed words
	// only). Older events end after the kinds. Recorded once per start.
	// Stats only.
	StartEmpty = "start_empty"
	// RunInterrupted: a run stopped (out of credits, a time limit, a crash)
	// while it held a claim, with its work not handed in
	// (docs/design/resume/README.md, section 7; #1475). Task is the task,
	// Agent the claim's agent; Detail is the whole minutes of work lost: from
	// the last save, or the claim when nothing was saved, to the run's last
	// call. Recorded once per claim. Stats only.
	RunInterrupted = "run_interrupted"
	// CreditsBack: the first run of an account called in after its credits
	// ran out. Detail is the whole minutes from the reset the stop named to
	// that call (0 when it came before); nothing is recorded when no reset
	// was named. Stats only.
	CreditsBack = "credits_back"
	// WatchdogHealed: the watchdog fixed a stall by itself (#3952): it
	// started a builder for ready tasks nobody was on (idle_team), checked
	// a green, approved pull request's merge again (approved_not_merged)
	// or brought a stale merge stop up to date (merge_stop_stale). Detail
	// is that invariant's name (watchdog.Invariant); PR is the pull
	// request, when there is one. Stats only: the Report counts them, and
	// one that fires every day is a bug to file.
	WatchdogHealed = "watchdog_healed"
	// OperatorFixed: a fix an operator pressed ran (#827;
	// docs/design/operator/README.md, "What an operator may do"). Agent
	// is who did it: operator.Team, or the workspace's admin who applied
	// the suggestion. Detail is what was done, in words, with the reason
	// (operator.DoneText).
	OperatorFixed = "operator_fixed"
	// PRSize: how big a pull request is, noted when it opens, when it is
	// pushed to and when it merges (usage design, U3). Detail:
	// "+<added> -<removed> files <n> commits <n>". Stats only.
	PRSize = "pr_size"
	// PROutsidePaths: how many of a pull request's changed files fall
	// outside the Paths of the task it is for, noted when it opens and
	// when it merges (usage design, U3). Detail: "<outside> of <total>",
	// or "at least <outside> of <total>" when the git host's list of files
	// was cut at its cap. File names are never kept. Nothing is recorded
	// for a task with no Paths. Stats only.
	PROutsidePaths = "pr_outside_paths"
	// TestRun: a test run finished, on a pull request or on a push to the
	// default branch (PR 0; Detail then ends with the branch). Detail:
	// "<name> <conclusion> <minutes>", or "<name> <conclusion> <minutes>
	// <branch>" for the default branch. Minutes are rounded down. The name
	// may contain spaces, so read Detail from the right (the branch and
	// the minutes are single words). The name is cut at 150 bytes so the
	// whole Detail fits. Only runs started by a push are recorded on the
	// default branch (not scheduled, workflow_dispatch or merge_group
	// runs); a push that is also an open pull request's head is recorded
	// on that pull request (PR set, no branch), not as a default-branch
	// run. Stats only.
	TestRun = "test_run"
	// StartHeld: the dispatcher held back a start it would have made. Agent
	// is the role (builder or reviewer, empty when the hold covers both);
	// PR or Task is what the start was about; Detail is the code (budget,
	// hourly_limit, paused, main_broken, no_launcher). Recorded once per
	// code, role and pull request or task until the hold ends. Stats only.
	StartHeld = "start_held"
	// MergeHoldStarted: Mergepace began holding merges after a bad merge
	// ("Stop after a bad merge"): PR is the pull request whose merge was
	// followed by red main (0 when not known). With
	// MergeHoldEnded (or a person's MergeResumed) it tells which hours
	// nothing could merge, so time to merge leaves them out (#5623). Stats
	// only: saved to the database, not kept among the newest events.
	MergeHoldStarted = "merge_hold_started"
	// MergeHoldEnded: main stayed green long enough, or its failure
	// passed when run again (MergeFalseRed), and merging went on again.
	// Stats only, like MergeHoldStarted.
	MergeHoldEnded = "merge_hold_ended"
	// MergeFalseRed: a stop after a bad merge ended at once, because the
	// commit that failed on main passed when it was run again and no
	// other commit failed since the stop began (#1167). PR is the pull
	// request whose merge the stop followed; Detail is the commit (12
	// characters). Shown on Today.
	MergeFalseRed = "merge_false_red"
	// TaskClosed: Mergepace closed a task it made itself, without a pull
	// request: a builder found that a docs task ("mergepace:docs-12")
	// needs no docs change (release_claim reason no_docs_needed). Task is
	// the task; Agent is the builder; Detail is "no_docs_needed: " and
	// the builder's one-line why. Kept longer (KeepClosedFor), so the
	// task stays closed after a restart.
	TaskClosed = "task_closed"
	// OnboardingStep: a step of the first run (docs/design/ui, "Setup in
	// the fewest steps", section 1) was first seen done for a repository,
	// so the Report can show the time from install to the first merged
	// agent pull request. Detail is the step (the Onboarding... names
	// below); At is when the fact behind it happened, when known, else
	// when Mergepace saw it. Recorded once per step and repository on each
	// server copy; a repeat after a restart is harmless (the earliest one
	// counts). Stats only. The steps are in onboarding.go.
	OnboardingStep = "onboarding_step"
	// FollowUp: an item of a "Follow-ups (not blocking)" section was
	// collected (#2403): from a verdict comment of an account with write
	// access, or from an agent's pull request description. PR is the pull
	// request; Detail is the row's ID in the follow-ups store. The item's
	// text is outside text and never in the event. Stats only.
	FollowUp = "follow_up"
	// IssueClosed: an issue was closed (usage design, U3). Task is the
	// issue ("#41"); Detail is its state_reason: completed, not_planned or
	// duplicate. Not task_closed, which is a docs task Mergepace closed and
	// which the router reads. Stats only.
	IssueClosed = "issue_closed"
	// IssueChanged: an issue was opened, reopened, edited or labelled (or
	// unlabelled): something a planner could plan from changed (#100). Task
	// is the issue ("#41"); Detail is the action. Never its text. Stats
	// only; the dispatcher reads it to start a waiting planner again.
	IssueChanged = "issue_changed"
	// TaskQuestion: the question label was set or removed on a ready task.
	// Task is the issue; Detail is "set" or "removed". Stats only.
	TaskQuestion = "task_question"
	// PRLandLabel: the landing label (merging.land_label, #1563) was put
	// on a pull request or taken off it. Agent is the account that did it,
	// a person's login or an agent's account; Detail is "added <label>" or
	// "removed <label>" (internal/landing), At when the code host says the
	// pull request changed.
	PRLandLabel = "pr_land_label"
	// PRReverts: a pull request opened with the "Reverts owner/repo#41"
	// line GitHub writes in a revert, for a pull request of the same
	// repository. PR is the revert; Detail is the number reverted ("41"),
	// never the text. Stats only.
	PRReverts = "pr_reverts"
	// TaskCausedBy: an issue says "Caused by: #41", when opened or when an
	// edit adds the number. Task is the issue; Detail is the number ("41"),
	// never the text. One event per number. Stats only.
	TaskCausedBy = "task_caused_by"
	// Flaky: a CI job failed and then passed on the same commit with no
	// change in between (its attempts, read from the code host). PR is the
	// pull request the commit belongs to, 0 for a commit on no pull
	// request (main's). Detail is FlakyDetail: the commit (12
	// characters), the job, and the failing tests' names when the code
	// host could read them. Recorded once per commit and job. Kept
	// longer (keptLonger): Stuck now's flaky_test items count 7 days.
	Flaky = "flaky"
)

// flakyTests separates the job from the test names in a flaky event's
// Detail; the names are joined with flakyJoin.
var (
	flakyTests = " :: "
	flakyJoin  = " | "
)

// flakyFiles starts the files part of a flaky event's Detail: after the
// test names, one file for each name (empty when not known), joined by
// flakyJoin.
var flakyFiles = " @@ "

// FailedTest is a test a failed CI job names, and the repository file it is
// in when the code host says so and that is a plain repository-relative path
// (SafeRepoFile; "" when not known). Code host adapters return it, so the
// core needs no code host's own type for it.
type FailedTest struct {
	Name string
	Path string
}

// SafeRepoFile returns path when it is a plain repository-relative file
// path (letters, digits and . _ - / only, no leading or trailing slash, no
// "." or ".." part, at most 200 bytes), else "". Anything else from the
// outside (absolute paths, "..", spaces, URLs) is dropped, so a path can't
// point outside the repository or break the text it is written into.
func SafeRepoFile(path string) string {
	if path == "" || len(path) > 200 || path[0] == '/' || path[len(path)-1] == '/' {
		return ""
	}
	for _, r := range path {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-', r == '/':
		default:
			return ""
		}
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." {
			return ""
		}
	}
	return path
}

// FlakyDetail is a flaky event's Detail: "<commit12> <job>", then, when
// tests are known, " :: " and their names joined by " | ". The job is cut
// at 100 bytes and the names are dropped (last first) to fit the 300 bytes
// events keep.
func FlakyDetail(commit, job string, tests []string) string {
	return FlakyDetailFiles(commit, job, tests, nil)
}

// FlakyDetailFiles is FlakyDetail with the file each test is in: files[i]
// is tests[i]'s file, "" when not known (a shorter list counts as empty).
// A file that isn't a plain repository-relative path (SafeRepoFile) is
// left out. When any is known, " @@ " and the files, one for each name,
// joined by " | ", follow the names.
func FlakyDetailFiles(commit, job string, tests, files []string) string {
	if len(commit) > 12 {
		commit = commit[:12]
	}
	head := commit + " " + clean(strings.Join(strings.Fields(job), " "), 100)
	var names, paths []string
	for i, t := range tests {
		if t = strings.TrimSpace(clean(t, 80)); t != "" && !strings.ContainsAny(t, "|\n") && !strings.Contains(t, flakyFiles) {
			names = append(names, t)
			f := ""
			if i < len(files) {
				f = SafeRepoFile(files[i])
			}
			paths = append(paths, f)
		}
	}
	size := func() int {
		n := len(head) + len(flakyTests) + len(strings.Join(names, flakyJoin))
		if slices.ContainsFunc(paths, func(p string) bool { return p != "" }) {
			n += len(flakyFiles) + len(strings.Join(paths, flakyJoin))
		}
		return n
	}
	for len(names) > 0 && size() > 300 {
		names, paths = names[:len(names)-1], paths[:len(paths)-1]
	}
	if len(names) == 0 {
		return head
	}
	out := head + flakyTests + strings.Join(names, flakyJoin)
	if slices.ContainsFunc(paths, func(p string) bool { return p != "" }) {
		out += flakyFiles + strings.Join(paths, flakyJoin)
	}
	return out
}

// ParseFlaky reads a flaky event's Detail (FlakyDetail): its commit, job
// and test names (none when the tests weren't known).
func ParseFlaky(detail string) (commit, job string, tests []string) {
	commit, job, tests, _ = ParseFlakyFiles(detail)
	return commit, job, tests
}

// ParseFlakyFiles is ParseFlaky and the file of each test (files[i] is
// tests[i]'s, "" when not known; nil when no file is known). Every file is
// checked again with SafeRepoFile.
func ParseFlakyFiles(detail string) (commit, job string, tests, files []string) {
	commit, rest, _ := strings.Cut(detail, " ")
	job, names, ok := strings.Cut(rest, flakyTests)
	if !ok {
		return commit, job, nil, nil
	}
	if names, list, has := strings.Cut(names, flakyFiles); has {
		tests = strings.Split(names, flakyJoin)
		files = strings.Split(list, flakyJoin)
		if len(files) != len(tests) {
			return commit, job, tests, nil
		}
		for i := range files {
			files[i] = SafeRepoFile(files[i])
		}
		return commit, job, tests, files
	}
	return commit, job, strings.Split(names, flakyJoin), nil
}

// statsOnly are kinds written to the database for the stats but not kept
// among a repository's newest events: there can be many of them, and
// Recent (pages, stuck work, Setup) would lose the events it reads to them.
var statsOnly = map[string]bool{PRPhase: true, TaskHeld: true, TaskSeen: true, TaskAsked: true, PRSize: true, PROutsidePaths: true, TestRun: true, StartHeld: true, MergeHoldStarted: true, MergeHoldEnded: true, StartEmpty: true, WatchdogHealed: true,
	RunInterrupted: true, CreditsBack: true,
	OnboardingStep: true, ApproveRefused: true, StuckSeen: true, FollowUp: true,
	IssueClosed: true, IssueChanged: true, TaskQuestion: true, PRReverts: true, TaskCausedBy: true,
	TaskAdded: true, TaskChanged: true, TaskRemoved: true, TaskDone: true,
	FolderWait: true, TrainFormed: true, TrainSkipped: true, Deployed: true, TestQueued: true}

// StatsOnly lists the stats-only kinds, so a query can leave them out.
func StatsOnly() []string {
	list := make([]string, 0, len(statsOnly))
	for k := range statsOnly {
		list = append(list, k)
	}
	sort.Strings(list)
	return list
}

// Kinds of launcher events (docs/design/launch/README.md, "Security": each
// change goes in the log). Agent is who made the change; Detail names the
// launcher, its kind, role and URL host, never its secret or full URL.
const (
	LauncherAdded   = "launcher_added"
	WorkerKeyMade   = "worker_key_made"  // mergepace login made a worker key: Detail names its role and repositories
	WorkerKeyTwice  = "worker_key_twice" // one worker key waited from two places at once
	LauncherRemoved = "launcher_removed"
	LauncherPaused  = "launcher_paused"
	LauncherResumed = "launcher_resumed"
	// ServerVersionChanged: the server started on a commit it hadn't run
	// before (Detail is the commit). One per repository and commit, kept
	// longer, so a restart on the same commit and a second server copy
	// don't count it twice: a reviewer launcher held for no approval key
	// makes one new start after it (the web package's ReviewersCantApprove).
	ServerVersionChanged = "server_version_changed"
	LauncherTested       = "launcher_tested"        // a person (or the server-wide key) sent it a test run
	LauncherBroken       = "launcher_broken"        // Mergepace stopped using it: Detail says why
	LauncherFixed        = "launcher_fixed"         // it works again
	LauncherTierChanged  = "launcher_tier_changed"  // its tier changed: Detail names the new one
	LauncherRolesChanged = "launcher_roles_changed" // its roles changed: Detail names the new ones, then the old ones and whose approvals now count (#4496)
	// LauncherRunsAsChanged: a person gave a launcher the GitHub login its
	// runs sign in as (Setup's "Use my account for the reviewer connections",
	// #2956). Detail: the launcher, then ": now runs as <login> (was
	// <before>)", "no one" when it ran as no one.
	LauncherRunsAsChanged = "launcher_runs_as_changed"
	// LauncherSecretReplaced: a person gave a launcher a new token on the
	// Agents page (#3932). Detail names the launcher only: never the token.
	LauncherSecretReplaced = "launcher_secret_replaced"
	// LauncherRunsAsSeen: an admin opened the Today › Needs you item about
	// launcher runs_as changes that make approvals count (#3661). Agent is
	// the admin's login; it ends the item for every admin for the changes
	// made before it. Kept longer (keptLonger).
	LauncherRunsAsSeen  = "launcher_runs_as_seen"
	LaunchBudgetChanged = "launch_budget_changed" // the daily start budget changed: Detail is the new one
	LaunchPaused        = "launch_paused"         // all starts for the repository paused
	LaunchResumed       = "launch_resumed"        // starts for the repository resumed
)

// LauncherAddressChanged: a person gave a launcher a new address on the
// Agents page (#843), with its new token or secret in the same Save. Detail:
// the launcher (its new host only), then ": was at <old host>". Never the
// whole address, which can hold a key in its path. Kept longer
// (keptLonger): Recent changes lists it, and the row asks for Test until a
// test after it.
const LauncherAddressChanged = "launcher_address_changed"

// LauncherRebound: an admin pressed "Use for this repository" on a launcher
// saved for an earlier repository of the same name (#56): it now belongs to
// the repository at that name. Detail names the launcher, then ", with a new
// token" when one was given: never the token.
const LauncherRebound = "launcher_rebound"

// "Pause everything" (#724): one switch that stops merging, starting
// agents and handing out work in a repository. Agent is who; Detail as
// each says. Kept longer (keptLonger), for the audit log (trust design,
// section 6).
const (
	// PausedEverything: someone paused everything. Detail: "until <RFC
	// 3339>", or empty for "until a person resumes".
	PausedEverything = "paused_everything"
	// ResumedEverything: everything was resumed. Agent is who pressed
	// Resume, or empty when its "until" came (Detail "until reached").
	ResumedEverything = "resumed_everything"
	// PauseUntilChanged: an admin changed a pause's "until". Detail as
	// PausedEverything, or "until a person resumes".
	PauseUntilChanged = "pause_until_changed"
)

// Pause and Resume per agent (#273): a paused agent gets no new task in
// the repository. Agent is who pressed Pause or Resume; Detail is the
// agent's stable name (agentname.Stable). Kept longer (keptLonger), for the
// audit log (trust design, section 6).
const (
	AgentPaused  = "agent_paused"
	AgentResumed = "agent_resumed"
)

// AgentAccepted: an admin accepted an agent seen in the repository while
// "Only known agents" is on, one by one (Accept) or all at once (turning
// the switch on accepts every agent already seen, as one event). Agent is
// the admin's login; Detail is AgentAcceptedDetail's: the agent's name
// (self-declared outside text, shown as words only) or the number
// accepted. Kept longer (keptLonger), for the audit log.
const AgentAccepted = "agent_accepted"

// agentsAcceptedWord starts the Detail of an accept of several agents. A
// name never has a space (AgentAcceptedDetail), so it can't be one. A func,
// not a const, so it isn't taken for a kind.
func agentsAcceptedWord() string { return "all " }

// AgentAcceptedDetail is an AgentAccepted event's Detail for one agent.
func AgentAcceptedDetail(name string) string { return strings.Join(strings.Fields(name), "_") }

// AgentsAcceptedDetail is an AgentAccepted event's Detail for n agents
// accepted at once.
func AgentsAcceptedDetail(n int) string { return agentsAcceptedWord() + strconv.Itoa(n) }

// ParseAgentAccepted reads AgentAccepted's Detail back: the agent's name,
// or, for an accept of several, n agents and no name.
func ParseAgentAccepted(detail string) (name string, n int) {
	if rest, ok := strings.CutPrefix(detail, agentsAcceptedWord()); ok {
		if n, err := strconv.Atoi(rest); err == nil && n > 0 {
			return "", n
		}
	}
	return detail, 0
}

// RunStopped: a person pressed "Stop this run" on the Agents page (#1020,
// trust design section 4): every later call of that run is refused, and
// its claims were given back. Agent is who pressed it; Detail is the run's
// start ID; Launcher the launcher that started it. Kept longer
// (keptLonger), for the audit log (section 6).
const RunStopped = "run_stopped"

// Modes (trust design, section 1): Watch only, Hand out work, Full. Kept
// longer (keptLonger), for the audit log (section 6) and the Report's
// "What Mergepace would have done".
const (
	// ModeChanged: an admin changed the repository's mode. Agent is who;
	// Detail is the mode before, a space, and the mode after (as
	// settings.ModeWatch and the others name them).
	ModeChanged = "mode_changed"
	// WouldHave: in Watch only, a decision Mergepace made but didn't act
	// on. Detail is what it would have done, in words ("merged #12 (rule:
	// Small changes)", "started a reviewer for #14", "given #31 to a
	// builder"), shown after "Would have "; PR and Task name what it was
	// about, when known.
	WouldHave = "would_have"
	// AgentMergedInHandOut: in Hand out work, where people merge, an agent
	// pull request was merged by an agent's account (the account that
	// opened it, or one the repository lists as an agent's). Agent is that
	// account; PR is the pull request.
	AgentMergedInHandOut = "agent_merged_in_hand_out"
	// ApproveRefused: a reviewer's approval was refused. Agent is the
	// agent name (ending with its start ID for a run Mergepace started)
	// and PR the pull request, in both of its forms:
	//   - the account rule: through the connector, because its account's
	//     connector sessions have claimed tasks in the repository (#1633),
	//     so its approvals can't count there. MakerID is the account;
	//     Detail is "reviewed" when the run's own approval was refused (it
	//     reviewed and found nothing blocking), empty when the hand-out
	//     refused it before it reviewed (#3216). Recorded once per reviewer
	//     start and pull request while
	//     its once-key is remembered, whatever agent name carries the
	//     start's ID (#2015), so Mergepace
	//     can stop starting reviewers through that run's launcher (#1901).
	//   - a base change (#1836): the pull request's base branch changed
	//     after the run read it, so it was asked to review it again
	//     against the new base. Detail is "base <head> <unix> <base>": the
	//     head refused, the newest base change it was told about (Unix
	//     seconds, GitHub's time) and the new base (its name, or "sha256:"
	//     and the name's SHA-256 in hex when the name is too long to keep
	//     whole, #2042). No account (MakerID 0); Holder is the key or
	//     account it came through, as on claim_granted, so the refusal
	//     covers only that run's later approval through the same one.
	// Kept longer (keptLonger), and stats only: not shown among the newest
	// events.
	ApproveRefused = "approve_refused"
	// ReferenceMoved: a reference's pin moved on its own, to the commit a
	// push to a branch the code host reports protected with required
	// reviews put there (docs/design/projects, "Who moves a pin"). Repo is
	// the repository whose references list it (for the server's own, the
	// referenced repository); Detail is ReferenceMovedDetail's. Written by
	// the store in the same transaction as the move, so no move is ever
	// without it. Agent is the pusher's login ("" when none is known), so
	// "Delete my account" replaces it (byPerson); Detail never holds it.
	// An audit kind: Report › Changes and actions shows Detail.
	ReferenceMoved = "reference_moved"
)

// ReferenceMovedDetail is a ReferenceMoved event's Detail, in words: the
// reference (source:address), its old pin ("" when nothing was pinned),
// its new one and who moved it ("push to protected main"; the login is
// the event's Agent, see SplitPushBy).
func ReferenceMovedDetail(ref, from, to, by string) string {
	if from == "" {
		from = "nothing pinned"
	}
	return fmt.Sprintf("Moved the pin of %s from %s to %s: %s.", ref, from, to, by)
}

// SplitPushBy splits who moved a pin by pushing ("push to protected main
// by octo") into the words ("push to protected main") and the login
// ("octo"; "" when the words name none), so the login goes in the event's
// Agent and not its Detail.
func SplitPushBy(by string) (words, login string) {
	words, login, ok := strings.Cut(by, " by ")
	if !ok {
		return by, ""
	}
	return words, login
}

// SettingChanged: a saved change to a repository's rules, limits or other
// settings that changed something (#3128; ui design, "Layout (amendment,
// 2026-11-20)": every saved change records who, when and before → after).
// One per save, after it succeeded; a mode change has its own ModeChanged
// instead. Agent is who: the signed-in login, or "Mergepace" for a
// change Mergepace made on its own. Detail is SettingChangedDetail's:
// whether the change was looser, then what changed, in plain words, never
// a secret. Kept longer (keptLonger), for the audit log.
const SettingChanged = "setting_changed"

// settingWords are the first words of a SettingChanged Detail: looser,
// or not (the same or stricter). A func, not consts, so they aren't taken
// for kinds.
func settingWords() (looser, notLooser string) { return "looser", "same_or_stricter" }

// settingChangeMax bounds the words of a SettingChanged Detail, so the
// Detail fits what an event keeps (300 bytes) with its first word.
const settingChangeMax = 280

// SettingChangedDetail is a SettingChanged event's Detail: "looser" or
// "same_or_stricter", a space, then change on one line, cut to fit with
// "…".
func SettingChangedDetail(looser bool, change string) string {
	change = strings.Join(strings.Fields(change), " ")
	if len(change) > settingChangeMax {
		cut := settingChangeMax - len("…")
		for cut > 0 && !utf8.RuneStart(change[cut]) {
			cut--
		}
		change = change[:cut] + "…"
	}
	yes, no := settingWords()
	if looser {
		return yes + " " + change
	}
	return no + " " + change
}

// ParseSettingChanged reads SettingChangedDetail's text back. A Detail
// whose first word is neither counts as looser (fail closed), with the
// whole Detail as the change.
func ParseSettingChanged(detail string) (looser bool, change string) {
	first, rest, _ := strings.Cut(detail, " ")
	yes, no := settingWords()
	switch first {
	case yes:
		return true, rest
	case no:
		return false, rest
	}
	return true, detail
}

// MergeRecorded: the audit entry of a merge (#4066; trust design, section
// 6, "Who did what, and why"), recorded once per pull request next to its
// PRMerged, whose Detail stays as the stats read it. PR is the pull
// request; Agent is the login of the person who merged it, "" when
// Mergepace or an agent did or it isn't known. Detail is MergeDetail's:
// the merged head commit, who merged it, the approvals that counted for
// that commit and the rule that allowed it, from what Mergepace had saved
// when the merge was seen (no new read of the code host). The approvals
// are copied in, so they outlive the approval store (approvals.Keep).
// Never a secret, and never outside text (a pull request's body or
// branch). Kept longer (keptLonger), for the audit log.
const MergeRecorded = "merge_recorded"

// RiskyMerged: a merge touched the merge rules' risky files, or Mergepace
// couldn't tell (fail closed), so the security reviewer's risky_merges
// setting may start a review (#5353; launch design, "Security reviewer").
// PR is the pull request; Detail is empty. Recorded once per pull request
// next to its MergeRecorded, from the kept merge decision, so a restart or
// another server copy still knows it. Kept longer (keptLonger).
const RiskyMerged = "risky_merged"

// TriageAsked: someone without write access opened an issue while the
// repository's triage setting was on, so the dispatcher may start the
// triage agent for it (#5832; launch design, "Triage"). Task is the issue
// ("#12") and Detail its number; nothing of its text is kept. Recorded
// once per issue from the code host's issue-opened event, so a restart or
// another server copy still knows it. Kept longer (keptLonger).
const TriageAsked = "triage_asked"

// MergeUndone: a person pressed "Undo this merge" on a merge Mergepace
// made (#1017; trust design, section 2), and the code host opened the
// pull request that reverts it. PR is the merge undone; Agent is who
// pressed it (their login, "" without sign-in); Detail is the revert's
// number ("51"), never its text. A second press reads it, so one merge
// is undone once. Kept longer (keptLonger), for the audit log.
const MergeUndone = "merge_undone"

// TaskAccepted: a person with write access pressed Accept on the "why"
// page of a task held as edited after it was labelled (#5320; trust
// design, section 7): its text as it read then counts as approved, and the
// task is handed out again. Task is the task ("#12"); Agent is who pressed
// it (their login); Detail is empty: the text is outside text and stays
// out of the log. Kept longer (keptLonger), for the audit log.
const TaskAccepted = "task_accepted"

// AutoReverted: main's tests failed on a merge Mergepace made, and with
// merge.auto_revert on Mergepace asked the code host to revert it by
// itself (#5307; trust design, section 2, "Undo after main breaks"). PR is
// the merge undone; Detail is the revert's number ("51"), never its text.
// "Undo this merge" reads it as that merge's revert. Kept longer
// (keptLonger), for the audit log.
const AutoReverted = "auto_reverted"

// AutoRevertSkipped: main's tests failed while merge.auto_revert was on,
// and Mergepace opened no revert. PR is the merge that broke main (0 when
// it isn't known); Detail says why, in Mergepace's own words (never outside
// text): a person merged it or merged after it, main was already failing,
// a fact couldn't be read (fail closed), or the code host can't or didn't
// open it.
const AutoRevertSkipped = "auto_revert_skipped"

// Improvement proposals decided (#3409, part 3 of #3116): an admin pressed
// Apply or Skip on a proposal in the repository page's Needs you. Agent is
// who pressed it (a person's login); Detail is ProposalDetail's: the
// proposal's ID and its title, which is outside text (an improver run
// wrote it), shown as words only. Kept longer (keptLonger), for the audit
// log.
const (
	ProposalApplied = "proposal_applied"
	ProposalSkipped = "proposal_skipped"
)

// Splits of set-aside tasks (#4973, set-aside part 3), with ProposalDetail's
// Detail: ProposalAgreed, nobody answered a split within 24 hours, so
// Mergepace agreed it (Agent is "Mergepace, after 24 hours") and the next
// planner start files it; ProposalDropped, a person handed the task out
// again (Agent is who), so its split was dropped. Kept longer, like the
// others.
const (
	ProposalAgreed  = "proposal_agreed"
	ProposalDropped = "proposal_dropped"
)

// SecurityFinding: a security reviewer run sent a finding (#5351;
// security_finding, POST /api/v1/security-findings). Detail is its
// severity only: its title, files and details are kept sealed
// (store.SecurityFinding) and never go in an event. Make it with
// SecurityFindingEvent.
const SecurityFinding = "security_finding"

// SecurityFindingEvent is the event of a finding of severity saved for
// repo at at: the repository and the severity, nothing else.
func SecurityFindingEvent(repo, severity string, at time.Time) Event {
	return Event{At: at, Repo: repo, Kind: SecurityFinding, Detail: severity}
}

// proposalTitleMax bounds the title in a proposal event's Detail, so the
// Detail fits what an event keeps (300 bytes) with its ID.
const proposalTitleMax = 260

// TitleMax bounds Event.Title.
const TitleMax = 200

// LinkMax bounds Event.Link: a longer link is not kept.
const LinkMax = 500

// TitleLine is outside text cut for an event's Title (a merged pull
// request's title, a review's first line): one line, at most TitleMax
// characters. It is shown only: no rule reads it.
func TitleLine(t string) string {
	t = strings.Join(strings.Fields(t), " ")
	if r := []rune(t); len(r) > TitleMax {
		t = string(r[:TitleMax-1]) + "…"
	}
	return t
}

// FirstLine is the first line of text that isn't blank, or "" when there
// is none.
func FirstLine(text string) string {
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			return line
		}
	}
	return ""
}

// reviewAnchor is the fragment of a review's address on the code host.
var reviewAnchor = regexp.MustCompile(`^pullrequestreview-[0-9]{1,20}$`)

// ReviewLink is a review's address as a delivery gave it (#1948), kept only
// when it is plainly that review of pull request pr in repo: https, no
// account or query, the path /<repo>/pull/<pr> and a review's anchor.
// Anything else, or one longer than LinkMax, is "": the event is recorded
// without a link, as before.
func ReviewLink(repo string, pr int, raw string) string {
	if raw == "" || len(raw) > LinkMax {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Opaque != "" {
		return ""
	}
	if !strings.EqualFold(u.EscapedPath(), "/"+repo+"/pull/"+strconv.Itoa(pr)) || !reviewAnchor.MatchString(u.Fragment) {
		return ""
	}
	return u.String()
}

// ProposalDetail is a proposal event's Detail: the proposal's ID, a space,
// then its title on one line, cut to fit with "…".
func ProposalDetail(id int64, title string) string {
	title = strings.Join(strings.Fields(title), " ")
	if len(title) > proposalTitleMax {
		cut := proposalTitleMax - len("…")
		for cut > 0 && !utf8.RuneStart(title[cut]) {
			cut--
		}
		title = title[:cut] + "…"
	}
	return strconv.FormatInt(id, 10) + " " + title
}

// ParseProposal reads ProposalDetail's text back: the ID (0 when it can't
// be read) and the title.
func ParseProposal(detail string) (id int64, title string) {
	first, rest, _ := strings.Cut(detail, " ")
	n, err := strconv.ParseInt(first, 10, 64)
	if err != nil || n < 0 {
		return 0, detail
	}
	return n, rest
}

// Person actions that used to reach only the server log (trust design,
// section 6: nothing goes only to the server log). Agent is who (the
// signed-in login, or pagePauseBy's words without sign-in). Never a secret
// or outside text. Kept longer (keptLonger), for the audit log.
const (
	// AwayStarted: an admin turned on away mode. Detail is "until
	// <RFC 3339>" and what it pauses ("; pauses new work", "; only people
	// merge").
	AwayStarted = "away_started"
	// AwayEnded: an admin ended away mode with "I'm back".
	AwayEnded = "away_ended"
	// AgentForgotten: an admin forgot an agent seen in the repository.
	// Detail is the agent's stable name (agentname.Stable).
	AgentForgotten = "agent_forgotten"
	// MergeResumed: a person resumed merging after the merge brake stopped
	// it. Detail is the pull request whose merge stopped it ("#812"), or
	// empty when not known.
	MergeResumed = "merge_resumed"
	// CheckRequired: a person made GitHub require Mergepace's check.
	CheckRequired = "check_required"
)

// HandoffPROpened: Mergepace opened a hand-off's pull request itself
// (handoff.open_pull_request, #6283): a builder pushed the task's own branch
// and gave its claim back with it. PR is the pull request, Task the task,
// Detail the branch. Only these of the pull requests the App writes count
// as an agent's (#6510). Kept longer, so a restart keeps them.
const HandoffPROpened = "handoff_pr_opened"

// TokenCancelledAll: someone with write access pressed "Cancel every key
// here" on the Agents page (#274): every working access key of the
// repository was cancelled at once. Agent is who; Detail says how many
// ("3 access keys"). Kept longer (keptLonger), for the audit log.
const TokenCancelledAll = "token_cancelled_all"

// TokenCancelled: someone with write access pressed Cancel on one access
// key (Agents page). One event for each repository the key covered. Agent
// is who; Detail is the key's role in plain words ("builder access key").
// Never anything of the key itself. Kept longer (keptLonger), for the
// audit log.
const TokenCancelled = "token_cancelled"

// UsageReportIgnored: someone with write access pressed "Ignore this
// report" (#289, docs/design/usage "Who may report what"), so the report
// counts in no number or budget. Agent is who; Detail names the report and
// its start ("report 12, start s-7f3c01a9b2"), never its numbers. Kept here
// until an audit log exists.
const UsageReportIgnored = "usage_report_ignored"

// Changes to Mergepace's own task list (#249; tasks design, "The built-in
// list": every task change goes in the audit log with who or what made
// it). Agent is who or what made the change: a login, an access key's
// name, "mergepace" for a merge that ended the task; Task is the task's
// ref; Detail is its title (outside text, cut to fit), never more.
// Written to the database for the audit log, but not kept among the
// newest events (statsOnly): a list can change 60 times a minute, which
// would push claims and CI results out of Recent.
const (
	TaskAdded   = "task_added"
	TaskChanged = "task_changed"
	TaskRemoved = "task_removed"
	TaskDone    = "task_done"
)

// TaskChange is the event of a change to repo's own task list: kind (one
// of TaskAdded, TaskChanged, TaskRemoved, TaskDone), by whom or what, at,
// for the task ref with title. Nothing else of the task is kept: its URL,
// files and done-when stay out of the log. A kind that isn't one of them
// is TaskChanged.
func TaskChange(repo, kind, by, ref, title string, at time.Time) Event {
	switch kind {
	case TaskAdded, TaskChanged, TaskRemoved, TaskDone:
	default:
		kind = TaskChanged
	}
	return Event{At: at, Repo: repo, Kind: kind, Agent: by, Task: ref, Detail: strings.Join(strings.Fields(title), " ")}
}

// keptLonger are kinds also kept in a tail of their own per repository
// (KeptLonger), so the many CI, claim and can_merge events never push them
// out of memory while they still matter: open review hand-outs and what
// ends them (verdicts, their run's end, the pull request merged, closed or
// pushed to), each pull request's opening (an earliest time for checks such
// as approve_pr's base-change check, which only use it as a lower bound),
// the CI hold's start, end and clearing (a hold lasts up
// to 6 hours, far longer than KeepPerRepo events last on a busy
// repository), each pause of everything (and of one agent, and each run stopped), its "until" changed and its
// end, and each change of mode or of other settings (SettingChanged), what Watch only would have done and
// agents merging in Hand out work (the audit log, trust design section 6),
// every access key of a repository cancelled at once, reviewers'
// approvals refused for the account rule (ApproveRefused, #1901),
// main turning red or green (the brake's stop after a bad merge reads
// them, trust design section 3), and launchers resumed or their tier
// changed (these clear a reviewer hold, #2154, read from here by the web
// package's launchersFixed: on a busy repository they would otherwise
// leave the newest events and the hold come back, #2146; like the other
// kinds here they stay among the newest KeepLongerPerRepo, and for
// KeepLongerFor whatever comes after).
var keptLonger = map[string]bool{
	ReviewHandedOut: true, ReviewHandoutEnded: true, FixerStarted: true, FixerEnded: true, Approved: true, Review: true,
	PROpened: true, PRMerged: true, PRClosed: true, PRPushed: true,
	CIHoldStarted: true, CIHoldEnded: true, CIHoldCleared: true, CIFixed: true,
	BuilderAsked: true,
	IssueChanged: true, IssueClosed: true, // a waiting planner starts again for them (#100)
	TaskClosed:       true,
	PausedEverything: true, ResumedEverything: true, PauseUntilChanged: true,
	AgentPaused: true, AgentResumed: true, AgentAccepted: true, RunStopped: true,
	ModeChanged: true, WouldHave: true, AgentMergedInHandOut: true, SettingChanged: true,
	MergeRecorded: true, MergeUndone: true, AutoReverted: true, TaskAccepted: true, RiskyMerged: true, TriageAsked: true, PRReverts: true,
	ProposalApplied: true, ProposalSkipped: true, ProposalAgreed: true, ProposalDropped: true,
	MainRed: true, MainGreen: true, Flaky: true, PRRerunAfterMain: true, PRFlakyRerun: true,
	TokenCancelledAll: true, TokenCancelled: true, HandoffPROpened: true,
	AwayStarted: true, AwayEnded: true, AgentForgotten: true, MergeResumed: true, CheckRequired: true,
	ApproveRefused:  true,
	LauncherResumed: true, LauncherTierChanged: true, ServerVersionChanged: true,
	StuckSeen: true,
	// Recent changes lists each runs_as change, and Needs you shows a
	// looser one until an admin opens it (#3661).
	LauncherRunsAsChanged: true, LauncherRunsAsSeen: true,
	// So does a roles change that makes reviewer approvals count (#4496).
	LauncherRolesChanged: true,
	// And so does removing a launcher that makes them count (#4924).
	LauncherRemoved: true,
	// And a new address (#843).
	LauncherAddressChanged: true,
	// And the history of deleted leftover branches (#1714).
	BranchDeleted: true,
}

// StuckWhat is what a StuckSeen event is about (its Detail's second word).
type StuckWhat string

const (
	StuckConflict  = StuckWhat("conflict")
	StuckCIStopped = StuckWhat("ci_stopped")
	StuckAllowed   = StuckWhat("allowed")
)

// StuckSeenDetail is the Detail of a StuckSeen event: head, what (one of the
// Stuck constants) and whether it started (on) or ended.
func StuckSeenDetail(head string, what StuckWhat, on bool) string {
	state := "off"
	if on {
		state = "on"
	}
	return head + " " + string(what) + " " + state
}

// ReadStuckSince reads from kept (KeptLonger, newest first) since when each
// of a pull request's conflict, stopped CI and allowed decision has been
// seen on head: the time of the newest StuckSeen event for it, when that one
// says on. Zero: not seen, or it ended (an event for another head says
// nothing: a new head starts over).
func ReadStuckSince(kept []Event, pr int, head string) (conflict, ciStopped, allowed time.Time) {
	done := map[string]bool{}
	for _, e := range kept {
		if e.Kind != StuckSeen || e.PR != pr {
			continue
		}
		h, rest, _ := strings.Cut(e.Detail, " ")
		what, state, _ := strings.Cut(rest, " ")
		if h != head || done[what] {
			continue
		}
		done[what] = true
		if state != "on" {
			continue
		}
		switch StuckWhat(what) {
		case StuckConflict:
			conflict = e.At
		case StuckCIStopped:
			ciStopped = e.At
		case StuckAllowed:
			allowed = e.At
		}
	}
	return conflict, ciStopped, allowed
}

// ciHoldKinds are the kept-longer kinds about the CI hold. A hold lasts up
// to 6 hours (stuck.CIHoldFor), longer than KeepLongerFor, so these are kept
// for KeepCIHoldFor, and the newest of each kind always (#840): a hold whose
// ci_hold_started dropped out would start again.
var ciHoldKinds = map[string]bool{CIHoldStarted: true, CIHoldEnded: true, CIHoldCleared: true, CIFixed: true}

// launcherFixKinds are the kept-longer kinds that lift a reviewer hold on
// their launcher (the web package's launchersFixed). The newest of each
// launcher is always kept (trimLonger, #2234): a start from the last
// budget window would otherwise hold the launcher again once its fix
// dropped out.
var launcherFixKinds = map[string]bool{LauncherResumed: true, LauncherTierChanged: true}

// FixedLauncher is the ID of the launcher e is about: e.Launcher, or for
// events recorded before it was kept, the start of Detail (up to " (").
// "" if neither names one.
func FixedLauncher(e Event) string {
	if e.Launcher != "" {
		return e.Launcher
	}
	id, _, ok := strings.Cut(e.Detail, " (")
	if !ok {
		return ""
	}
	return id
}

// CIHoldState is a repository's CI hold (ci_not_started holding new work),
// as ReadCIHold reads it.
type CIHoldState struct {
	// Start is when the current hold counts from (its oldest
	// ci_hold_started's Detail); zero when no hold began since it was last
	// cleared.
	Start time.Time
	// Ended says the hold lasted its 6 hours (a ci_hold_ended); EndedFrom
	// is when it counted from (that event's Detail, or its time).
	Ended     bool
	EndedFrom time.Time
	// Last is when the newest ci_hold_started or ci_hold_ended was
	// recorded; zero when neither is in force.
	Last time.Time
	// Moved is when a run passed (ci_passed in recent) after Last: the
	// hold is over, though no ci_hold_cleared says so yet. Zero otherwise.
	Moved time.Time
	// Cleared is when the hold was last cleared (the newest ci_fixed or
	// ci_hold_cleared in kept, or ci_passed or ci_fixed in recent); zero
	// when none is known.
	Cleared time.Time
}

// ReadCIHold reads the CI hold from kept (KeptLonger) and recent (Recent),
// both newest first. The hold's own events come from kept, which the busy
// kinds can't push out, back to the newest ci_fixed or ci_hold_cleared;
// recent only adds a ci_passed (too frequent to keep longer) newer than
// them.
func ReadCIHold(kept, recent []Event) CIHoldState {
	var h CIHoldState
	for _, e := range kept {
		if e.Kind == CIFixed || e.Kind == CIHoldCleared {
			h.Cleared = e.At
			break
		}
		switch e.Kind {
		case CIHoldEnded:
			if !h.Ended {
				h.Ended = true
				h.EndedFrom = e.At
				if t, err := time.Parse(time.RFC3339, e.Detail); err == nil {
					h.EndedFrom = t
				}
			}
		case CIHoldStarted:
			if t, err := time.Parse(time.RFC3339, e.Detail); err == nil {
				h.Start = t
			}
		default:
			continue
		}
		if h.Last.IsZero() {
			h.Last = e.At
		}
	}
	for _, e := range recent {
		if e.Kind == CIPassed || e.Kind == CIFixed {
			if e.At.After(h.Cleared) {
				h.Cleared = e.At
			}
			if !h.Last.IsZero() && e.At.After(h.Last) {
				h.Moved = e.At
			}
			break
		}
	}
	return h
}

// auditKinds are the audit log of the trust design (section 6, "Who did
// what, and why"): what people and Mergepace changed or did, kept 400 days
// (the store's AuditEventsKeep) whatever retention.raw_days says. Adding a
// kind here adds it to the Report's "Changes and actions" filter, to the
// database read of a repository's audit events (store.DB.AuditEvents) and
// to the 400-day keep, with no new index. Each kind is read back from the
// database, so none of them lives only among a repository's newest events
// in memory.
var auditKinds = map[string]bool{
	PRMerged: true, MergeRecorded: true, MergeUndone: true, AutoReverted: true, PRReverts: true,
	SettingChanged: true, ModeChanged: true, ProposalApplied: true,
	PausedEverything: true, ResumedEverything: true, PauseUntilChanged: true,
	AgentPaused: true, AgentResumed: true, AgentAccepted: true, RunStopped: true,
	AgentMergedInHandOut: true,
	LaunchPaused:         true, LaunchResumed: true, LaunchBudgetChanged: true,
	WorkerKeyMade: true, TokenCancelled: true, TokenCancelledAll: true,
	LauncherAdded: true, LauncherRemoved: true, LauncherPaused: true,
	LauncherResumed: true, LauncherTierChanged: true, LauncherRolesChanged: true,
	LauncherRunsAsChanged: true, LauncherSecretReplaced: true, LauncherRebound: true,
	LauncherAddressChanged: true,
	UsageReportIgnored:     true,
	AwayStarted:            true, AwayEnded: true, AgentForgotten: true, MergeResumed: true, CheckRequired: true,
	// The changes to a repository's own task list (tasks design, "Secret").
	TaskAdded: true, TaskChanged: true, TaskRemoved: true,
	// A pin moved by a push (projects design, "Who moves a pin").
	ReferenceMoved: true,
	// A task held as edited after it was labelled, accepted (#5320).
	TaskAccepted: true,
}

// AuditKinds lists the audit log's kinds (auditKinds), sorted: a copy, so
// a caller can't change the list.
func AuditKinds() []string {
	list := make([]string, 0, len(auditKinds))
	for k := range auditKinds {
		list = append(list, k)
	}
	sort.Strings(list)
	return list
}

// IsAudit says whether kind is one of the audit log's (AuditKinds).
func IsAudit(kind string) bool { return auditKinds[kind] }

// IsApproval says whether kind is an approval through Mergepace, by the
// general reviewer or for one kind. For what counts or shows approvals (the
// stats, the Report). Hand-outs, holds, fixers and merge decisions read
// Approved alone on purpose: one kind's approval isn't the general
// reviewer's. A KindApproved Detail has the kind after the commit.
func IsApproval(kind string) bool { return kind == Approved || kind == KindApproved }

// KeptLongerKinds lists the kinds KeptLonger keeps, so a query can read
// them back after a restart.
func KeptLongerKinds() []string {
	list := make([]string, 0, len(keptLonger))
	for k := range keptLonger {
		list = append(list, k)
	}
	sort.Strings(list)
	return list
}

// Event is one thing that happened.
type Event struct {
	At     time.Time `json:"at"`
	Repo   string    `json:"repo"`
	Kind   string    `json:"kind"`
	Agent  string    `json:"agent,omitempty"`
	Task   string    `json:"task,omitempty"`
	PR     int       `json:"pr,omitempty"`
	Detail string    `json:"detail,omitempty"`
	// Title, on pr_merged, is the pull request's title as the delivery said
	// it (cut to TitleMax), so Work › Merged today names the card without a
	// read of the code host; on review, the first line of the review's text
	// (cut the same way, #1948), so the history says what it said. Outside
	// text: shown, never acted on.
	Title string `json:"title,omitempty"`
	// Link, on review, is the address of that exact review on the code host
	// (#1948), or "" when the delivery gave none that is this pull
	// request's review. Outside text: shown as a link, never acted on.
	Link string `json:"link,omitempty"`
	// RepoPublic, on pr_merged, is true when the delivery said the
	// repository is public: the monthly merge cap leaves the merge out.
	// False when it said private or internal, or nothing (fail closed).
	RepoPublic bool `json:"repo_public,omitempty"`
	// MakerID and Maker, on claim_granted, are who made the key that took
	// the claim (GitHub account ID and login; a connector session's own
	// account), or 0 and "" when unknown (#481).
	MakerID int64  `json:"maker_id,omitempty"`
	Maker   string `json:"maker,omitempty"`
	// Holder is who an event came through, as approvals are bound: the
	// nonce of the access key (a start key's worker key,
	// approvals.Approval.TokenNonce), "account:<id>" for a connector
	// session's GitHub account (lease.AccountHolder), or "shared" for the
	// server-wide access key (#1633).
	//   - On claim_granted, who took the claim, so a key or account that
	//     claimed a task can't approve under another name (#520). "" for
	//     claims saved before it was kept (#520) or before accounts and the
	//     server-wide key were (#1633): those count for an account by
	//     MakerID, and for the server-wide key when MakerID is 0.
	//   - On approve_refused for a base change (as ApproveRefused says),
	//     review_handed_out and approved: who the refusal, hand-out or
	//     approval came through, so only the start's own key or account
	//     clears a reviewer hold with it (#2015).
	// Never shown: it isn't in the API's JSON.
	Holder string `json:"-"`
	// Program, on claim_granted, is the program the claim's agent runs
	// ("Codex", "Claude Code"; lease.Lease.Program, cut by
	// agentname.Program), or "" when not known: claims saved before it was
	// kept (#1800) read as before. Outside text, for showing only: no rule,
	// limit or approval reads it. Not in the API's JSON.
	Program string `json:"-"`
	// Launcher, on a launcher's events (launcher_added, launcher_broken,
	// launcher_fixed and the others recorded with the launcher), is its
	// ID, so readers find the launcher without parsing Detail (#2041).
	// "" on other kinds and on events recorded before it was kept: those
	// name the launcher only at the start of Detail. Never shown: it isn't
	// in the API's JSON.
	Launcher string `json:"-"`
	// AccountID, on the kinds that name a person (ByPerson), is the
	// account ID of the person whose login Agent is, or 0 when not known
	// (events recorded before it was kept, or where none was set). A
	// deleted account's rename (RenameAccount) matches an event with an ID
	// by the ID alone, so someone signing in again with the same login
	// keeps their new events (#2335); one without falls back to the login.
	// Never shown: it isn't in the API's JSON.
	AccountID int64 `json:"-"`
	// Paths, on claim_granted, are the files the claim covered (#1634), so
	// a pull request's builders can be found by the files it changes, not
	// only by the text its builder writes (ClaimPaths). Events read back
	// from the database by Recent and Restore don't carry them (empty):
	// ClaimsOn reads them. Never shown: it isn't in the API's JSON.
	Paths PathList `json:"-"`
}

// MaxStartEmptySkips is how many skipped tasks a start_empty event's
// Detail names: the list stays short however many free tasks were skipped.
const MaxStartEmptySkips = 5

// StartEmptySkip is one skipped task named in a start_empty event: the
// task's number, what held it (Kind: files, after, person, tier or
// leased) and, when there is one, what held it: "pr<N>" for the open pull
// request holding its files, "claim" for an agent's claim, "t<N>" for the
// task it waits for (After:), the tier it needs, or "" for none. Only
// numbers and fixed words, never text from outside.
type StartEmptySkip struct {
	Task   int
	Kind   string
	Holder string
}

// StartEmptyDetail builds a start_empty event's Detail: "<tier> <kinds>"
// as before, then (when any task is named) a third field of at most
// MaxStartEmptySkips entries "<task>:<kind>:<holder>" ("-" for no holder),
// comma separated. Extra entries are dropped. tier and kinds are as the
// caller names them ("-" for none).
func StartEmptyDetail(tier, kinds string, skips []StartEmptySkip) string {
	d := tier + " " + kinds
	var list []string
	for _, sk := range skips {
		if len(list) == MaxStartEmptySkips {
			break
		}
		if sk.Task <= 0 || !startEmptyWord(sk.Kind) || (sk.Holder != "" && !startEmptyWord(sk.Holder)) {
			continue
		}
		holder := sk.Holder
		if holder == "" {
			holder = "-"
		}
		list = append(list, strconv.Itoa(sk.Task)+":"+sk.Kind+":"+holder)
	}
	if len(list) > 0 {
		d += " " + strings.Join(list, ",")
	}
	return d
}

// startEmptyWord is true for a short word of letters and digits: the only
// text a start_empty Detail carries besides numbers.
func startEmptyWord(s string) bool {
	if s == "" || len(s) > 12 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// ParseStartEmpty reads a start_empty event's Detail, old or new: the
// tier ("-" or "" when not known), the kinds of skip, and the skipped
// tasks named (none in an old event). Anything it can't read is left out,
// and at most MaxStartEmptySkips tasks are returned.
func ParseStartEmpty(detail string) (tier string, kinds []string, skips []StartEmptySkip) {
	f := strings.Fields(strings.ToLower(detail))
	if len(f) == 0 {
		return "", nil, nil
	}
	tier = f[0]
	if len(f) > 1 {
		for _, k := range strings.Split(f[1], ",") {
			if k != "" && k != "-" {
				kinds = append(kinds, k)
			}
		}
	}
	if len(f) > 2 && f[2] != "-" && !strings.Contains(f[2], "=") {
		for _, e := range strings.Split(f[2], ",") {
			if len(skips) == MaxStartEmptySkips {
				break
			}
			p := strings.Split(e, ":")
			n, err := strconv.Atoi(p[0])
			if len(p) != 3 || err != nil || n <= 0 || !startEmptyWord(p[1]) {
				continue
			}
			holder := p[2]
			if holder == "-" {
				holder = ""
			}
			skips = append(skips, StartEmptySkip{Task: n, Kind: p[1], Holder: holder})
		}
	}
	return tier, kinds, skips
}

// FixerDetail builds a fixer_started or fixer_ended event's Detail: the
// start's ID and the rule that made it (fixed words, never outside text).
func FixerDetail(startID, rule string) string { return startID + " " + rule }

// ParseFixerDetail reads FixerDetail's answer back.
func ParseFixerDetail(detail string) (startID, rule string) {
	startID, rule, _ = strings.Cut(strings.TrimSpace(detail), " ")
	return startID, rule
}
