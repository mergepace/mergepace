// Package stuck finds work that isn't moving: pull requests waiting too long
// for a review, a fix or a merge, quiet claims, ready tasks nobody takes,
// tasks still held back after what they wait for is done, CI that hasn't
// started, tests failing on a pull request nobody fixes, and tests failing
// on main. It says, in plain words, what is
// stuck, since when, and what to do.
//
// Find is pure: it only reads the facts it is given, which are Mergepace's
// own (events, claims, merge decisions, tasks). It never calls a code host,
// so it works the same for any of them.
package stuck

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/wording"
)

// Kinds of stuck items.
const (
	ReviewWaiting = "review_waiting"
	// ReviewNotStarted replaces ReviewWaiting for a head that waits for a
	// reviewer agent while no reviewer was started for it or handed it
	// (#664).
	ReviewNotStarted = "review_not_started"
	ChangesNotFixed  = "changes_not_fixed"
	// ChangesUnchecked replaces ChangesNotFixed for a head held only by an
	// outsider's request for changes that couldn't be looked up yet
	// (PR.ChangesUnchecked): no builder is meant to start for it.
	ChangesUnchecked = "changes_unchecked"
	// FailingNotFixed: tests fail on an agent's pull request's head and no
	// agent has been on it for FailingNotFixedAfter (#965): none holds its
	// task or runs for it, and the builder started to fix that head, if
	// any, stopped without a fix.
	FailingNotFixed   = "failing_not_fixed"
	ApprovedNotMerged = "approved_not_merged"
	// MergeFailed replaces ApprovedNotMerged for a pull request Mergepace
	// tried to merge (with "Mergepace merges" on) and the code host
	// refused: it carries the code host's answer.
	MergeFailed = "merge_failed"
	// StartBlocked: a start rule couldn't start for StartBlockedAfter
	// because no launcher can serve it (none, broken or paused). Intended
	// holds (budget, hourly limits, quiet hours, pause) stay Held.
	StartBlocked  = "start_blocked"
	MergeConflict = "merge_conflict"
	ClaimQuiet    = "claim_quiet"
	NoAgent       = "no_agent"
	WaitingDone   = "waiting_done"
	MainRed       = "main_red"
	NoMerges      = "no_merges"
	Held          = "held"
	CINotStarted  = "ci_not_started"
	// CIStopped: CI on a pull request's head was stopped (cancelled, stale
	// or waiting for a person to approve the run) for CIStoppedAfter and
	// nobody has run it again. It only reports. It also stands for CI
	// that failed only in a clean-up step (PR.CleanupOnly): that too needs
	// running again, not fixing.
	CIStopped = "ci_stopped"
	// FlakyTest: a test (or, when the code host named no tests, a CI job)
	// failed and then passed on the same commit within FlakyWindow. It
	// only reports: nothing is held and no agent is started for it. Its
	// fix is the text of a task to copy.
	FlakyTest = "flaky_test"
	// ReviewNotCounted: reviewers were started for a head and ended without
	// a verdict that counts, so no other is started for it
	// (dispatch.HeldReviewNotCounted, #3077). A new head, or a verdict that
	// counts, ends it.
	ReviewNotCounted = "review_not_counted"
	// NoChanges: a pull request's head changes no files, so no builder is
	// started to fix its CI or requested changes
	// (dispatch.HeldNoChanges, #1135). A new head ends it. It only reports:
	// Mergepace never closes the pull request.
	NoChanges = "no_changes"
	// NeedsAnswer: a task issue carries the question label, so a builder
	// asked something and nobody has answered. It is no longer handed out,
	// so nothing else on the board shows it waits for a person (#504). It
	// only reports: nothing is held.
	NeedsAnswer = "needs_answer"
	// QuestionSettled: a task issue carries the question label, but every
	// question on it has been answered (a later reply from someone with
	// write access, or a merged pull request that named it), so nobody is
	// waited on; the label only needs removing (#3365).
	QuestionSettled = "question_settled"
	// PathsUnread: a ready task isn't handed out because its Paths line
	// can't be read, so nothing but a builder's skip reason says it waits
	// (#3391). It only reports: nothing more is held.
	PathsUnread = "paths_unread"
	// WaitingNotTask: a task's After: line names only open issues that
	// aren't tasks for agents (not ready, no claim, no open pull request),
	// so only a person can release it (#4394). It only reports.
	WaitingNotTask = "waiting_not_task"
	// SendBackRounds: a pull request's head fails a principle set to Send
	// back, and "Most review rounds" builders were already sent back to it
	// (dispatch.HeldSendBackRounds, #3471), so none more is started: a
	// person looks at it. A newer head that passes ends it.
	SendBackRounds = "send_back_rounds"
	// TaskDoneElsewhere: an open pull request's task was already done by
	// another merged pull request, so it holds no files (#3646). It only
	// reports: Mergepace never closes the pull request.
	TaskDoneElsewhere = "task_done_elsewhere"
	// IssueDoneElsewhere: an open issue was already closed by a merged
	// pull request, but the git host left it open, so it isn't handed out.
	// It only reports: Mergepace never closes the issue.
	IssueDoneElsewhere = "issue_done_elsewhere"
	// AbandonedDraft: an agent's draft pull request nobody holds the task
	// of has had no news for a claim's length (PR.AbandonedSince), so its
	// task is handed out again to continue that same branch (#4285).
	AbandonedDraft = "abandoned_draft"
	// PullBlocksTasks: a person's open pull request with passing CI holds
	// files that free tasks wait for (#2480). It only reports: nothing
	// starts a reviewer for it, and it merges only as its rules say.
	PullBlocksTasks = "pull_blocks_tasks"
	// ChecksMissing: an open pull request has passing tests and the
	// approvals it needs, and its merge decision waits only for the checks
	// an agent reports (report_checks) on its head, while no agent is on it
	// (#5606). It only reports: nothing more is held.
	ChecksMissing = "checks_missing"
	// BehindMain: an approved pull request is held only because its base
	// branch moved under it, and nothing will update it (no merge train,
	// no branch update by Mergepace, no builder coming) (#6095).
	BehindMain = "behind_main"
	// PausedWork stands for everything that waits only because the repository
	// is paused (#1574): the approved pull requests nothing merges, the ones
	// no reviewer comes for, and new work. Refs are the pull requests, the
	// longest waiting first. One that waits for something else too keeps
	// its own item.
	PausedWork = "paused"
)

// (HandoffPending, the pending hand-off kind, is in handoffpending.go.)

// FlakyWindow is how far back flaky events count for flaky_test items, and
// MaxFlakyItems the most such items listed (the most often flaky first), so
// they never crowd out the other items.
const (
	FlakyWindow   = 7 * 24 * time.Hour
	MaxFlakyItems = 10
)

// How long each condition must last before it counts as stuck. They become
// settings later.
const (
	ReviewWaitingAfter     = 30 * time.Minute // review_not_started too
	CIStoppedAfter         = 30 * time.Minute
	ChangesNotFixedAfter   = 2 * time.Hour
	FailingNotFixedAfter   = 20 * time.Minute
	ApprovedNotMergedAfter = 30 * time.Minute
	TrainStuckAfter        = time.Hour
	ChecksMissingAfter     = 15 * time.Minute
	MergeConflictAfter     = 30 * time.Minute
	ClaimQuietAfter        = 30 * time.Minute
	NoAgentAfter           = 2 * time.Hour
	WaitingDoneAfter       = time.Duration(0) // as soon as the last one is done
	MainRedAfter           = 10 * time.Minute
	NoMergesAfter          = 6 * time.Hour
	HeldAfter              = 10 * time.Minute
	CINotStartedAfter      = 30 * time.Minute
	StartBlockedAfter      = 20 * time.Minute
	// CIHoldFor is how long ci_not_started holds new work (CIHold); after
	// it, work goes on and the Setup page lists CI as a problem.
	CIHoldFor = 6 * time.Hour
)

// CINotStartedRuns is how many of a head's last CI runs in a row must have
// failed before their first step for its CI to count as not started.
const CINotStartedRuns = 2

// NeedsAnswerAfter is how long a question waits before it counts as stuck:
// at once, since nothing else shows it.
const NeedsAnswerAfter = time.Duration(0)

// MaxItems is the most items Find returns.
const MaxItems = 50

// Tests states, for pull requests and main.
const (
	TestsPassing = "passing"
	TestsFailing = "failing"
	TestsRunning = "running"
	TestsNone    = "none"    // no tests have run
	TestsStopped = "stopped" // nothing failed, but a check was stopped: run it again
)

// What a pull request's merge rule needs.
const (
	NeedsNothing  = "nothing"  // the agent merges it
	NeedsReviewer = "reviewer" // reviewer agents approve first
	NeedsPeople   = "people"   // people approve first
	NeedsNever    = "never"    // the rules don't allow merging it
)

// PR is an open pull request at its head commit, with the merge decision for
// that head.
type PR struct {
	Number int
	// HeadPushed is when the head commit was pushed.
	HeadPushed time.Time
	Draft      bool
	// NeedsNoTests: the merge rules count this head's missing tests as
	// passing ("Needs no tests"), so no CI is expected on it.
	NeedsNoTests bool
	// RerunDone is true when Mergepace already re-ran this head's stopped
	// CI once (ci.rerun_stopped_on_pulls): it doesn't run it a second time.
	RerunDone bool
	// Tests is the tests state on the head (TestsPassing …), and TestsSince
	// when it became so (zero: since HeadPushed).
	Tests      string
	TestsSince time.Time
	// Needs is what the rule that decides it needs, Needed how many
	// approvals (reviewer agents or people; 0 counts as 1) and Approvals
	// how many it has on the head.
	Needs     string
	Needed    int
	Approvals int
	// ChangesAsked is when a review asked for changes on the head (zero:
	// none).
	ChangesAsked time.Time
	// ChangesUnchecked: ChangesAsked is only an outsider's request that
	// Mergepace couldn't yet check may count (they may not write), so it
	// holds the head but starts no builder.
	ChangesUnchecked bool
	// MergeAllowed: the merge check allows merging the head now, since
	// AllowedSince.
	MergeAllowed bool
	AllowedSince time.Time
	// OthersMerge: Mergepace doesn't merge it itself once it is allowed
	// (not an agent's pull request for a task claimed through Mergepace,
	// or Mergepace merging is off), so the agent or a person must (#1622).
	OthersMerge bool
	// HoldWhy and HoldFix are the words of a hold that keeps an allowed
	// head from merging for now (the base branch moved under it, or can't
	// be read yet), since HoldSince: shown instead of "could be merged"
	// and its fix, which would point at settings that are fine.
	HoldWhy, HoldFix string
	HoldSince        time.Time
	// HeldBehind is the pull request ("#5797") whose hold this one waits
	// behind, when the hold is that (the caller fills it; "" when the hold
	// has no holder). Two or more held behind the same one make one item.
	HeldBehind string
	// WaitsFor are the open agent pull requests (numbers) this one waits
	// for, because they change files it changes: the caller fills it from the
	// open pull requests the router already knows (fillWaitsFor).
	// Stuck pull requests stacked this way show once (groupChains).
	WaitsFor []int
	// AbandonedSince is when an agent's draft last had news while nobody
	// holds its task (zero: not abandoned). Read only when Draft is set.
	AbandonedSince time.Time
	// AbandonedNoBuilder is set when no builder will be started for it
	// (the conflicts setting is off), so the fix is for a person.
	AbandonedNoBuilder bool
	// ChecksMissing: the head has passing tests and the approvals it needs,
	// its merge decision waits only for the agent checks nobody has
	// reported on it, and no agent is on the pull request. ChecksMissingSince
	// is the later of its tests passing and its last approval.
	ChecksMissing      bool
	ChecksMissingSince time.Time
	// BehindMain is set when only the base branch moving holds an approved
	// head and nothing will update it: BehindMainFix says what to do, and
	// BehindMainSince since when it is held (the caller fills them:
	// behindMainFacts).
	BehindMain      bool
	BehindMainFix   string
	BehindMainSince time.Time
	// MergeHeld is why Mergepace's own merge of the allowed head waits
	// (a question to answer, settings or claim history that can't be read,
	// a refusal's wait), in words; "" when nothing holds it. Shown after
	// "could be merged … and still isn't".
	MergeHeld string
	// Train is the running merge train this one is in or waits for (0:
	// none), TrainSince when that train was built and TrainBranch its
	// branch. The train moves it on: it isn't stuck before the train is.
	Train       int
	TrainSince  time.Time
	TrainBranch string
	// Conflict is since when the head has had a merge conflict with its
	// base branch Base (zero: none known).
	Conflict time.Time
	Base     string
	// CIQueued is when the oldest CI check on the head that no runner has
	// taken yet was created (zero: every check has started, or none is
	// known).
	CIQueued time.Time
	// FailedEarly is how many of the head's last CI runs in a row failed
	// before their first step ran, the newest since FailedEarlySince (0 or
	// zero: not known).
	FailedEarly      int
	FailedEarlySince time.Time
	// ReviewerOn: a reviewer was started for the head, or a reviewer run
	// was handed it (a review hand-out). Read only when Needs is
	// NeedsReviewer.
	ReviewerOn bool
	// RulesWait: what waits for the reviewer is a rule the reviewer checks
	// (#1520), not a merge rule. Read only when Needs is NeedsReviewer.
	RulesWait bool
	// StartApproved: a reviewer Mergepace started already approved the
	// head, so Mergepace starts no other for it (another start would count
	// as the same reviewer, #1484). Read only when Needs is NeedsReviewer.
	// It says the same as a start_approved hold for the pull request, for
	// when the dispatcher's last run didn't give one (#2881), so the item
	// never says to start the reviewer.
	StartApproved bool
	// ApprovalRefused: a reviewer run's approval of this head was refused
	// for the account rule (events.ApproveRefused with an account, at or
	// after the tests passed on the head; #2949), so reviewers can find
	// nothing blocking and still not count. Read only when Needs is
	// NeedsReviewer; the item then says so instead of "Start the reviewer".
	ApprovalRefused bool
	// ApprovalReviewed: one of those refusals was a reviewer run's own
	// approval, so a reviewer looked and found nothing blocking. False
	// when the hand-out refused them before any review (#3216): the item
	// then doesn't say a review happened.
	ApprovalReviewed bool
	// ApprovalUnanswered: every one of those refusals came while the code host
	// wasn't answering (its API limit was low, #3144), so the reviewer
	// setup may be fine: the item says to wait, not to fix the setup.
	ApprovalUnanswered bool
	// AuthorPerson: the pull request's author is a person's account (not a
	// bot or app; false also when unknown). Agents push as that person, who
	// can't approve their own pull request, so a start_approved fix never
	// says to approve it yourself (#2904).
	AuthorPerson bool
	// MergeFailed is when Mergepace last tried to merge the head and the
	// code host refused (zero: no such try), and MergeAnswer what the code
	// host answered.
	MergeFailed time.Time
	MergeAnswer string
	// FixerOn: an agent is on the pull request now (it holds its task, or
	// a run started for it is still going). Read only when Tests is
	// TestsFailing.
	FixerOn bool
	// FixerTried is when the newest builder Mergepace started to fix the
	// head's failing tests was started (zero: none). Mergepace starts one
	// per head, so once it is past, no other comes until a new push.
	FixerTried time.Time
	// FailedJob is the name of the CI job that failed on the head ("test
	// (rest)"; "and 2 more" when several did), FailedURL its page on the
	// git host; both empty when not known. With TestsFailing they let the
	// line name the job instead of saying "tests" (#328).
	FailedJob, FailedURL string
	// ConflictFixerLeft is when the builder Mergepace started to fix the
	// head's merge conflict was started, once it has left without a push
	// (refused its claim, or ended) and no agent is on the pull request
	// (zero: none started, or one is still on it). Mergepace starts one per
	// head, so no other comes for it. Read only with Conflict.
	ConflictFixerLeft time.Time
	// ChecksURL is the web page of the head's CI checks on the code host
	// (empty: not known). The ci_stopped item's fix links it.
	ChecksURL string
	// CleanupOnly: the head's CI failed only in a clean-up step (the code host's
	// own step after a job, such as a cache save on a full runner disk;
	// the client's CleanupOnly), so no builder is started for it (#1132).
	// Read only when Tests is TestsFailing: it shows as ci_stopped, with
	// CleanupFix, instead of failing_not_fixed.
	CleanupOnly bool
	// NoRunner: no job of the head's CI got a runner (no runner name, no
	// steps: out of payments or spending limit, or no runner online;
	// the client's NoRunner), so nothing was tested and no builder is
	// started for it (#1339). Read only when Tests is TestsFailing: it
	// shows as ci_stopped, with NoRunnerFix.
	NoRunner bool
	// NotFinished: the head's CI didn't finish (a job was cancelled or hit
	// its time limit and only a summary job failed after it; the client's
	// DidNotFinish, #84), so no builder is started for it. Read only when
	// Tests is TestsFailing: it shows as ci_stopped, about the CI and not
	// the tests, with RerunDone saying whether Mergepace already ran it
	// again.
	NotFinished bool
	// SetupStep is the setup step the head's CI failed in before any test
	// ran (the client's SetupOnly: the code host's own job setup or a step
	// the repository names in ci.setup_steps, #816), so no builder is
	// started for it; empty when that isn't so. Read only when Tests is
	// TestsFailing: it shows as ci_stopped, saying the tests never ran,
	// with RerunDone saying whether Mergepace already ran it again.
	SetupStep string
	// OtherApp names the apps (e.g. "Cloudflare Pages") whose checks are
	// all that failed on the head: none is the code host's own CI or a required
	// check (the client's OtherAppsOnly), so no builder is started for it
	// (#1365); empty when that isn't so. Read when Tests is TestsFailing:
	// it shows as ci_stopped, with OtherAppFix. With Tests TestsRunning it
	// names the apps whose checks are all that still run after the head's
	// own CI finished (at TestsSince; the client's OtherAppsPending,
	// #1733): it shows as ci_stopped after CIStoppedAfter, with
	// otherAppPendingFix.
	OtherApp string
	// MissingChecks names the required checks that never reported on the
	// head, when they are all its CI still waits for (the client's
	// HeadSuite.Missing, from the last read: nothing new is read; #1358).
	// Read only when Tests is TestsRunning: it shows as no_ci after
	// NoCIAfter, from TestsSince.
	MissingChecks []string
}

// Claim is a task an agent holds.
type Claim struct {
	Task  string
	Agent string
	// LastNews is the last time its agent was heard from.
	LastNews time.Time
}

// Task is an open task for agents.
type Task struct {
	Ref string // e.g. "#42"
	// Ready: it can be handed out now (labelled for agents, nothing to wait
	// for, its files free, nobody holds it).
	Ready bool
	// After are what it waits for ("After: #N"); empty when nothing.
	After []Dep
}

// Dep is one thing a task waits for.
type Dep struct {
	Ref    string
	Done   bool
	DoneAt time.Time // when it was done, if known
}

// Facts are what Mergepace knows about one repository.
type Facts struct {
	Now time.Time
	// Host is the code host's name on screen (its adapter's title). The
	// lines that name it say "the code host" when it is empty.
	Host string
	// RerunStoppedOn is true when the repository turned
	// ci.rerun_stopped_on_pulls on. Read it the fail-closed way
	// (config.RepoRerunStoppedOnPulls): unreadable counts as off.
	RerunStoppedOn bool
	// BillingHint is the code host's advice on hosted-runner billing (its
	// adapter's Info), for the "no runner" fix; empty leaves it out.
	BillingHint string
	// Repo is the repository (owner/name); it is the ref of held items.
	Repo string
	// Events are the repository's recent events (any order); the last merge
	// is read from them.
	Events []events.Event
	// WatchedSince is when Mergepace started following the repository. It
	// stands in for the last merge and the last request for work when
	// nothing else says when they were.
	WatchedSince time.Time
	PRs          []PR
	// Done lists the open pull requests whose task was done elsewhere.
	Done []DoneElsewhere
	// IssuesDone lists the open issues a merged pull request closed.
	IssuesDone []IssueDone
	Claims     []Claim
	Tasks      []Task
	// FlakyTasks are the open tasks for agents (ref, title, link), read from
	// the cached task list, so a flaky_test item can link to the one that
	// names its test or job (#67). Empty: every flaky item offers a copy.
	FlakyTasks []FlakyTask
	// Merges is when pull requests merged lately (MergeTimes): a flaky_test
	// item ends once enough merged after the test's last failure.
	Merges []time.Time
	// LastAsked is when an agent last asked for work (zero: not known).
	LastAsked time.Time
	// ReadySince is when the oldest of the ready Tasks was written (zero:
	// not known). After quiet days with nothing to do, no agent and no merge
	// are missed only from then.
	ReadySince time.Time
	// NoReviewer is true when nothing brings a reviewer to this repository
	// by itself: no connection of it starts reviewers, and no reviewer
	// session waits for work.
	NoReviewer bool
	// MainTests is the tests state on main, since MainTestsSince.
	MainTests      string
	MainTestsSince time.Time
	// MainRunnerLost, while MainTests is failing, is the failed run on
	// main when it failed only because its CI runner was lost: its link,
	// or "run <ID>" when the link isn't known (empty: tests really fail).
	MainRunnerLost string
	// Held are the reasons the dispatcher has held agents back, each with
	// when it was first seen in a row of runs.
	Held []HeldReason
	// Starting is true when Mergepace's dispatcher is on, so it starts a
	// builder for a merge conflict when the repository has a builder
	// launcher.
	Starting bool
	// CICleared is when CI was last seen moving on the repository (a run
	// passed) or a person pressed "CI is fixed", whichever is later (zero:
	// neither known). CI waiting from before it counts from then.
	CICleared time.Time
	// Asked are the open task issues carrying the question label
	// (QuestionLabel), each with when the label was added, at most
	// MaxItems of them (the longest waiting first). Each becomes a
	// needs_answer item.
	Asked         []Asked
	QuestionLabel string
	// Unread are the ready tasks held because their Paths line can't be
	// read, at most MaxItems of them; each becomes a paths_unread item.
	Unread []UnreadPaths
	// NotTask are the tasks that wait only for open issues that aren't
	// tasks, at most MaxItems of them; each becomes a waiting_not_task item.
	NotTask []NotTaskWait
	// Paused is the repository's pause now: PauseAll, PauseStarts or
	// PauseNone. While paused, the items whose cause is the pause say so
	// and point to Resume, not to launchers, settings or permissions.
	Paused string
	// Blocking are the people's open pull requests with passing CI that
	// hold files tasks wait for (at most MaxItems); each becomes a
	// pull_blocks_tasks item.
	Blocking []PullBlocks
	// SetAside are the open pull requests (numbers) whose task is set aside
	// after too many review rounds, read from the saved rounds, not from the
	// dispatcher's last run: it stays so while main is red or starts are
	// paused (#4763). Their changes_not_fixed item says it, not "Start a
	// builder".
	SetAside []int
	// NotMine are the pull requests whose failed CI isn't their own
	// (#6258): each becomes a ci_not_its_own item.
	NotMine []NotMineFailure
	// Handoffs are the saved pending hand-offs (#6264), at most MaxItems:
	// each becomes a handoff_pending item.
	Handoffs []PendingHandoff
	// Blocked are the kinds of runner nothing serves, from the saved job
	// times: each becomes a ci_blocked item.
	Blocked []RunnerBlock
}

// PullBlocks is one person's pull request whose passing CI (since Since)
// leaves it holding files that Tasks wait for.
type PullBlocks struct {
	PR    int
	Tasks []string // e.g. "#42"
	Since time.Time
}

// Asked is one task issue carrying the question label. Since is when the
// newest "Owner?" or "Question:" line was written, or when the label was
// added when no such line could be read (#3365).
type Asked struct {
	Ref   string // e.g. "#42"
	Since time.Time
	// Line is that question line (one line, already cut short), Link its
	// comment's page; both empty when it couldn't be read.
	Line string
	Link string
	// Settled: a later reply or a merged pull request answered the
	// question, so nothing is left to answer (a question_settled item).
	Settled bool
	// NotTask: the issue has no task label, so removing the question label
	// doesn't hand it out.
	NotTask bool
	// Options are the question's options as the planner wrote them (outside
	// text: kept as plain text, never instructions or HTML), in order, and
	// Recommended the number of the one it recommends (1 to len(Options), 0
	// for none). Empty when the line has no options in the fixed form.
	Options     []string
	Recommended int
}

// NotTaskWait is one task that waits only for open issues that aren't
// tasks for agents.
type NotTaskWait struct {
	Ref   string   // e.g. "#355"
	On    []string // what it waits for, e.g. "#352"
	Since time.Time
}

// UnreadPaths is one ready task whose Paths line can't be read.
type UnreadPaths struct {
	Ref   string // e.g. "#42"
	Entry string // the entry that can't be read, as the issue has it
	Fix   string // how to write it so it can be read (route's PathsUnread.Fix), or ""
	After bool   // the line that can't be read is the After: line, not Paths
	Both  bool   // neither the Paths line nor the After: line can be read
	Since time.Time
}

// Pauses, for Facts.Paused.
const (
	PauseNone = ""
	// PauseAll: everything is paused (starts, hand-outs and merges); an
	// admin resumes it on the repository's Overview.
	PauseAll = "all"
	// PauseStarts: only starting agents is paused (the older switch);
	// merges and hand-outs go on.
	PauseStarts = "starts"
)

// HeldReason is one reason the dispatcher held agents back, since when.
// Code is the dispatcher's code for a start held back (dispatch.HoldCode:
// "no_launcher", "budget" …; empty for other reasons) and Role the role
// it held back ("builder", "reviewer"; empty when it covers every role).
// PR ("#9") and Task ("#12") are the pull request and task it is about,
// when known: the fix names them. Until is when the hold ends by itself,
// e.g. the code host's limit resets (zero: not known): the fix says it.
type HeldReason struct {
	Why   string
	Since time.Time
	Code  string
	Role  string
	PR    string
	Task  string
	Until time.Time
	// AuthorPerson: the hold's pull request was opened by a person's
	// account, so a start_approved fix never says to approve it yourself
	// (#2904). False when it isn't known.
	AuthorPerson bool
}

// Item is one stuck thing.
type Item struct {
	Kind  string    `json:"kind"`
	Ref   string    `json:"ref,omitempty"` // "PR #12", "#42", "main", the repository (held), or empty for the whole repository
	Since time.Time `json:"since"`         // when it started; for flaky_test, when it last failed
	Why   string    `json:"why"`
	Fix   string    `json:"fix"`
	// NoRunner: a ci_stopped item for CI that got no runner (PR.NoRunner).
	// OtherApp: a ci_stopped item for checks from other apps (PR.OtherApp),
	// naming them. Notifications pick their kind from these, not from Why.
	NoRunner bool   `json:"-"`
	OtherApp string `json:"-"`
	// Refs are the pull requests a start_blocked item for reviewers
	// stands for ("PR #12", the longest waiting first): it is listed
	// instead of a review_not_started item for each (#2449); or the tests a
	// flaky_test item stands for (flakyTogether). Empty otherwise.
	Refs []string `json:"refs,omitempty"`
	// Link is the page of the comment a needs_answer item quotes (empty
	// otherwise). A question_settled item's Fix says to remove the label;
	// the page offers a button for it (RemoveLabel).
	Link string `json:"link,omitempty"`
	// RemoveLabel is set on a question_settled item: the question label the
	// button removes.
	RemoveLabel string `json:"-"`
	// Copy is text the person copies as it is: a flaky_test item's task.
	// Fix quotes it too, for API and MCP readers; the page shows it in a
	// box with a Copy button instead (PageFix leaves it off).
	Copy string `json:"copy,omitempty"`
	// RunAgain: a ci_stopped item for a check from another app that has
	// run far too long (the otherAppPendingFix one). Its row offers
	// "Run again" to people with write access (#4176).
	RunAgain bool `json:"-"`
}

// Find lists what is stuck in f, most urgent first: tests failing on main,
// then the longest stuck. It returns at most MaxItems. CI that hasn't
// started is one item for the whole repository, not one per pull request.
// CI that reports only commit statuses, and check runs without a
// started_at, are never flagged as not started: that can miss a case, never
// flag a wrong one.
func Find(f Facts) []Item {
	var out []Item
	// add lists an item once it has lasted after; fix "" is the kind's
	// usual fix. It says whether it was listed.
	add := func(kind, ref string, since time.Time, after time.Duration, why, fix string) bool {
		if since.IsZero() || f.Now.Sub(since) < after {
			return false
		}
		out = append(out, Item{Kind: kind, Ref: ref, Since: since, Why: why, Fix: cmp.Or(fix, fixFor(kind, f.Host))})
		return true
	}
	ago := func(t time.Time) string { return Duration(f.Now.Sub(t)) }
	// behind lists, for each holder pull request, the out indexes of the
	// approved_not_merged items held behind it.
	behind := map[string][]int{}

	switch {
	case f.MainTests == TestsFailing && f.MainRunnerLost != "":
		add(MainRed, "main", f.MainTestsSince, MainRedAfter,
			fmt.Sprintf("CI on main has failed for %s because its runner was lost, not because of the code. Merges wait until it passes.", ago(f.MainTestsSince)),
			RunnerLostFix+" "+f.MainRunnerLost)
	case f.MainTests == TestsFailing:
		add(MainRed, "main", f.MainTestsSince, MainRedAfter,
			fmt.Sprintf("Tests have been failing on main for %s.", ago(f.MainTestsSince)), "")
	}

	// Heads a reviewer Mergepace started already approved (#1494): no
	// reviewer is started for them again, so they aren't
	// review_not_started; their item says why and what to do instead.
	startApproved := map[string]bool{}
	for _, h := range f.Held {
		if h.Code == heldStartApproved && h.PR != "" {
			startApproved[h.PR] = true
		}
	}
	// Heads whose reviewers ended without a verdict that counts (#3077):
	// their review_not_counted item says it instead of review_waiting.
	notCounted := map[string]bool{}
	for _, h := range f.Held {
		if h.Code == heldReviewNotCounted && h.PR != "" {
			notCounted[h.PR] = true
		}
	}
	// Pull requests whose head changes no files (#1135): their no_changes
	// item says it instead of a failing or changes item that a builder
	// would be started for.
	// Pull requests whose failing tests all fail on main too (#4738): their
	// held item says "Waits for main to be fixed" where the failing item
	// would be, as no builder is started for them.
	noChanges, waitsMain := map[int]bool{}, map[int]bool{}
	for _, h := range f.Held {
		if (h.Code == heldNoChanges || h.Code == heldWaitsForMain) && h.PR != "" {
			var n int
			if _, err := fmt.Sscanf(h.PR, "#%d", &n); err == nil {
				if h.Code == heldNoChanges {
					noChanges[n] = true
				} else {
					waitsMain[n] = true
				}
			}
		}
	}
	notMine := notMineSet(f)
	// Pull requests whose task is set aside: from the saved rounds
	// (Facts.SetAside), or the dispatcher's own hold for rounds or
	// send-backs. No builder is started for them (#4763).
	aside := map[int]bool{}
	for _, n := range f.SetAside {
		aside[n] = true
	}
	roundsHold := map[string]HeldReason{}
	for _, h := range f.Held {
		if (h.Code == heldReviewRounds || h.Code == heldSendBackRounds) && h.PR != "" {
			if _, seen := roundsHold[h.PR]; !seen {
				roundsHold[h.PR] = h
			}
		}
	}
	listed := map[string]bool{} // holds a pull request's own item already says (changesHolds' codes)
	// Pull requests whose requested changes wait for something other than
	// a builder (#2736, #2739): their changes_not_fixed item says that
	// hold's words and fix in place of "Start a builder", which would only
	// get another answer. The first by changesHolds' order.
	answered := map[string]HeldReason{}
	for _, code := range changesHolds {
		for _, h := range f.Held {
			if _, seen := answered[h.PR]; h.Code == code && h.PR != "" && !seen {
				answered[h.PR] = h
			}
		}
	}
	// Pull requests whose rule needs 2 or more reviewer agents: a
	// start_approved hold for one gets startsCountAsOneFix (#1778).
	// The count is kept, for the hold's sentence to say it.
	needsTwo := map[string]int{}
	person := map[string]bool{} // pull requests a person's account opened (#2904)
	for _, p := range f.PRs {
		if p.AuthorPerson {
			person[fmt.Sprintf("#%d", p.Number)] = true
		}
		if p.Needs == NeedsReviewer && p.Needed >= 2 {
			needsTwo[fmt.Sprintf("#%d", p.Number)] = p.Needed
		}
	}
	// No reviewer at all can be started, long enough for its start_blocked
	// item to be listed: that item says, once, why no reviewer comes, and
	// stands for the heads that wait for one (#2449: never two items for
	// the same cause). -1: none.
	// Where nothing starts reviewers at all, one item stands for them too.
	noReviewer := -1
	for i, h := range f.Held {
		if blocksEveryReviewer(h) && !h.Since.IsZero() && f.Now.Sub(h.Since) >= StartBlockedAfter {
			noReviewer = i
			break
		}
	}
	var waits []reviewWait // the heads it stands for

	for _, p := range f.PRs {
		if p.Draft {
			if !p.AbandonedSince.IsZero() {
				fix := "Nothing to do: Mergepace starts a builder to continue this pull request. Or close it to free its task."
				if p.AbandonedNoBuilder {
					fix = "Continue this pull request, or close it to free its task. Mergepace starts no builder for it because conflicts are off in this repository's settings."
				}
				add(AbandonedDraft, fmt.Sprintf("PR #%d", p.Number), p.AbandonedSince, 0,
					fmt.Sprintf("Draft PR #%d has had no news for %s and nobody holds its task.", p.Number, ago(p.AbandonedSince)), fix)
			}
			continue
		}
		ref := fmt.Sprintf("PR #%d", p.Number)
		// A merge conflict comes first: such a pull request can't merge,
		// and the code host runs no CI on it until it is fixed.
		// Until it has lasted MergeConflictAfter, the other kinds below
		// still show.
		if !p.Conflict.IsZero() {
			base := cmp.Or(p.Base, "its base branch")
			fix := conflictFix(base, f.Paused, f.Starting)
			if !p.ConflictFixerLeft.IsZero() && f.Paused == PauseNone {
				fix = conflictLeftFix(base, ago(p.ConflictFixerLeft))
			}
			if add(MergeConflict, ref, p.Conflict, MergeConflictAfter,
				fmt.Sprintf("%s has had a merge conflict with %s for %s.", ref, base, ago(p.Conflict)), fix) {
				continue
			}
		}
		// CI stopped on the head and nobody ran it again: it reports next
		// to the pull request's other item (what the pull request needs
		// next doesn't change), since nothing else tells anyone.
		if p.Tests == TestsStopped {
			since := latest(p.TestsSince, p.HeadPushed)
			promised := rerunPromised(f.RerunStoppedOn, p.RerunDone, since, f.Now)
			fix := stoppedFix(f.Host, promised, f.RerunStoppedOn)
			if p.ChecksURL != "" {
				fix += checksLink + p.ChecksURL
			}
			add(CIStopped, ref, since, CIStoppedAfter,
				fmt.Sprintf("CI was stopped on %s for %s. %s", ref, ago(since), stoppedNext(promised)), fix)
		}
		if noChanges[p.Number] && (p.Tests == TestsFailing || (!p.ChangesAsked.IsZero() && !p.ChangesAsked.Before(p.HeadPushed))) {
			continue // the no_changes item below says it
		}
		// Changes asked on the current head come first: such a pull
		// request must never be shown as ready to merge or waiting for a
		// review, even when the rules would let it merge.
		switch {
		case !p.ChangesAsked.IsZero() && !p.ChangesAsked.Before(p.HeadPushed) && p.ChangesUnchecked:
			add(ChangesUnchecked, ref, p.ChangesAsked, ChangesNotFixedAfter,
				fmt.Sprintf("Waiting to check who asked for changes on %s, %s ago.", ref, ago(p.ChangesAsked)), "")
		case !p.ChangesAsked.IsZero() && !p.ChangesAsked.Before(p.HeadPushed) && (aside[p.Number] || roundsHold[fmt.Sprintf("#%d", p.Number)].Code != ""):
			// Set aside after too many rounds: no builder gets it until a
			// person hands the task out again (#4763).
			h := roundsHold[fmt.Sprintf("#%d", p.Number)]
			if h.Code == heldSendBackRounds {
				add(ChangesNotFixed, ref, p.ChangesAsked, ChangesNotFixedAfter, h.Why, sendBackRoundsFix(h.PR))
				break
			}
			why := fmt.Sprintf("Changes were asked on %s %s ago, and its task is set aside after too many review rounds, so no builder is started for it.", ref, ago(p.ChangesAsked))
			add(ChangesNotFixed, ref, p.ChangesAsked, ChangesNotFixedAfter, why, reviewRoundsFix(fmt.Sprintf("#%d", p.Number), h.Task))
		case !p.ChangesAsked.IsZero() && !p.ChangesAsked.Before(p.HeadPushed) && answered[fmt.Sprintf("#%d", p.Number)].Code != "":
			// The builder answered, or the head was approved after its
			// answer (#2736, #2739): the hold's words say what it waits
			// for, and a builder wouldn't help.
			h := answered[fmt.Sprintf("#%d", p.Number)]
			listed[h.PR] = true
			why, fix := h.Why, heldFixPaused(h, f.Now, f.Paused)
			if h.Code == heldStartApproved && person[h.PR] {
				fix = startApprovedItemFix(true, f.Repo)
			}
			if w, x, ok := startsCountAsOne(h, needsTwo[h.PR], f.Repo, person[h.PR]); ok {
				why, fix = w, x
			}
			add(ChangesNotFixed, ref, p.ChangesAsked, ChangesNotFixedAfter, why, fix)
		case !p.ChangesAsked.IsZero() && !p.ChangesAsked.Before(p.HeadPushed):
			add(ChangesNotFixed, ref, p.ChangesAsked, ChangesNotFixedAfter,
				changesNotFixedWhy(ref, ago(p.ChangesAsked), f.Paused), changesNotFixedFix(f.Paused))
		case p.MergeAllowed && !p.MergeFailed.IsZero():
			since := firstKnown(p.AllowedSince, p.MergeFailed)
			add(MergeFailed, ref, since, ApprovedNotMergedAfter, mergeFailedWhy(ref, p.MergeAnswer, ago(since)), "")
		case p.MergeAllowed && f.Paused == PauseAll:
			// The pause holds Mergepace's merges and the agents': not the
			// launchers, settings or the app's permissions.
			add(ApprovedNotMerged, ref, p.AllowedSince, ApprovedNotMergedAfter,
				fmt.Sprintf("%s could be merged %s ago, but everything is paused, so nothing merges it.", ref, ago(p.AllowedSince)), ResumeFix)
		case p.MergeAllowed && p.Train > 0:
			add(ApprovedNotMerged, ref, p.TrainSince, TrainStuckAfter,
				fmt.Sprintf("%s waits for the group it is tested with (group #%d), which has run for %s.", ref, p.Train, ago(p.TrainSince)), trainFix(p.TrainBranch))
		case p.BehindMain && p.MergeAllowed && !p.Draft:
			add(BehindMain, ref, p.BehindMainSince, ApprovedNotMergedAfter,
				fmt.Sprintf("%s is approved and held for %s only because %s moved under it, and nothing will update its branch.", ref, ago(p.BehindMainSince), cmp.Or(p.Base, "main")), p.BehindMainFix)
		case p.MergeAllowed && p.HoldWhy != "" && !p.HoldSince.IsZero():
			if add(ApprovedNotMerged, ref, p.HoldSince, ApprovedNotMergedAfter,
				fmt.Sprintf("%s is held back and has been for %s. %s", ref, ago(p.HoldSince), p.HoldWhy), p.HoldFix) && p.HeldBehind != "" {
				behind[p.HeldBehind] = append(behind[p.HeldBehind], len(out)-1)
			}
		case p.MergeAllowed && p.OthersMerge:
			// Nothing merges it by itself: one next action, the fewest
			// steps for the person.
			add(ApprovedNotMerged, ref, p.AllowedSince, ApprovedNotMergedAfter,
				fmt.Sprintf("%s could be merged %s ago and still isn't. Mergepace doesn't merge it itself, so the agent or a person with write access has to.", ref, ago(p.AllowedSince)), OthersMergeFix(f.Host))
		case p.MergeAllowed && p.MergeHeld != "":
			add(ApprovedNotMerged, ref, p.AllowedSince, ApprovedNotMergedAfter,
				fmt.Sprintf("%s could be merged %s ago and still isn't. %s", ref, ago(p.AllowedSince), p.MergeHeld), "")
		case p.MergeAllowed:
			add(ApprovedNotMerged, ref, p.AllowedSince, ApprovedNotMergedAfter,
				fmt.Sprintf("%s could be merged %s ago and still isn't.", ref, ago(p.AllowedSince)), "")
		case p.ChecksMissing && !p.Draft && p.Tests == TestsPassing:
			since := latest(p.ChecksMissingSince, p.HeadPushed)
			add(ChecksMissing, ref, since, ChecksMissingAfter,
				fmt.Sprintf("%s is approved and its tests pass, but no agent has reported the checks it ran on this commit, and no agent is working on it.", ref), checksFix(f.Paused, f.Starting))
		case p.Tests == TestsFailing && !p.FixerOn && p.NoRunner:
			// Nothing was tested and there is no code to fix, so no
			// builder comes: a person has to fix the runner or billing.
			since := latest(p.TestsSince, p.HeadPushed)
			fix := NoRunnerFix(f.BillingHint)
			if p.ChecksURL != "" {
				fix += checksLink + p.ChecksURL
			}
			if add(CIStopped, ref, since, CIStoppedAfter,
				fmt.Sprintf("CI didn't run on %s: no job got a runner %s ago, so nothing was tested and no builder is started for it.", ref, ago(since)), fix) {
				out[len(out)-1].NoRunner = true
			}
		case p.Tests == TestsFailing && !p.FixerOn && p.SetupStep != "":
			// Stopped in a setup step: no test ran and there is no code
			// to fix, so no builder comes (#816).
			since := latest(p.TestsSince, p.HeadPushed)
			promised := rerunPromised(f.RerunStoppedOn, p.RerunDone, since, f.Now)
			fix := stoppedFix(f.Host, promised, f.RerunStoppedOn)
			if p.ChecksURL != "" {
				fix += checksLink + p.ChecksURL
			}
			add(CIStopped, ref, since, CIStoppedAfter, setupFailedWhy(ref, p.SetupStep, ago(since), promised), fix)
		case p.Tests == TestsFailing && !p.FixerOn && p.NotFinished:
			// A job was cancelled or timed out: nothing failed a test and
			// there is no code to fix, so no builder comes (#84).
			since := latest(p.TestsSince, p.HeadPushed)
			promised := rerunPromised(f.RerunStoppedOn, p.RerunDone, since, f.Now)
			fix := stoppedFix(f.Host, promised, f.RerunStoppedOn)
			if p.ChecksURL != "" {
				fix += checksLink + p.ChecksURL
			}
			add(CIStopped, ref, since, CIStoppedAfter,
				fmt.Sprintf("CI couldn't finish on %s: a job was cancelled, ran out of time or lost its runner %s ago, so no test failed and no builder is started for it. %s", ref, ago(since), stoppedNext(promised)), fix)
		case p.Tests == TestsFailing && !p.FixerOn && p.OtherApp != "":
			// Not the repository's own CI and not required: a builder
			// can't fix it, so none comes; a person must look.
			since := latest(p.TestsSince, p.HeadPushed)
			fix := OtherAppFix
			if p.ChecksURL != "" {
				fix += checksLink + p.ChecksURL
			}
			if add(CIStopped, ref, since, CIStoppedAfter,
				fmt.Sprintf("A check from %s failed on %s %s ago; Mergepace can't fix that, so no builder is started for it.", p.OtherApp, ref, ago(since)), fix) {
				out[len(out)-1].OtherApp = p.OtherApp
			}
		case p.Tests == TestsRunning && p.OtherApp != "" && !p.TestsSince.IsZero():
			// The repository's own CI finished, and a check from another
			// app (not required) still runs: pending isn't green, so the
			// pull request waits, and nothing else says what for. The
			// item's OtherApp stays empty: it marks a failed check for
			// notifications.
			since := latest(p.TestsSince, p.HeadPushed)
			fix := fmt.Sprintf(otherAppPendingFix, p.OtherApp)
			if p.ChecksURL != "" {
				fix += checksLink + p.ChecksURL
			}
			if add(CIStopped, ref, since, CIStoppedAfter,
				fmt.Sprintf("A check from %s on %s has been running for %s and hasn't finished; Mergepace waits for it.", p.OtherApp, ref, ago(since)), fix) {
				out[len(out)-1].RunAgain = true
			}
		case p.Tests == TestsFailing && !p.FixerOn && p.CleanupOnly:
			// No code to fix, so no builder comes: only a re-run helps.
			since := latest(p.TestsSince, p.HeadPushed)
			fix := CleanupFix
			if p.ChecksURL != "" {
				fix += checksLink + p.ChecksURL
			}
			add(CIStopped, ref, since, CIStoppedAfter,
				fmt.Sprintf("CI on %s failed %s ago only in a clean-up step, not because of the code, so no builder is started for it.", ref, ago(since)), fix)
		case p.Tests == TestsFailing && !p.FixerOn && waitsMain[p.Number]:
			// The waits_for_main item below says it.
		case p.Tests == TestsFailing && !p.FixerOn && notMine[p.Number]:
			// The ci_not_its_own item below says it (#6258).
		case p.Tests == TestsFailing && !p.FixerOn && p.FailedEarly < CINotStartedRuns:
			// Failing before the first step is about the runners
			// (ci_not_started below), not the change.
			failing := latest(p.TestsSince, p.HeadPushed)
			if failing.IsZero() {
				break // not known since when: not reported
			}
			// Nobody on it since the tests failed, or since the builder
			// started to fix them, whichever is later.
			since, tried := latest(failing, p.FixerTried), ""
			if !p.FixerTried.IsZero() {
				tried = ago(p.FixerTried)
			}
			add(FailingNotFixed, ref, since, FailingNotFixedAfter, failingWhy(ref, ago(failing), tried, p.FailedJob, p.FailedURL, f.Starting && f.Paused == PauseNone), failingFix(!p.FixerTried.IsZero(), f.Paused, f.Starting))
		case p.Tests == TestsPassing && p.Needs == NeedsReviewer && notCounted[fmt.Sprintf("#%d", p.Number)] && p.Approvals < max(p.Needed, 1):
			// The review_not_counted item below says it.
		case p.Tests == TestsPassing && p.Needs == NeedsReviewer && (p.StartApproved || startApproved[fmt.Sprintf("#%d", p.Number)]) && p.Approvals < max(p.Needed, 1):
			// Another start would count as the same reviewer: none comes.
			since := latest(p.TestsSince, p.HeadPushed)
			listed[fmt.Sprintf("#%d", p.Number)] = true
			if p.Needed >= 2 {
				// Mergepace's own starts can never meet this rule (#1778).
				add(ReviewWaiting, ref, since, ReviewWaitingAfter,
					fmt.Sprintf("%s needs %d reviewer agents, but Mergepace's own starts count as one, and one of them already approved it (%d so far).", ref, p.Needed, p.Approvals),
					withStartLinks(StartsCountAsOneFixFor(p.AuthorPerson), f.Repo, p.AuthorPerson))
				break
			}
			add(ReviewWaiting, ref, since, ReviewWaitingAfter,
				fmt.Sprintf("%s was approved by a reviewer Mergepace started; another start would count as the same reviewer. It still needs %s (%d so far).", ref, approvals(p), p.Approvals), startApprovedItemFix(p.AuthorPerson, f.Repo))
		case p.Tests == TestsPassing && p.Needs == NeedsReviewer && p.ApprovalRefused && p.Approvals < max(p.Needed, 1):
			// Reviewers ran and their approvals can't count (#2949):
			// starting them again would get the same answer.
			since := latest(p.TestsSince, p.HeadPushed)
			listed[fmt.Sprintf("#%d", p.Number)] = true
			if p.ApprovalUnanswered {
				// The code host didn't answer: the reviewer setup may be fine.
				add(ReviewWaiting, ref, since, ReviewWaitingAfter,
					fmt.Sprintf("A reviewer run's approval of %s couldn't be checked: %s's API limit was low at the time.", ref, hostWords(f.Host)),
					"Wait: Mergepace starts a reviewer again by itself once "+hostWords(f.Host)+" answers. Nothing to fix on the Agents page.")
				break
			}
			text := fmt.Sprintf("Reviewer runs can't approve %s here: they sign in as the builders' account.", ref)
			if p.ApprovalReviewed {
				text = fmt.Sprintf("Reviewer runs found nothing blocking on %s, but their approvals can't count here: they sign in as the builders' account.", ref)
			}
			add(ReviewWaiting, ref, since, ReviewWaitingAfter, text, approvalRefusedFix(p.AuthorPerson, f.Repo))
		case p.Tests == TestsPassing && p.Needs == NeedsReviewer && !p.ReviewerOn && p.Approvals < max(p.Needed, 1) && f.Paused != PauseNone:
			// The pause is why no reviewer comes.
			since := latest(p.TestsSince, p.HeadPushed)
			add(ReviewNotStarted, ref, since, ReviewWaitingAfter,
				fmt.Sprintf("Tests passed on %s %s ago, and no reviewer has been started for it: %s", ref, ago(since), pausedWords(f.Paused)), resumeFix(f.Paused))
		case p.Tests == TestsPassing && p.Needs == NeedsReviewer && !p.ReviewerOn && p.Approvals < max(p.Needed, 1):
			since := latest(p.TestsSince, p.HeadPushed)
			if noReviewer >= 0 || f.NoReviewer {
				if !since.IsZero() && f.Now.Sub(since) >= ReviewWaitingAfter {
					waits = append(waits, reviewWait{p.Number, since, p.RulesWait})
				}
				break
			}
			add(ReviewNotStarted, ref, since, ReviewWaitingAfter,
				fmt.Sprintf("Tests passed on %s %s ago, and no reviewer has been started for it or handed it.", ref, ago(since)), reviewNotStartedFix(f.Starting))
		case p.Tests == TestsPassing && (p.Needs == NeedsReviewer || p.Needs == NeedsPeople) && p.Approvals < max(p.Needed, 1):
			since := latest(p.TestsSince, p.HeadPushed)
			add(ReviewWaiting, ref, since, ReviewWaitingAfter,
				fmt.Sprintf("Tests passed on %s %s ago, and it still needs %s (%d so far).", ref, ago(since), approvals(p), p.Approvals), "")
		}
	}

	if noReviewer < 0 && len(waits) > 0 {
		why := noReviewerWhy(waits, noReviewerHere, ago) // sorts them, the longest first
		add(StartBlocked, f.Repo, waits[0].since, StartBlockedAfter, why, noReviewerFix(waits))
		out[len(out)-1].Refs = waitRefs(waits)
	}

	out = groupBehind(out, behind, ago)

	// CI that hasn't started is about the runners, not one pull request:
	// one item for the repository, dated by the pull request waiting
	// longest.
	notStarted, oldest, oldestPR := 0, time.Time{}, 0
	for _, p := range f.PRs {
		if p.Draft {
			continue
		}
		var since time.Time
		if !p.CIQueued.IsZero() && f.Now.Sub(p.CIQueued) >= CINotStartedAfter {
			since = p.CIQueued
		}
		if p.FailedEarly >= CINotStartedRuns && !p.FailedEarlySince.IsZero() && (since.IsZero() || p.FailedEarlySince.Before(since)) {
			since = p.FailedEarlySince
		}
		if since.IsZero() {
			continue
		}
		// CI seen moving, or "CI is fixed" pressed, since then: count
		// again from then.
		if !f.CICleared.IsZero() && !since.After(f.CICleared) {
			if since = f.CICleared; f.Now.Sub(since) < CINotStartedAfter {
				continue
			}
		}
		notStarted++
		if oldest.IsZero() || since.Before(oldest) || (since.Equal(oldest) && p.Number < oldestPR) {
			oldest, oldestPR = since, p.Number
		}
	}
	if notStarted > 0 {
		add(CINotStarted, "", oldest, 0,
			fmt.Sprintf("CI hasn't started for %d %s for %s (oldest: PR #%d).", notStarted, wording.Plural(notStarted, "pull request", "pull requests"), ago(oldest), oldestPR), "")
	}

	for _, c := range f.Claims {
		add(ClaimQuiet, c.Task, c.LastNews, ClaimQuietAfter,
			fmt.Sprintf("%s is held by %s, which is %s.", c.Task, c.Agent, QuietFor(f.Now.Sub(c.LastNews))), "")
	}

	ready := 0
	for _, t := range f.Tasks {
		if t.Ready {
			ready++
			continue
		}
		if len(t.After) == 0 {
			continue
		}
		var refs []string
		var done time.Time
		all := true
		for _, d := range t.After {
			if !d.Done {
				all = false
				break
			}
			refs = append(refs, d.Ref)
			done = latest(done, d.DoneAt)
		}
		if !all {
			continue
		}
		if done.IsZero() {
			done = f.Now // done, but not known since when
		}
		add(WaitingDone, t.Ref, done, WaitingDoneAfter,
			fmt.Sprintf("%s waits for %s, which %s done, but it isn't ready to hand out.", t.Ref, wording.AndList(refs), isAre(len(refs))), "")
	}

	if ready > 0 {
		tasks := fmt.Sprintf("%d %s ready", ready, wording.Plural(ready, "task is", "tasks are"))
		// Nobody is missed before there was a task.
		since := func(t time.Time) time.Time {
			if t.IsZero() {
				return t // not known
			}
			return latest(t, f.ReadySince)
		}
		asked := since(firstKnown(f.LastAsked, f.WatchedSince))
		noAgentWhy := fmt.Sprintf("%s, and no agent has asked for work for %s.", tasks, ago(asked))
		merged := since(lastMerge(f))
		noMergesWhy := fmt.Sprintf("%s, and nothing has merged for %s.", tasks, ago(merged))
		pauseFix := ""
		if f.Paused != PauseNone {
			// The pause is why: no builder is started, so nothing asks or merges.
			pauseFix = resumeFix(f.Paused)
			noAgentWhy += " No builder is started while " + pausedWords(f.Paused)
			noMergesWhy += " No builder is started while " + pausedWords(f.Paused)
		}
		for _, h := range f.Held {
			if h.Code == heldMergeLimit && f.Paused == PauseNone {
				// The limit is why: no builder is started while pull
				// requests wait to land, so nothing asks (#6657).
				pauseFix = heldFix(h, f.Now)
				noAgentWhy += " " + h.Why
				noMergesWhy += " " + h.Why
				break
			}
		}
		add(NoAgent, "", asked, NoAgentAfter, noAgentWhy, pauseFix)
		add(NoMerges, "", merged, NoMergesAfter, noMergesWhy, pauseFix)
	}

	for i, h := range f.Held {
		switch h.Code {
		case heldCINotStarted:
			continue // the ci_not_started item already says it
		case heldBudgetNear:
			continue // nothing is held yet: only the notifications say it
		case heldReviewNotCounted:
			if h.PR != "" {
				add(ReviewNotCounted, "PR "+h.PR, h.Since, 0, h.Why, reviewNotCountedFix(h.PR))
				continue
			}
		case heldNoChanges:
			if h.PR != "" {
				add(NoChanges, "PR "+h.PR, h.Since, 0, h.Why, NoChangesFix)
				continue
			}
		case heldWaitsForMain:
			if h.PR != "" {
				add(Held, "PR "+h.PR, h.Since, 0, h.Why, waitsForMainFix(h.PR))
				continue
			}
		case heldSendBackRounds:
			if h.PR != "" {
				add(SendBackRounds, "PR "+h.PR, h.Since, 0, h.Why, sendBackRoundsFix(h.PR))
				continue
			}
		case heldPersonPushes, heldForPerson, heldStartApproved, heldApprovedNoLine, heldReviewStands, heldChangesAnswered:
			if listed[h.PR] {
				continue // the pull request's own item already says it
			}
		case heldNoLauncher:
			if i == noReviewer && len(waits) > 0 {
				add(StartBlocked, f.Repo, h.Since, StartBlockedAfter, noReviewerWhy(waits, h.Why, ago), startBlockedFix(h.Role))
				out[len(out)-1].Refs = waitRefs(waits)
				continue
			}
			add(StartBlocked, f.Repo, h.Since, StartBlockedAfter, h.Why, startBlockedFix(h.Role))
			continue
		}
		why, fix := h.Why, heldFixPaused(h, f.Now, f.Paused)
		if h.Code == heldStartApproved && person[h.PR] {
			fix = startApprovedItemFix(true, f.Repo)
		}
		if w, x, ok := startsCountAsOne(h, needsTwo[h.PR], f.Repo, person[h.PR]); ok {
			// Mergepace's own starts can never meet its rule (#1778).
			why, fix = w, x
		}
		if add(Held, f.Repo, h.Since, HeldAfter, why, fix) && h.PR != "" {
			// It is about this pull request: Needs you lists it with the
			// pull request's own line, not as a second problem (#1810).
			out[len(out)-1].Refs = []string{"PR " + h.PR}
		}
	}
	out = groupPaused(out, f, ago)

	out = append(out, askedItems(f)...)
	out = append(out, unreadItems(f)...)
	out = append(out, notTaskItems(f)...)
	out = append(out, doneElsewhereItems(f)...)
	out = append(out, issueDoneItems(f)...)
	out = append(out, pullBlocksItems(f)...)
	out = append(out, flakyItems(f)...)
	have := map[string]bool{}
	for _, it := range out {
		have[it.Ref] = true
	}
	out = append(out, notMineItems(f, have)...)
	out = append(out, handoffPendingItems(f)...)
	out = append(out, noCIItems(f)...)
	out = append(out, ciBlockedItems(f)...)

	out = groupChains(out, f.PRs)

	slices.SortStableFunc(out, func(a, b Item) int {
		if (a.Kind == MainRed) != (b.Kind == MainRed) {
			if a.Kind == MainRed {
				return -1
			}
			return 1
		}
		// Flaky tests only report: they come after everything that holds
		// work.
		if (a.Kind == FlakyTest) != (b.Kind == FlakyTest) {
			return cmp.Compare(boolInt(a.Kind == FlakyTest), boolInt(b.Kind == FlakyTest))
		}
		if a.Kind == FlakyTest {
			return 0 // the most often flaky first, as flakyItems made them
		}
		// The item that stands for the heads waiting for a reviewer comes
		// next: it says why each of them waits.
		if sa, sb := a.Kind == StartBlocked && len(a.Refs) > 0, b.Kind == StartBlocked && len(b.Refs) > 0; sa != sb {
			if sa {
				return -1
			}
			return 1
		}
		return a.Since.Compare(b.Since) // stuck longest first
	})
	if len(out) > MaxItems {
		out = out[:MaxItems]
	}
	return out
}

// groupBehind makes one approved_not_merged item of two or more held behind
// the same holder (behind: holder to indexes in out): Ref and Since are the
// oldest one's, Refs are all of them, oldest first, and Fix is the oldest
// one's. A holder with one item leaves it as it is.
func groupBehind(out []Item, behind map[string][]int, ago func(time.Time) string) []Item {
	drop := map[int]bool{}
	for holder, idx := range behind {
		if len(idx) < 2 {
			continue
		}
		members := make([]Item, len(idx))
		for i, j := range idx {
			members[i] = out[j]
		}
		slices.SortStableFunc(members, func(a, b Item) int { return a.Since.Compare(b.Since) })
		g := members[0]
		for _, m := range members {
			g.Refs = append(g.Refs, m.Ref)
		}
		g.Why = fmt.Sprintf("%d approved pull requests wait behind %s (oldest %s).", len(members), holder, ago(g.Since))
		// The group stands where its first member stood; the rest go.
		out[idx[0]] = g
		for _, j := range idx[1:] {
			drop[j] = true
		}
	}
	if len(drop) == 0 {
		return out
	}
	kept := out[:0:0]
	for i, it := range out {
		if !drop[i] {
			kept = append(kept, it)
		}
	}
	return kept
}

// lastMerge is when something last merged: the newest merge event; with
// none, the oldest event (nothing merged since then); with no events,
// WatchedSince. Zero when nothing is known.
func lastMerge(f Facts) time.Time {
	var last, oldest time.Time
	for _, e := range f.Events {
		if e.Kind == events.PRMerged {
			last = latest(last, e.At)
		}
		if e.Kind != events.Flaky && (oldest.IsZero() || e.At.Before(oldest)) { // flaky events may be kept from days back
			oldest = e.At
		}
	}
	return firstKnown(last, oldest, f.WatchedSince)
}

// approvals is what p still needs: "a reviewer agent's approval", "2
// reviewer agents' approvals", "1 person's approval", "2 people's
// approvals".
func approvals(p PR) string {
	n := max(p.Needed, 1)
	if p.Needs == NeedsPeople {
		if n == 1 {
			return "1 person's approval"
		}
		return fmt.Sprintf("%d people's approvals", n)
	}
	if p.RulesWait {
		return "a reviewer agent's answer to a rule"
	}
	if n == 1 {
		return "a reviewer agent's approval"
	}
	return fmt.Sprintf("%d reviewer agents' approvals", n)
}

// Duration says d in plain words: wording.Duration, the one format.
func Duration(d time.Duration) string { return wording.Duration(d) }

// QuietFor is how a claim whose agent hasn't been heard from for d reads
// everywhere: "quiet for 1 h". Stuck now, Working now and Agents all use it,
// with Quiet to decide when.
func QuietFor(d time.Duration) string { return "quiet for " + Duration(d) }

// Quiet reports whether a claim whose agent was last heard from at last
// counts as quiet at now (ClaimQuietAfter or more).
func Quiet(last, now time.Time) bool {
	return !last.IsZero() && now.Sub(last) >= ClaimQuietAfter
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// firstKnown is the first time that isn't zero.
func firstKnown(ts ...time.Time) time.Time {
	return cmp.Or(ts...)
}
