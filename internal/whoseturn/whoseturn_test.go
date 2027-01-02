package whoseturn

import (
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/stats"
)

func TestDecide(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		f     Facts
		who   Who
		needs bool
		in    string
	}{
		{"green, names no task", Facts{Phase: stats.PhaseReady, Unclaimed: true, ByAgent: true}, Person, true, "names no task that an agent took"},
		{"green, people merge", Facts{Phase: stats.PhaseReady, YouMerge: true}, Person, true, "People merge here"},
		{"green, claimed", Facts{Phase: stats.PhaseReady, ByAgent: true}, Mergepace, false, ""},
		{"changes asked, agent coming", Facts{Phase: stats.PhaseChangesAsked, ByAgent: true, AgentComing: true}, Agent, false, ""},
		{"changes asked, none coming", Facts{Phase: stats.PhaseChangesAsked, Asked: "rename it."}, Author, true, "Yours: the reviewer asks you to rename it."},
		{"changes asked, none coming, unknown ask", Facts{Phase: stats.PhaseChangesAsked}, Author, true, "Yours: the reviewer asks for changes"},
		{"tests fail, none coming", Facts{Phase: stats.PhaseTestsFailed}, Author, true, "no agent is coming"},
		{"tests fail, agent coming", Facts{Phase: stats.PhaseTestsFailed, AgentComing: true}, Agent, false, ""},
		{"draft", Facts{Phase: stats.PhaseDraft}, Nobody, false, ""},
		{"waits for people", Facts{Phase: stats.PhaseReviewPeople}, Person, true, ""},
	} {
		got := Decide(c.f)
		if got.Who != c.who || got.NeedsYou != c.needs || !strings.Contains(got.Words, c.in) {
			t.Errorf("%s: got %+v, want %s needs=%v words containing %q", c.name, got, c.who, c.needs, c.in)
		}
	}
}

func TestUnclaimedIsNeverNextToMerge(t *testing.T) {
	t.Parallel()
	got := Decide(Facts{Phase: stats.PhaseReady, Unclaimed: true})
	if got := Decide(Facts{Phase: stats.PhaseReady, Unclaimed: true, Host: "Forge"}); got.Action != "Merge it on Forge" {
		t.Fatalf("host: %+v", got)
	}
	if got.Short != UnclaimedShort || got.Action != "Merge it on the code host" || strings.Contains(got.Words+got.Short, "Next to merge") {
		t.Fatalf("unclaimed: %+v", got)
	}
}

func TestDecideGaveUp(t *testing.T) {
	t.Parallel()
	g := &GaveUp{Title: "#7"}
	got := Decide(Facts{Phase: stats.PhaseTestsFailed, ByAgent: true, GaveUp: g})
	if !strings.Contains(got.Words, "#7 can't merge yet.") || !strings.Contains(got.Words, NobodyOnIt) || got.Action != SeeFailingAction {
		t.Errorf("agent's change: %+v", got)
	}
	if got := Decide(Facts{Phase: stats.PhaseTestsFailed, ByAgent: true, AgentComing: true, GaveUp: g}); got.Who != Agent {
		t.Errorf("an agent is coming, yet %+v", got)
	}
	if got := Decide(Facts{Phase: stats.PhaseTestsFailed, GaveUp: g}); !strings.HasPrefix(got.Words, "Yours:") {
		t.Errorf("a person's change lost its words: %+v", got)
	}
}
