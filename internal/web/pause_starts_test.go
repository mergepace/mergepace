package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/settings"
)

// Starts offered before a pause, or kept for a worker's lingering wait,
// aren't given to workers while paused; they stay offered and go out once
// it's resumed.
func TestPauseHoldsOfferedStarts(t *testing.T) {
	t.Parallel()

	holdsOfferedStarts(t, func(app *Server) {
		if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
			t.Fatal(err)
		}
	}, func(app *Server) {
		if _, err := app.resume("acme/app", "admin"); err != nil {
			t.Fatal(err)
		}
	})
}

// The older switch that pauses only starts (POST
// /api/v1/launchers/pause-all) holds offered starts the same way (#1081).
func TestPauseAllStartsHoldsOfferedStarts(t *testing.T) {
	t.Parallel()

	switchTo := func(paused bool) func(app *Server) {
		return func(app *Server) {
			t.Helper()
			if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = paused }); err != nil {
				t.Fatal(err)
			}
			if app.StartsPaused("acme/app") != paused {
				t.Fatalf("StartsPaused isn't %v", paused)
			}
		}
	}
	holdsOfferedStarts(t, switchTo(true), switchTo(false))
}

// holdsOfferedStarts checks that pause holds acme/app's offered starts,
// those kept for a lingering wait too, until resume.
func holdsOfferedStarts(t *testing.T, pause, resume func(app *Server)) {
	t.Helper()
	app, srv, db := workHubServer(t)
	tok, c := worker(t, app, "builder")
	req := record(t, db, "s-0000fa01", "builder", time.Now())
	if ok, _ := db.OfferStart(context.Background(), req.Repo, req.StartID, "standard", time.Now()); !ok {
		t.Fatal("not offered")
	}
	// Kept for the key's lingering wait before the pause.
	w := &waiter{key: c, tiers: map[string]bool{"standard": true}, repos: map[string]bool{"acme/app": true}, slots: 1, got: make(chan *offer, 1)}
	app.hub.mu.Lock()
	app.hub.init()
	app.hub.add(w)
	w.ended, w.lingerUntil = true, time.Now().Add(time.Minute)
	app.hub.mu.Unlock()
	if !app.offerStart(context.Background(), db, db.start(req.StartID)) {
		t.Fatal("not kept for the lingering wait")
	}
	pause(app)
	if app.offerStart(context.Background(), db, db.start(req.StartID)) {
		t.Fatal("a start was offered while paused")
	}
	// The key waits again: its kept start isn't given, nor by the sweep.
	got := waitFor(srv.URL+"/api/v1/work/wait", tok)
	waiting(app, 1)
	app.sweepWorkerStarts(context.Background())
	if out := <-got; out["start"] != nil {
		t.Fatalf("a worker got a start while paused: %v", out)
	}
	if st := db.start(req.StartID); st.Offer != launcher.OfferOffered {
		t.Fatalf("not left offered: %+v", st)
	}
	resume(app)
	app.WaitLength = 5 * time.Second
	got = waitFor(srv.URL+"/api/v1/work/wait", tok)
	waitUntil(t, "the worker's wait to open", func() bool {
		app.hub.mu.Lock()
		defer app.hub.mu.Unlock()
		cur := app.hub.waiting[c.Nonce]
		return cur != nil && !cur.ended
	})
	app.sweepWorkerStarts(context.Background())
	out := <-got
	if st, _ := out["start"].(map[string]any); st == nil || st["start_id"] != req.StartID {
		t.Fatalf("after resuming: %v", out)
	}
}

// flakyFailStarts refuses FailStart fails times first, as a database
// that is briefly unreachable does.
type flakyFailStarts struct {
	*stateLaunchers
	mu    sync.Mutex
	fails int
	tries int
}

func (f *flakyFailStarts) FailStart(ctx context.Context, repo, startID, detail string, now time.Time) (bool, error) {
	f.mu.Lock()
	f.tries++
	failing := f.tries <= f.fails
	f.mu.Unlock()
	if failing {
		return false, errors.New("database unreachable")
	}
	return f.stateLaunchers.FailStart(ctx, repo, startID, detail, now)
}

// A start confirmed after everything was paused gets no start key and
// fails, freeing its place in the day's budget, even when the database
// refuses the first tries; the worker isn't held back for it.
func TestPauseRefusesAck(t *testing.T) {
	t.Parallel()

	var flaky *flakyFailStarts
	app, srv, db := workHubServerWith(t, func(db *stateLaunchers) LauncherStore {
		flaky = &flakyFailStarts{stateLaunchers: db, fails: failStartTries - 1}
		return flaky
	})
	wtok, wc := worker(t, app, "builder")
	kind := workerKind{app}
	req := record(t, db, "s-0000ac01", "builder", time.Now())
	app.WaitLength = 5 * time.Second
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", wtok)
	waitUntil(t, "the worker to be available", func() bool { return kind.Available("acme/app", "builder", "standard") })
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	done := make(chan launcher.Outcome, 1)
	go func() {
		out, _ := kind.Start(ctx, launcher.Launcher{Tier: "standard"}, "", req)
		done <- out
	}()
	if offer, _ := (<-got)["start"].(map[string]any); offer == nil || offer["start_id"] != req.StartID {
		t.Fatalf("no offer: %v", offer)
	}
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	app.hub.mu.Lock()
	app.hub.missed(wc.Nonce, app.Now()) // an earlier offer it didn't confirm
	app.hub.mu.Unlock()
	code, ack := post(t, srv.URL+"/api/v1/work/ack", wtok, `{"start_id":"`+req.StartID+`"}`)
	if code != http.StatusConflict || ack["token"] != nil || !strings.Contains(fmt.Sprint(ack), "Everything is paused in acme/app by octo") {
		t.Fatalf("ack while paused: %d %v", code, ack)
	}
	st := db.start(req.StartID)
	if st.Offer != launcher.OfferFailed {
		t.Fatalf("state after the refused ack: %+v", st)
	}
	flaky.mu.Lock()
	tries := flaky.tries
	flaky.mu.Unlock()
	if tries != failStartTries {
		t.Errorf("FailStart tried %d times, want %d", tries, failStartTries)
	}
	if n := dispatch.StartsUsed([]launcher.Start{st}, func(string) bool { return true }); n != 0 {
		t.Errorf("the refused start counts %d in the budget, want 0", n)
	}
	app.hub.mu.Lock()
	_, held := app.hub.noAck[wc.Nonce]
	app.hub.mu.Unlock()
	if held {
		t.Error("the worker is still held back: it confirmed, so it isn't its fault")
	}
	cancel()
	if out := <-done; out.Result == launcher.ResultSent {
		t.Fatalf("outcome %+v, want not sent", out)
	}
}

// The dispatcher's hold says which pause is on.
func TestStartsPausedWhy(t *testing.T) {
	t.Parallel()

	app, _, _ := launcherServer(t)
	if why := app.StartsPausedWhy("acme/app"); why != "" {
		t.Fatalf("not paused: %q", why)
	}
	if _, _, err := app.Settings.Update("acme/app", func(st *settings.Settings) { st.StartsPaused = true }); err != nil {
		t.Fatal(err)
	}
	if why := app.StartsPausedWhy("acme/app"); why != "Starting agents is paused for acme/app." {
		t.Fatalf("starts paused: %q", why)
	}
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	if why := app.StartsPausedWhy("acme/app"); !strings.HasPrefix(why, "Everything is paused in acme/app by octo") {
		t.Fatalf("everything paused: %q", why)
	}
}

// Test while everything is paused starts nothing and says which pause is
// on and how it ends.
func TestPauseRefusesTest(t *testing.T) {
	t.Parallel()

	app, u, db := launcherServer(t)
	db.saved["l-1"] = sealedLauncher(t, app, "l-1", "acme/app")
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	code, body := call(t, "POST", u+"/l-1/test", sharedToken, `{"repo":"acme/app"}`)
	if code != http.StatusConflict || !strings.Contains(body, "Everything is paused in acme/app by octo") ||
		!strings.Contains(body, "So Test started nothing") || !strings.Contains(body, "Resume on the repository's Today page") {
		t.Fatalf("test while paused: %d %s", code, body)
	}
	k, _ := app.Launch.Kinds.KindFor("pasted")
	if calls := k.(*launcher.Fake).Calls(); len(calls) != 0 {
		t.Fatalf("%d starts while paused, want 0", len(calls))
	}
}
