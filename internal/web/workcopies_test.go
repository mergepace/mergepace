package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/store"
)

// fakeCopies is the database's worker_waits table and work_offer channel
// for tests (store.DB does the same in SQL): one row per wait and
// repository, and when each copy was last seen (worker_copies);
// NotifyOffer reaches every server copy, as LISTEN does, with the start's
// launcher's repository ID (its lower-case name without one).
type fakeCopies struct {
	mu        sync.Mutex
	rows      map[string]fakeWaitRow // nonce|repo
	seen      map[string]time.Time   // copy → last SeeCopy
	servers   []*Server
	launchers *stateLaunchers // the launcher rows NotifyOffer reads the ID from
	notified  []string        // the payloads sent
	joinErr   error           // JoinWait stores the rows, then fails with it (a time-out after the commit)
	seeHold   chan struct{}   // when set, SeeCopy waits for it to close
	seeCalls  int             // SeeCopy calls so far
	endCalls  int             // EndWait calls so far
	joinHook  func()          // when set, JoinWait calls it first (f.mu not held)
}

type fakeWaitRow struct {
	store.Wait
	repo string
	open bool
}

func (f *fakeCopies) SeeCopy(_ context.Context, copy string, now time.Time) error {
	f.mu.Lock()
	f.seeCalls++
	hold := f.seeHold
	f.mu.Unlock()
	if hold != nil {
		<-hold
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.seen == nil {
		f.seen = map[string]time.Time{}
	}
	if now.After(f.seen[copy]) {
		f.seen[copy] = now
	}
	return nil
}

// alive reports whether copy was seen within store.CopySeenWithin of now
// (f.mu held).
func (f *fakeCopies) alive(copy string, now time.Time) bool {
	return f.seen[copy].After(now.Add(-store.CopySeenWithin))
}

func (f *fakeCopies) JoinWait(_ context.Context, w store.Wait, perRepo int, now time.Time) (bool, store.Full, error) {
	f.mu.Lock()
	hook := f.joinHook
	f.mu.Unlock()
	if hook != nil {
		hook()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.rows == nil {
		f.rows = map[string]fakeWaitRow{}
	}
	for _, r := range f.rows {
		if r.Nonce == w.Nonce && r.Copy != w.Copy && r.open && r.Until.After(now) && f.alive(r.Copy, now) {
			return true, store.Full{}, nil
		}
	}
	for k, r := range f.rows {
		if r.Nonce == w.Nonce {
			delete(f.rows, k)
		}
	}
	for _, repo := range w.Repos {
		f.rows[w.Nonce+"|"+repo] = fakeWaitRow{Wait: w, repo: repo, open: true}
	}
	if f.joinErr != nil {
		return false, store.Full{}, f.joinErr
	}
	for _, repo := range w.Repos {
		n := 0
		for _, r := range f.rows {
			if r.repo == repo && r.Until.After(now) && (r.Copy == w.Copy || f.alive(r.Copy, now)) {
				n += r.Slots
			}
		}
		if n > perRepo {
			for _, repo := range w.Repos {
				delete(f.rows, w.Nonce+"|"+repo)
			}
			return false, store.Full{Repo: repo}, nil
		}
	}
	return false, store.Full{}, nil
}

func (f *fakeCopies) EndWait(_ context.Context, copy, nonce string, joined, until time.Time, slots int) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.endCalls++
	for k, r := range f.rows {
		if r.Nonce == nonce && r.Copy == copy && r.Wait.Until.Equal(joined) {
			if until.IsZero() {
				delete(f.rows, k)
			} else {
				r.open, r.Until, r.Slots = false, until, slots
				f.rows[k] = r
			}
		}
	}
	return nil
}

func (f *fakeCopies) DropCopyWaits(_ context.Context, copy string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, r := range f.rows {
		if r.Copy == copy {
			delete(f.rows, k)
		}
	}
	delete(f.seen, copy)
	return nil
}

func (f *fakeCopies) WaitsFor(_ context.Context, copy, repo, role, tier string, paused []string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, r := range f.rows {
		if r.repo == strings.ToLower(repo) && r.Copy != copy && r.Role == role && r.Ready && r.Slots > 0 && r.Until.After(now) && !slices.Contains(paused, r.Nonce) && f.alive(r.Copy, now) {
			for _, t := range r.Tiers {
				if t == tier {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

func (f *fakeCopies) ExpireWaits(_ context.Context, before time.Time) (int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := int64(0)
	for k, r := range f.rows {
		if r.Until.Before(before) {
			delete(f.rows, k)
			n++
		}
	}
	return n, nil
}

func (f *fakeCopies) NotifyOffer(_ context.Context, repo, launcherID string) error {
	payload := strings.ToLower(repo)
	if f.launchers != nil {
		f.launchers.mu.Lock()
		if l, ok := f.launchers.saved[launcherID]; ok && l.RepoID != "" {
			payload = l.RepoID
		}
		f.launchers.mu.Unlock()
	}
	f.mu.Lock()
	f.notified = append(f.notified, payload)
	servers := f.servers
	f.mu.Unlock()
	for _, s := range servers {
		go s.OfferNotified(payload)
	}
	return nil
}

func (f *fakeCopies) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.notified...)
}

func (f *fakeCopies) copyRows(copy string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.rows {
		if r.Copy == copy {
			n++
		}
	}
	return n
}

// skewClock is the real time moved by a skew a test changes while a
// server reads it: set its Now on the server before the server starts.
type skewClock struct{ skew atomic.Int64 }

func (c *skewClock) Now() time.Time       { return time.Now().Add(time.Duration(c.skew.Load())) }
func (c *skewClock) Skew(d time.Duration) { c.skew.Store(int64(d)) }

// twoCopies is two server copies sharing one database (the starts and the
// waits), each with its own address. listen false: they poll instead.
func twoCopies(t *testing.T, listen bool) (a, b *Server, urlA, urlB string, db *stateLaunchers, cw *fakeCopies) {
	t.Helper()
	return twoCopiesWith(t, listen, nil)
}

// twoCopiesWith is twoCopies with prep run on both servers before they
// share their waits.
func twoCopiesWith(t *testing.T, listen bool, prep func(a, b *Server)) (a, b *Server, urlA, urlB string, db *stateLaunchers, cw *fakeCopies) {
	t.Helper()
	a, srvA, db := workHubServer(t)
	b, launchersURL, _ := launcherServer(t)
	b.Launch.Store = db
	b.WaitLength = a.WaitLength
	if prep != nil {
		prep(a, b)
	}
	cw = &fakeCopies{servers: []*Server{a, b}, launchers: db}
	a.ShareWaits(cw, listen)
	b.ShareWaits(cw, listen)
	t.Cleanup(func() { a.StopWaits(); b.StopWaits() })
	return a, b, srvA.URL, strings.TrimSuffix(launchersURL, "/api/v1/launchers"), db, cw
}

// workerOn makes a builder worker key both copies know.
func workerOn(t *testing.T, a, b *Server) string {
	t.Helper()
	tok, c := worker(t, a, "builder")
	b.Issued.Add(c, b.Now())
	return tok
}

// #921: a waiting worker on copy A gets a start decided on copy B, and
// confirms it on B.
func TestCopiesStartReachesOtherCopy(t *testing.T) {
	t.Parallel()

	a, b, urlA, urlB, db, cw := twoCopies(t, true)
	a.WaitLength = 5 * time.Second
	tok := workerOn(t, a, b)
	kindB := workerKind{b}
	got := waitFor(urlA+"/api/v1/work/wait?tiers=standard", tok)
	waiting(a, 1)
	waitUntil(t, "a worker to be waiting", func() bool { return kindB.Available("acme/app", "builder", "standard") })
	req := record(t, db, "s-0000c001", "builder", time.Now())
	done := make(chan launcher.Outcome, 1)
	go func() {
		out, _ := kindB.Start(context.Background(), launcher.Launcher{ID: "w-1", Tier: "standard"}, "", req)
		done <- out
	}()
	var offer map[string]any
	select {
	case out := <-got:
		offer, _ = out["start"].(map[string]any)
	case <-time.After(time.Minute):
		t.Fatal("the wait on A never got the start decided on B")
	}
	if offer["start_id"] != "s-0000c001" {
		t.Fatalf("offer %v", offer)
	}
	if n := cw.sent(); len(n) != 1 || n[0] != "acme/app" {
		t.Fatalf("notified %v", n)
	}
	if st, _ := post(t, urlB+"/api/v1/work/ack", tok, `{"start_id":"s-0000c001"}`); st != http.StatusOK {
		t.Fatalf("ack on B: %d", st)
	}
	if out := <-done; out.Result != launcher.ResultSent {
		t.Fatalf("outcome %+v", out)
	}
	if st := db.start("s-0000c001"); st.Offer != launcher.OfferSent {
		t.Fatalf("state %+v", st)
	}
	// The wait ended: its rows went (no free slot left to linger).
	if n := cw.copyRows(a.hub.share.id); n != 0 {
		t.Fatalf("%d rows left on A", n)
	}
}

// #921: one open wait per key over every copy, and the slots per
// repository counted over every copy.
func TestCopiesLimitsAcrossCopies(t *testing.T) {
	t.Parallel()

	a, b, urlA, urlB, _, cw := twoCopies(t, true)
	a.WaitLength = 5 * time.Second
	tok := workerOn(t, a, b)
	got := waitFor(urlA+"/api/v1/work/wait", tok)
	waiting(a, 1)
	if st, _ := getJSON(t, urlB+"/api/v1/work/wait", tok); st != http.StatusServiceUnavailable {
		t.Fatalf("same key on B: %d", st)
	}
	// Copy B's 503 left A's record alone.
	if n := cw.copyRows(a.hub.share.id); n != 1 {
		t.Fatalf("A's rows: %d", n)
	}
	// Another copy holds 99 slots for acme/app: one more fits, two don't.
	cw.SeeCopy(context.Background(), "c-other", time.Now())
	cw.mu.Lock()
	cw.rows["x|acme/app"] = fakeWaitRow{Wait: store.Wait{Copy: "c-other", Nonce: "x", Slots: waitersPerRepo - 2, Until: time.Now().Add(time.Minute)}, repo: "acme/app", open: true}
	cw.mu.Unlock()
	other := workerOn(t, a, b)
	if st, out := getJSON(t, urlB+"/api/v1/work/wait?slots=2", other); st != http.StatusTooManyRequests || !strings.Contains(out["error"].(string), "acme/app") {
		t.Fatalf("over the repository's limit: %d %v", st, out)
	}
	if n := cw.copyRows(b.hub.share.id); n != 0 {
		t.Fatalf("a refused wait left %d rows", n)
	}
	b.WaitLength = 50 * time.Millisecond
	if st, _ := getJSON(t, urlB+"/api/v1/work/wait?slots=1", other); st != http.StatusOK {
		t.Fatalf("within the limit: %d", st)
	}
	// Shutting A down answers its wait 503 and removes its rows, so the
	// worker can wait on B at once.
	a.StopWaits()
	<-got
	if n := cw.copyRows(a.hub.share.id); n != 0 {
		t.Fatalf("A's rows after shutdown: %d", n)
	}
	if st, _ := getJSON(t, urlB+"/api/v1/work/wait", tok); st != http.StatusOK {
		t.Fatalf("the worker on B after A stopped: %d", st)
	}
}

// #921: a start answered to a wait on a copy that died (no confirmation)
// is taken back by the other copy's sweep after ackWithin and reaches a
// worker waiting there.
func TestCopiesDeadCopyReoffered(t *testing.T) {
	t.Parallel()

	// B's clock is set before B serves or sweeps anything: the test moves
	// it later while B's wait handler reads it (a swap of b.Now then would
	// be a data race).
	clockB := &skewClock{}
	a, b, urlA, urlB, db, _ := twoCopiesWith(t, true, func(_, b *Server) { b.Now = clockB.Now })
	a.WaitLength = 5 * time.Second
	b.WaitLength = 5 * time.Second
	first := workerOn(t, a, b)
	req := record(t, db, "s-0000dead", "builder", time.Now())
	got := waitFor(urlA+"/api/v1/work/wait", first)
	waiting(a, 1)
	// Answered on A; nobody confirms it (A died).
	if out := startLeftPending(workerKind{a}, launcher.Launcher{ID: "w-1", Tier: "standard"}, req, func() { <-got }); out.Result != launcher.ResultPending {
		t.Fatalf("start on A: %+v", out)
	}
	if st := db.start("s-0000dead"); st.Offer != launcher.OfferAnswered {
		t.Fatalf("state %+v", st)
	}
	second := workerOn(t, a, b)
	got = waitFor(urlB+"/api/v1/work/wait", second)
	waiting(b, 1)
	clockB.Skew(ackWithin + time.Second)
	b.sweepWorkerStarts(context.Background())
	select {
	case out := <-got:
		if o, _ := out["start"].(map[string]any); o["start_id"] != "s-0000dead" {
			t.Fatalf("offer %v", out)
		}
	case <-time.After(time.Minute):
		t.Fatal("the start never reached the worker on B")
	}
	if st, _ := post(t, urlB+"/api/v1/work/ack", second, `{"start_id":"s-0000dead"}`); st != http.StatusOK {
		t.Fatalf("ack: %d", st)
	}
}

// #921: without LISTEN, a copy reads the offered starts of the
// repositories its workers wait for every pollEvery.
//
// As in TestCopiesPollWhileListenerLost (#6176), the wait is far longer
// than the test needs, so it ends only when the poll delivers the offer;
// the minute only bounds a broken run.
func TestCopiesPollWithoutListen(t *testing.T) {
	t.Parallel()

	a, b, urlA, _, db, _ := twoCopies(t, false)
	a.WaitLength = time.Minute
	tok := workerOn(t, a, b)
	got := waitFor(urlA+"/api/v1/work/wait", tok)
	waiting(a, 1)
	// Offered on another copy that doesn't say so.
	record(t, db, "s-0000a011", "builder", time.Now())
	db.OfferStart(context.Background(), "acme/app", "s-0000a011", "standard", time.Now())
	select {
	case out := <-got:
		if o, _ := out["start"].(map[string]any); o["start_id"] != "s-0000a011" {
			t.Fatalf("never polled: the wait ended with %v", out)
		}
	case <-time.After(time.Minute + 10*time.Second):
		t.Fatal("never polled: the wait didn't end")
	}
}

// #921: after the listener (re)connects, the offered starts of every
// repository waited for here are read, in case a notification was missed.
func TestCopiesRescanOnListen(t *testing.T) {
	t.Parallel()

	a, b, urlA, _, db, _ := twoCopies(t, true)
	a.WaitLength = 5 * time.Second
	tok := workerOn(t, a, b)
	got := waitFor(urlA+"/api/v1/work/wait", tok)
	waiting(a, 1)
	record(t, db, "s-0000ec5c", "builder", time.Now())
	db.OfferStart(context.Background(), "acme/app", "s-0000ec5c", "standard", time.Now())
	a.OffersListening()
	select {
	case out := <-got:
		if o, _ := out["start"].(map[string]any); o["start_id"] != "s-0000ec5c" {
			t.Fatalf("offer %v", out)
		}
	case <-time.After(time.Minute):
		t.Fatal("no read after reconnecting")
	}
	// A notification for a repository nobody here waits for reads nothing.
	before := len(db.askedRepos)
	a.OfferNotified("acme/elsewhere")
	notDue(t, a, "acme/elsewhere") // no read is asked for; nothing to wait for
	if len(db.askedRepos) != before {
		t.Fatalf("read starts for a repository nobody waits for: %v", db.askedRepos[before:])
	}
}

// startOnB decides a start on b with launcher l (as the dispatcher does)
// and returns its outcome once it ends.
func startOnB(t *testing.T, b *Server, db *stateLaunchers, id string, l launcher.Launcher) chan launcher.Outcome {
	t.Helper()
	req := record(t, db, id, "builder", time.Now())
	done := make(chan launcher.Outcome, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		out, _ := (workerKind{b}).Start(ctx, l, "", req)
		done <- out
	}()
	return done
}

// gotStart waits for a wait's answer and checks it carries the start id,
// well before any sweep (none runs here: WorkerKind isn't called).
func gotStart(t *testing.T, got chan map[string]any, id string) {
	t.Helper()
	select {
	case out := <-got:
		if o, _ := out["start"].(map[string]any); o["start_id"] != id {
			t.Fatalf("offer %v", out)
		}
	case <-time.After(time.Minute):
		t.Fatal("the wait on A never got the start notified by B")
	}
}

// #921: in production the notification carries the repository's ID (the
// start's worker launcher always has one), not its name. A start decided
// on B reaches a wait on A at once through that ID: from the worker key's
// repository IDs, and from the worker launcher rows A made.
func TestCopiesNotifyByRepoID(t *testing.T) {
	t.Parallel()

	t.Run("key", func(t *testing.T) {
		a, b, urlA, urlB, db, cw := twoCopies(t, true)
		a.WaitLength = 5 * time.Second
		h := &repoIDHost{}
		h.set("acme/app", "4242")
		withRepoIDs(a, h)
		withRepoIDs(b, h)
		host := a.GitHub.Host()
		// A launcher with the ID, as ensureWorkerRows makes it; the key
		// says the same ID.
		l := launcher.Launcher{ID: "w-id", Repo: "acme/app", Host: host, RepoID: "4242", Kind: launcher.KindWorker, Role: "builder", Tier: "standard"}
		db.mu.Lock()
		db.saved[l.ID] = l
		db.mu.Unlock()
		now := time.Now()
		tok, c, err := a.Tokens.MakeWorkerFor([]agenttoken.Repo{{Name: "acme/app", Host: host, ID: "4242"}}, "builder", "", 0, now)
		if err != nil {
			t.Fatal(err)
		}
		a.Issued.Add(c, now)
		b.Issued.Add(c, now)
		got := waitFor(urlA+"/api/v1/work/wait?tiers=standard", tok)
		waiting(a, 1)
		a.hub.mu.Lock()
		mapped := slices.Contains(a.hub.share.reposFor("4242"), "acme/app")
		a.hub.mu.Unlock()
		if !mapped {
			t.Fatalf("A maps 4242 to %v", mapped)
		}
		waitUntil(t, "a worker to be waiting", func() bool { return (workerKind{b}).Available("acme/app", "builder", "standard") })
		done := startOnB(t, b, db, "s-00004242", l)
		gotStart(t, got, "s-00004242")
		if n := cw.sent(); len(n) != 1 || n[0] != "4242" {
			t.Fatalf("notified %v, want the repository's ID", n)
		}
		if st, _ := post(t, urlB+"/api/v1/work/ack", tok, `{"start_id":"s-00004242"}`); st != http.StatusOK {
			t.Fatalf("ack on B: %d", st)
		}
		if out := <-done; out.Result != launcher.ResultSent {
			t.Fatalf("outcome %+v", out)
		}
	})
	t.Run("launcher row", func(t *testing.T) {
		a, b, urlA, _, db, cw := twoCopies(t, true)
		a.WaitLength = 5 * time.Second
		h := &repoIDHost{}
		h.set("acme/app", "4243")
		// A key without repository IDs (its own check stays as it was):
		// only the worker launcher row A makes when it waits knows the ID.
		tok := workerOn(t, a, b)
		check := a.Issued.CurrentID
		withRepoIDs(a, h)
		a.Issued.CurrentID = check
		id := workerRowID("acme/app", "builder", "standard")
		got := waitFor(urlA+"/api/v1/work/wait?tiers=standard", tok)
		waiting(a, 1)
		var l launcher.Launcher
		waitUntil(t, "A to make a worker launcher with the repository's ID", func() bool {
			db.mu.Lock()
			defer db.mu.Unlock()
			l = db.saved[id]
			return l.RepoID != ""
		})
		waitUntil(t, "a worker to be waiting", func() bool { return (workerKind{b}).Available("acme/app", "builder", "standard") })
		startOnB(t, b, db, "s-00004243", l)
		gotStart(t, got, "s-00004243")
		if n := cw.sent(); len(n) != 1 || n[0] != "4243" {
			t.Fatalf("notified %v, want the repository's ID", n)
		}
		// An ID nobody here maps reads nothing.
		before := len(db.askedRepos)
		a.OfferNotified("9999")
		notDue(t, a, "9999")
		if len(db.askedRepos) != before {
			t.Fatalf("read starts for an unknown ID: %v", db.askedRepos[before:])
		}
	})
}

// waitOn is a wait of key at url answered at once: its status, its
// Retry-After and the WorkerKeyTwice events srv added for acme/app.
func waitOn(t *testing.T, srv *Server, url, key string) (status int, retry string, twice int) {
	t.Helper()
	before := len(srv.Events.Recent("acme/app", 100))
	req, _ := http.NewRequest(http.MethodGet, url, nil)
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	after := srv.Events.Recent("acme/app", 100) // newest first
	for _, e := range after[:len(after)-before] {
		if e.Kind == events.WorkerKeyTwice {
			twice++
		}
	}
	return resp.StatusCode, resp.Header.Get("Retry-After"), twice
}

// #921: a copy that died without shutting down (no StopWaits, its rows
// left open) stops being seen; its worker waiting again on another copy
// gets a 503 (wait again after store.CopySeenWithin) and no "key copied"
// event, also right after it died, while the dead copy still counts as
// seen; once it doesn't, the wait goes ahead and the dead copy's worker
// no longer counts as waiting.
func TestCopiesDeadCopyNoFalseCopiedKey(t *testing.T) {
	t.Parallel()

	a, b, urlA, urlB, _, cw := twoCopies(t, true)
	// A's rows run until well past store.CopySeenWithin.
	a.WaitLength = 40 * time.Second
	b.WaitLength = 50 * time.Millisecond
	tok := workerOn(t, a, b)
	waitFor(urlA+"/api/v1/work/wait", tok)
	waiting(a, 1)
	if n := cw.copyRows(a.hub.share.id); n != 1 {
		t.Fatalf("A's rows: %d", n)
	}
	start := time.Now()
	retry := fmt.Sprint(int(store.CopySeenWithin / time.Second))
	// A dies now: nothing removes its rows, and it isn't seen again. Its
	// worker reconnects to B about a second later, while A still counts
	// as seen, and again a few seconds after that.
	for _, after := range []time.Duration{time.Second, 5 * time.Second, store.CopySeenWithin - time.Second} {
		at := start.Add(after)
		b.Now = func() time.Time { return at }
		if st, ra, twice := waitOn(t, b, urlB+"/api/v1/work/wait", tok); st != http.StatusServiceUnavailable || ra != retry || twice != 0 {
			t.Fatalf("%v after A died: %d, Retry-After %q, %d events", after, st, ra, twice)
		}
	}
	// B's clock moves past store.CopySeenWithin (A's rows still run).
	later := start.Add(store.CopySeenWithin + time.Second)
	cw.mu.Lock()
	for _, r := range cw.rows {
		if r.Copy == a.hub.share.id && !r.Until.After(later) {
			t.Fatalf("A's row ends at %v, before B's clock", r.Until)
		}
	}
	cw.mu.Unlock()
	b.Now = func() time.Time { return later }
	if (workerKind{b}).Available("acme/app", "builder", "standard") {
		t.Fatal("a dead copy's worker counts as waiting")
	}
	if st, _, twice := waitOn(t, b, urlB+"/api/v1/work/wait", tok); st != http.StatusOK || twice != 0 {
		t.Fatalf("the worker on B after A died: %d, %d events", st, twice)
	}
	// A's rows were taken over by B's wait (same key).
	if n := cw.copyRows(a.hub.share.id); n != 0 {
		t.Fatalf("A's rows left: %d", n)
	}
}

// #921: a key that really waits on two live copies is still taken for a
// copied key: its first clash is a 503, and a clash at least
// store.CopySeenWithin later, with the other copy seen since, is a 409
// with the "key copied" event.
func TestCopiesCopiedKeyAcrossCopies(t *testing.T) {
	t.Parallel()

	a, b, urlA, urlB, _, cw := twoCopies(t, true)
	a.WaitLength = 40 * time.Second
	tok := workerOn(t, a, b)
	waitFor(urlA+"/api/v1/work/wait", tok)
	waiting(a, 1)
	start := time.Now()
	if st, _, twice := waitOn(t, b, urlB+"/api/v1/work/wait", tok); st != http.StatusServiceUnavailable || twice != 0 {
		t.Fatalf("first clash: %d, %d events", st, twice)
	}
	// A lives on: its sweep sees it again.
	later := start.Add(store.CopySeenWithin + time.Second)
	cw.SeeCopy(context.Background(), a.hub.share.id, later)
	b.Now = func() time.Time { return later }
	if st, _, twice := waitOn(t, b, urlB+"/api/v1/work/wait", tok); st != http.StatusConflict || twice != 1 {
		t.Fatalf("clash with a live copy: %d, %d events", st, twice)
	}
	// A's wait is untouched.
	if n := cw.copyRows(a.hub.share.id); n != 1 {
		t.Fatalf("A's rows: %d", n)
	}
}

// #1271: a JoinWait that fails after its batch committed (a time-out)
// leaves no rows, so the key's next wait on another copy isn't refused.
func TestCopiesFailedJoinTakesRowsBack(t *testing.T) {
	t.Parallel()

	a, b, urlA, urlB, _, cw := twoCopies(t, true)
	a.WaitLength = 50 * time.Millisecond
	b.WaitLength = 50 * time.Millisecond
	tok := workerOn(t, a, b)
	cw.mu.Lock()
	cw.joinErr = context.DeadlineExceeded
	cw.mu.Unlock()
	<-waitFor(urlA+"/api/v1/work/wait", tok) // A's wait is over, join failed
	if n := cw.copyRows(a.hub.share.id); n != 0 {
		t.Fatalf("rows left after a failed join: %d", n)
	}
	cw.mu.Lock()
	cw.joinErr = nil
	cw.mu.Unlock()
	if st, _, _ := waitOn(t, b, urlB+"/api/v1/work/wait", tok); st != http.StatusOK {
		t.Fatalf("the next wait on B: %d, want 200", st)
	}
}

// #1271: a JoinWait that fails at once (the database is down) isn't
// followed by a clean-up call: it would only cost another time-out.
func TestCopiesFailedJoinNoCleanupUnlessTimeout(t *testing.T) {
	t.Parallel()

	a, b, urlA, _, _, cw := twoCopies(t, true)
	a.WaitLength = 50 * time.Millisecond
	tok := workerOn(t, a, b)
	cw.mu.Lock()
	cw.joinErr = errors.New("connection refused")
	cw.mu.Unlock()
	<-waitFor(urlA+"/api/v1/work/wait", tok)
	cw.mu.Lock()
	n := cw.endCalls
	cw.mu.Unlock()
	if n != 0 {
		t.Fatalf("EndWait called %d times after a join that failed at once", n)
	}
}

// #1271: the "-" a repository's ID has once its name is lost is never
// kept to map notifications.
func TestCopiesNoteIDSkipsGone(t *testing.T) {
	t.Parallel()

	a, _, _, _, _, _ := twoCopies(t, true)
	a.hub.mu.Lock()
	a.hub.noteID(launcher.RepoIDGone, "acme/app")
	a.hub.noteID("42", "acme/app")
	gone := len(a.hub.share.reposFor(launcher.RepoIDGone)) > 0
	ok := slices.Contains(a.hub.share.reposFor("42"), "acme/app")
	a.hub.mu.Unlock()
	if gone || !ok {
		t.Fatalf("gone mapped %v, 42 mapped %v", gone, ok)
	}
}

// #1271: a database that is down logs one line a minute, not one per
// wait.
func TestCopiesWarnOften(t *testing.T) {
	a, _, _, _, _, _ := twoCopies(t, true)
	var buf bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&buf, nil))
	now := time.Now()
	a.Now = func() time.Time { return now }
	for i := 0; i < 5; i++ {
		a.warnOften("recording", errors.New("down"))
	}
	if n := strings.Count(buf.String(), "recording"); n != 1 {
		t.Fatalf("%d lines in the first minute, want 1", n)
	}
	now = now.Add(warnEvery + time.Second)
	a.warnOften("recording", errors.New("down"))
	if n := strings.Count(buf.String(), "recording"); n != 2 {
		t.Fatalf("%d lines after a minute, want 2", n)
	}
}

// #1271: while one wait tells the database this copy is alive, the other
// waits don't make the same call.
func TestCopiesSeeCopyOneAtATime(t *testing.T) {
	t.Parallel()

	a, _, _, _, _, cw := twoCopies(t, true)
	a.hub.share.seen = time.Time{} // not seen lately: every wait finds it stale
	hold := make(chan struct{})
	cw.mu.Lock()
	cw.seeHold = hold
	cw.seeCalls = 0
	cw.mu.Unlock()
	w := func(n string) *waiter {
		return &waiter{key: agenttoken.Claims{Nonce: n, Role: "builder"}, tiers: map[string]bool{"standard": true}, repos: map[string]bool{"acme/app": true}, slots: 1}
	}
	done := make(chan struct{})
	go func() {
		a.joinWait(context.Background(), w("k1"), a.Now())
		close(done)
	}()
	waitUntil(t, "the SeeCopy call", func() bool {
		cw.mu.Lock()
		defer cw.mu.Unlock()
		return cw.seeCalls == 1
	})
	a.joinWait(context.Background(), w("k2"), a.Now()) // goes on without a call of its own
	cw.mu.Lock()
	n := cw.seeCalls
	cw.mu.Unlock()
	if n != 1 {
		t.Fatalf("%d SeeCopy calls for two waits", n)
	}
	close(hold)
	<-done
}

// #1271: a late endWait of an earlier wait of the key (another wait ID)
// leaves the key's newer rows alone.
func TestCopiesLateEndWaitKeepsNewRows(t *testing.T) {
	t.Parallel()

	a, _, _, _, _, cw := twoCopies(t, true)
	now := time.Now().Truncate(time.Microsecond)
	w := store.Wait{Copy: a.hub.share.id, Nonce: "k1", Role: "builder", Tiers: []string{"standard"}, Repos: []string{"acme/app"}, Slots: 2, Ready: true}
	old, fresh := now.Add(time.Minute), now.Add(2*time.Minute)
	w.Until = old
	cw.JoinWait(context.Background(), w, 100, now)
	w.Until = fresh
	cw.JoinWait(context.Background(), w, 100, now)
	a.endWait(context.Background(), "k1", old, time.Time{}, 0)
	if n := cw.copyRows(a.hub.share.id); n != 1 {
		t.Fatalf("the old wait's end removed the new rows: %d left", n)
	}
	// A lingering wait carries its free slots, not the ones it joined with.
	a.endWait(context.Background(), "k1", fresh, now.Add(time.Hour), 1)
	cw.mu.Lock()
	var slots int
	for _, r := range cw.rows {
		slots = r.Slots
	}
	cw.mu.Unlock()
	if slots != 1 {
		t.Fatalf("lingering slots %d, want 1", slots)
	}
}

// #1271: a same-key duplicate refused on the copy that holds the open wait
// leaves the open wait's rows as they were (slots, tiers, ready, wait ID),
// so its later EndWait still matches them.
func TestCopiesDuplicateWaitRestoresRows(t *testing.T) {
	t.Parallel()

	a, b, urlA, _, _, cw := twoCopies(t, true)
	a.WaitLength = 5 * time.Second
	tok := workerOn(t, a, b)
	got := waitFor(urlA+"/api/v1/work/wait?slots=2&tiers=standard", tok)
	waiting(a, 1)
	snap := func() []fakeWaitRow {
		cw.mu.Lock()
		defer cw.mu.Unlock()
		var rows []fakeWaitRow
		for _, r := range cw.rows {
			rows = append(rows, r)
		}
		return rows
	}
	before := snap()
	if len(before) == 0 {
		t.Fatal("the open wait has no rows")
	}
	if st, _ := getJSON(t, urlA+"/api/v1/work/wait?slots=1&tiers=heavy", tok); st != http.StatusConflict {
		t.Fatalf("same key twice on A: %d, want 409", st)
	}
	after := snap()
	if len(after) != len(before) {
		t.Fatalf("rows %d, want %d", len(after), len(before))
	}
	for _, r := range after {
		if r.Slots != 2 || len(r.Tiers) != 1 || r.Tiers[0] != "standard" || !r.Ready || !r.Until.Equal(before[0].Until) {
			t.Fatalf("row not restored: %+v (was %+v)", r.Wait, before[0].Wait)
		}
	}
	// The open wait's own end still matches its rows.
	a.endWait(context.Background(), before[0].Nonce, before[0].Until, time.Time{}, 0)
	if n := cw.copyRows(a.hub.share.id); n != 0 {
		t.Fatalf("the wait's end left %d rows", n)
	}
	a.StopWaits()
	<-got
}

// #1280: the open wait ends between the refused duplicate and the
// write of its rows: restoreWait writes nothing back, or, when the wait
// ends during the write, takes the rows back again, so no open row
// outlives the wait.
func TestCopiesRestoreWaitAfterEnd(t *testing.T) {
	t.Parallel()

	for _, during := range []bool{false, true} {
		a, b, urlA, _, _, cw := twoCopies(t, true)
		a.WaitLength = 5 * time.Second
		tok := workerOn(t, a, b)
		got := waitFor(urlA+"/api/v1/work/wait?slots=2&tiers=standard", tok)
		waiting(a, 1)
		h := &a.hub
		h.mu.Lock()
		var w *waiter
		for _, x := range h.waiting {
			w = x
		}
		joined := w.joinedAt
		h.mu.Unlock()
		if joined.IsZero() {
			t.Fatal("the open wait has no rows")
		}
		// The wait ends as the hub ends it: ended under h.mu, then its rows.
		end := func() {
			h.mu.Lock()
			w.ended = true
			h.mu.Unlock()
			a.endWait(context.Background(), w.key.Nonce, joined, time.Time{}, 0)
		}
		if during {
			cw.mu.Lock()
			cw.joinHook = func() {
				cw.mu.Lock()
				cw.joinHook = nil
				cw.mu.Unlock()
				end()
			}
			cw.mu.Unlock()
		} else {
			end()
		}
		a.restoreWait(context.Background(), w)
		if n := cw.copyRows(a.hub.share.id); n != 0 {
			t.Fatalf("during=%v: %d rows left after the wait ended", during, n)
		}
		a.StopWaits()
		<-got
	}
}

// #1280: restoreWait logs a JoinWait that refuses (the repository is
// full meanwhile) instead of dropping it silently.
func TestCopiesRestoreWaitRefusedLogged(t *testing.T) {
	t.Parallel()

	a, b, urlA, _, _, cw := twoCopies(t, true)
	a.WaitLength = 5 * time.Second
	var buf bytes.Buffer
	a.Log = slog.New(slog.NewTextHandler(&buf, nil))
	tok := workerOn(t, a, b)
	got := waitFor(urlA+"/api/v1/work/wait?slots=2&tiers=standard", tok)
	waiting(a, 1)
	h := &a.hub
	h.mu.Lock()
	var w *waiter
	for _, x := range h.waiting {
		w = x
	}
	h.mu.Unlock()
	// Another copy's waits fill the repository meanwhile.
	cw.mu.Lock()
	var repo string
	for _, r := range cw.rows {
		repo = r.repo
	}
	cw.rows["other|"+repo] = fakeWaitRow{Wait: store.Wait{Copy: a.hub.share.id, Nonce: "other", Repos: []string{repo}, Slots: waitersPerRepo, Until: a.Now().Add(time.Hour)}, repo: repo, open: true}
	cw.mu.Unlock()
	a.restoreWait(context.Background(), w)
	a.StopWaits()
	<-got
	if !strings.Contains(buf.String(), "as many waiting workers as it can hold") {
		t.Fatalf("refusal not logged: %q", buf.String())
	}
}

// #1271: repository IDs are unique per git host only: a notification with
// an ID two repositories share reads both.
func TestCopiesSameIDTwoHosts(t *testing.T) {
	t.Parallel()

	a, _, _ := workHubServer(t)
	a.hub.mu.Lock()
	a.hub.init()
	// A share without a scan loop, so nothing takes the due repositories
	// before they are read here.
	a.hub.share = &copyShare{kick: make(chan struct{}, 1), due: map[string]bool{}, ids: newIDCache(), remote: newRemoteCache()}
	a.hub.perRepo = map[string]map[string]*waiter{}
	a.hub.perRepo["acme/app"] = map[string]*waiter{"x": {}}
	a.hub.perRepo["other/lib"] = map[string]*waiter{"x": {}}
	a.hub.noteID("7", "acme/app")
	a.hub.noteID("7", "other/lib")
	a.hub.mu.Unlock()
	a.OfferNotified("7")
	a.hub.mu.Lock()
	due := a.hub.share.due
	a.hub.mu.Unlock()
	if len(due) != 2 || !due["acme/app"] || !due["other/lib"] {
		t.Fatalf("due %v, want both repositories", due)
	}
}

// #1271: when the listener isn't connected (its address is invalid, or it
// failed), the offered starts are read every pollEvery.
//
// The wait is far longer than the test can need (#6176): it ends only when
// the poll hands it the offered start, or, if the copy never polls, empty
// at the end. Racing a wait of 2 × pollEvery against the poll failed on a
// busy runner under -race, with the wait ending before the poll read the
// offer. The minute below only bounds a broken run; nothing here measures
// how fast the poll is.
func TestCopiesPollWhileListenerLost(t *testing.T) {
	t.Parallel()

	a, b, urlA, _, db, _ := twoCopies(t, true)
	a.WaitLength = time.Minute
	a.OffersListening()
	a.OffersLost()
	tok := workerOn(t, a, b)
	got := waitFor(urlA+"/api/v1/work/wait", tok)
	waiting(a, 1)
	record(t, db, "s-0000a012", "builder", time.Now())
	db.OfferStart(context.Background(), "acme/app", "s-0000a012", "standard", time.Now())
	select {
	case out := <-got:
		if o, _ := out["start"].(map[string]any); o["start_id"] != "s-0000a012" {
			t.Fatalf("never polled: the wait ended with %v", out)
		}
	case <-time.After(time.Minute + 10*time.Second):
		t.Fatal("never polled: the wait didn't end")
	}
}

// #4904: in requests mode a copy reads the starts offered on another copy
// at its next tick or request (its copy-reads job), not from a LISTEN
// connection or a ticker, with the clock never moving.
func TestCopiesRequestsMode(t *testing.T) {
	t.Parallel()

	url := sharedURL(t)
	dbA, dbB := openShared(t, url), openShared(t, url)
	a, b, urlA, _, db, _ := twoCopiesWith(t, false, func(a, b *Server) {
		requestsMode(t, a, dbA, "copy-a")
		requestsMode(t, b, dbB, "copy-b")
	})
	a.WaitLength = 5 * time.Second
	tok := workerOn(t, a, b)
	got := waitFor(urlA+"/api/v1/work/wait", tok)
	waiting(a, 1)
	record(t, db, "s-0000a041", "builder", time.Now())
	db.OfferStart(context.Background(), "acme/app", "s-0000a041", "standard", time.Now())
	select {
	case out := <-got:
		t.Fatalf("offered before any tick or request: %v", out)
	default:
	}
	rep, err := a.Due.RunDue(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(ranJobs(rep), copyReadsJob+a.leaders.id) {
		t.Fatalf("the reads didn't run: %v", ranJobs(rep))
	}
	select {
	case out := <-got:
		if o, _ := out["start"].(map[string]any); o["start_id"] != "s-0000a041" {
			t.Fatalf("offer %v", out)
		}
	case <-time.After(time.Minute):
		t.Fatal("the offered start never reached the wait")
	}
}
