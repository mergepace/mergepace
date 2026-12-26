package web

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stuck"
)

// #3452: the background timer reads again only 3- and 7-day reports an
// hour old; a report whose files failed waits the hour too, and 14- and
// 30-day reports are read when someone asks for them.
func TestRefreshOnlyShortReportsEveryHour(t *testing.T) {
	t.Parallel()

	gh := fakeGitHub(t)
	defer gh.Close()
	app := newReplayApp(t, gh)
	now := time.Now()
	app.Now = func() time.Time { return now }
	app.MaxRunning = 5
	app.mu.Lock()
	app.jobs["failed"] = &job{ID: "failed", Repo: "acme/app", Days: 3, Started: now.Add(-10 * time.Minute), Done: true, Report: &replay.Report{FilesFailed: true}}
	app.jobs["week"] = &job{ID: "week", Repo: "acme/app", Days: 7, Started: now.Add(-2 * time.Hour), Done: true, Report: &replay.Report{DefaultBranch: "main"}}
	app.jobs["month"] = &job{ID: "month", Repo: "acme/app", Days: 30, Started: now.Add(-2 * time.Hour), Done: true, Report: &replay.Report{DefaultBranch: "main"}}
	app.mu.Unlock()
	markWanted(app, now, "acme/app", 3, "acme/app", 7, "acme/app", 30)
	if n := app.RefreshReplays(0, 5); n != 1 {
		t.Fatalf("started %d reads, want 1 (the 7-day report only)", n)
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	reads := map[int]int{}
	for _, j := range app.jobs {
		if j.Started.Equal(now) {
			reads[j.Days]++
		}
	}
	if reads[7] != 1 || reads[3] != 0 || reads[30] != 0 {
		t.Fatalf("new reads by days %v, want one for 7 days, none for 3 (files failed 10 min ago) or 30", reads)
	}
}

// runningNames lists the start IDs withRunning shows as running.
func runningNames(st route.Status) []string {
	var ids []string
	for _, a := range st.Running {
		ids = append(ids, a.StartID)
	}
	return ids
}

// Issue #799: withRunning leaves out failed, limited and launcher-test
// starts, prefers the in-memory call-in time when it is newer, and says
// nothing about a start that stopped running.
func TestWithRunning(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	at := now.Add(-2 * time.Minute)
	mk := func(id string, result launcher.Result, rule string) launcher.Start {
		return launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: rule, At: at, Result: result}
	}
	db.starts = []launcher.Start{
		mk("s-aaaaaaaaaa", launcher.ResultSent, "build"),
		mk("s-bbbbbbbbbb", launcher.ResultFailed, "build"),
		mk("s-cccccccccc", launcher.ResultLimited, "build"),
		mk("s-dddddddddd", launcher.ResultSent, testRule),
	}
	st := app.withRunning(context.Background(), "acme/app", route.Status{})
	if got := runningNames(st); len(got) != 1 || got[0] != "s-aaaaaaaaaa" || st.Agents != 1 {
		t.Fatalf("running %v, agents %d: want only s-aaaaaaaaaa", got, st.Agents)
	}
	if st.Running[0].State != route.AgentStarting {
		t.Fatalf("state %q: a start that never called in is starting", st.Running[0].State)
	}

	// A call-in this server copy saw (newer than the saved one) counts.
	app.Launch.callIns.see("acme/app", "s-aaaaaaaaaa", now)
	st = app.withRunning(context.Background(), "acme/app", route.Status{})
	if len(st.Running) != 1 || st.Running[0].State != route.AgentWorking {
		t.Fatalf("running %+v: a seen call-in should make it working", st.Running)
	}

	// Past dispatch.CallInWindow with no call, it is no longer running.
	// The cache follows the server's clock (#813): no reset by hand.
	now = now.Add(dispatch.CallInWindow + time.Minute)
	if st = app.withRunning(context.Background(), "acme/app", route.Status{}); len(st.Running) != 0 {
		t.Fatalf("running %+v after the window", st.Running)
	}

	// Without a database the status keeps its claims only.
	app.Launch.Store = nil
	if st = app.withRunning(context.Background(), "acme/app", route.Status{Agents: 2}); st.Agents != 2 {
		t.Fatalf("agents %d without a database", st.Agents)
	}
}

// Issue #799: the sub line groups the agents in the order listed.
func TestRunningLine(t *testing.T) {
	t.Parallel()

	for name, c := range map[string]struct {
		in   []route.RunningAgent
		want string
	}{
		"none": {nil, ""},
		"mixed": {[]route.RunningAgent{
			{Role: route.RoleReviewer, PR: 655, State: route.AgentWorking},
			{Role: route.RoleBuilder, State: route.AgentStarting},
			{Role: route.RoleReviewer, PR: 655, State: route.AgentWorking},
			{Role: route.RoleBuilder, Task: "#9", State: route.AgentWorking},
			{Role: route.RoleFixer, PR: 12, State: route.AgentWorking},
			{Role: route.RoleReviewer, State: route.AgentWorking},
			{Role: route.RoleBuilder, State: route.AgentWorking},
		}, "2 reviewing #655 · 1 starting · 1 on #9 · 1 fixing #12 · 1 reviewing · 1 building"},
	} {
		if got := runningLine(c.in); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// Issue #799: a running start with no claim means "Add an agent" isn't
// shown.
func TestRepoLiveConnectWithRunningStart(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	connect := `href="/r/acme/app/agents"`
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if !strings.Contains(body, connect) {
		t.Fatalf("no run: want the connect link\n%s", body)
	}
	db.starts = []launcher.Start{{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "build",
		At: time.Now().Add(-time.Minute), Result: launcher.ResultSent}}
	app.Launch.running = runningCache{} // drop what the first page read
	app.forgetLive()
	_, body = get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if strings.Contains(body, connect) || !strings.Contains(body, "1 starting") {
		t.Fatalf("running start: no connect link, and the line says 1 starting\n%s", body)
	}
}

// Issue #799: two calls inside the cache time read the starts once, and
// each repository has its own list.
func TestWithRunningCache(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	counted := &countingStarts{LauncherStore: db}
	app.Launch.Store = counted
	db.starts = []launcher.Start{{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "build",
		At: now.Add(-time.Minute), Result: launcher.ResultSent}}
	ask := func(repo string) route.Status { return app.withRunning(context.Background(), repo, route.Status{}) }

	ask("acme/app")
	ask("acme/app")
	ask("ACME/app")
	if counted.n.Load() != 1 {
		t.Fatalf("%d reads inside the cache time, want 1", counted.n.Load())
	}
	ask("acme/other")
	if counted.n.Load() != 2 {
		t.Fatalf("%d reads with a second repository, want 2", counted.n.Load())
	}
	// The cached list is still merged with the in-memory call-ins.
	app.Launch.callIns.see("acme/app", "s-aaaaaaaaaa", now)
	if st := ask("acme/app"); len(st.Running) != 1 || st.Running[0].State != route.AgentWorking || counted.n.Load() != 2 {
		t.Fatalf("running %+v, reads %d", st.Running, counted.n.Load())
	}
	// Moving the server's clock past the cache time reads again (#813).
	now = now.Add(runningCacheTTL)
	ask("acme/app")
	if counted.n.Load() != 3 {
		t.Fatalf("%d reads after the cache time, want 3", counted.n.Load())
	}
}

// countingStarts counts RecentStarts calls.
type countingStarts struct {
	LauncherStore
	n atomic.Int32
}

func (c *countingStarts) RecentStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error) {
	c.n.Add(1)
	return c.LauncherStore.RecentStarts(ctx, repo, since)
}

// Issue #813: a call-in saved (by another server copy) that is newer than
// the one this copy saw is kept.
func TestWithRunningKeepsNewerSavedCallIn(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	start := now.Add(-2 * dispatch.CallInWindow)
	db.starts = []launcher.Start{{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "build",
		At: start, Result: launcher.ResultSent, CalledIn: now.Add(-time.Minute)}}
	// This copy saw an older call, past the window on its own.
	app.Launch.callIns.see("acme/app", "s-aaaaaaaaaa", start.Add(time.Minute))
	st := app.withRunning(context.Background(), "acme/app", route.Status{})
	if len(st.Running) != 1 || st.Running[0].State != route.AgentWorking {
		t.Fatalf("running %+v: the newer saved call-in should keep it working", st.Running)
	}
}

// Issue #813: when the request ends before the first read finishes, the
// cache says the list is still loading (and withRunning logs it) rather
// than an empty list.
func TestRunningCacheStillLoading(t *testing.T) {
	t.Parallel()

	var c runningCache
	release := make(chan struct{})
	defer close(release)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := c.get(ctx, "acme/app", time.Now, func(context.Context) ([]launcher.Start, error) {
		<-release
		return nil, nil
	})
	if !errors.Is(err, errRunningLoading) {
		t.Fatalf("err %v, want errRunningLoading", err)
	}

	app, _, db := launcherServer(t)
	var logs bytes.Buffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	slow := &slowStarts{LauncherStore: db, release: make(chan struct{})}
	defer close(slow.release)
	app.Launch.Store = slow
	st := app.withRunning(ctx, "acme/app", route.Status{Agents: 1})
	if st.Agents != 1 || !strings.Contains(logs.String(), "still loading") {
		t.Fatalf("agents %d, log %q: want the claims kept and a warning", st.Agents, logs.String())
	}
}

// slowStarts holds RecentStarts until release is closed.
type slowStarts struct {
	LauncherStore
	release chan struct{}
}

func (s *slowStarts) RecentStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error) {
	<-s.release
	return nil, nil
}

// Issue #813: past maxRunningCaches, only the cache used longest ago is
// dropped for a new repository.
func TestRunningCacheEvictsOne(t *testing.T) {
	t.Parallel()

	var c runningCache
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	none := func(context.Context) ([]launcher.Start, error) { return nil, nil }
	for i := range maxRunningCaches {
		now = now.Add(time.Second)
		if _, err := c.get(context.Background(), fmt.Sprintf("acme/r%d", i), clock, none); err != nil {
			t.Fatal(err)
		}
	}
	now = now.Add(time.Second)
	c.get(context.Background(), "acme/r0", clock, none) // r0 used again: r1 is oldest now
	now = now.Add(time.Second)
	c.get(context.Background(), "acme/new", clock, none)
	if len(c.byRepo) != maxRunningCaches {
		t.Fatalf("%d caches, want %d", len(c.byRepo), maxRunningCaches)
	}
	for _, k := range []string{"acme/r0", "acme/r2", "acme/new"} {
		if c.byRepo[k] == nil {
			t.Errorf("%s dropped", k)
		}
	}
	if c.byRepo["acme/r1"] != nil {
		t.Error("acme/r1, used longest ago, kept")
	}
}

// Issue #813: after the dispatcher in this server copy saves a start's
// result (CheckLaunchers), the board shows the start at once.
func TestCheckLaunchersResetsRunning(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	if st := app.withRunning(context.Background(), "acme/app", route.Status{}); len(st.Running) != 0 {
		t.Fatalf("running %+v before any start", st.Running)
	}
	db.starts = []launcher.Start{{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "build",
		At: now, Result: launcher.ResultSent}}
	if err := app.CheckLaunchers(context.Background(), "ACME/app"); err != nil {
		t.Fatal(err)
	}
	if st := app.withRunning(context.Background(), "acme/app", route.Status{}); len(st.Running) != 1 {
		t.Fatalf("running %+v: the new start should show at once", st.Running)
	}
}

// Issue #823: a start just recorded (StartAdded), still pending, shows on
// the board at once, before its outcome is saved.
func TestStartAddedResetsRunning(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	if st := app.withRunning(context.Background(), "acme/app", route.Status{}); len(st.Running) != 0 {
		t.Fatalf("running %+v before any start", st.Running)
	}
	db.starts = []launcher.Start{{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "build",
		At: now, Result: launcher.ResultPending}}
	app.StartAdded("ACME/app")
	if st := app.withRunning(context.Background(), "acme/app", route.Status{}); len(st.Running) != 1 {
		t.Fatalf("running %+v: the pending start should show at once", st.Running)
	}
}

// Issue #823: a request that already ended still gets a list that was read
// and found nothing, not "still loading".
func TestRunningCacheLoadedEmpty(t *testing.T) {
	t.Parallel()

	var c runningCache
	none := func(context.Context) ([]launcher.Start, error) { return nil, nil }
	if _, err := c.get(context.Background(), "acme/app", time.Now, none); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if s, err := c.get(ctx, "acme/app", time.Now, none); err != nil || len(s) != 0 {
		t.Fatalf("starts %+v, err %v: want the loaded empty list", s, err)
	}
}

// Issue #823: requests that end during one slow first read log "still
// loading" once, not each.
func TestRunningStillLoadingLogsOnce(t *testing.T) {
	app, _, db := launcherServer(t)
	var logs bytes.Buffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	slow := &slowStarts{LauncherStore: db, release: make(chan struct{})}
	defer close(slow.release)
	app.Launch.Store = slow
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for range 3 {
		app.withRunning(ctx, "acme/app", route.Status{})
	}
	if n := strings.Count(logs.String(), "still loading"); n != 1 {
		t.Fatalf("logged %d times, want once: %q", n, logs.String())
	}
}

// Issue #823: eviction follows use order, even when the clock doesn't
// move between uses.
func TestRunningCacheEvictsInUseOrder(t *testing.T) {
	t.Parallel()

	var c runningCache
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now } // never moves
	none := func(context.Context) ([]launcher.Start, error) { return nil, nil }
	for i := range maxRunningCaches {
		c.get(context.Background(), fmt.Sprintf("acme/r%d", i), clock, none)
	}
	c.get(context.Background(), "acme/r0", clock, none)
	c.get(context.Background(), "acme/r1", clock, none)
	c.get(context.Background(), "acme/new", clock, none)
	if len(c.byRepo) != maxRunningCaches || c.order.Len() != maxRunningCaches {
		t.Fatalf("%d caches, %d in order, want %d", len(c.byRepo), c.order.Len(), maxRunningCaches)
	}
	if c.byRepo["acme/r2"] != nil || c.byRepo["acme/r0"] == nil || c.byRepo["acme/r1"] == nil {
		t.Fatal("want acme/r2, used longest ago, dropped and r0, r1 kept")
	}
	c.reset("acme/new")
	if c.order.Len() != maxRunningCaches-1 {
		t.Fatalf("%d in order after a reset, want %d", c.order.Len(), maxRunningCaches-1)
	}
}

// Issue #813 review: a reset while the first read is running doesn't throw
// that read's answer away from a request already waiting on it.
func TestRunningCacheResetDuringRead(t *testing.T) {
	t.Parallel()

	var c runningCache
	started := make(chan struct{})
	release := make(chan struct{})
	want := []launcher.Start{{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "build",
		At: time.Now(), Result: launcher.ResultSent}}
	type answer struct {
		starts []launcher.Start
		err    error
	}
	got := make(chan answer, 1)
	go func() {
		s, err := c.get(context.Background(), "acme/app", time.Now, func(context.Context) ([]launcher.Start, error) {
			close(started)
			<-release
			return want, nil
		})
		got <- answer{s, err}
	}()
	<-started
	c.reset("ACME/app")
	close(release)
	a := <-got
	if a.err != nil || len(a.starts) != 1 || a.starts[0].ID != "s-aaaaaaaaaa" {
		t.Fatalf("starts %+v, err %v: want the running read's answer", a.starts, a.err)
	}
	// The next request builds a fresh cache and reads again.
	reads := 0
	if _, err := c.get(context.Background(), "acme/app", time.Now, func(context.Context) ([]launcher.Start, error) {
		reads++
		return want, nil
	}); err != nil || reads != 1 {
		t.Fatalf("err %v, %d reads after reset, want 1", err, reads)
	}
}

// failThenSlowStarts fails its first read, then blocks until released.
type failThenSlowStarts struct {
	LauncherStore
	release chan struct{}
	calls   int
}

func (s *failThenSlowStarts) RecentStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error) {
	s.calls++
	if s.calls == 1 {
		return nil, errors.New("database down")
	}
	<-s.release
	return nil, nil
}

// Issue #823: after a failed read, the next read that is still loading is
// logged again.
func TestRunningStillLoadingLogsAgainAfterFailure(t *testing.T) {
	t.Parallel()

	app, _, db := launcherServer(t)
	var logs bytes.Buffer
	app.Log = slog.New(slog.NewTextHandler(&logs, nil))
	st := &failThenSlowStarts{LauncherStore: db, release: make(chan struct{})}
	defer close(st.release)
	app.Launch.Store = st
	now := time.Date(2026, 11, 7, 12, 0, 0, 0, time.UTC)
	app.Now = func() time.Time { return now }
	app.withRunning(context.Background(), "acme/app", route.Status{}) // fails
	now = now.Add(2 * runningCacheTTL)                                // the failure has expired
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	app.withRunning(ctx, "acme/app", route.Status{})
	if n := strings.Count(logs.String(), "still loading"); n != 1 {
		t.Fatalf("logged %d times, want once after the failure: %q", n, logs.String())
	}
}

// nextLineOf is the Overview's "Next:" line in body, "" when there is none.
func nextLineOf(body string) string {
	i := strings.Index(body, `<p id="next-line"`)
	if i < 0 {
		return ""
	}
	j := strings.Index(body[i:], "</p>")
	return body[i : i+j]
}

// Issue #2377: the newest reason the dispatcher held work back is the
// "Waiting:" line, with what to do; a notice that holds nothing back
// (budget near) never is.
func TestRepoLiveNextHeld(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	now := time.Now()
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{
			{Why: "Today's 24 starts are used up.", Since: now.Add(-time.Minute), Code: dispatch.HoldBudget, Resets: now.Add(3 * time.Hour)},
			{Why: "Older reason.", Since: now.Add(-time.Hour), Code: dispatch.HoldHourlyLimit},
			{Why: "20 of today's 24 starts are used.", Since: now, Code: dispatch.HeldBudgetNear},
		}
	}
	app.Router.Next(context.Background(), "acme/app", "builder-1") // an agent works: a hold still shows
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	line := nextLineOf(body)
	for _, w := range []string{"<strong>Waiting:</strong>", "Today&#39;s 24 starts are used up.", "Agent starts a day"} {
		if !strings.Contains(line, w) {
			t.Errorf("next line doesn't say %q: %q", w, line)
		}
	}
	for _, not := range []string{"Older reason", "20 of today", "dispatcher"} {
		if strings.Contains(line, not) {
			t.Errorf("next line says %q: %q", not, line)
		}
	}

	// Only the notice: nothing is held, an agent works, so no line.
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: "20 of today's 24 starts are used.", Since: now, Code: dispatch.HeldBudgetNear}}
	}
	app.forgetLive()
	_, body = get(t, noFollow(), srv.URL+"/r/acme/app/live")
	if line := nextLineOf(body); line != "" {
		t.Errorf("agent working, nothing held: want no next line, got %q", line)
	}
}

// A hold without a code of its own gets no fix naming internals.
func TestNextForHoldWithoutCode(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	now := time.Now()
	app.Launch.Held = func(string) []dispatch.HeldReason {
		return []dispatch.HeldReason{{Why: "Something waits.", Since: now}}
	}
	n := app.nextFor(context.Background(), "acme/app", route.Status{}, route.Queue{}, "agent-ready", false, now)
	if n == nil || n.Lead != "Waiting:" || n.Text != "Something waits." {
		t.Fatalf("got %+v", n)
	}
}

// Issue #2377: with no agent working and nothing held, the line says what
// comes next, from facts only.
func TestNextForIdle(t *testing.T) {
	t.Parallel()

	now := time.Now()
	ctx := context.Background()
	for name, c := range map[string]struct {
		dispatcher bool
		launcher   bool // a builder's, working
		pending    bool // #2's tests run, its rule asks a reviewer agent
		gap        bool // a builder has been missing for over GapFor
		mainRed    bool
		ready      int
		connect    bool
		want       string // Text
		link       string
	}{
		"no tasks":                  {want: "nothing until you add a task. Label an issue agent-ready to give it to an agent."},
		"ready, no dispatcher":      {ready: 2, want: "the next agent that asks for work gets a ready task."},
		"ready, launcher":           {ready: 2, dispatcher: true, launcher: true, want: "Mergepace starts an agent on a ready task at its next run, in a few minutes."},
		"ready, no launcher":        {ready: 2, dispatcher: true, want: "the next agent that asks for work gets a ready task."},
		"main red":                  {ready: 2, mainRed: true, want: "the next agent fixes main first; new tasks wait until main's tests pass."},
		"tests running, reviewer":   {ready: 2, dispatcher: true, pending: true, want: "a reviewer starts when tests pass on", link: "https://github.com/acme/app/pull/2"},
		"tests running, no starter": {ready: 2, pending: true, want: "Mergepace checks the merge rules again when tests finish on", link: "https://github.com/acme/app/pull/2"},
		"builder missing":           {ready: 2, gap: true, want: "nothing starts until you add an agent: the repository needs a builder and none is connected.", link: "/r/acme/app/agents"},
		"builder missing, connect":  {ready: 2, gap: true, connect: true, want: "nothing starts until you add an agent: the repository needs a builder and none is connected."},
	} {
		app, _ := boardServer(t)
		if c.pending {
			app.Router.Src = agentPullHost(t)
		}
		if c.dispatcher {
			app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
		}
		if c.launcher {
			app.Launch.Store = &fakeLaunchers{saved: map[string]launcher.Launcher{"l-1": {ID: "l-1", Repo: "acme/app", Kind: "pasted", Role: launcher.RoleBuilder}}}
		}
		st := route.Status{MainRed: c.mainRed, InFlight: []route.InFlight{{Source: "PR #2", PR: 2}}}
		if c.pending {
			if _, err := app.Router.OpenPulls(ctx, "acme/app"); err != nil {
				t.Fatal(err)
			}
			app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "pending",
				Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.ReviewerAgent}}})
		}
		if c.gap {
			p := agentplan.Make(agentplan.Facts{PaceTarget: 1, FreeTasks: 2})
			app.plans.Note("acme/app", p, now.Add(-agentplan.GapFor-time.Minute))
			app.plans.Note("acme/app", p, now)
		}
		n := app.nextFor(ctx, "acme/app", st, route.Queue{Ready: c.ready}, "agent-ready", c.connect, now)
		if n == nil || n.Lead != "Next:" || n.Text != c.want || n.Link != c.link {
			t.Errorf("%s: got %+v, want %q (link %q)", name, n, c.want, c.link)
		}
	}
}

// agentPullHost is fakeHost with its open pull request #2 from an agent
// branch of the same repository (fakeHost's has no repositories, so it
// counts as a fork).
func agentPullHost(t *testing.T) *github.Client {
	t.Helper()
	gh := fakeHost(t)
	t.Cleanup(gh.Close)
	proxy := githubtest.Proxy(gh)
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/pulls" && r.URL.Query().Get("state") == "open" {
			io.WriteString(w, `[{"number":2,"head":{"ref":"claude/x","repo":{"full_name":"acme/app"}},"base":{"repo":{"full_name":"acme/app"}},"user":{"login":"bot"}}]`)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	return &github.Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

// Issue #2377: Mergepace's starts that hold no claim are listed by what
// they do, never by their start ID; one that holds a claim is listed with
// its claim only.
func TestStartedRows(t *testing.T) {
	t.Parallel()

	now := time.Now()
	running := []route.RunningAgent{
		{Name: "octo/builder-s-aaaaaaaaaa", StartID: "s-aaaaaaaaaa", Role: route.RoleBuilder, Task: "#5", State: route.AgentWorking, Since: now.Add(-time.Hour)},
		{Name: "s-bbbbbbbbbb", StartID: "s-bbbbbbbbbb", Role: route.RoleReviewer, PR: 12, State: route.AgentWorking, Since: now.Add(-5 * time.Minute)},
		{Name: "s-cccccccccc", StartID: "s-cccccccccc", Role: route.RoleFixer, PR: 13, State: route.AgentStarting, Since: now},
		{Name: "s-dddddddddd", StartID: "s-dddddddddd", Role: route.RoleBuilder, Task: "#7", State: route.AgentWorking, Since: now.Add(-2 * time.Minute)},
		{Name: "s-eeeeeeeeee", StartID: "s-eeeeeeeeee", Role: route.RoleBuilder, State: route.AgentStarting, Since: now},
	}
	got := startedRows(changeLinks{Web: "https://github.com"}, "acme/app", running, now)
	want := []startedRow{
		{Who: "Reviewer", What: "Reviewing #12", URL: "https://github.com/acme/app/pull/12", When: "started " + agoMark(now.Add(-5*time.Minute), now), StartID: "s-bbbbbbbbbb", Since: now.Add(-5 * time.Minute)},
		{Who: "Fixer", What: "Fixing #13", URL: "https://github.com/acme/app/pull/13", When: "starting", StartID: "s-cccccccccc", Since: now, Starting: true},
		{Who: "Builder", What: "Building #7", URL: "https://github.com/acme/app/issues/7", When: "started " + agoMark(now.Add(-2*time.Minute), now), StartID: "s-dddddddddd", Since: now.Add(-2 * time.Minute)},
		{Who: "Builder", What: "Building", When: "starting", StartID: "s-eeeeeeeeee", Since: now, Starting: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

// Issue #2377: a reviewer Mergepace started runs without a claim: Working
// now lists it, so the list matches the tile, with no start ID on screen
// and no "Next:" line while it works.
func TestRepoLiveWorkingListsStarts(t *testing.T) {
	t.Parallel()

	app, srv := boardServer(t)
	db := &fakeLaunchers{saved: map[string]launcher.Launcher{}}
	app.Launch.Store = db
	db.starts = []launcher.Start{{ID: "s-aaaaaaaaaa", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleReviewer, Rule: "review",
		PR: 2, Head: "abc123", At: time.Now().Add(-time.Minute), Result: launcher.ResultSent}}
	_, body := get(t, noFollow(), srv.URL+"/r/acme/app/live")
	inOrder(t, body, "1 agent working", "Working now",
		`>Reviewing #2</a>`, "starting", `<span class="path">Reviewer</span>`)
	if strings.Contains(body, ">s-aaaaaaaaaa") || strings.Contains(body, "No agent is working") {
		t.Errorf("start ID on screen, or the list says no agent works:\n%s", body)
	}
	if line := nextLineOf(body); line != "" {
		t.Errorf("an agent works and nothing is held: want no next line, got %q", line)
	}
}

// Issue #2377: in Watch only no agent starts and no work is handed out,
// so the line says that, even before the dispatcher held anything, and
// never that an agent starts.
func TestNextForWatchOnly(t *testing.T) {
	t.Parallel()

	app, _ := boardServer(t)
	app.Settings = &settings.Store{Base: app.Config}
	setModeForTest(t, app, "acme/app", settings.ModeWatch)
	app.Launch.Held = func(string) []dispatch.HeldReason { return nil }
	now := time.Now()
	n := app.nextFor(context.Background(), "acme/app", route.Status{}, route.Queue{Ready: 2}, "agent-ready", false, now)
	if n == nil || n.Lead != "Waiting:" || !strings.Contains(n.Text, "only watching") ||
		strings.Count(n.Text, "Rules page") != 1 || strings.Contains(n.Text, "starts an agent") {
		t.Fatalf("got %+v", n)
	}

	// Only starting agents paused: the line says so, with how to resume.
	setModeForTest(t, app, "acme/app", settings.ModeHandOut)
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
		t.Fatal(err)
	}
	n = app.nextFor(context.Background(), "acme/app", route.Status{}, route.Queue{Ready: 2}, "agent-ready", false, now)
	if n == nil || n.Text != "Starting agents is paused for acme/app. "+stuck.ResumeStartsFix {
		t.Fatalf("starts paused: got %+v", n)
	}
}

// #4235: the page's starts keep why a start was held (the pull request, the
// file, a broken main, a granted claim), so its counts match the
// dispatcher's for a fix refused for a held file.
func TestPageStartsKeepWhyAStartWasHeld(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	fake := app.Launch.Store.(*fakeLaunchers)
	fake.starts = append(fake.starts,
		launcher.Start{ID: "s-00000000f1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "ci_failing", PR: 7, Head: "abc", At: now.Add(-2 * time.Minute), Result: launcher.ResultSent, HeldBy: 9, HeldFile: "a.go"},
		launcher.Start{ID: "s-00000000f2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: now.Add(-2 * time.Minute), Result: launcher.ResultSent, HeldMain: true, ClaimGranted: true})
	_, got, ok := app.recentStarts(context.Background(), "acme/app")
	if !ok {
		t.Fatal("couldn't read the starts")
	}
	want := map[string]dispatch.Start{}
	for _, d := range app.previewStarts("acme/app", fake.starts) {
		want[d.ID] = d
	}
	seen := 0
	for _, d := range got {
		w, found := want[d.ID]
		if !found || (d.ID != "s-00000000f1" && d.ID != "s-00000000f2") {
			continue
		}
		seen++
		if d.HeldBy != w.HeldBy || d.HeldFile != w.HeldFile || d.HeldMain != w.HeldMain || d.ClaimGranted != w.ClaimGranted {
			t.Errorf("%s: page has held by %d file %q main %v claim %v, dispatcher has %d %q %v %v", d.ID,
				d.HeldBy, d.HeldFile, d.HeldMain, d.ClaimGranted, w.HeldBy, w.HeldFile, w.HeldMain, w.ClaimGranted)
		}
	}
	if seen != 2 || want["s-00000000f1"].HeldBy != 9 || want["s-00000000f2"].HeldMain != true {
		t.Fatalf("saw %d of 2 starts; dispatcher's: %+v", seen, want)
	}
}

// Issue #4908: a saved card's "started N minutes ago" is worked out when
// the card is shown (agoWords), not when it was read, and a start that
// was still starting keeps saying so.
func TestStartedRowsWordsFollowTheClock(t *testing.T) {
	t.Parallel()

	read := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	running := []route.RunningAgent{
		{Name: "s-bbbbbbbbbb", StartID: "s-bbbbbbbbbb", Role: route.RoleReviewer, PR: 12, State: route.AgentWorking, Since: read.Add(-5 * time.Minute)},
		{Name: "s-cccccccccc", StartID: "s-cccccccccc", Role: route.RoleFixer, PR: 13, State: route.AgentStarting, Since: read},
	}
	d := liveData{Started: startedRows(changeLinks{Web: "https://github.com"}, "acme/app", running, read)}
	d.agoWords(read.Add(20 * time.Minute))
	if got := d.Started[0].When; got != "started "+agoMark(read.Add(-5*time.Minute), read.Add(20*time.Minute)) {
		t.Errorf("working start says %q, want \"started 25 minutes ago\"", got)
	}
	if got := d.Started[1].When; got != "starting" {
		t.Errorf("starting start says %q, want \"starting\"", got)
	}
}

// #4931: a removed launcher reads "removed the builder launcher", not
// "stopped the builder launcher building".
func TestRunsAsNeedTextRemoved(t *testing.T) {
	t.Parallel()
	c := runsAsChange{Who: "sjn", Roles: true, Removed: true, WasRoles: "builder", Counts: "the reviewer's approvals", Looser: true}
	text, _ := runsAsNeedText(c)
	if want := "sjn removed the builder launcher, so the reviewer's approvals now count."; text != want {
		t.Errorf("got %q, want %q", text, want)
	}
	c.WasRoles = ""
	if text, _ := runsAsNeedText(c); !strings.HasPrefix(text, "sjn removed the launcher, so") {
		t.Errorf("no roles: %q", text)
	}
}

// #5049: a start held by another agent's claim (HeldClaim) or for a person
// (HeldPerson) keeps that through the runningCache round trip (the page's starts
// match the dispatcher's); a saved line from before the fields still reads.
func TestPageStartsKeepClaimAndPersonHolds(t *testing.T) {
	t.Parallel()

	app, now := handoutApp(t)
	fake := app.Launch.Store.(*fakeLaunchers)
	fake.starts = append(fake.starts,
		launcher.Start{ID: "s-00000000c1", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: now.Add(-2 * time.Minute), Result: launcher.ResultSent, HeldClaim: "#12", HeldFile: "a.go"},
		launcher.Start{ID: "s-00000000c2", Repo: "acme/app", Role: launcher.RoleBuilder, Rule: "new_work", At: now.Add(-2 * time.Minute), Result: launcher.ResultSent, HeldPerson: true})
	_, got, ok := app.recentStarts(context.Background(), "acme/app")
	if !ok {
		t.Fatal("couldn't read the starts")
	}
	seen := 0
	for _, d := range got {
		switch d.ID {
		case "s-00000000c1":
			seen++
			if d.HeldClaim != "#12" || d.HeldFile != "a.go" {
				t.Errorf("%s: held claim %q file %q, want #12 a.go", d.ID, d.HeldClaim, d.HeldFile)
			}
		case "s-00000000c2":
			seen++
			if !d.HeldPerson {
				t.Errorf("%s: held for a person was lost", d.ID)
			}
		}
	}
	if seen != 2 {
		t.Fatalf("saw %d of 2 starts", seen)
	}
	// A cached line saved before the fields existed still reads.
	old := `{"id":"s-00000000c3","role":"builder","rule":"new_work","at":"` + now.Format(time.RFC3339) + `","called_in":"0001-01-01T00:00:00Z"}`
	var r runningStart
	if err := json.Unmarshal([]byte(old), &r); err != nil || r.ID != "s-00000000c3" || r.HeldClaim != "" || r.HeldPerson {
		t.Fatalf("old line: %+v, %v", r, err)
	}
}

// #724: a person's chats share one name and count as one agent; the line
// says how many tasks they hold by hand, and the count stays as it was.
func TestAgentsLineSaysTasksByHand(t *testing.T) {
	t.Parallel()

	hand := func(task string) route.RunningAgent {
		return route.RunningAgent{Name: "me/person", Task: task, HandGuided: true}
	}
	for name, c := range map[string]struct {
		d    liveData
		want string
	}{
		"three": {liveData{Status: route.Status{Agents: 1, Running: []route.RunningAgent{hand("#1"), hand("#2"), hand("#3")}}}, "1 agent working (3 tasks by hand)."},
		"one":   {liveData{Status: route.Status{Agents: 1, Running: []route.RunningAgent{hand("#1")}}}, "1 agent working."},
		"mixed": {liveData{Status: route.Status{Agents: 2, Target: 3, Running: []route.RunningAgent{hand("#1"), hand("#2"), {Name: "b", Task: "#9"}}}}, "2 agents working (2 tasks by hand), up to 3 at once on new tasks."},
	} {
		if got := c.d.AgentsLine(); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
