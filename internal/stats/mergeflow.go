package stats

import (
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/pace"
)

// readyParts are the parts a pull request spends between its claim and
// being ready (tests passed and approved): everything except waiting for
// an agent or a free task before the claim, waiting to be merged after it
// is ready, and being held by the rules.
var readyParts = []string{PartWorking, PartTests, PartFixTests, PartFixReview, PartReviewAgent, PartReviewPeople}

// MergeFlow measures the pull requests that merged in the last
// pace.MergeWindow before now, for the merge ceiling of the pace (launch
// design, "From 1 agent to 1,000 or more", part 1): how many merged, the
// median minutes a merged pull request's tests took per run, and the median
// hours from its claim to ready. A median of nothing is 0 (unknown).
func MergeFlow(rows []Pull, now time.Time) pace.MergeFlow {
	var f pace.MergeFlow
	var ci, ready []float64
	for _, p := range rows {
		if p.Outcome != OutcomeMerged || p.Ended.IsZero() || p.Ended.After(now) || now.Sub(p.Ended) > pace.MergeWindow {
			continue
		}
		f.Merges++
		if n := p.Started[PartTests]; n > 0 && p.Seconds[PartTests] > 0 {
			ci = append(ci, p.Seconds[PartTests]/float64(n)/60)
		}
		var sec float64
		for _, part := range readyParts {
			sec += p.Seconds[part]
		}
		if sec > 0 {
			ready = append(ready, sec/3600)
		}
	}
	f.CIMinutes, f.ReadyHours = medianOf(ci), medianOf(ready)
	return f
}

func medianOf(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	sort.Float64s(v)
	if n := len(v); n%2 == 0 {
		return (v[n/2-1] + v[n/2]) / 2
	}
	return v[len(v)/2]
}

// Keys of the merge flow lines (see MoreLine.Key).
const (
	MoreReadyToMerged = "ready_to_merged"
	MoreRunsPerMerged = "runs_per_merged"
	MoreFalseStop     = "false_stop"
	MoreEmptyTrains   = "empty_trains"
)

// MergeFlowNumbers are the Report's four numbers on how well merging flows
// (launch design, "Merge planner", "What tells us it works"). They read
// saved events, pull request rows and ended trains only, never the code host.
type MergeFlowNumbers struct {
	// ReadyToMergedMedian and ReadyToMergedSlow are the time from ready (tests
	// passed and approved) to merged; Slow is the value 9 in 10 are under.
	ReadyToMergedMedian, ReadyToMergedSlow time.Duration
	// Merged is the agents' pull requests merged in the period; TestRuns the
	// test runs of their heads plus the trains that ended in it.
	Merged, TestRuns int
	// FalseStop is how long merging stood still after a failure on main whose
	// commit then passed; EmptyGreenTrains the trains that were green and
	// merged nothing.
	FalseStop        time.Duration
	EmptyGreenTrains int

	// Known: which of the numbers can be told. A number that can't is left
	// out of the lines, never shown as 0.
	ReadyKnown, RunsKnown, FalseStopKnown, TrainsKnown bool
}

// TrainEnd is an ended merge train as MergeFlowOf reads it: why it ended
// ("landed" when every pull request merged), its pull requests and when it
// started and ended.
type TrainEnd struct {
	Why            string
	Pulls          []int
	Started, Ended time.Time
}

// MergeFlowInput is the stored rows MergeFlowOf reads. Events nil means the
// events aren't known; Trains nil with TrainsRead false, the trains.
type MergeFlowInput struct {
	Pulls  []Pull
	Events []events.Event
	// Trains are the trains that ended; TrainsRead says they were read at all.
	Trains     []TrainEnd
	TrainsRead bool
}

// Why codes of a train that was green and then stopped before it merged
// everything (the landing's stops, mergequeue.Stop): its CI had passed.
var greenTrainStops = []string{"moved", "held", "unread"}

// TrainLanded is the why of a train whose pull requests all merged.
const TrainLanded = "landed"

// MergeFlowOf makes the four numbers for [from, to).
func MergeFlowOf(in MergeFlowInput, from, to time.Time) MergeFlowNumbers {
	var n MergeFlowNumbers
	var ready []time.Duration
	mergedPR := map[int]bool{}
	for _, p := range in.Pulls {
		if p.Outcome != OutcomeMerged || !inPeriod(p.Ended, from, to) {
			continue
		}
		n.Merged++
		mergedPR[p.PR] = true
		if p.Started[PartMerge] > 0 {
			ready = append(ready, time.Duration((p.Seconds[PartMerge]+p.Seconds[PartHeld])*float64(time.Second)))
		}
	}
	if len(ready) > 0 {
		n.ReadyKnown = true
		n.ReadyToMergedMedian, n.ReadyToMergedSlow = durMedian(ready), durSlowest(ready)
	}
	if in.Events != nil {
		for _, e := range in.Events {
			if e.Kind == events.TestRun && e.PR > 0 && mergedPR[e.PR] && inPeriod(e.At, from, to) {
				n.TestRuns++
			}
		}
		n.FalseStop, n.FalseStopKnown = FalseStop(in.Events, from, to), true
	}
	if in.TrainsRead {
		n.TrainsKnown = true
		for _, t := range in.Trains {
			if inPeriod(t.Ended, from, to) {
				n.TestRuns++
			}
		}
		n.EmptyGreenTrains = EmptyGreenTrains(in.Trains, in.Events, from, to)
	}
	n.RunsKnown = n.TestRuns > 0
	return n
}

// FalseStop is the time merging stood still after a failure that wasn't real,
// for the stops that ended in [from, to): main's tests failed on a commit
// (main_red), the same commit then passed (main_green), and the first merge
// after that came later: from the failure to that merge. A pass on another
// commit, a merge while main was red (nothing stopped) or no merge since
// leaves it out.
func FalseStop(evs []events.Event, from, to time.Time) time.Duration {
	sorted := slices.Clone(evs)
	slices.SortStableFunc(sorted, func(a, b events.Event) int { return a.At.Compare(b.At) })
	var total time.Duration
	var red *events.Event
	var green *events.Event // the pass of red's own commit, waiting for a merge
	for i := range sorted {
		e := &sorted[i]
		switch e.Kind {
		case events.MainRed:
			red, green = e, nil
		case events.MainGreen:
			if red != nil && green == nil && short(e.Detail) != "" && short(e.Detail) == short(red.Detail) {
				green = e
			} else {
				red, green = nil, nil
			}
		case events.PRMerged:
			if red == nil {
				continue
			}
			if green != nil && inPeriod(e.At, from, to) {
				total += e.At.Sub(red.At)
			}
			red, green = nil, nil
		}
	}
	return total
}

// EmptyGreenTrains counts the trains that ended in [from, to) after their
// tests passed and merged none of their pull requests: they stopped when
// merging began (greenTrainStops) and no pull request of theirs has a
// pr_merged event from the train's start. A train that landed one of two
// doesn't count. Without events nothing is known to have merged: 0.
func EmptyGreenTrains(trains []TrainEnd, evs []events.Event, from, to time.Time) int {
	merged := map[int][]time.Time{}
	for _, e := range evs {
		if e.Kind == events.PRMerged {
			merged[e.PR] = append(merged[e.PR], e.At)
		}
	}
	count := 0
	for _, t := range trains {
		if !inPeriod(t.Ended, from, to) || !slices.Contains(greenTrainStops, t.Why) {
			continue
		}
		landed := false
		for _, pr := range t.Pulls {
			for _, at := range merged[pr] {
				if !at.Before(t.Started) {
					landed = true
				}
			}
		}
		if !landed {
			count++
		}
	}
	return count
}

// MergeFlowLines are the four numbers as More lines, each against the period
// before it, and none with fewer than MinEndedPulls merges in the period.
// A number that can't be told is left out.
func MergeFlowLines(in MergeFlowInput, from, to time.Time) []MoreLine {
	cur := MergeFlowOf(in, from, to)
	if !EnoughData(cur.Merged) {
		return nil
	}
	prev := MergeFlowOf(in, from.Add(-to.Sub(from)), from)
	var out []MoreLine
	if cur.ReadyKnown {
		l := MoreLine{Key: MoreReadyToMerged, Label: "From approved to merged", Value: "median " + flowDur(cur.ReadyToMergedMedian) + ", 1 in 10 took over " + flowDur(cur.ReadyToMergedSlow),
			Why: "From the moment a pull request could merge (tests passed and approved) to its merge, for the agents' pull requests merged in the period. 9 in 10 were faster than the second time."}
		l.Of = flowBefore(prev.ReadyKnown, flowDur(prev.ReadyToMergedMedian)+" median")
		out = append(out, l)
	}
	if cur.RunsKnown {
		out = append(out, MoreLine{Key: MoreRunsPerMerged, Label: "Test runs per merged pull request",
			Value: strconv.FormatFloat(float64(cur.TestRuns)/float64(cur.Merged), 'f', 1, 64),
			Of:    flowBefore(prev.RunsKnown && prev.Merged > 0, strconv.FormatFloat(float64(prev.TestRuns)/float64(max(prev.Merged, 1)), 'f', 1, 64)),
			Why:   "Test runs on the heads of the agents' merged pull requests, plus the groups tested together that ended, divided by the pull requests merged. Fewer is cheaper."})
	}
	if cur.FalseStopKnown {
		out = append(out, MoreLine{Key: MoreFalseStop, Label: "Merging stopped by a failure that wasn't real", Value: flowDur(cur.FalseStop),
			Of:  flowBefore(prev.FalseStopKnown, flowDur(prev.FalseStop)),
			Why: "Time from a failure on main to the first merge after it, when the same commit then passed: nothing was wrong, and merging waited anyway."})
	}
	if cur.TrainsKnown {
		out = append(out, MoreLine{Key: MoreEmptyTrains, Label: "Groups tested together that merged nothing", Value: strconv.Itoa(cur.EmptyGreenTrains),
			Of:  flowBefore(prev.TrainsKnown, strconv.Itoa(prev.EmptyGreenTrains)),
			Why: "Groups tested together whose tests passed and that ended without merging any of their pull requests. A group that merged some doesn't count."})
	}
	return out
}

func flowBefore(known bool, v string) string {
	if !known {
		return "before: not known"
	}
	return "before: " + v
}

// flowDur words a duration in whole minutes, or hours and minutes.
func flowDur(d time.Duration) string {
	m := int(d.Round(time.Minute) / time.Minute)
	if m < 60 {
		return strconv.Itoa(m) + " min"
	}
	return strconv.Itoa(m/60) + " h " + strconv.Itoa(m%60) + " min"
}
