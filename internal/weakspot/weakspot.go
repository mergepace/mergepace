// Package weakspot holds the rules that find Mergepace's own weak spots:
// which counts matter, when a count opens a task, how many tasks may open,
// and whether a fix helped. It has no Server, store, page or clock: callers
// pass in saved counts and the time. See docs/design/weakspots/README.md.
package weakspot

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// Kind is one thing Mergepace looks for.
type Kind string

// Every kind in the design ("What it looks for").
const (
	SetupStopped  = Kind("setup_stopped")
	PressFailed   = Kind("press_failed")
	SlowPage      = Kind("slow_page")
	PromiseBroken = Kind("promise_broken")
	SteppedIn     = Kind("stepped_in")
	NeverActs     = Kind("never_acts")
	Disagree      = Kind("disagree")
	WrongDefault  = Kind("wrong_default")
	NeedlessHold  = Kind("needless_hold")
	NoEffect      = Kind("no_effect")
	WastedRun     = Kind("wasted_run")
	DoneTwice     = Kind("done_twice")
	BackAndForth  = Kind("back_and_forth")
	WorseRelease  = Kind("worse_release")
)

// Thresholds from the design ("From a count to a fix").
const (
	// MinWorkspaces is how many workspaces make a spot shared.
	MinWorkspaces = 3
	// OwnMinCount is how often a spot must happen in the operator's own
	// workspaces before it opens a task.
	OwnMinCount = 3
	// WindowDays is how many whole UTC days before today are looked at.
	WindowDays = 7
	// MaxNewPerDay and MaxOpen limit the tasks (design "Limits").
	MaxNewPerDay = 3
	MaxOpen      = 10
	// MinChances is the fewest chances on each side that tell a fix.
	MinChances = 30
	// SettledAfter is how old a workspace must be to count towards
	// MinWorkspaces, so nobody opens tasks here by making new workspaces.
	SettledAfter = 7 * 24 * time.Hour
	// CheckDays is how many days before the task and after the fix are compared.
	CheckDays = 14
	// perCount stands for the time one count costs when it isn't known, so
	// spots can be put in order.
	perCount = 5 * time.Minute
)

// Kinds lists every kind.
func Kinds() []Kind {
	return []Kind{SetupStopped, PressFailed, SlowPage, PromiseBroken, SteppedIn, NeverActs, Disagree,
		WrongDefault, NeedlessHold, NoEffect, WastedRun, DoneTwice, BackAndForth, WorseRelease}
}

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
		FeatureTrains:    "Merging changes together is on and never happens",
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

// Spot is a kind and a what: a fixed word from Mergepace's own source.
type Spot struct {
	Kind Kind
	What string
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

// Day is one saved count.
type Day struct {
	Workspace, Repo string
	Date            time.Time // UTC day
	Spot            Spot
	Version         string
	Count, Chances  int // Chances: how often it could have happened
	Lost            time.Duration
	// Own: the workspace is one the operator lists as theirs. New: it is
	// younger than SettledAfter.
	Own, New bool
	Types    []string // the repository's rough type (Shape.Types)
}

// Reason says why a spot was found.
type Reason string

// The reasons a found spot is handled as it is.
const (
	SharedBy3    Reason = "shared_by_3"   // 3 or more workspaces: opens a task
	OwnWorkspace Reason = "own_workspace" // the operator's own, 3 times: opens a task
	Private      Reason = "private"       // stays on the operator's page
)

// Today is the start of now's UTC day.
func Today(now time.Time) time.Time { return now.UTC().Truncate(24 * time.Hour) }

// Found is one weak spot of the last WindowDays whole days.
type Found struct {
	Spot       Spot
	Workspaces int // settled ones, and the operator's own
	Tally      Tally
	Lost       time.Duration
	Why        Reason
	// Types are the types of repository MinWorkspaces of the workspaces have.
	Types []string
	// Versions are the server's versions it was counted on, sorted.
	Versions []string
	// Proposal: the fix changes a default or loosens a rule, so a person
	// decides (design, "What waits for the operator").
	Proposal bool
}

// Task says whether f opens a task by itself.
func (f Found) Task() bool { return f.Why != Private }

// proposal says whether a kind always waits for a person.
func proposal(k Kind) bool { return k == WrongDefault || k == NeedlessHold }

type seen struct {
	settled, own map[string]int // workspace → count
	types        map[string]map[string]bool
	versions     map[string]bool
	tally        Tally
	lost         time.Duration
}

// Decide finds the weak spots in days: those of the last WindowDays whole days
// before now's, the most costly first. A count of 0, and one Known doesn't
// know, says nothing.
func Decide(days []Day, now time.Time) []Found {
	to := Today(now)
	from := to.AddDate(0, 0, -WindowDays)
	by := map[Spot]*seen{}
	for _, d := range days {
		if d.Date.Before(from) || !d.Date.Before(to) || !Known(d.Spot) {
			continue
		}
		s := by[d.Spot]
		if s == nil {
			s = &seen{settled: map[string]int{}, own: map[string]int{}, types: map[string]map[string]bool{}, versions: map[string]bool{}}
			by[d.Spot] = s
		}
		s.tally.Chances += d.Chances
		if d.Count > 0 {
			s.add(d)
		}
	}
	var out []Found
	for spot, s := range by {
		if s.tally.Count == 0 {
			continue
		}
		f := Found{Spot: spot, Workspaces: len(s.settled), Tally: s.tally, Lost: s.lost, Why: s.why(spot), Proposal: proposal(spot.Kind),
			Types: s.shared(), Versions: sortedKeys(s.versions)}
		if spot.Kind == WrongDefault && (f.Why != SharedBy3 || !half(by, spot)) {
			continue // one team's choice says nothing about a default
		}
		out = append(out, f)
	}
	return costlyFirst(out)
}

func costlyFirst(found []Found) []Found {
	slices.SortFunc(found, func(a, b Found) int {
		return cmp.Or(cmp.Compare(b.cost(), a.cost()), cmp.Compare(a.Spot.Kind, b.Spot.Kind), cmp.Compare(a.Spot.What, b.Spot.What))
	})
	return found
}

func (s *seen) add(d Day) {
	s.tally.Count += d.Count
	s.lost += d.Lost
	if d.Version != "" {
		s.versions[d.Version] = true
	}
	if d.Own {
		s.own[d.Workspace] += d.Count
	}
	if d.New && !d.Own {
		return
	}
	s.settled[d.Workspace] += d.Count
	for _, t := range d.Types {
		if s.types[t] == nil {
			s.types[t] = map[string]bool{}
		}
		s.types[t][d.Workspace] = true
	}
}

func (s *seen) why(spot Spot) Reason {
	if len(s.settled) >= MinWorkspaces {
		return SharedBy3
	}
	for _, n := range s.own {
		if n >= OwnMinCount && spot.Kind != WrongDefault {
			return OwnWorkspace
		}
	}
	return Private
}

func (s *seen) shared() []string {
	var out []string
	for t, ws := range s.types {
		if len(ws) >= MinWorkspaces {
			out = append(out, t)
		}
	}
	slices.Sort(out)
	return out
}

// half says whether half or more of the workspaces that moved spot's
// setting moved it spot's way.
func half(by map[Spot]*seen, spot Spot) bool {
	name, _, _ := strings.Cut(spot.What, " ")
	all := map[string]bool{}
	for o, s := range by {
		if n, _, _ := strings.Cut(o.What, " "); o.Kind == WrongDefault && n == name {
			for ws := range s.settled {
				all[ws] = true
			}
		}
	}
	return 2*len(by[spot].settled) >= len(all)
}

// cost puts spots in order: the workspaces it is in times the time lost.
func (f Found) cost() time.Duration {
	return time.Duration(max(f.Workspaces, 1)) * max(f.Lost, time.Duration(f.Tally.Count)*perCount)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Under is what a worse version made worse, and any other spot itself: the
// two are one problem, so they share a task.
func Under(s Spot) Spot {
	if s.Kind != WorseRelease {
		return s
	}
	k, w, _ := strings.Cut(s.What, " ")
	return Spot{Kind(k), w}
}

// Due is the found spots that open a task, one for each problem: a worse
// version says more than the count it made worse.
func Due(found []Found) []Found {
	worse := map[Spot]bool{}
	for _, f := range found {
		if f.Task() && f.Spot.Kind == WorseRelease {
			worse[Under(f.Spot)] = true
		}
	}
	var out []Found
	for _, f := range found {
		if f.Task() && !worse[f.Spot] {
			out = append(out, f)
		}
	}
	return out
}

// Pick chooses which of found (already most costly first) to open now: only
// shared or own spots, never more than 3 new ones a day (openedToday already
// counted) and never past 10 open. The rest wait on the page.
func Pick(found []Found, openedToday, open int) []Found {
	room := min(MaxNewPerDay-openedToday, MaxOpen-open)
	var out []Found
	for _, f := range found {
		if len(out) >= room {
			break
		}
		if !f.Task() {
			continue
		}
		out = append(out, f)
	}
	return out
}

// Tally is a count and how often it could have happened.
type Tally struct{ Count, Chances int }

// Result is what a check of a fix found.
type Result string

// The results of Verdict.
const (
	Helped    Result = "helped"
	NoChange  Result = "no_change"
	TooLittle Result = "too_little"
)

// Verdict compares the 14 days before the task with the 14 after the fix's
// deploy, as a share of the chances. Fewer than 30 chances on either side is
// TooLittle; a share lowered by half or more is Helped; else NoChange.
func Verdict(before, after Tally) Result {
	if before.Chances < MinChances || after.Chances < MinChances || before.Count <= 0 {
		return TooLittle
	}
	// after/afterChances <= before/beforeChances / 2, without division.
	if int64(after.Count)*int64(before.Chances)*2 <= int64(before.Count)*int64(after.Chances) {
		return Helped
	}
	return NoChange
}

// Down is by how many percent the share fell, 0 when it didn't.
func Down(before, after Tally) int {
	if before.Count == 0 || before.Chances == 0 || after.Chances == 0 {
		return 0
	}
	return max(0, 100-100*after.Count*before.Chances/(before.Count*after.Chances))
}
