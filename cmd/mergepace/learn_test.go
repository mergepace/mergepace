package main

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/learn/runner"
	"github.com/mergepace/mergepace/internal/store"
)

// learnFacts is a runner.Source of fixed facts whose new days' reviews
// wait 30% less.
type learnFacts struct {
	mu    sync.Mutex
	seed  uint64
	first time.Time
	saved []int
}

func (*learnFacts) Facts(context.Context, string, runner.Target, time.Time) (runner.Facts, error) {
	return runner.Facts{Apply: config.SuggestionsTry, Offered: true, Range: config.TrialRange{Fewest: 1, Most: 4}, RangeOK: true, Saved: 2}, nil
}

func (*learnFacts) Problems(context.Context, string, time.Time) ([]runner.Problem, error) {
	return []runner.Problem{{Target: runner.Target{Setting: config.TrialReviewParallel}, Source: runner.SourceReviewerWait, Waited: time.Hour}}, nil
}

func (f *learnFacts) Days(_ context.Context, _ string, from, to time.Time) ([]runner.Day, error) {
	var out []runner.Day
	for at := from; !at.After(to); at = at.Add(24 * time.Hour) {
		n := int(at.Sub(f.first) / (24 * time.Hour))
		wait := int64(3000 + 300*(n/2))
		if learn.DaySide(f.seed, n) == learn.SideNew {
			wait = wait * 7 / 10
		}
		out = append(out, runner.Day{Day: at, Waits: 5, WaitSeconds: 5 * wait, Merged: 3, Reviewed: 3})
	}
	return out, nil
}

func (f *learnFacts) SaveKept(_ context.Context, _ string, _ runner.Target, v int, _ string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.saved = append(f.saved, v)
	return nil
}

// #553: on the database, two server copies running the trial job at once
// start one trial; a restart (a new runner) carries on with the same
// trial and days; and the runner's states are the store's.
func TestLearningRunnerOnTheDatabase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 23, 15, 0, 0, 0, time.UTC)
	p, _, _ := newPersister(t, freshDB(t))
	conn := func() *store.DB { return p.db }
	src := &learnFacts{seed: 5, first: now.Truncate(24 * time.Hour).Add(24 * time.Hour)}
	copies := []*runner.Runner{
		{Store: learnTrials(conn), Source: src, Seed: func() uint64 { return 5 }},
		{Store: learnTrials(conn), Source: src, Seed: func() uint64 { return 5 }},
	}
	var wg sync.WaitGroup
	for _, r := range copies {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := r.Run(ctx, "acme/app", now); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	list, err := p.db.TrialResults(ctx, "acme/app", 10)
	if err != nil || len(list) != 1 || list[0].State != store.TrialTrying {
		t.Fatalf("two copies: %v %+v", err, list)
	}
	tr := list[0].Trial

	restarted := &runner.Runner{Store: learnTrials(conn), Source: src, Seed: func() uint64 { return 99 }}
	for _, at := range []time.Time{now.Add(5 * 24 * time.Hour), tr.Ends, tr.Ends.Add(runner.WatchFor)} {
		if _, err := restarted.Run(ctx, "acme/app", at); err != nil {
			t.Fatal(err)
		}
	}
	list, err = p.db.TrialResults(ctx, "acme/app", 10)
	if err != nil || len(list) != 1 || list[0].State != store.TrialKept || list[0].Seed != 5 || !list[0].Ends.Equal(tr.Ends) {
		t.Fatalf("after a restart: %v %+v", err, list)
	}
	if len(src.saved) != 1 || src.saved[0] != 3 {
		t.Fatalf("kept value saved %v, want [3]", src.saved)
	}
}
