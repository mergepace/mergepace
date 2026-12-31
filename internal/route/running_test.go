package route

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

// A person's own session working by hand (login/person, or login/person-
// and a label, #5719) is listed as hand-guided; any other agent isn't
// (TestHandGuided).
func TestRunningAgentsHandGuided(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	claim := func(agent string) lease.Lease {
		return lease.Lease{Repo: "acme/app", Agent: agent, Task: "#5", Granted: at, Expires: at.Add(time.Hour)}
	}
	for agent, want := range map[string]bool{
		"octo/person":         true,
		"octo/Person":         true,
		"octo/builder-1":      false,
		"octo/person-task-1":  true,
		"octo/person-s-0a0a1": false,
		"person":              false,
	} {
		got := RunningAgents([]lease.Lease{claim(agent)}, nil, at)
		if len(got) != 1 || got[0].HandGuided != want || got[0].Role != RoleBuilder {
			t.Errorf("%s: %+v, want one builder line with hand_guided %v", agent, got, want)
		}
	}
}
