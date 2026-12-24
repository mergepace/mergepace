package store

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/stats"
)

// FirstCheckCounts counts a task by its first task_seen only, in the period
// of that first one, for the one repository; "unknown" and no result are
// not counted.
func TestFirstCheckCounts(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	from, to := statsNow.Add(-48*time.Hour), statsNow
	add := func(at time.Time, repo, task, detail string) {
		t.Helper()
		if _, err := db.pool.Exec(ctx, `INSERT INTO events (at, repo, kind, agent, task, pr, detail) VALUES ($1, $2, $3, '', $4, 0, $5)`,
			at, repo, events.TaskSeen, task, detail); err != nil {
			t.Fatal(err)
		}
	}
	in := statsNow.Add(-time.Hour)
	add(in, "acme/app", "#1", "passed")
	add(in.Add(time.Minute), "Acme/App", "#1", "failed") // a later one never changes the first
	add(in, "acme/app", "#2", "failed")
	add(in, "acme/app", "#3", "passed")
	add(in, "acme/app", "#4", "unknown") // not counted
	add(in, "acme/app", "#5", "")        // no saved result: not counted
	add(in, "acme/other", "#6", "passed")
	add(from.Add(-time.Hour), "acme/app", "#7", "passed") // first seen before the period
	add(in, "acme/app", "#7", "failed")
	add(to, "acme/app", "#8", "passed") // at its end: not in it

	got, err := db.FirstCheckCounts(ctx, "acme/APP", from, to)
	if err != nil {
		t.Fatal(err)
	}
	if want := (stats.FirstChecks{Passed: 2, Failed: 1}); got != want {
		t.Fatalf("counts = %+v, want %+v", got, want)
	}
	for _, p := range [][2]time.Time{{{}, to}, {from, {}}, {to, from}} {
		if _, err := db.FirstCheckCounts(ctx, "acme/app", p[0], p[1]); err == nil {
			t.Errorf("period %v to %v was counted", p[0], p[1])
		}
	}
}
