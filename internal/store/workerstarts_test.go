package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/usage"
)

// #470: a waiting-worker start goes offered → answered → sent once; an
// answer with no confirmation goes back to offered, then fails; a failed
// or sent start keeps its outcome; silent starts are counted per key.
func TestWorkerStartStates(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	add := func(id string, at time.Time) {
		t.Helper()
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "w-1", Role: "builder", Reason: "2 free tasks", At: at, Result: launcher.ResultPending}); err != nil {
			t.Fatal(err)
		}
	}
	add("s-a1", now)
	if ok, err := db.OfferStart(ctx, "Acme/App", "s-a1", "standard", now); !ok || err != nil {
		t.Fatalf("offer: %v %v", ok, err)
	}
	if ok, _ := db.OfferStart(ctx, "acme/app", "s-a1", "standard", now); ok {
		t.Fatal("offered twice")
	}
	if got, _ := db.OfferedStarts(ctx, []string{"acme/app"}); len(got) != 1 || got[0].ID != "s-a1" || got[0].Tier != "standard" || got[0].Offer != launcher.OfferOffered {
		t.Fatalf("offered starts: %+v", got)
	}
	// Claimed for one worker only.
	if ok, _ := db.AnswerStart(ctx, "acme/app", "s-a1", "key1", now); !ok {
		t.Fatal("answer")
	}
	if ok, _ := db.AnswerStart(ctx, "acme/app", "s-a1", "key2", now); ok {
		t.Fatal("answered to two workers")
	}
	// Someone else's ack, or none in time: back to offered.
	if _, ok, _ := db.AckStart(ctx, "s-a1", "key2", "", "", now); ok {
		t.Fatal("another key's ack")
	}
	got, err := db.ExpireAnswers(ctx, now.Add(time.Second), "none confirmed", now.Add(20*time.Second))
	if err != nil || len(got) != 1 || got[0].Holder != "key1" || got[0].Offer != launcher.OfferOffered {
		t.Fatalf("expire: %+v %v", got, err)
	}
	// The late ack of the first worker is refused once re-offered.
	if _, ok, _ := db.AckStart(ctx, "s-a1", "key1", "", "", now); ok {
		t.Fatal("late ack after a re-offer")
	}
	// The dispatcher's pending outcome doesn't undo the states.
	db.AnswerStart(ctx, "acme/app", "s-a1", "key2", now)
	st, ok, err := db.AckStart(ctx, "s-a1", "key2", "worker-key:abc", "A waiting worker took it.", now)
	if !ok || err != nil || st.Repo != "acme/app" || st.Reason != "2 free tasks" || st.Offers != 2 {
		t.Fatalf("ack: %+v %v %v", st, ok, err)
	}
	if _, ok, _ := db.AckStart(ctx, "s-a1", "key2", "", "", now); ok {
		t.Fatal("double ack")
	}
	db.SetStartOutcome(ctx, "acme/app", "s-a1", launcher.ResultPending, "", "late")
	if s, _ := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour)); s[0].Result != launcher.ResultSent {
		t.Fatalf("result after the dispatcher's pending: %s", s[0].Result)
	}

	// Two answers with no confirmation: failed, freeing the budget.
	add("s-b2", now)
	db.OfferStart(ctx, "acme/app", "s-b2", "standard", now)
	for i := range launcher.MaxOffers {
		db.AnswerStart(ctx, "acme/app", "s-b2", "key3", now)
		got, _ := db.ExpireAnswers(ctx, now.Add(time.Hour), "Offered to 2 waiting workers; none confirmed in time.", now.Add(time.Duration(i)*time.Second))
		if len(got) != 1 {
			t.Fatalf("expire %d: %+v", i, got)
		}
		if want := launcher.OfferOffered; i == launcher.MaxOffers-1 {
			want = launcher.OfferFailed
			if got[0].Offer != want || got[0].Result != launcher.ResultFailed {
				t.Fatalf("after %d answers: %+v", i+1, got[0])
			}
		} else if got[0].Offer != want {
			t.Fatalf("after %d answers: %+v", i+1, got[0])
		}
	}
	// Failed (e.g. its start key couldn't be made): never answered again.
	add("s-c3", now)
	db.OfferStart(ctx, "acme/app", "s-c3", "light", now)
	if ok, _ := db.FailStart(ctx, "acme/app", "s-c3", "no start key", now); !ok {
		t.Fatal("fail an offered start")
	}
	if ok, _ := db.AnswerStart(ctx, "acme/app", "s-c3", "key1", now); ok {
		t.Fatal("a failed start answered")
	}
	for _, s := range mustRecent(t, db, now) {
		if s.ID != "s-a1" && s.Result != launcher.ResultFailed {
			t.Fatalf("%s: %s", s.ID, s.Result)
		}
	}

	// Silent starts: key9's last 3 confirmed starts never called in.
	for i, id := range []string{"s-d1", "s-d2", "s-d3"} {
		at := now.Add(-time.Hour + time.Duration(i)*time.Minute)
		add(id, at)
		db.OfferStart(ctx, "acme/app", id, "standard", at)
		db.AnswerStart(ctx, "acme/app", id, "key9", at)
		db.AckStart(ctx, id, "key9", "", "", at)
	}
	keys, err := db.SilentWorkerKeys(ctx, now.Add(-24*time.Hour), now.Add(-10*time.Minute), 3)
	if err != nil || len(keys) != 1 || keys[0] != "key9" {
		t.Fatalf("silent keys: %v %v", keys, err)
	}
	// One that called in (even late) clears it.
	db.MarkCalledInBy(ctx, "acme/app", "s-d2", now, "", 0)
	if keys, _ := db.SilentWorkerKeys(ctx, now.Add(-24*time.Hour), now.Add(-10*time.Minute), 3); len(keys) != 0 {
		t.Fatalf("silent keys after a call-in: %v", keys)
	}
}

// #602 review: more than maxSweep offered starts in repositories no worker
// waits for don't keep the sweep from reading one a worker could take.
func TestOfferedStartsOnlyWaitedFor(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	// Stale offered starts, all older than the one a worker waits for.
	if _, err := db.pool.Exec(ctx, `INSERT INTO launcher_starts (repo, id, launcher_id, role, reason, at, result, state, state_at, tier)
		SELECT 'gone/r' || (g % 50), 's-f' || to_hex(g), 'w-1', 'builder', 'old', $1, 'pending', 'offered', $1, 'standard'
		FROM generate_series(1, $2) g`, now.Add(-time.Hour), maxSweep+5); err != nil {
		t.Fatal(err)
	}
	if err := db.AddStart(ctx, launcher.Start{ID: "s-e1", Repo: "Acme/App", LauncherID: "w-1", Role: "builder", Reason: "1 free task", At: now, Result: launcher.ResultPending}); err != nil {
		t.Fatal(err)
	}
	db.OfferStart(ctx, "acme/app", "s-e1", "standard", now)
	got, err := db.OfferedStarts(ctx, []string{"acme/app"})
	if err != nil || len(got) != 1 || got[0].ID != "s-e1" {
		t.Fatalf("offered starts for acme/app: %d %v", len(got), err)
	}
	if got, _ := db.OfferedStarts(ctx, nil); len(got) != 0 {
		t.Fatalf("no worker waiting, still read %d", len(got))
	}
	if got, _ := db.OfferedStarts(ctx, []string{"gone/r1"}); len(got) == 0 || len(got) > maxSweep {
		t.Fatalf("gone/r1: %d", len(got))
	}
}

func mustRecent(t *testing.T, db *DB, now time.Time) []launcher.Start {
	t.Helper()
	s, err := db.RecentStarts(context.Background(), "acme/app", now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// #1098: a start its worker can't run after all (paused once it had it)
// goes back to offered, pending, its holder and run ID cleared and that
// offer not counted; only from its own holder, and never once it called
// Mergepace.
func TestReofferStart(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	add := func(id string) {
		t.Helper()
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "w-1", Role: "builder", Reason: "1 free task", At: now, Result: launcher.ResultPending}); err != nil {
			t.Fatal(err)
		}
		db.OfferStart(ctx, "acme/app", id, "standard", now)
		db.AnswerStart(ctx, "acme/app", id, "key1", now)
	}
	// Sent (confirmed) and never called in: back to offered.
	add("s-e1")
	if _, ok, err := db.AckStart(ctx, "s-e1", "key1", "worker-key:abc", "A waiting worker took it.", now); !ok || err != nil {
		t.Fatalf("ack: %v %v", ok, err)
	}
	if ok, _ := db.ReofferStart(ctx, "acme/app", "s-e1", "key2", now); ok {
		t.Fatal("another worker key took the start back")
	}
	if ok, err := db.ReofferStart(ctx, "Acme/App", "s-e1", "key1", now.Add(time.Second)); !ok || err != nil {
		t.Fatalf("reoffer: %v %v", ok, err)
	}
	got, err := db.OfferedStarts(ctx, []string{"acme/app"})
	if err != nil || len(got) != 1 || got[0].ID != "s-e1" || got[0].Holder != "" || got[0].Offers != 0 || got[0].Result != launcher.ResultPending {
		t.Fatalf("after the reoffer: %+v %v", got, err)
	}
	var runID string
	if err := db.pool.QueryRow(ctx, `SELECT run_id FROM launcher_starts WHERE id = 's-e1'`).Scan(&runID); err != nil || runID != "" {
		t.Fatalf("run ID after the reoffer: %q %v", runID, err)
	}
	if s := mustRecent(t, db, now); len(s) != 1 || s[0].Result != launcher.ResultPending {
		t.Fatalf("outcome after the reoffer: %+v", s)
	}
	// Offered once more, it can be answered and confirmed again.
	if ok, _ := db.AnswerStart(ctx, "acme/app", "s-e1", "key2", now); !ok {
		t.Fatal("answer after the reoffer")
	}
	if st, ok, _ := db.AckStart(ctx, "s-e1", "key2", "", "", now); !ok || st.Offers != 1 {
		t.Fatalf("ack after the reoffer: %+v %v", st, ok)
	}
	// Answered, not confirmed: back to offered too.
	add("s-e2")
	if ok, _ := db.ReofferStart(ctx, "acme/app", "s-e2", "key1", now); !ok {
		t.Fatal("reoffer an answered start")
	}
	// A start that called Mergepace ran: it stays.
	add("s-e3")
	db.AckStart(ctx, "s-e3", "key1", "", "", now)
	if _, err := db.MarkCalledInBy(ctx, "acme/app", "s-e3", now, "", 0); err != nil {
		t.Fatal(err)
	}
	if ok, _ := db.ReofferStart(ctx, "acme/app", "s-e3", "key1", now); ok {
		t.Fatal("a start that called Mergepace went back to offered")
	}
	// A failed start keeps its outcome.
	add("s-e4")
	db.FailStart(ctx, "acme/app", "s-e4", "no start key", now)
	if ok, _ := db.ReofferStart(ctx, "acme/app", "s-e4", "key1", now); ok {
		t.Fatal("a failed start went back to offered")
	}
}

// #921: waits on several server copies. One open wait per key over every
// copy, slots per repository counted over every copy, ended waits linger
// until their time, and a copy's rows go with it.
func TestWorkerWaitsAcrossCopies(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	wait := func(copy, nonce string, slots int, repos ...string) Wait {
		return Wait{Copy: copy, Nonce: nonce, Role: "builder", Tiers: []string{"standard"}, Repos: repos, Slots: slots, Ready: true, Until: now.Add(time.Minute)}
	}
	join := func(w Wait, perRepo int) (bool, string) {
		t.Helper()
		elsewhere, full, err := db.JoinWait(ctx, w, perRepo, now)
		if err != nil {
			t.Fatal(err)
		}
		if full.Org != "" {
			t.Fatalf("%s: organization %q full", w.Nonce, full.Org)
		}
		return elsewhere, full.Repo
	}
	for _, c := range []string{"A", "B"} {
		if err := db.SeeCopy(ctx, c, now); err != nil {
			t.Fatal(err)
		}
	}
	if e, f := join(wait("A", "k1", 2, "acme/app", "acme/web"), 4); e || f != "" {
		t.Fatalf("first wait: %v %q", e, f)
	}
	// The same key on copy B while its wait on A is open.
	if e, _ := join(wait("B", "k1", 1, "acme/app"), 4); !e {
		t.Fatal("same key waiting on two copies")
	}
	// Seen from B, not from A.
	if ok, _ := db.WaitsFor(ctx, "B", "Acme/App", "builder", "standard", nil, now); !ok {
		t.Fatal("B doesn't see A's wait")
	}
	if ok, _ := db.WaitsFor(ctx, "A", "acme/app", "builder", "standard", nil, now); ok {
		t.Fatal("A sees its own wait as another copy's")
	}
	if ok, _ := db.WaitsFor(ctx, "B", "acme/app", "builder", "heavy", nil, now); ok {
		t.Fatal("wrong tier")
	}
	// Slots per repository count both copies: 2 + 2 fits 4, one more doesn't.
	if e, f := join(wait("B", "k2", 2, "acme/app"), 4); e || f != "" {
		t.Fatalf("second key: %v %q", e, f)
	}
	if e, f := join(wait("B", "k3", 1, "acme/app"), 4); e || f != "acme/app" {
		t.Fatalf("over the limit: %v %q", e, f)
	}
	if ok, _ := db.WaitsFor(ctx, "A", "acme/app", "builder", "standard", nil, now); !ok {
		t.Fatal("k2 on B not seen")
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_waits WHERE nonce = 'k3'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("a refused wait left %d rows", n)
	}
	// A lingering wait with no free slot no longer counts for other copies.
	if e, f := join(wait("A", "kz", 1, "acme/zero"), 4); e || f != "" {
		t.Fatalf("kz: %v %q", e, f)
	}
	if ok, err := db.WaitsFor(ctx, "B", "acme/zero", "builder", "standard", nil, now); err != nil || !ok {
		t.Fatalf("kz with a free slot: %v %v", ok, err)
	}
	if err := db.EndWait(ctx, "A", "kz", now.Add(time.Minute), now.Add(30*time.Second), 0); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.WaitsFor(ctx, "B", "acme/zero", "builder", "standard", nil, now); err != nil || ok {
		t.Fatalf("a lingering wait with no free slot counts: %v %v", ok, err)
	}
	// k1's wait on A ends lingering: B may take it now, and it replaces A's rows.
	if err := db.EndWait(ctx, "A", "k1", now.Add(time.Minute), now.Add(15*time.Second), 1); err != nil {
		t.Fatal(err)
	}
	if e, f := join(wait("B", "k1", 1, "acme/app"), 4); e || f != "" {
		t.Fatalf("key moved to B: %v %q", e, f)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_waits WHERE nonce = 'k1' AND copy = 'B' AND open`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("k1 rows on B: %d, want 1 (acme/web dropped)", n)
	}
	// An earlier wait of the key (another ID) ending late changes nothing either.
	db.EndWait(ctx, "B", "k1", now.Add(30*time.Second), time.Time{}, 0)
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_waits WHERE nonce = 'k1' AND copy = 'B'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("a stale EndWait removed the new wait's rows: %d left", n)
	}
	// A ending it late changes nothing: the rows are B's now.
	db.EndWait(ctx, "A", "k1", now.Add(time.Minute), time.Time{}, 0)
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_waits WHERE nonce = 'k1'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("A removed B's rows: %d left", n)
	}
	// B shuts down: its rows go.
	if err := db.DropCopyWaits(ctx, "B"); err != nil {
		t.Fatal(err)
	}
	if ok, _ := db.WaitsFor(ctx, "A", "acme/app", "builder", "standard", nil, now); ok {
		t.Fatal("B's waits outlive it")
	}
	// Rows past their time count for nothing and are swept.
	join(wait("A", "k9", 1, "acme/app"), 4)
	if ok, _ := db.WaitsFor(ctx, "B", "acme/app", "builder", "standard", nil, now.Add(2*time.Minute)); ok {
		t.Fatal("an expired wait counts")
	}
	// Two rows are past their time: k9's, and kz's lingering row on A.
	if got, err := db.ExpireWaits(ctx, now.Add(2*time.Minute)); err != nil || got != 2 {
		t.Fatalf("expire: %d %v", got, err)
	}
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_copies`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("%d copies kept after they were last seen", n)
	}
}

// #921: the rows of a copy that died without DropCopyWaits (no SeeCopy for
// CopySeenWithin) don't make the same key look copied on another copy,
// don't count against the repository's slots and aren't waiting workers.
func TestWorkerWaitsDeadCopy(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	wait := func(copy, nonce string) Wait {
		return Wait{Copy: copy, Nonce: nonce, Role: "builder", Tiers: []string{"standard"}, Repos: []string{"acme/app"}, Slots: 2, Ready: true, Until: now.Add(time.Minute)}
	}
	db.SeeCopy(ctx, "A", now)
	if e, f, err := db.JoinWait(ctx, wait("A", "k1"), 2, now); e || f.Any() || err != nil {
		t.Fatalf("on A: %v %+v %v", e, f, err)
	}
	// A dies; B is seen later, past CopySeenWithin.
	later := now.Add(CopySeenWithin + time.Second)
	db.SeeCopy(ctx, "B", later)
	if ok, _ := db.WaitsFor(ctx, "B", "acme/app", "builder", "standard", nil, later); ok {
		t.Fatal("a dead copy's worker counts as waiting")
	}
	// Another key fits: A's 2 slots no longer count against the limit of 2.
	if e, f, _ := db.JoinWait(ctx, wait("B", "k2"), 4, later); e || f.Any() {
		t.Fatalf("other key on B: %v %+v", e, f)
	}
	db.EndWait(ctx, "B", "k2", now.Add(time.Minute), time.Time{}, 0)
	// The same key reconnecting to B is no copy: it takes A's rows over.
	if e, f, _ := db.JoinWait(ctx, wait("B", "k1"), 2, later); e || f.Any() {
		t.Fatalf("same key on B after A died: %v %+v", e, f)
	}
	var n int
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_waits WHERE nonce = 'k1' AND copy = 'B'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("k1 rows on B: %d", n)
	}
	// While A is alive, the same key on B is still refused.
	db.SeeCopy(ctx, "A", later)
	db.JoinWait(ctx, wait("A", "k3"), 4, later)
	if e, _, _ := db.JoinWait(ctx, wait("B", "k3"), 4, later); !e {
		t.Fatal("same key on two live copies")
	}
	// DropCopyWaits forgets the copy too.
	db.DropCopyWaits(ctx, "A")
	if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_copies WHERE copy = 'A'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatal("a stopped copy is still seen")
	}
}

// #921: two copies taking waits for one repository at the same moment
// never go over its limit.
func TestWorkerWaitsLimitRace(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC()
	db.SeeCopy(ctx, "c0", now)
	db.SeeCopy(ctx, "c1", now)
	var mu sync.Mutex
	ok := 0
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			w := Wait{Copy: fmt.Sprint("c", i%2), Nonce: fmt.Sprint("k", i), Role: "builder", Tiers: []string{"standard"},
				Repos: []string{"acme/app"}, Slots: 1, Ready: true, Until: now.Add(time.Minute)}
			e, f, err := db.JoinWait(ctx, w, 5, now)
			if err != nil {
				t.Error(err)
			}
			if !e && !f.Any() {
				mu.Lock()
				ok++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if ok != 5 {
		t.Fatalf("%d waits taken, want 5", ok)
	}
}

// #921: NotifyOffer reaches ListenOffers with the repository's ID, or its
// lower-case name without one; a dropped connection reconnects.
func TestListenOffers(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	url := db.pool.Config().ConnString()
	got := make(chan string, 4)
	connected := make(chan struct{}, 4)
	was := listenBackoff
	listenBackoff = [2]time.Duration{10 * time.Millisecond, 20 * time.Millisecond}
	t.Cleanup(func() { listenBackoff = was })
	go ListenOffers(ctx, url, func(p string) { got <- p }, func() { connected <- struct{}{} }, func(error) {})
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("not listening")
	}
	if _, err := db.pool.Exec(ctx, `INSERT INTO launchers (id, repo, kind, role, url, secret, created, repo_id) VALUES ('w-1', 'acme/app', 'worker', 'builder', '', '', now(), '4242')`); err != nil {
		t.Fatal(err)
	}
	db.NotifyOffer(ctx, "Acme/App", "w-1")
	db.NotifyOffer(ctx, "Acme/Other", "w-none")
	for _, want := range []string{"4242", "acme/other"} {
		select {
		case p := <-got:
			if p != want {
				t.Fatalf("payload %q, want %q", p, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no notification for %q", want)
		}
	}
	// Drop the listener's connection: it comes back and says so.
	db.pool.Exec(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity WHERE query LIKE 'LISTEN%' AND pid <> pg_backend_pid()`)
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("no reconnection")
	}
}

// The listening connection is checked now and then; the checks keep the
// connection and don't make it again, and offers still arrive after them.
func TestListenOffersKeepsConnectionWhileChecking(t *testing.T) {
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	url := db.pool.Config().ConnString()
	got := make(chan string, 4)
	connected := make(chan struct{}, 4)
	was := listenPing
	// The check's own time limit is listenPing too: long enough that a loaded
	// run doesn't time out a check and make the connection again.
	listenPing = 250 * time.Millisecond
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		<-done // the listener has stopped reading listenPing
		listenPing = was
	})
	go func() {
		defer close(done)
		ListenOffers(ctx, url, func(p string) { got <- p }, func() { connected <- struct{}{} }, func(error) {})
	}()
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("not listening")
	}
	// Several check cycles: the listening connection's last query turns
	// into "SELECT 1" and its state changes at each one.
	cycles := map[time.Time]bool{}
	safety, stop := context.WithTimeout(ctx, waitSafety)
	defer stop()
	for len(cycles) < 3 {
		var at time.Time
		err := db.pool.QueryRow(safety, `SELECT state_change FROM pg_stat_activity
			WHERE datname = current_database() AND pid <> pg_backend_pid() AND query = 'SELECT 1'
			ORDER BY state_change DESC LIMIT 1`).Scan(&at)
		switch {
		case err == nil:
			cycles[at] = true
		case errors.Is(err, pgx.ErrNoRows):
		default:
			t.Fatalf("waiting for the checks: %v", err)
		}
	}
	db.NotifyOffer(ctx, "Acme/Other", "w-none")
	select {
	case p := <-got:
		if p != "acme/other" {
			t.Fatalf("payload %q, want %q", p, "acme/other")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no notification after the checks")
	}
	select {
	case <-connected:
		t.Fatal("the connection was made again")
	default:
	}
}

// #1271: ExpireWaits removes the copies last seen long ago, at most
// maxSweep at a time.
func TestExpireWaitsCapsCopies(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	old := time.Now().UTC().Add(-time.Hour)
	if _, err := db.pool.Exec(ctx, `INSERT INTO worker_copies (copy, seen) SELECT 'c-' || g, $1 FROM generate_series(1, $2) g`, old, maxSweep+5); err != nil {
		t.Fatal(err)
	}
	count := func() (n int) {
		if err := db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_copies`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if _, err := db.ExpireWaits(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 5 {
		t.Fatalf("%d copies left after one sweep, want 5", n)
	}
	if _, err := db.ExpireWaits(ctx, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 0 {
		t.Fatalf("%d copies left after two sweeps", n)
	}
}

// #1541: an organization's waiting slots (org_limits waiting_slots) are
// counted over its repositories and every live copy, each key once:
// refused at the cap, allowed below it, an override wins both ways, and
// another organization's waits don't count.
func TestWorkerWaitsOrgCap(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	db.SetOrgLimits(orglimits.From(config.OrgLimits{WaitingSlots: new(3),
		Orgs: map[string]config.OrgCaps{"Big": {WaitingSlots: new(10)}, "tiny": {WaitingSlots: new(1)}}}))
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	db.SeeCopy(ctx, "A", now)
	db.SeeCopy(ctx, "B", now)
	wait := func(copy, nonce string, slots int, repos ...string) Wait {
		return Wait{Copy: copy, Nonce: nonce, Role: "builder", Tiers: []string{"standard"}, Repos: repos, Slots: slots, Ready: true, Until: now.Add(time.Minute)}
	}
	join := func(w Wait) string {
		t.Helper()
		e, f, err := db.JoinWait(ctx, w, 100, now)
		if err != nil || e || f.Repo != "" {
			t.Fatalf("%s: %v %+v %v", w.Nonce, e, f, err)
		}
		return f.Org
	}
	// 2 slots over two of acme's repositories count 2, not 4.
	if f := join(wait("A", "k1", 2, "acme/app", "acme/web")); f != "" {
		t.Fatalf("below the cap: %q", f)
	}
	// One more on another copy reaches the cap of 3.
	if f := join(wait("B", "k2", 1, "acme/api")); f != "" {
		t.Fatalf("at the cap: %q", f)
	}
	// Past it: refused, naming the organization, and its rows removed.
	if f := join(wait("A", "k3", 1, "acme/app")); f != "acme" {
		t.Fatalf("over the cap: %q", f)
	}
	var n int
	db.pool.QueryRow(ctx, `SELECT count(*) FROM worker_waits WHERE nonce = 'k3'`).Scan(&n)
	if n != 0 {
		t.Fatalf("refused wait left %d rows", n)
	}
	// Another organization isn't refused for acme's waits.
	if f := join(wait("A", "k4", 3, "other/app")); f != "" {
		t.Fatalf("other organization: %q", f)
	}
	// A key for both refuses on the full one only.
	if f := join(wait("B", "k5", 1, "other/x", "acme/x")); f != "acme" {
		t.Fatalf("key over two organizations: %q", f)
	}
	// An override wins over the server's cap, up and down.
	if f := join(wait("A", "k6", 9, "big/app")); f != "" {
		t.Fatalf("raised override: %q", f)
	}
	if f := join(wait("A", "k7", 1, "tiny/app")); f != "" {
		t.Fatalf("lowered override, at it: %q", f)
	}
	if f := join(wait("B", "k8", 1, "tiny/web")); f != "tiny" {
		t.Fatalf("lowered override, over it: %q", f)
	}
	// Ending a wait frees its slots.
	db.EndWait(ctx, "A", "k1", now.Add(time.Minute), time.Time{}, 0)
	if f := join(wait("A", "k3", 1, "acme/app")); f != "" {
		t.Fatalf("after a wait ended: %q", f)
	}
	// A wait for a repository over its own cap still names the repository.
	if _, f, _ := db.JoinWait(ctx, wait("A", "k9", 2, "big/web"), 1, now); f != (Full{Repo: "big/web"}) {
		t.Fatalf("repository over its cap: %+v", f)
	}
	// #1602: over both at once, the repository is named, apart from the
	// organization: never one field holding either.
	if _, f, _ := db.JoinWait(ctx, wait("B", "k10", 5, "tiny/web"), 1, now); f != (Full{Repo: "tiny/web"}) {
		t.Fatalf("repository and organization over their caps: %+v", f)
	}
	if _, f, _ := db.JoinWait(ctx, wait("B", "k11", 5, "tiny/web"), 100, now); f != (Full{Org: "tiny"}) || !f.Any() {
		t.Fatalf("organization over its cap: %+v", f)
	}
}

// A waiting-worker start the sweep turns failed, or that is failed by
// hand, releases its open reservations in the same transaction, as a
// refused fire does; one offered again keeps them.
func TestFailedWorkerStartReleasesReservations(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	at := now.Add(-time.Hour)
	setup := func(id string, answered int) int64 {
		t.Helper()
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "w-1", Role: "builder", At: now, Result: launcher.ResultPending}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.OfferStart(ctx, "acme/app", id, "standard", now); !ok || err != nil {
			t.Fatalf("offer: %v %v", ok, err)
		}
		if _, err := db.pool.Exec(ctx, `UPDATE launcher_starts SET state = 'answered', holder = 'key1', offers = $2, state_at = $3 WHERE id = $1`, id, answered, at); err != nil {
			t.Fatal(err)
		}
		return reserveKind(t, db, id, usage.ReserveTask, 100, now, "")
	}
	last := setup("s-c1", launcher.MaxOffers) // out of offers: fails
	again := setup("s-c2", 1)                 // offered again
	byHand := setup("s-c3", 1)
	got, err := db.ExpireAnswers(ctx, now.Add(-time.Minute), "none confirmed", now)
	if err != nil || len(got) != 3 {
		t.Fatalf("expire: %+v %v", got, err)
	}
	if r := reservation(t, db, last); r.open || r.why != usage.ReleasedRefused {
		t.Errorf("the start that failed kept its reservation: %+v", r)
	}
	if r := reservation(t, db, again); !r.open {
		t.Error("a start offered again lost its reservation")
	}
	if _, ok := assumedFor(t, db, "s-c1"); ok {
		t.Error("a start that never started got an assumed row")
	}
	if ok, err := db.FailStart(ctx, "acme/app", "s-c3", "no key", now); !ok || err != nil {
		t.Fatalf("fail: %v %v", ok, err)
	}
	if r := reservation(t, db, byHand); r.open || r.why != usage.ReleasedRefused {
		t.Errorf("FailStart kept the reservation: %+v", r)
	}
	if !reservation(t, db, again).open {
		t.Error("FailStart released another start's reservation")
	}
}

// #3481: a fix builder's claim refused for a file an open pull request
// holds, or for a broken main, is kept with its start, and read back with
// it (a restart keeps it); a grant clears it and keeps later refusals
// out. Only the start's own taker, on its own task, changes it.
func TestNoteStartClaim(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	add := func(id, rule string) { addFixStart(t, db, id, rule, now) }
	read := func(id string) launcher.Start {
		t.Helper()
		st, ok, err := db.Start(ctx, "acme/app", id)
		if !ok || err != nil {
			t.Fatalf("read %s: %v %v", id, ok, err)
		}
		return st
	}
	add("s-0000a1", "changes")
	held := StartClaim{HeldBy: 50, File: "docs/merge-rules.md"}
	// Another caller, another task, a start of another rule: unchanged.
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000a1", "acct:8", "#3", held); ok || err != nil {
		t.Fatalf("another holder: %v %v", ok, err)
	}
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000a1", "acct:7", "#4", held); ok || err != nil {
		t.Fatalf("another task: %v %v", ok, err)
	}
	add("s-0000b1", "merge")
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000b1", "acct:7", "#3", held); ok || err != nil {
		t.Fatalf("another rule: %v %v", ok, err)
	}
	if st := read("s-0000a1"); st.HeldBy != 0 || st.HeldFile != "" || st.HeldMain {
		t.Fatalf("changed by others: %+v", st)
	}
	// Its own taker: kept, in any case of the repository and task.
	if ok, err := db.NoteStartClaim(ctx, "Acme/App", "s-0000a1", "acct:7", "#3", held); !ok || err != nil {
		t.Fatalf("note: %v %v", ok, err)
	}
	if st := read("s-0000a1"); st.HeldBy != 50 || st.HeldFile != "docs/merge-rules.md" || st.HeldMain {
		t.Fatalf("after the refusal: %+v", st)
	}
	if got, err := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour)); err != nil || len(got) != 2 || (got[0].HeldBy != 50 && got[1].HeldBy != 50) {
		t.Fatalf("recent starts: %+v %v", got, err)
	}
	// Refused again, for main.
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000a1", "acct:7", "#3", StartClaim{MainBroken: true, File: "x"}); !ok || err != nil {
		t.Fatalf("main: %v %v", ok, err)
	}
	if st := read("s-0000a1"); st.HeldBy != 0 || st.HeldFile != "" || !st.HeldMain {
		t.Fatalf("after main: %+v", st)
	}
	// Granted: cleared, and later refusals aren't kept.
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000a1", "acct:7", "#3", StartClaim{Granted: true}); !ok || err != nil {
		t.Fatalf("grant: %v %v", ok, err)
	}
	if st := read("s-0000a1"); !st.ClaimGranted {
		t.Fatalf("a granted claim isn't read back as ClaimGranted: %+v", st)
	}
	if st := read("s-0000b1"); st.ClaimGranted {
		t.Fatalf("a start that never claimed reads as ClaimGranted: %+v", st)
	}
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000a1", "acct:7", "#3", held); ok || err != nil {
		t.Fatalf("refusal after a grant: %v %v", ok, err)
	}
	if st := read("s-0000a1"); st.HeldBy != 0 || st.HeldMain {
		t.Fatalf("after the grant: %+v", st)
	}
	// A builder fixing failing CI or a conflict keeps its refusal too (#3818).
	for i, rule := range []string{"ci_failing", "conflict"} {
		id := fmt.Sprintf("s-0000d%d", i)
		add(id, rule)
		if ok, err := db.NoteStartClaim(ctx, "acme/app", id, "acct:7", "#3", held); !ok || err != nil {
			t.Fatalf("%s: %v %v", rule, ok, err)
		}
		if st := read(id); st.HeldBy != 50 || st.HeldFile != "docs/merge-rules.md" {
			t.Fatalf("%s after the refusal: %+v", rule, st)
		}
	}
	// A start nobody took yet (bound to no one) isn't changed.
	if err := db.AddStart(ctx, launcher.Start{ID: "s-0000c1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "changes", Task: "#3", At: now, Result: launcher.ResultSent}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000c1", "", "#3", held); ok || err != nil {
		t.Fatalf("unbound: %v %v", ok, err)
	}
}

// #4393: a refusal because another agent's claim held a file, or because
// the task was held for a person, is kept on the start (a restart and
// every server copy read it back), replaces the reason kept before, and a
// grant clears it. A claim's task with a control character isn't kept.
func TestNoteStartClaimHeldClaimAndPerson(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	if err := db.AddStart(ctx, launcher.Start{ID: "s-0000e1", Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "changes", Task: "#3", PR: 9, ReviewID: "r1", Reason: "fix", At: now, Result: launcher.ResultSent}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.BindStart(ctx, "acme/app", "s-0000e1", "acct:7", ""); !ok || err != nil {
		t.Fatalf("bind: %v %v", ok, err)
	}
	read := func() launcher.Start {
		t.Helper()
		st, ok, err := db.Start(ctx, "acme/app", "s-0000e1")
		if !ok || err != nil {
			t.Fatalf("read: %v %v", ok, err)
		}
		return st
	}
	note := func(c StartClaim) {
		t.Helper()
		if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000e1", "acct:7", "#3", c); !ok || err != nil {
			t.Fatalf("note %+v: %v %v", c, ok, err)
		}
	}
	note(StartClaim{HeldBy: 50, File: "a.go"})
	note(StartClaim{HeldClaim: "#46", File: "internal/store/repoids.go", HeldPerson: true})
	if st := read(); st.HeldClaim != "#46" || st.HeldFile != "internal/store/repoids.go" || st.HeldBy != 0 || st.HeldMain || st.HeldPerson {
		t.Fatalf("after the claim's refusal: %+v", st)
	}
	if got, err := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour)); err != nil || len(got) != 1 || got[0].HeldClaim != "#46" {
		t.Fatalf("recent starts: %+v %v", got, err)
	}
	note(StartClaim{HeldPerson: true, File: "x"})
	if st := read(); !st.HeldPerson || st.HeldClaim != "" || st.HeldFile != "" || st.HeldBy != 0 {
		t.Fatalf("after held for a person: %+v", st)
	}
	// A claim's task that isn't plain text isn't kept: nothing to record.
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000e1", "acct:7", "#3", StartClaim{HeldClaim: "#4\x006"}); ok || err != nil {
		t.Fatalf("control character: %v %v", ok, err)
	}
	note(StartClaim{Granted: true})
	if st := read(); !st.ClaimGranted || st.HeldPerson || st.HeldClaim != "" {
		t.Fatalf("after the grant: %+v", st)
	}
}

// #816: a refusal for the pace target is kept on the start beside the
// other reasons, on a "checks" start too, never replaces one of them, and
// a grant clears it; a start that was never told to wait reads false.
func TestNoteStartClaimHeldPace(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	for _, id := range []string{"s-0000f1", "s-0000f2"} {
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: "checks", Task: "#3", PR: 9, Head: "abc", Reason: "checks", At: now, Result: launcher.ResultSent}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.BindStart(ctx, "acme/app", id, "acct:7", ""); !ok || err != nil {
			t.Fatalf("bind: %v %v", ok, err)
		}
	}
	read := func(id string) launcher.Start {
		t.Helper()
		st, ok, err := db.Start(ctx, "acme/app", id)
		if !ok || err != nil {
			t.Fatalf("read: %v %v", ok, err)
		}
		return st
	}
	if st := read("s-0000f2"); st.HeldPace {
		t.Fatalf("never told to wait, but held_pace: %+v", st)
	}
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000f1", "acct:7", "#3", StartClaim{HeldPace: true}); !ok || err != nil {
		t.Fatalf("note pace: %v %v", ok, err)
	}
	if st := read("s-0000f1"); !st.HeldPace || st.ClaimGranted {
		t.Fatalf("after the pace refusal: %+v", st)
	}
	if got, err := db.RecentStarts(ctx, "acme/app", now.Add(-time.Hour)); err != nil || len(got) != 2 {
		t.Fatalf("recent starts: %+v %v", got, err)
	} else {
		for _, st := range got {
			if st.HeldPace != (st.ID == "s-0000f1") {
				t.Fatalf("recent start %s held_pace %v", st.ID, st.HeldPace)
			}
		}
	}
	// Another caller's claim changes nothing.
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000f2", "acct:8", "#3", StartClaim{HeldPace: true}); ok || err != nil {
		t.Fatalf("another caller: %v %v", ok, err)
	}
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000f1", "acct:7", "#3", StartClaim{Granted: true}); !ok || err != nil {
		t.Fatalf("grant: %v %v", ok, err)
	}
	if st := read("s-0000f1"); st.HeldPace || !st.ClaimGranted {
		t.Fatalf("after the grant: %+v", st)
	}
	// Once granted, a later pace refusal isn't kept: the run got to try.
	if ok, err := db.NoteStartClaim(ctx, "acme/app", "s-0000f1", "acct:7", "#3", StartClaim{HeldPace: true}); ok || err != nil {
		t.Fatalf("pace after the grant: %v %v", ok, err)
	}
}

// The watchdog reads a repository's newest starts (#3950): through every
// launcher and rule, newest first, at most n, with the reason it reads its
// own start by, any case of the repository's name, and none of another
// repository's.
func TestLastRepoStarts(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Second)
	add := func(repo, id, launcherID, rule, reason string, ago time.Duration) {
		t.Helper()
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: repo, LauncherID: launcherID, Role: "builder", Rule: rule, Reason: reason,
			At: now.Add(-ago), Result: launcher.ResultSent}); err != nil {
			t.Fatal(err)
		}
	}
	add("acme/app", "s-0001", "l-1", "new_work", "a free task", 3*time.Hour)
	add("Acme/App", "s-0002", "l-2", "new_work", "Mergepace started you (watchdog: ready work and no agent): …", 20*time.Minute)
	add("acme/app", "s-0003", "l-1", "changes", "changes asked", time.Minute)
	add("acme/other", "s-0004", "l-1", "new_work", "a free task", 0)

	if got, err := db.LastRepoStarts(ctx, "ACME/app", 0); err != nil || got != nil {
		t.Fatalf("n 0: %v %v", got, err)
	}
	got, err := db.LastRepoStarts(ctx, "ACME/app", 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "s-0003" || got[1].ID != "s-0002" || got[1].LauncherID != "l-2" || got[1].Rule != "new_work" ||
		!strings.Contains(got[1].Reason, "watchdog: ready work and no agent") || !got[1].At.Equal(now.Add(-20*time.Minute)) {
		t.Fatalf("newest 2: %+v", got)
	}
	if got, _ := db.LastRepoStarts(ctx, "acme/app", 10*MaxLastStarts); len(got) != 3 {
		t.Fatalf("all: %+v", got)
	}
}

// addFixStart saves a sent fix builder start of rule for #3 on pull request
// 9 of acme/app at at, taken by acct:7.
func addFixStart(t *testing.T, db *DB, id, rule string, at time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "l-1", Role: launcher.RoleBuilder, Rule: rule, Task: "#3", PR: 9, ReviewID: "r1", Reason: "fix", At: at, Result: launcher.ResultSent}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.BindStart(ctx, "acme/app", id, "acct:7", ""); !ok || err != nil {
		t.Fatalf("bind %s: %v %v", id, ok, err)
	}
}

// #1861: a run's sign of life is saved at most once a minute, only for a
// start confirmed to a worker, and read back with the computer's name.
func TestWorkerSignsSavedOnceAMinute(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx := context.Background()
	t0 := time.Date(2027, 1, 2, 9, 0, 0, 0, time.UTC)
	for _, id := range []string{"s-b1", "s-b2"} {
		if err := db.AddStart(ctx, launcher.Start{ID: id, Repo: "acme/app", LauncherID: "w-1", Role: "builder", At: t0, Result: launcher.ResultPending}); err != nil {
			t.Fatal(err)
		}
		if ok, err := db.OfferStart(ctx, "acme/app", id, "standard", t0); !ok || err != nil {
			t.Fatalf("offer %s: %v %v", id, ok, err)
		}
		if ok, err := db.AnswerStart(ctx, "acme/app", id, "key1", t0); !ok || err != nil {
			t.Fatalf("answer %s: %v %v", id, ok, err)
		}
	}
	// Not confirmed yet: no sign is kept.
	if ok, err := db.NoteWorkerSign(ctx, "acme/app", "s-b1", t0); ok || err != nil {
		t.Fatalf("sign before the ack: %v %v", ok, err)
	}
	if _, ok, err := db.AckStart(ctx, "s-b1", "key1", "", "", t0); !ok || err != nil {
		t.Fatalf("ack: %v %v", ok, err)
	}
	workerKey(t, db, "key1", false) // a computer's row lasts while its key does
	if err := db.SaveComputer(ctx, WorkerComputer{KeyID: "key1", Repos: []string{"acme/app"}, Role: "builder", Machine: "laptop", Agent: "claude", Start: "mergepace work", At: t0}); err != nil {
		t.Fatal(err)
	}
	if ok, err := db.NoteWorkerSign(ctx, "Acme/App", "S-B1", t0.Add(time.Second)); !ok || err != nil {
		t.Fatalf("first sign: %v %v", ok, err)
	}
	// Sooner than a minute after the saved one: not saved again.
	if ok, _ := db.NoteWorkerSign(ctx, "acme/app", "s-b1", t0.Add(59*time.Second)); ok {
		t.Fatal("saved twice within a minute")
	}
	if ok, _ := db.NoteWorkerSign(ctx, "acme/app", "s-b1", t0.Add(61*time.Second)); !ok {
		t.Fatal("a sign a minute later wasn't saved")
	}
	got, err := db.WorkerSigns(ctx, "acme/app", []string{"S-B1", "s-b2", "s-none"})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || !got["s-b1"].At.Equal(t0.Add(61*time.Second)) || got["s-b1"].Computer != "laptop" {
		t.Fatalf("signs: %+v, want s-b1 at 09:01:01 on laptop only", got)
	}
	if other, err := db.WorkerSigns(ctx, "acme/other", []string{"s-b1"}); err != nil || len(other) != 0 {
		t.Fatalf("another repository's signs: %+v %v", other, err)
	}
}
