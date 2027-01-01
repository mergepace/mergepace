package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/ghapp"

	"github.com/mergepace/mergepace/internal/digest"
	"github.com/mergepace/mergepace/internal/duework"
)

// digestDueRuns is how many times a RunDue ran the digest job.
func digestDueRuns(t *testing.T, app *Server) int {
	t.Helper()
	n, _ := digestDueRunsErrs(t, app)
	return n
}

// digestDueRunsErrs is digestDueRuns that also says how the digest runs
// ended (their errors, as text), so a test that gave up can say why.
func digestDueRunsErrs(t *testing.T, app *Server) (int, []string) {
	t.Helper()
	rep, err := app.Due.RunDue(context.Background(), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	var ended []string
	for _, r := range rep.Ran {
		if r.Job == digestJobName {
			n++
			if r.Err != nil {
				ended = append(ended, r.Err.Error())
			}
		}
	}
	return n, ended
}

// installedOn makes the GitHub App list acme/app as its only installed
// repository, with no call that can fail; every other call goes to the
// host app had (none: not found).
func installedOn(t *testing.T, app *Server) {
	t.Helper()
	var orig *http.Client
	var base string
	if app.App != nil {
		orig, base = app.App.HTTP, app.GitHub.BaseURL
	}
	routes := githubtest.Routes{
		"/app/installations":                 `[{"id":7}]`,
		"/app/installations/7/access_tokens": `{"token":"ghs_x","expires_at":"2099-01-01T00:00:00Z"}`,
		"/installation/repositories":         `{"repositories":[{"full_name":"acme/app"}]}`,
	}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := routes[r.URL.Path]; ok {
			routes.ServeHTTP(w, r)
			return
		}
		if orig == nil {
			http.NotFound(w, r)
			return
		}
		req, _ := http.NewRequestWithContext(r.Context(), r.Method, base+r.URL.RequestURI(), r.Body)
		resp, err := orig.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		w.WriteHeader(resp.StatusCode)
		_, _ = io.Copy(w, resp.Body)
	}))
	t.Cleanup(gh.Close)
	key := testAppKey(t)
	app.App = ghapp.New(99, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
}

func quietFacts(app *Server) {
	app.digests.facts = func(repo string, since, until time.Time, _ bool) digest.Facts {
		return digest.Facts{Repo: repo, Since: since, Until: until, Merged: []digest.Pull{{Number: 7, Title: "fix"}}}
	}
}

// #4914: in requests mode the daily digest is a due-work job. With a clock
// that never moves, nothing is sent until the job runs; saving the settings
// wakes the repository's pair; a run that sent today's digest is next due
// tomorrow, so another run sends nothing.
func TestDigestAsDueWork(t *testing.T) {
	t.Parallel()
	srv, app, db, c, _, recv := digestSite(t)
	quietFacts(app)
	installedOn(t, app)
	app.Background, app.Now = duework.Requests, func() time.Time { return tickNow }
	// The scheduler's clock is its own: a run that failed on a busy runner
	// backs its pair off, and a wake keeps the back-off, so the retries below
	// move this clock (not the server's, which keeps the day) past it.
	var skew atomic.Int64
	testDueAt(t, app, func() time.Time { return tickNow.Add(time.Duration(skew.Load())) })
	app.registerDigestJob(mustDigestHook(t, app))
	// Ticks come (#6603): the save's ~200 ms slice leaves the send to the
	// runs below, which have the job's full time, so a busy runner can't cut
	// it off and record it as the day's.
	app.lastTick.Store(tickNow.UnixNano())
	if n, _ := recv.got(); len(n) != 0 {
		t.Fatal("a digest was sent before the job ran")
	}
	// No digest webhook yet: the run reads saved settings only and sends nothing.
	if n := digestDueRuns(t, app); n != 1 {
		t.Fatalf("first run ran %d pairs, want 1", n)
	}
	if n := digestDueRuns(t, app); n != 0 {
		t.Fatalf("a run with nothing due ran %d pairs", n)
	}
	// Saving the settings wakes the pair (the request's own slice of due
	// work runs it), with the send time already passed.
	saveDigestAt10(t, c, srv, db, recv)
	settleBackground(t, app)
	// The request's slice of due work is time-limited and can be skipped on a
	// busy runner; the wake it saved is still due, so run it here too (the
	// pair's lease keeps one send) rather than wait for a slice that may not come.
	digestDueRuns(t, app)
	// On a busy runner the first try can run out of time reading facts; with
	// a clock that never moves its retry is never due, and a failed run's
	// back-off outlasts a wake, so move the scheduler's clock past it, wake
	// the pair and run it again (the sent-today record keeps it to one send).
	// main went red twice on 14 Dec with "sent 0 digests" after five tries
	// and a full minute of waiting: more tries, each after the
	// background work settles, and a failure that says how each one ended.
	var tries []string
	for i := 0; i < 20; i++ {
		if b, _ := recv.got(); len(b) > 0 {
			break
		}
		settleBackground(t, app)
		skew.Add(int64(time.Hour))
		app.wakeDigest(context.Background(), "acme/app")
		settleBackground(t, app)
		n, ended := digestDueRunsErrs(t, app)
		tries = append(tries, fmt.Sprintf("try %d: %d runs, errors %q", i+1, n, ended))
	}
	if b := recv.waitSent(t, 1); len(b) != 1 {
		t.Fatalf("sent %d digests, want 1; %s", len(b), strings.Join(tries, "; "))
	}
	if n := digestDueRuns(t, app); n != 0 {
		t.Fatalf("the same day ran %d pairs, want none until tomorrow", n)
	}
}

// #4914: two server copies on one database run due work at the same time:
// one digest goes out, not two (the pair's lease).
func TestDigestDueTwoCopies(t *testing.T) {
	t.Parallel()
	srv, a, db, c, _, recv := digestSite(t)
	_, b, _, _, _, _ := digestSite(t)
	quietFacts(a)
	quietFacts(b)
	b.Connectables, b.Connections, b.Launch.Sealer = a.Connectables, db, a.Launch.Sealer
	// Saved before the copies run due work, so no request runs it.
	if code, body := pressDigest(t, c, srv, srv.URL, urlValues(recv.url)); code != 200 || len(db.rows) != 1 {
		t.Fatalf("save: %d %s", code, body)
	}
	installedOn(t, a)
	installedOn(t, b)
	url := sharedURL(t)
	// Both copies share one scheduler clock of their own: a run that failed
	// on a busy runner (its send cut off) backs its pair off, and with a
	// clock that never moves that retry is never due (the flake, #1766).
	// The retries below move this clock, not the server's, which keeps the day.
	var skew atomic.Int64
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		app    *Server
		holder string
	}{{a, "copy-a"}, {b, "copy-b"}} {
		due, err := duework.New(openShared(t, url), duework.Options{Holder: c.holder, Now: func() time.Time { return at.Add(time.Duration(skew.Load())) }, Log: slog.New(slog.DiscardHandler)})
		if err != nil {
			t.Fatal(err)
		}
		c.app.Background = duework.Requests
		c.app.Now = func() time.Time { return at }
		if err := c.app.UseDueWork(due); err != nil {
			t.Fatal(err)
		}
		c.app.registerDigestJob(mustDigestHook(t, c.app))
	}
	var wg sync.WaitGroup
	ran := make([]int, 2)
	for i, app := range []*Server{a, b} {
		wg.Add(1)
		go func() { defer wg.Done(); ran[i] = digestDueRuns(t, app) }()
	}
	wg.Wait()
	// If neither send got through, move the scheduler's clock past the
	// back-off and run both again; the pair's lease and the sent-today
	// record still keep it to one send.
	for i := 0; i < 8; i++ {
		if got, _ := recv.got(); len(got) > 0 {
			break
		}
		settleBackground(t, a)
		settleBackground(t, b)
		skew.Add(int64(time.Hour))
		a.wakeDigest(context.Background(), "acme/app")
		digestDueRuns(t, a)
		digestDueRuns(t, b)
	}
	if got := recv.waitSent(t, 1); len(got) != 1 {
		t.Fatalf("sent %d digests (first runs %v), want 1", len(got), ran)
	}
	if again := digestDueRuns(t, a) + digestDueRuns(t, b); again != 0 {
		t.Fatalf("a second round ran %d pairs the same day", again)
	}
}

func urlValues(u string) url.Values {
	return url.Values{"action": {"save"}, "option:url": {u}, "option:send_at": {"10:00"}, "option:time_zone": {"UTC"}}
}

func mustDigestHook(t *testing.T, app *Server) *digest.Webhook {
	t.Helper()
	h, ok := app.connectables().Lookup(digest.Name)
	if !ok {
		t.Fatal("no digest webhook")
	}
	return h.(*digest.Webhook)
}

// #6603: while ticks come, a request's ~200 ms slice doesn't start a digest
// send (on a slow receiver it would be cut off and recorded as the day's, so
// the day's digest would never go out); the next tick sends it, once.
func TestDigestInASliceWaitsForTheTick(t *testing.T) {
	t.Parallel()
	srv, app, db, c, _, recv := digestSite(t)
	quietFacts(app)
	installedOn(t, app)
	app.EventOnce = &fakeOnce{}
	app.Background, app.Now = duework.Requests, func() time.Time { return tickNow }
	var skew atomic.Int64
	testDueAt(t, app, func() time.Time { return tickNow.Add(time.Duration(skew.Load())) })
	app.registerDigestJob(mustDigestHook(t, app))
	app.lastTick.Store(tickNow.UnixNano()) // ticks come
	// A receiver that never answers: a send started in a slice is cut off.
	recv.mu.Lock()
	recv.hold = make(chan struct{})
	hold := recv.hold
	recv.mu.Unlock()
	saveDigestAt10(t, c, srv, db, recv)
	settleBackground(t, app)
	// On a busy runner the slice's ~200 ms can end before it starts the job:
	// that is the slice's own end, not a failure.
	if _, err := app.runDue(context.Background(), "background slice", sliceBudget); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	settleBackground(t, app)
	if last, ok := app.digests.getSent("acme/app"); ok {
		t.Fatalf("a slice started the send and it was recorded for the day: %+v", last)
	}
	close(hold)
	recv.mu.Lock()
	recv.hold = nil
	recv.mu.Unlock()
	skew.Add(int64(2 * digestToTick))
	if _, err := app.runDue(context.Background(), "background tick", tickBudget); err != nil {
		t.Fatal(err)
	}
	if b := recv.waitSent(t, 1); len(b) != 1 {
		t.Fatalf("the tick sent %d digests, want 1", len(b))
	}
	if _, err := app.runDue(context.Background(), "background tick", tickBudget); err != nil {
		t.Fatal(err)
	}
	if b, _ := recv.got(); len(b) != 1 {
		t.Fatalf("sent %d digests the same day, want 1", len(b))
	}
}

// Without ticks (a server driven by requests alone), a slice still sends the
// digest, as before #6603.
func TestDigestInASliceSendsWithoutTicks(t *testing.T) {
	t.Parallel()
	srv, app, db, c, _, recv := digestSite(t)
	quietFacts(app)
	installedOn(t, app)
	// Saved with no request slices (always mode), so the save's own slice
	// can't start the send and cut it off before the run below (the
	// behaviour of a server without ticks, which this test doesn't time).
	app.Background, app.Now = duework.Always, func() time.Time { return tickNow }
	testDueAt(t, app, func() time.Time { return tickNow })
	hook := mustDigestHook(t, app)
	app.registerDigestJob(hook)
	saveDigestAt10(t, c, srv, db, recv)
	settleBackground(t, app)
	app.Background = duework.Requests
	ctx := context.WithValue(context.Background(), sliceKey{}, true)
	if _, err := app.digestJobRun(ctx, hook, "acme/app", tickNow); err != nil {
		t.Fatal(err)
	}
	if b := recv.waitSent(t, 1); len(b) != 1 {
		t.Fatalf("without ticks the slice sent %d digests, want 1", len(b))
	}
}

// saveDigestAt10 saves the digest on the Merging page: recv's address, sent
// at 10:00 UTC.
func saveDigestAt10(t *testing.T, c *http.Client, srv *httptest.Server, db *fakeConnections, recv *digestReceiver) {
	t.Helper()
	if code, body := pressDigest(t, c, srv, srv.URL, url.Values{"action": {"save"}, "option:url": {recv.url}, "option:send_at": {"10:00"}, "option:time_zone": {"UTC"}}); code != 200 || len(db.rows) != 1 {
		t.Fatalf("save: %d %s", code, body)
	}
}

// In a request's slice the digest job never fails or starts a send it might
// cut off (main red, 2026-12-15: two slices that ran out of time backed
// the job off past the tick): with ticks coming and the settings unreadable,
// it leaves the send to the tick; out of time, it says the next tick and
// returns no error, so no backoff pushes the next run out.
func TestDigestSliceUnsureOrOutOfTime(t *testing.T) {
	t.Parallel()
	srv, app, db, c, _, recv := digestSite(t)
	quietFacts(app)
	installedOn(t, app)
	app.Background, app.Now = duework.Always, func() time.Time { return tickNow }
	testDueAt(t, app, func() time.Time { return tickNow })
	hook := mustDigestHook(t, app)
	app.registerDigestJob(hook)
	saveDigestAt10(t, c, srv, db, recv)
	settleBackground(t, app)
	app.Background = duework.Requests
	slice := context.WithValue(context.Background(), sliceKey{}, true)
	check := func(name string, ctx context.Context) {
		t.Helper()
		next, err := app.digestJobRun(ctx, hook, "acme/app", tickNow)
		if err != nil || !next.Equal(tickNow.Add(digestToTick)) {
			t.Fatalf("%s: next %v, err %v; want the next tick, no error", name, next, err)
		}
		if last, ok := app.digests.getSent("acme/app"); ok {
			t.Fatalf("%s: the day was recorded: %+v", name, last)
		}
		if b, _ := recv.got(); len(b) != 0 {
			t.Fatalf("%s: sent %d digests", name, len(b))
		}
	}

	// Ticks come and the settings can't be read: leave it to the tick.
	app.lastTick.Store(tickNow.UnixNano())
	db.mu.Lock()
	db.err = errors.New("connections: read failed")
	db.mu.Unlock()
	check("unreadable settings", slice)
	db.mu.Lock()
	db.err = nil
	db.mu.Unlock()

	// No ticks (a slice is all there is) and the slice is already out of time.
	app.lastTick.Store(0)
	out, cancel := context.WithCancel(slice)
	cancel()
	check("out of time", out)
}
