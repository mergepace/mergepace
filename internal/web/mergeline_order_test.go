package web

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/store"
)

// The merge line (#1166): a pull request's waiting time is kept, so its
// place in line survives a check more than 30 minutes later, a new push and
// a train that ends, and starts again only on changes asked or its own
// failed tests.

// lineSite is trainSite on a fake clock at t0, with no train built until
// lineBuild: another copy is busy building meanwhile.
func lineSite(t *testing.T, t0 time.Time) (*Server, *memTrains, *time.Time) {
	t.Helper()
	app, _, mem, _ := trainSite(t)
	now := t0
	app.Now = func() time.Time { return now }
	app.trainBusy("acme/app")
	return app, mem, &now
}

// lineBuild builds the next train now, as the copy that was busy.
func lineBuild(t *testing.T, app *Server) {
	t.Helper()
	app.trainDone("acme/app")
	if !app.trainBuild(context.Background(), "acme/app", "main") {
		t.Fatal("no train was built")
	}
}

// lineMark is pull request pr's saved mark.
func lineMark(t *testing.T, app *Server, pr int) store.TrainMark {
	t.Helper()
	m, ok, err := app.trainMarkOf(context.Background(), "acme/app", pr)
	if err != nil || !ok {
		t.Fatalf("#%d has no mark: %v", pr, err)
	}
	return m
}

// lineSince is pull request pr's waiting time as the next train sees it.
func lineSince(t *testing.T, app *Server, pr int) time.Time {
	t.Helper()
	rs, err := app.readyMarks(context.Background(), "acme/app", app.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rs {
		if r.Number == pr {
			return r.Since
		}
	}
	t.Fatalf("#%d isn't ready", pr)
	return time.Time{}
}

func TestPlaceKeptAfter30Minutes(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	app, _, now := lineSite(t, t0)
	ready(app, 1)
	*now = t0.Add(40 * time.Minute) // its last check is stale: it joins again
	ready(app, 1)
	if m := lineMark(t, app, 1); !m.First.Equal(t0) || !m.Ready.Equal(*now) {
		t.Fatalf("mark %+v: want First %v kept, Ready now", m, t0)
	}
	if got := lineSince(t, app, 1); !got.Equal(t0) {
		t.Fatalf("waiting since %v, want %v", got, t0)
	}
	// A new push keeps it too.
	*now = t0.Add(50 * time.Minute)
	app.trainJoin(context.Background(), mergeAnswer{Repo: "acme/app", PR: 1, Head: trainSHA("1b"), base: "main"})
	if m := lineMark(t, app, 1); m.Head != trainSHA("1b") || !m.First.Equal(t0) {
		t.Fatalf("after a push: %+v, want First %v", m, t0)
	}
}

func TestPlaceKeptWhenTrainEnds(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	app, mem, now := lineSite(t, t0)
	ready(app, 1, 2)
	lineBuild(t, app)
	run := runningOf(running(t, mem))
	*now = t0.Add(5 * time.Minute)
	app.trainEnd(context.Background(), "acme/app", run, "out")
	app.trainRequeue("acme/app", run.Pulls)
	for _, pr := range []int{1, 2} {
		if m := lineMark(t, app, pr); !m.First.Equal(t0) || !m.Ready.IsZero() {
			t.Fatalf("#%d after the train ended: %+v, want First %v kept and not ready", pr, m, t0)
		}
	}
	*now = t0.Add(10 * time.Minute)
	app.trainBusy("acme/app")
	ready(app, 1)
	if got := lineSince(t, app, 1); !got.Equal(t0) {
		t.Fatalf("joined again: waiting since %v, want %v", got, t0)
	}
}

func TestPlaceLostOnChangesAsked(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	pull := `"repository":{"full_name":"acme/app"},"pull_request":{"number":1,"head":{"sha":"` + trainSHA("1") + `"}}`
	for name, ev := range map[string]struct{ event, body string }{
		"changes asked": {"pull_request_review", `{"action":"submitted","review":{"state":"changes_requested"},` + pull + `}`},
		"its own tests failed": {"check_suite", `{"action":"completed","repository":{"full_name":"acme/app"},"check_suite":{"head_branch":"feature","head_sha":"` +
			trainSHA("1") + `","conclusion":"failure","pull_requests":[{"number":1}]}}`},
	} {
		app, _, now := lineSite(t, t0)
		ready(app, 1)
		trainEvent(t, app, ev.event, ev.body)
		if m := lineMark(t, app, 1); !m.First.IsZero() {
			t.Fatalf("%s: %+v, want its waiting time gone", name, m)
		}
		*now = t0.Add(time.Hour)
		ready(app, 1)
		if got := lineSince(t, app, 1); !got.Equal(*now) {
			t.Fatalf("%s: waiting since %v, want it to start again at %v", name, got, *now)
		}
	}
	// A review withdrawn takes it off the line for now but keeps its time.
	app, _, _ := lineSite(t, t0)
	ready(app, 1)
	trainEvent(t, app, "pull_request_review", `{"action":"dismissed","review":{"state":"dismissed"},`+pull+`}`)
	if m := lineMark(t, app, 1); !m.First.Equal(t0) {
		t.Fatalf("dismissed: %+v, want First %v kept", m, t0)
	}
}

// 20 newer pull requests that block tasks can't keep an old one waiting past
// the merge wait: the first train built after it holds it.
func TestOldOneNotPassedForever(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	var wait time.Duration
	trainAt := func(at func() time.Duration) []int {
		app, _, mem, f := trainSite(t)
		wait = app.mergeWait("acme/app")
		now := t0
		app.Now = func() time.Time { return now }
		app.trainBusy("acme/app")
		waiting := map[int]int{}
		for n := 4; n <= 21; n++ {
			f.AddChange("r1", n, trainSHA(itoa(n)), codehost.Files{Paths: []string{"f" + itoa(n)}})
		}
		ready(app, 1) // the old one, blocking nothing
		for n := 2; n <= 21; n++ {
			now = t0.Add(time.Duration(n) * time.Minute)
			waiting[n] = 3
			ready(app, n)
		}
		app.train().line = func(context.Context, string) lineFacts { return lineFacts{waiting: waiting} }
		// Every one is checked again at the same time, as after a merge.
		now = t0.Add(at())
		for n := 1; n <= 21; n++ {
			ready(app, n)
		}
		lineBuild(t, app)
		var got []int
		for _, p := range running(t, mem).Pulls {
			got = append(got, p.PR)
		}
		return got
	}
	if got := trainAt(func() time.Duration { return wait + time.Minute }); len(got) == 0 || got[0] != 1 {
		t.Fatalf("a minute past the %v merge wait: train %v, want #1 first", wait, got)
	}
	if got := trainAt(func() time.Duration { return wait - 10*time.Minute }); slices.Contains(got, 1) {
		t.Fatalf("10 minutes before the %v merge wait: train %v, want the ones that block tasks", wait, got)
	}
	// What the line says about it.
	p := mergequeue.Place{Number: 1, Since: t0}
	if got := p.Why(t0.Add(72*time.Minute), time.Hour); got != "waited 72 min, past the 60 min limit" {
		t.Fatalf("why: %q", got)
	}
}

// A pull request a red train blames (it failed alone, twice) starts its
// waiting time again: its own tests failed.
func TestPlaceLostWhenBlamed(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 26, 9, 0, 0, 0, time.UTC)
	app, mem, _ := lineSite(t, t0)
	ready(app, 1, 2)
	lineBuild(t, app)
	run := runningOf(running(t, mem))
	app.trainBlame(context.Background(), "acme/app", run, mergequeue.Blamed{TrainPull: run.Pulls[0], Check: "test"})
	if m := lineMark(t, app, run.Pulls[0].Number); !m.First.IsZero() {
		t.Fatalf("blamed: %+v, want its waiting time gone", m)
	}
	if m := lineMark(t, app, run.Pulls[1].Number); !m.First.Equal(t0) {
		t.Fatalf("the other one: %+v, want First %v kept", m, t0)
	}
}
