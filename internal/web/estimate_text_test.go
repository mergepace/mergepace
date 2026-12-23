package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/route"
)

// #340: Up next shows a task's estimate as its usual range, rounded to two
// significant digits, with no middle value and no sample count.
func TestEstimateTextUsualRange(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		est  *route.Estimate
		want string
	}{
		{"range", &route.Estimate{Median: 463003, Low: 267989, High: 902725, Confidence: "fair", Samples: 411,
			Sentence: "about 463k tokens (usually 268k to 903k, from 411 similar tasks)"}, "Standard task · usually 270k to 900k tokens"},
		{"same ends", &route.Estimate{Median: 271000, Low: 268000, High: 272000, Confidence: "good", Samples: 30}, "Standard task · usually about 270k tokens"},
		{"guess", &route.Estimate{Median: 200000, Confidence: "a guess",
			Sentence: "about 200k tokens (a guess: no history yet)"}, "Standard task · about 200k tokens (a guess: no history yet)"},
		{"no range", &route.Estimate{Median: 120000, Sentence: "about 120k tokens"}, "Standard task · about 120k tokens"},
		{"millions", &route.Estimate{Median: 1200000, Low: 950000, High: 1840000, Confidence: "fair", Samples: 9}, "Standard task · usually 950k to 1.8M tokens"},
		{"small", &route.Estimate{Median: 500, Low: 40, High: 700, Confidence: "fair", Samples: 6}, "Standard task · usually 40 to 700 tokens"},
	}
	for _, c := range cases {
		d := liveData{Queue: make([]route.Queued, 1), Estimates: []*route.Estimate{c.est}}
		if got := d.EstimateText(0); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
