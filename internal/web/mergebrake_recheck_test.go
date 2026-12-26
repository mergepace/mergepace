package web

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergequeue"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/settings"
)

// Pull requests the brake held are checked again, oldest first, once it
// lifts; not while it holds.
func TestBrakeRecheck(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	redMain(app)
	app.noteHeld("acme/app", 42)
	app.brakeRecheck(context.Background(), "")
	q := app.queue()
	q.mu.Lock()
	_, queued := q.due[checkKey("acme/app", 42)]
	q.mu.Unlock()
	if queued {
		t.Fatal("checked again while main is red")
	}
	greenMain(app)
	app.brakeRecheck(context.Background(), "")
	q.mu.Lock()
	_, queued = q.due[checkKey("acme/app", 42)]
	held := q.brakeLocked().held.Len()
	q.mu.Unlock()
	if !queued || held != 0 {
		t.Fatalf("after main went green: queued %v, still held %d", queued, held)
	}
}

// A red-then-green flap between two calls starts main's 30 green minutes
// again: with until_green the stop doesn't end early from the older green.
func TestStopUntilGreenRestartsAfterAFlap(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	breakAfter(app, true, 10*time.Minute, 10*time.Minute)
	if ans, _ := canMergeNow(t, app); ans.Allowed {
		t.Fatalf("stopped: %+v", ans)
	}
	now := time.Now()
	app.Events.Add(events.Event{At: now.Add(-5 * time.Minute), Repo: "acme/app", Kind: events.MainRed, PR: 77, Detail: "flap0flap0fl"})
	app.Events.Add(events.Event{At: now.Add(-2 * time.Minute), Repo: "acme/app", Kind: events.MainGreen, Detail: "good11good11"})
	// Green 35 minutes since the first green, 27 since the flap.
	app.Now = func() time.Time { return now.Add(25 * time.Minute) }
	if ans, _ := canMergeNow(t, app); ans.Allowed {
		t.Fatalf("ended from the green before the flap: %+v", ans)
	}
	if st, _ := app.Settings.Get("acme/app"); !st.MergeStop.On() || !st.MergeStop.GreenSince.Equal(now.Add(-2*time.Minute)) {
		t.Fatalf("saved stop: %+v", st.MergeStop)
	}
	app.Now = func() time.Time { return now.Add(30 * time.Minute) }
	if ans, _ := canMergeNow(t, app); !ans.Allowed {
		t.Fatalf("green 32 minutes since the flap: %+v", ans)
	}
}

// A saved stop ends once main has been green 30 minutes also when no
// server copy made a main_green for it (a restart right after main turned
// green, #3925): the first check that reads main green notes it, saved
// with the stop. While main reads red or can't be read, it doesn't end.
func TestStopUntilGreenWithoutAGreenEvent(t *testing.T) {
	t.Parallel()

	for _, main := range []string{"green", "unknown", "red"} {
		t.Run(main, func(t *testing.T) {
			t.Parallel()
			app, _ := approvedSite(t, true)
			now := time.Now()
			app.Now = func() time.Time { return now }
			since := now.Add(-time.Hour)
			// Saved before the restart; the log after it has the red only.
			if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
				st.MergeStop = &settings.MergeStop{PR: 41, Commit: "bad0bad0bad0", Since: since}
			}); err != nil {
				t.Fatal(err)
			}
			app.Events.Add(events.Event{At: since, Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: "bad0bad0bad0"})
			switch main {
			case "green":
				greenMain(app)
			case "unknown":
				app.Router.Src = brakeHost{Client: app.GitHub, err: errors.New("runs unavailable")}
				app.Router.Invalidate("acme/app")
			case "red":
				redMain(app)
			}
			policy := policyOf(t, app, "acme/app")
			if stop, known := app.mergeStop("acme/app", policy); !known || stop == nil {
				t.Fatalf("first check ended the stop: %+v", stop)
			}
			st, _ := app.Settings.Get("acme/app")
			if main == "green" && !st.MergeStop.GreenSince.Equal(now) || main != "green" && !st.MergeStop.GreenSince.IsZero() {
				t.Fatalf("green since, main %s: %+v", main, st.MergeStop)
			}
			app.Now = func() time.Time { return now.Add(30 * time.Minute) }
			stop, known := app.mergeStop("acme/app", policy)
			if !known || main == "green" && stop != nil || main != "green" && stop == nil {
				t.Fatalf("30 minutes later, main %s: %+v", main, stop)
			}
			if st, _ := app.Settings.Get("acme/app"); main == "green" && (st.MergeStop.On() || st.MergeStop.EndedBy != "") {
				t.Fatalf("saved after the end: %+v", st.MergeStop)
			}
			if main == "green" {
				if ans, _ := canMergeNow(t, app); !ans.Allowed {
					t.Fatalf("after the stop ended: %+v", ans)
				}
			}
		})
	}
}

// A green read of main from before the newest main_red (the router's kept
// view, not read again since) doesn't start the stop's 30 minutes: only a
// read after the red does, and the stop ends 30 minutes after it (#4000).
func TestStopIgnoresAGreenReadFromBeforeTheRed(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	var mu sync.Mutex
	t0 := time.Now()
	clock := t0
	at := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		clock = t0.Add(d)
	}
	now := func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	app.Now, app.Router.Now = now, now
	app.Router.CacheFor = time.Hour // the view is kept: no read in the background
	greenMain(app)
	if ms, err := app.Router.MainState(context.Background(), "acme/app"); err != nil || !ms.Known || ms.Red || !ms.ReadAt.Equal(t0) {
		t.Fatalf("main read green at t0: %+v, %v", ms, err)
	}

	at(time.Minute)
	red := t0.Add(time.Minute)
	app.Events.Add(events.Event{At: red, Repo: "acme/app", Kind: events.MainRed, PR: 41, Detail: "bad0bad0bad0"})
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) {
		st.MergeStop = &settings.MergeStop{PR: 41, Commit: "bad0bad0bad0", Since: red}
	}); err != nil {
		t.Fatal(err)
	}
	policy := policyOf(t, app, "acme/app")
	at(2 * time.Minute)
	if stop, known := app.mergeStop("acme/app", policy); !known || stop == nil || !stop.GreenSince.IsZero() {
		t.Fatalf("green read from before the red: %+v, want the stop with no green noted", stop)
	}
	if st, _ := app.Settings.Get("acme/app"); !st.MergeStop.GreenSince.IsZero() {
		t.Fatalf("saved: %+v", st.MergeStop)
	}
	// Still that read 29 minutes on: the stop doesn't end.
	at(14 * time.Minute)
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil || !stop.GreenSince.IsZero() {
		t.Fatalf("still the old read: %+v", stop)
	}

	// Main read again, green: the 30 minutes start at that read.
	at(15 * time.Minute)
	greenMain(app)
	fresh := t0.Add(15 * time.Minute)
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil || !stop.GreenSince.Equal(fresh) {
		t.Fatalf("fresh green read: %+v, want green since %v", stop, fresh)
	}
	at(15*time.Minute + mergerule.BreakGreenFor - time.Second)
	if stop, _ := app.mergeStop("acme/app", policy); stop == nil {
		t.Fatal("ended before 30 minutes of green read after the red")
	}
	at(15*time.Minute + mergerule.BreakGreenFor)
	if stop, _ := app.mergeStop("acme/app", policy); stop != nil {
		t.Fatalf("green 30 minutes since the fresh read: %+v, want it ended", stop)
	}
}

// Main turning in one repository looks again at that repository's held
// pull requests only.
func TestBrakeRecheckOneRepository(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	greenMain(app)
	app.noteHeld("acme/app", 42)
	app.noteHeld("acme/other", 7)
	app.brakeRecheck(context.Background(), "acme/app")
	q := app.queue()
	q.mu.Lock()
	_, queued := q.due[checkKey("acme/app", 42)]
	_, other := q.due[checkKey("acme/other", 7)]
	_, stillHeld := q.brakeLocked().held.Get("acme/other")
	q.mu.Unlock()
	if !queued || other || !stillHeld {
		t.Fatalf("queued %v, other queued %v, other still held %v", queued, other, stillHeld)
	}
	q.mu.Lock()
	busy := len(q.brakeLocked().recheckBusy)
	q.mu.Unlock()
	if busy != 0 {
		t.Fatalf("%d repositories still marked as being looked at", busy)
	}
}

// A run that finds its repository already being looked at (main turned
// there while the sweep is on it) checks nothing itself: it asks the run
// on it to look once more when it ends.
func TestBrakeRecheckSkipsARepositoryBeingLookedAt(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	greenMain(app)
	app.noteHeld("acme/app", 42)
	q := app.queue()
	q.mu.Lock()
	q.brakeLocked().recheckBusy["acme/app"] = false
	q.mu.Unlock()
	app.brakeRecheck(context.Background(), "acme/app")
	q.mu.Lock()
	_, queued := q.due[checkKey("acme/app", 42)]
	again := q.brakeLocked().recheckBusy["acme/app"]
	q.mu.Unlock()
	if queued || !again {
		t.Fatalf("queued %v, asked to look again %v", queued, again)
	}
}

// A second run arriving while the first is really looking at the
// repository checks nothing itself; the first looks once more when it
// ends and queues the pull request held meanwhile.
func TestBrakeRecheckWhileAnotherRunIsLooking(t *testing.T) {
	t.Parallel()

	app, _ := approvedSite(t, true)
	host := slowHost{
		brakeHost: brakeHost{Client: app.GitHub, runs: []codehost.Run{{Name: "ci", Result: codehost.RunPassed, Created: time.Now()}}},
		once:      &sync.Once{}, entered: make(chan struct{}), release: make(chan struct{}),
	}
	app.Router.Src = host
	app.Router.Invalidate("acme/app")
	app.noteHeld("acme/app", 42)
	first := make(chan struct{})
	go func() {
		defer close(first)
		app.brakeRecheck(context.Background(), "acme/app")
	}()
	select {
	case <-host.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("the first run never looked at main")
	}
	app.noteHeld("acme/app", 43)
	app.brakeRecheck(context.Background(), "acme/app") // returns at once
	q := app.queue()
	q.mu.Lock()
	_, q42 := q.due[checkKey("acme/app", 42)]
	_, q43 := q.due[checkKey("acme/app", 43)]
	again := q.brakeLocked().recheckBusy["acme/app"]
	q.mu.Unlock()
	if q42 || q43 || !again {
		t.Fatalf("second run: queued #42 %v, #43 %v; asked to look again %v", q42, q43, again)
	}
	close(host.release)
	select {
	case <-first:
	case <-time.After(5 * time.Second):
		t.Fatal("the first run never ended")
	}
	q.mu.Lock()
	_, q42 = q.due[checkKey("acme/app", 42)]
	_, q43 = q.due[checkKey("acme/app", 43)]
	busy := len(q.brakeLocked().recheckBusy)
	q.mu.Unlock()
	if !q42 || !q43 || busy != 0 {
		t.Fatalf("after the first run: queued #42 %v, #43 %v; %d still marked busy", q42, q43, busy)
	}
}

// #5305, #1166: once the brake lifts, the held pull requests are checked
// again in the merge line's order: a security fix first, then one held past
// the merge wait, then the one that unblocks the most tasks; ties go oldest
// held first, and an unreadable queue (no facts) keeps oldest held first.
func TestSortHeldRecheck(t *testing.T) {
	t.Parallel()

	t0 := time.Date(2026, 11, 30, 9, 0, 0, 0, time.UTC)
	now := t0.Add(10 * time.Minute)
	held := map[int]time.Time{5: t0, 6: t0.Add(time.Minute), 7: t0.Add(2 * time.Minute), 8: t0.Add(2 * time.Minute)}
	for _, c := range []struct {
		name string
		line lineFacts
		wait time.Duration
		want []int
	}{
		{"most blocking first", lineFacts{waiting: map[int]int{5: 1, 6: 4, 7: 2}}, time.Hour, []int{6, 7, 5, 8}},
		{"ties oldest held first, then lower number", lineFacts{waiting: map[int]int{7: 2, 8: 2, 5: 1, 6: 1}}, time.Hour, []int{7, 8, 5, 6}},
		{"a security fix first", lineFacts{waiting: map[int]int{6: 4}, security: map[int]bool{8: true}}, time.Hour, []int{8, 6, 5, 7}},
		{"past the merge wait before more blocking", lineFacts{waiting: map[int]int{7: 4}}, 9 * time.Minute, []int{5, 7, 6, 8}},
		{"queue unreadable", lineFacts{}, time.Hour, []int{5, 6, 7, 8}},
	} {
		prs := []int{8, 7, 6, 5}
		lineSort(prs, func(pr int) mergequeue.Place { return c.line.place(pr, false, held[pr]) }, now, c.wait)
		if !slices.Equal(prs, c.want) {
			t.Errorf("%s: order %v, want %v", c.name, prs, c.want)
		}
	}
}

// #5305: brakeRecheckHeld schedules the checks one second apart in that
// order, so the blocking pull request is checked (and, with the merge queue
// on, added to it) first.
func TestBrakeRecheckHeldBlockingFirst(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour)}
		h.files = map[int]string{1: `[{"filename":"docs/a.md"}]`, 2: `[{"filename":"docs/b.md"}]`, 3: `[{"filename":"docs/c.md"}]`}
		h.bodies[1], h.bodies[2], h.bodies[3] = "Closes #11", "Closes #12", "Closes #13"
		h.issues = []string{
			`{"number":71,"title":"A","body":"Paths: docs/a.md","labels":[{"name":"agent-ready"}]}`,
			`{"number":72,"title":"B1","body":"Paths: docs/b.md","labels":[{"name":"agent-ready"}]}`,
			`{"number":73,"title":"B2","body":"Paths: docs/b.md","labels":[{"name":"agent-ready"}]}`,
		}
	})
	app := h.app
	if _, err := app.Router.Queue(context.Background(), "acme/app"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	held := map[int]time.Time{1: now.Add(-3 * time.Minute), 2: now.Add(-2 * time.Minute), 3: now.Add(-time.Minute)}
	for pr := range held {
		app.noteHeld("acme/app", pr)
	}
	app.brakeRecheckHeld(context.Background(), "acme/app", held)
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	at := func(pr int) time.Time { return q.due[checkKey("acme/app", pr)].at }
	// #2 blocks two tasks, #1 one, #3 none.
	if !at(2).Before(at(1)) || !at(1).Before(at(3)) {
		t.Fatalf("check times #1 %v, #2 %v, #3 %v: want #2, then #1, then #3", at(1), at(2), at(3))
	}
}

// When merging starts again, the held pull requests are checked again and
// one train is gathered from them (#932): it waits for every planned check,
// GatherLimit after the last one at the latest. While merging is still
// stopped nothing is gathered.
func TestBrakeRecheckHeldGathersATrain(t *testing.T) {
	t.Parallel()

	app, _, _, _ := trainSite(t)
	now := time.Now()
	app.Now = func() time.Time { return now }
	held := map[int]time.Time{}
	for pr := 1; pr <= 8; pr++ {
		held[pr] = now.Add(-time.Duration(pr) * time.Minute)
	}
	redMain(app)
	app.brakeRecheckHeld(context.Background(), "acme/app", held)
	if _, ok := app.train().gathers.Get("acme/app"); ok {
		t.Fatal("gathered while main is red")
	}
	greenMain(app)
	app.brakeRecheckHeld(context.Background(), "acme/app", held)
	g, ok := app.train().gathers.Get("acme/app")
	if !ok || g.Planned != 8 || len(g.Waiting) != 8 || !g.Until.Equal(now.Add(7*time.Second+mergequeue.GatherLimit)) {
		t.Fatalf("gather %+v (%v)", g, ok)
	}
	if got := len(queuedPRs(app)); got != 8 {
		t.Fatalf("%d checks queued, want 8", got)
	}
}
