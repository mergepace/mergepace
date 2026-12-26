package keep

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/repoprompt"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/weakspot"
)

// Who is whose work the server's file c says to count.
func Who(c config.Config) store.WeakWho {
	return store.WeakWho{Own: c.WeakSpots.Own, Everyone: c.WeakSpots.Everyone}
}

// Kept is what the server keeps about one repository.
type Kept struct {
	Base  config.Config     // the server's own settings
	Cfg   config.Config     // those the engine reads for the repository
	Eff   *levels.Effective // those in force at levels; nil without levels
	Files []string          // its tree, nil when none is kept
	Host  string            // its code host's own name
}

// Look is one look at k: which settings were moved, which the engine holds
// with another value, and the repository's shape.
func (k Kept) Look() Settings {
	out := Settings{Shape: weakspot.Shape{Settings: true, Host: k.Host, Files: len(k.Files),
		Queue: k.Cfg.Merge.Queue != "" && k.Cfg.Merge.Queue != mergerule.QueueOff, Tests: slices.ContainsFunc(k.Files, match.IsTestFile)}}
	if l := repoprompt.FactsOf(k.Files, nil).Languages; len(l) > 0 {
		out.Shape.Language = l[0].Name
	}
	if k.Eff == nil {
		return out
	}
	out.Moved = map[string]string{}
	for name, way := range levels.Moves(k.Base, *k.Eff) {
		out.Moved[string(name)] = way
	}
	differ, compared := levels.NoEffect(*k.Eff, k.Cfg)
	out.Differ, out.Compared = words(differ), words(compared)
	return out
}

func words(list []levels.Setting) []string {
	out := make([]string, len(list))
	for i, s := range list {
		out[i] = string(s)
	}
	return out
}

// Days is where saved counts are read.
type Days interface {
	WeakDays(ctx context.Context, who store.WeakWho, from, to, now time.Time) ([]weakspot.Day, error)
}

// Starts lists a repository's starts.
type Starts interface {
	RecentStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error)
}

// ForImprover is the weak spots improver start st gets ("Problems no rule
// expects"): only on ours, the server's own repository, and only the first
// improver start of a UTC week, however often it asks.
func ForImprover(ctx context.Context, db Days, starts Starts, who store.WeakWho, st launcher.Start, ours string) ([]weakspot.Item, error) {
	if who.None() || ours == "" || !strings.EqualFold(st.Repo, ours) {
		return nil, nil
	}
	today := weakspot.Today(st.At)
	monday := today.AddDate(0, 0, -(int(today.Weekday())+6)%7)
	list, err := starts.RecentStarts(ctx, st.Repo, monday)
	if err != nil || slices.ContainsFunc(list, func(x launcher.Start) bool {
		return x.Role == launcher.RoleImprover && !strings.EqualFold(x.ID, st.ID) && x.At.Before(st.At)
	}) {
		return nil, err
	}
	days, err := db.WeakDays(ctx, who, today.AddDate(0, 0, -weakspot.WindowDays), today, st.At)
	return weakspot.List(weakspot.Decide(days, st.At)), err
}
