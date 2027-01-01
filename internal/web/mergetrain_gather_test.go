package web

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// gatherClock is a test's clock, moved by hand.
type gatherClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *gatherClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *gatherClock) move(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

// gatherSite is trainSite with open pull requests #1 to #n on the made-up
// host, a clock set by hand, and a gather started for all of them, their
// checks planned one second apart from now, as brakeRecheckHeld plans them.
func gatherSite(t *testing.T, n int) (*Server, *memTrains, *gatherClock) {
	t.Helper()
	app, _, mem, f := trainSite(t)
	clock := &gatherClock{now: time.Now()}
	app.Now = clock.Now
	prs := make([]int, 0, n)
	for pr := 1; pr <= n; pr++ {
		if pr > 3 {
			f.AddChange("r1", pr, trainSHA(itoa(pr)), codehost.Files{Paths: []string{"f" + itoa(pr)}})
		}
		prs = append(prs, pr)
	}
	trainGatherStart(context.Background(), app, "acme/app", prs, clock.Now().Add(time.Duration(n-1)*time.Second))
	return app, mem, clock
}

// gatherAnswer is pr's decision when the fresh-base rule holds it: ready
// for a train.
func gatherAnswer(pr int) mergeAnswer {
	return mergeAnswer{Repo: "acme/app", PR: pr, Head: trainSHA(itoa(pr)), base: "main", wasAllowed: true, brake: "Waiting: the base branch moved"}
}

// gatherCheck is pr's check after the stop, as mergeAllowed runs it: ready
// for a train (the fresh-base rule holds it on its head), or not ready any
// more (a review asked for changes meanwhile, say).
func gatherCheck(t *testing.T, app *Server, pr int, isReady bool) {
	t.Helper()
	ans := gatherAnswer(pr)
	if !isReady {
		ans.wasAllowed, ans.brake = false, ""
	} else {
		app.trainNoteHeld("acme/app", pr, ans.Head, ans.brake)
	}
	app.keepAnswer(ans)
	ctx := context.Background()
	if _, waits := waitsForTrain(ctx, app, ans); waits {
		t.Fatalf("#%d: a pull request the rules don't allow yet waits for a train", pr)
	}
	if app.trainCandidate(ctx, ans) {
		app.trainJoin(ctx, ans)
	}
}

func trainPRs(t *testing.T, mem *memTrains) []int {
	t.Helper()
	r, ok, err := mem.MergeTrainRunning(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		return nil
	}
	out := make([]int, 0, len(r.Pulls))
	for _, p := range r.Pulls {
		out = append(out, p.PR)
	}
	slices.Sort(out)
	return out
}

func gatherHeldWhy(app *Server, pr int) string {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	a, _ := q.answers.get("acme/app", pr)
	return a.ans.mergeHeld
}

// After a stop with 8 held pull requests, all ready, the first train takes
// merge.train_size of them (6 here), not the first two checked; until then
// each says why it waits, and so does repo_status's train line.
func TestTrainGatherTakesTrainSize(t *testing.T) {
	t.Parallel()
	app, mem, _ := gatherSite(t, 8)
	want := "Merging starts again: checking 8 pull requests, then one train takes those that are ready."
	if got := app.trainLine(context.Background(), "acme/app"); got != "None yet: "+want {
		t.Errorf("train line %q", got)
	}
	for pr := 1; pr <= 5; pr++ {
		gatherCheck(t, app, pr, true)
		if got := trainPRs(t, mem); got != nil {
			t.Fatalf("a train left after %d checks: %v", pr, got)
		}
		if got := gatherHeldWhy(app, pr); got != want {
			t.Errorf("#%d held %q", pr, got)
		}
	}
	gatherCheck(t, app, 6, true)
	if got := trainPRs(t, mem); !slices.Equal(got, []int{1, 2, 3, 4, 5, 6}) {
		t.Fatalf("first train %v, want #1 to #6", got)
	}
	if _, ok := app.train().gathers.Get("acme/app"); ok {
		t.Error("the gather goes on after its train left")
	}
	gatherCheck(t, app, 7, true)
	if got := gatherHeldWhy(app, 7); !strings.HasPrefix(got, "Waits for the tests of #1") {
		t.Errorf("#7 held %q", got)
	}
}

// One of them isn't ready any more: the train leaves without it as soon as
// it was checked, with no extra wait.
func TestTrainGatherLeavesWithoutOneNotReady(t *testing.T) {
	t.Parallel()
	app, mem, _ := gatherSite(t, 4)
	gatherCheck(t, app, 1, true)
	gatherCheck(t, app, 2, true)
	gatherCheck(t, app, 3, true)
	if got := trainPRs(t, mem); got != nil {
		t.Fatalf("a train left before #4 was checked: %v", got)
	}
	gatherCheck(t, app, 4, false)
	if got := trainPRs(t, mem); !slices.Equal(got, []int{1, 2, 3}) {
		t.Fatalf("train %v, want #1, #2 and #3", got)
	}
}

// One check never finishes: the train leaves at the limit with what is
// ready. The first pull request held is checked again then (no timer of
// the gather's own), and any check after the limit builds it.
func TestTrainGatherLimit(t *testing.T) {
	t.Parallel()
	app, mem, clock := gatherSite(t, 3)
	until := clock.Now().Add(2*time.Second + mergequeue.GatherLimit)
	clear(app.queue().due)
	gatherCheck(t, app, 1, true)
	gatherCheck(t, app, 2, true)
	if got := trainPRs(t, mem); got != nil {
		t.Fatalf("a train left before #3 was checked: %v", got)
	}
	q := app.queue()
	q.mu.Lock()
	job, first := q.due[checkKey("acme/app", 1)]
	_, second := q.due[checkKey("acme/app", 2)]
	q.mu.Unlock()
	if !first || !job.at.Equal(until) || second {
		t.Fatalf("checked again at the limit: #1 %v at %v (want %v), #2 %v", first, job.at, until, second)
	}
	clock.move(time.Minute) // before the limit: still waits
	gatherCheck(t, app, 1, true)
	if got := trainPRs(t, mem); got != nil {
		t.Fatalf("a train left before the limit: %v", got)
	}
	clock.move(2 * time.Second)
	gatherCheck(t, app, 1, true)
	if got := trainPRs(t, mem); !slices.Equal(got, []int{1, 2}) {
		t.Fatalf("at the limit: train %v, want #1 and #2", got)
	}
}

// Only one is ready: no train, and it is checked again at once, so it merges
// on its own as before, with the usual words.
func TestTrainGatherOnlyOneReady(t *testing.T) {
	t.Parallel()
	app, mem, _ := gatherSite(t, 2)
	clear(app.queue().due)
	gatherCheck(t, app, 1, true)
	gatherCheck(t, app, 2, false)
	if got := trainPRs(t, mem); got != nil {
		t.Fatalf("a train of one: %v", got)
	}
	if !queuedPRs(app)[1] {
		t.Fatal("#1 isn't checked again")
	}
	if _, ok := app.train().gathers.Get("acme/app"); ok {
		t.Fatal("the gather goes on with every check done")
	}
	gatherCheck(t, app, 1, true)
	if got := gatherHeldWhy(app, 1); got != readyTrainWhy() {
		t.Errorf("#1 held %q", got)
	}
}

// While it gathers, a pull request that could merge alone waits and joins
// the train; the fix for main never waits. Past the limit, or on a copy that
// doesn't know the gather (a restart), nothing waits.
func TestTrainGatherHoldsSoloMerges(t *testing.T) {
	t.Parallel()
	app, _, clock := gatherSite(t, 3)
	solo := gatherAnswer(1)
	solo.Allowed, solo.brake = true, ""
	ctx := context.Background()
	if until, waits := waitsForTrain(ctx, app, solo); !waits || !until.Equal(clock.Now().Add(2*time.Second+mergequeue.GatherLimit)) {
		t.Fatalf("a lone merge while it gathers: waits %v until %v", waits, until)
	}
	fix := gatherAnswer(2)
	fix.Allowed, fix.fixMain = true, true
	if _, waits := waitsForTrain(ctx, app, fix); waits {
		t.Fatal("the fix for main waits")
	}
	clock.move(2*time.Second + mergequeue.GatherLimit)
	if _, waits := waitsForTrain(ctx, app, solo); waits {
		t.Fatal("a lone merge waits past the limit")
	}

	restarted, _, _, _ := trainSite(t)
	if _, waits := waitsForTrain(ctx, restarted, solo); waits {
		t.Fatal("a copy without the gather holds a lone merge")
	}
	ready(restarted, 1, 2)
	if r := running(t, restarted.train().store.(*memTrains)); r.State != store.MergeTrainTesting || len(r.Pulls) != 2 {
		t.Fatalf("a copy without the gather: train %+v", r)
	}
}
