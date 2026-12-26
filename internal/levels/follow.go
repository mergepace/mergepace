package levels

import (
	"maps"
	"slices"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/settings"
)

// A repository under a workspace that sets values (#1442, #1449). Copy and
// Overlay know the repository's level and the server only: a value equal to
// the server's is left out, and one the level doesn't set reads as the
// server's. Under a workspace that sets another value, both are wrong: what
// is in force for a repository that sets none is the workspace's, and a
// pick of the server's own value must be kept.

// followable are the settings a repository follows as one value, so its
// pages show and its saves start from the workspace's when it sets none.
// The others keep their own way: the merge rules and their parts (always
// saved as the repository's own), lists added to the ones above, and the
// re-run on main (its own source line).
var followable = []Setting{Label, Agents, ReviewParallel, StartBudget, AimHours, ClaimMinutes, Instructions, Mode,
	Planner, PlannerSkipLimit, Improver, Ideas, QA, QAURL, Train, TrainSize, TrainsAtOnce, MaxOpenTasks, MaxWaiting,
	MaxOpenPerFolder, FoldersFirst, SkillsOnly}

// Followed is what each followable setting would be for chain's repository
// if it set none of its own, where the workspace sets it. An error when the
// levels can't be resolved (Resolve): nothing may be decided on them then.
func Followed(chain Chain, server Level) (map[Setting]any, error) {
	if chain.Repo != nil {
		bare := *chain.Repo
		bare.Settings = maps.Clone(bare.Settings)
		for s, e := range bare.Settings {
			e.Value = nil // the value the workspace set on it stays
			bare.Settings[s] = e
		}
		chain.Repo = &bare
	}
	eff, err := Resolve(chain, server)
	if err != nil {
		return nil, err
	}
	out := map[Setting]any{}
	for _, s := range followable {
		if r := eff.Get(s); r.Set && r.From.Kind == Org {
			out[s] = r.Value
		}
	}
	return out, nil
}

// Over is lvl, a repository's level, with the values it follows (Followed)
// where it sets none: what Overlay starts from to give the values in force.
func Over(lvl Level, followed map[Setting]any) Level {
	own := maps.Clone(lvl.Settings)
	if own == nil {
		own = map[Setting]Entry{}
	}
	for s, v := range followed {
		if e := own[s]; !e.IsSet() {
			e.Value = v
			own[s] = e
		}
	}
	lvl.Settings = own
	return lvl
}

// Picked is st's own value of s, to save at its level where Copy leaves it
// out as equal to the server's (base). ok is false when s isn't followable
// or st has no value a level can hold, as for a text emptied to follow the
// level above again.
func Picked(s Setting, st settings.Settings, base config.Config) (v any, ok bool) {
	if !slices.Contains(followable, s) {
		return nil, false
	}
	d, _ := Lookup(s)
	if v, ok = values(st.Apply(base), &st)[s]; !ok || v == "" || !d.valid(v) {
		return nil, false
	}
	return v, true
}
