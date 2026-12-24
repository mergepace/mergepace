package web

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
)

// trialLevels is fakeLevels that keeps the repository's open trial, as
// the database does (store.DB.OpenTrial).
type trialLevels struct {
	*fakeLevels
	mu    sync.Mutex
	trial *store.TrialResult
	fail  bool
}

func (l *trialLevels) OpenTrial(context.Context, string) (store.TrialResult, bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.fail {
		return store.TrialResult{}, false, errors.New("the database can't be reached")
	}
	if l.trial == nil {
		return store.TrialResult{}, false, nil
	}
	return *l.trial, true, nil
}

// reviewersTrial is a trial of 2 to 3 reviewers at once whose day 0 is
// dispatchNow's day.
func reviewersTrial() *store.TrialResult {
	return dispatchTrial(config.TrialReviewParallel, "2", "3")
}

// dispatchTrial is a trial of setting from one value to another, with seed 7, whose
// day 0 is dispatchNow's day.
func dispatchTrial(setting, from, to string) *store.TrialResult {
	first := dispatchNow.Truncate(24 * time.Hour)
	return &store.TrialResult{Trial: learn.Trial{ID: 1, Repo: "acme/app", State: "trying", Setting: setting,
		Old: json.RawMessage(from), New: json.RawMessage(to), Seed: 7, Started: first.Add(-time.Hour), Ends: first.Add(learn.TrialDays * 24 * time.Hour)}}
}

// A trial's value is laid over the saved "Reviewers at once" on its new
// days only, and the saved value is used on its old days, after its end, or
// when the trial can't be read (#553).
func TestRepoFactsReviewersTrial(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	tl := &trialLevels{fakeLevels: &fakeLevels{version: 1}, trial: reviewersTrial()}
	h.app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return tl })
	h.app.Settings = &settings.Store{Base: h.app.Config}
	st := settings.From("acme/app", h.app.Settings.Base)
	st.ReviewParallel, st.UpdatedAt = 2, dispatchNow
	if err := h.app.Settings.Set(st); err != nil {
		t.Fatal(err)
	}
	first := dispatchNow.Truncate(24 * time.Hour)
	newDay, oldDay := -1, -1
	for n := 0; n < learn.TrialDays && (newDay < 0 || oldDay < 0); n++ {
		if learn.DaySide(7, n) == learn.SideNew {
			newDay = max(newDay, n)
		} else {
			oldDay = max(oldDay, n)
		}
	}
	var now time.Time
	var mu sync.Mutex
	h.app.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	at := func(n int) {
		mu.Lock()
		now = first.Add(time.Duration(n)*24*time.Hour + 3*time.Hour)
		mu.Unlock()
	}
	at(newDay)
	if f := h.facts(t); f.ReviewParallel != 3 {
		t.Fatalf("new day: %d reviewers, want the trial's 3", f.ReviewParallel)
	}
	at(oldDay)
	if f := h.facts(t); f.ReviewParallel != 2 {
		t.Fatalf("old day: %d reviewers, want the saved 2", f.ReviewParallel)
	}
	at(learn.TrialDays)
	if f := h.facts(t); f.ReviewParallel != 2 {
		t.Fatalf("after the end: %d reviewers, want the saved 2", f.ReviewParallel)
	}
	at(newDay)
	tl.mu.Lock()
	tl.fail = true
	tl.mu.Unlock()
	if f := h.facts(t); f.ReviewParallel != 2 {
		t.Fatalf("unreadable trial: %d reviewers, want the saved 2", f.ReviewParallel)
	}
}

func TestReviewersInForce(t *testing.T) {
	t.Parallel()
	first := dispatchNow.Truncate(24 * time.Hour)
	n := 0
	for learn.DaySide(7, n) != learn.SideNew {
		n++
	}
	onNew := first.Add(time.Duration(n)*24*time.Hour + time.Hour)
	ctx := context.Background()
	if v := reviewersInForce(ctx, nil, "acme/app", 2, onNew); v != 2 {
		t.Fatalf("no database: %d", v)
	}
	if v := reviewersInForce(ctx, &fakeLevels{}, "acme/app", 2, onNew); v != 2 {
		t.Fatalf("a store without trials: %d", v)
	}
	tl := &trialLevels{fakeLevels: &fakeLevels{}}
	if v := reviewersInForce(ctx, tl, "acme/app", 2, onNew); v != 2 {
		t.Fatalf("no trial: %d", v)
	}
	tl.trial = reviewersTrial()
	if v := reviewersInForce(ctx, keptChains{LevelsStore: tl}, "acme/app", 2, onNew); v != runner.Value(tl.trial.Trial, config.TrialReviewParallel, 2, onNew) || v != 3 {
		t.Fatalf("trial behind kept chains: %d", v)
	}
	tl.trial.State = "watching"
	if v := reviewersInForce(ctx, tl, "acme/app", 2, onNew); v != 2 {
		t.Fatalf("watching: %d", v)
	}
}

// A trial of the most agents at once is laid over the settings the
// dispatcher and next_task both read (route.Router.Trial), on its days
// only; a look again's lower value on its old days takes the fewest down
// with it (#556).
func TestRepoFactsAgentsTrial(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	first := dispatchNow.Truncate(24 * time.Hour)
	tr := dispatchTrial(config.TrialAgents, "8", "9")
	tl := &trialLevels{fakeLevels: &fakeLevels{version: 1}, trial: tr}
	h.app.UseLevels(func(context.Context) bool { return false }, func() LevelsStore { return tl })
	newDay, oldDay := -1, -1
	for n := 0; n < learn.TrialDays && (newDay < 0 || oldDay < 0); n++ {
		if learn.DaySide(7, n) == learn.SideNew {
			newDay = max(newDay, n)
		} else {
			oldDay = max(oldDay, n)
		}
	}
	var now time.Time
	var mu sync.Mutex
	clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	h.app.Now, h.app.Router.Now = clock, clock
	at := func(n int) {
		mu.Lock()
		now = first.Add(time.Duration(n)*24*time.Hour + 3*time.Hour)
		mu.Unlock()
	}
	cfg, err := h.app.Router.SavedConfigOf("acme/app")
	if err != nil || cfg.Pace.MaxAgents != 8 {
		t.Fatalf("saved most agents %d (%v): the test needs 8", cfg.Pace.MaxAgents, err)
	}
	for _, c := range []struct {
		day, want int
	}{{newDay, 9}, {oldDay, 8}, {learn.TrialDays, 8}} {
		at(c.day)
		f := h.facts(t)
		inForce, err := h.app.Router.ConfigOf("acme/app")
		if err != nil {
			t.Fatal(err)
		}
		if f.MaxAgents != c.want || inForce.Pace.MaxAgents != c.want {
			t.Fatalf("day %d: dispatcher %d, next_task %d, want %d", c.day, f.MaxAgents, inForce.Pace.MaxAgents, c.want)
		}
	}

	// A look again at 8 kept over 2, on an old day: 2 at most, and the
	// fewest never above it.
	tl.mu.Lock()
	tl.trial = &store.TrialResult{Trial: tr.Trial}
	tl.trial.Source, tl.trial.Old, tl.trial.New = runner.SourceLookAgain, json.RawMessage("2"), json.RawMessage("8")
	tl.mu.Unlock()
	at(oldDay)
	if f := h.facts(t); f.MaxAgents != 2 || f.MinAgents > f.MaxAgents {
		t.Fatalf("look again, old day: fewest %d, most %d", f.MinAgents, f.MaxAgents)
	}
}
