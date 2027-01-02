package web

import (
	"context"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/todayline"
	"github.com/mergepace/mergepace/internal/web/ui"
	"github.com/mergepace/mergepace/internal/whoseturn"
)

// turnPull is an overview card with its turn decided, as overviewOf does.
func turnPull(f whoseturn.Facts) overviewPull {
	f.Host = "GitHub"
	t := whoseturn.Decide(f)
	return overviewPull{Number: 9, Title: "Search", Link: "https://github.com/acme/app/pull/9", Phase: f.Phase, ByAgent: f.ByAgent, Unclaimed: f.Unclaimed, YouMerge: f.YouMerge, Turn: t}
}

// A green pull request that names no task is a person's to merge: the card
// is built from saved facts, it counts in Needs you and is never called
// "Next to merge".
func TestTurnUnclaimedGreenIsNeverNextToMerge(t *testing.T) {
	t.Parallel()
	app, h := unclaimedSite(t, true)
	app.runCheck(context.Background(), "acme/app", 42, 0)
	if got := merges(h); len(got) != 0 {
		t.Fatalf("merged %v", got)
	}
	o, err := app.overviewFor(context.Background(), "acme/app")
	if err != nil || len(o.Pulls) == 0 {
		t.Fatalf("overview: %v %v", o, err)
	}
	p := o.Pulls[0]
	if !p.Unclaimed || p.Turn.Who != whoseturn.Person || !p.Turn.NeedsYou || len(o.ForYou) != 1 {
		t.Fatalf("turn: %+v, for you %d", p, len(o.ForYou))
	}
	d := liveData{Repo: "acme/app", Over: o}
	_, state, words := todayline.PlaceOf(d.linePull(p), false)
	if state != ui.StateStop || words != "Needs you" {
		t.Fatalf("line: %s %q", state, words)
	}
}

func TestTurnUnclaimedCardsSayItInOneVoice(t *testing.T) {
	t.Parallel()
	p := turnPull(whoseturn.Facts{Phase: stats.PhaseReady, Unclaimed: true, ByAgent: true})
	d := liveData{Repo: "acme/app"}
	r := d.pullRow(p)
	if r.Title != "Merge" || r.Line != whoseturn.UnclaimedShort || !strings.Contains(r.Details[0], "Green, but it names no task that an agent took") ||
		r.Action == nil || !strings.HasPrefix(r.Action.Label, "Merge it on GitHub") || strings.Contains(r.Line+r.Details[0], "Next to merge") {
		t.Fatalf("row: %+v", r)
	}
	if _, state, note := d.pullPlace(p); state != ui.StateStop || note != "Names no task, so Mergepace won't merge it." {
		t.Fatalf("work card: %s %q", state, note)
	}
	if a := turnAction("Waits for you to merge it", p); !a.Ask || len(a.Buttons) != 1 || a.Buttons[0].Label != "Merge it on GitHub" || !strings.Contains(a.Line, "how to let Mergepace") && !strings.Contains(a.Line, "Part of #N") {
		t.Fatalf("page: %+v", a)
	}
}

// Changes asked, or tests failing, with no agent coming: the author's turn.
func TestTurnNoFixerIsTheAuthorsWithSeeIt(t *testing.T) {
	t.Parallel()
	for _, phase := range []string{stats.PhaseChangesAsked, stats.PhaseTestsFailed} {
		p := turnPull(whoseturn.Facts{Phase: phase, Asked: "rename the flag."})
		d := liveData{Repo: "acme/app"}
		r := d.pullRow(p)
		if r.Title != "Yours" || !strings.HasPrefix(r.Line, "Yours: ") || r.Action == nil || r.Action.Label != "See it" {
			t.Fatalf("%s row: %+v", phase, r)
		}
		if _, state, note := d.pullPlace(p); state != ui.StateStop || note != "waits for its author" {
			t.Fatalf("%s card: %s %q", phase, state, note)
		}
		if a := turnAction("Waits for its author", p); !a.Ask || a.Buttons[0].Label != "See it" {
			t.Fatalf("%s page: %+v", phase, a)
		}
	}
	// An agent that is coming keeps it as before.
	p := turnPull(whoseturn.Facts{Phase: stats.PhaseTestsFailed, ByAgent: true, AgentComing: true})
	if p.Turn.NeedsYou {
		t.Fatalf("agent coming: %+v", p.Turn)
	}
}
