package web

import (
	"testing"
)

// A limit in no group would be nowhere on Team, and one in two would save
// twice.
func TestEveryLimitHasAGroup(t *testing.T) {
	t.Parallel()
	in := map[string]int{}
	for _, g := range limitGroups {
		for _, k := range g.keys {
			in[k]++
		}
	}
	for _, defs := range [][]limitDef{limitDefs, limitFormDefs} {
		for _, d := range defs {
			if in[d.Key] != 1 {
				t.Errorf("%s (%s) is in %d groups, want 1", d.Name, d.Key, in[d.Key])
			}
			delete(in, d.Key)
		}
	}
	for k := range in {
		t.Errorf("a group names %s, which is no limit", k)
	}
}

// An agent's card says what it works on, and how much at once.
func TestAgentCardNote(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		row  agentRow
		want string
	}{
		{agentRow{Status: statusWaiting}, statusWaiting},
		{agentRow{Status: statusWorking}, statusWorking},
		{agentRow{Status: statusWorking, Runs: 1, Now: "#12, 20 min in"}, "Working on #12, 20 min in"},
		{agentRow{Status: statusWorking, Runs: 1, Now: "on #12, 20 min in"}, "Working on #12, 20 min in"},
		{agentRow{Status: statusWorking, Runs: 1, Now: "reviewing #9, 3 min in"}, "Reviewing #9, 3 min in"},
		{agentRow{Status: statusWorking, Runs: 3, Now: "#12, 20 min in"}, "Working on 3 at once: #12, 20 min in, and 2 more"},
	} {
		if got := agentCardNote(c.row); got != c.want {
			t.Errorf("%+v: %q, want %q", c.row, got, c.want)
		}
	}
}
