package store

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/testdb"
)

// fakePG is one database several server copies' lock connections reach:
// an advisory lock is held by one connection at a time, and goes with it.
// Both the loop lock tests and the dispatcher lock tests (dispatch_test.go)
// use it.
type fakePG struct {
	mu    sync.Mutex
	owner map[int64]*pgConn
}

// pgConn is one copy's lock connection to a fakePG. dead is a session the
// database ended (a network break): its next call fails and closes it.
// Like pgx, it closes itself when a call's context ends before the call
// does. hang makes calls wait until it is closed (nil: they answer at
// once).
type pgConn struct {
	pg     *fakePG
	closed bool
	dead   bool
	hang   chan struct{}
	// waiting, when set, gets a signal each time a call starts waiting on
	// hang, so a test knows the call is inside the query.
	waiting chan struct{}
}

type fakeRow struct {
	got bool
	err error
}

func (r fakeRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	*dest[0].(*bool) = r.got
	return nil
}

func (c *pgConn) setHang(ch chan struct{}) {
	c.pg.mu.Lock()
	c.hang = ch
	c.pg.mu.Unlock()
}

// wait waits for hang or ctx; false when ctx ended first (the connection
// is then closed, as pgx does, and its locks go with it).
func (c *pgConn) wait(ctx context.Context) bool {
	c.pg.mu.Lock()
	hang := c.hang
	c.pg.mu.Unlock()
	if hang == nil {
		return true
	}
	if c.waiting != nil {
		select {
		case c.waiting <- struct{}{}:
		default:
		}
	}
	select {
	case <-hang:
		return true
	case <-ctx.Done():
		c.pg.mu.Lock()
		c.closed = true
		c.pg.dropLocked(c)
		c.pg.mu.Unlock()
		return false
	}
}

// lockKey is the advisory lock key of a lock or unlock query: its first
// argument. ok is false for a query without one (Alive's "SELECT true").
func lockKey(args []any) (int64, bool) {
	if len(args) == 0 {
		return 0, false
	}
	k, ok := args[0].(int64)
	return k, ok
}

func (c *pgConn) QueryRow(ctx context.Context, _ string, args ...any) pgx.Row {
	if !c.wait(ctx) {
		return fakeRow{err: ctx.Err()}
	}
	c.pg.mu.Lock()
	defer c.pg.mu.Unlock()
	if c.closed || c.dead {
		c.closed = true
		return fakeRow{err: errors.New("conn closed")}
	}
	key, ok := lockKey(args)
	if !ok {
		return fakeRow{got: true} // a query that only checks the session
	}
	if o := c.pg.owner[key]; o != nil && o != c {
		return fakeRow{got: false}
	}
	c.pg.owner[key] = c
	return fakeRow{got: true}
}

func (c *pgConn) Exec(ctx context.Context, _ string, args ...any) (pgconn.CommandTag, error) {
	if !c.wait(ctx) {
		return pgconn.CommandTag{}, ctx.Err()
	}
	c.pg.mu.Lock()
	defer c.pg.mu.Unlock()
	if c.closed || c.dead {
		c.closed = true
		return pgconn.CommandTag{}, errors.New("conn closed")
	}
	if key, ok := lockKey(args); ok && c.pg.owner[key] == c {
		delete(c.pg.owner, key)
	}
	return pgconn.CommandTag{}, nil
}

func (c *pgConn) Close(context.Context) error {
	c.pg.mu.Lock()
	defer c.pg.mu.Unlock()
	c.closed = true
	c.pg.dropLocked(c)
	return nil
}

func (c *pgConn) IsClosed() bool {
	c.pg.mu.Lock()
	defer c.pg.mu.Unlock()
	return c.closed
}

// dropLocked lets go of every lock c holds. pg.mu must be held.
func (pg *fakePG) dropLocked(c *pgConn) {
	for k, o := range pg.owner {
		if o == c {
			delete(pg.owner, k)
		}
	}
}

// kill ends every session of copy db, as the database does when the
// network breaks: its locks go at once, and its connection fails on its
// next call.
func (pg *fakePG) kill(conns *[]*pgConn, mu *sync.Mutex) {
	mu.Lock()
	defer mu.Unlock()
	pg.mu.Lock()
	defer pg.mu.Unlock()
	for _, c := range *conns {
		c.dead = true
		pg.dropLocked(c)
	}
}

// copyDB is one server copy's DB on pg.
type copyDB struct {
	db    *DB
	mu    sync.Mutex
	conns []*pgConn
	// refuse makes new connections fail (the network is still down), so a
	// test decides which copy gets the lock after a kill.
	refuse atomic.Bool
}

func (pg *fakePG) copy(t *testing.T) *copyDB {
	t.Helper()
	c := &copyDB{db: &DB{}}
	c.db.repoLocks.Store(&repoLocks{held: map[int64]bool{}, connect: func(context.Context) (lockConn, error) {
		if c.refuse.Load() {
			return nil, errors.New("network down")
		}
		conn := &pgConn{pg: pg}
		c.mu.Lock()
		c.conns = append(c.conns, conn)
		c.mu.Unlock()
		return conn, nil
	}})
	return c
}

// loopCopy runs a loop under RunAlone's logic on copy c, with a short
// interval, counting how many copies run it at once.
type loopCopy struct {
	running atomic.Bool
	runs    atomic.Int32
	cancel  context.CancelFunc
	done    chan struct{}
	release chan struct{} // nil: the loop returns as soon as its context ends
}

type loopRun struct {
	every time.Duration // how often a copy tries the lock or checks it (fake time)
	mu    sync.Mutex
	now   int // copies running the loop now
	peak  int // the most at once
}

func (r *loopRun) start(t *testing.T, c *copyDB, release chan struct{}) *loopCopy {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	lc := &loopCopy{cancel: cancel, done: make(chan struct{}), release: release}
	a := alone{name: "test loop", every: r.every, wait: func(d time.Duration) time.Duration { return d },
		log: testLog(),
		try: func(ctx context.Context) (aloneLock, bool) {
			l, ok, err := c.db.TryLoopLock(ctx, "test loop")
			if err != nil || !ok {
				return nil, false
			}
			return l, true
		},
		loop: func(ctx context.Context) {
			r.mu.Lock()
			r.now++
			r.peak = max(r.peak, r.now)
			r.mu.Unlock()
			lc.running.Store(true)
			lc.runs.Add(1)
			<-ctx.Done()
			if lc.release != nil {
				<-lc.release
			}
			lc.running.Store(false)
			r.mu.Lock()
			r.now--
			r.mu.Unlock()
		}}
	go func() {
		defer close(lc.done)
		a.run(ctx)
	}()
	t.Cleanup(func() { cancel(); <-lc.done })
	return lc
}

func (r *loopRun) most() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.peak
}

func testLog() *slog.Logger { return slog.New(slog.DiscardHandler) }

// waitFor waits, in a synctest bubble, until cond holds: it lets every
// goroutine settle, and lets a little fake time pass while cond doesn't.
func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 100_000 {
		synctest.Wait()
		if cond() {
			return
		}
		time.Sleep(time.Microsecond)
	}
	t.Fatalf("gave up waiting for %s", what)
}

// Two server copies: the loop runs on exactly one; once that copy stops,
// the other takes it over.
func TestRunAloneOneCopyAtATime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pg := &fakePG{owner: map[int64]*pgConn{}}
		r := &loopRun{every: 5 * time.Millisecond}
		a := r.start(t, pg.copy(t), nil)
		waitFor(t, "copy A to run the loop", a.running.Load)
		b := r.start(t, pg.copy(t), nil)
		time.Sleep(10 * r.every) // B tries about ten times
		synctest.Wait()
		if b.runs.Load() != 0 || !a.running.Load() {
			t.Fatalf("B ran the loop %d times while A held it", b.runs.Load())
		}
		// Checked while A holds the lock: on shutdown A lets go of it before its
		// loop has returned (see TestRunAloneShutdownLetsGoFirst), so B may start
		// while A's loop is still ending, and the count must not include that.
		if m := r.most(); m != 1 {
			t.Fatalf("%d copies ran the loop at once, want 1", m)
		}
		a.cancel()
		<-a.done
		waitFor(t, "copy B to take the loop over", b.running.Load)
	})
}

// A copy whose database session ends (a network break) stops its loop at
// its next check, and the other copy takes the loop over.
func TestRunAloneLostConnectionHandsOver(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pg := &fakePG{owner: map[int64]*pgConn{}}
		ca := pg.copy(t)
		r := &loopRun{every: 5 * time.Millisecond}
		a := r.start(t, ca, nil)
		waitFor(t, "copy A to run the loop", a.running.Load)
		b := r.start(t, pg.copy(t), nil)
		// A can't reconnect until B has the loop: otherwise A could notice the
		// break and retake the freed lock before B's next try.
		ca.refuse.Store(true)
		pg.kill(&ca.conns, &ca.mu)
		waitFor(t, "copy A to stop the loop", func() bool { return !a.running.Load() })
		waitFor(t, "copy B to take the loop over", b.running.Load)
		ca.refuse.Store(false)
		// A tries again with a new connection, and finds B holding it.
		time.Sleep(6 * r.every)
		synctest.Wait()
		if a.running.Load() {
			t.Fatal("A ran the loop again while B held it")
		}
	})
}

// On shutdown a copy lets go of the lock before its loop has returned, so
// another copy can take it over at once.
func TestRunAloneShutdownLetsGoFirst(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pg := &fakePG{owner: map[int64]*pgConn{}}
		release := make(chan struct{})
		r := &loopRun{every: 5 * time.Millisecond}
		a := r.start(t, pg.copy(t), release)
		waitFor(t, "copy A to run the loop", a.running.Load)
		a.cancel()
		other := pg.copy(t)
		waitFor(t, "the lock to be free while A's loop still returns", func() bool {
			l, ok, _ := other.db.TryLoopLock(context.Background(), "test loop")
			if ok {
				l.Unlock()
			}
			return ok
		})
		if !a.running.Load() {
			t.Fatal("A's loop returned before the lock was let go; the test proves nothing")
		}
		close(release)
		<-a.done
	})
}

// Without a database (not open yet) the loop doesn't run: whether another
// copy runs it can't be told. A loop that returns by itself ends RunAlone
// and lets go of the lock.
func TestRunAloneNoDatabaseAndLoopEnding(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		ran := false
		RunAlone(ctx, "test loop", func() *DB { return nil }, func(context.Context) { ran = true }, nil)
		if ran {
			t.Fatal("the loop ran without a database")
		}

		pg := &fakePG{owner: map[int64]*pgConn{}}
		c := pg.copy(t)
		done := make(chan struct{})
		go func() {
			defer close(done)
			a := alone{name: "test loop", every: time.Millisecond, wait: func(d time.Duration) time.Duration { return d }, log: testLog(),
				try: func(ctx context.Context) (aloneLock, bool) {
					l, ok, err := c.db.TryLoopLock(ctx, "test loop")
					return l, ok && err == nil
				},
				loop: func(context.Context) {}}
			a.run(context.Background())
		}()
		select {
		case <-done:
		case <-time.After(time.Minute):
			t.Fatal("a loop that returned by itself didn't end RunAlone")
		}
		l, ok, err := c.db.TryLoopLock(context.Background(), "test loop")
		if err != nil || !ok {
			t.Fatalf("the lock wasn't let go: %v, %v", ok, err)
		}
		l.Unlock()
	})
}

// Loop, merge check and dispatcher keys don't collide, and a name's case
// doesn't matter.
func TestLoopLockKeys(t *testing.T) {
	t.Parallel()

	if LoopLockKey("Owned keys") != LoopLockKey("owned keys ") {
		t.Fatal("the key depends on case or spaces")
	}
	if LoopLockKey("acme/app") == RepoLockKey("acme/app") || LoopLockKey("acme/app") == StatsLockKey("acme/app") {
		t.Fatal("a loop key equals a repository key")
	}
}

// Against PostgreSQL: two copies (two DBs, each with its own lock
// connection) can't hold one loop's lock, nor one pull request's check
// lock, at once; Alive says whether it holds.
func TestLoopLockPostgres(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	other, err := Open(context.Background(), db.pool.Config().ConnString())
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	ctx := context.Background()
	l, ok, err := db.TryLoopLock(ctx, "owned keys")
	if err != nil || !ok {
		t.Fatalf("first copy: %v, %v", ok, err)
	}
	if !l.Alive(ctx) {
		t.Fatal("a held lock isn't alive")
	}
	if _, ok, err := other.TryLoopLock(ctx, "Owned Keys"); err != nil || ok {
		t.Fatalf("second copy took a held loop lock: %v, %v", ok, err)
	}
	c, ok, err := other.TryCheckLock(ctx, "acme/app", 7)
	if err != nil || !ok {
		t.Fatalf("check lock: %v, %v", ok, err)
	}
	if _, ok, _ := db.TryCheckLock(ctx, "Acme/App", 7); ok {
		t.Fatal("two copies hold one pull request's check lock")
	}
	c.Unlock()
	l.Unlock()
	if l.Alive(ctx) {
		t.Fatal("a lock let go is alive")
	}
	l2, ok, err := other.TryLoopLock(ctx, "owned keys")
	if err != nil || !ok {
		t.Fatalf("second copy after the first let go: %v, %v", ok, err)
	}
	l2.Unlock()
}

// #3953: one copy at a time leads a repository, whatever the case of its
// name; once it lets go, another copy can take the lead.
func TestLeadLockOneCopy(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	a, b := openTest(t, url), openTest(t, url)
	ctx := context.Background()
	la, ok, err := a.TryLeadLock(ctx, "acme/app")
	if err != nil || !ok {
		t.Fatalf("first copy: ok %v, err %v", ok, err)
	}
	if _, ok, err := b.TryLeadLock(ctx, "Acme/App"); err != nil || ok {
		t.Fatalf("second copy while the first leads: ok %v, err %v", ok, err)
	}
	if _, ok, _ := b.TryLeadLock(ctx, "acme/other"); !ok {
		t.Fatal("another repository's lead was refused")
	}
	if l, ok, _ := a.TryLoopLock(ctx, "acme/app"); ok { // a loop's lock is another lock
		l.Unlock()
	} else {
		t.Fatal("the lead took a loop lock's key")
	}
	la.Unlock()
	if _, ok, err := b.TryLeadLock(ctx, "acme/app"); err != nil || !ok {
		t.Fatalf("after the first copy let go: ok %v, err %v", ok, err)
	}
}

// #3953: work passed to a leader is taken once, even by two copies asking
// at once, oldest first, as it was passed, and only when due; the
// repositories with work waiting are listed, and old work is dropped.
func TestHandoffsTakenOnce(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	a, b := openTest(t, url), openTest(t, url)
	ctx := context.Background()
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	const n = 20
	for i := range n {
		h := Handoff{Repo: "Acme/App", Kind: HandoffCheck, PR: i + 1, FromEvent: i%2 == 0, Force: i == 3, Created: now.Add(-time.Minute)}
		if err := a.HandOff(ctx, h, now); err != nil {
			t.Fatal(err)
		}
	}
	body := []byte(`{"action":"opened"}`)
	if err := a.HandOff(ctx, Handoff{Repo: "acme/web", Kind: HandoffWebhook, Event: "pull_request", Delivery: "d-1", Body: body, Tries: 2, Created: now}, now); err != nil {
		t.Fatal(err)
	}
	if err := a.HandOff(ctx, Handoff{Repo: "acme/app", Kind: HandoffCheck, PR: 99, Created: now}, now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	waiting, err := b.HandoffRepos(ctx, now.Add(-10*time.Second), now, 10)
	if err != nil || len(waiting) != 1 || waiting[0] != "acme/app" {
		t.Fatalf("waiting repositories %v (err %v), want only acme/app (acme/web's work is new)", waiting, err)
	}
	var mu sync.Mutex
	var got []Handoff
	var wg sync.WaitGroup
	for _, db := range []*DB{a, b, a, b} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				list, err := db.TakeHandoffs(ctx, []string{"ACME/app"}, now, 3)
				if err != nil {
					t.Error(err)
					return
				}
				if len(list) == 0 {
					return
				}
				for i := 1; i < len(list); i++ {
					if list[i].ID < list[i-1].ID {
						t.Errorf("not oldest first: %d before %d", list[i-1].ID, list[i].ID)
					}
				}
				mu.Lock()
				got = append(got, list...)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	seen := map[int]bool{}
	for _, h := range got {
		if seen[h.PR] {
			t.Fatalf("#%d taken twice", h.PR)
		}
		seen[h.PR] = true
		if h.Repo != "Acme/App" || h.Kind != HandoffCheck || h.FromEvent != (h.PR%2 == 1) || h.Force != (h.PR == 4) {
			t.Fatalf("taken %+v", h)
		}
	}
	if len(got) != n {
		t.Fatalf("took %d, want %d (not #99, due later)", len(got), n)
	}
	list, err := a.TakeHandoffs(ctx, []string{"acme/web"}, now, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("acme/web: %+v, %v", list, err)
	}
	if h := list[0]; h.Event != "pull_request" || h.Delivery != "d-1" || string(h.Body) != string(body) || h.Tries != 2 || !h.Created.Equal(now) {
		t.Fatalf("delivery taken as %+v", h)
	}
	if dropped, err := a.DropOldHandoffs(ctx, now.Add(time.Second)); err != nil || dropped != 1 {
		t.Fatalf("dropped %d (err %v), want #99", dropped, err)
	}
	if list, _ := a.TakeHandoffs(ctx, []string{"acme/app"}, now.Add(time.Hour), 10); len(list) != 0 {
		t.Fatalf("left after dropping: %+v", list)
	}
}

// #3953: passing work notifies HandoffChannel with the repository's
// lower-case name, on the connection that also hears offers.
func TestListenHandoffs(t *testing.T) {
	t.Parallel()
	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	got := make(chan [2]string, 4)
	connected := make(chan struct{}, 4)
	go Listen(ctx, db.pool.Config().ConnString(), []string{OfferChannel, HandoffChannel}, func(ch, p string) { got <- [2]string{ch, p} }, func() { connected <- struct{}{} }, func(error) {})
	select {
	case <-connected:
	case <-time.After(10 * time.Second):
		t.Fatal("not listening")
	}
	if err := db.HandOff(ctx, Handoff{Repo: "Acme/App", Kind: HandoffCheck, PR: 1}, time.Now()); err != nil {
		t.Fatal(err)
	}
	db.NotifyOffer(ctx, "Acme/Other", "w-none")
	for _, want := range [][2]string{{HandoffChannel, "acme/app"}, {OfferChannel, "acme/other"}} {
		select {
		case p := <-got:
			if p != want {
				t.Fatalf("notification %v, want %v", p, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no notification %v", want)
		}
	}
}
