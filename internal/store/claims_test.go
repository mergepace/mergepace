package store

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mergepace/mergepace/internal/testdb"
)

// claimCopies are n server copies on one new database, holding both kinds
// of lock when both is true.
func claimCopies(t *testing.T, n int, both bool) []*DB {
	t.Helper()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	out := make([]*DB, n)
	for i := range out {
		out[i] = openTest(t, url)
	}
	setBoth(t, out[0], both)
	return out
}

// setBoth makes the copies of db's database hold both kinds of lock, or
// only claims.
func setBoth(t *testing.T, db *DB, both bool) {
	t.Helper()
	q := `UPDATE lock_both SET until = now() - interval '1 minute'`
	if both {
		q = `UPDATE lock_both SET until = now() + interval '1 hour'`
	}
	if _, err := db.pool.Exec(context.Background(), q); err != nil {
		t.Fatal(err)
	}
}

// Many copies asking at once: exactly one gets it, and once it lets go
// another can.
func TestClaimTakenByOneCopy(t *testing.T) {
	t.Parallel()
	for _, both := range []bool{false, true} {
		dbs := claimCopies(t, 4, both)
		ctx := context.Background()
		var mu sync.Mutex
		var got []*RepoLock
		var wg sync.WaitGroup
		for _, db := range dbs {
			for range 3 {
				wg.Go(func() {
					l, ok, err := db.TryRepoLock(ctx, "acme/app")
					if err != nil {
						t.Errorf("asking: %v", err)
					}
					if ok {
						mu.Lock()
						got = append(got, l)
						mu.Unlock()
					}
				})
			}
		}
		wg.Wait()
		if len(got) != 1 || !got[0].Held() || !got[0].Alive(ctx) {
			t.Fatalf("both=%v: %d copies hold the lock, want 1", both, len(got))
		}
		got[0].Unlock()
		got[0].Unlock() // again: nothing
		if got[0].Held() || got[0].Alive(ctx) {
			t.Fatal("a lock let go says it is held")
		}
		for _, db := range dbs {
			l, ok, err := db.TryRepoLock(ctx, "ACME/App")
			if err != nil || !ok {
				t.Fatalf("both=%v: after it was let go: %v, %v", both, ok, err)
			}
			l.Unlock()
		}
	}
}

// A copy that stopped without letting go keeps its locks until its session
// ends; then another copy takes them, and the first one's are gone for good:
// a late renewal doesn't bring them back.
func TestClaimEndsWithItsSession(t *testing.T) {
	t.Parallel()
	dbs := claimCopies(t, 2, false)
	a, b := dbs[0], dbs[1]
	ctx := context.Background()
	old, ok, err := a.TryLeadLock(ctx, "acme/app")
	if err != nil || !ok {
		t.Fatalf("copy a: %v, %v", ok, err)
	}
	if _, ok, err := b.TryLeadLock(ctx, "acme/app"); err != nil || ok {
		t.Fatalf("copy b while a runs: %v, %v", ok, err)
	}
	if _, err := a.pool.Exec(ctx, `UPDATE lock_sessions SET expires = now() - interval '1 second'
		WHERE id IN (SELECT session FROM copy_locks)`); err != nil {
		t.Fatal(err)
	}
	l, ok, err := b.TryLeadLock(ctx, "acme/app")
	if err != nil || !ok || !l.Held() {
		t.Fatalf("copy b once a's session ended: %v, %v", ok, err)
	}
	if old.Alive(ctx) || old.Held() {
		t.Fatal("copy a still holds a lock copy b took")
	}
	old.Unlock() // must not let go of b's
	if !l.Alive(ctx) {
		t.Fatal("copy a's unlock let go of copy b's lock")
	}
	// Copy a goes on with a new session.
	other, ok, err := a.TryLeadLock(ctx, "acme/other")
	if err != nil || !ok || !other.Alive(ctx) {
		t.Fatalf("copy a after it lost its session: %v, %v", ok, err)
	}
}

// An ended session that nobody took over from can't be renewed either.
func TestClaimEndedSessionNotRenewed(t *testing.T) {
	t.Parallel()
	a := claimCopies(t, 1, false)[0]
	ctx := context.Background()
	l, ok, err := a.TryRepoLock(ctx, "acme/app")
	if err != nil || !ok {
		t.Fatalf("lock: %v, %v", ok, err)
	}
	if _, err := a.pool.Exec(ctx, `UPDATE lock_sessions SET expires = now() - interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if l.Alive(ctx) || l.Held() {
		t.Fatal("a lock is held on a session that ended")
	}
}

// Holding only claims takes no connection between calls, and closing the DB
// lets go of every lock at once.
func TestClaimsHoldNoConnection(t *testing.T) {
	t.Parallel()
	dbs := claimCopies(t, 2, false)
	ctx := context.Background()
	for _, r := range []string{"acme/a", "acme/b", "acme/c"} {
		if _, ok, err := dbs[0].TryRepoLock(ctx, r); err != nil || !ok {
			t.Fatalf("lock %s: %v, %v", r, ok, err)
		}
	}
	if n := dbs[0].pool.p.Stat().AcquiredConns(); n != 0 {
		t.Fatalf("%d pool connections held by locks", n)
	}
	if l := dbs[0].repoLocks.Load(); l != nil && l.conn != nil {
		t.Fatal("a lock connection is open with claims only")
	}
	dbs[0].Close()
	if _, ok, err := dbs[1].TryRepoLock(ctx, "acme/b"); err != nil || !ok {
		t.Fatalf("after the other copy closed: %v, %v", ok, err)
	}
}

// During an update an old copy (advisory locks) and a new one never both
// hold a lock, whichever asked first.
func TestClaimAndOldCopyExclude(t *testing.T) {
	t.Parallel()
	dbs := claimCopies(t, 2, true)
	old, now := dbs[0], dbs[1]
	ctx := context.Background()
	key := RepoLockKey("acme/app")
	o, ok, err := old.trySessionLock(ctx, key)
	if err != nil || !ok {
		t.Fatalf("old copy: %v, %v", ok, err)
	}
	if _, ok, err := now.TryRepoLock(ctx, "acme/app"); err != nil || ok {
		t.Fatalf("new copy while the old one holds it: %v, %v", ok, err)
	}
	o.Unlock()
	n, ok, err := now.TryRepoLock(ctx, "acme/app")
	if err != nil || !ok {
		t.Fatalf("new copy once the old one let go: %v, %v", ok, err)
	}
	if _, ok, err := old.trySessionLock(ctx, key); err != nil || ok {
		t.Fatalf("old copy while the new one holds it: %v, %v", ok, err)
	}
	n.Unlock()
	if o, ok, err = old.trySessionLock(ctx, key); err != nil || !ok {
		t.Fatalf("old copy once the new one let go: %v, %v", ok, err)
	}
	o.Unlock()
}

// Once no old copy runs and the hour is over, the old kind is dropped; when
// an old copy shows up again, it is taken again, and a lock the old copy got
// first is given up here.
func TestClaimBothFollowsOldCopies(t *testing.T) {
	t.Parallel()
	dbs := claimCopies(t, 2, true)
	old, now := dbs[0], dbs[1]
	ctx := context.Background()
	keep, _, err := now.TryRepoLock(ctx, "acme/keep")
	if err != nil {
		t.Fatal(err)
	}
	lose, _, err := now.TryRepoLock(ctx, "acme/lose")
	if err != nil {
		t.Fatal(err)
	}
	setBoth(t, now, false)
	now.claimState().renew(ctx)
	if !keep.Held() || !lose.Held() || now.repoLocks.Load().conn != nil && len(now.repoLocks.Load().held) > 0 {
		t.Fatal("want both claims kept and the advisory locks let go")
	}
	// A copy of the version before starts: it says it is alive as that
	// version does, and takes a lock.
	if _, err := old.pool.Exec(ctx, `INSERT INTO worker_copies (copy, seen) VALUES ('c-old', now())`); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := old.trySessionLock(ctx, RepoLockKey("acme/lose")); err != nil || !ok {
		t.Fatalf("old copy: %v, %v", ok, err)
	}
	now.claimState().renew(ctx)
	if lose.Held() {
		t.Fatal("this copy still holds a lock an old copy holds")
	}
	if !keep.Held() {
		t.Fatal("this copy gave up a lock no old copy holds")
	}
	if _, ok, err := old.trySessionLock(ctx, RepoLockKey("acme/keep")); err != nil || ok {
		t.Fatalf("the old copy takes a lock this copy holds: %v, %v", ok, err)
	}
	// New copies mark themselves, so they never count as old ones.
	if err := now.SeeCopy(ctx, "c-new", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := old.pool.Exec(ctx, `DELETE FROM worker_copies WHERE copy = 'c-old'`); err != nil {
		t.Fatal(err)
	}
	if both, err := now.bothLocks(ctx); err != nil || both {
		t.Fatalf("both kinds wanted with only new copies: %v, %v", both, err)
	}
}

// The repository's rename lock: one copy after the other, other
// repositories not waiting, and the context's end given back.
func TestLockRename(t *testing.T) {
	t.Parallel()
	for _, both := range []bool{false, true} {
		dbs := claimCopies(t, 2, both)
		a, b := dbs[0], dbs[1]
		ctx := context.Background()
		unlock, err := a.LockRename(ctx, "github.com", "42")
		if err != nil {
			t.Fatal(err)
		}
		other, err := b.LockRename(ctx, "github.com", "43")
		if err != nil {
			t.Fatalf("another repository: %v", err)
		}
		other()
		took := make(chan error, 1)
		go func() {
			u, err := b.LockRename(ctx, "github.com", "42")
			if err == nil {
				u()
			}
			took <- err
		}()
		unlock()
		unlock()
		if err := <-took; err != nil {
			t.Fatalf("both=%v: once it was let go: %v", both, err)
		}
	}
}

// A rename lock held elsewhere until the context ended gives the context's
// error, and so does a context already ended.
func TestLockRenameContextEnds(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeClaims{sessions: map[string]time.Time{}, locks: map[int64]string{}}
		a, b := f.copyDB(), f.copyDB()
		defer a.claimState().stop()
		defer b.claimState().stop()
		if _, err := a.LockRename(context.Background(), "github.com", "42"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
		defer cancel()
		for range 2 {
			if _, err := b.LockRename(ctx, "GitHub.com", "42"); !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("%v, want the deadline", err)
			}
		}
	})
}

// The smallest hosted databases allow about 25 connections. Three server
// copies and the one a deploy adds, each with every pool connection busy,
// its listener on and many locks held, stay at 5 each: 20.
func TestConnectionsOfFourCopies(t *testing.T) {
	t.Parallel()
	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	// Every connection a copy dials (its pool, its locks and its listener)
	// goes through one counter, so the test counts what the copies hold. The
	// server's own list (pg_stat_activity) also shows a backend for a moment
	// after its client closed it, which once made 21 of 20.
	var live liveConns
	dbs := make([]*DB, 4)
	for i := range dbs {
		db, err := openWith(context.Background(), url, live.dial(fmt.Sprint(i)))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(db.Close)
		dbs[i] = db
	}
	setBoth(t, dbs[0], false)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for i, db := range dbs {
		for j := range 20 {
			if _, ok, err := db.TryRepoLock(ctx, fmt.Sprintf("acme/repo-%d-%d", i, j)); err != nil || !ok {
				t.Fatalf("lock: %v, %v", ok, err)
			}
		}
		unlock, err := db.LockRename(ctx, "github.com", fmt.Sprint(i))
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		on := make(chan struct{})
		var once sync.Once
		go func() {
			cfg := db.pool.p.Config().ConnConfig
			listenOnce(ctx, cfg, []string{HandoffChannel}, func(string, string) {}, func() { once.Do(func() { close(on) }) }, func() {}) //nolint:errcheck // ends with the test
		}()
		<-on
		for range db.pool.p.Config().MaxConns {
			tx, err := db.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background()) //nolint:errcheck
		}
	}
	total := 0
	for i := range dbs {
		n := live.count(fmt.Sprint(i))
		if n > 5 {
			t.Errorf("server copy %d uses %d connections, want at most 5", i, n)
		}
		total += n
	}
	if total > 20 {
		t.Fatalf("four server copies use %d connections, want at most 20", total)
	}
	t.Logf("%d connections", total)
}

// liveConns counts the connections dialled through it that aren't closed,
// by the name of the copy that dialled them.
type liveConns struct {
	mu sync.Mutex
	n  map[string]int
}

func (l *liveConns) count(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.n[name]
}

func (l *liveConns) dial(name string) pgconn.DialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		c, err := (&net.Dialer{KeepAlive: 5 * time.Minute}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		l.mu.Lock()
		if l.n == nil {
			l.n = map[string]int{}
		}
		l.n[name]++
		l.mu.Unlock()
		return &countedConn{Conn: c, done: sync.OnceFunc(func() {
			l.mu.Lock()
			l.n[name]--
			l.mu.Unlock()
		})}, nil
	}
}

type countedConn struct {
	net.Conn
	done func()
}

func (c *countedConn) Close() error { c.done(); return c.Conn.Close() }

// fakeClaims is the claims' database in memory, on the test's clock.
type fakeClaims struct {
	mu       sync.Mutex
	sessions map[string]time.Time
	locks    map[int64]string
	down     bool
	crash    bool // the next renewal panics
	renews   int
}

func (f *fakeClaims) call() error {
	if f.down {
		return errors.New("database down")
	}
	return nil
}

func (f *fakeClaims) openSession(_ context.Context, id string, ttl time.Duration) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(); err != nil {
		return err
	}
	f.sessions[id] = time.Now().Add(ttl)
	return nil
}

func (f *fakeClaims) renewSession(_ context.Context, id string, ttl time.Duration) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renews++
	if f.crash {
		f.crash = false
		panic("renewal")
	}
	if err := f.call(); err != nil {
		return false, err
	}
	if !f.sessions[id].After(time.Now()) {
		return false, nil
	}
	f.sessions[id] = time.Now().Add(ttl)
	return true, nil
}

func (f *fakeClaims) takeClaim(_ context.Context, key int64, session string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.call(); err != nil {
		return false, err
	}
	if s, ok := f.locks[key]; ok && s != session && f.sessions[s].After(time.Now()) {
		return false, nil
	}
	f.locks[key] = session
	return true, nil
}

func (f *fakeClaims) dropClaim(_ context.Context, key int64, session string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.locks[key] == session {
		delete(f.locks, key)
	}
	return f.call()
}

func (f *fakeClaims) endSession(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.sessions, id)
	return f.call()
}

func (f *fakeClaims) bothLocks(context.Context) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return false, f.call()
}

func (f *fakeClaims) copyDB() *DB {
	db := &DB{}
	db.claims.Store(newClaims(f, nil))
	return db
}

// A copy that runs keeps its locks for hours; one that can't reach the
// database stops counting them as held before another copy may take them.
func TestClaimKeptWhileRunningAndLostInTime(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeClaims{sessions: map[string]time.Time{}, locks: map[int64]string{}}
		a, b := f.copyDB(), f.copyDB()
		ctx := context.Background()
		l, ok, err := a.TryLeadLock(ctx, "acme/app")
		if err != nil || !ok {
			t.Fatalf("lock: %v, %v", ok, err)
		}
		time.Sleep(3 * time.Hour)
		if !l.Held() {
			t.Fatal("a running copy lost its lock")
		}
		f.mu.Lock()
		f.down = true
		f.mu.Unlock()
		lostAt := time.Duration(0)
		start := time.Now()
		for l.Held() {
			time.Sleep(time.Second)
			lostAt = time.Since(start)
		}
		if lostAt > claimTTL-claimMargin+time.Second {
			t.Fatalf("held for %v without the database, want at most %v", lostAt, claimTTL-claimMargin)
		}
		f.mu.Lock()
		f.down = false
		f.mu.Unlock()
		if l.Alive(ctx) {
			t.Fatal("a lock came back after it was lost")
		}
		time.Sleep(claimTTL)
		if _, ok, err := b.TryLeadLock(ctx, "acme/app"); err != nil || !ok {
			t.Fatalf("another copy a minute later: %v, %v", ok, err)
		}
		a.claimState().stop()
		b.claimState().stop()
	})
}

// A renewal that panics doesn't stop the server, and the next one keeps the
// lock.
func TestClaimRenewalPanics(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeClaims{sessions: map[string]time.Time{}, locks: map[int64]string{}, crash: true}
		a := f.copyDB()
		l, ok, err := a.TryLeadLock(context.Background(), "acme/app")
		if err != nil || !ok {
			t.Fatalf("lock: %v, %v", ok, err)
		}
		time.Sleep(time.Hour)
		synctest.Wait()
		if !l.Held() {
			t.Error("the lock was lost: no renewal came after the one that panicked")
		}
		a.claimState().stop()
	})
}

// With no lock held, a copy asks the database nothing, so one that is idle
// lets a scale-to-zero database sleep.
func TestClaimsQuietWithNoLock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeClaims{sessions: map[string]time.Time{}, locks: map[int64]string{}}
		a := f.copyDB()
		l, _, err := a.TryRepoLock(context.Background(), "acme/app")
		if err != nil {
			t.Fatal(err)
		}
		l.Unlock()
		time.Sleep(claimTTL)
		synctest.Wait()
		f.mu.Lock()
		before := f.renews
		f.mu.Unlock()
		time.Sleep(time.Hour)
		synctest.Wait()
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.renews != before {
			t.Fatalf("%d renewals with no lock held", f.renews-before)
		}
	})
}
