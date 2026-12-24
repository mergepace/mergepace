package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// A task Mergepace writes for a planner start is saved before it is
// written (#625): only a planner start of that repository can have one,
// a retry finds the row saved first, the same title with other text is
// refused and names the row, at most 5 per start, and the ref and a new
// hash are saved only as the design says.
func TestPlannerTasks(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	start := func(id string, role launcher.Role) {
		t.Helper()
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "Acme/App", LauncherID: "l-1", Role: role, Rule: "new_work", At: t0, Result: launcher.ResultPending}); err != nil {
			t.Fatal(err)
		}
	}
	start("s-00000000a1", launcher.RolePlanner)
	start("s-00000000b2", launcher.RoleBuilder)

	// Not a planner's start, or not this repository's: refused.
	for _, c := range []struct{ repo, start string }{{"acme/app", "s-00000000b2"}, {"acme/other", "s-00000000a1"}, {"acme/app", "s-00000000ff"}} {
		if _, err := db.SavePlannerTask(ctx, c.repo, c.start, "A task", "k1", t0); !errors.Is(err, ErrNotPlannerStart) {
			t.Fatalf("%v: got %v, want ErrNotPlannerStart", c, err)
		}
	}
	got, err := db.SavePlannerTask(ctx, "acme/APP", "s-00000000a1", "A task", "k1", t0)
	if err != nil {
		t.Fatal(err)
	}
	if got.Role != "planner" || got.Ref != "" || got.Key != "k1" || got.Repo != "acme/app" {
		t.Fatalf("saved: %+v", got)
	}
	// A retry finds it; the same title with other text is refused with it.
	if again, err := db.SavePlannerTask(ctx, "acme/app", "s-00000000a1", "A task", "k1", t0.Add(time.Minute)); err != nil || !again.SavedAt.Equal(t0) {
		t.Fatalf("retry: %+v %v", again, err)
	}
	if other, err := db.SavePlannerTask(ctx, "acme/app", "s-00000000a1", "A task", "k2", t0); !errors.Is(err, ErrPlannerTitleTaken) || other.Title != "A task" || other.Key != "k1" {
		t.Fatalf("other text: %+v %v", other, err)
	}
	// At most 5 per start.
	for i := 2; i <= PlannerTasksPerStart; i++ {
		if _, err := db.SavePlannerTask(ctx, "acme/app", "s-00000000a1", fmt.Sprintf("Task %d", i), "k", t0); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.SavePlannerTask(ctx, "acme/app", "s-00000000a1", "One more", "k", t0); !errors.Is(err, ErrPlannerTaskLimit) {
		t.Fatalf("past the limit: %v", err)
	}

	// Nothing is read for a ref until it is written.
	if rows, err := db.PlannerTasks(ctx, "acme/app", []string{"#7"}); err != nil || len(rows) != 0 {
		t.Fatalf("before the ref: %v %v", rows, err)
	}
	if err := db.SetPlannerTaskRef(ctx, "acme/app", "s-00000000a1", "A task", "#7", t0); err != nil {
		t.Fatal(err)
	}
	if err := db.SetPlannerTaskRef(ctx, "acme/app", "s-00000000a1", "A task", "#7", t0); err != nil {
		t.Fatalf("the same ref again: %v", err)
	}
	if err := db.SetPlannerTaskRef(ctx, "acme/app", "s-00000000a1", "A task", "#8", t0); !errors.Is(err, ErrPlannerTaskNoRow) {
		t.Fatalf("another ref: %v", err)
	}
	if err := db.SetPlannerTaskRef(ctx, "acme/app", "s-00000000a1", "No such task", "#9", t0); !errors.Is(err, ErrPlannerTaskNoRow) {
		t.Fatalf("no row: %v", err)
	}
	if err := db.SetPlannerTaskRef(ctx, "acme/app", "s-00000000a1", "Task 2", "#7", t0); err == nil {
		t.Fatal("a ref another row has was saved")
	}
	rows, err := db.PlannerTasks(ctx, "ACME/app", []string{"#7", "#8"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows["#7"].Start != "s-00000000a1" || rows["#7"].Key != "k1" {
		t.Fatalf("read: %+v", rows)
	}
	if rows, err := db.PlannerTasks(ctx, "acme/other", []string{"#7"}); err != nil || len(rows) != 0 {
		t.Fatalf("another repository's: %v %v", rows, err)
	}

	// Mergepace's own edit saves the new hash first, only over the hash it
	// had.
	if ok, err := db.EditPlannerTaskText(ctx, "acme/app", "#7", "k-other", "k3", t0); err != nil || ok {
		t.Fatalf("an edit over another hash: %v %v", ok, err)
	}
	if ok, err := db.EditPlannerTaskText(ctx, "acme/app", "#7", "k1", "k3", t0.Add(time.Hour)); err != nil || !ok {
		t.Fatalf("edit: %v %v", ok, err)
	}
	if rows, _ := db.PlannerTasks(ctx, "acme/app", []string{"#7"}); rows["#7"].Key != "k3" || !rows["#7"].ChangedAt.Equal(t0.Add(time.Hour)) {
		t.Fatalf("after the edit: %+v", rows["#7"])
	}
}
