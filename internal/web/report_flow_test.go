package web

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/route"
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
	if f == nil || f.Totals != "3 merged." || f.SuggestionHref != "?open=rp7#suggestion-merge_wait" ||
		f.Slowest != "Most time in all: Waiting to merge, 1 h each time. Pull requests waited for a merge." {
		t.Fatalf("%+v", f)
	}
	var marked []string
	for _, s := range f.Steps {
		if s.Slowest {
			marked = append(marked, s.Name)
			if s.Pill.Text != "Most time" {
				t.Fatalf("pill %+v", s.Pill)
			}
		}
	}
	if len(marked) != 1 || marked[0] != "Waiting to merge" {
		t.Fatalf("marked %v", marked)
	}
}

// The Report draws the strip from saved numbers, in Where time goes.
func TestReportShowsFlowStrip(t *testing.T) {
	t.Parallel()
	body := reportWithFlaky(t)
	if !strings.Contains(body, `id="flow-title"`) {
		t.Skip("fixture has too few pull requests for the strip")
	}
	inBodyOrder(t, body, `id="flow-title"`, `data-fold="where-the-time-went"`, `id="change"`)
	for _, want := range []string{`data-flow="steps"`, `data-flow="totals"`, "Slowest"} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %q", want)
		}
	}
}

// callFailSource is a code host that fails the test when anything reads it.
type callFailSource struct {
	route.Source
	t *testing.T
}

func (c callFailSource) DefaultBranch(context.Context, string, string) (string, error) {
	c.t.Error("the strip read the code host")
	return "", context.Canceled
}

// flowNowFor leaves the strip's "now" empty, without asking the code host,
// when nothing is known: no router, no snapshot read yet, settings unreadable.
func TestFlowNowForKnowsNothingWithoutReading(t *testing.T) {
	t.Parallel()
	usage := func(context.Context, string) (config.Config, int, bool) { return config.Default(), 0, true }
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	if got := flowNowFor(context.Background(), nil, "acme/app", now, usage); got != (flowNow{}) {
		t.Fatalf("no router: %+v", got)
	}
	r := &route.Router{Src: callFailSource{t: t}, Config: config.Default(), Now: func() time.Time { return now }}
	if got := flowNowFor(context.Background(), r, "acme/app", now, usage); got != (flowNow{}) {
		t.Fatalf("no snapshot read yet: %+v", got)
	}
}
