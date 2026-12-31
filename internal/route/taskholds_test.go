package route

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/stats"
)

// holdsFake is a TaskHolds with fixed answers.
type holdsFake struct {
	lim    TaskLimits
	rounds map[string]int
	err    error
}

func (h holdsFake) TaskLimits(context.Context, string) (TaskLimits, error) { return h.lim, h.err }

func (h holdsFake) TaskRounds(context.Context, string, []string) (map[string]int, error) {
	return h.rounds, h.err
}

// holdsRouter is a router with three free tasks, #40 (the oldest) first,
// and holds h.
func holdsRouter(t *testing.T, h TaskHolds) *Router {
	t.Helper()
	f := &fake{
		issues: []github.Issue{
			{Number: 40, Title: "One", Body: "Paths: a/x.go", CreatedAt: now.Add(-3 * time.Minute)},
			{Number: 41, Title: "Two", Body: "Paths: b/x.go", CreatedAt: now.Add(-2 * time.Minute)},
			{Number: 42, Title: "Three", Body: "Paths: c/x.go", CreatedAt: now.Add(-time.Minute)},
		},
		recent: []github.PullRequest{merged(1), merged(1.5), merged(2)},
	}
	r := newRouter(t, f)
	r.Holds = h
	r.Log = slog.New(slog.DiscardHandler)
	return r
}

// After "Most review rounds" a task is set aside: next_task hands out the
// next one instead and records task_held review_rounds; below the limit it
// goes out as before.
func TestTaskHoldsReviewRounds(t *testing.T) {
	t.Parallel()
	lim := TaskLimits{ReviewRounds: 3}
	if res := next(t, holdsRouter(t, holdsFake{lim: lim, rounds: map[string]int{"#40": 2}}), "builder-1"); res.Task == nil || res.Task.Ref != "#40" {
		t.Fatalf("2 rounds: got %+v, want #40", res)
	}
	res := next(t, holdsRouter(t, holdsFake{lim: lim, rounds: map[string]int{"#40": 3}}), "builder-1")
	if res.Status != Assigned || res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("3 rounds: got %+v, want #41 handed out instead", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#40" || res.Skipped[0].Kind != SkipReviewRounds {
		t.Fatalf("skips: %+v", res.Skipped)
	}
	if n := res.Skipped[0].Held(); len(n) != 1 || n[0].Detail != "review_rounds" {
		t.Fatalf("held notes: %+v", n)
	}
	// A limit below 1 counts as 1.
	res = next(t, holdsRouter(t, holdsFake{rounds: map[string]int{"#40": 1}}), "builder-1")
	if res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("limit 0, 1 round: got %+v, want #41", res)
	}
}

// When every free task is held by a task-level hold, next_task answers
// no_free_task: never a stop code of its own.
func TestTaskHoldsOnlyHeldLeft(t *testing.T) {
	t.Parallel()
	r := holdsRouter(t, holdsFake{lim: TaskLimits{ReviewRounds: 3}, rounds: map[string]int{"#40": 3, "#41": 4, "#42": 5}})
	res := next(t, r, "builder-1")
	if res.Status != Empty || res.Why != NoFreeTask || res.Task != nil || res.Lease != nil || res.Reason != asideReason {
		t.Fatalf("got %+v", res)
	}
	if len(res.Skipped) != 3 || IsUsageCode(res.Why) {
		t.Fatalf("skips %+v, why %q", res.Skipped, res.Why)
	}
}

// A task estimated over "Biggest task" is skipped (task_held too_big) only
// while "Also hold big tasks" is on.
func TestTaskHoldsTooBig(t *testing.T) {
	t.Parallel()
	rows := func(context.Context, string) ([]stats.EstimateRow, error) { return nil, nil } // the fixed defaults
	for _, c := range []struct {
		name string
		lim  TaskLimits
		want string
	}{
		{"hold off", TaskLimits{ReviewRounds: 3, Biggest: 1}, "#40"},
		{"not over", TaskLimits{ReviewRounds: 3, Biggest: 1 << 40, HoldBig: true}, "#40"},
		{"held", TaskLimits{ReviewRounds: 3, Biggest: 1, HoldBig: true}, ""},
	} {
		r := holdsRouter(t, holdsFake{lim: c.lim})
		r.Estimates = rows
		res := next(t, r, "builder-1")
		got := ""
		if res.Task != nil {
			got = res.Task.Ref
		}
		if got != c.want {
			t.Fatalf("%s: got %+v, want %q", c.name, res, c.want)
		}
		if c.want == "" {
			if res.Why != NoFreeTask || len(res.Skipped) != 3 || res.Skipped[0].Kind != SkipTooBig || res.Skipped[0].Held()[0].Detail != "too_big" {
				t.Fatalf("%s: %+v", c.name, res)
			}
		}
	}
	// Estimates that can't be read while big tasks are held: nothing goes
	// out (fail closed).
	r := holdsRouter(t, holdsFake{lim: TaskLimits{ReviewRounds: 3, Biggest: 1, HoldBig: true}})
	r.Estimates = func(context.Context, string) ([]stats.EstimateRow, error) { return nil, errors.New("down") }
	if res := next(t, r, "builder-1"); res.Status != Wait || res.Task != nil || res.Lease != nil {
		t.Fatalf("estimates unread: %+v", res)
	}
}

// Rounds or limits that can't be read hand nothing out (fail closed).
func TestTaskHoldsUnread(t *testing.T) {
	t.Parallel()
	res := next(t, holdsRouter(t, holdsFake{err: errors.New("database down")}), "builder-1")
	if res.Status != Wait || res.Task != nil || res.Lease != nil || res.Reason != holdsUnread().Reason {
		t.Fatalf("got %+v", res)
	}
}

// Up next and the dispatcher's free-task count (Queue) don't count a task
// set aside as ready.
func TestTaskHoldsQueue(t *testing.T) {
	t.Parallel()
	r := holdsRouter(t, holdsFake{lim: TaskLimits{ReviewRounds: 3}, rounds: map[string]int{"#40": 3}})
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if q.Ready != 2 {
		t.Fatalf("%d ready, want 2 (%+v)", q.Ready, q.Tasks)
	}
	for _, x := range q.Tasks {
		if aside := x.WaitsFor == ReviewRoundsWaits; aside != (x.Ref == "#40") {
			t.Fatalf("%s waits for %q", x.Ref, x.WaitsFor)
		}
	}
}

// giveBacksFake is a GiveBackStore in memory, shared like the database by
// every router given it.
type giveBacksFake struct {
	mu    sync.Mutex
	saved map[string][]GiveBack // by task, newest first
	ended []string
	err   error
}

func (g *giveBacksFake) SaveGiveBack(_ context.Context, _, task string, gb GiveBack) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return g.err
	}
	if g.saved == nil {
		g.saved = map[string][]GiveBack{}
	}
	g.saved[task] = append([]GiveBack{gb}, g.saved[task]...)
	return nil
}

func (g *giveBacksFake) GiveBacks(_ context.Context, _ string, tasks []string) (map[string][]GiveBack, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.err != nil {
		return nil, g.err
	}
	out := map[string][]GiveBack{}
	for _, task := range tasks {
		if l := g.saved[task]; len(l) > 0 {
			out[task] = slices.Clone(l)
		}
	}
	return out, nil
}

func (g *giveBacksFake) EndGiveBacks(_ context.Context, _, task string, upTo time.Time) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.ended = append(g.ended, task)
	g.saved[task] = slices.DeleteFunc(g.saved[task], func(gb GiveBack) bool { return !gb.At.After(upTo) })
	return nil
}

func (g *giveBacksFake) count(task string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.saved[task])
}

// giveBackRouter is holdsRouter with claims given back counted in g, on a
// clock the test moves.
func giveBackRouter(t *testing.T, g *giveBacksFake, clock *time.Time) (*Router, *fake) {
	t.Helper()
	r := holdsRouter(t, nil)
	f := r.Src.(*fake)
	r.Now = func() time.Time { return *clock }
	r.GiveBacks = g
	r.Leases.GaveBack = r.NoteGiveBack
	return r, f
}

// giveBack has agent take the next task and give it back with no pull
// request, then moves the clock on past the hold after a release.
func giveBack(t *testing.T, r *Router, clock *time.Time, agent string) string {
	t.Helper()
	res := next(t, r, agent)
	if res.Lease == nil {
		t.Fatalf("%s got no task: %+v", agent, res)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	*clock = clock.Add(10 * time.Minute)
	r.Invalidate("acme/app")
	return res.Task.Ref
}

// A task given back twice in a row with no pull request is set aside
// (#5114): next_task hands out the next one, says why, and records
// task_held given_back; claim_task refuses it, even to the agent that gave
// it back. Once is not enough.
func TestGiveBacksSetAside(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, _ := giveBackRouter(t, g, &clock)
	if got := giveBack(t, r, &clock, "builder-1"); got != "#40" {
		t.Fatalf("first: %s", got)
	}
	if got := giveBack(t, r, &clock, "builder-2"); got != "#40" {
		t.Fatalf("given back once, it goes out again: %s", got)
	}
	if n := g.count("#40"); n != 2 {
		t.Fatalf("%d give-backs saved, want 2", n)
	}
	res := next(t, r, "builder-3")
	if res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("given back twice: got %+v, want #41 instead", res)
	}
	if len(res.Skipped) != 1 || res.Skipped[0].Task != "#40" || res.Skipped[0].Kind != SkipGivenBack || !strings.Contains(res.Skipped[0].With, "given back twice with no pull request") {
		t.Fatalf("skips: %+v", res.Skipped)
	}
	if n := res.Skipped[0].Held(); len(n) != 1 || n[0].Detail != "given_back" {
		t.Fatalf("held notes: %+v", n)
	}
	c, err := r.Claim(context.Background(), "acme/app", "builder-2", "#40", []string{"a/x.go"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != Wait || c.Lease != nil || !strings.Contains(c.Reason, "gave it back twice") || len(c.Skipped) != 1 || c.Skipped[0].Kind != SkipGivenBack {
		t.Fatalf("claim_task: %+v", c)
	}
	// Up next and the dispatcher's count: held for a person, named with
	// its task.
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	q, err := r.Queue(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if q.Tasks[0].Ref != "#40" || q.Tasks[0].WaitsFor != GivenBackWaits {
		t.Fatalf("queue: %+v", q.Tasks[0])
	}
	// A person hands it out again: it goes out at once.
	if err := r.HandOutAgain(context.Background(), "acme/app", "#40"); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(10 * time.Minute)
	if res := next(t, r, "builder-4"); res.Task == nil || res.Task.Ref != "#40" {
		t.Fatalf("handed out again: %+v", res)
	}
}

// The count is the database's: another router (a restart, another server
// copy) on the same give-backs holds the task too.
func TestGiveBacksSurviveRestart(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, _ := giveBackRouter(t, g, &clock)
	giveBack(t, r, &clock, "builder-1")
	giveBack(t, r, &clock, "builder-2")
	again, _ := giveBackRouter(t, g, &clock)
	if res := next(t, again, "builder-3"); res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("after a restart: %+v, want #41", res)
	}
}

// One give-back, then a pull request for the task: the count starts over,
// so one more give-back after that pull request closes doesn't set it
// aside. A fork's pull request doesn't count.
func TestGiveBacksPullRequestStartsOver(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, f := giveBackRouter(t, g, &clock)
	giveBack(t, r, &clock, "builder-1")
	fork := github.PullRequest{Number: 7, Closes: []int{40}} // no head repository: a fork's
	f.mu.Lock()
	f.open = []github.PullRequest{fork}
	f.mu.Unlock()
	r.Invalidate("acme/app")
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil { // a decision on that read
		t.Fatal(err)
	}
	if n := g.count("#40"); n != 1 {
		t.Fatalf("a fork's pull request ended the count: %d left", n)
	}
	f.mu.Lock()
	f.open = []github.PullRequest{samePull(8, "fix/40", "alice", 40)}
	f.files = map[int][]string{8: {"a/x.go"}}
	f.mu.Unlock()
	r.Invalidate("acme/app")
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	if n := g.count("#40"); n != 0 {
		t.Fatalf("an open pull request for #40 left %d give-backs", n)
	}
	f.mu.Lock()
	f.open = nil
	f.mu.Unlock()
	clock = clock.Add(10 * time.Minute)
	r.Invalidate("acme/app")
	if got := giveBack(t, r, &clock, "builder-2"); got != "#40" {
		t.Fatalf("after the pull request closed: %s", got)
	}
	if res := next(t, r, "builder-3"); res.Task == nil || res.Task.Ref != "#40" {
		t.Fatalf("one give-back since the pull request: %+v, want #40", res)
	}
}

// A change to the task's Paths line hands it out again; a comment or a note
// in its text doesn't.
func TestGiveBacksIssueChanged(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, f := giveBackRouter(t, g, &clock)
	giveBack(t, r, &clock, "builder-1")
	giveBack(t, r, &clock, "builder-2")
	// The issue's updated time from before the second give-back (the
	// builder's own comment as it gave it back) changes nothing.
	f.mu.Lock()
	f.issues[0].UpdatedAt = clock.Add(-10 * time.Minute)
	f.mu.Unlock()
	r.Invalidate("acme/app")
	if res := next(t, r, "builder-3"); res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("a comment before the give-back: %+v, want #41", res)
	}
	// A comment after it was set aside doesn't hand it out again: only
	// a change of its text or Paths line does (or Hand it out again).
	f.mu.Lock()
	f.issues[0].UpdatedAt = clock
	f.mu.Unlock()
	r.Invalidate("acme/app")
	if res := next(t, r, "builder-4"); res.Task != nil && res.Task.Ref == "#40" {
		t.Fatalf("a comment after it was set aside handed it out: %+v", res)
	}
	if n := g.count("#40"); n != 2 {
		t.Fatalf("%d give-backs left, want 2", n)
	}

	// An edit of the body that leaves the Paths line alone (a note) keeps
	// the count: still set aside.
	clock2 := now
	g2 := &giveBacksFake{}
	r2, f2 := giveBackRouter(t, g2, &clock2)
	giveBack(t, r2, &clock2, "builder-1")
	giveBack(t, r2, &clock2, "builder-2")
	f2.mu.Lock()
	f2.issues[0].Body = "Paths: a/x.go\n\nDone when: the narrower thing."
	f2.mu.Unlock()
	r2.Invalidate("acme/app")
	if res := next(t, r2, "builder-3"); res.Task == nil || res.Task.Ref != "#41" {
		t.Fatalf("after a note: %+v, want #41", res)
	}
	// An edit of the Paths line starts the task afresh.
	f2.mu.Lock()
	f2.issues[0].Body = "Paths: a/x.go, a/y.go\n\nDone when: the narrower thing."
	f2.mu.Unlock()
	r2.Invalidate("acme/app")
	if res := next(t, r2, "builder-4"); res.Task == nil || res.Task.Ref != "#40" {
		t.Fatalf("after a Paths change: %+v, want #40", res)
	}
}

// A give-back made within the release grace before a pull request for the
// task merged isn't counted; one made well before it is.
func TestGivenBackHandedIn(t *testing.T) {
	t.Parallel()
	t0 := now
	list := []GiveBack{{At: t0.Add(-time.Hour)}, {At: t0.Add(-time.Minute)}}
	if got := withoutHandedIn(list, []time.Time{t0}); len(got) != 1 || !got[0].At.Equal(list[0].At) {
		t.Fatalf("got %+v", got)
	}
	if got := withoutHandedIn(list, nil); len(got) != 2 {
		t.Fatalf("no closed pull request: %+v", got)
	}
	snap := &snapshot{merged: []mergedCloses{{pr: 9, closes: []int{40}, at: t0}}}
	if c := closedAfter(snap, "#40"); len(c) != 1 || closedAfter(snap, "#41") != nil || closedAfter(nil, "#40") != nil {
		t.Fatalf("closedAfter: %v", c)
	}
}

// A claim given back while a pull request for the task is open isn't saved.
func TestGiveBackNotSavedWithOpenPull(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{}
	r, f := giveBackRouter(t, g, &clock)
	res := next(t, r, "builder-1")
	if res.Lease == nil {
		t.Fatalf("no task: %+v", res)
	}
	f.mu.Lock()
	f.open = []github.PullRequest{samePull(8, "fix/40", "alice", 40)}
	f.files = map[int][]string{8: {"a/x.go"}}
	f.mu.Unlock()
	r.Invalidate("acme/app")
	if _, err := r.Queue(context.Background(), "acme/app"); err != nil { // a read that shows it
		t.Fatal(err)
	}
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if n := g.count(res.Task.Ref); n != 0 {
		t.Fatalf("%d give-backs saved with a pull request open", n)
	}
}

// Give-backs that can't be read hand nothing out (fail closed), by
// next_task or claim_task.
func TestGiveBacksUnread(t *testing.T) {
	t.Parallel()
	clock := now
	g := &giveBacksFake{err: errors.New("database down")}
	r, _ := giveBackRouter(t, g, &clock)
	if res := next(t, r, "builder-1"); res.Status != Wait || res.Lease != nil || res.Reason != holdsUnread().Reason {
		t.Fatalf("next_task: %+v", res)
	}
	c, err := r.Claim(context.Background(), "acme/app", "builder-1", "#40", []string{"a/x.go"})
	if err != nil {
		t.Fatal(err)
	}
	if c.Status != Wait || c.Lease != nil || c.Reason != holdsUnread().Reason {
		t.Fatalf("claim_task: %+v", c)
	}
}

// The run counts back from the newest give-back while the task's mark
// matches ("" matches anything).
func TestGivenBackRun(t *testing.T) {
	t.Parallel()
	t1, t2, t3 := now.Add(-3*time.Hour), now.Add(-2*time.Hour), now.Add(-time.Hour)
	list := []GiveBack{{At: t3, Mark: "b"}, {At: t2, Mark: ""}, {At: t1, Mark: "a"}}
	if n, last := givenBackRun(list, "b"); n != 2 || !last.Equal(t3) {
		t.Fatalf("mark b: %d %v", n, last)
	}
	if n, _ := givenBackRun(list, ""); n != 3 {
		t.Fatalf("unknown mark: %d", n)
	}
	if n, _ := givenBackRun(nil, "b"); n != 0 {
		t.Fatalf("none: %d", n)
	}
}

func TestAsideMixedReasonMentionsEditedTasks(t *testing.T) {
	t.Parallel()
	got := asideMixedReason(false, true, false, false, false, "standard")
	if !strings.Contains(got, "edited after it was labelled") {
		t.Fatalf("mixed reason doesn't mention edited tasks: %q", got)
	}
}

// #1664: a task set aside for stops is marked by its own field, and the
// count of stops is positive: only that field tells it from give-backs.
func TestSetAsideForStopsUsesItsOwnField(t *testing.T) {
	t.Parallel()
	gb := Task{Ref: "#1", givenBack: 2}
	st := Task{Ref: "#2", givenBack: 3, stopped: true}
	if gb.SetAsideForStops() || !st.SetAsideForStops() {
		t.Fatalf("SetAsideForStops: given back %v, stopped %v; want false, true", gb.SetAsideForStops(), st.SetAsideForStops())
	}
	if s, _ := taskHoldSkip(st); !strings.Contains(s.With, "stopped") {
		t.Errorf("skip %q, want it to say the runs stopped", s.With)
	}
	if s, _ := taskHoldSkip(gb); strings.Contains(s.With, "stopped") {
		t.Errorf("skip %q, want it to say given back", s.With)
	}
}
