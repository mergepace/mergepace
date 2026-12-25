package web

import (
	"testing"
)

// Every limit is in one of the named groups, not under "Other".
func TestEveryLimitHasAGroup(t *testing.T) {
	t.Parallel()
	v := &limitsView{}
	for _, defs := range [][]limitDef{limitDefs, limitFormDefs} {
		for _, d := range defs {
			v.Rows = append(v.Rows, limitRow{Key: d.Key, Name: d.Name})
		}
	}
	n := 0
	for _, g := range v.Groups() {
		n += len(g.Rows)
		if g.ID == "other" {
			t.Errorf("no group names %v: add them to internal/limitgroups", g.Keys)
		}
	}
	if n != len(limitDefs)+len(limitFormDefs) {
		t.Errorf("%d limits in the groups, want %d", n, len(limitDefs)+len(limitFormDefs))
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
