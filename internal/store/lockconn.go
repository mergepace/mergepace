package store

// The lock connection's life (repoLocks, dispatch.go): when it is opened,
// kept, and closed. Opening one costs the database a new process, a TLS
// handshake and a password check, which it can least afford while it is
// busy, so a copy keeps the one it has between tries and, when one is
// refused, waits longer each time before it asks again.

import (
	"context"
	"fmt"
	"math/rand/v2"
	"time"
)

const (
	// lockIdle is how long the lock connection stays open with no lock
	// held and nobody asking for one: longer than the longest wait between
	// two tries of a background loop (Spread of AloneEvery), so a copy that
	// waits its turn asks on one connection, and short enough that a
	// scale-to-zero database can sleep (the pool's idle time, Open).
	lockIdle = time.Minute
	// lockRetryFirst and lockRetryMost are the waits after the first refused
	// connection and at most; each refusal in between doubles it.
	lockRetryFirst = time.Second
	lockRetryMost  = 15 * time.Second
)

// open opens the lock connection when there is none. It opens none, and
// gives an error at once, when ctx has ended (the call waited its time out
// behind another one) or while the wait after a refused connection lasts.
// l.mu must be held.
func (l *repoLocks) open(ctx context.Context, db *DB) error {
	if l.conn != nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("connecting for the lock: %w", err)
	}
	if time.Now().Before(l.dialAfter) {
		return fmt.Errorf("connecting for the lock: waiting before trying again after: %w", l.dialErr)
	}
	conn, err := l.dial(ctx, db)
	if err != nil {
		wait := lockRetryMost
		if l.dialFails < 4 { // lockRetryFirst doubled 4 times is past lockRetryMost
			wait = lockRetryFirst << l.dialFails
		}
		l.dialFails++
		// Between half the wait and all of it, so copies the database
		// refused together don't come back together.
		l.dialAfter = time.Now().Add(wait/2 + rand.N(wait/2))
		l.dialErr = err
		return fmt.Errorf("connecting for the lock: %w", err)
	}
	l.conn, l.dialFails, l.dialAfter, l.dialErr = conn, 0, time.Time{}, nil
	return nil
}

// rest is called when a caller is done with the connection: with no lock
// held on it, it is closed after lockIdle unless somebody uses it before
// then (at once after stop). l.mu must be held.
func (l *repoLocks) rest() {
	if len(l.held) > 0 || l.conn == nil {
		return
	}
	if l.stopped {
		l.closeConn()
		return
	}
	l.rests++
	n := l.rests
	if l.idle != nil {
		l.idle.Stop()
	}
	l.idle = time.AfterFunc(lockIdle, func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		// A later rest has its own timer.
		if l.rests == n && len(l.held) == 0 {
			l.closeConn()
		}
	})
}

// stop closes the connection now when no lock is held on it, and from then
// on as soon as the last lock is let go: the server is stopping.
func (l *repoLocks) stop() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.stopped = true
	if l.idle != nil {
		l.idle.Stop()
	}
	l.dropClosed()
	l.rest()
}
