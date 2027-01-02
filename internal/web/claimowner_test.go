package web

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
)

// The task page and the history name a worker's agent the same way (#1938):
// the login in front of its name, else the maker of the key it claimed with.
func TestAgentShownTaskPageMatchesHistory(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	for _, c := range []struct{ name, agent, program, maker, want string }{
		{"worker with no login", "worker-m1-s-1", "Claude Code", "dana", "Claude Code (dana)"},
		{"login wins over maker", "alice/builder-1", "Claude Code", "dana", "Claude Code (alice)"},
		{"no person known", "worker-m1-s-1", "Claude Code", "", "Claude Code"},
		{"program not known", "worker-m1-s-1", "", "dana", ""},
	} {
		e := events.Event{Kind: events.ClaimGranted, Agent: c.agent, Program: c.program, Maker: c.maker}
		if got := claimShown(e); got != c.want {
			t.Errorf("%s: history %q, want %q", c.name, got, c.want)
		}
		d := liveData{Repo: "acme/app", Working: []working{{
			Lease: lease.Lease{Repo: "acme/app", Agent: c.agent, Task: "#1", Program: c.program, Granted: now, LastSeen: now},
			Maker: c.maker,
		}}}
		want := c.want
		if want == "" {
			want = shownName(c.agent)
		}
		if p := placeTask(d, "#1", 0, now); p.Note != want+" is writing the change" {
			t.Errorf("%s: task page %q, want %q", c.name, p.Note, want)
		}
	}
}
