package integration

import (
	"slices"
	"testing"
)

// Secrets of different ways replace each other; ones with no way never do.
func TestSpecWays(t *testing.T) {
	t.Parallel()
	s := Spec{Secrets: []SecretSpec{{Key: "a", Way: "one"}, {Key: "b", Way: "two"}, {Key: "c"}}}
	if got := s.WaysClash([]string{"a", "c"}, []string{"b"}); !slices.Equal(got, []string{"a"}) {
		t.Errorf("clash %v, want [a]", got)
	}
	if got := s.WaysClash([]string{"a"}, []string{"a", "c"}); len(got) != 0 {
		t.Errorf("same way clashed: %v", got)
	}
	if got := s.WaysClash([]string{"a"}, []string{"c"}); len(got) != 0 {
		t.Errorf("a secret with no way clashed: %v", got)
	}
	if got := s.WayOf([]string{"c", "b"}); got != "two" {
		t.Errorf("way %q", got)
	}
}
