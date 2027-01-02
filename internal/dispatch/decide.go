// Package dispatch decides which agents Mergepace starts for a repository.
//
// Decide is a pure function: it reads only the Facts it is given (the time
// included) and returns the starts to make. Gathering the facts and calling
// the launchers happen elsewhere, so the rules can be tested on their own.
// Design: docs/design/launch/README.md ("When Mergepace starts an agent").
package dispatch

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/pace"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/wording"
)

// FixMainTask is the ref of the "fix main" task Mergepace makes while main
// is broken.
const FixMainTask = "mergepace:fix-main"

// CallInWindow is how long a start may take to call Mergepace before it
// stops counting as pending, and how long a reviewer counts as running after
// its last call.
const CallInWindow = 10 * time.Minute

// FloorSpacing is how far apart builders for new work start while a
// repository is below its "Fewest" agents setting (#505).
const FloorSpacing = time.Minute

// hint ends every start reason: the text is only a hint for the agent.
const hint = "Check with Mergepace before you act."

// Role is the kind of agent a launcher starts.
type Role string

// Roles.
const (
	RoleBuilder  Role = "builder"
	RoleReviewer Role = "reviewer"
	RolePlanner  Role = "planner"
	// RoleImprover reads the team report and files issues (launch design,
	// "Improver").
	RoleImprover Role = "improver"
	// RoleQA uses the app like a person and files bug issues (launch
	// design, "QA tester").
	RoleQA Role = "qa"
	// RoleSecurity reviews what merged for security problems and sends its
	// findings to Mergepace only (launch design, "Security reviewer").
	RoleSecurity Role = "security"
	// RoleTriage reads an issue someone without write access opened and
	// sends Mergepace one note about it; it writes nothing on the code host
	// (launch design, "Triage").
	RoleTriage Role = "triage"
)

// Rule names the rule that made a start.
type Rule string

// Rules, in the order Decide applies them.
const (
	RuleFixMain Rule = "fix_main"
	RuleReview  Rule = "review"
	// RuleReviewKind starts a reviewer of one kind (docs/design/kinds,
	// "Who reviews what"; StartRequest.Kind) beside the general one, for
	// a head whose changes call that kind. It never takes the head's
	// hand-out and, until approvals carry the kind, it can't approve.
	RuleReviewKind Rule = "review_kind"
	// RulePlanner (rule 3b) starts a planner to answer a question on an
	// issue or pull request (launch design, "The planner role").
	RulePlanner Rule = "planner"
	// RulePlan (rule 3b too) starts a planner to turn an issue a person
	// with write access labelled with the plan label into task issues
	// (launch design, "The planner role", `questions_and_plans` and up).
	RulePlan Rule = "plan"
	// RuleIdea (rule 3b too) starts a planner to decide an issue an
	// account with write access opened with, or gave, the idea label
	// (launch design, "A ready-made team" part 4, `ideas: decide` with the
	// planner at `all`): Task is the issue ("#N").
	RuleIdea Rule = "idea"
	// RuleFollowUps (rule 3b too) starts a planner to file the follow-ups
	// of a merged pull request (launch design, "Mergepace runs the team"
	// part 4, `all`): Task is the pull request ("#N").
	RuleFollowUps Rule = "follow_ups"
	// RuleRunway (rule 3b too) starts a planner when the free tasks run low:
	// fewer than the pace target (the agents Mergepace wants working now),
	// so nobody waits for a scheduled planner run to get new build tasks.
	// It has no task: it is for the whole repository.
	RuleRunway Rule = "runway"
	// RulePaths (rule 3b too) starts a planner to write the Paths of a task
	// that has none (Paths optional, #6186): Task is the task's ref.
	RulePaths   Rule = "paths"
	RuleMerge   Rule = "merge"
	RuleChanges Rule = "changes"
	// RuleCIFailing starts a builder to fix an agent's pull request whose
	// CI failed on its head (owner, 2026-11-05: red CI shouldn't stall).
	RuleCIFailing Rule = "ci_failing"
	// RuleConflict starts a builder to merge the base into an agent's pull
	// request whose head has a merge conflict with it (#536): the git host runs
	// no CI on such a pull request, so nothing else would start one.
	RuleConflict Rule = "conflict"
	// RuleChecks starts a builder to run the agent checks on the head of an
	// approved agent pull request whose tests pass and which waits only for
	// those checks, with nobody on it, and to report them (report_checks)
	// (#5607). Nothing is looser: the checks still have to pass on that head.
	RuleChecks  Rule = "checks"
	RuleNewWork Rule = "new_work"
	// RuleImprover (rule 7a) starts an improver: its period has passed and
	// a pull request merged or a Stuck now item appeared since its last
	// start (launch design, "Improver"). It counts as new work.
	RuleImprover Rule = "improver"
	// RuleQA (rule 7b) starts the QA tester: after a successful deploy of
	// the default branch, or once a day, as the repository's qa setting
	// says (launch design, "QA tester"). It counts as new work.
	RuleQA Rule = "qa"
	// RuleSecurity (rule 7c) starts the security reviewer: once after a
	// merge that touched risky files (one per burst), or once a week if
	// anything merged, as the repository's security setting says (launch
	// design, "Security reviewer"). It counts as new work.
	RuleSecurity Rule = "security"
	// RuleTriage (rule 7d) starts the triage agent for an issue someone
	// without write access opened, one at a time and at most triage_daily a
	// day, as the repository's triage setting says (launch design,
	// "Triage"). Its start names the issue (StartRequest.Task). It counts
	// as new work.
	RuleTriage Rule = "triage"
)

// RuleRole is a start rule and the role of the agents it starts.
type RuleRole struct {
	Rule Rule
	Role Role
}

// Rules is every rule Decide starts agents by, in the order it applies
// them, with the role each starts: start_info's why.rule is one of these,
// so each role's text (internal/prompts) says what to do for each of its
// rules. A new rule goes here too (TestRulesListsEveryRule).
func Rules() []RuleRole {
	return []RuleRole{
		{RuleFixMain, RoleBuilder},
		{RuleReview, RoleReviewer},
		{RuleReviewKind, RoleReviewer},
		{RulePlanner, RolePlanner},
		{RulePlan, RolePlanner},
		{RuleIdea, RolePlanner},
		{RuleFollowUps, RolePlanner},
		{RuleRunway, RolePlanner},
		{RulePaths, RolePlanner},
		{RuleMerge, RoleBuilder},
		{RuleChanges, RoleBuilder},
		{RuleCIFailing, RoleBuilder},
		{RuleConflict, RoleBuilder},
		{RuleChecks, RoleBuilder},
		{RuleImprover, RoleImprover},
		{RuleQA, RoleQA},
		{RuleSecurity, RoleSecurity},
		{RuleTriage, RoleTriage},
		{RuleNewWork, RoleBuilder},
	}
}

// Facts is everything Decide needs. Now is the only clock it reads.
type Facts struct {
	Now time.Time
	RepoFacts
	StartFacts
}

// RepoFacts describes the repository: main, tasks, pull requests and pace.
type RepoFacts struct {
	// Repo is the repository as owner/name, used in start reasons.
	Repo string
	// MainRed is true while the main branch is broken.
	MainRed bool
	// RecoveryFix maps a pull request to the head recovery asked a fixer
	// for, for one dispatcher run. Rule ci_failing then starts one builder
	// for that head if it has a try left in all (MaxFixTriesPerHead), even
	// when the round for this base is used up; every other hold applies.
	RecoveryFix map[int]string
	// RecoveryStart, when set, is a recovery check asking for one start in
	// the recovery role through the connection it names
	// (decide_recovery_start.go, #171).
	RecoveryStart *RecoveryAsk
	// FixMainLauncher is the ID of the launcher that started the agent the
	// fix-main task is kept for (the one whose merge broke main) while that
	// agent isn't running; "" otherwise. The fixer is started through it
	// when it is usable (StartFacts.BuilderLaunchers).
	FixMainLauncher string
	// MainHead is the commit main is red on ("" when not known): fix-main
	// starts are counted per head (#6581).
	MainHead string
	// FixMainHeld is true while someone holds the FixMainTask task.
	FixMainHeld bool
	// FixMainRefused, while MainRed, are the open pull requests that say
	// they fix main but that Mergepace's records don't count as the fix
	// (route.MainState.Unrecognised, #3061): they don't hold the task and
	// the merge brake refuses them, so each is named in Held.
	FixMainRefused []int
	// MainRunnerLost, while MainRed, names the failed run on main (its
	// link, or "run <ID>") when main is red only because CI lost its
	// runners: the code is fine, so no fixer is started; a person re-runs
	// the run. Empty otherwise.
	MainRunnerLost string
	// MainDeployOnly, while MainRed, is true when every failing run on main
	// is a deploy workflow, not a test run (route.Status.MainDeployOnly):
	// the code may be fine, so no fixer is started. False once a deploy
	// fails again: it is then fixed like a failing test run.
	MainDeployOnly bool
	// MainCIRunning, while MainRed, is true when CI is still running on
	// main: on a newer commit than the failing run's (it may be the fix,
	// #1482), or a re-run of the failing run (it may pass, #1932). No
	// fixer is started until it ends. Main's merge brake is unchanged.
	MainCIRunning bool
	// PaceTarget is how many agents should work now (from pace.Next).
	PaceTarget int
	// FixPaceReached is true when a claim for a fix (a pull request's
	// review changes, failing CI, conflict or checks) would be refused with
	// pace_reached right now: route.Router's start check with a green main,
	// as claim_task answers it (route.Status.FixPaceReached). No fix start
	// is made then: its agent would find nothing (#6493). False when not
	// known: today's behaviour.
	FixPaceReached bool
	// ClaimRoom is how many more agents could claim one after the other
	// before one is refused with pace_reached (route.Status.ClaimRoom).
	// Builders that are on their way and hold no claim yet take these
	// places first; no builder is started for new work past them. 0 without
	// FixPaceReached: not known, nothing waits for it.
	ClaimRoom int
	// ActiveAgents is how many agents hold claims. It stays claims only,
	// on purpose (#680): pace and new-work starts count claims, as before.
	// The repository page and repo_status show every running agent instead
	// (route.Status.Running, which uses StartRunning): only what is shown
	// counts starts.
	ActiveAgents int
	// MaxAgents is the repository's "Most agents at once" setting
	// (pace.max_agents): a pace target at it that holds a free task is
	// HeldMostAgents, not normal pacing (#1465). 0: not known.
	MaxAgents int
	// MinAgents is the repository's "fewest agents at once" setting: below
	// it, a builder for new work is started without waiting for a merge
	// (still one per run).
	MinAgents int
	// DailyStarts is the repository's daily start budget (the "Starts a
	// day" setting); 0 means DefaultBudget.
	DailyStarts int
	// FreeTask is true when next_task would hand out a task.
	FreeTask bool
	// NothingStartable says why no builder is started when ready tasks
	// exist but next_task would hand out none of them ("Nothing to start: 4
	// tasks wait for an Allow, 5 for files of PR #4596"); empty when there
	// are none or a task is free (#4631).
	NothingStartable string
	// FreeTasks is how many tasks next_task would hand out now. 0 while
	// FreeTask is true counts as one: never more starts than tasks known.
	FreeTasks int
	// FreeTiers is FreeTasks by tier (#3981): the free tasks that could be
	// claimed together, per tier of agent they need. Nil when not known:
	// then only FreeTasks caps the starts.
	FreeTiers map[Tier]int
	// StartHeld is how many of FreeTiers' tasks, by tier, are held for a
	// start on its way: next_task hands them to no other agent (#6034).
	StartHeld map[Tier]int
	// StoppedRuns are the start IDs of the runs that stopped before their
	// task was done (out of credits, a time limit, a crash), for the free
	// tasks they left: such a builder does no work any more, so it never
	// holds back the one that takes its task over (stopped).
	StoppedRuns []string
	// FirstConnection is, per tier, the connection the first free task of
	// that tier goes to first, and the kind of work that names it
	// (FirstConnections; docs/design/kinds/builders.md, "These agents
	// first"). No entry: any connection, as before.
	FirstConnection map[Tier]KindConnection
	// AgentPulls is how many agent pull requests are open. With none, a
	// builder start whose run has ended opened no pull request that is
	// still waiting, so it doesn't hold the next builder (#1417).
	AgentPulls int
	// FreeTaskTier is the tier of that task (#82); empty means standard.
	FreeTaskTier Tier
	// LastMerge is when the last pull request merged; zero if none is known.
	LastMerge time.Time
	// WaitingReview lists pull requests whose CI passed on Head, whose
	// rules need a reviewer agent, and that still need that approval for Head.
	WaitingReview []PRHead
	// WaitingKinds lists pull requests whose rules allow them but that
	// wait for a needed kind of reviewer's approval of Head (#1234;
	// docs/design/kinds/README.md, "Approving"): only the reviewers of
	// those kinds are started for them (reviewKinds), never the general one.
	WaitingKinds []PRHead
	// KindsStay are, by pull request, the kinds whose approval of an
	// earlier commit still stands on its head (#1235): none of their files
	// changed since, so they aren't started again for it.
	KindsStay map[int][]string
	// Kinds are the kinds of reviewers in force for the repository
	// (levels.Kinds, docs/design/kinds): each head in WaitingReview whose
	// Changes call one gets a reviewer of that kind too. None: no kind
	// reviewer is started.
	Kinds []reviewkinds.Kind
	// Previews are, by pull request, the saved preview of the head it
	// waits with (deploy.Preview, #1523), filled only while Try the app is
	// in force: its reviewer waits while one of that exact commit is still
	// being made (deploy.Preview.Waits). None: it starts at once.
	Previews map[int]deploy.Preview
	// UnreadTask lists pull requests that would wait for a reviewer but
	// whose task couldn't be read this run, so they are left out of
	// WaitingReview (no reviewer starts for them); each gets a hold line
	// naming it, and the next run reads the task again. Each says whether
	// it is the fix-main pull request (#821); all are named, as reviews go
	// on while main is broken (#3939).
	UnreadTask []UnreadPR
	// StartApproved lists pull requests that wait for a reviewer agent
	// on Head, which a reviewer Mergepace started already approved: a
	// reviewer started again would count as the same reviewer (two start
	// IDs of one name are one reviewer, #1484), so none is started and
	// each gets a HeldStartApproved hold saying what to do (#1494). They
	// are not in WaitingReview. All are named, as for UnreadTask.
	//
	// An entry whose ApprovedThrough names every launcher those runs came
	// through gets its next reviewer through another usable reviewer
	// launcher instead, when there is one (StartFacts.ReviewerLaunchers,
	// #2879): a run of another launcher is another reviewer. Each launcher
	// is started at most once for a head.
	StartApproved []PRHead
	// ApprovedThrough are, by pull request, the IDs of the launchers whose
	// reviewer runs approved its StartApproved head (#2879). A pull
	// request missing here (one of them couldn't be told) gets no other
	// launcher (fail closed: it is held as before).
	ApprovedThrough map[int][]string
	// ReadyToMerge lists unmerged pull requests whose rules say the agent
	// merges and whose CI passed on Head.
	ReadyToMerge []PRHead
	// ChangesRequested lists pull requests whose newest review asked for
	// changes.
	ChangesRequested []ChangeRequest
	// SendBack lists pull requests whose head fails a principle set to
	// Send back (#3471): rule 5 sends a builder back to them as it does for
	// a review that asked for changes.
	SendBack []SendBack
	// CIFailing lists agents' pull requests whose CI failed on their head.
	CIFailing []CIFailure
	// CIFailedAt is when CI last failed on each pull request, from the
	// recent ci_failed events (CIFailedSince): rule 6 reads it to tell when
	// the re-run a builder's flaky report asked for ended (#6561). The
	// Runner fills it when it is nil and such a re-run is among
	// ReviewEvents; missing counts as not ended, until FlakyRerunWait.
	CIFailedAt map[int]time.Time
	// Flaky lists the jobs that failed and then passed on one commit of
	// the default branch in the last FlakyWindow, and MainFailed the jobs
	// failing on main now (none: not read): they add "flaky before" to a
	// fixer's start text. Failed on a CIFailure does the same for rule 6.
	// While main is red, MainFailed is also what a pull request's failure
	// is matched against: one whose failing tests all fail on main too
	// waits for main to be fixed (FailsAsMain, #4738).
	Flaky      []FlakyKnown
	MainFailed []FailedJob
	// Conflicts lists agents' pull requests whose head has a merge conflict
	// with their base.
	Conflicts []Conflict
	// ChecksMissing lists agents' approved pull requests whose tests pass
	// and which wait only for agent checks nobody reported on Head, with no
	// agent on them (#5607).
	ChecksMissing []ChecksMissing
	// ReviewParallel is the repository's "Reviewers at once" setting
	// (review.parallel); 0 means the default (settings.DefaultReviewParallel).
	ReviewParallel int
	// RunReviews is "Most reviews per run" in force (levels.Limits.RunReviews):
	// each reviewer run reviews up to this many pull requests, so rule 3
	// starts a reviewer only while the running ones won't reach the
	// waiting heads. 0 (not read) starts one per waiting head.
	RunReviews int
	// Handouts are the open review hand-outs (LiveHandouts): heads a
	// reviewer run already has.
	Handouts []Handout
	// ReviewEvents are the repository's hand-outs and the verdicts on them
	// (events.Log.KeptLonger, the events LiveHandouts reads). Rule 3 uses
	// them for reviewer starts without an open hand-out: a start that was
	// handed a head, or gave a verdict on it, no longer holds that head.
	ReviewEvents []events.Event
	// DoneChecks are the tasks builders gave back as already done that wait
	// for a reviewer's verdict (internal/alreadydone, #64), oldest first:
	// each gets a reviewer start of its own (doneChecks).
	DoneChecks []DoneCheck
	// ReviewCounts says which reviews in ReviewEvents count as a verdict
	// (the accounts the merge rules count). nil counts every review. The cap
	// on reviewer starts per head reads it (#3102).
	ReviewCounts ReviewCounts
	// CIHold, when set, says why CI not starting holds new work (Stuck
	// now's ci_not_started, for at most stuck.CIHoldFor): no builder for a
	// new task starts, while fixing, reviewing and merging go on.
	CIHold string
	// RunnerWait is the median time CI jobs waited for a runner over the
	// last 30 minutes (route.Status.RunnerWaitMinutes). Over
	// pace.RunnerWaitMax no builder for a new task starts, while fixing,
	// reviewing and merging go on. 0 when it isn't known or there is none:
	// today's behaviour.
	RunnerWait time.Duration
	// MergesPerHour is the merges an hour the code host's up-to-date rule
	// allows, when that is what holds PaceTarget down
	// (route.Status.MergesPerHour); 0 when merging isn't the limit. A builder
	// held by the target then says why (HeldMergeLimit).
	MergesPerHour int
	// OpenLimit is the limit on open agent pull requests (pace.OpenLimitOf;
	// the zero value is no limit): at or over it no builder for a new task
	// starts, whatever the pace target says, while fixing, reviewing and
	// merging go on. Every open pull request counts, reviewed or not.
	OpenLimit pace.OpenLimit
	// QuestionLabel is the repository's question label (tasks.question_label,
	// empty when off). Asked lists the tasks carrying it (refs as in
	// ChangeRequest.Task): a question on them isn't answered yet, so no
	// builder is started to fix their pull requests (its claim would be
	// refused) and the hold says so (#895). AskedUnread is true when that
	// list couldn't be read: then no fixer starts this run (fail closed).
	QuestionLabel string
	Asked         map[string]bool
	AskedUnread   bool
	// AskedPRs lists the pull requests that carry the question label
	// themselves (a builder asked on a pull request with no task, #1395):
	// no builder and no second reviewer of the same head is started for
	// them until the label is removed, as for a task in Asked.
	AskedPRs map[int]bool
	// TaskForPerson lists the tasks (refs in lower case, as ChangeRequest.Task)
	// whose text says "For: a person" (#1985): no builder is started to fix
	// their pull requests (changes, failing tests, a conflict, missing
	// checks), and Needs you says the pull request is the person's to fix
	// (HeldForPerson, #1986). TaskForPersonUnread is true when the tasks
	// couldn't be read: then no fixer starts this run (fail closed). A fix
	// for a red main is never held back.
	TaskForPerson       map[string]bool
	TaskForPersonUnread bool
	// AfterPRs lists the pull requests that wait for other tasks (an
	// "After: #N" line in their description), with what they wait for
	// ("#129"): no fixer or reviewer is started for them until each is
	// merged or closed (#132). See waitsForAfter.
	AfterPRs map[int]string
	// NotOwned lists the pull requests Mergepace's own App opened that
	// need a builder but that no builder may own (not a hand-off on
	// record): each gets a HeldNotOwned hold, no start (#228).
	NotOwned []int
	// NotOwnedBot is the same for pull requests any other account opened
	// that no builder may own (a dependency bot's that agents.authors
	// doesn't list): the same HeldNotOwned hold with its own sentence (#927).
	NotOwnedBot []int
	// PlannerLevel is the planner setting in force (config.Config.
	// PlannerLevel: one Mergepace can't read is "off"); PlannerDaily is the
	// most planner starts a day (PlannerDailyStarts, 0: the default).
	// Questions lists the issues and pull requests with the question label
	// and a "Question:" comment from an account with write access, with
	// when the newest one was written (refs and times only, never text);
	// QuestionsUnread is true when they couldn't all be read: then no
	// planner starts this run (fail closed).
	PlannerLevel string
	PlannerDaily int
	// PlannerSeen are the times tasks were first seen in the ready list
	// (task_seen events) over the last BudgetWindow, oldest first. A
	// planner start counts toward PlannerDaily only when none falls while
	// its run lasted (plannerCounts): a run that wrote tasks is not used up.
	// PlannerSeenUnread is true when they couldn't be read: then every
	// planner start counts, as before (fail closed).
	PlannerSeen       []time.Time
	PlannerSeenUnread bool
	// PlannerChanges are the times something a planner could plan from
	// changed (a pull request merged or reopened, a task added, changed,
	// removed or done, an issue closed), from saved events over the last
	// BudgetWindow. After a runway run that wrote no task, the next waits for
	// one later than that run's end (runwayWaitsForChange).
	// PlannerChangesUnread is true when they couldn't be read: then that
	// next run waits (fail closed).
	PlannerChanges       []time.Time
	PlannerChangesUnread bool
	Questions            []PlannerQuestion
	QuestionsUnread      bool
	// Plans lists the issues whose plan label was last added by an account
	// with write access, with when it was added (refs and times only);
	// PlansUnread is true when they couldn't all be read: then no plan
	// starts this run (fail closed). Both are read only at
	// questions_and_plans and up.
	Plans       []PlannerQuestion
	PlansUnread bool
	// PlanStarts are the repository's plan starts (RulePlan) made since
	// PlanStartsFrom, older ones than StartFacts.Starts holds included, so
	// a plan label added more than a day ago is planned once whatever its
	// age. A label added before PlanStartsFrom (or, when it is zero, before
	// the day StartFacts.Starts covers) can't be checked, so it starts
	// nothing (fail closed).
	PlanStarts     []Start
	PlanStartsFrom time.Time
	// IdeasLevel is the ideas setting in force (config.Config.IdeasLevel:
	// one Mergepace can't read is "ask"). Only at decide, with the planner
	// at all, are idea issues decided by a planner. Ideas lists then the
	// issues whose idea label was last added by an account with write
	// access, with when it was added (refs and times only); IdeasUnread is
	// true when they couldn't all be read: then no idea start is made this
	// run (fail closed). IdeaStarts and IdeaStartsFrom are the idea starts
	// (RuleIdea) older than StartFacts.Starts holds and from when they are
	// all known, as FollowUpStarts and FollowUpStartsFrom: an idea labelled
	// before that starts nothing, so an idea gets one start at most and a
	// restart never repeats it. (Older starts are read from when the label
	// was last added, so a label a person adds again more than a day after
	// the start is read as a new request.)
	IdeasLevel     string
	Ideas          []PlannerQuestion
	IdeasUnread    bool
	IdeaStarts     []Start
	IdeaStartsFrom time.Time
	// FollowUps lists, at all, the merged pull requests with open
	// follow-ups (refs "#N" and when each merged; never text);
	// FollowUpsUnread is true when they couldn't be read: then no
	// follow-up start is made this run (fail closed). FollowUpStarts and
	// FollowUpStartsFrom are the follow-up starts (RuleFollowUps) older
	// than StartFacts.Starts holds and from when they are all known, as
	// PlanStarts and PlanStartsFrom: a merge before that starts nothing.
	FollowUps          []PlannerQuestion
	FollowUpsUnread    bool
	FollowUpStarts     []Start
	FollowUpStartsFrom time.Time
	// WaitingFollowUps is how many open follow-up issues have waited so
	// long with no label that no agent will take them, at most
	// MaxWaitingFollowUps (route.Router.WaitingFollowUps); 0 when not known.
	WaitingFollowUps int
	// PathsHeld are the ready tasks with no Paths that the router holds
	// while a planner can write them (route Queued.WaitsForPaths: refs and
	// when each was written; never text). A task is held for an hour at
	// most, so the last day's starts (Starts) know every start made for it.
	// PathsUnread is true when they couldn't be read: then no paths start is
	// made this run (fail closed).
	PathsHeld   []PlannerQuestion
	PathsUnread bool
	// ImproverLevel is the improver setting in force (config.Config.
	// ImproverLevel: one Mergepace can't read is "off"); ImproverDaily is
	// the most improver starts a day (ImproverDailyStarts, 0: the
	// default). ImproverLast is the time of the repository's newest
	// improver start of any age (zero: none known); ImproverMergedAt is
	// when a pull request last merged and ImproverStuckAt when the newest
	// Stuck now item began (zero: none known). ImproverUnread is true when
	// they couldn't be read: then no improver starts this run (fail
	// closed). Times only, never text.
	ImproverLevel    string
	ImproverDaily    int
	ImproverLast     time.Time
	ImproverMergedAt time.Time
	ImproverStuckAt  time.Time
	ImproverUnread   bool

	// QALevel is the qa setting in force (config.Config.QALevel: one
	// Mergepace can't read is "off"). QAAddress is the app's address the
	// QA tester is told: qa_url, else the deploy fact's environment
	// address, "" when there is none (then no QA tester starts and Team
	// asks for the address). QADeployedAt is when the deploy fact says the
	// default branch's newest commit was deployed (zero: not deployed or
	// not known). QALast is the time of the repository's newest QA start
	// of any age within a day or more (zero: none known); QAUnread is true
	// when the starts couldn't be read: then none starts this run (fail
	// closed). Mergepace never opens QAAddress itself.
	QALevel      string
	QAAddress    string
	QADeployedAt time.Time
	QALast       time.Time
	QAUnread     bool

	// SecurityLevel is the security setting in force
	// (config.Config.SecurityLevel: one Mergepace can't read is "off").
	// SecurityRiskyAt is when the newest merge that touched risky files
	// (or whose files weren't known) was recorded, SecurityMergedAt when
	// the newest merge of any kind was, SecurityLast the time of the
	// repository's newest security start within the lookback (zero:
	// none); SecurityUnread is true when they couldn't be read: then none
	// starts (fail closed).
	SecurityLevel    string
	SecurityRiskyAt  time.Time
	SecurityMergedAt time.Time
	SecurityLast     time.Time
	SecurityUnread   bool

	// TriageLevel is the triage setting in force (config.Config.
	// TriageLevel: one Mergepace can't read is "off"); TriageDaily is the
	// most triage starts a day (TriageDailyStarts, 0: the default).
	// TriageAsked lists the issues people without write access opened, as
	// saved when the code host reported them (events.TriageAsked), oldest
	// first, without those already triaged by a start older than Starts
	// hold or closed since; TriageUnread is true when they couldn't be
	// read: then none starts (fail closed). Numbers only, never text.
	TriageLevel  string
	TriageDaily  int
	TriageAsked  []int
	TriageUnread bool
	// FilesHeld lists, by pull request, what holds the files its fixer
	// would claim: another agent's claim or another open pull request, as
	// route.Router.FilesBusy (the check claim_task makes) says. A builder
	// started then would be refused its claim, so none starts until it
	// clears and the hold says what holds them (#973). FilesUnread lists
	// the pull requests for which that couldn't be read: no fixer starts
	// for them this run (fail closed), while the others' fixers still may.
	FilesHeld   map[int]string
	FilesUnread map[int]bool
	// Claimed lists the tasks of the live claims, in lower case: a fixer
	// refused its claim because one of them held a file it needed
	// (Start.HeldClaim) waits until that claim ends (#4393). nil: not
	// read, so every such claim counts as live (fail closed).
	Claimed map[string]bool
	// ForPerson lists, in lower case, the tasks of the pull requests a
	// fixer may be started for that are held for a person now
	// (route.Router.HeldForPerson): a fixer refused its claim for that
	// (Start.HeldPerson) waits until the task is allowed or its Paths line
	// corrected (#4393). nil: not read, so every such task counts as held
	// (fail closed).
	ForPerson map[string]bool
	// NoChanges lists the pull requests whose current head the code host
	// says changes no files (its work is already on the base branch). No
	// builder is started to fix CI or requested changes on them: there is
	// nothing to fix, and a person closes them (#1135). A pull request whose
	// count couldn't be read isn't listed, so builders start as before. A
	// new head is read again, so a push that changes files ends the hold.
	NoChanges map[int]bool
	// Claiming lists the starts (by start ID, lower case) whose agent holds
	// a live claim in the repository: the agent's name ends with the start
	// ID (launcher.StartIDFromAgent). A fixer that holds a claim is still on
	// its way however long it works between calls; once its claim lapses or
	// is given back, the CallInWindow rule applies again (#880).
	Claiming map[string]bool
	// WatchdogStart: the watchdog (internal/watchdog, its idle team rule)
	// asks for one builder for the free tasks: none is working and none
	// started for a while. The builder is started as for new work, past the
	// holds that wait for an earlier builder (one per merge, a minute
	// apart, a builder that hasn't taken a task yet), never past a pause,
	// a budget, a limit, the pace target or a missing launcher. Its reason
	// carries WatchdogMark, so its start is known from the saved starts.
	WatchdogStart bool
	// WatchdogHolds are the watchdog's lines for held: a clash it named,
	// or a line for a person when its self-heal didn't help (HeldWatchdog).
	WatchdogHolds []string
}

// WatchdogMark is in the reason of every builder the watchdog started
// (RepoFacts.WatchdogStart), word for word from #3950.
const WatchdogMark = "watchdog: ready work and no agent"

// NoReasonWhy is the held line of a run that started nothing while a task
// was free and named no reason (HeldNoReason), word for word from #3938.
const NoReasonWhy = "Mergepace couldn't say why no agent started"

// PlannerQuestion is an issue or pull request waiting for a planner: its
// ref (as in ChangeRequest.Task) and when the newest "Question:" comment
// from an account with write access was written, or, in Plans, when the
// plan label was added by one.
type PlannerQuestion struct {
	Ref string
	At  time.Time
}

// MaxPlannerStartsPerIssue is how many planner starts one issue gets; after
// that the planner's role text says "Needs a person" and none starts.
const MaxPlannerStartsPerIssue = 2

// PlanEvery is how often one issue may get a plan start at most.
const PlanEvery = 24 * time.Hour

// NoPlannerWhy is the hold while the planner is on and no launcher serves
// it.
const NoPlannerWhy = "No agent can plan: turn on the planner role for a connection."

// Conflict is an agent's pull request whose Head has a merge conflict with
// its base branch Base.
type Conflict struct {
	PR   int
	Head string
	Base string
	// Moved is true when there is no conflict: the pull request is held
	// only because Base moved under it in its folders, and its branch
	// needs updating so CI runs on the merged result (#3806).
	Moved bool
	// Abandoned is true for an agent's draft pull request nobody has worked
	// on for the length of a claim and whose task nobody holds: a builder
	// continues that branch (no second pull request, #4285).
	Abandoned bool
	// Train, when set, is why Mergepace's merge train left it out, in
	// Mergepace's own words (e.g. "conflicts with #12 in the train"): the
	// start text names it (#5975). It is set only on the code host's own
	// conflict with Base, never a conflict by itself: a clash with a pull
	// request still in the train has nothing on Base to merge yet.
	Train string
	// Task is the ref of the pull request's task (e.g. "#12", or its branch).
	Task string
	// TaskHeld is true while someone holds Task (its builder is still on it).
	TaskHeld bool
	// Tier is the task's tier (#82); empty means standard.
	Tier Tier
	// FixMain is true when the pull request holds the fix-main task (see
	// PRHead.FixMain): while main is broken only such a pull request gets
	// a builder to fix it (#740).
	FixMain bool
}

// CIFailure is an agent's pull request whose CI failed on Head.
type CIFailure struct {
	PR   int
	Head string
	// Task is the ref of the pull request's task (e.g. "#12", or its branch).
	Task string
	// TaskHeld is true while someone holds Task (its builder is still on it).
	TaskHeld bool
	// Tier is the task's tier (#82); empty means standard.
	Tier Tier
	// FixMain is true when the pull request holds the fix-main task (see
	// PRHead.FixMain): while main is broken only such a pull request gets
	// a builder to fix it (#740).
	FixMain bool
	// Failed is every job that failed on Head, with its failing tests when
	// known; empty when they couldn't all be read (then the start text
	// never says "probably flaky", and the failure counts as the pull
	// request's own while main is red, #4738).
	Failed []FailedJob
	// TrainCheck, when set, is the check that failed when Mergepace's merge
	// train tested the pull request alone on Head (#5975): its own CI may
	// be green, so it isn't read again, and the start text names the
	// check.
	TrainCheck string
	// NotMine, when set, is why this failure isn't the pull request's own
	// (route.NotMine's words, decided from saved facts, #6201): no builder
	// is started for it and the hold says this. Empty: its own, or it
	// can't be told (fail closed).
	NotMine string
	// SetupStep, when set, is the setup step Head's CI failed in before
	// any test ran (the client's SetupOnly: the code host's own job setup
	// or a step the repository names in ci.setup_steps, #816): no builder
	// is started for it, since there is no code to fix, and the hold says
	// to run it again. Empty: the tests failed, or it can't be told.
	SetupStep string
}

// ChecksMissing is an agent's pull request approved on Head, with passing
// tests, that waits only for the agent's checks on Head (report_checks).
type ChecksMissing struct {
	PR   int
	Head string
	// Task is the ref of the pull request's task (e.g. "#12", or its branch).
	Task string
	// TaskHeld is true while someone holds Task (its builder is still on it).
	TaskHeld bool
	// Tier is the task's tier (#82); empty means standard.
	Tier Tier
	// FixMain is true when the pull request holds the fix-main task.
	FixMain bool
}

// UnreadPR is a pull request that would wait for a reviewer but whose task
// couldn't be read this run (Facts.UnreadTask).
type UnreadPR struct {
	PR int
	// FixMain is true when the pull request holds the fix-main task, as
	// PRHead.FixMain.
	FixMain bool
}

// PRHead is a pull request at one head commit.
type PRHead struct {
	PR   int
	Head string
	// AuthorPerson is true when the pull request's author is a person's
	// account (not a bot or app, and known): agents push as that person,
	// who can't approve their own pull request (#2904).
	AuthorPerson bool
	// Strong is true when the pull request is sensitive (risky files or
	// an open security alert): its review needs a strong agent (#82).
	Strong bool
	// TaskHeld is true while an agent still holds the pull request's task:
	// its builder isn't done, so reviewers skip it and none is started for
	// it.
	TaskHeld bool
	// FixMain is true when the pull request holds the fix-main task (it
	// says it fixes FixMainTask, comes from the repository itself and was
	// opened for the current break). While main is broken only such a pull
	// request is reviewed or merged: only a merge can turn main green (#693).
	FixMain bool
	// Blocks is how many free tasks wait for this pull request's files
	// (Queue.PullBlocks, #4632): among pull requests still waiting for a
	// first review, the one blocking more is reviewed first. One that
	// already asks for changes keeps the older-first order (#3847).
	Blocks int
	// SharesFiles: this pull request's files overlap another open pull
	// request's, so the older goes first whatever Blocks says (#3847).
	SharesFiles bool
	// WaitingSince is when CI passed on Head (zero: not known, e.g. older
	// than the kept event log). Among pull requests waiting for review, the
	// one waiting longest is named first; unknown counts as longest, so a
	// pull request whose pass dropped out of the log isn't starved.
	WaitingSince time.Time
	// ChangesAsked is true while a review that counts asks for changes on
	// Head: the latest verdict of an account with write access (or of a
	// trusted reviewer account), still standing, and also what Stuck now
	// shows for it (changes_not_fixed). Such a head waits for its
	// builder's push, which gives a new head, not for another reviewer,
	// and, ready to merge, gets no merger (changesHeld).
	ChangesAsked bool
	// AnsweredAt is set when, after the review that asks for changes on
	// Head, the newest comment is the builder's answer (see
	// ChangeRequest.AnsweredAt): the head then gets one more reviewer
	// instead of waiting for a push that won't come (#895).
	AnsweredAt time.Time
	// approvedAt is set on a head rule 3 adds from ChangesRequested
	// (approvedUnlined, #2736): approved after its builder answered the
	// review, while the request for changes still stands. It is when that
	// first approval came.
	approvedAt time.Time
	// through is the launcher a StartApproved head's next reviewer is
	// started through (secondReviewer), of tier throughTier.
	through     string
	throughTier Tier
	// Changes is what the pull request changes at Head, as far as it is
	// known: the kinds of reviewers it calls (reviewkinds.Called). A list
	// that isn't whole, or none (nil), calls every needed kind. A pointer,
	// so PRHead stays comparable.
	Changes *reviewkinds.Changes
}

// rank is Blocks for a pull request with no review asking for changes yet
// and sharing no files with another open one; any other keeps the older-first
// order, since two pull requests that share files need the older one's fixer
// first (#3847).
func (h PRHead) rank() int {
	if h.ChangesAsked || h.SharesFiles {
		return 0
	}
	return h.Blocks
}

// ChangeRequest is a pull request whose newest review asked for changes.
type ChangeRequest struct {
	PR       int
	ReviewID string
	ReviewAt time.Time
	// Task is the ref of the pull request's task (e.g. "#12", or its branch).
	Task string
	// Writer is true when the review's author is known to have write
	// access (always, for a verdict written as a comment). Only then does
	// it also hold the head from reviewers (PRHead.ChangesAsked, #845).
	Writer bool
	// ByReview is true when only the request's own author lifts it: a
	// person's review on the code host, or a comment asking for changes
	// from an account other than the agents'. No reviewer is then started
	// to post the Approve line for it (#2739). Also when what asks
	// couldn't be read. False: a verdict comment (`Review on <head>:
	// Request changes`), which a newer `Review on <head>: Approve` line
	// lifts.
	ByReview bool
	// TaskHeld is true while someone holds Task.
	TaskHeld bool
	// Tier is the task's tier (#82); empty means standard.
	Tier Tier
	// FixMain is true when the pull request holds the fix-main task (see
	// PRHead.FixMain): while main is broken only such a pull request gets
	// a builder to fix it (#740).
	FixMain bool
	// AnsweredAt is when the pull request's builder answered the review in a
	// comment without pushing (the review is on the current head, so nothing
	// was pushed since): the newest comment after the review, by the pull
	// request's author or an agent account, that isn't a review note. Zero
	// when there is no such answer. An answered review starts no builder: it
	// waits for a second review of the same head (#895).
	AnsweredAt time.Time
	// Rounds is how many review rounds Task had since a person last
	// handed it out again, this request included, and MaxRounds "Most
	// review rounds" in force (#316): at MaxRounds the task is set aside
	// and no builder is started for it. MaxRounds 0: rounds aren't kept
	// (no database). RoundsUnread: they couldn't be read, so no builder
	// is started this run (fail closed).
	Rounds, MaxRounds int
	RoundsUnread      bool
	// PersonFiles are the files the pull request changes that agents never
	// edit (route.NeedsPersonFiles): agent rules, .mergepace.yml, CI files.
	// Non-empty: no builder is started for the request, a person pushes the
	// change (HeldPersonPushes, #6137). Names only, never contents.
	PersonFiles []string
}

// SendBack is a pull request whose head fails one or more principles set
// to Send back (docs/design/projects/README.md, "Principles: rules that are
// checked", "Send back"; #3471). Rule 5 starts one builder for it, as for a
// review that asked for changes, at most MaxRounds times per pull request:
// each head it fails on is a round (SendBackID). A newer head that passes
// is no longer listed, which clears it.
type SendBack struct {
	PR   int
	Head string
	// Task is the ref of the pull request's task (e.g. "#12", or its
	// branch); TaskHeld is true while someone holds it.
	Task     string
	TaskHeld bool
	// Tier is the task's tier (strong for risky files), as for a review.
	Tier Tier
	// FixMain is true when the pull request holds the fix-main task.
	FixMain bool
	// Failing are the Send-back principles that fail on Head, in order
	// (at least one).
	Failing []FailedPrinciple
	// Earlier are the review IDs (SendBackID) of the send-back rounds
	// already started for PR, on any head, from its starts. EarlierUnread
	// is true when they couldn't be read: no builder is started (fail
	// closed), since the round cap can't be checked.
	Earlier       []string
	EarlierUnread bool
	// MaxRounds is "Most review rounds" in force (Agents › How much ›
	// More limits): the most send-back rounds per pull request. Less than
	// 1 counts as 1.
	MaxRounds int
}

// FailedPrinciple is one Send-back principle failing on a head, as start
// reasons and holds name it. It never holds the diff or a matched line:
// Why is the check's own reason (file and line), or a review's, already
// shown as outside text.
type FailedPrinciple struct {
	// ID names the principle with its level ("repo:p2").
	ID string
	// Title is the principle's title; empty when it may not be named
	// where Mergepace writes it (an organization's or a project's
	// principle on a public repository): Level then names where it is
	// from.
	Title string
	Level string
	Why   string
}

// name is how p is named in a sentence.
func (p FailedPrinciple) name() string {
	if p.Title != "" {
		return p.Title
	}
	if p.Level != "" {
		return "A principle from " + p.Level
	}
	return "A principle"
}

// SendBackIDPrefix starts the review ID of every send-back round
// (SendBackID).
const SendBackIDPrefix = "principles:"

// SendBackID is the review ID a send-back round is recorded against: the
// head and the failing principles' IDs. The same head failing the same
// principles is one round (its builder is tried again up to ChangesTries);
// a newer head, or another principle failing, is a new round.
func SendBackID(head string, failing []FailedPrinciple) string {
	ids := make([]string, 0, len(failing))
	for _, p := range failing {
		ids = append(ids, p.ID)
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	return SendBackIDPrefix + strings.ToLower(head) + ":" + strings.Join(ids, ",")
}

// sendBackIDs is the principle IDs a SendBackID names, nil for any other
// review ID.
func sendBackIDs(id string) []string {
	rest, ok := strings.CutPrefix(id, SendBackIDPrefix)
	if !ok {
		return nil
	}
	_, list, ok := strings.Cut(rest, ":")
	if !ok || list == "" {
		return nil
	}
	return strings.Split(list, ",")
}

// ReviewRoundsWhy is the HeldReviewRounds hold's sentence: task, whose
// pull request pr got the last of its rounds review rounds, is set aside.
func ReviewRoundsWhy(task string, rounds, pr int) string {
	return fmt.Sprintf("%s had %d review rounds (the last on #%d), so it is set aside: no builder is started for it until a person hands it out again.", cmp.Or(task, fmt.Sprintf("#%d's task", pr)), rounds, pr)
}

// SendBackRoundsWhy is the HeldSendBackRounds hold's sentence: the first
// failing principle p failed times times on pull request pr ("Tests with
// code failed 3 times on #812."), and how many more fail with it.
func SendBackRoundsWhy(p FailedPrinciple, times, more, pr int) string {
	why := fmt.Sprintf("%s failed %d times on #%d.", p.name(), times, pr)
	if more > 0 {
		why = fmt.Sprintf("%s failed %d times on #%d, with %d more %s.", p.name(), times, pr, more, wording.Plural(more, "principle", "principles"))
	}
	return why
}

// StartFacts describes the launchers, the budget and recent starts.
type StartFacts struct {
	// Paused is true when starting agents is paused for the repository;
	// PausedWhy, when set, says which pause in plain words (for example
	// "Everything is paused in acme/app by octo …"), else the hold says
	// starting agents is paused.
	Paused    bool
	PausedWhy string
	// WatchOnly, with Paused: what holds the starts is the repository's
	// mode, Watch only, not a pause, so the hold's code is HoldWatchOnly.
	WatchOnly bool
	// Budget is the repository's daily start limit; StartsToday is how many
	// starts were made today.
	Budget      int
	StartsToday int
	// Counted are the times of the starts counted in StartsToday (any
	// order), so a budget hold can say when it resets. Empty: not known.
	Counted []time.Time
	// Launchers counts the usable launchers per role: not paused, not
	// broken, not limited, and not near their hourly limit.
	Launchers map[Role]int
	// NearLimit counts, per role, the launchers left out of Launchers only
	// because they are near their hourly limit.
	NearLimit map[Role]int
	// Down names, per role, each launcher that can't start an agent now and
	// why, in Mergepace's own words (pool.down); the "no launcher is
	// working" hold shows them. Empty: the hold names none.
	Down map[Role][]string
	// LauncherTiers counts the same usable launchers per role and tier
	// (#82). Nil means every launcher counts as standard.
	LauncherTiers map[Role]map[Tier]int
	// ReviewerLaunchers are the same usable launchers that start
	// reviewers, by ID and tier, in a stable order: a head a reviewer run
	// approved gets its next reviewer through another one (#2879).
	ReviewerLaunchers []LauncherRef
	// BuilderLaunchers are the usable launchers that start builders, by ID
	// and tier: the fixer is started through the one that started the agent
	// whose change broke main (RepoFacts.FixMainLauncher).
	BuilderLaunchers []LauncherRef
	// CodeHostHeld is, per role, when the first launcher left out of
	// Launchers only because a run it started hit the code host's API limit
	// (a usage report with end code_host_limit) may start again; no entry
	// means none is held that way (launch design, "From 1 agent to 1,000 or
	// more").
	CodeHostHeld map[Role]time.Time
	// CodeHostHeldTiers is the same per role and tier: when work needs a
	// tier whose launchers (and the stronger ones) all wait that way, the
	// hold says so rather than that no launcher of that tier works.
	CodeHostHeldTiers map[Role]map[Tier]time.Time
	// CodeHostLow, when set, is until when Mergepace's own budget at the
	// code host is low (under a tenth of the hourly limit left, writes at
	// 80% of a secondary limit, or a secondary-limit answer): no builder
	// for new work starts until then, while fixing, reviewing and merging
	// go on.
	CodeHostLow time.Time
	// OrgCap is where the organization stands against its monthly merge
	// cap on a shared server (#90, #91; orgcap.go): slowed, its new work
	// starts at the Low pace.
	OrgCap orglimits.CapState
	// Starts are the repository's recent starts. The caller passes at least
	// the starts since LastMerge and those for pull requests still open.
	Starts []Start
	// OpenPRs lists the repository's open pull requests, read only when a
	// start's claim was refused for files one of them holds (Start.HeldBy,
	// #3481). nil: not read, so every such holder counts as still open and
	// no builder is started again for it (fail closed).
	OpenPRs map[int]bool
	// Usage is what the usage budgets say (usage design, "The dispatcher").
	// The zero value limits nothing.
	Usage UsageFacts
	// RecoveryConn says whether RepoFacts.RecoveryStart's connection can
	// start an agent now; the zero value starts nothing.
	RecoveryConn RecoveryConn
}

// UsageFacts are the usage facts the caller gathers fresh, so Decide stays
// pure (usage design, "The dispatcher").
type UsageFacts struct {
	// QuietUntil is when quiet hours end; zero when starts are allowed now.
	QuietUntil time.Time
	// PlanHeldUntil is until when a reported plan window at its limit holds
	// every start; zero when none does.
	PlanHeldUntil time.Time
	// PlanSlow is until when new work waits for a plan window that is nearly
	// used (PlanSlowOf).
	PlanSlow usage.PlanSlow
	// Budgets are every budget in the repository's chain.
	Budgets []BudgetState
	// Estimate is, per rule, what the next start of that rule reserves: the
	// setup plus the high end of its estimate (new work: of the smallest
	// ready task; reviewer: of one review, one start per waiting pull
	// request up to "most reviews per run"). A rule with no entry reserves 0.
	Estimate map[Rule]int64
}

// BudgetState is one usage budget as the dispatcher sees it.
type BudgetState struct {
	Level, Name string
	// Tier is the tier of work it covers; "" covers all work.
	Tier   string
	Amount int64
	// Counted is what is reported, assumed and reserved so far.
	Counted int64
	// PaceRoom is the room left under the spread line; -1 when not spreading.
	PaceRoom int64
	// Reserve is kept back for work already started: new work may not use it.
	Reserve int64
	// FreesAt is when enough leaves a rolling window, or the fixed reset.
	FreesAt time.Time
	// Visible is whether the people a sentence is for may see the amounts.
	Visible bool
}

// Start is one start, recorded or about to be made.
type Start struct {
	// ID is the start ID ("" when not known).
	ID       string
	Role     Role
	Rule     Rule
	PR       int
	Head     string
	ReviewID string
	Task     string
	At       time.Time
	// CalledIn is true once the started run called Mergepace with its start
	// ID; LastSeen is its latest such call (zero if it never called in).
	CalledIn bool
	LastSeen time.Time
	// Ended is true once the started run sent its final usage report
	// (launcher.Start.Ended): it no longer counts as running.
	Ended bool
	// EndedAt is when that final report came (launcher.Start.Ended); zero
	// when it hasn't, or isn't known.
	EndedAt time.Time
	// Launcher is the ID of the launcher it was started through ("" when
	// not known).
	Launcher string
	// HeldBy, HeldFile and HeldMain say why Mergepace refused the claim of
	// a rule-5 builder's run (launcher.Start.HeldBy, #3481): the open pull
	// request HeldBy held HeldFile, or main was broken. Such a start isn't
	// counted toward ChangesTries: it never got to try.
	HeldBy   int
	HeldFile string
	HeldMain bool
	// HeldClaim and HeldPerson are the other refusals kept
	// (launcher.Start.HeldClaim, HeldPerson, #4393): another agent's claim
	// on task HeldClaim held HeldFile, or the start's task was held for a
	// person. Not counted toward ChangesTries either.
	HeldClaim  string
	HeldPerson bool
	// HeldPace: the run was told to wait for the pace target
	// (launcher.Start.HeldPace, #816). It isn't a refusal ClaimRefused
	// counts: ToldToWait leaves it out of the tries, rounds and stops (#930).
	HeldPace bool
	// ClaimGranted: a claim of the run was granted (launcher.Start.ClaimGranted,
	// #3831). Only such a start counts toward CIFailingTries and the
	// conflict limit: one that ended with no claim and no push never got
	// to try, whatever was recorded about why.
	ClaimGranted bool
	// Tier is the tier of the work it was started for (launcher.Start.WorkTier,
	// #4089; StartTier); "" for a start saved before that was kept, which
	// counts against every tier.
	Tier Tier
	// Kind is the kind of reviewer a RuleReviewKind start was made for
	// (KindStore); "" for every other start, and for one whose kind
	// couldn't be read.
	Kind string
	// SilentEnd is when Mergepace found that the run, a builder fixing a
	// pull request whose claim was granted, ended without a fix or an
	// answer (launcher.Start.SilentEnd, #6617); zero when it didn't.
	// LastWords is the end of its final message then: the agent's own
	// words, outside text, only ever named quoted in a held line.
	SilentEnd time.Time
	LastWords string
}

// StartTier is a saved start's work tier (launcher.Start.WorkTier) as
// Start.Tier: "" stays "" (not known: the start counts against every
// tier), anything else is ParseTier's.
func StartTier(s string) Tier {
	if s == "" {
		return ""
	}
	return ParseTier(s)
}

// ClaimRefused reports whether s's run was refused its claim for files an
// open pull request or another agent's claim held, for a broken main, or
// because its task was held for a person (Start.HeldBy, HeldMain,
// HeldClaim, HeldPerson).
func (s Start) ClaimRefused() bool {
	return s.HeldBy > 0 || s.HeldMain || s.HeldClaim != "" || s.HeldPerson
}

// ToldToWait reports whether the run was told to wait for the pace target
// and never got a claim (#930). Like a refusal it never tried, so it isn't a
// try, a round or a stop; it still counts toward MaxRefusedFixStarts.
func (s Start) ToldToWait() bool {
	return s.HeldPace && !s.ClaimGranted
}

// LauncherRef is one usable launcher: its ID and tier.
type LauncherRef struct {
	ID   string
	Tier Tier
}

// StartRequest is a start Decide asks for.
type StartRequest struct {
	Role   Role
	Rule   Rule
	Reason string
	Task   string
	PR     int
	Head   string
	// ReviewID is set for RuleChanges, so the start can be recorded against
	// the review it answers.
	ReviewID string
	// Tier is the tier the work needs; LauncherTier is the tier of launcher
	// to use: the same, or the nearest stronger one, never weaker (#82).
	Tier         Tier
	LauncherTier Tier
	// Launcher, when set, is the one launcher to start through (a second
	// reviewer for a head another launcher's run approved, #2879); its
	// tier is LauncherTier.
	Launcher string
	// Preferred, when set, makes Launcher only the one to try first (a kind
	// of work's connection, connectionFirst): it is the sentence of Reason
	// that says so. When that launcher has no free place at the start,
	// pickFor takes any other, as for a request that names none, and the
	// start drops the sentence (Through).
	Preferred string
	// Kind is, for RuleReviewKind, the kind of reviewer to start: saved
	// with the start (KindStore) before its request is sent.
	Kind string
}

// Decision is what to start now, and why nothing more was started.
type Decision struct {
	Starts []StartRequest
	// Held lists why work that is waiting was not started: a sentence for
	// people and, for a start held back, a fixed code for the stats.
	Held []Hold
	// FixWaits are the tasks of the fixes for open pull requests that will
	// take a place of the pace target as soon as they can (fixwaits.go):
	// next_task keeps one place for them.
	FixWaits []string
	// WakeAt is the earliest of the usage budgets' FreesAt, QuietUntil and
	// PlanHeldUntil still ahead: when the caller should decide again besides
	// its usual tick. Zero when there is none.
	WakeAt time.Time
}

// HoldCode is the fixed code of a start held back. It is recorded as the
// Detail of a start_held event (docs/design/stats/README.md). Add new codes
// to the list; a code never changes meaning.
type HoldCode string

// Hold codes.
const (
	HoldBudget      HoldCode = "budget"       // today's start budget is used up (or is 0)
	HoldHourlyLimit HoldCode = "hourly_limit" // every launcher is near its hourly limit
	HoldPaused      HoldCode = "paused"       // starting agents is paused for the repository
	HoldWatchOnly   HoldCode = "watch_only"   // the repository's mode is Watch only: Mergepace starts no agents
	HoldMainBroken  HoldCode = "main_broken"  // main is broken: merges wait for the fix (agents still start)
	HoldNoLauncher  HoldCode = "no_launcher"  // no usable launcher of the role (or tier)
	// HoldCINotStarted: CI isn't starting on the repository's pull
	// requests (Stuck now's ci_not_started), so no new work starts; fixing
	// and reviewing still do (launch design, "CI not moving").
	HoldCINotStarted HoldCode = "ci_not_started"
	// HoldCodeHostLimit: the code host's API budget holds the start:
	// Mergepace's own is low (no new work until the reset), or every
	// launcher of the role started a run that reported the code host's
	// limit (usage end code_host_limit) and waits for its reset.
	HoldCodeHostLimit HoldCode = "code_host_limit"
	// HoldReviewParallel: a pull request waits for a reviewer, and
	// "Reviewers at once" (review.parallel) are already at work (#883).
	HoldReviewParallel HoldCode = "review_parallel"
	// Usage holds (usage design, "The dispatcher").
	HoldQuietHours  HoldCode = "quiet_hours"  // quiet hours: no agent is started
	HoldPlanLimit   HoldCode = "plan_limit"   // a plan window is at its limit
	HoldUsageBudget HoldCode = "usage_budget" // the start doesn't fit a usage budget
	HoldUsagePace   HoldCode = "usage_pace"   // new work doesn't fit the spread line
	// HoldOrgMergeCap: the organization is past its monthly merge cap's
	// grace (#90, #91) and Low's agents are working: new work waits for
	// one to finish; merges, reviews and fixes go on.
	HoldOrgMergeCap HoldCode = "org_merge_cap"
)

// HeldBudgetNear is the code of the notice that BudgetNearShare or more of
// today's start budget is used (#883). Nothing is held back yet, so it
// goes in Hold.Reason and no start_held event records it; Stuck now lists
// nothing for it, and the notifications tell the repository's admins once
// a day. The hold carries Used and Limit.
const HeldBudgetNear HoldCode = "budget_near"

// BudgetNearShare is the share of the daily start budget, in percent, from
// which HeldBudgetNear is given (the launch design's 80%).
const BudgetNearShare = 80

// HeldMostAgents is the code of the hold of a free task while the pace
// target is at "Most agents at once" (RepoFacts.MaxAgents) and that many
// builders are working or starting (#1465): a limit the repository set,
// which an admin may raise, unlike pacing below it. Like HeldBudgetNear it
// goes in Hold.Reason, so no start_held event records it, as before it had
// a code.
const HeldMostAgents HoldCode = "most_agents"

// HeldRunnerWait is the code of the hold of a free task while CI jobs wait
// longer than pace.RunnerWaitMax for a runner: more work would only lengthen
// the line. Like HeldMostAgents it goes in Hold.Reason, so no start_held
// event records it (the stats design's list of codes is unchanged).
const HeldRunnerWait HoldCode = "runner_wait"

// HeldMergeLimit is the code of the hold of a free task while the pace
// target is held down by how fast pull requests can merge ("From 1 agent to
// 1,000 or more", part 1): more agents would only wait.
const HeldMergeLimit HoldCode = "merge_limit"

// HeldFixMainStalled is the code of the reason fixMainStalled gives: a
// pull request fixing main that isn't moving (#740). It isn't a start held
// back, so it goes in Hold.Reason, never in Hold.Code, and no start_held
// event records it; it only tells Stuck now which reason it is (#795).
const HeldFixMainStalled HoldCode = "fix_main_stalled"

// HeldFixMainRefused is the code of the reason fixMainRefused gives: a pull
// request that says it fixes main but isn't the fix by Mergepace's records,
// so the merge brake refuses it while main is red (#3061). Like
// HeldFixMainStalled it goes in Hold.Reason, never in Hold.Code.
const HeldFixMainRefused HoldCode = "fix_main_refused"

// Reasons of the fix for a pull request (rule 5 and the question label)
// that Stuck now gives their own fix. Like HeldFixMainStalled, they go in
// Hold.Reason and no start_held event records them.
const (
	// HeldOpenQuestion: the pull request's task has the question label, so
	// no builder is started to fix it (#895).
	HeldOpenQuestion HoldCode = "open_question"
	// HeldWaitsForTask: the pull request's description says "After: #N"
	// and #N is still open, so no builder or reviewer is started for it
	// (#132). Nothing for a person to do.
	HeldWaitsForTask HoldCode = "waits_for_task"
	// HeldSilentFixer: the builder started for a review never called
	// Mergepace, so none is started again for that review.
	HeldSilentFixer HoldCode = "silent_fixer"
	// HeldChangesNotFixed: ChangesTries builders were started for a review
	// and none pushed a fix (#845).
	HeldChangesNotFixed HoldCode = "changes_not_fixed"
	// HeldChangesAnswered: the builder answered the review without pushing:
	// the head waits for a second review, not for a builder.
	HeldChangesAnswered HoldCode = "changes_answered"
	// HeldStartApproved: a reviewer Mergepace started already approved the
	// head, so another start would count as the same reviewer: none is
	// started; a reviewer under another name or a person must approve it
	// (Facts.StartApproved, #1494).
	HeldStartApproved HoldCode = "start_approved"
	// HeldApprovedNoLine: the head was approved after its builder answered
	// the review, but without the `Review on <head>: Approve` line that
	// alone lifts the request, and the one reviewer started again to post
	// it didn't (#2736): a person posts the line or asks for changes again.
	HeldApprovedNoLine HoldCode = "approved_without_line"
	// HeldReviewStands: the head was approved after its builder answered
	// the review, but the request for changes is a person's review on the
	// code host, which only that person's newer review lifts (#2739):
	// neither a builder nor a reviewer is started.
	HeldReviewStands HoldCode = "review_stands"
	// HeldReviewNotCounted: MaxReviewerStarts reviewers were started for
	// the head and each ended without a verdict that counts, so no other
	// is started for it (#3077). Like the holds above it goes in
	// Hold.Reason. A new head, or a verdict that counts, ends it.
	HeldReviewNotCounted HoldCode = "review_not_counted"
	// HeldNoChanges: the pull request's head changes no files (its work is
	// already on the base branch), so no builder is started to fix its CI
	// or requested changes (Facts.NoChanges, #1135). A new head, which the
	// next run reads again, ends it.
	HeldNoChanges HoldCode = "no_changes"
	// HeldSendBackRounds: a pull request's head fails a Send-back
	// principle, and "Most review rounds" builders were already sent back
	// to it (SendBack.MaxRounds, #3471), so none more is started: a person
	// looks at it. A newer head that passes ends it.
	HeldSendBackRounds HoldCode = "send_back_rounds"
	// HeldReviewRounds: a task's pull requests got "changes asked" "Most
	// review rounds" times since a person last handed it out again
	// (ChangeRequest.MaxRounds, #316), so the task is set aside: no builder
	// is started for its requested changes, and next_task doesn't hand it
	// out, until a person hands it out again.
	HeldReviewRounds HoldCode = "review_rounds"
	// HeldWatchdog: a line of the watchdog (RepoFacts.WatchdogHolds): the
	// task, file and holder that kept the last starts from finding a task,
	// or what a person should look at because its self-heal didn't help.
	HeldWatchdog HoldCode = "watchdog"
	// HeldNoReason: a run started nothing while a task was free and no
	// rule said why (NoReasonWhy). It is a bug in Mergepace; the run logs
	// it as an error.
	HeldNoReason HoldCode = "no_reason"
	// HeldFactsUnread: the run couldn't read the repository's pull
	// requests and tasks, so it started nothing (the next run tries
	// again).
	HeldFactsUnread HoldCode = "facts_unread"
	// HeldFilesHeld: no builder is started for a pull request's fix because
	// another claim or open pull request holds the files it changes
	// (FilesHeldWhy says which); a builder starts by itself once that is
	// done (#4203).
	HeldFilesHeld HoldCode = "files_held"
	// HeldFilesUnread: which files are held couldn't be read, so no
	// builder is started for that pull request this run (#4203).
	HeldFilesUnread HoldCode = "files_unread"
	// HeldAgentWorking: no agent is started because one is already at
	// work on it, or has a claim, or was started and hasn't called in yet
	// (#4245).
	HeldAgentWorking HoldCode = "agent_working"
	// HeldDailyLimit: the most planner or improver starts a day are made
	// (#4245).
	HeldDailyLimit HoldCode = "daily_limit"
	// HeldWaiting: a start waits for something that ends by itself (CI on
	// main, main going green, a builder's claim, a spacing minute, the
	// first merge); the line says what (#4245).
	HeldWaiting HoldCode = "waiting"
	// HeldNeedsPerson: no builder is started for a pull request's fix
	// because its task is held for a person (PersonHoldsWhy): it doesn't
	// end by itself, a person allows the task on Today or corrects its
	// Paths line (#4393).
	HeldNeedsPerson HoldCode = "needs_person"
	// HeldWaitsForMain: while main is broken, every test failing on a pull
	// request's head also fails on main (same job and test name;
	// FailsAsMain), so its failure is main's, not its own: no builder is
	// started for its failing CI (#4738). It ends when main is green, or
	// when the pull request fails a test main doesn't.
	HeldWaitsForMain HoldCode = "waits_for_main"
)

// HoldCodes lists every code a hold can carry, in Hold.Code or Hold.Reason.
// Stuck's fixes are tested against it, so a new code needs a fix there
// (#4203). Add every new code here.
var HoldCodes = []HoldCode{
	HoldBudget, HoldHourlyLimit, HoldPaused, HoldWatchOnly, HoldMainBroken, HoldNoLauncher,
	HoldCINotStarted, HoldCodeHostLimit, HoldReviewParallel,
	HoldQuietHours, HoldPlanLimit, HoldUsageBudget, HoldUsagePace, HoldOrgMergeCap,
	HeldBudgetNear, HeldMostAgents, HeldRunnerWait, HeldMergeLimit,
	HeldFixMainStalled, HeldFixMainRefused, HeldOpenQuestion, HeldWaitsForTask, HeldSilentFixer,
	HeldChangesNotFixed, HeldChangesAnswered, HeldStartApproved, HeldApprovedNoLine,
	HeldReviewStands, HeldReviewNotCounted, HeldNoChanges, HeldSendBackRounds, HeldReviewRounds,
	HeldWatchdog, HeldNoReason, HeldFactsUnread, HeldFilesHeld, HeldFilesUnread,
	HeldAgentWorking, HeldDailyLimit, HeldWaiting, HeldNeedsPerson, HeldWaitsForMain,
	HeldPersonPushes, HeldNotOwned, HeldForPerson,
}

// WaitsForMainWhy is the HeldWaitsForMain hold's sentence for pull request
// pr. Stuck shows it where the pull request's CI failure would be.
func WaitsForMainWhy(pr int) string {
	return fmt.Sprintf("Waits for main to be fixed: every test failing on #%d also fails on main, so no builder is started for it.", pr)
}

// FailedTestsCut is the most failing test names the code host gives for
// one job (the host client's maxFailedTests): a job naming that many may have
// failed in more, so it can't be matched against main (FailsAsMain).
const FailedTestsCut = 10

// FailsAsMain reports whether every test that failed (a pull request's
// failing jobs) also fails on main (main's failing jobs), by test name in
// any of main's jobs: then the failure is main's, not the pull request's
// (docs/design/launch/README.md, "A red main stops merges, not work").
// Job names aren't compared: CI often splits main and pull requests into
// different jobs (one job on pull requests, several parts on main), so
// the same failing test sits in differently named jobs.
// Anything not known says no, so the failure counts as the pull request's
// own (fail closed): no failures on either side, a job without test
// names, or one naming FailedTestsCut tests (there may be more). Main's
// jobs are all needed: one of them without names or cut means main's
// failures aren't fully known.
func FailsAsMain(failed, main []FailedJob) bool {
	if len(failed) == 0 || len(main) == 0 {
		return false
	}
	for _, m := range main {
		if len(m.Tests) == 0 || len(m.Tests) >= FailedTestsCut {
			return false
		}
	}
	for _, j := range failed {
		if j.Name == "" || len(j.Tests) == 0 || len(j.Tests) >= FailedTestsCut {
			return false
		}
		for _, t := range j.Tests {
			if !slices.ContainsFunc(main, func(m FailedJob) bool { return slices.Contains(m.Tests, t) }) {
				return false
			}
		}
	}
	return true
}

// Hold is one reason work was not started.
type Hold struct {
	// Why is the sentence in plain words.
	Why string
	// Code is empty for an entry that isn't a start held back (for example
	// "a reviewer is already running"): such entries aren't recorded.
	Code HoldCode
	// Reason is the code of an entry that isn't a start held back but
	// that Stuck now gives its own fix (HeldFixMainStalled,
	// HeldOpenQuestion …); empty otherwise, and always empty when Code is
	// set.
	Reason HoldCode
	// Role, PR and Task are what the held start was about, when known.
	Role Role
	Task string
	PR   int
	// Used and Limit are the starts used in the budget's window and the
	// daily start budget, for HoldBudget and HeldBudgetNear (0 otherwise).
	// Resets is when the hold ends by itself: for HoldBudget, when the next
	// start is allowed again (enough of the counted starts are older than
	// BudgetWindow); for HoldCodeHostLimit, when the code host's limit
	// resets. Zero when it isn't known (e.g. a budget of 0) or the hold
	// doesn't end by itself.
	Used, Limit int
	Resets      time.Time
}

// Key identifies the hold among a repository's holds: the same code, role
// and pull request or task.
func (h Hold) Key() string {
	return fmt.Sprintf("%s|%s|%d|%s", h.Code, h.Role, h.PR, h.Task)
}

// Decide applies the rules in the design's order and returns the starts to
// make: at most one per rule.
func Decide(f Facts) Decision {
	d := &decider{f: f, noLauncher: map[Role]bool{}, askedHeld: map[int]bool{}, personHeld: map[int]bool{}, filesHeld: map[int]bool{}, emptyHeld: map[int]bool{}}
	out := d.run()
	out.FixWaits = d.fixWaits()
	return out
}

type decider struct {
	f             Facts
	quiet         bool // adds no holds: a pass that only counts (reviewer)
	out           Decision
	noLauncher    map[Role]bool
	budgetOut     bool
	mostAgentsOut bool // the "Most agents at once" hold was said this run
	// askedHeld: pull requests already given a "waiting for an answer"
	// hold this run (one line each, whichever rule found it).
	askedHeld map[int]bool
	// personHeld: pull requests already given a "yours to fix" hold
	// (forPerson).
	personHeld map[int]bool
	// filesHeld: pull requests already given a "files are held" hold.
	filesHeld map[int]bool
	// emptyHeld: pull requests already given a "changes no files" hold.
	emptyHeld map[int]bool
	// fixHeld: tasks of the fixes held this run only because enough agents
	// are working (fixWaits).
	fixHeld []string
	// usageAdded is, per Usage.Budgets entry, what this run's starts
	// reserved so far, so the next start counts them.
	usageAdded []int64
}

func (d *decider) run() Decision {
	f := d.f
	if f.Paused {
		why := f.PausedWhy
		if why == "" {
			why = fmt.Sprintf("Starting agents is paused for %s.", f.Repo)
		}
		code := HoldPaused
		if f.WatchOnly {
			code = HoldWatchOnly
		}
		d.holdCode(code, Hold{Why: why})
		return d.out
	}
	d.watchdogHolds()
	d.notOwned()
	d.usageAdded = make([]int64, len(f.Usage.Budgets))
	d.recoveryStart()
	if f.Budget <= 0 {
		d.holdCode(HoldBudget, Hold{Why: "No starts are allowed today: the daily start budget is 0."})
		return d.out
	}
	if f.StartsToday >= f.Budget {
		d.holdCode(HoldBudget, d.budget(Hold{Why: fmt.Sprintf("All %d agent starts of the last 24 hours are used.", f.Budget)}, f.StartsToday, nil))
		return d.out
	}
	if f.StartsToday*100 >= f.Budget*BudgetNearShare {
		d.out.Held = append(d.out.Held, Hold{Why: fmt.Sprintf("%d of the %d agent starts of the last 24 hours are used.", f.StartsToday, f.Budget),
			Reason: HeldBudgetNear, Used: f.StartsToday, Limit: f.Budget})
	}

	d.out.WakeAt = d.usageWake()
	if f.Now.Before(f.Usage.QuietUntil) {
		d.holdCode(HoldQuietHours, Hold{Why: fmt.Sprintf("Quiet hours: no agent is started until %s.", resetAt(f.Usage.QuietUntil, f.Now)), Resets: f.Usage.QuietUntil})
		return d.out
	}
	if f.Now.Before(f.Usage.PlanHeldUntil) {
		d.holdCode(HoldPlanLimit, Hold{Why: fmt.Sprintf("The plan's usage limit is reached: no agent is started until %s.", resetAt(f.Usage.PlanHeldUntil, f.Now)), Resets: f.Usage.PlanHeldUntil})
		return d.out
	}

	d.fixer()
	if f.MainRed {
		// A red main stops merges, not work (docs/design/launch/README.md,
		// amendment of 2026-11-26, #3939). The fixer goes first, and the
		// fix-main pull request still gets its reviewer, merger and
		// builders ahead of everything else (#693, #740: the reviewer
		// orders it first, and its fixing builders are looked at before
		// any other pull request's). Then reviewers and builders start by
		// the usual rules: reviews, requested changes and
		// conflicts, and new work up to a pace target that doesn't grow
		// while main is red (pace.Next). Mergers start only for the
		// fix-main pull request, as the merge brake refuses every other
		// merge, and rule 6 starts no builder for another pull request
		// whose failing tests all fail on main too: that failure is
		// main's, and the pull request waits for main to be fixed (#4738).
		// A builder an admin asked for (asked, #5721) comes after the
		// fix-main pull request's starts.
		// The planner and improver wait for a green main.
		d.changes(fixMainPRs)
		d.ciFailing(fixMainPRs)
		d.conflicts(fixMainPRs)
		d.checks(fixMainPRs)
		d.reviewer()
		d.merger(true)
		d.asked()
		d.changes(otherPRs)
		d.waitsForMain()
		d.ciFailing(otherPRs)
		d.conflicts(otherPRs)
		d.checks(otherPRs)
		d.fixMainStalled()
		d.fixMainRefused()
		d.newWork()
		d.waitingForTasks()
		why := "Main is broken: merges wait for the fix. Agents keep working."
		if f.MainRunnerLost != "" {
			why = "CI on main lost its runner: re-run the run (" + f.MainRunnerLost + "). Merges wait until then; agents keep working."
		}
		if f.MainDeployOnly {
			why = "Only a deploy failed on main, not a test run, so no fixer is started yet: re-run it. If it fails again, a fixer starts. Merges wait until it passes; agents keep working."
		}
		d.holdCode(HoldMainBroken, Hold{Why: why})
		return d.out
	}
	d.asked()
	d.reviewer()
	before := len(d.out.Starts) + len(d.out.Held)
	d.planner()
	if len(d.out.Starts)+len(d.out.Held) == before {
		d.runway() // no planner work waits: write tasks if they run low
	}
	d.merger(false)
	d.changes(allPRs)
	d.ciFailing(allPRs)
	d.conflicts(allPRs)
	d.checks(allPRs)
	d.sharedFailures()
	d.improver()
	d.qa()
	d.security()
	d.triage()
	d.newWork()
	d.waitingForTasks()
	return d.out
}

// prs says which pull requests a fixing rule (changes, sendBack,
// ciFailing, conflicts) looks at in a run.
type prs int

const (
	allPRs     prs = iota // every pull request (main is green)
	fixMainPRs            // only the fix-main pull request (main is red, first)
	otherPRs              // every one but the fix-main pull request (main is red, after fixMainPRs)
)

// skip reports whether a pull request that is the fix-main one (fixMain)
// is left out under p.
func (p prs) skip(fixMain bool) bool {
	return (p == fixMainPRs && !fixMain) || (p == otherPRs && fixMain)
}
