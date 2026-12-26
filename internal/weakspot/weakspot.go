// Package weakspot holds the rules that find Mergepace's own weak spots:
// which counts matter, when a count opens a task, how many tasks may open,
// and whether a fix helped. It has no Server, store, page or clock: callers
// pass in saved counts and the time. See docs/design/weakspots/README.md.
package weakspot

import (
	"sort"
	"time"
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
)

var kinds = map[Kind]bool{
	SetupStopped: true, PressFailed: true, SlowPage: true,
	PromiseBroken: true, SteppedIn: true, NeverActs: true, Disagree: true,
	WrongDefault: true, NeedlessHold: true, NoEffect: true,
	WastedRun: true, DoneTwice: true, BackAndForth: true, WorseRelease: true,
}

// leftOut lists, for a kind, the codes that are a team's own choice or limit
// and never a weak spot ("What is never a weak spot").
var leftOut = map[Kind]map[string]bool{
	WastedRun: {
		"paused": true, "agent_paused": true, "watch_only": true,
		"quiet_hours": true, "usage_budget": true, "usage_pace": true,
		"plan_limit": true, "run_limit": true,
	},
}

// Spot is a kind and a what: a fixed word from Mergepace's own source.
type Spot struct {
	Kind Kind
	What string
}

// Known reports whether the spot may be counted: the kind is one of ours,
// the what is a fixed word (letters, digits and . _ - / : { } only, so no
// outside text gets in) and the kind doesn't leave it out. Anything else is
// left out, never counted.
func (s Spot) Known() bool {
	if !kinds[s.Kind] || !fixedWord(s.What) {
		return false
	}
	return !leftOut[s.Kind][s.What]
}

func fixedWord(w string) bool {
	if w == "" || len(w) > 80 {
		return false
	}
	for _, r := range w {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
		case r == '_' || r == '-' || r == '.' || r == '/' || r == ':' || r == '{' || r == '}':
		default:
			return false
		}
	}
	return true
}

// Day is one saved count.
type Day struct {
	Workspace, Repo string
	Date            time.Time // UTC day
	Spot            Spot
	Version         string
	Count, Chances  int // Chances: how often it could have happened
	Lost            time.Duration
}

// Reason says why a spot was found.
type Reason string

// The reasons a found spot is handled as it is.
const (
	SharedBy3    Reason = "shared_by_3"   // 3 or more workspaces: opens a task
	OwnWorkspace Reason = "own_workspace" // the operator's own, 3 times: opens a task
	Private      Reason = "private"       // stays on the operator's page
)

// Found is a spot that was counted in the window.
type Found struct {
	Spot       Spot
	Workspaces int
	Count      int
	Lost       time.Duration
	Why        Reason
	Proposal   bool // wrong_default and needless_hold: a person decides
}

func utcDay(t time.Time) time.Time {
	y, m, d := t.UTC().Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

type tally struct {
	workspaces, ownCount int
	count                int
	lost                 time.Duration
	seen                 map[string]bool
}

// Decide adds up the counts of the last 7 whole UTC days before now and
// returns what was found, the most costly first (workspaces times time
// lost). own holds the operator's own workspaces. Two repositories of one
// workspace are one workspace. Days with no count, outside the window, or of
// a spot that isn't known are ignored.
func Decide(days []Day, own map[string]bool, now time.Time) []Found {
	today := utcDay(now)
	from := today.AddDate(0, 0, -WindowDays)
	by := map[Spot]*tally{}
	for _, d := range days {
		if d.Count <= 0 || !d.Spot.Known() {
			continue
		}
		if day := utcDay(d.Date); day.Before(from) || !day.Before(today) {
			continue
		}
		t := by[d.Spot]
		if t == nil {
			t = &tally{seen: map[string]bool{}}
			by[d.Spot] = t
		}
		if !t.seen[d.Workspace] {
			t.seen[d.Workspace] = true
			t.workspaces++
		}
		t.count += d.Count
		t.lost += d.Lost
		if own[d.Workspace] {
			t.ownCount += d.Count
		}
	}
	out := make([]Found, 0, len(by))
	for s, t := range by {
		why := Private
		switch {
		case t.workspaces >= MinWorkspaces:
			why = SharedBy3
		case t.ownCount >= OwnMinCount:
			why = OwnWorkspace
		}
		out = append(out, Found{
			Spot: s, Workspaces: t.workspaces, Count: t.count, Lost: t.lost, Why: why,
			Proposal: s.Kind == WrongDefault || s.Kind == NeedlessHold,
		})
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ca, cb := cost(a), cost(b); ca != cb {
			return ca > cb
		}
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.Spot.Kind != b.Spot.Kind {
			return a.Spot.Kind < b.Spot.Kind
		}
		return a.Spot.What < b.Spot.What
	})
	return out
}

func cost(f Found) int64 { return int64(f.Workspaces) * int64(f.Lost) }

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
		if f.Why == Private {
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
	if before.Chances < MinChances || after.Chances < MinChances {
		return TooLittle
	}
	if before.Count <= 0 {
		return NoChange
	}
	// after/afterChances <= before/beforeChances / 2, without division.
	if int64(after.Count)*int64(before.Chances)*2 <= int64(before.Count)*int64(after.Chances) {
		return Helped
	}
	return NoChange
}
