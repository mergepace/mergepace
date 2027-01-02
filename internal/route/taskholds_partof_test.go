package route

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// partOfPull is an open pull request from the repository itself that says
// it is part of issue n, and changes files.
func partOfPull(number int, branch string, n int) github.PullRequest {
	p := samePull(number, branch, "alice")
	p.PartOf = []int{n}
	return p
}

func openPulls(f *fake, files map[int][]string, pulls ...github.PullRequest) {
	f.mu.Lock()
	f.open, f.files = pulls, files
	f.mu.Unlock()
}

// A claim given back while a "Part of #N" pull request is open isn't saved,
// and one pull request of that kind starts the count over: a slice of a
// bigger task is handed in, not given up on.
func TestGiveBackPartOfPullIsNotGivingUp(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, f := giveBackRouter(t, g, &clock)
	res := next(t, r, "builder-1")
	if res.Lease == nil || res.Task.Ref != "#40" {
		t.Fatalf("no task: %+v", res)
	}
	openPulls(f, map[int][]string{8: {"z/x.go"}}, partOfPull(8, "fix/40-slice", 40))
	r.Invalidate("acme/app")
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if n := g.count("#40"); n != 0 {
		t.Fatalf("%d give-backs saved with a \"Part of\" pull request open", n)
	}
}

func TestGiveBacksPartOfPullStartsOver(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, f := giveBackRouter(t, g, &clock)
	giveBack(t, r, &clock, "builder-1")
	// A fork's says nothing.
	fork := github.PullRequest{Number: 7, PartOf: []int{40}}
	openPulls(f, nil, fork)
	r.Invalidate("acme/app")
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if n := g.count("#40"); n != 1 {
		t.Fatalf("a fork's pull request ended the count: %d left", n)
	}
	openPulls(f, map[int][]string{8: {"z/x.go"}}, partOfPull(8, "fix/40-slice", 40))
	r.Invalidate("acme/app")
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if n := g.count("#40"); n != 0 {
		t.Fatalf("a \"Part of\" pull request left %d give-backs", n)
	}
	// It doesn't take the task: #40 is still handed out to the next builder.
	if res := next(t, r, "builder-2"); res.Task == nil || res.Task.Ref != "#40" {
		t.Fatalf("a \"Part of\" pull request took the task: %+v", res)
	}
}

// A give-back made just before a "Part of" pull request merged or closed
// isn't counted either (the read of closedAfter).
func TestClosedAfterCountsPartOf(t *testing.T) {
	t.Parallel()
	t0 := now
	snap := &snapshot{
		merged:     []mergedCloses{{pr: 9, partOf: []int{40}, at: t0}},
		inFlight:   []InFlight{{PR: 8, partOf: []int{41}}, {PR: 6, partOf: []int{41}, fork: true}},
		endedPulls: map[int]time.Time{8: t0.Add(time.Minute), 6: t0.Add(2 * time.Minute)},
	}
	if c := closedAfter(snap, "#40"); len(c) != 1 || !c[0].Equal(t0) {
		t.Fatalf("a merged \"Part of\" pull request: %v", c)
	}
	if c := closedAfter(snap, "#41"); len(c) != 1 || !c[0].Equal(t0.Add(time.Minute)) {
		t.Fatalf("a closed \"Part of\" pull request (its fork's doesn't count): %v", c)
	}
	// It never marks a task done.
	if by := (&Router{}).doneByMerge("acme/app", 40, snap.merged); by != 0 {
		t.Fatalf("a \"Part of\" merge marked #40 done by #%d", by)
	}
}

// A claim given back while the task carries the question label isn't
// counted: the builder asked, it didn't give up.
func TestGiveBackWithQuestionIsNotCounted(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, f := giveBackRouter(t, g, &clock)
	res := next(t, r, "builder-1")
	if res.Lease == nil || res.Task.Ref != "#40" {
		t.Fatalf("no task: %+v", res)
	}
	f.mu.Lock()
	asking(f, 40, "needs-answer")
	f.mu.Unlock()
	r.Invalidate("acme/app")
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil { // the list drops it
		t.Fatal(err)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if n := g.count("#40"); n != 0 {
		t.Fatalf("%d give-backs saved with a question on the task", n)
	}
}

// A give-back is saved with the mark of the task's Paths line even when the
// task has left the ready list, so a later change of that line starts the
// count over.
func TestGiveBackKeepsMarkAfterLeavingList(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, f := giveBackRouter(t, g, &clock)
	res := next(t, r, "builder-1")
	if res.Lease == nil || res.Task.Ref != "#40" {
		t.Fatalf("no task: %+v", res)
	}
	want := taskMark(Task{Paths: []string{"a/x.go"}})
	f.mu.Lock()
	f.issues[0].Labels = []github.Label{{Name: "on-hold-elsewhere"}}
	f.issues = f.issues[1:] // gone from the list
	f.mu.Unlock()
	r.Invalidate("acme/app")
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if _, ok := r.cachedFull("acme/app", "#40"); ok {
		t.Fatal("#40 is still in the list")
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	got := g.saved["#40"]
	if len(got) != 1 || got[0].Mark != want {
		t.Fatalf("saved %+v, want mark %q", got, want)
	}
}
