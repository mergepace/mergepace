package web

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/store"
)

// dueCheckSite is checkSite in requests mode (#4895) on a clock that never
// moves: no timer runs, StartChecks only marks the queue as running, and
// the merge check's work happens only when a job of CheckJobs is run.
func dueCheckSite(t *testing.T) (*Server, *prHost) {
	t.Helper()
	app, h := checkSite(t, "", "")
	app.Background = duework.Requests
	app.NoStartupChecks = true
	app.Now = func() time.Time { return tickNow }
	startChecks(t, app)
	waitUntil(t, "the check queue to be marked running", func() bool {
		q := app.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.looping
	})
	return app, h
}

// dueScheduler makes a scheduler on the saved rows in mem with only the
// named jobs of app.CheckJobs (the sweep for acme/app alone), and sets it
// as app's.
func dueScheduler(t *testing.T, app *Server, mem *memDueWork, names ...string) *duework.Scheduler {
	t.Helper()
	d, err := duework.New(mem, duework.Options{Holder: "test-copy", Now: func() time.Time { return tickNow }, Log: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	repos := func(context.Context) ([]string, error) { return []string{"acme/app"}, nil }
	for _, j := range app.CheckJobs(repos) {
		for _, n := range names {
			if j.Name == n {
				if err := d.Register(j); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	app.Due = d
	return d
}

// runDueJobs runs what is due once of the named jobs, on the fixed clock.
func runDueJobs(t *testing.T, app *Server, names ...string) duework.Report {
	rep, _ := runDueJobsOn(t, app, newMemDueWork(), names...)
	return rep
}

// runDueJobsOn is runDueJobs on the saved rows in mem.
func runDueJobsOn(t *testing.T, app *Server, mem *memDueWork, names ...string) (duework.Report, *memDueWork) {
	t.Helper()
	d := dueScheduler(t, app, mem, names...)
	rep, err := d.RunDue(context.Background(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rep.Ran {
		if r.Err != nil {
			t.Fatalf("job %s failed: %v", r.Job, r.Err)
		}
	}
	return rep, mem
}

func postedCount(h *prHost) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.posted)
}

// The sweep lists a repository's open pull requests when its job runs
// and queues them; the merge check is posted only when the queue job runs.
func TestDueSweepQueuesAndQueueJobPostsTheCheck(t *testing.T) {
	t.Parallel()
	app, h := dueCheckSite(t)

	rep := runDueJobs(t, app, checkSweepJob)
	if len(rep.Ran) != 1 || rep.Ran[0].Job != checkSweepJob || rep.Ran[0].Repo != "acme/app" {
		t.Fatalf("ran %+v, want the sweep job for acme/app", rep.Ran)
	}
	if !prQueued(app) {
		t.Fatal("the sweep job queued nothing, want the open pull request queued")
	}
	if n := postedCount(h); n != 0 {
		t.Fatalf("%d checks posted by the sweep job alone, want none until the queue job runs", n)
	}
	if next := rep.Ran[0].Next; !next.After(tickNow) {
		t.Errorf("the sweep is next due at %v, want a later time on the repository's pace", next)
	}

	rep = runDueJobs(t, app, checkQueueJob)
	if len(rep.Ran) != 1 || rep.Ran[0].Job != checkQueueJob {
		t.Fatalf("ran %+v, want the queue job", rep.Ran)
	}
	if prQueued(app) {
		t.Error("the pull request is still queued after the queue job ran")
	}
	if n := postedCount(h); n != 1 {
		t.Errorf("%d checks posted, want one", n)
	}
}

// A check queued for later is not run before its time, and the queue job
// says when it is next due.
func TestDueQueueJobWaitsForALaterCheck(t *testing.T) {
	t.Parallel()
	app, h := dueCheckSite(t)
	app.queueCheck("acme/app", 42) // queued for checkDelay from now
	rep := runDueJobs(t, app, checkQueueJob)
	if n := postedCount(h); n != 0 || !prQueued(app) {
		t.Fatalf("%d posted, queued %v; want it kept for its time", n, prQueued(app))
	}
	if got, want := rep.Ran[0].Next, tickNow.Add(checkDelay); !got.Equal(want) {
		t.Errorf("queue job next due %v, want %v (when the check is due)", got, want)
	}
}

// A recheck runs the checks it queued inside its own run, with no wait on
// a timer, and is done only when they have run.
func TestDueRecheckRunsItsChecksWithoutWaiting(t *testing.T) {
	t.Parallel()
	app, h := dueCheckSite(t)
	seedPosted(app, "success", "")
	if err := app.RecheckRepos(context.Background(), []string{"acme/app"}); err != nil {
		t.Fatalf("the recheck: %v, want it done once its checks ran", err)
	}
	if prQueued(app) {
		t.Error("the pull request is still queued after the recheck")
	}
	h.mu.Lock()
	posted := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(posted) != 2 || posted[0] != "POST in_progress  Waiting: rules changed, checking again" || !strings.HasPrefix(posted[1], "PATCH") {
		t.Errorf("posted %v, want the hold and then the check's new result", posted)
	}
}

// A full queue leaves the recheck queued for later instead of waiting for
// room that no timer would make.
func TestDueRecheckFullQueueLeavesItQueued(t *testing.T) {
	t.Parallel()
	app, _ := dueCheckSite(t)
	q := app.queue()
	q.mu.Lock()
	for i := range checkQueued {
		q.due[checkKey("acme/other", i+1)] = checkJob{repo: "acme/other", pr: i + 1, at: tickNow.Add(time.Hour)}
	}
	q.mu.Unlock()
	if err := app.queueCheckWait(context.Background(), "acme/app", 42); err != errCheckQueueFull {
		t.Fatalf("queueCheckWait on a full queue: %v, want errCheckQueueFull", err)
	}
}

// The stale recheck runs when its job runs: a result decided on older
// settings is held and queued again.
func TestDueStaleRecheckRunsAsAJob(t *testing.T) {
	t.Parallel()
	app, h := dueCheckSite(t)
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	seedPosted(app, "success", "an older chain")
	if n := postedCount(h); n != 0 {
		t.Fatalf("%d posted before the job ran, want none", n)
	}
	rep := runDueJobs(t, app, checkStaleJob)
	if len(rep.Ran) != 1 || rep.Ran[0].Job != checkStaleJob {
		t.Fatalf("ran %+v, want the stale recheck job", rep.Ran)
	}
	h.mu.Lock()
	got := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(got) != 1 || got[0] != "POST in_progress  Waiting: rules changed, checking again" || !prQueued(app) {
		t.Fatalf("posted %v, queued %v; want held and queued", got, prQueued(app))
	}
	if !rep.Ran[0].Next.Equal(tickNow.Add(recheckStaleEvery)) {
		t.Errorf("next due %v, want in recheckStaleEvery", rep.Ran[0].Next)
	}
}

// A repository quiet for a week stops: its sweep job has no next time. An
// event reaching another copy (or this one after a restart: it knows
// nothing of the stop) wakes it, from the saved row alone.
func TestDueSweepStopsWhenQuietAndAnEventOnAnotherCopyWakesIt(t *testing.T) {
	t.Parallel()
	app, _ := dueCheckSite(t)
	q := app.queue()
	q.mu.Lock()
	q.paces = map[string]*repoSweep{"acme/app": {active: tickNow.Add(-2 * sweepStopAfter), listed: tickNow.Add(-time.Hour)}}
	q.mu.Unlock()
	rep, mem := runDueJobsOn(t, app, newMemDueWork(), checkSweepJob)
	if !rep.Ran[0].Next.IsZero() {
		t.Fatalf("a quiet repository is next due %v, want none until woken", rep.Ran[0].Next)
	}
	nextOf := func() time.Time {
		mem.mu.Lock()
		defer mem.mu.Unlock()
		return mem.pairs[[2]string{checkSweepJob, "acme/app"}].Next
	}
	if !nextOf().IsZero() {
		t.Fatalf("saved next time %v, want none", nextOf())
	}

	other, _ := dueCheckSite(t) // another copy: its memory has no note of the stop
	dueScheduler(t, other, mem, checkSweepJob)
	other.noteRepoActive("acme/app") // an agent call or a page visit
	if !nextOf().Equal(tickNow) {
		t.Errorf("saved next time %v after the visit on another copy, want due now", nextOf())
	}
}

// A burst of events about one repository wakes its sweep job once.
func TestDueSweepWakesOncePerBurst(t *testing.T) {
	t.Parallel()
	app, _ := dueCheckSite(t)
	mem := newMemDueWork()
	runDueJobsOn(t, app, mem, checkSweepJob)
	mem.mu.Lock()
	p := mem.pairs[[2]string{checkSweepJob, "acme/app"}]
	later := tickNow.Add(time.Hour)
	p.Next = later
	mem.mu.Unlock()
	app.noteRepoActive("acme/app")
	mem.mu.Lock()
	p.Next = later // put off again: a second event in the burst must not wake it
	mem.mu.Unlock()
	app.noteRepoActive("acme/app")
	mem.mu.Lock()
	got := p.Next
	mem.mu.Unlock()
	if !got.Equal(later) {
		t.Errorf("a second event in the burst woke the job (next %v), want one wake", got)
	}
}

// A new copy goes on from the pair's saved last run, not from its own
// start (#5036): a pair that ran 2 minutes ago runs the brake and CI-wait
// looks (every minute) on the copy's first run, and not the watch look
// (every 5 minutes), which is 2 minutes into its wait.
func TestDueQueueJobTimersStartFromTheSavedLastRun(t *testing.T) {
	t.Parallel()
	app, _ := dueCheckSite(t)
	ago := tickNow.Add(-2 * time.Minute)
	mem := newMemDueWork()
	mem.pairs[[2]string{checkQueueJob, ""}] = &store.DuePair{Job: checkQueueJob, Next: tickNow, LastRun: ago}
	runDueJobsOn(t, app, mem, checkQueueJob)
	q := app.queue()
	q.mu.Lock()
	got := q.timers
	q.mu.Unlock()
	if !got.braked.Equal(tickNow) || !got.ciWaited.Equal(tickNow) {
		t.Errorf("brake %v, CI wait %v; want both run at %v", got.braked, got.ciWaited, tickNow)
	}
	if !got.watched.Equal(ago) {
		t.Errorf("watch look %v, want it still waiting from %v", got.watched, ago)
	}
}

// A pair that never ran starts its timers at the copy's first run, as before.
func TestDueQueueJobTimersStartNowWithNoSavedRun(t *testing.T) {
	t.Parallel()
	app, _ := dueCheckSite(t)
	runDueJobs(t, app, checkQueueJob)
	q := app.queue()
	q.mu.Lock()
	got := q.timers
	q.mu.Unlock()
	if !got.braked.Equal(tickNow) || !got.watched.Equal(tickNow) {
		t.Errorf("timers %+v, want all started at %v", got, tickNow)
	}
}

// A new copy doesn't look through the saved results again when the pair
// ran less than recheckSavedEvery ago, on any copy (#5036): the look's time
// (savedAt) stays the saved last run, and moves to now when it ran.
func TestDueStaleJobDoesNotRecheckSavedAgainRightAfterARun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		ago  time.Duration
		ran  bool
	}{{"ran just now", recheckSavedEvery / 2, false}, {"ran long ago", recheckSavedEvery * 2, true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			app, _ := dueCheckSite(t)
			last := tickNow.Add(-tc.ago)
			mem := newMemDueWork()
			mem.pairs[[2]string{checkStaleJob, ""}] = &store.DuePair{Job: checkStaleJob, Next: tickNow, LastRun: last}
			runDueJobsOn(t, app, mem, checkStaleJob)
			q := app.queue()
			q.mu.Lock()
			got := q.savedAt
			q.mu.Unlock()
			want := last
			if tc.ran {
				want = tickNow
			}
			if !got.Equal(want) {
				t.Errorf("saved results last looked at %v, want %v", got, want)
			}
		})
	}
}
