package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/usage"
)

// hostKeysStarts is stateLaunchers that also says which worker keys' runs
// hit the code host's API limit (store.DB.CodeHostLimitedKeys).
type hostKeysStarts struct {
	*stateLaunchers
	keys   map[string]time.Time
	since  time.Time
	during func() // runs while the read is under way, when set
}

func (f *hostKeysStarts) CodeHostLimitedKeys(_ context.Context, since time.Time) (map[string]time.Time, error) {
	f.since = since
	if f.during != nil {
		f.during()
	}
	return f.keys, nil
}

// #573: a run that reported code_host_limit holds only the worker key that
// confirmed its start: that key's waits get no offers until the reset,
// another key's do, and the hold is read back from the database (another
// server copy, or after a restart) and ends by itself at the reset.
func TestCodeHostLimitHoldsOnlyItsWorkerKey(t *testing.T) {
	var store *hostKeysStarts
	app, srv, _ := workHubServerWith(t, func(db *stateLaunchers) LauncherStore {
		store = &hostKeysStarts{stateLaunchers: db}
		return store
	})
	app.WaitLength = 2 * time.Second
	c := newClock(time.Now()).set(app)
	kind := workerKind{app}
	tok, w := worker(t, app, "builder")
	other, o := worker(t, app, "builder")
	app.hub.mu.Lock()
	app.hub.init()
	app.hub.ackedBy.Put(ackKey("acme/app", "s-1"), ackedKey{repo: "acme/app", nonce: w.Nonce})
	app.hub.mu.Unlock()

	// Only the limited key waits: nobody to start.
	waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", tok)
	waiting(app, 1)
	if !kind.Available("acme/app", "builder", "standard") {
		t.Fatal("not available with a worker waiting")
	}
	until := c.now().Add(30 * time.Minute)
	app.hub.hostLimited("other/repo", "s-1", until, app.Now()) // the same start ID in another repository: nothing
	if !kind.Available("acme/app", "builder", "standard") {
		t.Fatal("another repository's report held the key")
	}
	app.hub.hostLimited("Acme/App", "S-1", until, app.Now())       // case doesn't matter
	app.hub.hostLimited("acme/app", "s-unknown", until, app.Now()) // confirmed elsewhere: nothing here
	if kind.Available("acme/app", "builder", "standard") {
		t.Fatal("the limited key still gets offers")
	}
	// Another key of the same repository and role still gets work.
	waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", other)
	waiting(app, 2)
	app.hub.mu.Lock()
	got := app.hub.pickLocked("acme/app", "builder", "standard", "", c.now())
	app.hub.mu.Unlock()
	if got == nil || got.key.Nonce != o.Nonce {
		t.Fatalf("picked %+v, want the other key", got)
	}

	// From the database: the hold stays, an ended one is dropped.
	store.keys = map[string]time.Time{w.Nonce: until, o.Nonce: c.now().Add(-time.Minute)}
	app.readHostHeld(context.Background(), c.now())
	if want := c.now().Add(-24 * time.Hour); !store.since.Equal(want) {
		t.Errorf("read reports since %v, want %v", store.since, want)
	}
	app.hub.mu.Lock()
	held, heldOther := app.hub.hostWaits(w.Nonce, c.now()), app.hub.hostWaits(o.Nonce, c.now())
	n := len(app.hub.hostHeld)
	app.hub.mu.Unlock()
	if !held || heldOther || n != 1 {
		t.Fatalf("after the read: key held %v, other held %v, %d kept", held, heldOther, n)
	}

	// A read that no longer returns the key lifts a hold an earlier read
	// put there (a later report with another end, or an ignored report).
	store.keys = map[string]time.Time{}
	app.readHostHeld(context.Background(), c.now())
	app.hub.mu.Lock()
	held = app.hub.hostWaits(w.Nonce, c.now())
	app.hub.mu.Unlock()
	if held {
		t.Fatal("a read without the key left its earlier read's hold")
	}

	// It also lifts a hold this copy noted before the read began.
	app.hub.hostLimited("acme/app", "s-1", until, app.Now())
	app.readHostHeld(context.Background(), c.now())
	app.hub.mu.Lock()
	held = app.hub.hostWaits(w.Nonce, c.now())
	app.hub.mu.Unlock()
	if held {
		t.Fatal("a read without the key left a hold noted before it began")
	}

	// A hold this copy noted while the read ran (not in its result yet)
	// stays.
	store.during = func() { app.hub.hostLimited("acme/app", "s-1", until, app.Now()) }
	app.readHostHeld(context.Background(), c.now())
	store.during = nil
	app.hub.mu.Lock()
	held = app.hub.hostWaits(w.Nonce, c.now())
	app.hub.mu.Unlock()
	if !held {
		t.Fatal("a hold noted while the read ran was lost")
	}
	// The next read decides it: the database has it by then.
	store.keys = map[string]time.Time{w.Nonce: until}
	app.readHostHeld(context.Background(), c.now())
	app.hub.mu.Lock()
	held, noted := app.hub.hostWaits(w.Nonce, c.now()), len(app.hub.hostNoted)
	app.hub.mu.Unlock()
	if !held || noted != 0 {
		t.Fatalf("after the next read: held %v, %d noted holds left", held, noted)
	}

	// At the reset the key gets offers again.
	c.add(31 * time.Minute)
	app.hub.mu.Lock()
	ok := app.hub.hostWaits(w.Nonce, c.now())
	app.hub.mu.Unlock()
	if ok {
		t.Fatal("still held after the reset")
	}
}

// #573: a saved usage report reaches the hold through takeUsage: a new
// code_host_limit report for a start this copy's worker confirmed holds
// its key, the same report sent again holds nothing new, and a report for
// the same start ID in another repository holds nothing.
func TestCodeHostLimitReportHoldsItsWorkerKey(t *testing.T) {
	var store *hostKeysStarts
	app, _, _ := workHubServerWith(t, func(db *stateLaunchers) LauncherStore {
		store = &hostKeysStarts{stateLaunchers: db}
		return store
	})
	app.Usage = &fakeUsage{ids: map[string]bool{}}
	c := newClock(time.Now()).set(app)
	ctx := context.Background()
	_, w := worker(t, app, "builder")
	app.hub.mu.Lock()
	app.hub.init()
	app.hub.ackedBy.Put(ackKey("acme/app", "s-0000aa01"), ackedKey{repo: "acme/app", nonce: w.Nonce})
	app.hub.mu.Unlock()
	held := func() bool {
		app.hub.mu.Lock()
		defer app.hub.mu.Unlock()
		return app.hub.hostWaits(w.Nonce, c.now())
	}
	resets := c.now().Add(20 * time.Hour).UTC().Format(time.RFC3339)
	report := func(repo, id string) (int, string) {
		t.Helper()
		rep := usage.Report{Repo: repo, ReportID: id, StartID: "s-0000aa01", Kind: "final", End: usage.EndCodeHostLimit, ResetsAt: resets}
		return app.takeUsage(ctx, rep, usageFrom{start: "s-0000aa01"}, c.now())
	}

	// Another repository's start with the same ID: saved, holds nothing.
	if code, out := report("other/repo", "r-1"); code >= 400 {
		t.Fatalf("other repository's report: %d %s", code, out)
	}
	if held() {
		t.Fatal("a report for another repository held the key")
	}

	// The key's own start: held.
	if code, out := report("acme/app", "r-2"); code != http.StatusAccepted {
		t.Fatalf("report: %d %s", code, out)
	}
	if !held() {
		t.Fatal("a new code_host_limit report didn't hold its key")
	}

	// The database lifts it (say, the report was ignored); the same report
	// sent again holds nothing new.
	store.keys = map[string]time.Time{}
	app.readHostHeld(ctx, c.now())
	if held() {
		t.Fatal("not lifted by the read")
	}
	if code, out := report("acme/app", "r-2"); code != http.StatusOK {
		t.Fatalf("report again: %d %s", code, out)
	}
	if held() {
		t.Fatal("a report sent again held the key")
	}
}

// #573: a key held for the code host's limit gets no starts kept for its
// lingering wait: a start kept before the hold goes to another worker
// when offered again, and the key's next wait doesn't take the others.
func TestCodeHostLimitedKeyGetsNoKeptStarts(t *testing.T) {
	t.Parallel()

	app, srv, db := workHubServer(t)
	ctx := context.Background()
	atok, ac := worker(t, app, "builder")
	btok, _ := worker(t, app, "builder")
	var reqs []launcher.Request
	for _, id := range []string{"s-0000be01", "s-0000be02"} {
		req := record(t, db, id, "builder", time.Now())
		if ok, _ := db.OfferStart(ctx, req.Repo, req.StartID, "standard", time.Now()); !ok {
			t.Fatal("not offered")
		}
		reqs = append(reqs, req)
	}
	// A's last wait ended with two free slots: both starts are kept for it.
	a := &waiter{key: ac, slots: 2, tiers: map[string]bool{"standard": true}, repos: map[string]bool{"acme/app": true},
		got: make(chan *offer, 2), ended: true, lingerUntil: app.Now().Add(time.Minute)}
	app.hub.mu.Lock()
	app.hub.init()
	app.hub.add(a)
	app.hub.mu.Unlock()
	for _, req := range reqs {
		if !app.offerStart(ctx, db, db.start(req.StartID)) {
			t.Fatal("not kept for the lingering wait")
		}
	}
	// Then A's other run reports the code host's limit.
	app.hub.mu.Lock()
	app.hub.ackedBy.Put(ackKey("acme/app", "s-0000aa01"), ackedKey{repo: "acme/app", nonce: ac.Nonce})
	app.hub.mu.Unlock()
	app.hub.hostLimited("acme/app", "s-0000aa01", app.Now().Add(time.Hour), app.Now())

	// Offered again, the first start goes to B, not to A's lingering wait.
	app.WaitLength = 5 * time.Second
	got := waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", btok)
	waiting(app, 2)
	kind := workerKind{app}
	waitUntil(t, "a worker to be waiting", func() bool { return kind.Available("acme/app", "builder", "standard") })
	if !app.offerStart(ctx, db, db.start(reqs[0].StartID)) {
		t.Fatal("not given to the other worker")
	}
	if offer, _ := (<-got)["start"].(map[string]any); offer == nil || offer["start_id"] != reqs[0].StartID {
		t.Fatalf("B got %v, want %s", offer, reqs[0].StartID)
	}

	// A waits again: it takes none of the starts kept for it, and the
	// second stays offered for another worker.
	app.WaitLength = time.Second
	if out := <-waitFor(srv.URL+"/api/v1/work/wait?tiers=standard", atok); out["start"] != nil || len(asList(out["starts"])) > 0 {
		t.Fatalf("the held key's wait got %v", out)
	}
	if st := db.start(reqs[1].StartID); st.Offer != launcher.OfferOffered || st.Holder != "" {
		t.Fatalf("after the held key's wait: %+v", st)
	}
}

// heldKeysStarts is stateLaunchers that also says which worker keys hit
// the code host's limit and which called in as which accounts.
type heldKeysStarts struct {
	*stateLaunchers
	host map[string]time.Time
	acct map[string][]string
}

func (f *heldKeysStarts) CodeHostLimitedKeys(context.Context, time.Time) (map[string]time.Time, error) {
	return f.host, nil
}

func (f *heldKeysStarts) KeysCalledInAs(context.Context, []string, time.Time) (map[string][]string, error) {
	return f.acct, nil
}

// silentFails is WorkerStarts whose read of the silent keys fails.
type silentFails struct {
	WorkerStarts
	err error
}

func (f silentFails) SilentWorkerKeys(context.Context, time.Time, time.Time, int) ([]string, error) {
	return nil, f.err
}

// #1449: a failing read of the silent keys (no database, or another
// error) doesn't keep the code host's and the accounts' holds from being
// read: they start and end as the database says.
func TestHostHoldsReadWhenSilentKeysFail(t *testing.T) {
	var store *heldKeysStarts
	app, _, db := workHubServerWith(t, func(db *stateLaunchers) LauncherStore {
		store = &heldKeysStarts{stateLaunchers: db}
		return store
	})
	c := newClock(time.Now()).set(app)
	ctx := context.Background()
	_, w := worker(t, app, "builder")
	_, o := worker(t, app, "builder")
	for i := 0; i < int(github.WriteHoldShare*github.SecondaryPerMinute); i++ {
		app.hub.writes.Note("busy-bot", c.now())
	}
	held := func(key string) bool {
		app.hub.mu.Lock()
		defer app.hub.mu.Unlock()
		return app.hub.hostWaits(key, c.now())
	}
	for _, err := range []error{ErrNoDatabase, errors.New("connection reset")} {
		store.host = map[string]time.Time{w.Nonce: c.now().Add(time.Hour)}
		store.acct = map[string][]string{o.Nonce: {"busy-bot"}}
		app.readHeld(ctx, silentFails{db, err}, c.now())
		if !held(w.Nonce) || !held(o.Nonce) {
			t.Fatalf("%v: code host hold %v, account hold %v", err, held(w.Nonce), held(o.Nonce))
		}
		store.host, store.acct = map[string]time.Time{}, map[string][]string{}
		app.readHeld(ctx, silentFails{db, err}, c.now())
		if held(w.Nonce) || held(o.Nonce) {
			t.Fatalf("%v: not lifted: code host hold %v, account hold %v", err, held(w.Nonce), held(o.Nonce))
		}
	}
}

// #1449: without a database that keeps them, holds that ended don't stay
// in memory: the accounts' holds are cleared at the next read, and the
// code host's past holds are dropped when the next one is noted.
func TestHostHoldsWithoutTheirStoreDontStay(t *testing.T) {
	t.Parallel()

	app, _, _ := workHubServer(t)
	c := newClock(time.Now()).set(app)
	_, w := worker(t, app, "builder")
	for i := 0; i < int(github.WriteHoldShare*github.SecondaryPerMinute); i++ {
		app.hub.writes.Note("busy-bot", c.now())
	}
	h := &app.hub
	h.mu.Lock()
	h.init()
	h.acctHeld = map[string]time.Time{"old-key": c.now().Add(time.Hour)}
	h.hostHeld = map[string]time.Time{"past": c.now().Add(-time.Minute), "later": c.now().Add(time.Hour)}
	h.hostNoted = map[string]uint64{"past": 1, "later": 2}
	h.ackedBy.Put(ackKey("acme/app", "s-1"), ackedKey{repo: "acme/app", nonce: w.Nonce})
	h.mu.Unlock()

	app.readAccountHeld(context.Background(), c.now()) // an account is held, but no store ties keys to it
	h.hostLimited("acme/app", "s-1", c.now().Add(time.Hour), c.now())
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.acctHeld) != 0 {
		t.Errorf("account holds kept without a store: %v", h.acctHeld)
	}
	if _, ok := h.hostHeld["past"]; ok || len(h.hostHeld) != 2 || len(h.hostNoted) != 2 {
		t.Errorf("code host holds: %v, noted %v; want later and the new one", h.hostHeld, h.hostNoted)
	}
	if _, ok := h.hostNoted["past"]; ok {
		t.Error("a past hold stays noted")
	}
}

// #1449: a key held for the code host's limit, or for its account's, is
// told so and until when, instead of waiting for nothing; its wait isn't
// counted as a waiting worker, and the starts kept for its lingering wait
// go back to the others.
func TestHostHeldKeyIsToldWhy(t *testing.T) {
	t.Parallel()

	app, srv, _ := workHubServer(t)
	c := newClock(time.Now()).set(app)
	tok, w := worker(t, app, "builder")
	kept := &waiter{key: w, slots: 1, tiers: map[string]bool{"standard": true}, repos: map[string]bool{"acme/app": true},
		got: make(chan *offer, 1), ended: true, lingerUntil: c.now().Add(time.Minute)}
	app.hub.mu.Lock()
	app.hub.init()
	app.hub.add(kept)
	app.hub.ackedBy.Put(ackKey("acme/app", "s-1"), ackedKey{repo: "acme/app", nonce: w.Nonce})
	app.hub.mu.Unlock()
	until := c.now().Add(2 * time.Hour)
	app.hub.hostLimited("acme/app", "s-1", until, app.Now())

	st, out := getJSON(t, srv.URL+"/api/v1/work/wait", tok)
	if p := fmt.Sprint(out["problem"]); st != http.StatusOK || !strings.Contains(p, "GitHub's limit") || !strings.Contains(p, until.UTC().Format("15:04")+" UTC") {
		t.Fatalf("held key's wait: %d %v", st, out)
	}
	app.hub.mu.Lock()
	n, slots := len(app.hub.waiting), app.hub.slotsPerRepo["acme/app"]
	app.hub.mu.Unlock()
	if n != 0 || slots != 0 {
		t.Fatalf("the held key counts as waiting: %d waits, %d slots", n, slots)
	}

	// Held for its account instead: the same, with the account's end.
	app.hub.mu.Lock()
	app.hub.hostHeld = nil
	acct := c.now().Add(30 * time.Minute)
	app.hub.acctHeld = map[string]time.Time{w.Nonce: acct}
	app.hub.mu.Unlock()
	if _, out := getJSON(t, srv.URL+"/api/v1/work/wait", tok); !strings.Contains(fmt.Sprint(out["problem"]), acct.UTC().Format("15:04")+" UTC") {
		t.Fatalf("account-held key's wait: %v", out)
	}

	// Once the hold ends, it waits as usual.
	c.add(31 * time.Minute)
	app.WaitLength = 200 * time.Millisecond
	if st, out := getJSON(t, srv.URL+"/api/v1/work/wait", tok); st != http.StatusOK || out["problem"] != nil {
		t.Fatalf("after the hold: %d %v", st, out)
	}
}
