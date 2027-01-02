package sim

import (
	"context"
	"testing"
)

// callsPerPull is the most counted code host calls in the first hour a
// pull request opened with 49 others may add (#2011): measured at about
// 11 with the merge check's run kept per commit, 14 before it.
const callsPerPull = 13

// TestCallsPerOpenPull: 50 pull requests opened at once in one repository
// with 10 agents cost at most callsPerPull counted calls each in the first
// hour, over the same run with none opened (#2011).
func TestCallsPerOpenPull(t *testing.T) {
	t.Parallel()
	counted := func(pulls int) int {
		cfg := Defaults()
		cfg.Agents, cfg.Hours, cfg.Checks = 10, 1, true
		cfg.SharedFilePulls = pulls
		rep, err := Run(context.Background(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		return rep.Installations[0].Counted
	}
	const pulls = 50
	quiet, busy := counted(0), counted(pulls)
	per := float64(busy-quiet) / pulls
	t.Logf("counted calls in the first hour: %d with none opened, %d with %d: %.1f each", quiet, busy, pulls, per)
	if per > callsPerPull {
		t.Errorf("%.1f counted calls for each pull request opened at once, want at most %d (%d with none, %d with %d)", per, callsPerPull, quiet, busy, pulls)
	}
}
