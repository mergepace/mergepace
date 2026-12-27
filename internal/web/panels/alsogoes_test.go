package panels

import (
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// Every part of a setting a panel doesn't show is named when it goes with the
// rest, and none that stays as it is or that the panel shows.
func TestAlsoGoes(t *testing.T) {
	t.Parallel()
	above, _ := mergerule.Preset("only_docs")
	own := above
	own.AgentChecks, own.NeedsNoTests, own.Queue = true, []string{"notes/**", "docs/**"}, "theirs"
	const from = "the workspace's value"
	for name, c := range map[string]struct {
		feature   string
		set       levels.Setting
		own, next any
		want      []string
	}{
		"fewest":     {"atonce", levels.Agents, levels.AgentRange{Fewest: 4, Most: 20}, levels.AgentRange{Fewest: 1, Most: 8}, []string{"Also changes: Fewest agents at once, 4 → 1"}},
		"shown only": {"atonce", levels.Agents, levels.AgentRange{Fewest: 1, Most: 20}, levels.AgentRange{Fewest: 1, Most: 8}, nil},
		"rules": {"level", levels.Merge, own, above, []string{"Also changes: Folders that need no tests, notes/**, docs/** → None",
			"Also changes: Checks an agent ran, Yes → No", "Also changes: Your code host's own queue, theirs → None"}},
		"no panel asks": {"z_plim", levels.PlanLimit, settings.PlanLimit{Percent: 90, HoldsAll: true}, settings.PlanLimit{Percent: 90}, []string{"Also changes: All work waits at the plan limit, On → Off"}},
		"budgets":       {"budget", levels.UsageBudgets, settings.Budgets{{Amount: 1}, {Amount: 2}}, settings.Budgets(nil), []string{"Also goes: every other budget set here"}},
	} {
		if got := AlsoGoes(feature(t, c.feature), fakeValues{}, c.set, c.own, c.next, from); !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
