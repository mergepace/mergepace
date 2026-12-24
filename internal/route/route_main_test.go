package route

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
)

// A red main stops merges, not work (#3939): once someone holds the
// fix-main task, next_task hands out the other tasks as on a green main.
func TestNextHandsOutWorkWhileMainIsRed(t *testing.T) {
	f := baseFake()
	f.runs = []codehost.Run{
		{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)},
		{Name: "ci", Result: codehost.RunPassed, Created: now.Add(-time.Hour)},
	}
	r := newRouter(t, f)
	r.Leases.Grant("acme/app", "builder-1", FixMainRef, nil, time.Hour, now)
	res, err := r.Next(context.Background(), "acme/app", "builder-2")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Why != "" || res.Task == nil || res.Task.Ref == FixMainRef || res.Lease == nil {
		t.Fatalf("got %+v, want another task while main is red", res)
	}
}

func TestWhyMainBroken(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	// Nobody holds the fix-main task: claim_task on another task is granted
	// (#3939); next_task would give the fix-main task first.
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", "fix-css", []string{"web/src/app.css"}); res.Status != Assigned || res.Why != "" {
		t.Errorf("claim: got %+v, want it granted while main is red", res)
	}
	r.Leases.ReleaseTaskAs("acme/app", "fix-css", "done")
	// Someone holds it: a claim on it waits, told who is fixing main and
	// that only merges wait; next_task hands out other work.
	r.Leases.Grant("acme/app", "builder-9", FixMainRef, nil, time.Hour, now)
	want := "Tests are failing on main and builder-9 is fixing them. Merges wait for the fix; call next_task for other work."
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", FixMainRef, nil); res.Status != Wait || res.Why != MainBroken || res.Reason != want || res.Task != nil || res.Lease != nil {
		t.Errorf("claim fix-main: got %+v, want wait main_broken", res)
	}
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status != Assigned || res.Why != "" || res.Task == nil || res.Task.Ref == FixMainRef {
		t.Errorf("next: got %+v, want another task", res)
	}
	// The pace counts as on a green main: slow merges hold back one more
	// agent, with the pace's own answer (not main_broken).
	f = baseFake()
	f.runs = redRuns()
	f.recent = []github.PullRequest{merged(9), merged(10), merged(12)}
	r = newRouter(t, f)
	r.Config.Pace.MinAgents = 1
	r.Leases.Grant("acme/app", "builder-1", "#99", []string{"x/**"}, time.Hour, now)
	r.Leases.Grant("acme/app", "builder-9", FixMainRef, nil, time.Hour, now)
	if res, _ := r.Next(ctx, "acme/app", "builder-2"); res.Status != Wait || res.Why != PaceReached || res.Pace == nil {
		t.Errorf("main red and slow merges: got %+v, want pace_reached", res)
	}
	if res, _ := r.Claim(ctx, "acme/app", "builder-2", "fix-css", []string{"web/src/app.css"}); res.Why != PaceReached {
		t.Errorf("claim, main red and slow merges: got %+v, want pace_reached", res)
	}
	// An agent that already holds a task keeps it while main is red.
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status != Assigned || res.Why != "" || res.Task.Ref != "#99" {
		t.Errorf("held task: got %+v, want it renewed", res)
	}
}

// otherWork reports whether next_task or claim_task answered res as on a
// green main while main is red and the fix-main task isn't free (#3939):
// not main_broken, and not the fix-main task.
func otherWork(res Result) bool {
	return res.Why != MainBroken && (res.Task == nil || res.Task.Ref != FixMainRef) && (res.Status == Assigned || res.Why != "")
}

func TestFixMainRefIsTheDispatchersTask(t *testing.T) {
	if FixMainRef != dispatch.FixMainTask {
		t.Fatalf("route.FixMainRef = %q, dispatch.FixMainTask = %q: the dispatcher must read the claim the router grants", FixMainRef, dispatch.FixMainTask)
	}
}

func TestFixMainOfferedOnlyWhileMainIsRed(t *testing.T) {
	ctx := context.Background()
	// Green: the usual tasks, and no fix-main task in the list.
	r := newRouter(t, baseFake())
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range q.Tasks {
		if task.Ref == FixMainRef {
			t.Fatal("the fix-main task is listed while main is green")
		}
	}
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status != Assigned || res.Task.Ref == FixMainRef {
		t.Fatalf("green main: got %+v, want an issue", res.Task)
	}
	// Red: listed first and free.
	f := baseFake()
	f.runs = redRunsWithIDs()
	r = newRouter(t, f)
	q, err = r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(q.Tasks) == 0 || q.Tasks[0].Ref != FixMainRef || q.Tasks[0].WaitsFor != "" || q.Tasks[0].PathsNeedLook || q.Titles[FixMainRef] != `Fix "test" and "lint" on main` {
		t.Fatalf("red main: queue = %+v, want the fix-main task first and free", q.Tasks)
	}
	// Taken: no longer listed as free.
	r.Leases.Grant("acme/app", "builder-1", FixMainRef, nil, time.Hour, now)
	q, _ = r.Queue(ctx, "acme/app")
	for _, task := range q.Tasks {
		if task.Ref == FixMainRef {
			t.Fatal("the fix-main task is listed while someone holds it")
		}
	}
}

func TestFixMainHandedOutFirst(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRunsWithIDs()
	f.urgent = []int{12}                                               // even before an urgent issue
	f.recent = []github.PullRequest{merged(9), merged(10), merged(12)} // and whatever the pace says
	r := newRouter(t, f)
	r.Config.Pace.MinAgents = 1
	r.Leases.Grant("acme/app", "builder-9", "#99", []string{"x/**"}, time.Hour, now)
	res, err := r.Next(ctx, "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Why != "" || res.Task == nil || res.Lease == nil {
		t.Fatalf("got %+v, want the fix-main task", res)
	}
	task := res.Task
	if task.Ref != FixMainRef || task.Title != `Fix "test" and "lint" on main` || len(task.Paths) != 0 || len(res.Lease.Paths) != 0 || task.Number != 0 {
		t.Fatalf("task = %+v, lease paths %v: want fix-main with no files", task, res.Lease.Paths)
	}
	want := "Find why \"test\" and \"lint\" fail on main, fix it in one small pull request, and say which run you fixed.\n\n" +
		"Push the fix to the branch " + r.fixBranch("acme/app", res.Lease.ID) + " and open the pull request from it: while main fails, only a pull request from that branch may merge, and while it is open no one else is given this task.\n\n" +
		"Failing runs on main:\n" +
		"- test: run 42, commit fedcba9, 2026-10-31 14:59 UTC\n" +
		"- lint: run 41, commit 0123456, 2026-10-31 14:57 UTC"
	if task.Body != want {
		t.Fatalf("body =\n%s\nwant\n%s", task.Body, want)
	}
	if task.DoneWhen == "" {
		t.Error("the task doesn't say when it is done")
	}
	// The same text for every agent: the fixer renewing gets it again.
	again, _ := r.Next(ctx, "acme/app", "builder-1")
	if again.Status != Assigned || again.Task.Ref != FixMainRef || again.Task.Body != want || again.Lease.ID != res.Lease.ID {
		t.Fatalf("renewal: got %+v, want the same fix-main task and claim", again)
	}
}

func TestFixMainOneAgentAtATime(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	var wg sync.WaitGroup
	results := make([]Result, 8)
	for i := range results {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], _ = r.Next(ctx, "acme/app", fmt.Sprintf("builder-%d", i))
		}(i)
	}
	wg.Wait()
	fixers := 0
	for _, res := range results {
		switch {
		case res.Status == Assigned && res.Task.Ref == FixMainRef:
			fixers++
		case res.Why == MainBroken:
			// The others get other work, as on a green main (#3939).
			t.Errorf("got %+v, want fix-main or other work", res)
		}
	}
	if fixers != 1 {
		t.Fatalf("%d agents got the fix-main task, want 1", fixers)
	}
}

func TestFixMainClaim(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	res, err := r.Claim(ctx, "acme/app", "builder-1", FixMainRef, []string{"api/openapi.yaml"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Assigned || res.Task.Ref != FixMainRef || res.Task.Title != `Fix "ci" on main` || len(res.Lease.Paths) != 0 {
		t.Fatalf("got %+v, want the fix-main task with no files", res)
	}
	// Its files stay free: PR #7's files don't clash with it, and nobody's
	// task clashes with it.
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", FixMainRef, []string{"x"}); res.Status != Assigned || res.Lease.ID == "" || res.Reason != "Claim renewed." {
		t.Fatalf("claim again: got %+v, want it renewed", res)
	}
	// A second agent's claim on it waits; its next_task gets other work.
	if res := must(r.Claim(ctx, "acme/app", "builder-2", FixMainRef, []string{"x"})); res.Status != Wait || res.Why != MainBroken || !strings.Contains(res.Reason, "builder-1 is fixing them") {
		t.Errorf("second agent's claim: got %+v, want wait main_broken naming builder-1", res)
	}
	if res := must(r.Next(ctx, "acme/app", "builder-2")); !otherWork(res) {
		t.Errorf("second agent's next_task: got %+v, want other work", res)
	}
	// Green main: nothing to fix.
	r = newRouter(t, baseFake())
	if res, _ := r.Claim(ctx, "acme/app", "builder-1", FixMainRef, []string{"x"}); res.Status != Empty || res.Why != NoFreeTask || res.Lease != nil {
		t.Fatalf("green main: got %+v, want empty", res)
	}
}

// The probe from PR #440's review: a fixer that gives its claim back after
// opening its pull request still holds the fix-main task while that pull
// request is open; once it closes unmerged and main is still red, the task
// is handed out again (#443). The pull request is octo's on the branch the
// claim named (recorded on its claim_granted event, #3061), so builder-2
// (no owner) can't take it as its own.
func TestFixMainHeldByItsPullRequest(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	r.CacheFor = -1 // read the open pull requests on every call
	res := must(r.Next(ctx, "acme/app", "builder-1"))
	if res.Status != Assigned || res.Task.Ref != FixMainRef {
		t.Fatalf("builder-1: got %+v, want the fix-main task", res)
	}
	// builder-1 opens its pull request on the claim's branch and gives the
	// claim back.
	pr := samePull(20, recordFixClaim(r, res.Lease.ID, now), "octo")
	pr.Fixes = []string{FixMainRef}
	f.open = append(f.open, pr)
	if err := r.Leases.Release(res.Lease.ID); err != nil {
		t.Fatal(err)
	}
	want := "Tests are failing on main and PR #20 is fixing them. Merges wait for the fix; call next_task for other work."
	if res := must(r.Claim(ctx, "acme/app", "builder-2", FixMainRef, []string{"x"})); res.Status != Wait || res.Why != MainBroken || res.Reason != want || res.Lease != nil {
		t.Errorf("claim fix-main: got %+v, want wait main_broken naming PR #20", res)
	}
	// Other work goes on (#3939).
	for name, res := range map[string]Result{
		"next":            must(r.Next(ctx, "acme/app", "builder-2")),
		"claim other":     must(r.Claim(ctx, "acme/app", "builder-3", "fix-css", []string{"web/src/app.css"})),
		"next, builder-1": must(r.Next(ctx, "acme/app", "builder-1")),
	} {
		if !otherWork(res) {
			t.Errorf("%s: got %+v, want other work", name, res)
		}
	}
	// Fresh: a page's Queue starts a background read when its snapshot is
	// due, which with CacheFor -1 is always. That read would race the
	// closing below (reading f.open while it changes) and the last Next
	// could join it and still see PR #20 open (#752).
	q, err := r.Queue(Fresh(ctx), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range q.Tasks {
		if task.Ref == FixMainRef {
			t.Error("the fix-main task is listed as free while its pull request is open")
		}
	}
	// The pull request closes unmerged; main is still red: free again.
	f.open = f.open[:len(f.open)-1]
	if res := must(r.Next(ctx, "acme/app", "builder-5")); res.Status != Assigned || res.Task.Ref != FixMainRef {
		t.Fatalf("after the pull request closed: got %+v, want the fix-main task", res)
	}
}

// #455: a fix-main pull request opened before main last turned green is
// from an earlier break and holds nothing; one opened after it does. With
// no green run in the list, the break counts from when main has surely been
// red (redSeen), as the merge brake counts it (#3061): one opened before
// that holds nothing either. next_task, the queue and MainState agree.
func TestFixMainPullFromAnEarlierBreakDoesNotHold(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		runs   []codehost.Run
		opened time.Time
		holds  bool
	}{
		{"opened before the last green", redRuns(), now.Add(-3 * time.Hour), false},
		{"opened after the last green", redRuns(), now.Add(-30 * time.Minute), true},
		{"no green run in the list", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)}}, now.Add(-72 * time.Hour), false},
		{"no green run in the list, opened since", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)}}, now, true},
		{"opening time unknown", redRuns(), time.Time{}, true},
		{"another workflow never passed in the list", append(redRuns(), codehost.Run{Name: "lint", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)}), now.Add(-3 * time.Hour), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := baseFake()
			f.runs = c.runs
			r := newRouter(t, f)
			r.CacheFor = -1
			pr := samePull(20, recordFixClaim(r, "lease-1", now), "octo")
			pr.Fixes = []string{FixMainRef}
			pr.CreatedAt = c.opened
			f.open = append(f.open, pr)
			ms, err := r.MainState(ctx, "acme/app")
			if err != nil {
				t.Fatal(err)
			}
			if fix := slices.Contains(ms.FixPulls, 20); fix != c.holds {
				t.Errorf("merge brake: PR #20 is the fix = %v, want %v (%+v)", fix, c.holds, ms)
			}
			// The queue lists the task as free unless the pull request holds it.
			q, err := r.Queue(ctx, "acme/app")
			if err != nil {
				t.Fatal(err)
			}
			listed := false
			for _, task := range q.Tasks {
				if task.Ref == FixMainRef {
					listed = true
				}
			}
			if listed == c.holds {
				t.Errorf("queue lists fix-main = %v, but the pull request holds it = %v", listed, c.holds)
			}
			res := must(r.Next(ctx, "acme/app", "builder-2"))
			if c.holds && !otherWork(res) {
				t.Errorf("next: got %+v, want other work", res)
			}
			if !c.holds && (res.Status != Assigned || res.Task.Ref != FixMainRef) {
				t.Errorf("next: got %+v, want the fix-main task", res)
			}
		})
	}
}

// A rival's active fix-main claim still makes the marked pull request
// owner's claim_task wait, naming the rival, with no own_pull (#450's
// review).
func TestFixMainRivalsClaimBeatsTheOwnersPull(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	pr := samePull(20, "fix-tests", "octo")
	pr.Fixes = []string{FixMainRef}
	f.open = append(f.open, pr)
	r := newRouter(t, f)
	r.CacheFor = -1
	if _, err := r.Leases.Grant("acme/app", "rival/builder-2", FixMainRef, nil, time.Hour, now); err != nil {
		t.Fatal(err)
	}
	res := must(r.Claim(ctx, "acme/app", "octo/builder-1", FixMainRef, []string{"x"}))
	if res.Status != Wait || res.Why != MainBroken || res.Own != nil || res.Lease != nil || !strings.Contains(res.Reason, "rival/builder-2") {
		t.Fatalf("got %+v, want wait main_broken naming rival/builder-2 and no own_pull", res)
	}
}

// #450's review: the fix-main pull request must be fixable after review
// while main is red. claim_task on the fix-main task by the pull request's
// owner is granted and names it (own_pull), as for any task's own pull
// request; anyone else's claim, and every next_task, still waits.
func TestFixMainClaimByItsPullRequestsOwner(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	r.CacheFor = -1
	branch := recordFixClaim(r, "lease-1", now)
	pr := samePull(20, branch, "octo")
	pr.Fixes = []string{FixMainRef}
	f.open = append(f.open, pr)
	want := "Tests are failing on main and PR #20 is fixing them. Merges wait for the fix; call next_task for other work."
	for name, res := range map[string]Result{
		"someone else claims fix-main": must(r.Claim(ctx, "acme/app", "rival/builder-2", FixMainRef, []string{"x"})),
		"no owner claims fix-main":     must(r.Claim(ctx, "acme/app", "builder-2", FixMainRef, []string{"x"})),
	} {
		if res.Status != Wait || res.Why != MainBroken || res.Reason != want || res.Lease != nil {
			t.Errorf("%s: got %+v, want wait main_broken naming PR #20", name, res)
		}
	}
	// next_task doesn't give the owner fix-main (anyone's marked pull
	// request holds it there): other work instead (#3939).
	if res := must(r.Next(ctx, "acme/app", "octo/builder-1")); !otherWork(res) {
		t.Errorf("the owner's next_task: got %+v, want other work", res)
	}
	res := must(r.Claim(ctx, "acme/app", "octo/builder-1", FixMainRef, []string{"x"}))
	if res.Status != Assigned || res.Task.Ref != FixMainRef || res.Lease == nil {
		t.Fatalf("owner: got %+v, want the fix-main task", res)
	}
	if res.Own == nil || *res.Own != (OwnPull{Number: 20, Branch: branch}) {
		t.Fatalf("owner: own pull %+v, want #20 on %s", res.Own, branch)
	}
	if !strings.Contains(res.Reason, "#20") {
		t.Errorf("owner: reason %q doesn't name #20", res.Reason)
	}
	// Claiming again renews and still names the pull request.
	again := must(r.Claim(ctx, "acme/app", "octo/builder-1", FixMainRef, []string{"x"}))
	if again.Status != Assigned || again.Lease == nil || again.Lease.ID != res.Lease.ID || again.Own == nil || again.Own.Number != 20 {
		t.Fatalf("renewal: got %+v own %+v, want the same claim naming #20", again, again.Own)
	}
	// Now the owner's claim holds the task too: someone else still waits.
	if other := must(r.Claim(ctx, "acme/app", "rival/builder-2", FixMainRef, []string{"x"})); other.Status != Wait || other.Why != MainBroken {
		t.Fatalf("someone else after the owner's claim: got %+v, want wait main_broken", other)
	}
}

// A listed agent account's marked pull request is any claimer's own, as for
// any task (#73, #448): the session fixing its review findings gets the
// fix-main task and the pull request's branch.
func TestFixMainClaimByAKnownAgentsPullRequest(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	branch := recordFixClaim(r, "lease-1", now)
	pr := samePull(21, branch, "claude[bot]")
	pr.Fixes = []string{FixMainRef}
	f.open = append(f.open, pr)
	if res := must(r.Next(ctx, "acme/app", "rival/builder-3")); !otherWork(res) {
		t.Fatalf("next: got %+v, want other work", res)
	}
	res := must(r.Claim(ctx, "acme/app", "rival/builder-3", FixMainRef, []string{"x"}))
	if res.Status != Assigned || res.Own == nil || *res.Own != (OwnPull{Number: 21, Branch: branch}) {
		t.Fatalf("claim: got %+v own %+v, want the fix-main task naming #21", res, res.Own)
	}
}

// #3061: a pull request that says it fixes main ("Fixes mergepace:fix-main")
// from a branch Mergepace never named for a fix-main claim (a fixer that
// pushed to a branch of its own, or a claim whose record is gone) isn't the
// fix: the merge brake refuses it, so it mustn't hold the task either, or
// main stays red with nobody fixing it. next_task, claim_task, the queue,
// FixMainPulls and MainState all agree, and MainState names it.
func TestFixMainNotHeldByAMarkedPullOnAnotherBranch(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	r.CacheFor = -1
	recordFixClaim(r, "lease-1", now) // a claim of this break, on another branch
	pr := samePull(20, "fix-tests", "octo")
	pr.Fixes = []string{FixMainRef}
	f.open = append(f.open, pr)
	ms, err := r.MainState(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if len(ms.FixPulls) != 0 || !slices.Equal(ms.Unrecognised, []int{20}) {
		t.Fatalf("merge brake: %+v, want no fix and #20 unrecognised", ms)
	}
	if got, err := r.FixMainPulls(ctx, "acme/app"); err != nil || len(got) != 0 {
		t.Fatalf("dispatcher: fix pulls %v (%v), want none, as the merge brake", got, err)
	}
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(q.Tasks, func(task Queued) bool { return task.Ref == FixMainRef }) {
		t.Errorf("queue %+v: the fix-main task isn't listed as free", q.Tasks)
	}
	if res := must(r.Next(ctx, "acme/app", "builder-2")); res.Status != Assigned || res.Task.Ref != FixMainRef {
		t.Fatalf("next: got %+v, want the fix-main task", res)
	}
	// Once the pull request is on the claim's branch it is the fix, for
	// every one of them.
	f.open[len(f.open)-1].Head.Ref = r.fixBranch("acme/app", "lease-1")
	r.Invalidate("acme/app")
	if ms, _ := r.MainState(ctx, "acme/app"); !slices.Equal(ms.FixPulls, []int{20}) || len(ms.Unrecognised) != 0 {
		t.Fatalf("on the claim's branch: %+v, want #20 the fix", ms)
	}
	if got, _ := r.FixMainPulls(ctx, "acme/app"); !slices.Equal(got, []int{20}) {
		t.Fatalf("dispatcher on the claim's branch: %v, want [20]", got)
	}
}

// Anyone can open a pull request from a fork and write the marker: it
// doesn't hold the fix-main task back.
func TestFixMainNotHeldByAForksPullRequest(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	fork := fixMainPull(21)
	fork.Head.Repo = &github.Repo{FullName: "mallory/app"}
	f.open = append(f.open, fork)
	r := newRouter(t, f)
	// The queue lists it as free (taken's fork guard), then next_task
	// hands it out (fixMainPulls' fork guard).
	q, err := r.Queue(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, task := range q.Tasks {
		if task.Ref == FixMainRef {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("queue %+v: the fix-main task isn't listed as free while only a fork's pull request carries the marker", q.Tasks)
	}
	if res := must(r.Next(ctx, "acme/app", "builder-1")); res.Status != Assigned || res.Task.Ref != FixMainRef {
		t.Fatalf("got %+v, want the fix-main task", res)
	}
}

// claim_task on the fix-main task by an agent that already holds another
// task grants it next to the held one (docs/connector.md, "Fixing a broken
// main"); next_task instead keeps the held task.
func TestFixMainClaimNextToAHeldTask(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	held, err := r.Leases.Grant("acme/app", "builder-1", "#99", []string{"x/**"}, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	if res := must(r.Next(ctx, "acme/app", "builder-1")); res.Status != Assigned || res.Task.Ref != "#99" {
		t.Fatalf("next: got %+v, want the held #99", res)
	}
	res := must(r.Claim(ctx, "acme/app", "builder-1", FixMainRef, []string{"x"}))
	if res.Status != Assigned || res.Task.Ref != FixMainRef || res.Lease.ID == held.ID {
		t.Fatalf("claim: got %+v, want the fix-main task with its own claim", res)
	}
	tasks := map[string]bool{}
	for _, l := range r.Leases.Active("acme/app", now) {
		if l.Agent == "builder-1" {
			tasks[l.Task] = true
		}
	}
	if !tasks["#99"] || !tasks[FixMainRef] || len(tasks) != 2 {
		t.Fatalf("builder-1 holds %v, want #99 and the fix-main task", tasks)
	}
}

func TestFixMainEndsWhenMainIsGreen(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	log := &events.Log{}
	r.Events = log
	var ended []string
	r.Leases.OnEvent = func(kind string, l lease.Lease) {
		if l.Task == FixMainRef && kind != "granted" {
			ended = append(ended, kind)
		}
	}
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Task == nil || res.Task.Ref != FixMainRef {
		t.Fatalf("got %+v, want the fix-main task", res)
	}
	// Still red: nothing ends.
	r.Invalidate("acme/app")
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	if len(ended) != 0 || len(log.Recent("acme/app", 10)) != 0 {
		t.Fatalf("ended %v, events %v while main is still red", ended, log.Recent("acme/app", 10))
	}
	// Green again (whoever fixed it): the claim ends as done, once.
	f.runs = append([]codehost.Run{{Name: "ci", Result: codehost.RunPassed, Created: now}}, redRuns()...)
	r.Invalidate("acme/app")
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	r.Invalidate("acme/app")
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ended, []string{"done"}) {
		t.Fatalf("fix-main claim ended as %v, want done", ended)
	}
	evs := log.Recent("acme/app", 10)
	if len(evs) != 1 || evs[0].Kind != events.MainFixed || evs[0].Agent != "builder-1" || evs[0].Task != FixMainRef {
		t.Fatalf("events = %+v, want one main_fixed for builder-1", evs)
	}
	// The task is gone: the agent gets ordinary work.
	if res, _ := r.Next(ctx, "acme/app", "builder-1"); res.Status != Assigned || res.Task.Ref == FixMainRef {
		t.Fatalf("after main is green: got %+v, want an issue", res.Task)
	}
	q, _ := r.Queue(ctx, "acme/app")
	for _, task := range q.Tasks {
		if task.Ref == FixMainRef {
			t.Fatal("the fix-main task is still listed once main is green")
		}
	}
}

func TestMainFixedWithoutAClaim(t *testing.T) {
	ctx := context.Background()
	// Red then green with nobody fixing: main_fixed with no agent.
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	log := &events.Log{}
	r.Events = log
	r.Status(ctx, "acme/app")
	f.runs = nil
	r.Invalidate("acme/app")
	r.Status(ctx, "acme/app")
	if evs := log.Recent("acme/app", 10); len(evs) != 1 || evs[0].Kind != events.MainFixed || evs[0].Agent != "" {
		t.Fatalf("events = %+v, want one main_fixed with no agent", evs)
	}
	// Never red: nothing recorded.
	r = newRouter(t, baseFake())
	log = &events.Log{}
	r.Events = log
	r.Status(ctx, "acme/app")
	if evs := log.Recent("acme/app", 10); len(evs) != 0 {
		t.Fatalf("events = %+v while main was never red", evs)
	}
	// After a restart this server never saw main red, but a claim on the
	// fix-main task shows it was: it ends and main_fixed is recorded.
	r = newRouter(t, baseFake())
	log = &events.Log{}
	r.Events = log
	r.Leases.Grant("acme/app", "builder-3", FixMainRef, nil, time.Hour, now)
	r.Status(ctx, "acme/app")
	if evs := log.Recent("acme/app", 10); len(evs) != 1 || evs[0].Agent != "builder-3" {
		t.Fatalf("events = %+v, want main_fixed for builder-3", evs)
	}
	if len(r.Leases.Active("acme/app", now)) != 0 {
		t.Fatal("the fix-main claim outlived a green main")
	}
	// A read of the runs that fails says nothing about main: no claim ends.
	f = baseFake()
	f.runs = redRuns()
	r = newRouter(t, f)
	r.Src = &runsDown{f}
	r.Leases.Grant("acme/app", "builder-3", FixMainRef, nil, time.Hour, now)
	r.Status(ctx, "acme/app")
	if len(r.Leases.Active("acme/app", now)) != 1 {
		t.Fatal("the fix-main claim ended though the runs couldn't be read")
	}
}

func TestFixMainBodyWithoutRuns(t *testing.T) {
	task := fixMainTask(nil, "")
	want := "Find why tests fail on main, fix it in one small pull request, and say which run you fixed.\n\n" +
		"Mergepace couldn't list the failing runs just now. Look at the newest CI runs on main to find the one that fails."
	if task.Ref != FixMainRef || task.Title != "Fix the failing tests on main" || task.Body != want {
		t.Fatalf("task = %+v, want the fix-main task saying where to look", task)
	}
	// A default branch with another name is named in the list.
	got := fixMainBody("trunk", "", []codehost.Run{{ID: "7", Name: "ci\nline two"}})
	if !strings.Contains(got, "Failing runs on trunk:\n- ci line two: run 7") {
		t.Fatalf("body = %q", got)
	}
	// A held fix-main task renewed with no snapshot cached still has its text.
	r := newRouter(t, baseFake())
	if got := r.cachedTask("acme/app", FixMainRef, nil, ""); got.Title != "Fix the failing tests on main" || got.Body != want {
		t.Fatalf("cached task = %+v", got)
	}
}

// While the settings can't be read, a fix-main claim keeps the branch it
// was given at grant (#1193), never one under the fallback prefix; with no
// record of it, none (no pull request counts as the fix).
func TestFixBranchKeptWhileSettingsUnknown(t *testing.T) {
	r := newRouter(t, baseFake())
	r.Events = &events.Log{}
	cfg := config.Default()
	cfg.Agents.BranchPrefixes = []string{"claude/"}
	r.ConfigFor = func(string) (config.Config, error) { return cfg, nil }
	l, err := r.Leases.Grant("acme/app", "builder-1", FixMainRef, nil, time.Hour, now)
	if err != nil {
		t.Fatal(err)
	}
	given := r.fixBranch("acme/app", l.ID)
	if !strings.HasPrefix(given, "claude/fix-main-") {
		t.Fatalf("given %q, want it under claude/", given)
	}
	r.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Task: FixMainRef, Agent: l.Agent, Detail: r.FixMainDetail(l, ""), At: now})
	other, _ := r.Leases.Grant("acme/app", "builder-2", "#10", []string{"api/**"}, time.Hour, now)

	r.ConfigFor = func(string) (config.Config, error) { return config.Config{}, errors.New("ID unknown") }
	if got := r.fixBranch("acme/app", l.ID); got != given {
		t.Fatalf("settings unknown: %q, want the branch given at grant %q", got, given)
	}
	if got := r.fixBranch("acme/app", other.ID); got != "" {
		t.Fatalf("settings unknown, no branch recorded: %q, want none", got)
	}
}

// After a restart, a redelivered run of a workflow that GitHub's fresh list
// no longer holds (renamed, deleted, or past mainRunsRead) must not set
// main's state from its stale body; a run GitHub still lists still counts
// (#1820).
func TestNoteMainRunStaleRedeliveryAfterRestart(t *testing.T) {
	t.Parallel()

	t.Run("a run missing from the fresh list changes nothing", func(t *testing.T) {
		t.Parallel()
		f := baseFake()
		f.runs = []codehost.Run{mainRunAt(1, "ci", "success", now.Add(-time.Minute))}
		r := newRouter(t, f)
		// A restart: nothing in memory, main_green was the state. An old
		// "oldflow" failure, whose workflow is no longer in the list, is
		// redelivered as the first call.
		stale := mainRunAt(99, "oldflow", "failure", now.Add(-time.Hour))
		if e, err := r.NoteMainRun(context.Background(), "acme/app", "main", stale, nil); err != nil || e != nil {
			t.Fatalf("stale redelivery: got event %+v (err %v); want nothing", e, err)
		}
		// Main stays green: the current ci success says nothing new.
		if e, err := r.NoteMainRun(context.Background(), "acme/app", "main", f.runs[0], nil); err != nil || e != nil {
			t.Fatalf("current success: got event %+v (err %v); want nothing", e, err)
		}
	})

	t.Run("a run the fresh list still holds counts", func(t *testing.T) {
		t.Parallel()
		f := baseFake()
		lint := mainRunAt(2, "lint", "failure", now.Add(-time.Minute))
		f.runs = []codehost.Run{lint, mainRunAt(1, "ci", "success", now.Add(-2*time.Minute))}
		r := newRouter(t, f)
		// A restart: lint's own failure, listed by GitHub, is delivered.
		e, err := r.NoteMainRun(context.Background(), "acme/app", "main", lint, nil)
		if err != nil {
			t.Fatal(err)
		}
		if e == nil || e.Kind != events.MainRed || e.Detail != lint.SHA[:12] {
			t.Fatalf("listed failure: got %+v; want main_red at %s", e, lint.SHA[:12])
		}
	})

	t.Run("a new run newer than every listed run of its workflow counts", func(t *testing.T) {
		t.Parallel()
		f := baseFake()
		f.runs = []codehost.Run{mainRunAt(1, "ci", "success", now.Add(-2*time.Minute))}
		r := newRouter(t, f)
		// GitHub's list doesn't show this brand-new failure yet.
		fresh := mainRunAt(7, "ci", "failure", now.Add(-time.Minute))
		e, err := r.NoteMainRun(context.Background(), "acme/app", "main", fresh, nil)
		if err != nil {
			t.Fatal(err)
		}
		if e == nil || e.Kind != events.MainRed {
			t.Fatalf("new failure: got %+v; want main_red", e)
		}
	})

	t.Run("an older run of a listed workflow, absent from the list, is ignored", func(t *testing.T) {
		t.Parallel()
		f := baseFake()
		f.runs = []codehost.Run{mainRunAt(1, "ci", "success", now.Add(-time.Minute))}
		r := newRouter(t, f)
		old := mainRunAt(8, "ci", "failure", now.Add(-time.Hour))
		if e, err := r.NoteMainRun(context.Background(), "acme/app", "main", old, nil); err != nil || e != nil {
			t.Fatalf("old run: got event %+v (err %v); want nothing", e, err)
		}
	})
}

// #2292: Status links the newest failing run on main that has a link, from
// the runs already read for the signals; "" while main is green or no
// failing run has a link.
func TestStatusMainFailingLink(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		runs []codehost.Run
		want string
	}{
		{"newest failing", []codehost.Run{
			{Name: "lint", Result: codehost.RunFailed, Failure: codehost.FailureTests, WebURL: "https://ci.example/run/2", Created: now.Add(-2 * time.Minute)},
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, WebURL: "https://ci.example/run/3", Created: now.Add(-time.Minute)},
			{Name: "ci", Result: codehost.RunPassed, WebURL: "https://ci.example/run/1", Created: now.Add(-time.Hour)},
		}, "https://ci.example/run/3"},
		{"newest has no link", []codehost.Run{
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)},
			{Name: "lint", Result: codehost.RunFailed, Failure: codehost.FailureTests, WebURL: "https://ci.example/run/2", Created: now.Add(-2 * time.Minute)},
		}, "https://ci.example/run/2"},
		{"no link", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, Created: now.Add(-time.Minute)}}, ""},
		{"too long", []codehost.Run{{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, WebURL: "https://ci.example/" + strings.Repeat("a", maxRunLink), Created: now.Add(-time.Minute)}}, ""},
		{"green", []codehost.Run{
			{Name: "ci", Result: codehost.RunPassed, WebURL: "https://ci.example/run/5", Created: now.Add(-time.Minute)},
			{Name: "ci", Result: codehost.RunFailed, Failure: codehost.FailureTests, WebURL: "https://ci.example/run/4", Created: now.Add(-time.Hour)},
		}, ""},
	}
	for _, c := range cases {
		f := baseFake()
		f.runs = c.runs
		st, err := newRouter(t, f).Status(context.Background(), "acme/app")
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if st.MainFailingLink != c.want || st.MainRed != (c.name != "green") {
			t.Errorf("%s: link %q, red %v; want %q", c.name, st.MainFailingLink, st.MainRed, c.want)
		}
	}
}

// While main's state isn't known (its runs couldn't be read), no ordinary
// task goes out on a guess (fail closed), even once someone holds the
// fix-main task: the agents still wait, told who is fixing main (#3939
// hands out other work only while main is known to be red).
func TestMainUnknownAndFixMainHeldHandsOutNoOrdinaryTask(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	r.Src = &runsFailFirst{fake: f}
	r.Leases.Grant("acme/app", "builder-9", FixMainRef, nil, time.Hour, now)
	res, err := r.Next(Fresh(context.Background()), "acme/app", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if res.Status != Wait || res.Why != MainBroken || res.Task != nil || res.Lease != nil || !strings.Contains(res.Reason, "builder-9") {
		t.Fatalf("main not known: got %+v, want wait main_broken naming builder-9", res)
	}
}

// While main is red the pace target the dispatcher starts builders by
// (Status) doesn't grow (#3939): it stays at the agents working, though
// next_task still hands those agents work.
func TestMainRedPaceTargetDoesNotGrow(t *testing.T) {
	t.Parallel()
	f := baseFake()
	f.runs = redRuns()
	r := newRouter(t, f)
	r.Config.Pace.MinAgents, r.Config.Pace.MaxAgents = 1, 10
	r.Leases.Grant("acme/app", "builder-1", "#99", []string{"x/**"}, time.Hour, now)
	r.Leases.Grant("acme/app", "builder-9", FixMainRef, nil, time.Hour, now)
	st, err := r.Status(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if !st.MainRed || st.Target != st.Agents || st.Agents != 2 {
		t.Fatalf("main red: target %d with %d agents (%s), want it to stay at 2", st.Target, st.Agents, st.PaceReason)
	}
	if res := must(r.Next(context.Background(), "acme/app", "builder-2")); !otherWork(res) || res.Status != Assigned {
		t.Fatalf("next_task: %+v, want a task", res)
	}
}
