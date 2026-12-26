package pace

import (
	"testing"
	"time"
)

func TestRunnerWaitOf(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC)
	ago := func(m int) time.Time { return now.Add(-time.Duration(m) * time.Minute) }
	// kind is n jobs of one kind, queued q minutes ago and taken after w
	// (still waiting when w is negative).
	kind := func(name string, n, q, w int) (out []JobWait) {
		for range n {
			j := JobWait{Kind: name, Created: ago(q)}
			if w >= 0 {
				j.Started = ago(q - w)
			}
			out = append(out, j)
		}
		return out
	}
	cases := []struct {
		name string
		jobs []JobWait
		want time.Duration
		ok   bool
	}{
		{"no jobs is unknown", nil, 0, false},
		{"only old jobs is unknown", []JobWait{{Created: ago(40), Started: ago(39)}}, 0, false},
		{"odd count takes the middle", []JobWait{
			{Created: ago(20), Started: ago(19)}, {Created: ago(20), Started: ago(10)}, {Created: ago(20), Started: ago(2)}}, 10 * time.Minute, true},
		{"even count averages the middle two", []JobWait{
			{Created: ago(20), Started: ago(18)}, {Created: ago(20), Started: ago(14)}}, 4 * time.Minute, true},
		{"a job still queued counts at its age", []JobWait{
			{Created: ago(25)}, {Created: ago(25)}, {Created: ago(5), Started: ago(5)}}, 25 * time.Minute, true},
		{"a job that waits longer than the window still counts", []JobWait{{Created: ago(45)}}, 45 * time.Minute, true},
		{"a job no runner takes stops counting", []JobWait{{Created: ago(121)}}, 0, false},
		{"a full kind isn't hidden by a free one", append(kind("linux", 5, 25, -1), kind("light", 20, 10, 0)...), 25 * time.Minute, true},
		{"a kind with few jobs doesn't decide", append(kind("mac", 4, 25, -1), kind("light", 20, 10, 0)...), 0, true},
		{"never under the median of all", append(kind("a", 4, 25, 20), kind("b", 4, 25, 20)...), 20 * time.Minute, true},
		{"a start before the queue time counts as no wait", []JobWait{{Created: ago(5), Started: ago(6)}}, 0, true},
	}
	for _, c := range cases {
		got, ok := RunnerWaitOf(c.jobs, now)
		if got != c.want || ok != c.ok {
			t.Errorf("%s: got %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}
