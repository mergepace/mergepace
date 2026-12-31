package stats

import (
	"strings"
	"testing"
	"time"
)

func flowParts() []FlowPart {
	return []FlowPart{
		{PartAgent, 600, 2}, {PartFreeTask, 600, 2},
		{PartWorking, 9000, 5},
		{PartTests, 3000, 5}, {PartFixTests, 600, 2},
		{PartReviewAgent, 1200, 4},
		{PartMerge, 15600, 5}, {PartHeld, 0, 0},
	}
}

func TestFlowNotShownBelowFive(t *testing.T) {
	t.Parallel()
	if f := Flow(FlowStripInput{EndedPulls: 4, Parts: flowParts()}); f.Steps != nil {
		t.Fatalf("shown with 4 pull requests: %+v", f)
	}
}

func TestFlowStepsOrderAndSlowest(t *testing.T) {
	t.Parallel()
	f := Flow(FlowStripInput{EndedPulls: 10, Parts: flowParts(), RunnerWait: 9 * time.Minute, Merged: 8,
		MergeUsual: 2 * time.Hour, MergeSlow: 5 * time.Hour, CIRuns: 20})
	var names []string
	for _, s := range f.Steps {
		names = append(names, s.Name)
	}
	if got := strings.Join(names, "|"); got != "Waiting for an agent|Writing|Tests|Review|Waiting to merge|Merged" {
		t.Fatalf("steps %s", got)
	}
	by := map[string]FlowStep{}
	for _, s := range f.Steps {
		by[s.Name] = s
	}
	if by["Waiting to merge"].Usual != "52 min" || !by["Waiting to merge"].Slowest || by["Tests"].Slowest {
		t.Fatalf("approved %+v", by)
	}
	if by["Waiting for an agent"].Usual != "5 min" {
		t.Fatalf("agent %+v", by["Waiting for an agent"])
	}
	if by["Tests"].Detail != "of which 9 min waiting for a test machine" {
		t.Fatalf("detail %q", by["Tests"].Detail)
	}
	if f.Slowest != "Most time in all: Waiting to merge, 52 min each time. Nothing to change here yet." {
		t.Fatalf("slowest %q", f.Slowest)
	}
	if f.Totals != "8 merged · usual 2 h from opened to merged, 1 in 10 over 5 h · 2.5 CI runs per merged pull request." {
		t.Fatalf("totals %q", f.Totals)
	}
}

func TestFlowQuotesTopSuggestionOfSlowestStep(t *testing.T) {
	t.Parallel()
	f := Flow(FlowStripInput{EndedPulls: 10, Parts: flowParts(), Suggestions: []Suggestion{
		{ID: SuggestTestsWait, Sentence: "tests"},
		{ID: SuggestFolderQueue, Sentence: "folder one"},
		{ID: SuggestTrainIdle, Sentence: "train"},
	}})
	if f.Slowest != "Most time in all: Waiting to merge, 52 min each time. folder one" || f.Suggestion == nil || f.Suggestion.ID != SuggestFolderQueue {
		t.Fatalf("slowest %q %+v", f.Slowest, f.Suggestion)
	}
}

func TestFlowLiveOnlyWhereDeploysRecorded(t *testing.T) {
	t.Parallel()
	in := FlowStripInput{EndedPulls: 10, Parts: flowParts(), Merged: 3}
	if f := Flow(in); f.Steps[len(f.Steps)-1].Name == StepLive || strings.Contains(f.Totals, "deploys") {
		t.Fatalf("live shown without deploys: %+v", f)
	}
	in.LiveKnown, in.Live, in.Deploys = true, FlowPart{PartUnknown, 7200, 2}, 2
	f := Flow(in)
	last := f.Steps[len(f.Steps)-1]
	if last.Name != StepLive || last.Usual != "1 h" || last.Slowest || !strings.HasSuffix(f.Totals, "2 deploys.") {
		t.Fatalf("live %+v %q", last, f.Totals)
	}
}

func TestFlowNeverStartedStepAndNoMerges(t *testing.T) {
	t.Parallel()
	f := Flow(FlowStripInput{EndedPulls: 5, Parts: []FlowPart{{PartTests, 60, 1}}})
	if f.Steps[0].Usual != "—" || f.Totals != "0 merged." {
		t.Fatalf("%+v %q", f.Steps[0], f.Totals)
	}
}

// Ready tasks wait while fewer agents work than the fewest set: the line
// names the wait, not "nothing to change" (#6). With enough agents it reads as before.
func TestFlowNamesAgentWait(t *testing.T) {
	t.Parallel()
	parts := []FlowPart{{Part: PartAgent, Seconds: 17280, Started: 1}, {Part: PartMerge, Seconds: 60, Started: 1}}
	in := FlowStripInput{EndedPulls: 10, Parts: parts, ReadyWaiting: 3, AgentsNow: 1, FewestAgents: 2}
	f := Flow(in)
	want := "Most time in all: Waiting for an agent, 4 h 48 min each time. Now 3 ready tasks waiting and 1 agent working: fewer than the fewest you set (2). Check that your agents are connected on the Agents page."
	if f.Slowest != want {
		t.Fatalf("slowest %q", f.Slowest)
	}
	for _, c := range []FlowStripInput{
		{EndedPulls: 10, Parts: parts, ReadyWaiting: 3, AgentsNow: 2, FewestAgents: 2},
		{EndedPulls: 10, Parts: parts, ReadyWaiting: 0, AgentsNow: 0, FewestAgents: 2},
		{EndedPulls: 10, Parts: parts, ReadyWaiting: 3, AgentsNow: 0},
	} {
		if got := Flow(c).Slowest; got != "Most time in all: Waiting for an agent, 4 h 48 min each time. Nothing to change here yet." {
			t.Errorf("%+v: %q", c, got)
		}
	}
}
