package web

import (
	"context"
	"strconv"
	"testing"
	"time"
)

// flightsOf is the rules reads kept (one per person).
func flightsOf(app *Server) []*orgRulesFlight {
	app.orgLast.mu.Lock()
	defer app.orgLast.mu.Unlock()
	var out []*orgRulesFlight
	for _, f := range app.orgLast.flights {
		out = append(out, f)
	}
	return out
}

// Polling /home/part while the git host never answers keeps one rules read
// in flight for the person, not one per poll (#6296); once it ends, the next
// poll is shown that read's result instead of starting another.
func TestHomePollingKeepsOneRulesRead(t *testing.T) {
	t.Parallel()
	lists, snaps := &memRepoLists{}, &MemoryPageSnaps{}
	srv, app, c, key, held, answer := homeFastSite(t, lists, snaps)
	at := time.Now()
	if err := lists.SaveRepoList(context.Background(), key, []string{"acme/app"}, at); err != nil {
		t.Fatal(err)
	}
	saveHomeRow(t, snaps, "acme/app", "Saved line", at)
	held.repos = []string{"acme/app"}
	close(held.release)
	fetch(t, c, srv.URL+"/") // starts the person's list read
	settleBackground(t, app) // nothing else runs yet: the host hangs only the rules read

	fetch(t, c, srv.URL+"/home/part")
	first := flightsOf(app)
	if len(first) != 1 {
		t.Fatalf("%d rules reads kept after one poll, want 1", len(first))
	}
	for i := 0; i < 4; i++ {
		fetch(t, c, srv.URL+"/home/part")
	}
	if got := flightsOf(app); len(got) != 1 || got[0] != first[0] {
		t.Fatalf("polling started another rules read: %d kept", len(got))
	}
	select {
	case <-first[0].done:
		t.Fatal("the read ended while the host never answered")
	default:
	}

	answer()
	settleBackground(t, app)
	<-first[0].done
	fetch(t, c, srv.URL+"/home/part")
	if got := flightsOf(app); len(got) != 1 || got[0] != first[0] {
		t.Errorf("the poll after the read started another instead of showing its result")
	}
}

// A finished read is reused for orgRulesKeep, then replaced; the map stays
// within orgKeptMax, and a running read is never dropped for room.
func TestOrgRulesFlightsBounded(t *testing.T) {
	t.Parallel()
	var k orgKept
	now := time.Now()
	started := 0
	start := func() *orgRulesFlight { started++; return &orgRulesFlight{done: make(chan struct{})} }

	a := k.flight("a", now, start)
	if b := k.flight("a", now.Add(time.Hour), start); b != a || started != 1 {
		t.Fatal("a running read must be shared however long it runs")
	}
	a.ended = now
	if b := k.flight("a", now.Add(orgRulesKeep-time.Second), start); b != a {
		t.Error("a read that just ended must be shown again")
	}
	if b := k.flight("a", now.Add(orgRulesKeep), start); b == a || started != 2 {
		t.Error("a read past orgRulesKeep must be replaced")
	}

	var k2 orgKept
	for i := 0; i < orgKeptMax; i++ {
		k2.flight("p"+strconv.Itoa(i), now, start) // all running
	}
	k2.flight("extra", now, start)
	if len(k2.flights) != orgKeptMax {
		t.Errorf("%d reads kept, want at most %d", len(k2.flights), orgKeptMax)
	}
	for _, f := range k2.flights {
		f.ended = now
	}
	k2.flight("extra", now.Add(time.Hour), start)
	if _, ok := k2.flights["extra"]; !ok || len(k2.flights) > orgKeptMax {
		t.Errorf("an ended read should make room: %d kept", len(k2.flights))
	}
}

// A read's result lands on the groups and rows of the page by name.
func TestApplyOrgRules(t *testing.T) {
	t.Parallel()
	read := []orgGroup{{Name: "g", Rules: true, Rows: []orgRow{{Name: "acme/a", Rules: "Basic rules only"}}}}
	o := orgData{Groups: []orgGroup{{Name: "g", Rows: []orgRow{{Name: "acme/a"}, {Name: "acme/b"}}}, {Name: "other"}}}
	applyOrgRules(&o, read)
	if !o.Groups[0].Rules || o.Groups[0].Rows[0].Rules != "Basic rules only" || o.Groups[0].Rows[1].Rules != "" || o.Groups[1].Rules {
		t.Errorf("applied wrong: %+v", o.Groups)
	}
}
