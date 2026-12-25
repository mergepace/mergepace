package github

import "testing"

func TestRateLimitErrorShortTerm(t *testing.T) {
	t.Parallel()
	if (&RateLimitError{Secondary: true}).ShortTerm() != true || (&RateLimitError{}).ShortTerm() {
		t.Error("ShortTerm should follow Secondary")
	}
}
