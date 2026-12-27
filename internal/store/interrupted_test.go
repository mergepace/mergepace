package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
)

// An interrupted task is kept per repository and task (any case) with the
// start, the account, why and when its work was last saved, read the same
// by any copy (so a restart sees it), counted in a row while its head stays
// the same, ended only when saved at or before the end, and bounded by age
// and count on each save (#1467).
func TestInterruptedTasks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 27, 6, 0, 0, 0, time.UTC)
	keep := 24 * time.Hour
	read := func() []interrupted.Stop {
		t.Helper()
		got, err := db.InterruptedTasks(ctx, "acme/app", 10)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	for _, bad := range []interrupted.Stop{{At: t0}, {Task: "#1"}} {
		if _, err := db.SaveInterrupted(ctx, "acme/app", bad, keep, 10); err == nil {
			t.Fatalf("saved %+v", bad)
		}
	}
	save := func(s interrupted.Stop) interrupted.Stop {
		t.Helper()
		got, err := db.SaveInterrupted(ctx, "Acme/App", s, keep, 10)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	first := interrupted.Stop{Task: "#7", Start: "s-1", Account: "octo", Agent: "octo/builder-s-1", Why: interrupted.WhyQuiet,
		Head: "abc", SavedAt: t0.Add(-5 * time.Minute), Paths: []string{"a.go", "b.go"}, At: t0}
	if got := save(first); got.InARow != 1 {
		t.Fatalf("first stop: %d in a row; want 1", got.InARow)
	}
	got := read()
	want := first
	want.InARow = 1
	if len(got) != 1 || got[0].Task != "#7" || got[0].Start != "s-1" || got[0].Account != "octo" || got[0].Agent != want.Agent ||
		got[0].Why != want.Why || got[0].Head != "abc" || !got[0].SavedAt.Equal(want.SavedAt) || !got[0].At.Equal(t0) ||
		!slices.Equal(got[0].Paths, want.Paths) || got[0].InARow != 1 {
		t.Fatalf("read %+v; want %+v", got, want)
	}
	// Nothing new pushed: the count goes on; a new head starts it over.
	if s := save(interrupted.Stop{Task: "#7", Head: "abc", At: t0.Add(time.Minute)}); s.InARow != 2 {
		t.Fatalf("same head: %d in a row; want 2", s.InARow)
	}
	if s := save(interrupted.Stop{Task: "#7", Head: "abc", At: t0.Add(2 * time.Minute)}); s.InARow != 3 || !s.SetAside() {
		t.Fatalf("same head again: %d in a row; want 3 (set aside)", s.InARow)
	}
	if s := save(interrupted.Stop{Task: "#7", Head: "def", At: t0.Add(3 * time.Minute)}); s.InARow != 1 {
		t.Fatalf("new head: %d in a row; want 1", s.InARow)
	}
	// No work saved: read back as the zero time.
	if got := read(); len(got) != 1 || !got[0].SavedAt.IsZero() || got[0].Paths == nil {
		t.Fatalf("read %+v; want no saved time and no files", got)
	}
	// Ended only through its own time.
	if err := db.EndInterrupted(ctx, "acme/APP", "#7", t0); err != nil {
		t.Fatal(err)
	}
	if len(read()) != 1 {
		t.Fatal("ended a stop saved after through")
	}
	if err := db.EndInterrupted(ctx, "acme/app", "#7", t0.Add(3*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if len(read()) != 0 {
		t.Fatal("the stop is still kept after its end")
	}
	// Bounded by count and by age on each save.
	for i, task := range []string{"#1", "#2", "#3"} {
		if _, err := db.SaveInterrupted(ctx, "acme/app", interrupted.Stop{Task: task, At: t0.Add(time.Duration(i) * time.Minute)}, keep, 2); err != nil {
			t.Fatal(err)
		}
	}
	if got := read(); len(got) != 2 || got[0].Task != "#3" || got[1].Task != "#2" {
		t.Fatalf("read %+v; want #3, #2", got)
	}
	save(interrupted.Stop{Task: "#4", At: t0.Add(keep + time.Hour)})
	if got := read(); len(got) != 1 || got[0].Task != "#4" {
		t.Fatalf("read %+v; want only #4", got)
	}
}
