package route

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/lease"
)

// memStops is HandoffStore and InterruptedStore in memory, shared by
// routers as the database is by server copies; failStops makes every call
// on the stops fail.
type memStops struct {
	memHandoffs
	stops     interrupted.Memory
	failStops bool
}

func (m *memStops) SaveInterrupted(_ context.Context, repo string, s interrupted.Stop, keep time.Duration, most int) (interrupted.Stop, error) {
	if m.failStops {
		return s, errors.New("database down")
	}
	return m.stops.SaveInterrupted(context.Background(), repo, s, keep, most)
}

func (m *memStops) InterruptedTasks(_ context.Context, repo string, most int) ([]interrupted.Stop, error) {
	if m.failStops {
		return nil, errors.New("database down")
	}
	return m.stops.InterruptedTasks(context.Background(), repo, most)
}

func (m *memStops) EndInterrupted(_ context.Context, repo, task string, through time.Time) error {
	if m.failStops {
		return errors.New("database down")
	}
	return m.stops.EndInterrupted(context.Background(), repo, task, through)
}

// stopsFake has #20 (a/**) and #21 (b/**), and #22, which needs b/x.go:
// #20 comes first.
func stopsFake() *fake {
	return &fake{issues: []github.Issue{
		{Number: 20, Title: "First", Body: "Paths: a/**"},
		{Number: 21, Title: "Second", Body: "Paths: b/**"},
		{Number: 22, Title: "Third", Body: "Paths: b/x.go"},
	}}
}

// stopsRouter is a router on f with stops kept in m and claims given back
// counted in g, on a clock the test moves.
func stopsRouter(t *testing.T, f *fake, m *memStops, g *giveBacksFake, at *time.Time) *Router {
	t.Helper()
	r := newRouter(t, f)
	r.Handoffs = m
	r.GiveBacks = g
	r.Leases.GaveBack = r.NoteGiveBack
	r.Now = func() time.Time { return *at }
	return r
}

// stopRun has agent claim task (with paths), its run stop with head (""
// for nothing pushed) and the claim given back as a run's end gives it
// back, then moves the clock past the hold after a release.
func stopRun(t *testing.T, r *Router, at *time.Time, agent, task string, paths []string, head string) lease.Lease {
	t.Helper()
	ctx := WithHolder(context.Background(), "account:1")
	got, err := r.Claim(ctx, "acme/app", agent, task, paths)
	if err != nil || got.Status != Assigned {
		t.Fatalf("claim of %s: %+v %v", task, got, err)
	}
	l := *got.Lease
	if !r.NoteInterrupted(ctx, l, interrupted.WhyRunEnded, RunWork{Head: head, SavedAt: at.Add(-time.Minute)}) {
		t.Fatalf("stop of %s not saved", task)
	}
	if err := r.Leases.Release(l.ID); err != nil {
		t.Fatal(err)
	}
	*at = at.Add(10 * time.Minute)
	r.Invalidate("acme/app")
	return l
}

// A claim whose run stopped is saved as interrupted, with its start, the
// account it called in as, why and when its work was last saved, and the
// claim given back with it isn't counted (#1467). After a restart (a new
// router on the same rows) the task goes out first, before #20, with the
// files its claim held, and they stay held for every other task.
func TestInterruptedIsSavedHeldAndFirst(t *testing.T) {
	t.Parallel()
	at := now
	m, g := &memStops{}, &giveBacksFake{}
	r := stopsRouter(t, stopsFake(), m, g, &at)
	stopRun(t, r, &at, "octo/builder-s-7f3c01a9b2", "#21", []string{"b/**", "c/extra.go"}, "abc")
	if n := g.count("#21"); n != 0 {
		t.Fatalf("%d give-backs counted for a stopped run, want none", n)
	}
	list := m.stops.List("acme/app", 10)
	if len(list) != 1 {
		t.Fatalf("stops %+v, want one", list)
	}
	s := list[0]
	if s.Task != "#21" || s.Start != "s-7f3c01a9b2" || s.Account != "octo" || s.Agent != "octo/builder-s-7f3c01a9b2" ||
		s.Why != interrupted.WhyRunEnded || s.Head != "abc" || !s.SavedAt.Equal(now.Add(-time.Minute)) ||
		!slices.Equal(s.Paths, []string{"b/**", "c/extra.go"}) || s.InARow != 1 {
		t.Fatalf("stop %+v", s)
	}
	r2 := stopsRouter(t, stopsFake(), m, g, &at)
	// Its run is named, so the builder that takes the task over isn't held
	// for the one that stopped (#1474).
	if q, err := r2.Queue(context.Background(), "acme/app"); err != nil || !slices.Equal(q.StoppedRuns, []string{"s-7f3c01a9b2"}) {
		t.Fatalf("stopped runs %v %v, want s-7f3c01a9b2", q.StoppedRuns, err)
	}
	// Another task needing one of its files is refused it.
	ctx := WithHolder(context.Background(), "account:2")
	got, err := r2.Claim(ctx, "acme/app", "octo/b2", "#22", []string{"c/extra.go"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != Conflict || len(got.Skipped) != 1 || !strings.Contains(got.Skipped[0].With, "stopped run of #21") {
		t.Fatalf("claim of #22: %+v, want a conflict with #21's stopped run", got)
	}
	got = next(t, r2, "octo/b3")
	if got.Status != Assigned || got.Task.Ref != "#21" || !slices.Contains(got.Lease.Paths, "c/extra.go") {
		t.Fatalf("next: %+v, want #21 with c/extra.go", got)
	}
	// Its continuation's own claim holds the files now; the stop is kept
	// (its count goes on) until a pull request opens.
	if len(m.stops.List("acme/app", 10)) != 1 {
		t.Fatal("the stop ended when its continuation claimed it")
	}
}

// A pull request open for the task: the work was handed in, nothing is
// saved. Nor for the fix-main claim, or with no store; a store that fails
// saves nothing, and the give-back counts as before.
func TestInterruptedNotSaved(t *testing.T) {
	t.Parallel()
	at := now
	f := stopsFake()
	pr := pull(5, "abc", now)
	pr.Closes, pr.Head.Ref = []int{21}, "feat/21-second"
	f.open = []github.PullRequest{pr}
	f.files = map[int][]string{5: {"b/y.go"}}
	m, g := &memStops{}, &giveBacksFake{}
	r := stopsRouter(t, f, m, g, &at)
	ctx := WithHolder(context.Background(), "account:1")
	next(t, r, "octo/b0") // reads the open pull requests
	l := lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: "#21", Paths: []string{"b/**"}}
	if r.NoteInterrupted(ctx, l, "", RunWork{}) {
		t.Fatal("saved a stop of a task with its pull request open")
	}
	if r.NoteInterrupted(ctx, lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: "#20"}, "", RunWork{HandedIn: true}) {
		t.Fatal("saved a stop of work handed in")
	}
	if r.NoteInterrupted(ctx, lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: FixMainRef}, "", RunWork{}) {
		t.Fatal("saved a stop of the fix-main claim")
	}
	r.Handoffs = &memHandoffs{}
	if r.NoteInterrupted(ctx, lease.Lease{Repo: "acme/app", Agent: "octo/b1", Task: "#20"}, "", RunWork{}) {
		t.Fatal("saved a stop with no store")
	}
	if len(m.stops.List("acme/app", 10)) != 0 {
		t.Fatalf("stops %+v, want none", m.stops.List("acme/app", 10))
	}
	at2 := now
	down := &memStops{}
	r2 := stopsRouter(t, stopsFake(), down, g, &at2)
	got, err := r2.Claim(ctx, "acme/app", "octo/b1", "#20", []string{"a/**"})
	if err != nil || got.Status != Assigned {
		t.Fatalf("claim: %+v %v", got, err)
	}
	down.failStops = true
	if r2.NoteInterrupted(ctx, *got.Lease, "", RunWork{}) {
		t.Fatal("a failed save said saved")
	}
	if err := r2.Leases.Release(got.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if n := g.count("#20"); n != 1 {
		t.Fatalf("%d give-backs counted after a failed save, want 1", n)
	}
	// Stops that can't be read hand nothing out (fail closed).
	at2 = at2.Add(10 * time.Minute)
	r2.Invalidate("acme/app")
	if res := next(t, r2, "octo/b2"); res.Status != Wait || res.Lease != nil {
		t.Fatalf("next with the stops unread: %+v, want a wait", res)
	}
}

// Tasks kept for their own work go first within their group only: never
// past a task of an earlier focus label or priority.
func TestKeptFirstStaysInItsGroup(t *testing.T) {
	t.Parallel()
	tasks := []Task{{Ref: "#1", focus: 0}, {Ref: "#2", focus: 1}, {Ref: "#3", focus: 1, reserved: []string{}}, {Ref: "#4", focus: 1}}
	var refs []string
	for _, x := range keptFirst(tasks) {
		refs = append(refs, x.Ref)
	}
	if want := []string{"#1", "#3", "#2", "#4"}; !slices.Equal(refs, want) {
		t.Fatalf("order %v, want %v", refs, want)
	}
}

// The claim that continues a task knows what its earlier runs left (#1473):
// the stop, the branch pushed, and the run's own line; the run that stopped
// is told its task was taken over from then on, not before. A first claim,
// a renewed one and one that can't read what was saved know nothing.
func TestClaimKnowsThePast(t *testing.T) {
	t.Parallel()
	at := now
	m, g := &memStops{}, &giveBacksFake{}
	r := stopsRouter(t, stopsFake(), m, g, &at)
	r.Leases.Now = func() time.Time { return at }
	ctx := WithHolder(context.Background(), "account:2")
	first, err := r.Claim(ctx, "acme/app", "octo/b9", "#22", []string{"b/x.go"})
	if err != nil || first.Status != Assigned || first.Past != nil {
		t.Fatalf("a first claim: %+v %v, want no past", first.Past, err)
	}
	// Given back with a line, no run stopped: only the line is known.
	r.NoteGiveBackWhy("acme/app", "#22", "read the design, built nothing")
	if err := r.Leases.Release(first.Lease.ID); err != nil {
		t.Fatal(err)
	}
	at = at.Add(10 * time.Minute)
	r.Invalidate("acme/app")
	second, err := r.Claim(ctx, "acme/app", "octo/b8", "#22", []string{"b/x.go"})
	if err != nil || second.Past == nil || second.Past.Stop != nil || second.Past.Line != "read the design, built nothing" {
		t.Fatalf("given back with a line: %+v %v", second.Past, err)
	}
	// Mergepace's own reason isn't the run's line.
	r.NoteGiveBackWhy("acme/app", "#22", RunEndedWhy)
	if err := r.Leases.Release(second.Lease.ID); err != nil {
		t.Fatal(err)
	}
	if l := r.leftLine(ctx, "acme/app", "#22", Handoff{}); l != "" {
		t.Errorf("the run's line is %q, want none", l)
	}

	stopped := stopRun(t, r, &at, "octo/builder-s-7f3c01a9b2", "#21", []string{"b/**"}, "abc")
	if err := m.SaveHandoff(ctx, "acme/app", Handoff{Task: "#21", Branch: "feat/21-second", Agent: stopped.Agent, Why: UnfinishedWhy, SavedAt: at}, 0, 0); err != nil {
		t.Fatal(err)
	}
	if _, told, _ := r.Leases.Ended(stopped.ID, at); told {
		t.Fatal("the run is told something before its task went on")
	}
	r.Invalidate("acme/app")
	got, err := r.Next(ctx, "acme/app", "octo/b2")
	if err != nil || got.Task == nil || got.Task.Ref != "#21" || got.Past == nil {
		t.Fatalf("next: %+v %v, want #21 with its past", got, err)
	}
	p := got.Past
	if p.Stop == nil || p.Stop.Why != interrupted.WhyRunEnded || p.Pushed != "feat/21-second" || p.PR != 0 || p.Main == "" || p.Line != "" {
		t.Errorf("past %+v, want the stop, the pushed branch, the default branch and no line of its own", p)
	}
	if e, told, err := r.Leases.Ended(stopped.ID, at); err != nil || !told || e.Reason != lease.EndTakenOver {
		t.Errorf("the run that stopped is told %+v %v %v, want taken_over", e, told, err)
	}
	if again, err := r.Next(ctx, "acme/app", "octo/b2"); err != nil || again.Task == nil || again.Task.Ref != "#21" || again.Past != nil {
		t.Errorf("renewed: %+v %v, want no past: the work is its own", again.Past, err)
	}
}
