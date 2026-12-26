package store

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

// made is how many lock connections c has opened.
func (c *copyDB) made() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.conns)
}

// last is the newest lock connection c opened.
func (c *copyDB) last() *pgConn {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.conns[len(c.conns)-1]
}

// A copy that keeps asking for a lock another copy holds asks on one
// connection: it doesn't open and close one for each try, which is what a
// busy database can least afford.
func TestLockConnKeptBetweenTries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pg := &fakePG{owner: map[int64]*pgConn{}}
		a, b := pg.copy(t), pg.copy(t)
		ctx := context.Background()
		held, ok, err := a.db.trySessionLock(ctx, LoopLockKey("sweep"))
		if err != nil || !ok {
			t.Fatalf("copy a's lock: %v, %v", ok, err)
		}
		for range 10 {
			if _, ok, err := b.db.trySessionLock(ctx, LoopLockKey("sweep")); err != nil || ok {
				t.Fatalf("copy b's try: %v, %v, want not taken", ok, err)
			}
			time.Sleep(AloneEvery * 3 / 2) // the longest wait between two tries
		}
		if n := b.made(); n != 1 {
			t.Fatalf("copy b opened %d connections for 10 tries, want 1", n)
		}
		held.Unlock()
		if _, ok, err := a.db.trySessionLock(ctx, LoopLockKey("sweep")); err != nil || !ok || a.made() != 1 {
			t.Fatalf("taking it again: %v, %v on %d connections, want 1", ok, err, a.made())
		}
	})
}

// Once nothing uses it for lockIdle, the connection is closed, so a
// scale-to-zero database can sleep; while a lock is held it never is.
func TestLockConnClosedWhenIdle(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pg := &fakePG{owner: map[int64]*pgConn{}}
		a := pg.copy(t)
		ctx := context.Background()
		first, ok, err := a.db.trySessionLock(ctx, RepoLockKey("acme/a"))
		if err != nil || !ok {
			t.Fatalf("lock: %v, %v", ok, err)
		}
		first.Unlock()
		time.Sleep(lockIdle / 2)
		second, ok, err := a.db.trySessionLock(ctx, RepoLockKey("acme/a"))
		if err != nil || !ok {
			t.Fatalf("second lock: %v, %v", ok, err)
		}
		time.Sleep(3 * lockIdle)
		synctest.Wait()
		if a.last().IsClosed() || !second.Held() {
			t.Fatal("the connection was closed while a lock was held on it")
		}
		second.Unlock()
		time.Sleep(lockIdle + time.Second)
		synctest.Wait()
		if !a.last().IsClosed() {
			t.Fatal("the connection is still open after a quiet lockIdle")
		}
		if n := a.made(); n != 1 {
			t.Fatalf("%d connections, want 1", n)
		}
	})
}

// A connection that died while no lock was held on it is replaced within
// the same call, as when each call opened its own.
func TestLockConnReplacedWhenDead(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pg := &fakePG{owner: map[int64]*pgConn{}}
		a := pg.copy(t)
		ctx := context.Background()
		l, ok, err := a.db.trySessionLock(ctx, RepoLockKey("acme/a"))
		if err != nil || !ok {
			t.Fatalf("lock: %v, %v", ok, err)
		}
		l.Unlock()
		pg.kill(&a.conns, &a.mu)
		l, ok, err = a.db.trySessionLock(ctx, RepoLockKey("acme/a"))
		if err != nil || !ok || !l.Held() || a.made() != 2 {
			t.Fatalf("after the idle connection died: %v, %v on %d connections, want the lock on a second", ok, err, a.made())
		}
	})
}

// After a refused connection, tries fail at once without another one until
// a wait is over; the wait grows, and a connection that works ends it.
func TestLockConnWaitsAfterRefusal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pg := &fakePG{owner: map[int64]*pgConn{}}
		a := pg.copy(t)
		l := a.db.lockState()
		inner, dials := l.connect, 0
		l.connect = func(ctx context.Context) (lockConn, error) {
			dials++
			return inner(ctx)
		}
		ctx := context.Background()
		a.refuse.Store(true)
		for range 20 {
			if _, ok, err := a.db.trySessionLock(ctx, RepoLockKey("acme/a")); err == nil || ok {
				t.Fatalf("a refused connection: %v, %v, want an error", ok, err)
			}
		}
		if dials != 1 {
			t.Fatalf("%d connections tried at once, want 1", dials)
		}
		for range 300 {
			time.Sleep(time.Second)
			_, _, _ = a.db.trySessionLock(ctx, RepoLockKey("acme/a"))
		}
		// Every lockRetryMost at the slowest, half that at the quickest.
		if least, most := 300/int(lockRetryMost/time.Second), 2*300/int(lockRetryMost/time.Second)+6; dials < least || dials > most {
			t.Fatalf("%d connections tried in 5 minutes, want %d to %d", dials, least, most)
		}
		a.refuse.Store(false)
		time.Sleep(lockRetryMost)
		if _, ok, err := a.db.trySessionLock(ctx, RepoLockKey("acme/a")); err != nil || !ok {
			t.Fatalf("once it answers again: %v, %v", ok, err)
		}
		if l.dialFails != 0 {
			t.Fatalf("%d failures kept after a connection that works", l.dialFails)
		}
	})
}

// A call whose time ran out waiting for another call opens no connection,
// and doesn't count as the database refusing one.
func TestLockConnNotOpenedOutOfTime(t *testing.T) {
	t.Parallel()
	pg := &fakePG{owner: map[int64]*pgConn{}}
	a := pg.copy(t)
	l := a.db.lockState()
	ctx, cancel := context.WithDeadline(context.Background(), time.Unix(1, 0))
	defer cancel()
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.open(ctx, a.db); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("out of time: %v, want the deadline", err)
	}
	if a.made() != 0 || l.dialFails != 0 {
		t.Fatalf("%d connections, %d failures, want none", a.made(), l.dialFails)
	}
}

// Closing the DB closes an idle lock connection at once, and one still in
// use as soon as its last lock is let go.
func TestLockConnClosedWithDB(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		pg := &fakePG{owner: map[int64]*pgConn{}}
		idle, busy := pg.copy(t), pg.copy(t)
		ctx := context.Background()
		x, _, err := idle.db.trySessionLock(ctx, RepoLockKey("acme/a"))
		if err != nil {
			t.Fatal(err)
		}
		x.Unlock()
		y, _, err := busy.db.trySessionLock(ctx, RepoLockKey("acme/b"))
		if err != nil {
			t.Fatal(err)
		}
		idle.db.lockState().stop()
		busy.db.lockState().stop()
		if !idle.last().IsClosed() || busy.last().IsClosed() || !y.Held() {
			t.Fatal("want the idle connection closed and the busy one open")
		}
		y.Unlock()
		if !busy.last().IsClosed() {
			t.Fatal("the last lock was let go and its connection is still open")
		}
	})
}
