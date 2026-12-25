package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stats"
)

// A start_empty event carries the rule that made the start and next_task's
// reason, so a merge run's empty last call is counted apart from a new_work
// start that found nothing (#6453).
func TestStartEmptyRecordsTheStartsRule(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	s := &Server{Events: &events.Log{}, Now: func() time.Time { return now }}
	s.Events.UseClaims(savedClaims{})
	s.Launch.Store = newStartsDB(
		launcher.Start{ID: "s-00000000a1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "merge"},
		launcher.Start{ID: "s-00000000b2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work"},
	)
	empty := route.Result{Status: route.Wait, Why: route.PaceReached}
	s.noteStartEmpty(ctx, "acme/app", "octo/builder-a-s-00000000a1", empty)
	s.noteStartEmpty(ctx, "acme/app", "octo/builder-b-s-00000000b2", route.Result{Status: route.Wait, Why: route.PaceReached, Cause: route.CauseOpenLimit})
	var groups []stats.PreventedGroup
	for _, e := range emptyStartEvents(s) {
		groups = append(groups, stats.PreventedGroup{Kind: e.Kind, Detail: e.Detail, Events: 1})
	}
	got := stats.EmptyStartsOf(groups)
	if got.Total != 2 || got.NewWork != 1 || got.Other != 1 || got.TopWhy != route.CauseOpenLimit {
		t.Fatalf("counts %+v from %+v", got, groups)
	}
}

// Without a task router, or when nothing can be read, a run is told to take
// new work (one call is cheaper than work left undone); a new_work start
// always is.
func TestTakeNewWorkForFailsOpen(t *testing.T) {
	t.Parallel()
	s := &Server{}
	for _, rule := range []string{"merge", "new_work", ""} {
		if take, why := s.takeNewWorkFor(context.Background(), launcher.Start{Repo: "acme/app", Rule: rule}, "standard"); !take || why != "" {
			t.Errorf("rule %q: take %v why %q", rule, take, why)
		}
	}
}

// With the open pull request limit reached, or no free task of the run's
// tier, take_new_work is false with the reason; main to fix always counts.
func TestTakeNewWorkOf(t *testing.T) {
	t.Parallel()
	free := route.Queue{Ready: 2, FreeTier: "standard"}
	limit := route.Status{OpenLimit: 3, AgentPulls: 3}
	if take, why := takeNewWorkOf(limit, free, "strong"); take || why != "open_limit" {
		t.Errorf("limit reached: %v %q", take, why)
	}
	if take, why := takeNewWorkOf(route.Status{OpenLimit: 3, AgentPulls: 2}, free, "strong"); !take || why != "" {
		t.Errorf("below the limit: %v %q", take, why)
	}
	if take, why := takeNewWorkOf(route.Status{}, free, "light"); take || why != "no_free_task" {
		t.Errorf("task above the tier: %v %q", take, why)
	}
	limit.MainRed = true
	if take, _ := takeNewWorkOf(limit, route.Queue{}, "light"); !take {
		t.Error("main to fix must be taken")
	}
}
