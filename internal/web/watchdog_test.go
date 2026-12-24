package web

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/testdb"
	"github.com/mergepace/mergepace/internal/watchdog"
)

// watchdogLaunchers is a fake launcher store that also reads a
// repository's newest starts, as store.DB does.
type watchdogLaunchers struct{ *fakeLaunchers }

func (w watchdogLaunchers) LastRepoStarts(_ context.Context, repo string, n int) ([]launcher.Start, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []launcher.Start
	for _, s := range w.starts {
		if strings.EqualFold(s.Repo, repo) {
			out = append(out, s)
		}
	}
	slices.SortStableFunc(out, func(a, b launcher.Start) int { return b.At.Compare(a.At) })
	return out[:min(n, len(out))], nil
}

func (w watchdogLaunchers) add(st launcher.Start) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.starts = append(w.starts, st)
}

// watchdogClock is a settable clock for the dispatch host's server and
// router.
type watchdogClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *watchdogClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *watchdogClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// watchdogHost is a dispatch host with one free task, a settable clock and
// the given launcher store.
func watchdogHost(t *testing.T, st LauncherStore, at time.Time) (*dispatchHost, *watchdogClock) {
	t.Helper()
	h := newDispatchHost(t)
	clock := &watchdogClock{t: at}
	h.app.Now, h.app.Router.Now = clock.Now, clock.Now
	h.app.Launch.Store = st
	h.set(func() {
		h.issues = []string{`{"number":7,"title":"Add a thing","body":"Paths: internal/thing/**","html_url":"https://x/7"}`}
	})
	return h, clock
}

func watchdogStart(id string, at time.Time) launcher.Start {
	return launcher.Start{Repo: "acme/app", ID: id, LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleNewWork),
		Reason: "Mergepace started you (" + dispatch.WatchdogMark + "): there's a free task.", At: at, Result: launcher.ResultSent}
}

func holdsWith(f dispatch.RepoFacts, part string) bool {
	return slices.ContainsFunc(f.WatchdogHolds, func(w string) bool { return strings.Contains(w, part) })
}

// Idle team (#3950): a free task waits, no agent works and the last start
// is long over. The dispatcher's facts ask for one builder; once the
// watchdog's start is saved, none other for 30 minutes, and a team still
// idle after it gets the Needs-you line; after 30 minutes one more.
func TestWatchdogIdleTeamStartsOneBuilder(t *testing.T) {
	t.Parallel()
	fake := watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	ended := dispatchNow.Add(-110 * time.Minute)
	fake.add(launcher.Start{Repo: "acme/app", ID: "s-0000000001", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleNewWork),
		Reason: "a free task", At: dispatchNow.Add(-2 * time.Hour), CalledIn: dispatchNow.Add(-115 * time.Minute), Ended: ended, Result: launcher.ResultSent})
	h, clock := watchdogHost(t, fake, dispatchNow)

	f := h.facts(t)
	if !f.FreeTask || !f.WatchdogStart || len(f.WatchdogHolds) != 0 {
		t.Fatalf("idle team: start %v, holds %q", f.WatchdogStart, f.WatchdogHolds)
	}
	// The dispatcher starts it: saved with the mark.
	fake.add(watchdogStart("s-00000000d1", clock.Now()))
	clock.add(12 * time.Minute)
	f = h.facts(t)
	if f.WatchdogStart {
		t.Fatal("a second watchdog start inside 30 minutes")
	}
	if !holdsWith(f, "Mergepace started a builder at 12:00 UTC and none is working") {
		t.Fatalf("no Needs-you line after the self-heal: %q", f.WatchdogHolds)
	}
	clock.add(20 * time.Minute)
	if f = h.facts(t); !f.WatchdogStart {
		t.Fatal("no watchdog start 32 minutes after the last")
	}

	// An agent at work: not idle, nothing asked.
	if _, err := h.leases.Grant("acme/app", "builder-1", "#9", []string{"other/**"}, time.Hour, clock.Now()); err != nil {
		t.Fatal(err)
	}
	if f = h.facts(t); f.WatchdogStart || len(f.WatchdogHolds) != 0 {
		t.Fatalf("an agent works: start %v, holds %q", f.WatchdogStart, f.WatchdogHolds)
	}
}

// Without the starts (a store that can't read them), no builder is asked
// for (fail closed).
func TestWatchdogNoStartsNoBuilder(t *testing.T) {
	t.Parallel()
	h, _ := watchdogHost(t, &fakeLaunchers{saved: map[string]launcher.Launcher{}}, dispatchNow)
	if f := h.facts(t); !f.FreeTask || f.WatchdogStart {
		t.Fatalf("free %v, start %v", f.FreeTask, f.WatchdogStart)
	}
}

// After a restart (a new server on the same database), the watchdog's last
// start is read from the saved starts: no second one inside 30 minutes.
func TestWatchdogStartSurvivesARestart(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, store.SchemaKey(), func(ctx context.Context, url string) error {
		db, err := store.Open(ctx, url)
		if err == nil {
			db.Close()
		}
		return err
	})
	ctx := context.Background()
	db, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(db.Close)
	if err := db.AddStart(ctx, watchdogStart("s-00000000d1", dispatchNow.Add(-15*time.Minute))); err != nil {
		t.Fatal(err)
	}
	h, _ := watchdogHost(t, db, dispatchNow)
	if f := h.facts(t); !f.FreeTask || f.WatchdogStart {
		t.Fatalf("after a restart: free %v, a second start %v", f.FreeTask, f.WatchdogStart)
	}
	// Another copy, 16 minutes later: the 30 minutes are over.
	h, _ = watchdogHost(t, db, dispatchNow.Add(16*time.Minute))
	if f := h.facts(t); !f.WatchdogStart {
		t.Fatal("no start once 30 minutes passed")
	}
}

// Green and approved, not merged for 20 minutes: the merge check runs
// again for that head, once; still not merged, the Needs-you line names
// the merge answer. A new head starts over.
func TestWatchdogRechecksAMergeOnce(t *testing.T) {
	t.Parallel()
	h, clock := watchdogHost(t, watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}, dispatchNow)
	s := h.app
	run := func(head string) dispatch.RepoFacts {
		var f dispatch.RepoFacts
		s.watchdogRun(context.Background(), "acme/app", &f, []watchdogPull{{pr: 5, head: head, ready: true, answer: "Mergepace merges it once the queue has room."}}, route.Queue{}, nil)
		return f
	}
	tries := func() int {
		s.watchdogMem.mu.Lock()
		defer s.watchdogMem.mu.Unlock()
		n := 0
		for _, x := range s.watchdogMem.watch("acme/app").tried {
			if x.Invariant == watchdog.ApprovedNotMerged && x.PR == 5 {
				n++
			}
		}
		return n
	}
	if f := run("abc"); len(f.WatchdogHolds) != 0 || tries() != 0 {
		t.Fatalf("at once: %q", f.WatchdogHolds)
	}
	clock.add(21 * time.Minute)
	if f := run("abc"); len(f.WatchdogHolds) != 0 || tries() != 1 {
		t.Fatalf("after 21 minutes: %q, %d tries", f.WatchdogHolds, tries())
	}
	clock.add(5 * time.Minute)
	f := run("abc")
	if tries() != 1 || !holdsWith(f, "Pull request #5 is green and approved but didn't merge: Mergepace merges it once the queue has room.") {
		t.Fatalf("still not merged: %q, %d tries", f.WatchdogHolds, tries())
	}
	if f := run("def"); len(f.WatchdogHolds) != 0 {
		t.Fatalf("a new head: %q", f.WatchdogHolds)
	}
}

// A stop after a bad merge that ends once main is green ("until main is
// green") but was left on while main has passed for 40 minutes is brought
// up to date, which ends it, once. One with main red again stays.
func TestWatchdogEndsAStaleMergeStop(t *testing.T) {
	t.Parallel()
	for _, red := range []bool{false, true} {
		h, _ := watchdogHost(t, watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}, dispatchNow)
		s := h.app
		s.Events = &events.Log{}
		since := dispatchNow.Add(-2 * time.Hour)
		s.Events.Add(events.Event{At: since, Repo: "acme/app", Kind: events.MainRed, PR: 3})
		s.Events.Add(events.Event{At: dispatchNow.Add(-40 * time.Minute), Repo: "acme/app", Kind: events.MainGreen})
		if red {
			h.set(func() { h.red = true })
			s.Events.Add(events.Event{At: dispatchNow.Add(-time.Minute), Repo: "acme/app", Kind: events.MainRed})
		}
		q := s.queue()
		q.mu.Lock()
		q.brakeLocked().stops.Put("acme/app", &settings.MergeStop{PR: 3, Since: since})
		q.mu.Unlock()
		var f dispatch.RepoFacts
		s.watchdogRun(context.Background(), "acme/app", &f, nil, route.Queue{}, nil)
		if on := s.savedStop("acme/app").On(); on != red {
			t.Fatalf("red %v: the stop is on %v", red, on)
		}
	}
}

// Three starts in a row found no task while a task waits for files
// another pull request holds: held names the clash; still so after it,
// the Needs-you line.
func TestWatchdogNamesTheClash(t *testing.T) {
	t.Parallel()
	fake := watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	for i, id := range []string{"s-00000000a1", "s-00000000a2", "s-00000000a3"} {
		at := dispatchNow.Add(-time.Duration(90-10*i) * time.Minute)
		fake.add(launcher.Start{Repo: "acme/app", ID: id, LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleNewWork),
			Reason: "a free task", At: at, CalledIn: at.Add(time.Minute), Ended: at.Add(2 * time.Minute), Result: launcher.ResultSent})
	}
	h, _ := watchdogHost(t, fake, dispatchNow)
	s := h.app
	queue := route.Queue{
		Tasks:     []route.Queued{{Task: route.Task{Ref: "#12"}, WaitsFor: "PR #40"}},
		FileWaits: []route.FileWait{{Holder: "PR #40", Entry: "internal/thing/a.go", Tasks: 1}},
	}
	run := func() dispatch.RepoFacts {
		f := dispatch.RepoFacts{FreeTask: true, FreeTasks: 1, ActiveAgents: 1} // one agent works: not idle
		s.watchdogRun(context.Background(), "acme/app", &f, nil, queue, nil)
		return f
	}
	if f := run(); len(f.WatchdogHolds) != 1 || f.WatchdogHolds[0] != "The last 3 agents started found no task: #12 waits for internal/thing/a.go, held by PR #40." {
		t.Fatalf("clash: %q", f.WatchdogHolds)
	}
	if f := run(); len(f.WatchdogHolds) != 1 || !strings.HasPrefix(f.WatchdogHolds[0], "The last 3 agents started found no task: #12 waits for internal/thing/a.go, held by PR #40") {
		t.Fatalf("after it: %q", f.WatchdogHolds)
	}
	// One of them took a claim: nothing.
	s.Events.Add(events.Event{At: dispatchNow, Repo: "acme/app", Kind: events.ClaimGranted, Agent: "builder-s-00000000a3", Task: "#9"})
	if f := run(); len(f.WatchdogHolds) != 0 {
		t.Fatalf("a start found a task: %q", f.WatchdogHolds)
	}
}

// Three starts in a row were told to wait: the line says what next_task
// answered them, and says nothing when only no place was free, as there is
// nothing for a person to do.
func TestWatchdogSaysWhyStartsWereEmpty(t *testing.T) {
	t.Parallel()
	for why, want := range map[string]string{
		"no_free_task": "The last 3 agents started found no task: no free task",
		"pace_reached": "",
		"":             "The last 3 agents started found no task and Mergepace couldn't say why",
	} {
		fake := watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}
		for i, id := range []string{"s-00000000a1", "s-00000000a2", "s-00000000a3"} {
			at := dispatchNow.Add(-time.Duration(90-10*i) * time.Minute)
			fake.add(launcher.Start{Repo: "acme/app", ID: id, LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleNewWork),
				Reason: "a free task", At: at, CalledIn: at.Add(time.Minute), Ended: at.Add(2 * time.Minute), Result: launcher.ResultSent})
		}
		h, _ := watchdogHost(t, fake, dispatchNow)
		prevented := &fakePrevented{}
		if why != "" {
			prevented.evs = append(prevented.evs, stats.Event{Kind: events.StartEmpty, At: dispatchNow.Add(-80 * time.Minute),
				Detail: events.StartEmptyDetailFor("-", "", nil, "new_work", why)})
		}
		h.app.Usage = prevented
		f := dispatch.RepoFacts{FreeTask: true, FreeTasks: 1, ActiveAgents: 1}
		h.app.watchdogRun(context.Background(), "acme/app", &f, nil, route.Queue{}, nil)
		if got := strings.Join(f.WatchdogHolds, "|"); got != want {
			t.Errorf("%q: %q, want %q", why, got, want)
		}
	}
}

// healedEvents is the watchdog_healed events s has saved for repo, by
// invariant (stats-only, so read from what waits to be written).
func healedEvents(s *Server) map[string]int {
	es, _ := s.Events.Pending()
	out := map[string]int{}
	for _, e := range es {
		if e.Kind == events.WatchdogHealed {
			out[e.Detail]++
		}
	}
	return out
}

// Each self-heal is saved as an event for the Report (#3952): the merge
// check again, once per condition, however many runs see it.
func TestWatchdogRecordsTheSelfHeals(t *testing.T) {
	t.Parallel()
	h, clock := watchdogHost(t, watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}, dispatchNow)
	s := h.app
	s.Events = &events.Log{}
	run := func() {
		var f dispatch.RepoFacts
		s.watchdogRun(context.Background(), "acme/app", &f, []watchdogPull{{pr: 5, head: "abc", ready: true, answer: "waits"}}, route.Queue{}, nil)
	}
	run()
	if got := healedEvents(s); len(got) != 0 {
		t.Fatalf("at once: %v", got)
	}
	clock.add(21 * time.Minute)
	run()
	clock.add(5 * time.Minute)
	run()
	if got := healedEvents(s); got[string(watchdog.ApprovedNotMerged)] != 1 || len(got) != 1 {
		t.Fatalf("after the self-heal: %v", got)
	}
}

// A builder started for an idle team is saved once per 30 minutes, even
// though each run asks again.
func TestWatchdogRecordsAnIdleTeamStartOnce(t *testing.T) {
	t.Parallel()
	fake := watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}
	fake.add(launcher.Start{Repo: "acme/app", ID: "s-0000000001", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: string(dispatch.RuleNewWork),
		Reason: "a free task", At: dispatchNow.Add(-2 * time.Hour), CalledIn: dispatchNow.Add(-115 * time.Minute), Ended: dispatchNow.Add(-110 * time.Minute), Result: launcher.ResultSent})
	h, _ := watchdogHost(t, fake, dispatchNow)
	h.app.Events = &events.Log{}
	h.facts(t)
	h.facts(t)
	if got := healedEvents(h.app); got[string(watchdog.IdleTeam)] != 1 || len(got) != 1 {
		t.Fatalf("idle team: %v", got)
	}
}

// Invariant 6 (#3952): a failing agent pull request nobody is coming to fix
// is a held line naming it (Stuck now's held item), once a builder had its
// time; one an agent holds the task of never is.
func TestWatchdogNoFixerIsComing(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		h, clock := watchdogHost(t, watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}, dispatchNow)
		s := h.app
		run := func() dispatch.RepoFacts {
			var f dispatch.RepoFacts
			f.CIFailing = []dispatch.CIFailure{{PR: 8, Head: "abc", Task: "#8", TaskHeld: held}}
			s.watchdogRun(context.Background(), "acme/app", &f, nil, route.Queue{}, nil)
			return f
		}
		if f := run(); holdsWith(f, "No fixer is coming") {
			t.Fatalf("held %v, at once: %q", held, f.WatchdogHolds)
		}
		clock.add(21 * time.Minute)
		f := run()
		if got := holdsWith(f, "No fixer is coming for #8: its tests fail"); got == held {
			t.Fatalf("held %v, after 21 minutes: %q", held, f.WatchdogHolds)
		}
	}
}

// Approved pull requests waiting behind an unreviewed next-to-merge holder
// get one Needs-you line naming it and what it waits for (#5515); with the
// holder green and approved, or nobody behind it, there is none.
func TestSlotStallLine(t *testing.T) {
	t.Parallel()
	app, _ := approvedSite(t, true)
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return t0 }
	wants := []catchUpPull{{pr: 50, head: "h50"}}
	if ok, _ := app.mayCatchUp("acme/app", 50, wants); !ok {
		t.Fatal("#50 didn't take the slot")
	}
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 50, Head: "h50", CI: "passing"}) // no review
	behind := []watchdogPull{{pr: 50, head: "h50"}, {pr: 41, head: "h41", ready: true}, {pr: 43, head: "h43", ready: true}, {pr: 44, head: "h44", ready: true}}
	line := app.slotStallLine("acme/app", behind)
	if !strings.Contains(line, "#50 is next to merge but waits for its review") || strings.Contains(line, "Nothing to do") {
		t.Fatalf("line: %q", line)
	}
	if got := app.slotStallLine("acme/app", behind[:1]); got != "" {
		t.Errorf("nobody behind: %q", got)
	}
	ready := slices.Clone(behind)
	ready[0].ready = true
	if got := app.slotStallLine("acme/app", ready); got != "" {
		t.Errorf("holder ready: %q", got)
	}
}

// The stalled-holder line comes once per watchdog pass, however many passes
// see the same stall: each pass's facts get one, never one more per pass
// (#5515).
func TestSlotStallLineOncePerPass(t *testing.T) {
	t.Parallel()
	app, _ := approvedSite(t, true)
	t0 := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return t0 }
	if ok, _ := app.mayCatchUp("acme/app", 50, []catchUpPull{{pr: 50, head: "h50"}}); !ok {
		t.Fatal("#50 didn't take the slot")
	}
	app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 50, Head: "h50", CI: "passing"}) // no review
	pulls := []watchdogPull{{pr: 50, head: "h50"}, {pr: 41, head: "h41", ready: true}, {pr: 43, head: "h43", ready: true}, {pr: 44, head: "h44", ready: true}}
	for pass := 1; pass <= 2; pass++ {
		var f dispatch.RepoFacts
		app.watchdogRun(context.Background(), "acme/app", &f, pulls, route.Queue{}, nil)
		n := 0
		for _, l := range f.WatchdogHolds {
			if strings.Contains(l, "#50 is next to merge but waits for its review") {
				n++
			}
		}
		if n != 1 {
			t.Fatalf("pass %d: %d stall lines in %q", pass, n, f.WatchdogHolds)
		}
	}
}

// While main is red, a pull request that failed only in that window gets no
// builder start and no "No fixer is coming": it waits for main (#6026). One
// that failed while main was green keeps the old line.
func TestWatchdogPullFailedWhileMainRedWaitsForMain(t *testing.T) {
	t.Parallel()
	for _, whileRed := range []bool{true, false} {
		h, clock := watchdogHost(t, watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}, dispatchNow)
		s := h.app
		s.Events = &events.Log{}
		failedAt := dispatchNow.Add(-time.Hour)
		if whileRed {
			s.Events.Add(events.Event{Repo: "acme/app", Kind: events.MainRed, Detail: "x", At: dispatchNow.Add(-2 * time.Hour)})
		}
		s.Events.Add(events.Event{Repo: "acme/app", Kind: events.CIFailed, PR: 8, Detail: "x", At: failedAt})
		run := func() dispatch.RepoFacts {
			f := dispatch.RepoFacts{MainRed: whileRed}
			f.CIFailing = []dispatch.CIFailure{{PR: 8, Head: "abc", Task: "#8"}}
			s.watchdogRun(context.Background(), "acme/app", &f, nil, route.Queue{}, nil)
			return f
		}
		run()
		clock.add(21 * time.Minute)
		f := run()
		if got := holdsWith(f, "No fixer is coming for #8"); got == whileRed {
			t.Fatalf("main red %v: %q", whileRed, f.WatchdogHolds)
		}
		if got := holdsWith(f, "#8 waits for main to be fixed"); got != whileRed {
			t.Fatalf("main red %v: %q", whileRed, f.WatchdogHolds)
		}
		if whileRed && len(f.CIFailing) != 0 {
			t.Fatalf("a builder could still be started for it: %v", f.CIFailing)
		}
	}
}
