// Package weakspot finds where Mergepace itself gets in the way, across
// repositories, from saved counts (docs/design/weakspots/README.md): what
// counts, when it opens a task, the task's words, and whether a fix helped.
//
// It holds rules only: no Server, store, page or clock, so every function
// takes the counts and the time it needs. Fixed rules decide, never a model.
//
// A spot is a kind and a what, both words from Mergepace's own source
// (Known): a count that says anything else is left out, so no name of a
// workspace, a repository, a file or a person can reach a task.
package weakspot

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// Kind is what sort of trouble a count is about.
type Kind string

// The kinds, as the design groups them.
const (
	// People.
	SetupStopped Kind = "setup_stopped"
	PressFailed  Kind = "press_failed"
	SlowPage     Kind = "slow_page"
	// Engine.
	PromiseBroken Kind = "promise_broken"
	SteppedIn     Kind = "stepped_in"
	NeverActs     Kind = "never_acts"
	Disagree      Kind = "disagree"
	// Rules and settings.
	WrongDefault Kind = "wrong_default"
	NeedlessHold Kind = "needless_hold"
	NoEffect     Kind = "no_effect"
	// Agents.
	WastedRun    Kind = "wasted_run"
	DoneTwice    Kind = "done_twice"
	BackAndForth Kind = "back_and_forth"
	// After a deploy.
	WorseRelease Kind = "worse_release"
)

// Kinds lists every kind.
func Kinds() []Kind {
	return []Kind{SetupStopped, PressFailed, SlowPage, PromiseBroken, SteppedIn, NeverActs, Disagree,
		WrongDefault, NeedlessHold, NoEffect, WastedRun, DoneTwice, BackAndForth, WorseRelease}
}

// Spot is one weak spot: a kind, and what of it.
type Spot struct {
	Kind Kind
	What string
}

// Day is one saved count: how often a spot was seen in one repository on
// one UTC day.
type Day struct {
	// Workspace tells workspaces apart; it is never written anywhere else.
	Workspace string
	Repo      string
	Date      time.Time
	Spot      Spot
	Version   string // the server's version, when it was counted
	Count     int
	Chances   int           // how often it could have happened
	Lost      time.Duration // the time it cost, when known
	// Own: the workspace is one the operator lists as theirs.
	Own bool
	// New: the workspace is younger than SettledAfter, so it doesn't count
	// towards SharedBy workspaces.
	New bool
	// Types is the repository's rough type (Types).
	Types []string
}

const (
	// Window is how many whole days Decide looks at.
	Window = 7
	// SharedBy is how many workspaces make a task.
	SharedBy = 3
	// OwnTimes is how often it must happen in the operator's own.
	OwnTimes = 3
	// SettledAfter is how old a workspace must be to count towards
	// SharedBy, so nobody opens tasks here by making new workspaces.
	SettledAfter = 7 * 24 * time.Hour
	// PerDay and MostOpen bound the tasks.
	PerDay   = 3
	MostOpen = 10
	// CheckDays is how many days before the task and after the fix's
	// deploy are compared.
	CheckDays = 14
	// MinChances is the fewest chances on either side a verdict needs.
	MinChances = 30
	// perCount stands for the time one count costs when it isn't known, so
	// spots can be put in order.
	perCount = 5 * time.Minute
)

// Today is the start of now's UTC day.
func Today(now time.Time) time.Time { return now.UTC().Truncate(24 * time.Hour) }

// silent is a start that never called in.
const silent = "silent"

// whats are the words of the kinds whose whats are a fixed list, with what
// each says. A code that isn't here isn't counted: a limit, a budget or a
// pause is the team's own choice, and "most_agents" is as many as it allows.
var whats = map[Kind]map[string]string{
	SetupStopped: {
		events.OnboardingWork:       "Setup stops before the task label is made",
		events.OnboardingAgent:      "Setup stops before an agent is added",
		events.OnboardingConnected:  "Setup stops before the agent calls in",
		events.OnboardingTaskTaken:  "Setup stops before an agent takes a task",
		events.OnboardingFirstMerge: "Setup stops before a first change merges",
	},
	PromiseBroken: {
		string(watchdog.IdleTeam):           "Ready tasks wait while no agent starts",
		string(watchdog.UnnamedHold):        "No agent starts and nothing says why",
		string(watchdog.ApprovedNotMerged):  "Approved changes wait without merging",
		string(watchdog.MergeStopStale):     "Merging stays stopped after main is fixed",
		string(watchdog.StartsFoundNothing): "Agents start again and again for nothing",
		string(watchdog.FailingNoFixer):     "Failing changes get no agent to fix them",
	},
	SteppedIn: {
		MergedByHand:   "People merge what Mergepace could have merged",
		MergingResumed: "People have to start merging again",
		BuilderAsked:   "People have to start a builder by hand",
		MergeUndone:    "People undo merges Mergepace made",
	},
	NeverActs: {
		FeatureTrains:    "Merge trains are on and never form",
		FeatureReviewers: "Reviewer agents start and never review",
		FeaturePlanner:   "Planner agents start and never write a task",
		FeatureRecovery:  "Recovery looks at stuck work and never answers",
	},
	Disagree: {
		PairMergesReport: "The Report and the history count merges differently",
		PairMergesLog:    "The change log and the history count merges differently",
		PairTrains:       "The Report and the history count trains differently",
	},
	NeedlessHold: {BadMergeStop: "Merging stops after a bad merge for no reason"},
	WastedRun: {
		"pace_reached":         "Agents start when enough are working already",
		"fix_place":            "Agents start when the last place is kept",
		"files_in_use":         "Agents start when every task's files are in use",
		"no_free_task":         "Agents start when no task is free",
		"main_broken":          "Agents start while main's state isn't known",
		"settings_unavailable": "Agents start before the settings are read",
		silent:                 "Agents are started and never call in",
	},
	DoneTwice:    {TwoPulls: "Two agents do the same task at once"},
	BackAndForth: {ReviewRounds: "Changes go back to the builder 3 times or more"},
}

// The whats other packages count by name.
const (
	MergedByHand     = "merged_by_hand"
	MergingResumed   = "merging_resumed"
	BuilderAsked     = "builder_asked"
	MergeUndone      = "merge_undone"
	FeatureTrains    = "merge_trains"
	FeatureReviewers = "reviewers"
	FeaturePlanner   = "planner"
	FeatureRecovery  = "recovery"
	PairMergesReport = "merges_report"
	PairMergesLog    = "merges_log"
	PairTrains       = "trains"
	BadMergeStop     = "bad_merge_stop"
	TwoPulls         = "two_pull_requests"
	ReviewRounds     = "review_rounds"
	Repeated         = "repeated"
	Silent           = silent
)

// Whats lists the fixed whats of k, sorted; none for a kind whose what is a
// route, a setting or another spot.
func Whats(k Kind) []string {
	out := make([]string, 0, len(whats[k]))
	for w := range whats[k] {
		out = append(out, w)
	}
	slices.Sort(out)
	return out
}

// Examples is a what of each kind that has no fixed list.
func Examples() map[Kind]string {
	return map[Kind]string{
		PressFailed:  "POST /r/{owner}/{name}/settings 422",
		SlowPage:     "GET /r/{owner}/{name}/today",
		WrongDefault: "review_parallel up",
		NoEffect:     "max_open_per_folder",
		WorseRelease: string(WastedRun) + " pace_reached",
	}
}

var (
	pressed = regexp.MustCompile(`^(POST|PUT|PATCH|DELETE) (/[a-z0-9_.{}/-]*) (400|409|422|repeated)$`)
	opened  = regexp.MustCompile(`^GET (/[a-z0-9_.{}/-]*)$`)
	setting = regexp.MustCompile(`^[a-z][a-z0-9_.]{0,59}$`)
	moved   = regexp.MustCompile(`^([a-z][a-z0-9_.]{0,59}) (up|down|on|off)$`)
	// named is a part of an address that a name follows: a pattern has a
	// placeholder there, a real address the name itself.
	named = regexp.MustCompile(`/(r|o|w|live|workspace|workspaces|person|people|project|projects)/[^{/]`)
)

// Known says whether s is made only of words from Mergepace's own source.
// It is the lock on the door: every count and every task goes through it.
func Known(s Spot) bool {
	route := func(m []string) bool { return m != nil && !named.MatchString(m[len(m)-1]) }
	switch s.Kind {
	case PressFailed:
		m := pressed.FindStringSubmatch(s.What)
		return m != nil && route(m[:3])
	case SlowPage:
		return route(opened.FindStringSubmatch(s.What))
	case NoEffect:
		return setting.MatchString(s.What)
	case WrongDefault:
		return moved.MatchString(s.What)
	case WorseRelease:
		k, w, _ := strings.Cut(s.What, " ")
		return Kind(k) != WorseRelease && Known(Spot{Kind(k), w})
	}
	_, ok := whats[s.Kind][s.What]
	return ok
}
