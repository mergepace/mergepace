package route

import (
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
)

// withTrial is c with repo's open trial laid over it (Router.Trial), at
// the router's now. Every read of the settings in force goes through cfg,
// so next_task, the board and the dispatcher (ConfigOf) see the same value
// on any day.
func (r *Router) withTrial(repo string, c config.Config) config.Config {
	if r.Trial == nil {
		return c
	}
	t, ok := r.Trial(repo)
	if !ok {
		return c
	}
	return WithTrial(c, t, r.now())
}

// WithTrial is c with t's value laid over it at now (learning design,
// "Numbers"): the most agents at once (pace.max_agents) and the most open
// pull requests per folder (pace.max_open_per_folder) on the days the
// trial's value is in force (runner.Value), and folders with nothing open
// first, or a file added to "One pull request at a time", on its new days
// (runner.On). The fewest agents at once never ends up above the most
// being tried. c is not changed; a trial of anything else, an ended one or
// one whose saved value changed since it started leaves c as it is.
func WithTrial(c config.Config, t learn.Trial, now time.Time) config.Config {
	switch t.Setting {
	case config.TrialAgents:
		most := runner.Value(t, config.TrialAgents, c.Pace.MaxAgents, now)
		if most != c.Pace.MaxAgents {
			c.Pace.MaxAgents = most
			c.Pace.MinAgents = min(c.Pace.MinAgents, most)
		}
	case config.TrialMaxOpenPerFolder:
		c.Pace.MaxOpenPerFolder = runner.Value(t, config.TrialMaxOpenPerFolder, c.OpenPerFolder(), now)
	case runner.SettingFoldersFirst:
		if _, on := runner.On(t, runner.SettingFoldersFirst, now); on {
			yes := true
			c.Routing.FoldersFirst = &yes
		}
	case runner.SettingOneAtATime:
		path, on := runner.On(t, runner.SettingOneAtATime, now)
		has := slices.ContainsFunc(c.Routing.OneAtATime, func(p string) bool { return strings.EqualFold(p, path) })
		if on && !has && config.OneAtATimeError(append(slices.Clone(c.Routing.OneAtATime), path)) == nil {
			c.Routing.OneAtATime = append(slices.Clone(c.Routing.OneAtATime), path)
		}
	}
	return c
}

// SavedConfigOf is the settings for repo as ConfigOf gives them, without
// a trial's value laid over them: what a trial starts from and is checked
// against. On an error none may be used.
func (r *Router) SavedConfigOf(repo string) (config.Config, error) { return r.savedCfg(repo) }
