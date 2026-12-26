package web

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// Agent starts a day, Reviewers at once and Starting agents paused at
// levels (#3673): what the dispatcher, the pause and the saves read.

// The server's file is a level with the three settings, and its lock:
// section's start_budget and starts_paused lock them.
func TestServerLevelHasStartSettings(t *testing.T) {
	t.Parallel()
	c := config.Default()
	c.Pace.DailyStarts = 40
	c.Lock.Modes = map[string]string{"start_budget": config.LockStricter, "starts_paused": config.LockLocked}
	l := serverLevelOf(c)
	if e := l.Settings[levels.StartBudget]; e.Value != 40 || e.Lock != levels.Stricter {
		t.Errorf("start budget = %+v, want 40, only stricter", e)
	}
	if e := l.Settings[levels.ReviewParallel]; e.Value != settings.DefaultReviewParallel || e.Lock != "" {
		t.Errorf("reviewers at once = %+v, want the default, open", e)
	}
	if e := l.Settings[levels.StartsPaused]; e.Value != false || e.Lock != levels.Locked {
		t.Errorf("starts paused = %+v, want not paused, locked", e)
	}
	// No budget in the file: not set (the dispatcher's default), never a
	// value a level can't use.
	c.Pace.DailyStarts = 0
	if e, ok := serverLevelOf(c).Settings[levels.StartBudget]; ok && e.IsSet() {
		t.Errorf("start budget 0 = %+v, want not set", e)
	}
	if err := serverLevelOf(config.Default()).Validate(); err != nil {
		t.Errorf("server level: %v", err)
	}
}

// Once levels are read, the start budget and Reviewers at once in force
// are the levels': the lowest wins under "only stricter", whatever the
// saved row's copies say, and the dispatcher, the budget and the pause read
// them with no change of their own.
func TestLevelsStartLimitsReachTheDispatcher(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	st := app.Settings.For("acme/app")
	st.DailyStarts, st.ReviewParallel = 200, settings.MaxReviewParallel // stale copies
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	fl.set(&fl.org, levelsOrg, levels.StartBudget, levels.Entry{Value: 6, Lock: levels.Stricter})
	fl.set(&fl.org, levelsOrg, levels.ReviewParallel, levels.Entry{Value: 1, Lock: levels.Locked})
	fl.set(&fl.repo, levelsRepo, levels.StartBudget, levels.Entry{Value: 50})
	fl.set(&fl.repo, levelsRepo, levels.ReviewParallel, levels.Entry{Value: 3})
	app.LevelsChanged()
	ctx := context.Background()
	cfg, err := app.Router.ConfigOf("acme/app")
	if err != nil || cfg.Pace.DailyStarts != 6 {
		t.Fatalf("dispatcher's start budget = %d, %v; want 6 (the organization's floor)", cfg.Pace.DailyStarts, err)
	}
	if n := app.startBudget(ctx, "acme/app"); n != 6 {
		t.Errorf("start budget shown = %d, want 6", n)
	}
	got, _, err := app.settingsChecked(ctx, "acme/app")
	if err != nil || got.Reviewers() != 1 || got.DailyStarts != 6 {
		t.Fatalf("settings in force = reviewers %d, budget %d, %v; want 1 and 6", got.Reviewers(), got.DailyStarts, err)
	}
	// A lower budget at the repository is kept under "only stricter".
	fl.set(&fl.repo, levelsRepo, levels.StartBudget, levels.Entry{Value: 2})
	app.LevelsChanged()
	if cfg, err := app.Router.ConfigOf("acme/app"); err != nil || cfg.Pace.DailyStarts != 2 {
		t.Fatalf("lower budget = %d, %v; want 2", cfg.Pace.DailyStarts, err)
	}
	// A value the levels can't read stops decisions, never falls back to
	// the row's (fail closed).
	fl.set(&fl.repo, levelsRepo, levels.StartBudget, levels.Entry{Value: "lots"})
	app.LevelsChanged()
	if _, err := app.Router.ConfigOf("acme/app"); err == nil {
		t.Fatal("a start budget it can't read was decided on")
	}
}

// The pause in force is the row's or any level's: an organization's pause
// holds every start below it, a repository can pause under any lock, and a
// pause from above can't be resumed from the repository.
func TestLevelsStartsPausedInForce(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	if why, _ := app.StartsHold("acme/app"); why != "" {
		t.Fatalf("held with nothing paused: %q", why)
	}
	fl.set(&fl.org, levelsOrg, levels.StartsPaused, levels.Entry{Value: true})
	app.LevelsChanged()
	why, code := app.StartsHold("acme/app")
	if code != dispatch.HoldPaused || why != "Starting agents is paused for acme/app, from the workspace." {
		t.Fatalf("hold = %q %q, want paused from the organization", why, code)
	}
	if !app.StartsPaused("acme/app") {
		t.Fatal("StartsPaused is false under the organization's pause")
	}
	// Resuming from the repository is refused, nothing changed.
	_, err := app.setStartsPaused("acme/app", "octo", false)
	var he *heldSaveError
	if !errors.As(err, &he) || he.code != http.StatusConflict ||
		he.msg != "starting agents is paused for every repository in the workspace, so it can't be resumed here. A workspace admin can resume them on the workspace's page." {
		t.Fatalf("resume under the organization's pause: %v", err)
	}
	if len(fl.savesMade()) != 0 {
		t.Fatalf("saved at levels: %+v", fl.savesMade())
	}

	// The organization locks "not paused": the repository's own pause still
	// holds (pausing is never blocked), and it can resume it.
	fl.set(&fl.org, levelsOrg, levels.StartsPaused, levels.Entry{Value: false, Lock: levels.Locked})
	app.LevelsChanged()
	if why, _ := app.StartsHold("acme/app"); why != "" {
		t.Fatalf("held by a lock that doesn't pause: %q", why)
	}
	if changed, err := app.setStartsPaused("acme/app", "octo", true); err != nil || !changed {
		t.Fatalf("pause under a lock: %v %v", changed, err)
	}
	if why, _ := app.StartsHold("acme/app"); why != "Starting agents is paused for acme/app." {
		t.Fatalf("own pause under a lock: %q", why)
	}
	if changed, err := app.setStartsPaused("acme/app", "octo", false); err != nil || !changed {
		t.Fatalf("resume own pause: %v %v", changed, err)
	}
	if app.StartsPaused("acme/app") {
		t.Fatal("still paused after resuming")
	}
}

// A pause copied to the repository's level (levels.Copy) is taken off it
// when the repository resumes, so it never stays paused at its level; a
// level that can't be read stops the resume (fail closed).
func TestLevelsResumeClearsTheRepositorysOwnPause(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	fl.set(&fl.repo, levelsRepo, levels.StartsPaused, levels.Entry{Value: true})
	app.LevelsChanged()
	if !app.StartsPaused("acme/app") {
		t.Fatal("the repository level's pause doesn't hold")
	}
	fl.setFail(true)
	app.LevelsChanged()
	if _, err := app.setStartsPaused("acme/app", "octo", false); !errors.Is(err, heldUnreadable) {
		t.Fatalf("resume while levels can't be read: %v, want refused", err)
	}
	fl.setFail(false)
	changed, err := app.setStartsPaused("acme/app", "octo", false)
	if err != nil || !changed {
		t.Fatalf("resume: %v %v", changed, err)
	}
	saves := fl.savesMade()
	if len(saves) != 1 || len(saves[0].changes) != 1 || saves[0].changes[0].Setting != levels.StartsPaused || saves[0].changes[0].Op != store.UseParent {
		t.Fatalf("saves at the level: %+v", saves)
	}
	app.LevelsChanged()
	if app.StartsPaused("acme/app") {
		t.Fatal("still paused after resuming")
	}
}

// Saving at the repository's level: pausing is allowed under every lock;
// the start budget and Reviewers at once are refused above a "stricter"
// level's value and under a lock, with the level's sentence, and allowed
// below it.
func TestHeldAllowedStartSettings(t *testing.T) {
	t.Parallel()
	server := serverLevelOf(config.Default())
	for _, lock := range []levels.Lock{levels.Open, levels.Locked, levels.Stricter} {
		for _, v := range []bool{false, true} {
			org := &store.StoredLevel{Level: levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{
				levels.StartsPaused: {Value: v, Lock: lock},
			}}}
			chain := store.StoredChain{Org: org, Repo: &store.StoredLevel{Level: levels.Level{Ref: levelsRepo}}}
			c := store.Change{Setting: levels.StartsPaused, Op: store.SetValue, Value: true}
			if err := heldAllowed(chain, server, []store.Change{c}); err != nil {
				t.Errorf("pausing under %s %v: %v", lock, v, err)
			}
		}
	}
	org := &store.StoredLevel{Level: levels.Level{Ref: levelsOrg, Settings: map[levels.Setting]levels.Entry{
		levels.StartBudget:    {Value: 10, Lock: levels.Stricter},
		levels.ReviewParallel: {Value: 2, Lock: levels.Locked},
		levels.StartsPaused:   {Value: true, Lock: levels.Locked},
	}}}
	chain := store.StoredChain{Org: org, Repo: &store.StoredLevel{Level: levels.Level{Ref: levelsRepo}}}
	for name, tc := range map[string]struct {
		c    store.Change
		want string
	}{
		"lower budget":    {store.Change{Setting: levels.StartBudget, Op: store.SetValue, Value: 4}, ""},
		"higher budget":   {store.Change{Setting: levels.StartBudget, Op: store.SetValue, Value: 30}, "This repository may only make agent starts a day stricter (from the workspace): lower: repositories can only lower it."},
		"follow budget":   {store.Change{Setting: levels.StartBudget, Op: store.UseParent}, ""},
		"budget too high": {store.Change{Setting: levels.StartBudget, Op: store.SetValue, Value: settings.MaxDailyStarts + 1}, "must be a whole number from 1 to"},
		"reviewers":       {store.Change{Setting: levels.ReviewParallel, Op: store.SetValue, Value: 1}, "Reviewers at once is locked by the workspace"},
		"un-pause":        {store.Change{Setting: levels.StartsPaused, Op: store.SetValue, Value: false}, "Starting agents paused is locked by the workspace"},
		"pause":           {store.Change{Setting: levels.StartsPaused, Op: store.SetValue, Value: true}, ""},
	} {
		err := heldAllowed(chain, server, []store.Change{tc.c})
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: refused: %v", name, err)
		case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}
}

// Mergepace's own Small preset for a new repository brings its start
// budget and Reviewers at once to the repository's level with agents at
// the same time, only ever lower, and leaves out one a lock above holds.
func TestHeldFromBringsStartLimits(t *testing.T) {
	t.Parallel()
	_, app, _, fl, _ := levelsSite(t)
	small, _ := settings.UsageByKey(settings.UsageSmall)
	st := app.Settings.For("acme/app")
	st.MinAgents, st.MaxAgents, st.DailyStarts, st.ReviewParallel = 1, small.MaxAgents, small.DailyStarts, small.Reviewers
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	fl.set(&fl.org, levelsOrg, levels.ReviewParallel, levels.Entry{Value: 2, Lock: levels.Locked})
	if err := app.heldFromRow(context.Background(), "acme/app", asServer, levels.Agents); err != nil {
		t.Fatal(err)
	}
	w := heldWritten(fl)
	if w[levels.StartBudget] != small.DailyStarts || w[levels.Agents] == nil {
		t.Fatalf("written %v, want agents and the start budget", w)
	}
	if _, ok := w[levels.ReviewParallel]; ok {
		t.Fatalf("written %v: reviewers at once is locked above", w)
	}
	// Brought again with a higher row value: nothing gets looser.
	n := len(fl.savesMade())
	st = app.Settings.For("acme/app")
	st.DailyStarts = 500
	if err := app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	if err := app.heldFromRow(context.Background(), "acme/app", asServer, levels.Agents); err != nil {
		t.Fatal(err)
	}
	if m := len(fl.savesMade()); m != n {
		t.Fatalf("%d more saves for a higher value", m-n)
	}
}
