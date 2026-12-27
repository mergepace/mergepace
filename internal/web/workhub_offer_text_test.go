package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// #1067: a review start's offer says which tasks its pull request closes
// (here it isn't said: the pull request isn't in the open list, #1073), so a worker whose builder took
// one can leave it unconfirmed; a builder start's offer doesn't. A wait's
// ?agents= is kept for the key, and the confirmed start's outcome says who
// its agents run as ("separate" only when said exactly).
func TestOfferSaysTasksAndAgents(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	app.WaitLength = 5 * time.Second
	now := time.Now()
	kind := workerKind{app}
	rtok, rc := worker(t, app, "reviewer")
	if err := db.AddStart(context.Background(), launcher.Start{ID: "s-0000abd1", Repo: "acme/app", LauncherID: "w-1", Role: launcher.RoleReviewer, Rule: "review", PR: 5, Reason: "#5 waits for a review", At: now, Result: launcher.ResultPending}); err != nil {
		t.Fatal(err)
	}
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard&agents=separate", rtok)
	waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "reviewer", "standard") })
	go kind.Start(context.Background(), launcher.Launcher{Tier: "standard"}, "", launcher.Request{Repo: "acme/app", Role: launcher.RoleReviewer, StartID: "s-0000abd1", Reason: "#5 waits for a review", Tier: "standard", PR: 5})
	offer := (<-got)["start"].(map[string]any)
	if _, ok := offer["pr_tasks"]; offer["pr"] != float64(5) || ok {
		t.Fatalf("review offer: %v", offer)
	}
	if d := ackDetail(rc.Nonce, app); !strings.Contains(d, "separate users") {
		t.Fatalf("detail for a separate worker: %q", d)
	}

	btok, bc := worker(t, app, "builder")
	req := record(t, db, "s-0000abd2", "builder", now)
	got = waitFor(srv.URL+"/api/v1/work/wait?tiers=standard&agents=SEPARATE", btok)
	waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "builder", "standard") })
	go kind.Start(context.Background(), launcher.Launcher{Tier: "standard"}, "", req)
	offer = (<-got)["start"].(map[string]any)
	if _, ok := offer["pr_tasks"]; ok {
		t.Fatalf("builder offer: %v", offer)
	}
	if d := ackDetail(bc.Nonce, app); !strings.Contains(d, "worker's own user") {
		t.Fatalf("detail for a worker that didn't say exactly separate: %q", d)
	}
	other, oc := worker(t, app, "builder")
	app.WaitLength = 50 * time.Millisecond
	if st, _ := getJSON(t, srv.URL+"/api/v1/work/wait", other); st != http.StatusOK {
		t.Fatal(st)
	}
	if d := ackDetail(oc.Nonce, app); strings.Contains(d, "agents") {
		t.Fatalf("detail for a worker that doesn't say: %q", d)
	}
}

// failStart stops trying again once the server shuts down, instead of
// waiting out its retries.
func TestFailStartStopsOnShutdown(t *testing.T) {
	t.Parallel()

	var flaky *flakyFailStarts
	app, _, db := workHubServerWith(t, func(db *stateLaunchers) LauncherStore {
		flaky = &flakyFailStarts{stateLaunchers: db, fails: failStartTries}
		return flaky
	})
	record(t, db, "s-0000ff01", "builder", time.Now())
	app.StopWaits()
	app.failStart(context.Background(), flaky, launcher.Start{ID: "s-0000ff01", Repo: "acme/app"}, "nothing ran", time.Now())
	flaky.mu.Lock()
	tries := flaky.tries
	flaky.mu.Unlock()
	if tries != 1 {
		t.Errorf("FailStart tried %d times after shutdown, want 1", tries)
	}
}

// #1098: the offer and the ack carry a start's task only when it is a ref
// (linear:ENG-4 is one, as in start_info); free text never.
func TestAckShowsOnlyTaskRefs(t *testing.T) {
	t.Parallel()

	for task, want := range map[string]string{"linear:ENG-4": "linear:ENG-4", "#12": "#12", "Fix the login page": ""} {
		app, srv, db := workHubServer(t)
		wtok, _ := worker(t, app, "builder")
		kind := workerKind{app}
		if err := db.AddStart(context.Background(), launcher.Start{ID: "s-0000ab01", Repo: "acme/app", LauncherID: "w-1", Role: launcher.RoleBuilder,
			Rule: "new_work", Reason: "1 free task", Task: task, At: time.Now(), Result: launcher.ResultPending}); err != nil {
			t.Fatal(err)
		}
		req := launcher.Request{Repo: "acme/app", Role: launcher.RoleBuilder, StartID: "s-0000ab01", Reason: "1 free task", Task: task, Tier: "standard"}
		app.WaitLength = 5 * time.Second
		got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", wtok)
		waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "builder", "standard") })
		done := make(chan launcher.Outcome, 1)
		go func() {
			out, _ := kind.Start(context.Background(), launcher.Launcher{Tier: "standard"}, "", req)
			done <- out
		}()
		offer, _ := (<-got)["start"].(map[string]any)
		if offer == nil || offer["task"] != map[bool]any{true: want, false: nil}[want != ""] {
			t.Fatalf("%q: offer %v", task, offer)
		}
		st, ack := post(t, srv.URL+"/api/v1/work/ack", wtok, `{"start_id":"s-0000ab01"}`)
		if st != http.StatusOK || ack["task"] != want {
			t.Fatalf("%q: ack %d %v", task, st, ack)
		}
		<-done
	}
}

// reofferStarts is stateLaunchers with ReofferStart, as the store has it
// (internal/store/workerstarts.go).
type reofferStarts struct {
	*stateLaunchers
	failed int // FailStart calls
}

func (f *reofferStarts) ReofferStart(_ context.Context, repo, startID, holder string, now time.Time) (ok bool, _ error) {
	f.each(repo, startID, func(s *launcher.Start) {
		if s.Holder == holder && holder != "" && s.CalledIn.IsZero() && (s.Offer == launcher.OfferAnswered || s.Offer == launcher.OfferSent) {
			s.Offer, s.Result, s.Holder, s.OfferAt, ok = launcher.OfferOffered, launcher.ResultPending, "", now, true
			s.Offers = max(s.Offers-1, 0)
		}
	})
	return ok, nil
}

func (f *reofferStarts) FailStart(ctx context.Context, repo, startID, detail string, now time.Time) (bool, error) {
	f.mu.Lock()
	f.failed++
	f.mu.Unlock()
	return f.stateLaunchers.FailStart(ctx, repo, startID, detail, now)
}

// #1098: a start confirmed after everything was paused gets no start key
// and goes back to offered (its holder cleared, this offer not counted,
// its outcome pending) rather than failing, so it is offered again once
// resumed; the worker isn't held back for it.
func TestPausedAckOffersTheStartAgain(t *testing.T) {
	t.Parallel()

	var ro *reofferStarts
	app, srv, db := workHubServerWith(t, func(db *stateLaunchers) LauncherStore {
		ro = &reofferStarts{stateLaunchers: db}
		return ro
	})
	wtok, wc := worker(t, app, "builder")
	kind := workerKind{app}
	req := record(t, db, "s-0000ac02", "builder", time.Now())
	app.WaitLength = 5 * time.Second
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", wtok)
	waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "builder", "standard") })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan launcher.Outcome, 1)
	go func() {
		out, _ := kind.Start(ctx, launcher.Launcher{Tier: "standard"}, "", req)
		done <- out
	}()
	if offer, _ := (<-got)["start"].(map[string]any); offer == nil || offer["start_id"] != req.StartID {
		t.Fatalf("no offer: %v", offer)
	}
	if st := db.start(req.StartID); st.Offer != launcher.OfferAnswered || st.Offers != 1 {
		t.Fatalf("before the ack: %+v", st)
	}
	if _, err := app.setPause("acme/app", "octo", time.Time{}, mayPause); err != nil {
		t.Fatal(err)
	}
	code, ack := post(t, srv.URL+"/api/v1/work/ack", wtok, `{"start_id":"`+req.StartID+`"}`)
	if code != http.StatusConflict || ack["token"] != nil || !strings.Contains(fmt.Sprint(ack), "Everything is paused in acme/app by octo") {
		t.Fatalf("ack while paused: %d %v", code, ack)
	}
	st := db.start(req.StartID)
	if st.Offer != launcher.OfferOffered || st.Holder != "" || st.Offers != 0 || st.Result != launcher.ResultPending {
		t.Fatalf("after the refused ack: %+v", st)
	}
	ro.mu.Lock()
	failed := ro.failed
	ro.mu.Unlock()
	if failed != 0 {
		t.Fatalf("FailStart called %d times: the start should be offered again, not failed", failed)
	}
	app.hub.mu.Lock()
	_, held := app.hub.noAck[wc.Nonce]
	app.hub.mu.Unlock()
	if held {
		t.Error("the worker is held back: it confirmed, so it isn't its fault")
	}
	cancel()
	<-done
}
