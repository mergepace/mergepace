package mergequeue

import (
	"strconv"
	"testing"
	"time"
)

// A gather holds the train until every planned check ran, size are ready,
// or the limit passed, whichever comes first.
func TestGatherHolds(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	g := StartGather([]int{3, 1, 2, 2}, at.Add(2*time.Second))
	if g.Planned != 3 || !g.Until.Equal(at.Add(2*time.Second+GatherLimit)) {
		t.Fatalf("started %+v", g)
	}
	if !g.Holds(2, 6, at) {
		t.Error("two ready of three planned: the train waits")
	}
	if g.Holds(6, 6, at) {
		t.Error("size ready: the train leaves")
	}
	if g.Holds(2, 6, g.Until) {
		t.Error("past the limit: the train leaves")
	}
	if !g.Holds(1, 1, at) {
		t.Error("a size below 2 counts as 2")
	}
	g = g.Checked(1).Checked(9).Checked(2)
	if !g.Holds(2, 6, at) || len(g.Waiting) != 1 {
		t.Errorf("one check still to run: %+v", g)
	}
	if done := g.Checked(3); done.Holds(2, 6, at) || done.On(at) {
		t.Errorf("every check ran: the train leaves, %+v", done)
	}
	if !g.Holds(2, 6, at) {
		t.Error("Checked changed the gather it was called on")
	}
}

// One pull request, or none, gathers nothing: it merges on its own.
func TestGatherOfOne(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for _, prs := range [][]int{nil, {4}, {4, 4}} {
		if g := StartGather(prs, at); g.On(at) || g.Holds(0, 6, at) {
			t.Errorf("%v: %+v gathers", prs, g)
		}
	}
	var zero Gather
	if zero.Holds(0, 6, at) {
		t.Error("the zero gather holds")
	}
}

func TestGatherWhy(t *testing.T) {
	t.Parallel()
	g := StartGather([]int{1, 2, 3, 4, 5, 6, 7, 8}, time.Time{})
	want := "Merging starts again: checking 8 pull requests, then one train takes those that are ready."
	if got := g.Why(); got != want {
		t.Errorf("got %q", got)
	}
}

// Gathers keeps one gather per repository, case ignored: checks count down,
// the first pull request held is the one checked again at the limit, and a
// gather that holds nothing any more ends.
func TestGathers(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var gs Gathers
	gs.Start("Acme/App", []int{1, 2, 3}, at, at)
	if g, ok := gs.Get("acme/app"); !ok || g.Planned != 3 {
		t.Fatalf("started %+v %v", g, ok)
	}
	if _, again, ok := gs.Hold("acme/app", at); !ok || !again.Equal(at.Add(GatherLimit)) {
		t.Fatalf("first held: again %v %v", again, ok)
	}
	if _, again, ok := gs.Hold("acme/app", at); !ok || !again.IsZero() {
		t.Fatalf("second held: again %v %v", again, ok)
	}
	if !gs.Holds("acme/app", 2, 6, at) {
		t.Fatal("two ready of three: no hold")
	}
	gs.Checked("acme/app", 1)
	gs.Checked("acme/app", 2)
	// Started again while it gathers: it still waits for #3.
	gs.Start("acme/app", []int{4, 5}, at.Add(time.Second), at)
	g, _ := gs.Checked("acme/app", 4)
	if len(g.Waiting) != 2 || g.Planned != 3 {
		t.Fatalf("started again: %+v", g)
	}
	gs.Checked("acme/app", 3)
	if g, _ := gs.Checked("acme/app", 5); g.On(at) {
		t.Fatalf("every check ran: %+v", g)
	}
	if gs.Holds("acme/app", 2, 6, at) {
		t.Fatal("holds after every check ran")
	}
	if _, ok := gs.Get("acme/app"); ok {
		t.Fatal("not ended once it held nothing")
	}
	if _, _, ok := gs.Hold("acme/other", at); ok {
		t.Fatal("a repository without a gather holds")
	}
	gs.Start("acme/app", []int{1}, at, at)
	if _, ok := gs.Get("acme/app"); ok {
		t.Fatal("a gather of one")
	}
}

// At most gathersMax repositories are kept; the new one always is.
func TestGathersBounded(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	var gs Gathers
	for i := 0; i <= gathersMax; i++ {
		gs.Start("acme/r"+strconv.Itoa(i), []int{1, 2}, at, at)
	}
	gs.mu.Lock()
	n := len(gs.kept)
	gs.mu.Unlock()
	if n > gathersMax {
		t.Fatalf("%d kept, at most %d", n, gathersMax)
	}
	if _, ok := gs.Get("acme/r" + strconv.Itoa(gathersMax)); !ok {
		t.Fatal("the newest gather was dropped")
	}
}
