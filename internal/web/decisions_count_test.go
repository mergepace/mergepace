package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/decisions"
	"github.com/mergepace/mergepace/internal/workspaces"
)

// countingWSDecisions is wsDecisionsFake that also counts standing
// decisions, as store.DB does.
type countingWSDecisions struct{ *wsDecisionsFake }

func (f countingWSDecisions) CountWorkspaceDecisions(_ context.Context, ws string) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, d := range f.rows {
		if d.Workspace == ws && d.Struck == nil {
			n++
		}
	}
	return n, nil
}

// #1727: more struck decisions than the list limit, newer than the standing
// ones, must not hide the standing ones from the Decisions row's count.
func TestWorkspaceDecisionsCountPastStruck(t *testing.T) {
	t.Parallel()
	const ws = "0192f0a0-0000-7000-8000-0000000000c1"
	f := newWSDecisionsFake()
	for i := range 2 {
		d, _ := decisions.NewForWorkspace(ws, "Standing "+string(rune('a'+i)), "octo", time.Date(2026, 12, 1, 1, i, 0, 0, time.UTC))
		if _, err := f.SaveDecision(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	for i := range wsDecisionsShown + 5 {
		d, _ := decisions.NewForWorkspace(ws, "Struck", "octo", time.Date(2026, 12, 2, 0, 0, i, 0, time.UTC))
		d, err := f.SaveDecision(context.Background(), d)
		if err != nil {
			t.Fatal(err)
		}
		if ok, _ := f.StrikeWorkspaceDecision(context.Background(), ws, d.ID, "octo", time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)); !ok {
			t.Fatal("not struck")
		}
	}
	v := &levelPage{}
	v.at.mo = &levelWorkspace{org: workspaces.Workspace{ID: ws}}

	s := &Server{}
	s.Launch.Store = countingWSDecisions{f}
	if got := workspaceDecisionsCount(context.Background(), s, v); got != "2 decisions" {
		t.Fatalf("count = %q, want 2 decisions", got)
	}
	// Nothing standing at all reads "None yet".
	s.Launch.Store = countingWSDecisions{newWSDecisionsFake()}
	if got := workspaceDecisionsCount(context.Background(), s, v); got != "None yet" {
		t.Fatalf("count = %q, want None yet", got)
	}
}
