package pauseall

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestWalkSortsAndBounds(t *testing.T) {
	t.Parallel()
	repos := []string{"a/1", "a/2", "a/3", "a/4", "a/5", "a/6", "a/7", "a/8"}
	var now, most atomic.Int32
	out := Walk(context.Background(), repos, 2, func(_ context.Context, repo string) (bool, error) {
		n := now.Add(1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		defer now.Add(-1)
		switch repo {
		case "a/2":
			return false, nil
		case "a/5":
			return false, errors.New("Only admins can.")
		case "a/7":
			panic("boom")
		}
		return true, nil
	})
	if got := most.Load(); got > 2 {
		t.Fatalf("%d at once, want at most 2", got)
	}
	if len(out.Changed) != 5 || len(out.Already) != 1 || out.Already[0] != "a/2" {
		t.Fatalf("outcome = %+v", out)
	}
	if len(out.Failed) != 2 || out.Failed[0] != "a/5" || out.Reasons["a/5"] != "Only admins can." || out.Failed[1] != "a/7" || out.Reasons["a/7"] == "" {
		t.Fatalf("failed = %+v", out)
	}
}

func TestWalkCancelledFailsTheRest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	out := Walk(ctx, []string{"a/1", "a/2"}, 0, func(context.Context, string) (bool, error) { return true, nil })
	if len(out.Failed) != 2 || len(out.Changed) != 0 {
		t.Fatalf("outcome = %+v", out)
	}
}

func TestGroupIsTheLatestPressOfOnePerson(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	marks := []Mark{
		{"a/1", "ana", t0}, {"a/2", "ana", t0.Add(time.Hour)}, {"a/3", "ana", t0.Add(time.Hour)},
		{"a/4", "bob", t0.Add(2 * time.Hour)}, {"a/5", "ana", t0.Add(time.Hour + time.Second)},
	}
	if got := Group(marks[:4], "ana"); len(got) != 2 || got[0] != "a/2" || got[1] != "a/3" {
		t.Fatalf("Group = %v, want a/2 and a/3 (not bob's, not the earlier one)", got)
	}
	if got := Group(marks, "ana"); len(got) != 1 || got[0] != "a/5" {
		t.Fatalf("Group = %v, want the latest only", got)
	}
	if Group(marks, "eve") != nil {
		t.Fatal("someone who paused nothing has no group")
	}
	if got := Stamp(t0.Add(1500 * time.Millisecond)); !got.Equal(t0.Add(time.Second)) {
		t.Fatalf("Stamp = %v", got)
	}
}
