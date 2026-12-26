package weakspot

import (
	"testing"
	"time"
)

func counts(f Facts) map[Spot]Count {
	out := map[Spot]Count{}
	for _, c := range f.Counts() {
		out[c.Spot] = c
	}
	return out
}

func TestFactsCounts(t *testing.T) {
	t.Parallel()
	got := counts(Facts{
		Starts: 40, Silent: 2,
		Healed: map[string]int{"idle_team": 3, "made_up": 9},
		Empty:  map[string]int{"pace_reached": 5, "budget": 7, "most_agents": 7},
		Merges: 10, ByHand: 2, ByHandWaited: 3 * time.Hour, Resumed: 1, Asked: 0, Undone: 1,
		Reviewed: 8, ManyRounds: 1, Opened: 12, Twice: 1, Stops: 2, Needless: 1,
		StoppedAt: map[string]Tally{"agent": {1, 1}, "connected": {0, 1}},
		Features:  map[string]Feature{FeatureTrains: {WorkDays: 7}, FeatureReviewers: {WorkDays: 9, Did: 4}, FeaturePlanner: {WorkDays: 6}},
		Pairs:     map[string]Pair{PairTrains: {3, 2}, PairMergesLog: {4, 4}, PairMergesReport: {0, 0}},
	})
	for spot, want := range map[Spot]Tally{
		{PromiseBroken, "idle_team"}:  {3, 40},
		{WastedRun, "pace_reached"}:   {5, 40},
		{WastedRun, Silent}:           {2, 40},
		{SteppedIn, MergedByHand}:     {2, 10},
		{SteppedIn, MergingResumed}:   {1, 10},
		{SteppedIn, BuilderAsked}:     {0, 10},
		{SteppedIn, MergeUndone}:      {1, 10},
		{BackAndForth, ReviewRounds}:  {1, 8},
		{DoneTwice, TwoPulls}:         {1, 12},
		{NeedlessHold, BadMergeStop}:  {1, 2},
		{SetupStopped, "agent"}:       {1, 1},
		{SetupStopped, "connected"}:   {0, 1},
		{NeverActs, FeatureTrains}:    {1, 1},
		{NeverActs, FeatureReviewers}: {0, 1},
		{Disagree, PairTrains}:        {1, 1},
		{Disagree, PairMergesLog}:     {0, 1},
	} {
		if c, ok := got[spot]; !ok || c.Tally != want {
			t.Errorf("%v: %v (saved %v), want %v", spot, c.Tally, ok, want)
		}
	}
	if got[Spot{SteppedIn, MergedByHand}].Lost != 3*time.Hour {
		t.Errorf("time lost: %v", got[Spot{SteppedIn, MergedByHand}].Lost)
	}
	for _, s := range []Spot{{PromiseBroken, "made_up"}, {WastedRun, "budget"}, {WastedRun, "most_agents"}, {NeverActs, FeaturePlanner}, {Disagree, PairMergesReport}} {
		if _, ok := got[s]; ok {
			t.Errorf("%v is counted", s)
		}
	}
	for s := range got {
		if !Known(s) {
			t.Errorf("%v isn't known", s)
		}
	}
}

func TestNoFactsNoCounts(t *testing.T) {
	t.Parallel()
	if got := (Facts{}).Counts(); len(got) != 0 {
		t.Errorf("a quiet day saves %+v", got)
	}
}

// A check that fired without a start that day still never counts more often
// than it could have.
func TestCountNeverOverChances(t *testing.T) {
	t.Parallel()
	for _, c := range (Facts{Healed: map[string]int{"idle_team": 3}, Resumed: 2}).Counts() {
		if c.Tally.Count > c.Tally.Chances {
			t.Errorf("%v: %v", c.Spot, c.Tally)
		}
	}
}

func TestStepsStopped(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	at := map[string]time.Time{"code": day.Add(-70 * time.Hour), "work": day.Add(-69 * time.Hour)}
	got := StepsStopped(at, day, day.AddDate(0, 0, 1))
	if got["work"] != (Tally{0, 1}) || got["agent"] != (Tally{1, 1}) || len(got) != 2 {
		t.Errorf("%+v: work was reached in time, agent wasn't, the rest waits for agent", got)
	}
	if next := StepsStopped(at, day.AddDate(0, 0, 1), day.AddDate(0, 0, 2)); len(next) != 0 {
		t.Errorf("a step counts again the day after: %+v", next)
	}
}
