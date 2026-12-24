package route

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
)

// trialAt is a trying trial of setting from old to nv whose day 0 starts
// at now's day, and a time on one of its new days and one of its old days.
func trialAt(setting string, old, nv json.RawMessage, source string) (t learn.Trial, onNew, onOld time.Time) {
	first := now.UTC().Truncate(24 * time.Hour)
	t = learn.Trial{ID: 1, Repo: "acme/app", State: "trying", Setting: setting, Source: source, Old: old, New: nv, Seed: 7,
		Started: first.Add(-time.Hour), Ends: first.Add(learn.TrialDays * 24 * time.Hour)}
	newDay, oldDay := -1, -1
	for n := 0; n < learn.TrialDays; n++ {
		if learn.DaySide(7, n) == learn.SideNew && newDay < 0 {
			newDay = n
		}
		if learn.DaySide(7, n) == learn.SideOld && oldDay < 0 {
			oldDay = n
		}
	}
	return t, first.Add(time.Duration(newDay)*24*time.Hour + time.Hour), first.Add(time.Duration(oldDay)*24*time.Hour + time.Hour)
}

func TestWithTrial(t *testing.T) {
	t.Parallel()
	c := config.Default()
	c.Pace.MinAgents, c.Pace.MaxAgents = 2, 4

	tr, onNew, onOld := trialAt(config.TrialAgents, json.RawMessage("4"), json.RawMessage("5"), "")
	if got := WithTrial(c, tr, onNew); got.Pace.MaxAgents != 5 || got.Pace.MinAgents != 2 {
		t.Fatalf("new day: %+v", got.Pace)
	}
	if got := WithTrial(c, tr, onOld); got.Pace.MaxAgents != 4 {
		t.Fatalf("old day: %+v", got.Pace)
	}
	// A look again lays the value before the kept one on its old days:
	// the fewest never ends up above it.
	c.Pace.MinAgents = 4
	again, _, onOld := trialAt(config.TrialAgents, json.RawMessage("3"), json.RawMessage("4"), runner.SourceLookAgain)
	if got := WithTrial(c, again, onOld); got.Pace.MaxAgents != 3 || got.Pace.MinAgents != 3 {
		t.Fatalf("look again, old day: %+v", got.Pace)
	}
	if c.Pace.MaxAgents != 4 || c.Pace.MinAgents != 4 {
		t.Fatal("c changed")
	}

	tr, onNew, onOld = trialAt(config.TrialMaxOpenPerFolder, json.RawMessage("2"), json.RawMessage("1"), "")
	c.Pace.MaxOpenPerFolder = 0 // the default, 2
	if got := WithTrial(c, tr, onNew); got.OpenPerFolder() != 1 {
		t.Fatalf("per folder, new day: %d", got.OpenPerFolder())
	}
	if got := WithTrial(c, tr, onOld); got.OpenPerFolder() != 2 {
		t.Fatalf("per folder, old day: %d", got.OpenPerFolder())
	}

	no := false
	c.Routing.FoldersFirst = &no
	tr, onNew, onOld = trialAt(runner.SettingFoldersFirst, json.RawMessage("false"), json.RawMessage("true"), "")
	if !WithTrial(c, tr, onNew).FoldersFirstOn() || WithTrial(c, tr, onOld).FoldersFirstOn() || c.FoldersFirstOn() {
		t.Fatal("folders first not laid on its new days only")
	}

	c.Routing.OneAtATime = []string{"go.mod"}
	tr, onNew, onOld = trialAt(runner.SettingOneAtATime, json.RawMessage(`""`), json.RawMessage(`"web/server.go"`), "")
	if got := WithTrial(c, tr, onNew).Routing.OneAtATime; !slices.Equal(got, []string{"go.mod", "web/server.go"}) {
		t.Fatalf("one at a time, new day: %v", got)
	}
	if got := WithTrial(c, tr, onOld).Routing.OneAtATime; !slices.Equal(got, []string{"go.mod"}) {
		t.Fatalf("one at a time, old day: %v", got)
	}
	if !slices.Equal(c.Routing.OneAtATime, []string{"go.mod"}) {
		t.Fatal("c's list changed")
	}

	// Reviewers at once isn't a setting of the router: nothing changes.
	tr, onNew, _ = trialAt(config.TrialReviewParallel, json.RawMessage("2"), json.RawMessage("3"), "")
	if got := WithTrial(c, tr, onNew); got.Pace != c.Pace {
		t.Fatalf("reviewers trial changed pace: %+v", got.Pace)
	}
}

// next_task, the board and the dispatcher read the same value: every read
// of the settings in force lays the trial over them; SavedConfigOf doesn't.
func TestRouterLaysTrial(t *testing.T) {
	t.Parallel()
	r := newRouter(t, baseFake())
	r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 1, 4
	tr, onNew, onOld := trialAt(config.TrialAgents, json.RawMessage("4"), json.RawMessage("5"), "")
	at := onNew
	r.Now = func() time.Time { return at }
	r.Trial = func(string) (learn.Trial, bool) { return tr, true }

	for _, c := range []struct {
		at   time.Time
		want int
	}{{onNew, 5}, {onOld, 4}} {
		at = c.at
		cfg, err := r.ConfigOf("acme/app")
		if err != nil {
			t.Fatal(err)
		}
		lim, err := r.limits("acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Pace.MaxAgents != c.want || lim.Max != c.want {
			t.Fatalf("at %v: dispatcher %d, next_task %d, want %d", c.at, cfg.Pace.MaxAgents, lim.Max, c.want)
		}
		saved, err := r.SavedConfigOf("acme/app")
		if err != nil || saved.Pace.MaxAgents != 4 {
			t.Fatalf("saved: %d %v", saved.Pace.MaxAgents, err)
		}
	}
	r.Trial = func(string) (learn.Trial, bool) { return learn.Trial{}, false }
	at = onNew
	if cfg, _ := r.ConfigOf("acme/app"); cfg.Pace.MaxAgents != 4 {
		t.Fatalf("no trial: %d", cfg.Pace.MaxAgents)
	}
}
