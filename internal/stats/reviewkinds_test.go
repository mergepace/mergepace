package stats

import "testing"

func TestKindFound(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		k    KindFound
		line string
		idle bool
	}{
		{KindFound{}, "no pull request read in 30 days", false},
		{KindFound{Read: 12, Asked: 2}, "read 12 pull requests, asked for a change 2 times in 30 days", false},
		{KindFound{Read: 1, Asked: 1}, "read 1 pull request, asked for a change 1 time in 30 days", false},
		{KindFound{Read: 49}, "read 49 pull requests, asked for a change 0 times in 30 days", false},
		{KindFound{Read: 50}, "read 50 pull requests, asked for a change 0 times in 30 days", true},
		{KindFound{Read: 80, Asked: 1}, "read 80 pull requests, asked for a change 1 time in 30 days", false},
	} {
		if got := c.k.Line(); got != c.line {
			t.Errorf("%+v: %q, want %q", c.k, got, c.line)
		}
		if c.k.Idle() != c.idle {
			t.Errorf("%+v: Idle %v, want %v", c.k, c.k.Idle(), c.idle)
		}
	}
}
