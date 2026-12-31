package stats

// The Flow strip (docs/design/stats/README.md, "Flow suggestions
// (amendment, 2026-12-12)", "The Flow strip"; #6469): the steps a piece of
// work goes through, each with its usual time for the period, the slowest
// one marked with the top suggestion that reads it, and one line of totals.
// Pure: it reads saved numbers and the suggestions already worked out.

import (
	"strconv"
	"strings"
	"time"
)

// Flow step names, in the order they show.
const (
	StepAgent    = "Waiting for an agent"
	StepWorking  = "Writing"
	StepTests    = "Tests"
	StepReview   = "Review"
	StepApproved = "Waiting to merge"
	StepMerged   = "Merged"
	StepLive     = "Live"
)

// FlowStepNames is the strip's order. "Merged" is the end point, with no
// time of its own; "Live" shows only where deploys are recorded.
var FlowStepNames = []string{StepAgent, StepWorking, StepTests, StepReview, StepApproved, StepMerged, StepLive}

// stepOfPart is the step each part of the timeline belongs to.
var stepOfPart = map[string]string{
	PartAgent: StepAgent, PartFreeTask: StepAgent,
	PartWorking: StepWorking,
	PartTests:   StepTests, PartFixTests: StepTests,
	PartReviewAgent: StepReview, PartReviewPeople: StepReview, PartFixReview: StepReview,
	PartMerge: StepApproved, PartHeld: StepApproved,
}

// stepOfSuggestion is the step each suggestion reads; a rule that isn't
// listed reads none and is never put under the strip.
var stepOfSuggestion = map[string]string{
	SuggestRoomForMore: StepAgent, SuggestWaitsOnTask: StepAgent, SuggestOpenLimitFull: StepAgent,
	SuggestFileClash: StepWorking, SuggestTasksDropped: StepWorking,
	SuggestTestsWait: StepTests, SuggestTestsFail: StepTests, SuggestFlakyTest: StepTests,
	SuggestCatchUp: StepTests, SuggestRunnerWait: StepTests,
	SuggestReviewerWait: StepReview, SuggestPeopleWait: StepReview, SuggestChangesAsked: StepReview,
	SuggestMergeWait: StepApproved, SuggestMergeLimit: StepApproved,
	SuggestFolderQueue: StepApproved, SuggestTrainIdle: StepApproved,
	SuggestMainPerMerge: StepLive,
}

// FlowPart is one part's time over the period (as the Report's parts).
type FlowPart struct {
	Part    string
	Seconds int64
	Started int
}

// FlowStripInput is what the strip reads.
type FlowStripInput struct {
	// EndedPulls is how many agent pull requests ended in the period.
	EndedPulls int
	Parts      []FlowPart
	// RunnerWait is the time test runs waited for a test machine, shown
	// inside Tests; 0 shows nothing.
	RunnerWait time.Duration
	// Live is the time from merged to deployed; LiveKnown is false where
	// deploys aren't recorded, and Live then isn't shown.
	Live      FlowPart
	LiveKnown bool
	// Merged, MergeUsual and MergeSlow are the merged agent pull requests
	// and their usual and 1-in-10 slowest time from opened to merged.
	Merged     int
	MergeUsual time.Duration
	MergeSlow  time.Duration
	// CIRuns is the CI runs of those pull requests (0 when not counted);
	// Deploys the deploys (shown only with LiveKnown).
	CIRuns  int
	Deploys int
	// Suggestions are the period's suggestions, most important first.
	Suggestions []Suggestion
	// ReadyWaiting is the ready tasks waiting now, AgentsNow the agents
	// working now and FewestAgents the repository's "Fewest" setting
	// (0 when not known). With tasks waiting and fewer agents than the
	// fewest, a slow Ready → Agent step has a cause to name (#6).
	ReadyWaiting int
	AgentsNow    int
	FewestAgents int
}

// FlowStep is one step of the strip.
type FlowStep struct {
	Name string
	// Usual is the usual time per time the step started ("52 min"), "—"
	// when it never started.
	Usual string
	// Detail is the line inside the step ("of which 9 min waiting for a
	// test machine"), or "".
	Detail  string
	Seconds int64
	Slowest bool
}

// FlowStrip is the strip: nil Steps means it isn't shown.
type FlowStrip struct {
	Steps []FlowStep
	// Slowest is the line under the strip: "Slowest: Approved, 52 min. …".
	Slowest string
	// SlowestStep is the step it names, and Suggestion the suggestion it
	// quotes (nil when there is none).
	SlowestStep string
	Suggestion  *Suggestion
	// Totals is the line of totals under the strip.
	Totals string
}

// Flow builds the strip. With fewer than 5 ended agent pull requests
// (EnoughData) it isn't shown, so the "Not enough yet" line stands.
func Flow(in FlowStripInput) FlowStrip {
	if !EnoughData(in.EndedPulls) {
		return FlowStrip{}
	}
	secs := map[string]int64{}
	started := map[string]int{}
	for _, p := range in.Parts {
		if step, ok := stepOfPart[p.Part]; ok {
			secs[step] += p.Seconds
			started[step] += p.Started
		}
	}
	if in.LiveKnown {
		secs[StepLive], started[StepLive] = in.Live.Seconds, in.Live.Started
	}
	var out FlowStrip
	var slowest string
	var top int64
	for _, name := range FlowStepNames {
		if name == StepLive && !in.LiveKnown {
			continue
		}
		st := FlowStep{Name: name, Usual: "—", Seconds: secs[name]}
		if started[name] > 0 {
			st.Usual = Duration(time.Duration(secs[name]/int64(started[name])) * time.Second)
		}
		if name == StepTests && in.RunnerWait > 0 {
			st.Detail = "of which " + Duration(in.RunnerWait) + " waiting for a test machine"
		}
		// Working is work, not waiting: it shows, but is never "slowest".
		if name != StepWorking && name != StepMerged && st.Seconds > top {
			top, slowest = st.Seconds, name
		}
		out.Steps = append(out.Steps, st)
	}
	for i := range out.Steps {
		out.Steps[i].Slowest = out.Steps[i].Name == slowest
	}
	if slowest != "" {
		out.SlowestStep = slowest
		line := "Most time in all: " + slowest + ", " + Duration(time.Duration(top/int64(max(started[slowest], 1)))*time.Second) + " each time."
		for i := range in.Suggestions {
			if stepOfSuggestion[in.Suggestions[i].ID] == slowest {
				s := in.Suggestions[i]
				out.Suggestion = &s
				line += " " + s.Sentence
				break
			}
		}
		switch {
		case out.Suggestion != nil:
		case slowest == StepAgent && in.ReadyWaiting > 0 && in.FewestAgents > 0 && in.AgentsNow < in.FewestAgents:
			// Work waits for agents that fewer run than the repository's
			// own fewest: name that, not "nothing to change" (#6).
			line += " Now " + plural(in.ReadyWaiting, "ready task", "ready tasks") + " waiting and " + plural(in.AgentsNow, "agent", "agents") +
				" working: fewer than the fewest you set (" + strconv.Itoa(in.FewestAgents) + "). Check that your agents are connected on the Agents page."
		default:
			line += " Nothing to change here yet."
		}
		out.Slowest = line
	}
	out.Totals = flowTotals(in)
	return out
}

func flowTotals(in FlowStripInput) string {
	parts := []string{strconv.Itoa(in.Merged) + " merged"}
	if in.Merged > 0 && in.MergeUsual > 0 {
		parts = append(parts, "usual "+Duration(in.MergeUsual)+" from opened to merged, 1 in 10 over "+Duration(in.MergeSlow))
	}
	if in.Merged > 0 && in.CIRuns > 0 {
		parts = append(parts, strconv.FormatFloat(float64(in.CIRuns)/float64(in.Merged), 'f', 1, 64)+" CI runs per merged pull request")
	}
	if in.LiveKnown {
		parts = append(parts, strconv.Itoa(in.Deploys)+" deploys")
	}
	return strings.Join(parts, " · ") + "."
}
