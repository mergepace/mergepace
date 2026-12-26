package web

import (
	"testing"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/levels"
)

// The server's file is a level with tasks.planner_tasks, and its lock:
// section's tasks.planner_tasks locks it (#965): before, the level had no
// value for it, so the lock did nothing.
func TestServerLevelHasPlannerTasksAndItsLock(t *testing.T) {
	t.Parallel()
	c := config.Default()
	c.Tasks.PlannerTasks = config.PlannerTasksGitHub
	c.Lock.Modes = map[string]string{"tasks.planner_tasks": config.LockLocked}
	e := serverLevelOf(c).Settings[levels.PlannerTasks]
	if e.Value != config.PlannerTasksGitHub || e.Lock != levels.Locked {
		t.Errorf("planner tasks = %+v, want github, locked", e)
	}
	c.Tasks.PlannerTasks = ""
	if e := serverLevelOf(c).Settings[levels.PlannerTasks]; e.Value != config.PlannerTasksPlanner {
		t.Errorf("planner tasks not set = %+v, want planner", e)
	}
	if err := serverLevelOf(c).Validate(); err != nil {
		t.Errorf("server level: %v", err)
	}
}

// The server's file is a level with must_read.not_received (#1226):
// send_back when left out, its own value when set, and block_merge for one
// Mergepace can't read.
func TestServerLevelHasMustReadNotReceived(t *testing.T) {
	t.Parallel()
	c := config.Default()
	for _, tc := range []struct{ in, want string }{{"", "send_back"}, {"warn", "warn"}, {"garbled", "block_merge"}} {
		c.MustRead.NotReceived = tc.in
		if e := serverLevelOf(c).Settings[levels.MustReadNotReceived]; e.Value != tc.want {
			t.Errorf("%q: %+v, want %s", tc.in, e, tc.want)
		}
	}
	c.MustRead.NotReceived = ""
	if err := serverLevelOf(c).Validate(); err != nil {
		t.Errorf("server level: %v", err)
	}
}
