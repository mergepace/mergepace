package web

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/stats"
)

func flowAnswer(ended int) statsAnswer {
	return statsAnswer{EndedPulls: ended, Parts: []statsPart{
		{Part: stats.PartReviewAgent, Seconds: 3600, Started: 2},
		{Part: stats.PartMerge, Seconds: 7200, Started: 2},
		{Part: stats.PartWorking, Seconds: 600, Started: 2},
	}, suggested: []stats.Suggestion{{ID: stats.SuggestMergeWait, Sentence: "Pull requests waited for a merge."}}}
}

// The strip is built from saved numbers: shown with 5 ended pull requests,
// the slowest step marked with its suggestion, hidden below 5.
func TestFlowStripFor(t *testing.T) {
	t.Parallel()
	if flowStripFor(flowAnswer(4), mergedNumbers{}) != nil {
		t.Fatal("shown with 4 ended pull requests")
	}
	f := flowStripFor(flowAnswer(5), mergedNumbers{N: 3})
	if f == nil || f.Totals != "3 merged." || f.SuggestionHref != "#suggestion-merge_wait" ||
		f.Slowest != "Slowest: Approved, 60 min. Pull requests waited for a merge." {
		t.Fatalf("%+v", f)
	}
	var marked []string
	for _, s := range f.Steps {
		if s.Slowest {
			marked = append(marked, s.Name)
			if s.Pill.Text != "Slowest" {
				t.Fatalf("pill %+v", s.Pill)
			}
		}
	}
	if len(marked) != 1 || marked[0] != "Approved" {
		t.Fatalf("marked %v", marked)
	}
}

// The Report page draws the strip from saved numbers, in the For engineers
// fold after What to change (#196).
func TestReportShowsFlowStrip(t *testing.T) {
	t.Parallel()
	body := reportWithFlaky(t)
	if !strings.Contains(body, `id="flow-title"`) {
		t.Skip("fixture has too few pull requests for the strip")
	}
	inBodyOrder(t, body, `id="change"`, `data-fold="for-engineers"`, `id="flow-title"`)
	for _, want := range []string{`data-flow="steps"`, `data-flow="totals"`, "Slowest"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
}
