package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/store"
)

// After a restart (nothing remembered), the recheck holds the "may merge"
// results saved by any copy, then queues the pull request again.
func TestRecheckHoldsSavedAfterRestart(t *testing.T) {
	t.Parallel()
	app, h := checkSite(t, "", "")
	fy := &fakeYes{}
	fy.SaveMergeYes(context.Background(), "acme/app", 42, "abc123", "")
	app.KeepMergeYes(func() MergeYesStore { return fy })
	if err := app.RecheckRepos(context.Background(), []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	h.mu.Lock()
	posted := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(posted) != 1 || posted[0] != "POST in_progress  Waiting: rules changed, checking again" || !prQueued(app) {
		t.Fatalf("posted %v, queued %v; want held and queued", posted, prQueued(app))
	}
	if got := fy.saved(); len(got) != 0 {
		t.Errorf("still saved after the hold: %+v", got)
	}

	// While the saved results can't be read, the recheck stays queued.
	app2, _ := checkSite(t, "", "")
	app2.KeepMergeYes(func() MergeYesStore { return &fakeYes{failRead: true} })
	if err := app2.RecheckRepos(context.Background(), []string{"acme/app"}); err == nil {
		t.Error("saved results unreadable: done, want it left queued")
	}
}

// recheckQueue is one queued recheck of acme/app.
type recheckQueue struct {
	mu    sync.Mutex
	taken bool
	done  int
}

func (q *recheckQueue) TakeRechecks(context.Context, time.Duration, int) ([]levels.Recheck, error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.taken || q.done > 0 {
		return nil, nil
	}
	q.taken = true
	return []levels.Recheck{{Kind: levels.Repo, Key: "github.com:9", Name: "acme/app", Version: 1}}, nil
}

func (q *recheckQueue) RenewRechecks(context.Context, []levels.Recheck) error { return nil }

func (q *recheckQueue) RecheckDone(context.Context, levels.Recheck) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.done++
	return nil
}

// The open pull requests are listed and queued under the repository's
// lock; when the listing fails every try, the recheck isn't done: it stays
// queued, and is done once the listing works.
func TestRecheckListingFailsStaysQueued(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	app.RetryBase = time.Millisecond
	var locked, listedLocked, failing atomic.Bool
	failing.Store(true)
	app.LockRechecks(func(context.Context, string) (func(), bool, error) {
		locked.Store(true)
		return func() { locked.Store(false) }, true, nil
	})
	inner, tr := app.GitHub.BaseURL, app.GitHub.HTTP.Transport // tr trusts the fake's certificate
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/pulls" {
			listedLocked.Store(locked.Load())
			if failing.Load() {
				http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
				return
			}
		}
		u, _ := url.Parse(inner + r.URL.RequestURI())
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, u.String(), r.Body)
		req.Header = r.Header
		resp, err := tr.RoundTrip(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
	rq := &recheckQueue{}
	rc := &levels.Rechecker{Queue: func() levels.RecheckQueue { return rq }, Scope: app.RecheckScope, Hold: app.HoldRepos, Requeue: app.RequeueRepos}
	ctx := context.Background()
	if done := rc.Once(ctx, 0); done != 0 || rq.done != 0 {
		t.Fatalf("listing failed: %d done, want the recheck left queued", done)
	}
	if !listedLocked.Load() || locked.Load() || prQueued(app) {
		t.Fatalf("listed under the lock %v, still locked %v, queued %v", listedLocked.Load(), locked.Load(), prQueued(app))
	}
	failing.Store(false)
	rq.taken = false
	if done := rc.Once(ctx, 0); done != 1 || !prQueued(app) || !listedLocked.Load() {
		t.Fatalf("listing works: %d done, queued %v, under the lock %v", done, prQueued(app), listedLocked.Load())
	}
}

// After a restart, a saved "may merge" result decided on older settings,
// posted by any copy, is held and rechecked; one decided on the current
// settings is left.
func TestRecheckStaleSavedAfterRestart(t *testing.T) {
	t.Parallel()
	app, h := checkSite(t, "", "")
	fl := &fakeLevels{version: 1}
	app.levelsRepoOf = func(context.Context, string, repoIDRead) (store.Repository, error) {
		return store.Repository{Host: "github.com", OwnerID: "5", RepoID: "9", OwnerLogin: "acme", Name: "acme/app"}, nil
	}
	app.UseLevels(func(context.Context) bool { return true }, func() LevelsStore { return fl })
	ctx := context.Background()
	lv, err := app.readLevels(ctx, "acme/app", app.readRepoID(ctx, "acme/app"))
	if err != nil || lv == nil {
		t.Fatalf("levels: %v", err)
	}
	fy := &fakeYes{}
	app.KeepMergeYes(func() MergeYesStore { return fy })
	fy.SaveMergeYes(ctx, "acme/app", 42, "abc123", lv.key)
	app.recheckStaleSaved(ctx)
	h.mu.Lock()
	posted := len(h.posted)
	h.mu.Unlock()
	if posted != 0 || prQueued(app) || len(fy.saved()) != 1 {
		t.Fatalf("current settings: %d posted, queued %v; want nothing", posted, prQueued(app))
	}
	fy.SaveMergeYes(ctx, "acme/app", 42, "abc123", "an older chain")
	app.recheckStaleSaved(ctx)
	h.mu.Lock()
	got := append([]string(nil), h.posted...)
	h.mu.Unlock()
	if len(got) != 1 || got[0] != "POST in_progress  Waiting: rules changed, checking again" || !prQueued(app) {
		t.Fatalf("older settings: posted %v, queued %v; want held and queued", got, prQueued(app))
	}
	if left := fy.saved(); len(left) != 0 {
		t.Errorf("still saved after the hold: %+v", left)
	}
}

// The regular sweep forgets the saved results of pull requests no longer
// open, so a later change holds none of them.
func TestSweepForgetsClosedMayMerge(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	fy := &fakeYes{}
	ctx := context.Background()
	fy.SaveMergeYes(ctx, "acme/app", 41, "old", "") // merged since
	fy.SaveMergeYes(ctx, "acme/app", 42, "abc123", "")
	app.KeepMergeYes(func() MergeYesStore { return fy })
	newRound(app).sweepOpenPulls(ctx, []string{"acme/app"}, 0, 0)
	if got := fy.saved(); len(got) != 1 || got[0].PR != 42 {
		t.Fatalf("saved after the sweep: %+v, want only the open #42", got)
	}
}

// A result this copy remembers and also finds saved is held once, and the
// saved one is forgotten.
func TestRecheckHoldsRememberedAndSavedOnce(t *testing.T) {
	t.Parallel()
	app, h := checkSite(t, "", "")
	fy := &fakeYes{}
	fy.SaveMergeYes(context.Background(), "acme/app", 42, "abc123", "")
	app.KeepMergeYes(func() MergeYesStore { return fy })
	seedPosted(app, "success", "")
	held, err := app.holdPosted(context.Background(), "acme/app")
	if err != nil || len(held) != 1 {
		t.Fatalf("held %v, %v; want #42 once", held, err)
	}
	h.mu.Lock()
	posted := len(h.posted)
	h.mu.Unlock()
	if posted != 1 || len(fy.saved()) != 0 {
		t.Fatalf("%d posted, saved %+v; want one hold and nothing saved", posted, fy.saved())
	}
}

// goneHost is a code host that answers 404 to everything (a repository
// deleted, or the app removed from it), counting the listings.
func goneHost(t *testing.T, app *Server) *atomic.Int32 {
	t.Helper()
	var lists atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/repos/acme/app/pulls" {
			lists.Add(1)
		}
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
	return &lists
}

// A repository that is gone (404) counts as done: its hold is tried once
// and its saved results are forgotten, its listing isn't retried, and the
// recheck is marked done instead of coming back every lease.
func TestRecheckGoneRepoDone(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	lists := goneHost(t, app)
	app.RetryBase = time.Hour // a retry would wait: none is wanted
	fy := &fakeYes{}
	fy.SaveMergeYes(context.Background(), "acme/app", 42, "abc123", "")
	fy.SaveMergeYes(context.Background(), "acme/app", 43, "def456", "")
	app.KeepMergeYes(func() MergeYesStore { return fy })
	seedPosted(app, "success", "")
	rq := &recheckQueue{}
	rc := &levels.Rechecker{Queue: func() levels.RecheckQueue { return rq }, Scope: app.RecheckScope, Hold: app.HoldRepos, Requeue: app.RequeueRepos}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // only so a broken build doesn't hang
	defer cancel()
	if done := rc.Once(ctx, 0); done != 1 || rq.done != 1 {
		t.Fatalf("gone repository: %d done, want the recheck done", done)
	}
	if n := lists.Load(); n != 1 {
		t.Errorf("listed %d times, want once", n)
	}
	if left := fy.saved(); len(left) != 0 {
		t.Errorf("saved results of a gone repository kept: %+v", left)
	}
}

// pullsHost lists n open pull requests of acme/app, 100 a page.
func pullsHost(t *testing.T, app *Server, n int) {
	t.Helper()
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/acme/app/pulls" {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		var items []string
		for pr := (page-1)*100 + 1; pr <= min(n, page*100); pr++ {
			items = append(items, fmt.Sprintf(`{"number":%d,"head":{"sha":"h%d","ref":"b%d"},"base":{"ref":"main"}}`, pr, pr, pr))
		}
		io.WriteString(w, "["+strings.Join(items, ",")+"]")
	}))
	t.Cleanup(gh.Close)
	app.GitHub.BaseURL = gh.URL
}

func queuedPRs(app *Server) map[int]bool {
	q := app.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	out := map[int]bool{}
	for _, j := range q.due {
		if j.repo == "acme/app" {
			out[j.pr] = true
		}
	}
	return out
}

// Every open pull request is queued, past checkSweep too, and while the
// check queue is full the recheck waits for room instead of dropping one.
func TestRecheckQueuesEveryOpenPull(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	n := checkSweep + 50
	pullsHost(t, app, n)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // only so a broken build doesn't hang
	defer cancel()
	if err := app.RequeueRepos(ctx, []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	if got := queuedPRs(app); len(got) != n || !got[n] {
		t.Fatalf("%d queued (the last %v), want all %d", len(got), got[n], n)
	}

	// A full queue: the recheck waits, then queues the rest once there is room.
	app2, _ := checkSite(t, "", "")
	pullsHost(t, app2, 3)
	q := app2.queue()
	q.mu.Lock()
	for i := range checkQueued - 1 {
		q.due[checkKey("acme/other", i+1)] = checkJob{repo: "acme/other", pr: i + 1, at: app2.Now().Add(time.Hour)}
	}
	q.mu.Unlock()
	done := make(chan error, 1)
	go func() { done <- app2.RequeueRepos(ctx, []string{"acme/app"}) }()
	waitUntil(t, "the queue full", func() bool { return len(queuedPRs(app2)) == 1 })
	select {
	case err := <-done:
		t.Fatalf("returned %v with pull requests left unqueued; want it to wait for room", err)
	default:
	}
	q.mu.Lock()
	for k, j := range q.due {
		if j.repo == "acme/other" {
			delete(q.due, k)
		}
	}
	q.mu.Unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := queuedPRs(app2); len(got) != 3 {
		t.Fatalf("queued %v, want all 3", got)
	}
}

// The pull requests held are queued at once, before the listing.
func TestRecheckQueuesHeldFirst(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	fy := &fakeYes{}
	fy.SaveMergeYes(context.Background(), "acme/app", 42, "abc123", "")
	app.KeepMergeYes(func() MergeYesStore { return fy })
	if err := app.HoldRepos(context.Background(), []string{"acme/app"}); err != nil {
		t.Fatal(err)
	}
	if !prQueued(app) {
		t.Fatal("the held pull request isn't queued before the listing")
	}
}

// A recheck is marked done only once the checks it queued have run: a
// server copy that stops after holding and queuing them (a deploy) leaves
// the recheck queued, and the next copy finishes every pull request held,
// whether an agent's or a person's, though the hold's saved result is gone
// and only the stopped copy's memory had it (#2898).
func TestRecheckDoneOnlyOnceChecked(t *testing.T) {
	t.Parallel()
	fy := &fakeYes{}
	fy.SaveMergeYes(context.Background(), "acme/app", 42, "abc123", "")
	rq := &recheckQueue{}

	// Copy A holds #42 and queues it, then stops before checking it.
	a, ha := checkSite(t, "", "")
	a.KeepMergeYes(func() MergeYesStore { return fy })
	a.CheckDelay = time.Hour // its check never runs before it stops
	q := a.queue()
	q.mu.Lock()
	q.looping = true // its check queue runs
	q.mu.Unlock()
	rcA := &levels.Rechecker{Queue: func() levels.RecheckQueue { return rq }, Scope: a.RecheckScope, Hold: a.HoldRepos, Requeue: a.RequeueRepos}
	ctxA, stopA := context.WithCancel(context.Background())
	doneA := make(chan int, 1)
	go func() { doneA <- rcA.Once(ctxA, 0) }()
	waitUntil(t, "copy A queuing #42", func() bool { return prQueued(a) })
	ha.mu.Lock()
	held := append([]string(nil), ha.posted...)
	ha.mu.Unlock()
	if len(held) != 1 || held[0] != "POST in_progress  Waiting: rules changed, checking again" {
		t.Fatalf("copy A posted %v, want the hold", held)
	}
	select {
	case n := <-doneA:
		t.Fatalf("copy A finished the recheck (%d done) before checking #42", n)
	default:
	}
	stopA()
	if n := <-doneA; n != 0 || rq.done != 0 {
		t.Fatalf("copy A stopped: %d done (queue %d), want the recheck left queued", n, rq.done)
	}
	if left := fy.saved(); len(left) != 0 {
		t.Fatalf("saved results after the hold: %+v", left)
	}

	// Copy B takes the recheck once A's lease ends, and checks #42.
	b, hb := checkSite(t, "", "")
	b.KeepMergeYes(func() MergeYesStore { return fy })
	b.CheckDelay = time.Millisecond
	b.NoStartupChecks = true
	// Its checks end before the fake GitHub closes (#4030).
	startChecks(t, b)
	ctxB, stopB := context.WithTimeout(context.Background(), 30*time.Second) // only so a broken build doesn't hang
	defer stopB()
	waitUntil(t, "copy B's check queue", func() bool {
		q := b.queue()
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.looping
	})
	rq.mu.Lock()
	rq.taken = false
	rq.mu.Unlock()
	rcB := &levels.Rechecker{Queue: func() levels.RecheckQueue { return rq }, Scope: b.RecheckScope, Hold: b.HoldRepos, Requeue: b.RequeueRepos}
	if n := rcB.Once(ctxB, 0); n != 1 || rq.done != 1 {
		t.Fatalf("copy B: %d done (queue %d), want the recheck done", n, rq.done)
	}
	hb.mu.Lock()
	posted := append([]string(nil), hb.posted...)
	hb.mu.Unlock()
	if len(posted) == 0 || strings.Contains(posted[len(posted)-1], rulesChangedTitle) {
		t.Fatalf("copy B posted %v by the time the recheck was done; want #42's result", posted)
	}
	if prQueued(b) || b.checkWaiting("acme/app", 42) {
		t.Error("#42 still waits for its check")
	}
}

// Waiting for the checks a recheck queued ends as soon as each has run
// once with nothing left to retry; one that is queued again (a retry)
// still counts as waiting, and a check queue that stops ends the wait
// with an error, so the recheck isn't marked done.
func TestWaitChecked(t *testing.T) {
	t.Parallel()
	app, _ := checkSite(t, "", "")
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second) // only so a broken build doesn't hang
	defer cancel()
	k := checkKey("acme/app", 42)
	if err := app.waitChecked(ctx, []string{k}); err != nil {
		t.Fatalf("no check queue here: %v, want no wait", err)
	}
	q := app.queue()
	set := func(f func()) {
		q.mu.Lock()
		f()
		q.mu.Unlock()
		app.checkEnded()
	}
	set(func() { q.looping, q.running[k] = true, true })
	done := make(chan error, 1)
	waiting := func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return q.ran != nil
	}
	go func() { done <- app.waitChecked(ctx, []string{k}) }()
	waitUntil(t, "the wait", waiting)
	// Its check ends and is queued again (a retry): still waiting.
	set(func() {
		q.due[k] = checkJob{repo: "acme/app", pr: 42, at: app.Now().Add(time.Hour)}
		delete(q.running, k)
	})
	waitUntil(t, "the wait again", waiting)
	select {
	case err := <-done:
		t.Fatalf("returned %v while #42 waits for a retry", err)
	default:
	}
	set(func() { delete(q.due, k) })
	if err := <-done; err != nil {
		t.Fatalf("checked: %v", err)
	}

	set(func() { q.running[k] = true })
	go func() { done <- app.waitChecked(ctx, []string{k}) }()
	waitUntil(t, "the second wait", waiting)
	set(func() { q.looping = false })
	if err := <-done; !errors.Is(err, errChecksNotRun) {
		t.Fatalf("check queue stopped: %v, want errChecksNotRun", err)
	}
}
