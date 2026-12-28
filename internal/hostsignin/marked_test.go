package hostsignin

import "testing"

type dbSessions struct{ Sessions }

func (dbSessions) CanSignOutEverywhere() bool { return true }

func TestMarkedButtons(t *testing.T) {
	t.Parallel()
	h := &Handler{Sessions: dbSessions{}, Hosts: []Host{{ID: "a", Title: "A"}, {ID: "b", Title: "B", Early: true}}}
	got := h.MarkedButtons("", func(id string) bool { return id == "a" })
	if len(got) != 2 || got[0].NoRepos || !got[1].NoRepos || got[1].Title != "B" || got[0].Early || !got[1].Early {
		t.Errorf("got %+v, want only B marked, for both", got)
	}
	var none *Handler
	if got := none.MarkedButtons("", func(string) bool { return true }); len(got) != 0 {
		t.Errorf("a nil handler gave %v", got)
	}
}
