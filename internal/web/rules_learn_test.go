package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// Ranges are half to double the value in force, inside the limits; ranges
// already in force are kept.
func TestLearnDefaultRanges(t *testing.T) {
	t.Parallel()
	server := serverLevelOf(config.Default())
	server.Settings[levels.ReviewParallel] = levels.Entry{Value: 3}
	server.Settings[levels.Agents] = levels.Entry{Value: levels.AgentRange{Fewest: 1, Most: 80}}
	eff, err := levels.Resolve(levels.Chain{}, server)
	if err != nil {
		t.Fatal(err)
	}
	got := learnDefaultRanges(eff)
	if got.ReviewParallel != (config.TrialRange{Fewest: 2, Most: 6}) || got.Agents != (config.TrialRange{Fewest: 40, Most: 100}) || got.MaxOpenPerFolder != (config.TrialRange{Fewest: 1, Most: 4}) {
		t.Errorf("%+v", got)
	}
	server.Settings[levels.SuggestionsRanges] = levels.Entry{Value: config.TrialRanges{ReviewParallel: config.TrialRange{Fewest: 3, Most: 3}}}
	eff, _ = levels.Resolve(levels.Chain{}, server)
	if got := learnDefaultRanges(eff); got.ReviewParallel != (config.TrialRange{Fewest: 3, Most: 3}) {
		t.Errorf("a range in force is kept: %+v", got)
	}
}
