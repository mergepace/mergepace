package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
)

// Starts survive a restart: one answered before it is taken back and goes
// to a worker waiting on the new server; one offered goes as soon as a
// worker waits; one no worker takes stays offered.
func TestStartsSurviveRestart(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	app.WaitLength = 20 * time.Second
	c := newClock(time.Now()).set(app)
	ctx := context.Background()
	record(t, db, "s-1", "builder", c.now())
	db.OfferStart(ctx, "acme/app", "s-1", "standard", c.now())
	db.AnswerStart(ctx, "acme/app", "s-1", "old-key", c.now())
	record(t, db, "s-2", "builder", c.now())
	db.OfferStart(ctx, "acme/app", "s-2", "standard", c.now())
	record(t, db, "s-3", "reviewer", c.now())
	db.OfferStart(ctx, "acme/app", "s-3", "standard", c.now())
	// The restart: the new server has no waits and remembers nothing.
	c.add(ackWithin + time.Second)
	tok, _ := worker(t, app, "builder")
	got := waitFor(srv.URL+"/api/v1/work/wait", tok)
	waiting(app, 1)
	app.sweepWorkerStarts(ctx)
	o := (<-got)["start"].(map[string]any)
	id := o["start_id"].(string)
	if id != "s-1" && id != "s-2" {
		t.Fatalf("offer after the restart: %v", o)
	}
	if st, ack := post(t, srv.URL+"/api/v1/work/ack", tok, `{"start_id":"`+id+`"}`); st != http.StatusOK || ack["start_id"] != id {
		t.Fatalf("ack after the restart: %d %v", st, ack)
	}
	if st := db.start("s-1"); st.Offer != launcher.OfferSent && st.Offer != launcher.OfferOffered {
		t.Fatalf("s-1 after the restart: %+v", st)
	}
	// No reviewer waits: s-3 stays offered, however long (design steps 4
	// and 5 fail a start only after launcher.MaxOffers unconfirmed answers).
	c.add(time.Hour)
	app.sweepWorkerStarts(ctx)
	if st := db.start("s-3"); st.Offer != launcher.OfferOffered || st.Result != launcher.ResultPending {
		t.Fatalf("s-3 with no reviewer waiting: %+v", st)
	}
}

// Three confirmed starts of one worker key that never call in: that key's
// waits are answered with the problem until one of them calls in; other
// keys, and the worker launcher, are untouched.
func TestSilentWorkerIsHeld(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	c := newClock(time.Now()).set(app)
	ctx := context.Background()
	tok, w := worker(t, app, "builder")
	other, _ := worker(t, app, "builder")
	for i, id := range []string{"s-1", "s-2", "s-3"} {
		at := c.now().Add(-time.Hour + time.Duration(i)*time.Minute)
		record(t, db, id, "builder", at)
		db.OfferStart(ctx, "acme/app", id, "standard", at)
		db.AnswerStart(ctx, "acme/app", id, w.Nonce, at)
		db.AckStart(ctx, id, w.Nonce, "", "", at)
		app.hub.mu.Lock()
		app.hub.init()
		app.hub.ackedBy.Put(ackKey("acme/app", id), ackedKey{repo: "acme/app", nonce: w.Nonce})
		app.hub.mu.Unlock()
	}
	app.sweepWorkerStarts(ctx) // the first sweep reads the holds
	st, out := getJSON(t, srv.URL+"/api/v1/work/wait", tok)
	if st != http.StatusOK || !strings.Contains(fmt.Sprint(out["problem"]), "isn't calling Mergepace") {
		t.Fatalf("held: %d %v", st, out)
	}
	// Still held after an hour (until a run calls in), and after a restart.
	c.add(2 * time.Hour)
	app.readHeld(ctx, db, c.now())
	if _, out := getJSON(t, srv.URL+"/api/v1/work/wait", tok); out["problem"] == nil {
		t.Fatalf("hold ended by itself: %v", out)
	}
	if st, out := getJSON(t, srv.URL+"/api/v1/work/wait", other); st != http.StatusOK || out["problem"] != nil {
		t.Fatalf("another key held: %d %v", st, out)
	}
	for _, l := range db.saved {
		if l.Broken != "" {
			t.Fatalf("worker launcher marked broken: %+v", l)
		}
	}
	// A run of another repository with the same start ID calls in: the
	// hold stays.
	app.hub.calledIn("acme/other", "s-2")
	if _, out := getJSON(t, srv.URL+"/api/v1/work/wait", tok); out["problem"] == nil {
		t.Fatalf("another repository's start lifted the hold: %v", out)
	}
	// One of them calls in, late (the repository in any case): the hold
	// ends at once, and stays ended.
	db.MarkCalledInBy(ctx, "acme/app", "s-2", c.now(), "", 0)
	app.hub.calledIn("Acme/App", "s-2")
	if st, out := getJSON(t, srv.URL+"/api/v1/work/wait", tok); st != http.StatusOK || out["problem"] != nil {
		t.Fatalf("held after a call-in: %d %v", st, out)
	}
	app.readHeld(ctx, db, c.now())
	if _, out := getJSON(t, srv.URL+"/api/v1/work/wait", tok); out["problem"] != nil {
		t.Fatalf("held again after a call-in: %v", out)
	}
}

// Making the start key fails after the ack: the start fails (its budget
// freed), and nothing is left answered.
func TestAckWithoutKeyFails(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	app.WaitLength = 5 * time.Second
	ctx := context.Background()
	tok, w := worker(t, app, "builder")
	record(t, db, "s-5", "builder", app.Now())
	db.OfferStart(ctx, "acme/app", "s-5", "standard", app.Now())
	db.AnswerStart(ctx, "acme/app", "s-5", w.Nonce, app.Now())
	// Its worker key can't make start keys on acme/app any more.
	db.each("", "s-5", func(s *launcher.Start) { s.Repo = "acme/gone" })
	if st, _ := post(t, srv.URL+"/api/v1/work/ack", tok, `{"start_id":"s-5"}`); st != http.StatusServiceUnavailable {
		t.Fatalf("ack with no key: %d", st)
	}
	if st := db.start("s-5"); st.Offer != launcher.OfferFailed || st.Result != launcher.ResultFailed {
		t.Fatalf("after the failed key: %+v", st)
	}
}

// Shutting down answers open waits 503 with a short Retry-After; at most
// waitersPerRepo waits per repository (429).
func TestWaitShutdownAndPerRepoLimit(t *testing.T) {
	t.Parallel()

	app, srv, _ := workHubServer(t)
	app.WaitLength = 20 * time.Second
	now := time.Now()
	tok, w, _ := app.Tokens.MakeWorker([]string{"acme/app"}, "builder", "", 0, now)
	app.Issued.Add(w, now)
	// The repository already has waitersPerRepo waits.
	app.hub.mu.Lock()
	app.hub.init()
	for i := range waitersPerRepo {
		app.hub.add(&waiter{key: agenttoken.Claims{Nonce: fmt.Sprint("k", i)}, repos: map[string]bool{"acme/app": true}, got: make(chan *offer, 1)})
	}
	app.hub.mu.Unlock()
	if st, _ := getJSON(t, srv.URL+"/api/v1/work/wait", tok); st != http.StatusTooManyRequests {
		t.Fatalf("over the per-repository limit: %d", st)
	}
	app.hub.mu.Lock()
	for _, w := range app.hub.waiting {
		app.hub.remove(w)
	}
	app.hub.mu.Unlock()
	code := make(chan int, 1)
	go func() {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/work/wait", nil)
		req.Header.Set("Authorization", "Bearer "+tok)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			code <- 0
			return
		}
		resp.Body.Close()
		code <- resp.StatusCode
	}()
	waitUntil(t, "a worker to be waiting", func() bool {
		return app.WorkerKind().(launcher.Availability).Available("acme/app", "builder", "standard")
	})
	app.StopWaits()
	select {
	case c := <-code:
		if c != http.StatusServiceUnavailable {
			t.Fatalf("open wait at shutdown: %d", c)
		}
	case <-time.After(time.Minute):
		t.Fatal("the open wait wasn't answered at shutdown")
	}
	if st, _ := getJSON(t, srv.URL+"/api/v1/work/wait", tok); st != http.StatusServiceUnavailable {
		t.Fatalf("new wait after shutdown: %d", st)
	}
}

// A worker launcher someone paused stays paused when a worker waits after
// a restart; ?repo= limits a wait to one of the key's repositories.
func TestWaitKeepsPausedRowsAndRepo(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	now := time.Now()
	tok, w, _ := app.Tokens.MakeWorker([]string{"acme/app", "acme/web"}, "builder", "", 0, now)
	app.Issued.Add(w, now)
	id := workerRowID("acme/app", "builder", "standard")
	l := launcher.Launcher{ID: id, Repo: "acme/app", Kind: launcher.KindWorker, Role: "builder", Tier: "standard", Paused: true, Created: now}
	l.Sealed = app.Launch.Sealer.Seal(id, "x")
	db.saved[id] = l
	if st, _ := getJSON(t, srv.URL+"/api/v1/work/wait?repo=acme/app", tok); st != http.StatusOK {
		t.Fatalf("wait: %d", st)
	}
	if !db.saved[id].Paused {
		t.Fatal("a wait un-paused a paused worker launcher")
	}
	if _, ok := db.saved[workerRowID("acme/web", "builder", "standard")]; ok {
		t.Fatal("a wait limited to acme/app made acme/web's row")
	}
	if st, _ := getJSON(t, srv.URL+"/api/v1/work/wait?repo=acme/other", tok); st != http.StatusNotFound {
		t.Fatalf("repository outside the key: %d", st)
	}
}

// #630: an answer that lands on a wait that already ended uses up an offer
// but isn't the worker's fault: no skip for its key.
func TestAnswerToEndedWaitIsNotMissed(t *testing.T) {
	t.Parallel()

	app, _, db := workHubServer(t)
	c := newClock(time.Now()).set(app)
	req := record(t, db, "s-0000e0d1", "builder", c.now())
	w := &waiter{key: agenttoken.Claims{Nonce: "k-ended", Role: "builder"}, tiers: map[string]bool{"standard": true},
		repos: map[string]bool{"acme/app": true}, got: make(chan *offer, 1)}
	app.hub.mu.Lock()
	app.hub.init()
	app.hub.add(w)
	app.hub.mu.Unlock()
	db.onAnswer = func() { // the wait ends while the answer is recorded
		app.hub.mu.Lock()
		w.ended = true
		app.hub.mu.Unlock()
	}
	if ok, _ := db.OfferStart(context.Background(), req.Repo, req.StartID, "standard", c.now()); !ok {
		t.Fatal("not offered")
	}
	st := db.start(req.StartID)
	if !app.offerStart(context.Background(), db, st) {
		t.Fatal("the answer wasn't recorded")
	}
	db.onAnswer = nil
	c.add(ackWithin + time.Second)
	app.sweepWorkerStarts(context.Background())
	app.hub.mu.Lock()
	skipped := app.hub.skipped("k-ended", app.Now())
	app.hub.mu.Unlock()
	if skipped {
		t.Fatal("a worker whose wait ended is skipped as if it hadn't confirmed")
	}
	if got := db.start(req.StartID); got.Offer != launcher.OfferOffered {
		t.Fatalf("not offered again: %+v", got)
	}
}

// #630: while an answer is recorded the wait is out of the waiting list,
// but a second wait with the same key is still refused.
func TestSecondWaitDuringAnswerIsRefused(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	app.WaitLength = 5 * time.Second
	tok, _ := worker(t, app, "builder")
	first := waitFor(srv.URL+"/api/v1/work/wait", tok)
	waiting(app, 1)
	req := record(t, db, "s-0000d0d0", "builder", time.Now())
	if ok, _ := db.OfferStart(context.Background(), req.Repo, req.StartID, "standard", time.Now()); !ok {
		t.Fatal("not offered")
	}
	status := make(chan int, 1)
	db.onAnswer = func() {
		code, _ := getJSON(t, srv.URL+"/api/v1/work/wait", tok)
		status <- code
	}
	if !app.offerStart(context.Background(), db, db.start(req.StartID)) {
		t.Fatal("the answer wasn't recorded")
	}
	if code := <-status; code != http.StatusConflict {
		t.Fatalf("second wait with the same key during an answer: %d", code)
	}
	<-first
}
