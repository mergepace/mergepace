package web

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #469/#470: a waiting worker gets the start, acknowledges it and gets the
// start key; the launcher row is made; the start counts as sent.
func TestWaitOfferAck(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	now := time.Now()
	wtok, _ := worker(t, app, "builder")
	kind := workerKind{app}
	if kind.Available("acme/app", "builder", "standard") {
		t.Fatal("available with nobody waiting")
	}
	// A wait with nothing to do ends with no start.
	if st, out := getJSON(t, srv.URL+"/api/v1/work/wait?tiers=standard,strong", wtok); st != http.StatusOK || out["start"] != nil {
		t.Fatalf("empty wait: %d %v", st, out)
	}
	// The worker launcher rows were made, one per tier served.
	rows := 0
	for _, l := range db.saved {
		if l.Kind == launcher.KindWorker && l.Role == "builder" {
			rows++
		}
	}
	if rows != 2 {
		t.Fatalf("%d worker launcher rows, want 2", rows)
	}
	// Nobody waiting: failed at once, nothing offered.
	req := record(t, db, "s-0000abcd", "builder", now)
	if out, _ := kind.Start(context.Background(), launcher.Launcher{Tier: "standard"}, "", req); out.Result != launcher.ResultFailed {
		t.Fatalf("nobody waiting: %+v", out)
	}
	req = record(t, db, "s-0000abce", "builder", now)
	app.WaitLength = 5 * time.Second
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", wtok)
	waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "builder", "standard") })
	// A second wait with the same key: 409.
	if st, _ := getJSON(t, srv.URL+"/api/v1/work/wait", wtok); st != http.StatusConflict {
		t.Fatalf("second wait: %d", st)
	}
	done := make(chan launcher.Outcome, 1)
	go func() {
		out, _ := kind.Start(context.Background(), launcher.Launcher{Tier: "standard"}, "", req)
		done <- out
	}()
	offer := (<-got)["start"].(map[string]any)
	if offer["start_id"] != "s-0000abce" || offer["tier"] != "standard" {
		t.Fatalf("offer %v", offer)
	}
	if st := db.start("s-0000abce"); st.Offer != launcher.OfferAnswered {
		t.Fatalf("state before the ack: %+v", st)
	}
	// Another worker key can't take it.
	other, _ := worker(t, app, "builder")
	if st, _ := post(t, srv.URL+"/api/v1/work/ack", other, `{"start_id":"s-0000abce"}`); st != http.StatusConflict {
		t.Fatalf("someone else's ack: %d", st)
	}
	st, ack := post(t, srv.URL+"/api/v1/work/ack", wtok, `{"start_id":"s-0000abce"}`)
	if st != http.StatusOK || !strings.HasPrefix(ack["token"].(string), agenttoken.Prefix) || ack["reason"] != "2 free tasks" ||
		ack["rule"] != "new_work" {
		t.Fatalf("ack: %d %v", st, ack)
	}
	if out := <-done; out.Result != launcher.ResultSent {
		t.Fatalf("outcome %+v", out)
	}
	if st := db.start("s-0000abce"); st.Offer != launcher.OfferSent || st.Result != launcher.ResultSent {
		t.Fatalf("state after the ack: %+v", st)
	}
	// Once only.
	if st, _ := post(t, srv.URL+"/api/v1/work/ack", wtok, `{"start_id":"s-0000abce"}`); st != http.StatusConflict {
		t.Fatalf("second ack: %d", st)
	}
	// The start key works, and counts as a call-in.
	if st, _ := post(t, srv.URL+"/api/v1/status", ack["token"].(string), `{"repo":"acme/app"}`); st == http.StatusUnauthorized {
		t.Fatal("start key refused")
	}
}

// The answer is lost (the worker's connection died): Start answers
// pending; the sweep takes the answer back after ackWithin and offers the
// same start ID to the next waiting worker; the first worker's late ack
// gets 409. After a second unconfirmed answer the start fails, which frees
// its place in the budget.
func TestLostAnswerGoesToTheNextThenFails(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	app.WaitLength = 20 * time.Second
	c := newClock(time.Now()).set(app)
	kind := workerKind{app}
	tok1, k1 := worker(t, app, "reviewer")
	tok2, _ := worker(t, app, "reviewer")
	tok3, _ := worker(t, app, "reviewer")
	first := waitFor(srv.URL+"/api/v1/work/wait", tok1)
	waiting(app, 1)
	req := record(t, db, "s-0000beef", "reviewer", c.now())
	var o map[string]any
	out := startLeftPending(kind, launcher.Launcher{}, req, func() { o = (<-first)["start"].(map[string]any) })
	if out.Result != launcher.ResultPending {
		t.Fatalf("no ack yet: %+v", out)
	}
	if o["start_id"] != "s-0000beef" {
		t.Fatalf("first offer %v", o)
	}
	// The dispatcher's pending outcome changes nothing.
	db.SetStartOutcome(context.Background(), "acme/app", "s-0000beef", launcher.ResultPending, "", "")
	// Within ackWithin the sweep leaves it answered.
	second := waitFor(srv.URL+"/api/v1/work/wait", tok2)
	waiting(app, 1)
	app.sweepWorkerStarts(context.Background())
	if st := db.start("s-0000beef"); st.Offer != launcher.OfferAnswered || st.Holder != k1.Nonce {
		t.Fatalf("taken back too soon: %+v", st)
	}
	c.add(ackWithin + time.Second)
	app.sweepWorkerStarts(context.Background())
	o = (<-second)["start"].(map[string]any)
	if o["start_id"] != "s-0000beef" {
		t.Fatalf("second offer %v", o)
	}
	if st, _ := post(t, srv.URL+"/api/v1/work/ack", tok1, `{"start_id":"s-0000beef"}`); st != http.StatusConflict {
		t.Fatalf("late ack after the re-offer: %d", st)
	}
	// The first worker gets no offers for a while.
	app.hub.mu.Lock()
	skipped := app.hub.skipped(k1.Nonce, app.Now())
	app.hub.mu.Unlock()
	if !skipped {
		t.Fatal("a worker that never confirmed still gets offers")
	}
	// The second never confirms either: failed, not offered a third time.
	third := waitFor(srv.URL+"/api/v1/work/wait", tok3)
	waiting(app, 1)
	c.add(ackWithin + time.Second)
	app.sweepWorkerStarts(context.Background())
	st := db.start("s-0000beef")
	if st.Offer != launcher.OfferFailed || st.Result != launcher.ResultFailed {
		t.Fatalf("after two unconfirmed answers: %+v", st)
	}
	if n := dispatch.StartsUsed([]launcher.Start{st}, func(string) bool { return true }); n != 0 {
		t.Fatalf("a failed worker start uses %d of the budget", n)
	}
	app.StopWaits()
	if o := <-third; o["start"] != nil {
		t.Fatalf("offered a third time: %v", o)
	}
}
