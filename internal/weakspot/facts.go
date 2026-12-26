package weakspot

import (
	"cmp"
	"slices"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// FeatureDays and FeatureWorkDays: a feature that had work on
// FeatureWorkDays or more of the last FeatureDays days, and did nothing,
// never acts.
const (
	FeatureDays     = 14
	FeatureWorkDays = 7
)

// SetupWait is how long a repository may stay on one setup step.
const SetupWait = 3 * 24 * time.Hour

// NeedlessAfter is how long main must stay green after a person started
// merging again for the stop to count as needless.
const NeedlessAfter = 7 * 24 * time.Hour

// ByHandAfter is how long Mergepace must have been able to merge a change
// before a person's merge of it counts.
const ByHandAfter = 20 * time.Minute

// Feature is what one feature did in the last FeatureDays days.
type Feature struct {
	WorkDays int // days it had something to do
	Did      int // times it did it
}

// Pair is one fact about one day, as kept in two places.
type Pair struct{ A, B int }

// Facts are what is saved about one repository's day (store.WeakFacts):
// numbers and codes only.
type Facts struct {
	Starts, Silent int
	Healed         map[string]int // no-stall checks that fired, by invariant
	Empty          map[string]int // starts that found no task, by next_task's code

	Merges       int
	ByHand       int
	ByHandWaited time.Duration
	Resumed      int
	Asked        int
	Undone       int

	Reviewed, ManyRounds int // agents' pull requests reviewed; sent back 3 times
	Opened, Twice        int // agents' pull requests opened; for a task that had one
	Stops, Needless      int // stops a person ended NeedlessAfter ago

	// StoppedAt: the setup steps whose wait ended today, reached or not.
	StoppedAt map[string]Tally
	Features  map[string]Feature
	Pairs     map[string]Pair
}

// Count is one count to save.
type Count struct {
	Spot  Spot
	Tally Tally
	Lost  time.Duration
}

// Counts are the counts of a day, sorted: also 0 out of a number, which is
// how a fix shows. Nothing is saved for what couldn't have happened.
func (f Facts) Counts() []Count {
	var out []Count
	add := func(k Kind, what string, n, chances int, lost time.Duration) {
		s := Spot{k, what}
		if chances = max(chances, n); chances > 0 && Known(s) {
			out = append(out, Count{s, Tally{n, chances}, lost})
		}
	}
	for _, w := range Whats(PromiseBroken) {
		add(PromiseBroken, w, f.Healed[w], f.Starts, 0)
	}
	for _, w := range Whats(WastedRun) {
		n := f.Empty[w]
		if w == Silent {
			n = f.Silent
		}
		add(WastedRun, w, n, f.Starts, 0)
	}
	add(SteppedIn, MergedByHand, f.ByHand, f.Merges, f.ByHandWaited)
	add(SteppedIn, MergingResumed, f.Resumed, f.Merges, 0)
	add(SteppedIn, BuilderAsked, f.Asked, f.Merges, 0)
	add(SteppedIn, MergeUndone, f.Undone, f.Merges, 0)
	add(BackAndForth, ReviewRounds, f.ManyRounds, f.Reviewed, 0)
	add(DoneTwice, TwoPulls, f.Twice, f.Opened, 0)
	add(NeedlessHold, BadMergeStop, f.Needless, f.Stops, 0)
	for step, t := range f.StoppedAt {
		add(SetupStopped, step, t.Count, t.Chances, 0)
	}
	for name, x := range f.Features {
		if x.WorkDays >= FeatureWorkDays {
			add(NeverActs, name, one(x.Did == 0), 1, 0)
		}
	}
	for name, p := range f.Pairs {
		if p.A > 0 || p.B > 0 {
			add(Disagree, name, one(p.A != p.B), 1, 0)
		}
	}
	slices.SortFunc(out, func(a, b Count) int {
		return cmp.Or(cmp.Compare(a.Spot.Kind, b.Spot.Kind), cmp.Compare(a.Spot.What, b.Spot.What))
	})
	return out
}

func one(yes bool) int {
	if yes {
		return 1
	}
	return 0
}

// FromEvents are the kinds Counts makes: a day counted again replaces
// these, and leaves what is counted elsewhere alone.
func FromEvents() []Kind {
	return []Kind{SetupStopped, PromiseBroken, SteppedIn, NeverActs, Disagree, NeedlessHold, WastedRun, DoneTwice, BackAndForth}
}

// setupSteps are the steps of the first run, in order.
var setupSteps = []string{events.OnboardingCode, events.OnboardingWork, events.OnboardingAgent, events.OnboardingConnected,
	events.OnboardingTaskTaken, events.OnboardingFirstMerge}

// StepsStopped says, from when each step was first seen, which steps' wait
// (SetupWait after the step before) ended in [from, to), and whether the
// step was reached by then. A step counts once, on the day its wait ends.
func StepsStopped(at map[string]time.Time, from, to time.Time) map[string]Tally {
	out := map[string]Tally{}
	for i, step := range setupSteps[1:] {
		before, ok := at[setupSteps[i]]
		if !ok {
			break // the step before wasn't seen: nothing waits yet
		}
		end := before.Add(SetupWait)
		if end.Before(from) || !end.Before(to) {
			continue
		}
		reached, ok := at[step]
		out[step] = Tally{Count: one(!ok || reached.After(end)), Chances: 1}
	}
	return out
}
