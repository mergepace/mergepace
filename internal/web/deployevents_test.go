package web

import (
	"context"
	"fmt"
	"github.com/mergepace/mergepace/internal/deploy"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// fakeDeployPace is a deployPacer on a fake clock: after queues what it is
// asked to run, advance runs what has come due; run counts the reads.
type fakeDeployPace struct {
	mu    sync.Mutex
	now   time.Time
	queue []fakeAfter
	reads map[string]int
	p     *deployPacer
}

type fakeAfter struct {
	at time.Time
	f  func()
}

func newFakeDeployPace() *fakeDeployPace {
	f := &fakeDeployPace{now: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC), reads: map[string]int{}}
	f.p = &deployPacer{
		now: func() time.Time { f.mu.Lock(); defer f.mu.Unlock(); return f.now },
		after: func(d time.Duration, fn func()) {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.queue = append(f.queue, fakeAfter{f.now.Add(d), fn})
		},
		run: func(repo string) bool { f.mu.Lock(); f.reads[repo]++; f.mu.Unlock(); return true },
	}
	return f
}

// advance moves the clock by d, running what comes due on the way.
func (f *fakeDeployPace) advance(d time.Duration) {
	f.mu.Lock()
	f.now = f.now.Add(d)
	var due []func()
	rest := f.queue[:0]
	for _, q := range f.queue {
		if !q.at.After(f.now) {
			due = append(due, q.f)
		} else {
			rest = append(rest, q)
		}
	}
	f.queue = rest
	f.mu.Unlock()
	for _, fn := range due {
		fn()
	}
}

// #3570: three events in a minute make one check, within a minute; only a
// push to the default branch or a finished run on it asks for one.
func TestDeployEventsOneCheckPerBurst(t *testing.T) {
	t.Parallel()
	f := newFakeDeployPace()
	s := &Server{}
	s.per.deployPacer.set(f.p)

	s.noteDeployEvent("pull_request", "opened", "acme/app", "main", "", nil)
	s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/feature", nil)
	s.noteDeployEvent("workflow_run", "requested", "acme/app", "main", "", &checkEvent{HeadBranch: "main"})
	s.noteDeployEvent("workflow_run", "completed", "acme/app", "main", "", &checkEvent{HeadBranch: "feature"})
	f.advance(time.Minute)
	if f.reads["acme/app"] != 0 {
		t.Fatalf("a read for events that say nothing about main: %v", f.reads)
	}

	s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
	f.advance(10 * time.Second)
	s.noteDeployEvent("workflow_run", "completed", "acme/app", "main", "", &checkEvent{HeadBranch: "main"})
	f.advance(10 * time.Second)
	s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
	f.advance(time.Minute)
	if f.reads["acme/app"] != 1 {
		t.Fatalf("three events in a minute made %d checks, want 1", f.reads["acme/app"])
	}
	// A later burst is a new check.
	s.noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
	f.advance(time.Minute)
	if f.reads["acme/app"] != 2 {
		t.Fatalf("a later push made %d checks in all, want 2", f.reads["acme/app"])
	}
	// A server whose loop isn't running ignores events.
	(&Server{}).noteDeployEvent("push", "", "acme/app", "main", "refs/heads/main", nil)
}

func TestDeployBackstopEvery(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		idle    time.Duration
		due     bool
		every   time.Duration
		stopped bool
	}{
		{0, false, deployEvery, false},
		{9 * time.Minute, false, deployEvery, false},
		{3 * time.Hour, true, deployEvery, false}, // a deploy due keeps it busy
		{11 * time.Minute, false, 30 * time.Minute, false},
		{time.Hour, false, time.Hour, false},
		{5 * time.Hour, false, time.Hour, false},
		{6 * time.Hour, false, 3 * time.Hour, false},
		{7*24*time.Hour - time.Minute, false, 3 * time.Hour, false},
		{7 * 24 * time.Hour, false, 0, true},
		{7 * 24 * time.Hour, true, 0, true},
	} {
		every, stopped := deployBackstopEvery(c.idle, c.due)
		if every != c.every || stopped != c.stopped {
			t.Errorf("idle %v due %v: %v stopped %v, want %v stopped %v", c.idle, c.due, every, stopped, c.every, c.stopped)
		}
	}
}

// backstopReads counts the reads the round loop makes for one repository
// over d with no events, visiting it every deployEvery (a round).
func backstopReads(f *fakeDeployPace, repo string, d time.Duration, due bool) int {
	n := 0
	for end := f.p.now().Add(d); f.p.now().Before(end); f.advance(deployEvery) {
		if f.p.dueNow(repo, due) {
			n++
			f.p.read(repo)
		}
	}
	return n
}

// #3570: with no events a busy repository is read about every 10 minutes, a
// quiet one in steps, and one quiet for 7 days not at all until its next event.
func TestDeployBackstopPace(t *testing.T) {
	t.Parallel()
	f := newFakeDeployPace()
	// Busy: a deploy is due all the time.
	if n := backstopReads(f, "acme/busy", time.Hour, true); n != 6 {
		t.Errorf("a busy repository: %d reads an hour, want 6", n)
	}

	// Quiet: start it, let it go quiet for a day, then count an hour.
	f.p.event("acme/quiet", false)
	backstopReads(f, "acme/quiet", 24*time.Hour, false)
	if n := backstopReads(f, "acme/quiet", time.Hour, false); n != 0 && n != 1 {
		t.Errorf("a quiet repository: %d reads an hour, want 1 at most (every 3 hours)", n)
	}
	// Steps as it quiets: 10 minutes busy, 30 minutes, hourly, 3 hours.
	g := newFakeDeployPace()
	g.p.event("acme/x", false)
	var at []string
	start := g.p.now()
	for g.p.now().Sub(start) < 8*time.Hour {
		if g.p.dueNow("acme/x", false) {
			at = append(at, fmt.Sprint(g.p.now().Sub(start)))
			g.p.read("acme/x")
		}
		g.advance(deployEvery)
	}
	t.Logf("reads while going quiet: %v", at)
	if got, want := fmt.Sprint(at), "[0s 30m0s 1h30m0s 2h30m0s 3h30m0s 4h30m0s 5h30m0s]"; got != want {
		t.Errorf("reads while going quiet: %v, want %v", got, want)
	}

	// Seven days with no events: stopped; an event starts it again.
	h := newFakeDeployPace()
	h.p.event("acme/old", false)
	backstopReads(h, "acme/old", deployStopAfter, false)
	if n := backstopReads(h, "acme/old", 12*time.Hour, false); n != 0 {
		t.Errorf("a repository quiet for 7 days was read %d times", n)
	}
	h.p.event("acme/old", false)
	if !h.p.dueNow("acme/old", false) {
		t.Error("an event didn't start it again")
	}
}

// #3570 (the pull request's numbers): GitHub reads an hour for 10 quiet and
// 1 busy repository, before (every deployEvery for each) and after.
func TestDeployCallsAnHour(t *testing.T) {
	t.Parallel()
	f := newFakeDeployPace()
	repos := []string{"acme/busy"}
	for i := 0; i < 10; i++ {
		repos = append(repos, fmt.Sprintf("acme/quiet%d", i))
		f.p.event(repos[len(repos)-1], false)
	}
	f.p.event("acme/busy", false)
	// A day of no events for the quiet ones first.
	for i := 0; i < 24*6; i++ {
		for _, r := range repos[1:] {
			if f.p.dueNow(r, false) {
				f.p.read(r)
			}
		}
		f.p.event("acme/busy", false) // busy: an event every round
		f.advance(deployEvery)
	}
	after := 0
	for i := 0; i < 6; i++ {
		for _, r := range repos {
			if f.p.dueNow(r, r == "acme/busy") {
				after++
				f.p.read(r)
			}
		}
		f.advance(deployEvery)
	}
	before := 6 * len(repos)
	t.Logf("deploy fact reads an hour for 10 quiet and 1 busy repository: before %d, after %d", before, after)
	if before != 66 || after != 6 {
		t.Errorf("before %d, after %d", before, after)
	}
}

// headCounts counts the default-branch head reads (the call every deploy
// check starts with) per repository.
type headCounts struct {
	deployFiles
	n map[string]int
}

func (h *headCounts) DefaultHead(ctx context.Context, owner, name string) (string, string, error) {
	h.mu.Lock()
	h.n[owner+"/"+name]++
	h.mu.Unlock()
	return h.deployFiles.DefaultHead(ctx, owner, name)
}

// #3570 review: the round loop itself skips a repository with no events on
// later rounds, reads it again once its step has passed, reads it after an
// event, and stops reading one quiet for 7 days.
func TestKeepDeployFactsBackstop(t *testing.T) {
	t.Parallel()
	files := &headCounts{deployFiles: deployFiles{head: "aaa1111", file: "deploy:\n  workflow: deploy.yml\n"}, n: map[string]int{}}
	now := time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)
	start := now
	// CI passed and the commit is deployed: nothing is due, so the
	// repository is busy only while events keep coming.
	host := &deployReads{passed: now, seen: []deploy.Seen{{Commit: "aaa1111", At: now, Done: true, OK: true}}}
	app := &Server{Deploys: &deployFacts{}, RepoFiles: files, deployHost: host, Now: func() time.Time { return now }, Log: slog.New(slog.DiscardHandler)}
	reads := func() int { files.mu.Lock(); defer files.mu.Unlock(); return files.n["acme/app"] }

	var log []string
	mark := func(label string) { log = append(log, fmt.Sprintf("%s=%d", label, reads())) }
	var eventDone bool
	marked := map[string]bool{}
	list := func(context.Context) ([]string, error) { return []string{"acme/app"}, nil }
	wait := func(d time.Duration) bool {
		now = now.Add(d)
		since := now.Sub(start)
		if since >= 2*time.Hour && !marked["2h"] {
			marked["2h"] = true
			mark("2h")
		}
		if since >= 7*24*time.Hour && !marked["7d"] {
			marked["7d"] = true
			mark("7d")
		}
		if since >= 8*24*time.Hour && !eventDone {
			eventDone = true
			mark("8d")
			app.noteDeployEvent("pull_request", "opened", "acme/app", "main", "", nil)
		}
		return since < 8*24*time.Hour+30*time.Minute
	}
	app.keepDeployFacts(context.Background(), list, wait, func(time.Duration) time.Duration { return 0 })
	mark("end")
	t.Log(log)
	// Every round for 2 hours would be 12 reads; the backstop steps down.
	if got := reads(); got == 0 {
		t.Fatal("never read")
	}
	if !marked["2h"] || !marked["7d"] || !eventDone {
		t.Fatalf("the loop didn't run long enough: %v", log)
	}
	// 12 rounds in 2 hours read 3 times; 7d to 8d adds none (stopped) until the event reads once.
	if got, want := fmt.Sprint(log), "[2h=3 7d=61 8d=61 end=62]"; got != want {
		t.Errorf("reads %v, want %v", got, want)
	}
}

// #3585: events for 50 repositories in one burst never run more than
// deployReadsInFlight reads at once, every repository is still read once, and
// the debounce gets its jitter.
func TestDeployEventsCapReadsInFlight(t *testing.T) {
	t.Parallel()
	f := newFakeDeployPace()
	var jittered []time.Duration
	f.p.jitter = func(max time.Duration) time.Duration { jittered = append(jittered, max); return max / 2 }
	var mu sync.Mutex
	cur, peak, total := 0, 0, 0
	release := make(chan struct{})
	f.p.run = func(string) bool {
		mu.Lock()
		cur++
		total++
		peak = max(peak, cur)
		mu.Unlock()
		<-release
		mu.Lock()
		cur--
		mu.Unlock()
		return true
	}
	const repos = 50
	for i := 0; i < repos; i++ {
		name := fmt.Sprintf("acme/app%d", i)
		f.p.event(name, true)
		f.p.event(name, true) // the same burst: still one read
	}
	if len(jittered) != repos || jittered[0] != deployJitter {
		t.Fatalf("jitter asked %d times, first %v", len(jittered), jittered[:1])
	}
	f.mu.Lock()
	early := f.queue[0].at.Sub(f.now)
	due := f.queue
	f.queue = nil
	f.mu.Unlock()
	if early != deployDebounce+deployJitter/2 {
		t.Fatalf("check set for %v", early)
	}
	var wg sync.WaitGroup
	for _, q := range due {
		wg.Add(1)
		go func() { defer wg.Done(); q.f() }()
	}
	// Let reads run one at a time until all are done; the peak is checked after.
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	for finished := false; !finished; {
		select {
		case release <- struct{}{}:
		case <-done:
			finished = true
		}
	}
	if peak > deployReadsInFlight || peak == 0 || total != repos {
		t.Fatalf("peak %d reads at once (cap %d), %d reads for %d repositories", peak, deployReadsInFlight, total, repos)
	}
}
