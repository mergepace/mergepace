package dispatch

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// cutStore answers RecentStarts as the database does: the newest
// launcher.MaxStartsRead only.
type cutStore struct {
	Store
	h *harness
}

func (c cutStore) RecentStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error) {
	all, err := c.Store.RecentStarts(ctx, repo, since)
	if len(all) > launcher.MaxStartsRead {
		all = all[:launcher.MaxStartsRead] // the test adds them newest first
	}
	return all, err
}

type countingStore struct{ cutStore }

func (c countingStore) CountStarts(ctx context.Context, repo string, since time.Time, waiting []string) (int, error) {
	all, err := c.Store.RecentStarts(ctx, repo, since)
	wait := map[string]bool{}
	for _, id := range waiting {
		wait[id] = true
	}
	n, _, _ := UsedToday(ctx, nil, repo, since, all[:min(len(all), launcher.MaxStartsRead-1)], wait)
	return n + max(len(all)-(launcher.MaxStartsRead-1), 0), err
}

// A daily limit above 1,000 holds once the day's starts pass 1,000: the
// list of starts is cut at 1,000, so they are counted in the database.
func TestRunBudgetAboveOneThousandStarts(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	for i := 0; i < 1500; i++ {
		h.addStart(fmt.Sprintf("s-%010x", i), "l-builder00001", launcher.RoleBuilder, time.Duration(i)*time.Second+30*time.Minute, launcher.ResultSent)
	}
	h.freeTask()
	h.facts.DailyStarts = 5000
	h.runner.Store = countingStore{cutStore{Store: h.store, h: h}}
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts with 1,500 of 5,000 used, want 1\n%s", n, h.logs.String())
	}
	// 5,000 used: nothing starts, whatever the cut list shows.
	for i := 1500; i < 5000; i++ {
		h.addStart(fmt.Sprintf("s-%010x", i), "l-builder00001", launcher.RoleBuilder, time.Duration(i)*time.Second+30*time.Minute, launcher.ResultSent)
	}
	h.clock.Add(time.Minute)
	h.run()
	if n := len(h.kind.Calls()); n != 1 {
		t.Fatalf("%d starts with 5,000 of 5,000 used, want still 1", n)
	}
}

// With a cut list and no way to count past it, nothing starts (fail closed).
func TestRunBudgetCutListWithoutCounterStartsNothing(t *testing.T) {
	h := newHarness(t)
	h.addLauncher("l-builder00001", "acme/app", launcher.RoleBuilder)
	for i := 0; i < 1200; i++ {
		h.addStart(fmt.Sprintf("s-%010x", i), "l-builder00001", launcher.RoleBuilder, time.Duration(i)*time.Second+30*time.Minute, launcher.ResultSent)
	}
	h.freeTask()
	h.facts.DailyStarts = 5000
	h.runner.Store = cutStore{Store: h.store, h: h}
	if err := h.runner.Run(context.Background(), "acme/app"); err == nil {
		t.Fatal("no error")
	}
	if n := len(h.kind.Calls()); n != 0 {
		t.Fatalf("%d starts without a count", n)
	}
}

func TestUsedTodayWholeListNeedsNoCounter(t *testing.T) {
	t.Parallel()
	now := time.Unix(1e6, 0)
	starts := []launcher.Start{{At: now}, {At: now, Rule: RuleTest}, {At: now, LauncherID: "w", Result: launcher.ResultFailed}}
	n, times, err := UsedToday(context.Background(), nil, "a/b", now.Add(-time.Hour), starts, map[string]bool{"w": true})
	if err != nil || n != 1 || len(times) != 1 {
		t.Fatalf("%d %v %v", n, times, err)
	}
}

type failCounter struct{}

func (failCounter) CountStarts(context.Context, string, time.Time, []string) (int, error) {
	return 0, errors.New("down")
}

func TestUsedTodayCutListFailsClosed(t *testing.T) {
	t.Parallel()
	cut := make([]launcher.Start, launcher.MaxStartsRead)
	if _, _, err := UsedToday(context.Background(), nil, "a/b", time.Time{}, cut, nil); err == nil {
		t.Fatal("no counter, no error")
	}
	if _, _, err := UsedToday(context.Background(), failCounter{}, "a/b", time.Time{}, cut, nil); err == nil {
		t.Fatal("failed count, no error")
	}
}
