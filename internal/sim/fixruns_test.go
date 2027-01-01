package sim

import (
	"testing"
	"time"
)

// Fix runs (#1833). The claims use the run's own clock, for the first store
// and the one made at a restart. On the real clock every claim that was
// given back counted as "just given back" for ever, and no run started a
// builder to fix failing tests, so the checks that nothing stalls passed
// without testing fixers.

// fixConfig is a run where most pushes fail CI, so fixers are needed.
func fixConfig() Config {
	cfg := Defaults()
	cfg.Agents, cfg.Hours = 3, 6
	cfg.CI.FailRate = 0.5
	return cfg
}

func TestFixersStartAfterGivenBackClaims(t *testing.T) {
	t.Parallel()
	rep := runScenario(t, fixConfig())
	if rep.AgentRuns["builder fix"] == 0 {
		t.Errorf("CI failed on half the pushes and no builder was started to fix one:\n%s", rep.Text())
	}
	// A fixed pull request merges: a run that only opened them wouldn't.
	if rep.Merges == 0 {
		t.Errorf("no merges:\n%s", rep.Text())
	}
}

func TestFixersStartAfterARestart(t *testing.T) {
	t.Parallel()
	cfg := fixConfig()
	cfg.Checks = true
	cfg.RestartAt = 2 * time.Hour
	rep := runScenario(t, cfg)
	if rep.AgentRuns["builder fix"] == 0 || rep.MergesAfterRestart == 0 {
		t.Errorf("%d fix runs, %d merges after the restart:\n%s", rep.AgentRuns["builder fix"], rep.MergesAfterRestart, rep.Text())
	}
}
