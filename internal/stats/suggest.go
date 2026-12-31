package stats

import (
	"fmt"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/usage"
	"github.com/mergepace/mergepace/internal/wording"
)

// Suggestion ids (design, "Suggestions").
const (
	SuggestMainBreaks   = "main_breaks"   // rule 1
	SuggestReviewerWait = "reviewer_wait" // rule 2
	SuggestPeopleWait   = "people_wait"   // rule 3
	SuggestMergeWait    = "merge_wait"    // rule 4
	SuggestTestsWait    = "tests_wait"    // rule 5
	SuggestTestsFail    = "tests_fail"    // rule 6
	SuggestChangesAsked = "changes_asked" // rule 7
	SuggestIdleRuns     = "idle_runs"     // rule 8
	SuggestFileClash    = "file_clash"    // rule 9
	SuggestWaitsOnTask  = "waits_on_task" // rule 10
	SuggestTasksDropped = "tasks_dropped" // rule 11
	SuggestRoomForMore  = "room_for_more" // rule 12
	SuggestUsageReviews = "usage_reviews" // rule 13
	SuggestTierMismatch = "tier_mismatch" // rule 14
	SuggestUsageThrown  = "usage_thrown"  // rule 15
	SuggestBudgetHeld   = "budget_held"   // rule 16
	SuggestFlakyTest    = "flaky_test"    // rule 17
	SuggestMergeLimit   = "merge_limit"   // rule 18
	// SuggestRepeatedFindings: rule 19 (launch design, "A ready-made
	// team" part 3, "Repeated findings become rules").
	SuggestRepeatedFindings = "repeated_findings"
)

// Anchors a suggestion links to on Mergepace's own pages. A page shows the
// link only when its target exists on this server.
const (
	AnchorRequireCheck = "#require-check" // Setup › Require the check
	AnchorWho          = "#who"           // Rules › Who may merge
	AnchorInstructions = "#instructions"  // Rules › What agents are told with each task
	AnchorBudget       = "#budget"        // Agents › daily budget
	AnchorTwoTasks     = "#two-tasks"     // Agents › Write the two tasks
	AnchorHot          = "#hot"           // Report › Files changed by several pull requests at once
	AnchorPace         = "#handout"       // Rules › How work is handed out
	AnchorAll          = "#all"           // Report › Everything that happened
	AnchorYours        = "#yours"         // Agents › Your agents
	AnchorStartBuilder = "#start-builder" // Agents › Let Mergepace start it (the builder)
	AnchorWaste        = "#waste"         // Report › Wasted work
	AnchorHouseRules   = "#house-rules"   // Knowledge › Add a house rule
)

// AnchorStartPrefix followed by an agent's name is Agents › that agent's
// "Let Mergepace start it" (`#start-<agent>`).
const AnchorStartPrefix = "#start-"

// Pages on the code host a suggestion can name. The code host's adapter
// turns each into a link; the core never builds one.
const (
	HostBranchSettings = "branch_settings" // the branch settings
	HostTestRuns       = "test_runs"       // the test runs
	HostTask           = "task"            // a task on the code host (HostRef)
	HostPull           = "pull"            // a pull request on the code host (HostRef)
)

// DocLightFirstStep is Mergepace's own guide to the light first step.
const DocLightFirstStep = "docs/ci.md"

// lockFiles are the files a package manager writes (rule 9). A file
// counts by its name, in any folder.
var lockFiles = map[string]bool{
	"go.sum": true, "package-lock.json": true, "pnpm-lock.yaml": true, "yarn.lock": true, "Cargo.lock": true,
	"poetry.lock": true, "uv.lock": true, "Gemfile.lock": true, "composer.lock": true,
}

// MinEndedPulls is how many agent pull requests must have ended in the
// period before any suggestion is shown.
const MinEndedPulls = 5

// Kind says who acts on a suggestion (design, "Suggestions that act").
type Kind string

const (
	// KindDone: Mergepace already does it. Shown as "Mergepace does this",
	// never as a to-do.
	KindDone Kind = "done"
	// KindAuto: Mergepace applies it, with a notice and Undo.
	KindAuto Kind = "auto"
	// KindAsk: a person decides, with one action.
	KindAsk Kind = "ask"
)

// AutoApplies is true: the worker applies KindAuto suggestions, with Undo
// on the Report (build step 3 of the design; #4935). Set to false, a
// screen shows them as KindAsk and nothing is applied.
const AutoApplies = true

// Action is what a screen offers for a suggestion.
type Action string

const (
	// ActionNone: nothing to do, Mergepace does it (KindDone).
	ActionNone Action = ""
	// ActionOpen opens a page of Mergepace's own (Anchor).
	ActionOpen Action = "open"
	// ActionHost opens a page on the code host (HostLink).
	ActionHost Action = "host"
	// ActionDoc opens a page of Mergepace's docs (DocLink).
	ActionDoc Action = "doc"
	// ActionPullRequest: Mergepace opens a pull request that adds the change
	// (only the light first step, when it may write the repository). A
	// screen that can't offer the button falls back to DocLink, which stays
	// set.
	ActionPullRequest Action = "pull_request"
	// ActionMakeTask: Mergepace opens a new task from NewTask once the
	// person confirms; nothing is saved before that.
	ActionMakeTask Action = "make_task"
	// ActionUnavailable: the page it needs isn't on this server. The screen
	// says NotAvailable instead of a dead end.
	ActionUnavailable Action = "unavailable"
)

// NotAvailable is what a screen says for ActionUnavailable.
const NotAvailable = "Not available on this server yet"

// Suggestion is one fixed rule's advice: a sentence, the numbers behind
// it, a "Why this?" line with its threshold and one action.
type Suggestion struct {
	ID string // one of the Suggest… constants
	// Kind is who acts, fixed per rule and sentence variant (design table).
	Kind     Kind
	Sentence string   // what to change, with its numbers filled in
	Numbers  []Number // the numbers behind it, in the order shown
	Why      string   // "Why this?": when the rule is shown
	// Anchor is the place on Mergepace's pages to change it (one of the
	// Anchor… constants), or "".
	Anchor string
	// HostLink names a page on the code host instead (one of the Host…
	// constants), for its adapter to link to, or "".
	HostLink string
	// HostRef is the blocker's reference ("#44") for HostTask and HostPull,
	// else "".
	HostRef string
	// DocLink is a page of Mergepace's own docs instead (DocLightFirstStep),
	// or "". At most one of Anchor, HostLink and DocLink is set.
	DocLink string
	// OpenPullRequest is true when the action is a pull request Mergepace
	// opens (the light first step). DocLink stays set as the fallback for a
	// screen that can't open one.
	OpenPullRequest bool
	// NewTask is the task the action makes (ActionMakeTask), or nil.
	NewTask *NewTask
	// TimeInvolved is the time in the part the rule is about. Suggestions
	// are ordered by it, most first, after main_breaks.
	TimeInvolved time.Duration
	// Count orders rules that have no time involved (idle_runs), after the
	// timed ones: the one with the larger count first.
	Count int
	// UsageInvolved is the usage (tokens) in the part a usage rule (13 to 16)
	// is about. Those rules come after the ones with time, most first.
	UsageInvolved int64
}

// ShownKind is the kind a screen shows before it knows the repository: KindAuto
// counts as KindAsk unless the worker applies them (AutoApplies). Where a
// repository's settings keep Mergepace from making the change
// (suggestions.apply ask, a lock above, a change by hand), its pages show
// ask instead (Decide).
func (s Suggestion) ShownKind() Kind {
	if s.Kind == KindAuto && !AutoApplies {
		return KindAsk
	}
	return s.Kind
}

// Action is the one thing a screen offers. A suggestion a person decides
// (KindAsk) with no page to act on is ActionUnavailable, never a bare
// sentence. Whether a page's target exists on this server is the screen's
// check, as before.
func (s Suggestion) Action() Action {
	if s.ShownKind() == KindDone {
		return ActionNone
	}
	switch {
	case s.NewTask != nil:
		return ActionMakeTask
	case s.OpenPullRequest && s.DocLink != "":
		return ActionPullRequest
	case s.Anchor != "":
		return ActionOpen
	case s.HostLink != "":
		return ActionHost
	case s.DocLink != "":
		return ActionDoc
	}
	return ActionUnavailable
}

// Number is one labelled number behind a suggestion, already in words.
type Number struct {
	Label string
	Value string
}

// MainBreak is one merge after which the tests on main failed.
type MainBreak struct {
	Pull   int           // the pull request that merged
	Failed time.Duration // how long main failed after it
}

// Wait sums the times a part started and the time spent in it.
type Wait struct {
	Times   int           // how many times the part started
	Total   time.Duration // time in the part in all
	Longest time.Duration // the longest single time in it
}

// FileUse is how much one file was fought over in the period (rule 9).
type FileUse struct {
	Path string
	// MostAtOnce and AverageAtOnce are the most and the average open pull
	// requests changing the file at the same time.
	MostAtOnce    int
	AverageAtOnce float64
	// TasksWaited is how many tasks waited for the file; Waited how long
	// they waited in all.
	TasksWaited int
	Waited      time.Duration
	// Generated is true when the repository's generated files in force
	// (its settings plus the entries found in its own files,
	// settings.JoinFound) match the file: it counts as one the package
	// manager writes.
	Generated bool
}

// Blocker is a task or pull request other tasks waited on (rule 10).
type Blocker struct {
	Ref    string // "#44"
	IsPull bool   // a pull request; otherwise a task
	// Tasks are the tasks that waited on it.
	Tasks []BlockedTask
	// Root is where the wait really ends, from following After: lines
	// (saved facts): the first thing nobody can take. Empty when it wasn't
	// worked out: Ref is named then. NotTask is true when Root isn't a task
	// for agents, so only a person can do it, make it a task or drop it
	// from the After: line.
	Root    string
	NotTask bool
	// Gone is true when Ref is closed and nothing open follows it: the wait
	// is over, so it is never named.
	Gone bool
}

// BlockedTask is one task that waited on a blocker.
type BlockedTask struct {
	Ref    string
	Waited time.Duration
}

// SuggestInput holds the numbers the rules read, for one period and one
// group of repositories. Later rules add their own fields.
type SuggestInput struct {
	// CheckOff is true where Mergepace's merge check doesn't run, so the
	// time after a pull request opens isn't known: rules 2 to 7 aren't
	// shown.
	CheckOff bool
	// CheckRequired is true when the code host requires Mergepace's check
	// before merging.
	CheckRequired bool
	// CheckRequireUnknown is true when it isn't known whether the check is
	// required: the rule then doesn't say to require it (fail closed).
	CheckRequireUnknown bool
	// CheckPlanBlocked is true where the code host's plan doesn't allow
	// required checks (Setup's "plan" answer): requiring the check is then
	// never suggested.
	CheckPlanBlocked bool
	// MainBreaks are the merges that broke the tests on main, oldest first
	// (shown as the numbers; each one's time may overlap the others').
	MainBreaks []MainBreak
	// MainTotals is the count and the time the rule reads: red time that
	// several merges share counts once.
	MainTotals MainTotals
	// PeopleWaits is the time pull requests waited for people to approve,
	// by the kind of the line that decided them (the Line… constants).
	// Only LineDefault ("Everything else") is ever suggested on.
	PeopleWaits map[string]Wait
	// CommitsWithResults is how many commits got test results; CommitsFailed
	// how many of those failed; FixTests the time spent fixing them.
	CommitsWithResults int
	CommitsFailed      int
	FixTests           time.Duration
	// PullsReviewed is how many pull requests were reviewed;
	// PullsChangesAsked how many of those had changes asked; FixReview the
	// time spent fixing them; ChangesAskedRounds how many times changes
	// were asked in all.
	PullsReviewed      int
	PullsChangesAsked  int
	FixReview          time.Duration
	ChangesAskedRounds int
	// TestWaitUsual and TestWaitSlowest are the usual (median) and the
	// longest wait for a commit's tests. TestsWaited is the time waiting
	// for tests in all, and AllWaited the time in every waiting part, so
	// tests' share of all waiting is TestsWaited / AllWaited.
	TestWaitUsual   time.Duration
	TestWaitSlowest time.Duration
	TestsWaited     time.Duration
	AllWaited       time.Duration
	// TestRuns is how many test runs started; TestRunsStopped how many of
	// them a newer push stopped, and StoppedRan how long those ran.
	TestRuns        int
	TestRunsStopped int
	StoppedRan      time.Duration
	// Files are the files changed by more than one open pull request at
	// once or that tasks waited for, in any order.
	Files []FileUse
	// Generated are the repository's generated files in force: its
	// settings' config.Generated with the entries found in its own files
	// joined in (settings.JoinFound). A file matching one counts as
	// generated (FileUse.Generated) even when its row doesn't say so.
	Generated []string
	// TasksTaken is how many tasks were taken (takeovers by the same owner
	// don't count); TasksGivenBack and TasksRanOut how many of them ended
	// without a pull request, given back or out of time. ClaimLength is the
	// claim length in force.
	TasksTaken     int
	TasksGivenBack int
	TasksRanOut    int
	ClaimLength    time.Duration
	// ReviewerWaits is the time pull requests waited for the reviewer
	// agent (rule 2). ReviewerRuns is how many times the reviewer ran and
	// ReviewerGap the usual gap between runs (unknown, and not named, with
	// fewer than 2 runs). StartsHeldBudget and
	// StartsHeldLimit are the reviewer starts held back by the daily budget
	// and by the launcher's hourly limit. ReviewerLauncherWorks is true
	// when Mergepace can start the reviewer through a working launcher;
	// ReviewerAgent is its name, for the link ("" shows none).
	ReviewerWaits         Wait
	ReviewerRuns          int
	ReviewerGap           time.Duration
	StartsHeldBudget      int
	StartsHeldLimit       int
	ReviewerLauncherWorks bool
	ReviewerAgent         string
	// MergeWaits is the time approved pull requests waited to be merged
	// (rule 4). BuilderLauncherWorks is true when a builder launcher
	// works; BuilderAgent is its name, for the link.
	MergeWaits           Wait
	BuilderLauncherWorks bool
	BuilderAgent         string
	// Blockers are the tasks and pull requests other tasks waited on
	// (rule 10), in any order.
	Blockers []Blocker

	// Agents are each agent's runs over the last 24 hours (rule 8).
	Agents []AgentRuns
	// AgentWaits is the time tasks waited for an agent (rule 12).
	AgentWaits Wait
	// MergeUsual is the usual time to merge; MergeGoal the "Aim to merge
	// within" goal (pace.target_merge_hours), 0 for the default of 2 h
	// (rule 12).
	MergeUsual time.Duration
	MergeGoal  time.Duration
	// MainRedShare is the share of the period main's tests were failing,
	// 0 to 1 (rule 12).
	MainRedShare float64
	// NoTaskAnswers counts the "no task" answers next_task gave in the
	// period, by code (the Answer… constants) (rule 12).
	NoTaskAnswers map[string]int
	// MostAgentsToday is today's most agents working at the same time
	// (rules 8 and 12).
	MostAgentsToday int

	// UsageRuns is how many runs the period had and UsageRunsReported how
	// many of them reported their usage; UsageTotal is the reported usage in
	// tokens (rules 13 and 15).
	UsageRuns         int
	UsageRunsReported int
	UsageTotal        int64
	// ReviewUsage is the usage of reviews in tokens, ReviewRounds how many
	// reviews were done in all (PullsReviewed pull requests, some more than
	// once) (rule 13).
	ReviewUsage  int64
	ReviewRounds int
	// TierMismatches are the tasks that ran on a stronger launcher because
	// none of their tier worked (rule 14), in any order.
	TierMismatches []TierMismatch
	// ThrownUsage is the usage in tokens on work thrown away, by kind (the
	// Thrown… constants); ThrownTasks how many tasks were given back or ran
	// out (rule 15).
	ThrownUsage map[string]int64
	ThrownTasks int
	// BudgetHolds is how many starts and answers a usage budget held;
	// BudgetWindow says its window as in "5-hour"; TasksWaiting and
	// ReviewsWaiting how many tasks and reviews waited meanwhile (rule 16).
	BudgetHolds    int
	BudgetWindow   string
	TasksWaiting   int
	ReviewsWaiting int

	// Flaky are the tests that failed and then passed on the same commit
	// in the last 7 days (rule 17), in any order.
	Flaky []FlakyTest

	// MergeLimit is the merges an hour the code host's "branches must be up
	// to date" rule allows when that is what holds the pace target down (the
	// ceiling of the pace, route.Status.MergesPerHour; 0 when merging isn't
	// the limit); MergeCIMinutes is the median minutes a pull request's CI
	// takes (rule 18).
	MergeLimit     int
	MergeCIMinutes float64

	// RepeatedFindings are the file patterns that blocking review findings
	// named in RepeatedFindingsMin or more pull requests in the last 14
	// days, the most first (rule 19).
	RepeatedFindings []RepeatedFinding

	// Flow is what the flow rules 20 to 25 read (suggest_flow.go).
	Flow FlowInput

	// OpenTasks are the open tasks rule 26 reads, with the agent runs and
	// test runs each took so far (suggest_flow_rules2.go).
	OpenTasks []FlowTask
	// EmptyStarts is what rule 27 reads: the last 24 hours' starts that
	// found no task, by start reason (EmptyStartsByReason).
	EmptyStarts EmptyByReason
}

// RepeatedFinding is one file pattern ("internal/web/*.go") and in how
// many pull requests reviews asked for changes on files matching it (rule
// 19): each pull request counts once, however many reviews or rounds it
// had (#2783).
type RepeatedFinding struct {
	Pattern string
	Reviews int   // pull requests
	PRs     []int // those pull requests, newest first (as many as were read)
}

// RepeatedFindingsMin is how many pull requests' reviews must name one
// pattern in 14 days for rule 19.
const RepeatedFindingsMin = 3

// TierMismatch is tasks of one tier that ran on a stronger launcher (rule
// 14). Tier and RanOn are "light", "standard" or "strong"; Usage is the
// tokens those Tasks used.
type TierMismatch struct {
	Tier  string
	RanOn string
	Tasks int
	Usage int64
}

// The codes of next_task's "no task" answers (internal/route), as rules 8
// and 12 read them.
const (
	AnswerNoFreeTask  = "no_free_task" // no ready task
	AnswerPaceReached = "pace_reached" // the most agents allowed are working
	AnswerFilesInUse  = "files_in_use" // every ready task changes files in use
	AnswerMainBroken  = "main_broken"  // tests are failing on main
)

// AgentRuns is one agent's runs over the last 24 hours.
type AgentRuns struct {
	Name     string
	Reviewer bool // the reviewer agent
	// StartedByMergepace is true when Mergepace starts this agent (a
	// working launcher): rule 8 is then KindDone.
	StartedByMergepace bool
	Runs               int
	Idle               int // runs that did nothing
	// Answers counts the "no task" answers its runs got, by code.
	Answers map[string]int
}

// Suggest applies the rules to in and returns the suggestions to show,
// problems first: main_breaks, then by time involved, most first. It
// returns nil when nothing is to be suggested. Whether there is enough data
// at all is EnoughData's question, asked by the caller first.
func Suggest(in SuggestInput) []Suggestion {
	var out []Suggestion
	for _, rule := range []func(SuggestInput) (Suggestion, bool){
		mainBreaks, reviewerWait, peopleWait, mergeWait, testsWait, testsFail, changesAsked, idleRuns, fileClash, waitsOnTask, tasksDropped, roomForMore,
		usageReviews, tierMismatch, usageThrown, budgetHeld, flakyTest, mergeLimit, repeatedFindings,
		catchUp, folderQueue, trainIdle, runnerWait, mainPerMerge, openLimitFull,
		oneFileTasks, emptyStarts,
	} {
		if s, ok := rule(in); ok {
			if s.Kind == "" {
				s.Kind = KindAsk
			}
			out = append(out, s)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if (a.ID == SuggestMainBreaks) != (b.ID == SuggestMainBreaks) {
			return a.ID == SuggestMainBreaks
		}
		// Usage rules (13 to 16) last, by the usage involved, most first.
		if au, bu := isUsageRule(a.ID), isUsageRule(b.ID); au != bu {
			return bu
		} else if au {
			return a.UsageInvolved > b.UsageInvolved
		}
		// Rules with a time involved first, most first; those with none
		// (idle_runs) after them, by count.
		if timed := a.TimeInvolved > 0; timed != (b.TimeInvolved > 0) {
			return timed
		} else if !timed {
			return a.Count > b.Count
		}
		return a.TimeInvolved > b.TimeInvolved
	})
	return out
}

// EnoughData reports whether a period with endedAgentPulls ended agent
// pull requests has enough for suggestions (5 or more).
func EnoughData(endedAgentPulls int) bool {
	return endedAgentPulls >= MinEndedPulls
}

// NothingToSuggest is shown when there is enough data and no rule holds.
func NothingToSuggest() string {
	return "Nothing to change right now. Mergepace checks again every 15 minutes."
}

// NotEnoughYet is shown while the period has fewer than 5 ended agent pull
// requests; soFar is how many it has.
func NotEnoughYet(soFar int) string {
	return "Not enough yet: suggestions need at least 5 pull requests from agents in a repository. So far: " +
		strconv.Itoa(soFar) + "."
}

// Duration says d in words: wording.Duration, the one format.
func Duration(d time.Duration) string { return wording.Duration(d) }

// Rule 1: at least 1 merge broke main, and main failed 30 min or more in
// total after those merges.
func mainBreaks(in SuggestInput) (Suggestion, bool) {
	total, n := in.MainTotals.RedAfterMerge, in.MainTotals.Merges
	nums := make([]Number, 0, len(in.MainBreaks))
	for _, b := range in.MainBreaks {
		nums = append(nums, Number{Label: "Main failed after #" + strconv.Itoa(b.Pull), Value: Duration(b.Failed)})
	}
	if n < 1 || total < 30*time.Minute {
		return Suggestion{}, false
	}
	s := Suggestion{
		ID:           SuggestMainBreaks,
		Numbers:      nums,
		Why:          "Shown when at least 1 merge broke the tests on main and they failed 30 min or more in total after those merges.",
		TimeInvolved: total,
	}
	merges := plural(n, "merge", "merges")
	if in.CheckRequireUnknown && !in.CheckRequired && !in.CheckPlanBlocked {
		// Not known whether the check is required: never say to require it.
		return Suggestion{}, false
	}
	if in.CheckPlanBlocked && !in.CheckRequired {
		failing := "failing in total"
		if n == 1 {
			failing = "failing"
		}
		s.Sentence = fmt.Sprintf("%s broke the tests on main (%s %s): the code host's plan here doesn't let Mergepace's check be required, so merges can't be stopped while its tests fail. Fix the tests on main first.",
			merges, Duration(total), failing)
	} else if !in.CheckRequired {
		failing := "failing in total"
		if n == 1 {
			failing = "failing"
		}
		s.Sentence = fmt.Sprintf("%s broke the tests on main (%s %s): make Mergepace's check required, so nothing merges while its tests fail.",
			merges, Duration(total), failing)
		s.Anchor = AnchorRequireCheck
	} else {
		their := "their"
		if n == 1 {
			their = "its"
		}
		s.Sentence = fmt.Sprintf("%s broke the tests on main (%s failing) though %s own tests passed: have the code host test pull requests on the newest main before they merge.",
			merges, Duration(total), their)
		s.HostLink = HostBranchSettings
	}
	return s, true
}

// waitStats is the numbers shared by the wait rules: times, average and
// longest. ok is false below 5 times or under a 30 min average.
func waitStats(w Wait) (avg time.Duration, nums []Number, ok bool) {
	if w.Times < 5 {
		return 0, nil, false
	}
	avg = w.Total / time.Duration(w.Times)
	if avg < 30*time.Minute {
		return 0, nil, false
	}
	return avg, []Number{
		{"Times waited", strconv.Itoa(w.Times)},
		{"Average wait", Duration(avg)},
		{"Longest wait", Duration(w.Longest)},
	}, true
}

// Rule 2: 5 or more times a pull request waited for the reviewer agent,
// average 30 min or more.
func reviewerWait(in SuggestInput) (Suggestion, bool) {
	avg, nums, ok := waitStats(in.ReviewerWaits)
	if in.CheckOff || !ok {
		return Suggestion{}, false
	}
	start := ""
	if in.ReviewerAgent != "" {
		start = AnchorStartPrefix + in.ReviewerAgent
	}
	// No reviewer run known isn't "0 runs" next to reviews that happened,
	// and a gap needs two runs: with fewer, or one that rounds to 0 min,
	// it is unknown and not named (#3222).
	if in.ReviewerRuns > 0 {
		nums = append(nums, Number{"Reviewer runs", strconv.Itoa(in.ReviewerRuns)})
	}
	gapKnown := in.ReviewerRuns >= 2 && in.ReviewerGap >= 30*time.Second
	if gapKnown {
		nums = append(nums, Number{"Usual gap between runs", Duration(in.ReviewerGap)})
	}
	s := Suggestion{
		ID:           SuggestReviewerWait,
		Numbers:      nums,
		Why:          "Shown when pull requests waited for the reviewer agent at least 5 times and the average wait is 30 min or more.",
		TimeInvolved: in.ReviewerWaits.Total,
	}
	held, limit := max(in.StartsHeldBudget, 0), max(in.StartsHeldLimit, 0)
	switch {
	case !in.ReviewerLauncherWorks && gapKnown:
		s.Sentence = fmt.Sprintf("Reviews wait %s on average and the reviewer runs about every %s: let Mergepace start it when a pull request is ready, or run it every 30 min.",
			Duration(avg), Duration(in.ReviewerGap))
		s.Anchor = start
	case !in.ReviewerLauncherWorks:
		s.Sentence = fmt.Sprintf("Reviews wait %s on average: let Mergepace start the reviewer when a pull request is ready, or run it every 30 min.",
			Duration(avg))
		s.Anchor = start
	case held > 0 && held >= limit:
		s.Sentence = fmt.Sprintf("Reviews wait %s on average: Mergepace couldn't start the reviewer %d times because today's start budget was used up. Raise the daily budget.",
			Duration(avg), held)
		s.Anchor = AnchorBudget
		s.Numbers = append(s.Numbers, Number{"Starts held back by the budget", strconv.Itoa(held)})
	case limit > 0:
		s.Sentence = fmt.Sprintf("Reviews wait %s on average: Mergepace couldn't start the reviewer %d times because the launcher's hourly limit was reached. Add a second reviewer launcher.",
			Duration(avg), limit)
		s.Anchor = start
		s.Numbers = append(s.Numbers, Number{"Starts held back by the hourly limit", strconv.Itoa(limit)})
	default:
		s.Sentence = fmt.Sprintf("Reviews wait %s on average. Mergepace starts a reviewer for each pull request waiting for review.",
			Duration(avg))
		s.Kind = KindDone
		s.Anchor = AnchorTwoTasks
	}
	return s, true
}

// Rule 4: 5 or more times an approved pull request waited to be merged,
// average 30 min or more.
func mergeWait(in SuggestInput) (Suggestion, bool) {
	avg, nums, ok := waitStats(in.MergeWaits)
	if in.CheckOff || !ok {
		return Suggestion{}, false
	}
	s := Suggestion{
		ID:           SuggestMergeWait,
		Numbers:      nums,
		Why:          "Shown when approved pull requests waited to be merged at least 5 times and the average wait is 30 min or more.",
		TimeInvolved: in.MergeWaits.Total,
	}
	if !in.BuilderLauncherWorks {
		s.Sentence = fmt.Sprintf("Approved pull requests wait %s before they're merged: let Mergepace start a builder to merge them.", Duration(avg))
		if in.BuilderAgent != "" {
			s.Anchor = AnchorStartPrefix + in.BuilderAgent
		}
	} else {
		s.Sentence = fmt.Sprintf("Approved pull requests wait %s before they're merged: tell builders to merge their ready pull requests before taking new work.", Duration(avg))
		s.Anchor = AnchorInstructions
	}
	return s, true
}

// Rule 10: 3 or more tasks waited on the same blocker. Only the blocker
// with the most waiting is shown (then the most tasks, then the lowest
// reference): the same rule is never shown twice for the same repositories.
func waitsOnTask(in SuggestInput) (Suggestion, bool) {
	var best *Blocker
	var bestTotal time.Duration
	total := func(b *Blocker) (t time.Duration) {
		for _, k := range b.Tasks {
			t += max(k.Waited, 0)
		}
		return t
	}
	for i := range in.Blockers {
		b := &in.Blockers[i]
		if len(b.Tasks) < 3 || b.Gone {
			continue
		}
		t := total(b)
		if best == nil || t > bestTotal ||
			t == bestTotal && (len(b.Tasks) > len(best.Tasks) || len(b.Tasks) == len(best.Tasks) && b.Ref < best.Ref) {
			best, bestTotal = b, t
		}
	}
	if best == nil {
		return Suggestion{}, false
	}
	ref := best.Ref
	if best.Root != "" && !best.IsPull {
		ref = best.Root
	}
	nums := make([]Number, 0, len(best.Tasks))
	for _, k := range best.Tasks {
		nums = append(nums, Number{Label: k.Ref, Value: Duration(k.Waited)})
	}
	s := Suggestion{
		ID:           SuggestWaitsOnTask,
		Numbers:      nums,
		Why:          "Shown when 3 or more tasks waited on the same blocker.",
		HostRef:      ref,
		Kind:         KindAuto, // the blocker goes first until it is done
		TimeInvolved: bestTotal,
	}
	if best.IsPull {
		s.Sentence = fmt.Sprintf("%d tasks waited on pull request %s for %s in total: get it reviewed and merged first.",
			len(best.Tasks), best.Ref, Duration(bestTotal))
		s.HostLink = HostPull
	} else if best.NotTask {
		s.Sentence = fmt.Sprintf("%d tasks waited on %s for %s in total, and %s isn't a task for agents. %s",
			len(best.Tasks), best.Ref, Duration(bestTotal), ref, wording.NotTaskFix([]string{ref}))
		s.HostLink = HostTask
	} else {
		s.Sentence = fmt.Sprintf("%d tasks waited on %s for %s in total: get %s done first.",
			len(best.Tasks), best.Ref, Duration(bestTotal), ref)
		s.HostLink = HostTask
	}
	return s, true
}

// Rule 3: 3 or more times a pull request decided by "Everything else" waited
// for people, average 2 h or more. Waits under any other line (risky
// files, security alerts, tests, labels) never count: people stay there.
func peopleWait(in SuggestInput) (Suggestion, bool) {
	w := in.PeopleWaits[LineDefault]
	if in.CheckOff || w.Times < 3 {
		return Suggestion{}, false
	}
	avg := w.Total / time.Duration(w.Times)
	if avg < 2*time.Hour {
		return Suggestion{}, false
	}
	return Suggestion{
		ID: SuggestPeopleWait,
		Sentence: "Pull requests wait " + Duration(avg) +
			" on average for a person to approve: let a reviewer agent approve them (question 2), and keep people for risky files.",
		Numbers: []Number{
			{"Times waited", strconv.Itoa(w.Times)},
			{"Average wait", Duration(avg)},
			{"Longest wait", Duration(w.Longest)},
		},
		Why:          `Shown when pull requests decided by "Everything else" waited for a person to approve at least 3 times and the average wait is 2 h or more.`,
		Anchor:       AnchorWho,
		TimeInvolved: w.Total,
	}, true
}

// Rule 6: 10 or more commits got test results and 30% or more failed.
func testsFail(in SuggestInput) (Suggestion, bool) {
	c, f := in.CommitsWithResults, in.CommitsFailed
	if in.CheckOff || c < 10 || f*10 < c*3 {
		return Suggestion{}, false
	}
	return Suggestion{
		ID: SuggestTestsFail,
		Sentence: fmt.Sprintf("Tests failed on %d of %d commits, then took %s to fix: tell builders to run the tests before they push.",
			f, c, Duration(in.FixTests)),
		Numbers: []Number{
			{"Commits with test results", strconv.Itoa(c)},
			{"Failed", strconv.Itoa(f)},
			{"Time fixing", Duration(in.FixTests)},
		},
		Why:          "Shown when at least 10 commits got test results and 30% or more failed.",
		Anchor:       AnchorInstructions,
		TimeInvolved: in.FixTests,
	}, true
}

// Rule 7: 5 or more pull requests were reviewed and 40% or more had
// changes asked.
func changesAsked(in SuggestInput) (Suggestion, bool) {
	r, c := in.PullsReviewed, in.PullsChangesAsked
	if in.CheckOff || r < 5 || c*10 < r*4 {
		return Suggestion{}, false
	}
	return Suggestion{
		ID: SuggestChangesAsked,
		Sentence: fmt.Sprintf("%d of %d pull requests needed changes after review (%s of fixing): add what the reviewer usually asks for to what agents are told with each task.",
			c, r, Duration(in.FixReview)),
		Numbers: []Number{
			{"Pull requests reviewed", strconv.Itoa(r)},
			{"With changes asked", strconv.Itoa(c)},
			{"Time fixing", Duration(in.FixReview)},
			{"Times changes were asked", strconv.Itoa(in.ChangesAskedRounds)},
		},
		Why:          "Shown when at least 5 pull requests were reviewed and 40% or more had changes asked.",
		Anchor:       AnchorInstructions,
		TimeInvolved: in.FixReview,
	}, true
}

// Rule 5: 10 or more commits got test results, the usual wait for tests
// is 10 min or more, and either 20% or more of test runs were stopped by a
// newer push, or tests are 25% or more of all waiting.
func testsWait(in SuggestInput) (Suggestion, bool) {
	if in.CheckOff || in.CommitsWithResults < 10 || in.TestWaitUsual < 10*time.Minute {
		return Suggestion{}, false
	}
	stoppedOften := in.TestRuns > 0 && in.TestRunsStopped*5 >= in.TestRuns
	bigShare := in.AllWaited > 0 && in.TestsWaited*4 >= in.AllWaited
	if !stoppedOften && !bigShare {
		return Suggestion{}, false
	}
	s := Suggestion{
		ID: SuggestTestsWait,
		Numbers: []Number{
			{"Commits with test results", strconv.Itoa(in.CommitsWithResults)},
			{"Usual wait for tests", Duration(in.TestWaitUsual)},
			{"Slowest wait for tests", Duration(in.TestWaitSlowest)},
			{"Runs stopped by a newer push", fmt.Sprintf("%d of %d", in.TestRunsStopped, in.TestRuns)},
			{"Time those runs ran", Duration(in.StoppedRan)},
		},
		Why: "Shown when at least 10 commits got test results, the usual wait for tests is 10 min or more, " +
			"and 20% or more of test runs were stopped by a newer push or tests are 25% or more of all waiting.",
		TimeInvolved: in.TestsWaited,
	}
	if stoppedOften {
		s.Sentence = fmt.Sprintf("Tests take %s and %d of %d runs were stopped by a newer push: add Mergepace's light first step, "+
			"so replaced commits skip the slow tests. Keep your required tests reporting a result.",
			Duration(in.TestWaitUsual), in.TestRunsStopped, in.TestRuns)
		s.DocLink = DocLightFirstStep
		s.OpenPullRequest = true
	} else {
		share := int(math.Round(100 * float64(in.TestsWaited) / float64(in.AllWaited)))
		s.Sentence = fmt.Sprintf("Tests are %d%% of all waiting, %s per commit: run the slow ones only when their files change, or add test machines.",
			share, Duration(in.TestWaitUsual))
		s.HostLink = HostTestRuns
	}
	return s, true
}

// Rule 9: a file was changed by 4 or more open pull requests at once, or 3
// or more tasks waited for it. Only the file with the most waiting (then
// the most pull requests at once) is shown: the same rule is never shown
// twice for the same repositories.
func fileClash(in SuggestInput) (Suggestion, bool) {
	var f *FileUse
	for i := range in.Files {
		c := &in.Files[i]
		if c.MostAtOnce < 4 && c.TasksWaited < 3 {
			continue
		}
		if f == nil || c.Waited > f.Waited ||
			c.Waited == f.Waited && (c.MostAtOnce > f.MostAtOnce || c.MostAtOnce == f.MostAtOnce && c.Path < f.Path) {
			f = c
		}
	}
	if f == nil {
		return Suggestion{}, false
	}
	s := Suggestion{
		ID: SuggestFileClash,
		Numbers: []Number{
			{"File", f.Path},
			{"Most pull requests at once", strconv.Itoa(f.MostAtOnce)},
			{"Average pull requests at once", strconv.FormatFloat(f.AverageAtOnce, 'f', 1, 64)},
			{"Tasks that waited for it", strconv.Itoa(f.TasksWaited)},
			{"Time they waited", Duration(f.Waited)},
		},
		Why:          "Shown when a file was changed by 4 or more open pull requests at once, or 3 or more tasks waited for it.",
		Anchor:       AnchorHot,
		TimeInvolved: f.Waited,
	}
	changed := fmt.Sprintf("%s was changed by %s at once", f.Path, plural(f.MostAtOnce, "pull request", "pull requests"))
	generated := f.Generated || lockFiles[path.Base(f.Path)] || match.Any(in.Generated, f.Path)
	if !generated {
		// Mergepace would list the file on routing.one_at_a_time itself.
		s.Kind = KindAuto
	}
	switch {
	case generated && f.MostAtOnce < 4:
		// Shown only because tasks waited: say that, not "1 pull request".
		s.Sentence = fmt.Sprintf("%s for %s: put dependency updates in one task.",
			plural(f.TasksWaited, "task waited", "tasks waited"), f.Path)
	case generated:
		s.Sentence = changed + ": put dependency updates in one task."
	case f.TasksWaited > 0:
		s.Sentence = fmt.Sprintf("%s and %s for it: split the file, or list it on tasks' \"Paths:\" line so Mergepace hands them out one at a time.",
			changed, plural(f.TasksWaited, "task waited", "tasks waited"))
	default:
		s.Sentence = changed + ": split the file, or list it on tasks' \"Paths:\" line so Mergepace hands them out one at a time."
	}
	return s, true
}

// Rule 11: 3 or more tasks taken, and 25% or more ended without a pull
// request.
func tasksDropped(in SuggestInput) (Suggestion, bool) {
	taken, back, out := in.TasksTaken, max(in.TasksGivenBack, 0), max(in.TasksRanOut, 0)
	dropped := back + out
	if taken < 3 || dropped == 0 || dropped*4 < taken {
		return Suggestion{}, false
	}
	// The claim length is a setting in minutes ("Your claim lasts 120
	// minutes"), so it is said in minutes too.
	claim := strconv.FormatInt(int64(math.Round(in.ClaimLength.Minutes())), 10) + " min"
	s := Suggestion{
		ID: SuggestTasksDropped,
		Numbers: []Number{
			{"Tasks taken", strconv.Itoa(taken)},
			{"Given back", strconv.Itoa(back)},
			{"Ran out of time", strconv.Itoa(out)},
			{"Claim length", claim},
		},
		Why: "Shown when at least 3 tasks were taken and 25% or more ended without a pull request.",
		// The time held by claims that ran out; tasks given back have no
		// known time.
		TimeInvolved: time.Duration(out) * max(in.ClaimLength, 0),
	}
	if out*2 > dropped {
		s.Sentence = fmt.Sprintf("%d of %d tasks taken ended without a pull request; %d ran out of time after %s: make tasks smaller, or give agents longer.",
			dropped, taken, out, claim)
		s.Anchor = AnchorPace
	} else {
		// Counts the tasks given back only, as the sentence says; those
		// that ran out are in the numbers.
		s.Sentence = fmt.Sprintf("%d of %d tasks taken were given back without a pull request: check those tasks are clear and small enough.",
			back, taken)
		s.Anchor = AnchorAll
	}
	return s, true
}

// Rule 8: one agent had 4 or more runs in the last 24 hours and half or
// more did nothing. The agent with the most idle runs is shown (then the
// most runs, then the name). The variant follows the most common answer it
// got; when that was "tests are failing on main" nothing is shown (holding
// back is intended then), and so when no known answer was counted.
func idleRuns(in SuggestInput) (Suggestion, bool) {
	var a *AgentRuns
	for i := range in.Agents {
		c := &in.Agents[i]
		if c.Runs < 4 || c.Idle*2 < c.Runs {
			continue
		}
		if a == nil || c.Idle > a.Idle ||
			c.Idle == a.Idle && (c.Runs > a.Runs || c.Runs == a.Runs && c.Name < a.Name) {
			a = c
		}
	}
	if a == nil {
		return Suggestion{}, false
	}
	s := Suggestion{
		ID:    SuggestIdleRuns,
		Count: a.Idle,
		Kind:  kindForStarted(a.StartedByMergepace),
		Numbers: []Number{
			{"Runs", strconv.Itoa(a.Runs)},
			{"Did nothing", strconv.Itoa(a.Idle)},
		},
		Why: "Shown when one agent had 4 or more runs in the last 24 hours and half or more did nothing.",
	}
	// The reviewer variant ignores the answers, main_broken included, on
	// purpose: the design's rule 8 gives the reviewer one sentence and
	// keeps "not shown when tests are failing on main" for the builder's
	// answers, which come from asking for tasks (reviewers don't).
	if a.Reviewer {
		s.Sentence = fmt.Sprintf("The reviewer found nothing to review in %d of %d runs in the last 24 hours: let Mergepace start it only when a pull request is ready.", a.Idle, a.Runs)
		s.Anchor = AnchorStartPrefix + a.Name
		return s, true
	}
	// The most common answer; on a tie the earlier of this list wins, so a
	// tie with main_broken hides the rule.
	code, most := "", 0
	for _, c := range []string{AnswerMainBroken, AnswerNoFreeTask, AnswerPaceReached, AnswerFilesInUse} {
		if n := a.Answers[c]; n > most {
			code, most = c, n
		}
	}
	for _, c := range []string{AnswerNoFreeTask, AnswerPaceReached, AnswerFilesInUse, AnswerMainBroken} {
		s.Numbers = append(s.Numbers, Number{"Answer: " + answerWords[c], strconv.Itoa(max(a.Answers[c], 0))})
	}
	took := fmt.Sprintf("%s took no task in %d of %d runs in the last 24 hours", a.Name, a.Idle, a.Runs)
	switch code {
	case AnswerNoFreeTask:
		s.Sentence = took + ": there were no ready tasks. Add more ready tasks, or pause one builder."
		s.Anchor = AnchorYours
	case AnswerPaceReached:
		s.Sentence = fmt.Sprintf("%s: %s already working, the most allowed. One builder is enough right now, or allow more at the same time.",
			took, plural(in.MostAgentsToday, "agent was", "agents were"))
		s.Anchor = AnchorPace
	case AnswerFilesInUse:
		s.Sentence = took + ": every ready task changes files already being changed. Split those tasks."
	default:
		return Suggestion{}, false
	}
	return s, true
}

// kindForStarted is rule 8's kind: done when Mergepace starts the agent.
func kindForStarted(started bool) Kind {
	if started {
		return KindDone
	}
	return KindAsk
}

var answerWords = map[string]string{
	AnswerNoFreeTask:  "no ready task",
	AnswerPaceReached: "most agents allowed are working",
	AnswerFilesInUse:  "files in use",
	AnswerMainBroken:  "tests failing on main",
}

// Rule 12: 5 or more times a task waited for an agent, average 1 h or
// more, the usual time to merge is at most half the "Aim to merge within"
// goal, tests failed on main less than 5% of the time, and half or more of
// the "no task" answers were "the most agents are working". With no time
// to merge known yet (MergeUsual 0 or less) it isn't shown: the sentence
// would say work "merged in 0 min".
func roomForMore(in SuggestInput) (Suggestion, bool) {
	w := in.AgentWaits
	if in.CheckOff || w.Times < 5 {
		return Suggestion{}, false
	}
	avg := w.Total / time.Duration(w.Times)
	goal := in.MergeGoal
	if goal <= 0 {
		goal = 2 * time.Hour
	}
	if avg < time.Hour || in.MergeUsual <= 0 || in.MergeUsual*2 > goal || in.MainRedShare >= 0.05 {
		return Suggestion{}, false
	}
	var all int
	for _, n := range in.NoTaskAnswers {
		all += max(n, 0)
	}
	if all == 0 || max(in.NoTaskAnswers[AnswerPaceReached], 0)*2 < all {
		return Suggestion{}, false
	}
	more := in.MostAgentsToday + 1
	return Suggestion{
		ID: SuggestRoomForMore,
		Sentence: fmt.Sprintf("Tasks waited %s on average for an agent while work merged in %s: allow up to %d agents at the same time.",
			Duration(avg), Duration(in.MergeUsual), more),
		Numbers: []Number{
			{"Times waited", strconv.Itoa(w.Times)},
			{"Average wait", Duration(avg)},
			{"Time to merge", Duration(in.MergeUsual)},
			{"Most agents at the same time today", strconv.Itoa(in.MostAgentsToday)},
		},
		Why: "Shown when tasks waited for an agent at least 5 times with an average of 1 h or more, the usual time to merge is at most half the \"Aim to merge within\" goal, " +
			"tests failed on main less than 5% of the time, and half or more of the \"no task\" answers were \"the most agents are working\".",
		Anchor:       AnchorPace,
		TimeInvolved: w.Total,
	}, true
}

func isUsageRule(id string) bool {
	switch id {
	case SuggestUsageReviews, SuggestTierMismatch, SuggestUsageThrown, SuggestBudgetHeld:
		return true
	}
	return false
}

// pct says part of whole as a rounded percentage.
func pct(part, whole int64) int {
	return int(math.Round(float64(part) * 100 / float64(whole)))
}

// Rule 13: 5 or more pull requests were reviewed, reported usage covers 70%
// or more of runs, and reviews are 40% or more of usage.
func usageReviews(in SuggestInput) (Suggestion, bool) {
	if in.PullsReviewed < 5 || in.ReviewRounds <= 0 || in.UsageTotal <= 0 || in.UsageRuns <= 0 ||
		in.UsageRunsReported*10 < in.UsageRuns*7 || in.ReviewUsage*10 < in.UsageTotal*4 {
		return Suggestion{}, false
	}
	share := pct(in.ReviewUsage, in.UsageTotal)
	avg := float64(in.ReviewRounds) / float64(in.PullsReviewed)
	s := Suggestion{
		ID: SuggestUsageReviews,
		Numbers: []Number{
			{"Share of usage", strconv.Itoa(share) + "%"},
			{"Pull requests reviewed", strconv.Itoa(in.PullsReviewed)},
			{"Reviews per pull request", strconv.FormatFloat(math.Round(avg*10)/10, 'f', 1, 64)},
			{"Usage per review", "about " + usage.Short(in.ReviewUsage/int64(in.ReviewRounds))},
		},
		Why:           "Shown when 5 or more pull requests were reviewed, reported usage covers 70% or more of runs, and reviews are 40% or more of usage.",
		UsageInvolved: in.ReviewUsage,
	}
	if avg >= 2 {
		s.Sentence = fmt.Sprintf("Reviews used %d%% of usage, mostly on pull requests reviewed %d times or more: add what the reviewer usually asks for to what agents are told with each task.",
			share, int(avg))
		s.Anchor = AnchorInstructions
	} else {
		s.Sentence = fmt.Sprintf("Reviews used %d%% of usage, about %s tokens each: tell the reviewer to read only the changed files and their tests.",
			share, usage.Short(in.ReviewUsage/int64(in.ReviewRounds)))
		s.Anchor = AnchorTwoTasks
	}
	return s, true
}

var tierRank = map[string]int{"light": 0, "standard": 1, "strong": 2}

// Rule 14: 5 or more tasks of one tier ran on a stronger launcher because
// none of their tier worked. Never the other way: a risky task never gets a
// weaker launcher, so a mismatch that ran weaker is ignored. The tier with
// the most tasks is shown.
func tierMismatch(in SuggestInput) (Suggestion, bool) {
	var m *TierMismatch
	for i := range in.TierMismatches {
		c := &in.TierMismatches[i]
		lo, ok1 := tierRank[c.Tier]
		hi, ok2 := tierRank[c.RanOn]
		if !ok1 || !ok2 || hi <= lo || c.Tasks < 5 {
			continue
		}
		if m == nil || c.Tasks > m.Tasks || c.Tasks == m.Tasks && c.Tier < m.Tier {
			m = c
		}
	}
	if m == nil {
		return Suggestion{}, false
	}
	sentence := fmt.Sprintf("%d %s tasks ran on the %s launcher (no %s launcher works).", m.Tasks, m.Tier, m.RanOn, m.Tier)
	if m.Usage > 0 {
		sentence += fmt.Sprintf(" %s tasks here use about %s tokens each on it: add a %s launcher.",
			strings.ToUpper(m.Tier[:1])+m.Tier[1:], usage.Short(m.Usage/int64(m.Tasks)), m.Tier)
	} else {
		sentence += " Add a " + m.Tier + " launcher."
	}
	return Suggestion{
		ID:       SuggestTierMismatch,
		Sentence: sentence,
		Numbers: []Number{
			{"Tasks", strconv.Itoa(m.Tasks)},
			{"Usage on the stronger launcher", "about " + usage.Short(m.Usage)},
		},
		Why:           "Shown when 5 or more tasks of one tier ran on a stronger launcher because none of their tier worked.",
		Anchor:        AnchorStartBuilder,
		UsageInvolved: m.Usage,
	}, true
}

// Rule 15: 20% or more of reported usage, and at least 500k, went on work
// thrown away. The variant is the biggest part: given back (or run out),
// closed (redone and duplicate work too) or runs that did nothing.
func usageThrown(in SuggestInput) (Suggestion, bool) {
	var back, closed, idle int64
	for k, v := range in.ThrownUsage {
		v = max(v, 0)
		switch k {
		case ThrownGivenBack, ThrownRanOut:
			back += v
		case ThrownClosed, ThrownRedone, ThrownDuplicate:
			closed += v
		case ThrownIdle:
			idle += v
		}
	}
	total := back + closed + idle
	if in.UsageTotal <= 0 || total < 500_000 || total*5 < in.UsageTotal {
		return Suggestion{}, false
	}
	share := pct(total, in.UsageTotal)
	s := Suggestion{
		ID: SuggestUsageThrown,
		Numbers: []Number{
			{"Share of usage", strconv.Itoa(share) + "%"},
			{"Thrown away", "about " + usage.Short(total)},
			{"Given back or run out", "about " + usage.Short(back)},
			{"Closed without merging", "about " + usage.Short(closed)},
			{"Runs that did nothing", "about " + usage.Short(idle)},
		},
		Why:           "Shown when 20% or more of reported usage, and at least 500k, went on work thrown away.",
		Anchor:        AnchorWaste,
		UsageInvolved: total,
	}
	switch {
	case back >= closed && back >= idle:
		s.Sentence = fmt.Sprintf("%d%% of usage went on tasks given back or run out (%s, about %s): make tasks smaller and clearer.",
			share, plural(in.ThrownTasks, "task", "tasks"), usage.Short(back))
	case closed >= idle:
		s.Sentence = fmt.Sprintf("%d%% of usage went on pull requests closed without merging: check tasks aren't done twice.", share)
	default:
		s.Sentence = fmt.Sprintf("%d%% of usage went on runs that did nothing: let Mergepace start agents only when there's work.", share)
	}
	return s, true
}

// Rule 16: 5 or more holds by a usage budget while tasks or reviews waited.
// Text only: budgets are the owner's money.
func budgetHeld(in SuggestInput) (Suggestion, bool) {
	waiting := max(in.TasksWaiting, 0) + max(in.ReviewsWaiting, 0)
	if in.BudgetHolds < 5 || waiting == 0 {
		return Suggestion{}, false
	}
	var what string
	switch {
	case in.TasksWaiting > 0 && in.ReviewsWaiting > 0:
		what = strconv.Itoa(waiting) + " tasks and reviews"
	case in.TasksWaiting > 0:
		what = plural(waiting, "task", "tasks")
	default:
		what = plural(waiting, "review", "reviews")
	}
	return Suggestion{
		ID: SuggestBudgetHeld,
		Sentence: fmt.Sprintf("Mergepace held %d starts because the %s budget was used up, while %s waited: raise that budget, or spread it over the window.",
			in.BudgetHolds, in.BudgetWindow, what),
		Numbers: []Number{
			{"Holds", strconv.Itoa(in.BudgetHolds)},
			{"Waiting", strconv.Itoa(waiting)},
		},
		Why:    "Shown when a usage budget held 5 or more starts while tasks or reviews waited.",
		Anchor: AnchorBudget,
	}, true
}

// plural is "1 merge" or "3 merges".
var plural = wording.Count

// Rule 18: merging is the limit. The code host wants branches up to date, so
// each merge makes the other pull requests run their CI again, and the pace
// target is held down to what can merge (internal/pace, merge ceiling).
func mergeLimit(in SuggestInput) (Suggestion, bool) {
	if in.MergeLimit <= 0 || in.MergeCIMinutes <= 0 {
		return Suggestion{}, false
	}
	ci := time.Duration(in.MergeCIMinutes * float64(time.Minute))
	return Suggestion{
		ID:       SuggestMergeLimit,
		Sentence: fmt.Sprintf("Each merge waits for %s of CI: make it faster or use the merge queue.", Duration(ci)),
		Numbers: []Number{
			{"Merges an hour possible", strconv.Itoa(in.MergeLimit)},
			{"Usual CI time", Duration(ci)},
		},
		Why:      "Shown when the code host needs branches to be up to date and that, not the number of agents, is what holds the number of agents Mergepace wants.",
		HostLink: HostBranchSettings,
	}, true
}

// Rule 19: blocking findings on files of one pattern appeared in the
// reviews of 3 or more pull requests in 14 days. The pattern with the most
// pull requests is shown; the others are counted.
func repeatedFindings(in SuggestInput) (Suggestion, bool) {
	top, others, ok := TopRepeatedFinding(in.RepeatedFindings, nil)
	if !ok {
		return Suggestion{}, false
	}
	nums := []Number{
		{"Files", top.Pattern},
		{"Pull requests where reviewers asked for it", strconv.Itoa(top.Reviews)},
	}
	if others > 0 {
		nums = append(nums, Number{"Other files asked for in 3 or more pull requests", strconv.Itoa(others)})
	}
	return Suggestion{
		ID:       SuggestRepeatedFindings,
		Sentence: fmt.Sprintf("Reviewers asked for the same fix %d times: make it one of the house rules.", top.Reviews),
		Numbers:  nums,
		Why:      "Shown when reviews asked for changes on files of one kind in one folder (for example internal/web/*.go) in 3 or more pull requests in 14 days.",
		Anchor:   AnchorHouseRules,
		Count:    top.Reviews,
	}, true
}

// TopRepeatedFinding is rule 19's pattern, the one rule the Report and
// Today's "Make this a rule?" (#1550) both use: of list, the pattern in the
// most pull requests, at least RepeatedFindingsMin (the first of a tie), and
// how many other patterns reached that. skip leaves patterns out (Today's
// Not now); nil leaves none out. ok is false when none qualifies.
func TopRepeatedFinding(list []RepeatedFinding, skip func(pattern string) bool) (top RepeatedFinding, others int, ok bool) {
	for _, f := range list {
		if f.Reviews < RepeatedFindingsMin || f.Pattern == "" || skip != nil && skip(f.Pattern) {
			continue
		}
		if top.Pattern == "" {
			top = f
			continue
		}
		if f.Reviews > top.Reviews {
			top = f
		}
		others++
	}
	return top, others, top.Pattern != ""
}

// The Report's tiles that lead to a suggestion (#4195).
const (
	TileMainRed     = "main_red"      // "main was red"
	TileTimeToMerge = "time_to_merge" // "Typical time to merge"
	TileMerged      = "merged"        // "pull requests merged" and how many were open at once
	TileCancelled   = "cancelled"     // "CI runs cancelled"
)

// TileSuggestion is the suggestion that fixes the number on a tile: its
// id, or "" when none of the tile's rules fires (the tile then says "On
// track"). list is what Suggest returned, so nothing is read or worked out
// again. A suggestion Mergepace already does (KindDone) has nothing to
// change, so a tile never links to one.
//
//   - main_red: main_breaks;
//   - time_to_merge: the one of reviewer_wait, people_wait, merge_wait and
//     tests_wait with the most time involved;
//   - merged: file_clash, else the pace line (room_for_more, then
//     merge_limit);
//   - cancelled: tests_wait.
func TileSuggestion(tile string, list []Suggestion) string {
	todo := make([]Suggestion, 0, len(list))
	for _, s := range list {
		if s.ShownKind() != KindDone {
			todo = append(todo, s)
		}
	}
	list = todo
	has := func(id string) bool {
		for _, s := range list {
			if s.ID == id {
				return true
			}
		}
		return false
	}
	first := func(ids ...string) string {
		for _, id := range ids {
			if has(id) {
				return id
			}
		}
		return ""
	}
	switch tile {
	case TileMainRed:
		return first(SuggestMainBreaks)
	case TileCancelled:
		return first(SuggestTestsWait)
	case TileMerged:
		return first(SuggestFileClash, SuggestRoomForMore, SuggestMergeLimit)
	case TileTimeToMerge:
		var best Suggestion
		for _, s := range list {
			switch s.ID {
			case SuggestReviewerWait, SuggestPeopleWait, SuggestMergeWait, SuggestTestsWait:
				if best.ID == "" || s.TimeInvolved > best.TimeInvolved {
					best = s
				}
			}
		}
		return best.ID
	}
	return ""
}
