package store

import (
	"context"
	"maps"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// A role's count is its starts of the last days that came to work, and the
// docs writer's the docs tasks agents took: nothing else, and no other
// repository's.
func TestRoleRuns(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	add := func(id, repo string, role launcher.Role, ago time.Duration, came bool) {
		t.Helper()
		s := launcher.Start{ID: id, Repo: repo, LauncherID: "l-aaaaaaaaaaaa", Role: role, At: now.Add(-ago), Result: launcher.ResultSent}
		if came {
			s.CalledIn = s.At.Add(time.Minute)
		}
		if err := db.AddStart(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	add("s-0000000001", "acme/app", launcher.RolePlanner, time.Hour, true)
	add("s-0000000002", "Acme/App", launcher.RolePlanner, 2*time.Hour, true)
	add("s-0000000003", "acme/app", launcher.RolePlanner, 3*time.Hour, false)
	add("s-0000000004", "acme/app", launcher.RoleQA, 8*24*time.Hour, true)
	add("s-0000000005", "acme/other", launcher.RoleQA, time.Hour, true)
	add("s-0000000006", "acme/app", launcher.RoleBuilder, time.Hour, true)
	for task, ago := range map[string]time.Duration{"mergepace:docs-12": time.Hour, "mergepace:release-notes": time.Hour, "mergepace:docs-9": 9 * 24 * time.Hour, "#7": time.Hour} {
		if _, err := db.pool.Exec(ctx, `INSERT INTO stats_tasks (repo, task, seen, taken, computed_at) VALUES ('acme/app', $1, $2, $2, $2)`, task, now.Add(-ago)); err != nil {
			t.Fatal(err)
		}
	}
	got, err := db.RoleRuns(ctx, "ACME/app", now.AddDate(0, 0, -7))
	if want := map[string]int{"planner": 2, "builder": 1, "docs": 2}; err != nil || !maps.Equal(got, want) {
		t.Fatalf("counts %v, %v; want %v", got, err, want)
	}
	if got, err := db.RoleRuns(ctx, "acme/none", now.AddDate(0, 0, -7)); err != nil || len(got) != 0 {
		t.Fatalf("a repository with none: %v, %v", got, err)
	}
}
