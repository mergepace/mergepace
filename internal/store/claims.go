package store

// The locks one server copy at a time holds: a repository's dispatcher run,
// its leader, one pull request's check, a stats refresh, a settings
// recheck, a rename. Each is a row (copy_locks) under the copy's session
// (lock_sessions), which the copy renews while it holds any. So a copy
// needs no database connection of its own to keep its locks, and they work
// through a connection pooler.
//
// A session that ended (its copy stopped, or couldn't reach the database
// for claimTTL) is deleted with all its locks by the next copy that asks
// for one of them, and never comes back: the copy that finds its session
// gone has lost every lock, and starts a new session. A copy counts its
// locks as lost claimMargin before the database does, on its own clock from
// before each renewal was sent, so it stops acting before another copy can
// start, even while the database can't be reached.
//
// Versions before this one used advisory locks on an open connection.
// While a copy of one may run (bothLocks), each lock here is taken as an
// advisory lock too (repoLocks), so the two versions exclude each other
// during an update, or a move back.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/mergepace/mergepace/internal/safe"
)

const (
	// claimTTL is how long a session lives past its last renewal: how long
	// after a copy dies another one can take its locks.
	claimTTL = time.Minute
	// claimEvery is how often a copy holding a lock renews its session: a
	// few tries may fail before it ends.
	claimEvery = 15 * time.Second
	// claimMargin is how long before its session ends a copy stops counting
	// its locks as held.
	claimMargin = 10 * time.Second
)

// claimDB is what claims need of the database: a *DB, or a fake in tests.
type claimDB interface {
	openSession(ctx context.Context, id string, ttl time.Duration) error
	// renewSession is false when the session ended.
	renewSession(ctx context.Context, id string, ttl time.Duration) (bool, error)
	endSession(ctx context.Context, id string) error
	// takeClaim is false when a session that hasn't ended holds key.
	takeClaim(ctx context.Context, key int64, session string) (bool, error)
	dropClaim(ctx context.Context, key int64, session string) error
	// bothLocks says whether advisory locks are taken too.
	bothLocks(ctx context.Context) (bool, error)
}

// claims are the locks of one DB. No database call is made while mu is
// held; turn (a mutex a context can leave) keeps the calls about the
// session one at a time.
type claims struct {
	db   claimDB
	old  *DB // whose advisory locks are taken too; nil in tests without them
	turn chan struct{}

	mu      sync.Mutex
	session string    // "" for none
	until   time.Time // when this copy stops counting the session as its own
	held    map[int64]*RepoLock
	asking  map[int64]bool // keys being taken or let go of here
	left    map[int64]bool // rows to delete: letting go failed, or a take's answer was lost
	both    bool
	timer   *time.Timer
	stopped bool
}

// RepoLock is one lock of this copy, from TryRepoLock and the other Try…
// functions.
type RepoLock struct {
	c       *claims
	key     int64
	session string
	old     *sessionLock // the advisory lock beside it, or nil (c.mu)
	once    sync.Once
}

var errClaimsStopped = errors.New("the database is closing")

func newClaims(db claimDB, old *DB) *claims {
	return &claims{db: db, old: old, turn: make(chan struct{}, 1),
		held: map[int64]*RepoLock{}, asking: map[int64]bool{}, left: map[int64]bool{}}
}

// claimState is db's claims, made by the first lock taken.
func (db *DB) claimState() *claims {
	if c := db.claims.Load(); c != nil {
		return c
	}
	db.claims.CompareAndSwap(nil, newClaims(db, db))
	return db.claims.Load()
}

// tryLock takes lock key without waiting: ok is false, with no error, when
// it is held, by this copy or another. The whole call takes at most
// lockTimeout, and cancelling ctx once it has begun doesn't cut its
// database calls short: pgx closes a connection whose query is cancelled.
func (db *DB) tryLock(ctx context.Context, key int64) (*RepoLock, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockTimeout)
	defer cancel()
	return db.claimState().try(qctx, key)
}

func (c *claims) try(ctx context.Context, key int64) (_ *RepoLock, ok bool, err error) {
	c.mu.Lock()
	if c.stopped {
		c.mu.Unlock()
		return nil, false, errClaimsStopped
	}
	c.dropLostLocked()
	if c.held[key] != nil || c.asking[key] {
		c.mu.Unlock()
		return nil, false, nil
	}
	c.asking[key] = true
	c.mu.Unlock()
	k := &RepoLock{c: c, key: key}
	defer func() {
		c.mu.Lock()
		delete(c.asking, key)
		if ok {
			// What was asked for may be out of date by now: the session
			// ended meanwhile, or an old copy showed up.
			if ok = k.session == c.session && !c.stopped && (!c.both || k.old != nil || c.old == nil); ok {
				c.held[key] = k
				delete(c.left, key)
			} else {
				c.left[key] = true
			}
		}
		c.mu.Unlock()
		if !ok && k.old != nil {
			k.old.Unlock()
		}
	}()
	session, both, err := c.open(ctx)
	if err != nil {
		return nil, false, err
	}
	k.session = session
	if both && c.old != nil {
		if k.old, ok, err = c.old.trySessionLock(ctx, key); err != nil || !ok {
			return nil, false, err
		}
	}
	ok, err = c.db.takeClaim(ctx, key, session)
	if err != nil {
		c.mu.Lock()
		c.left[key] = true // it may have been taken all the same
		c.mu.Unlock()
		return nil, false, fmt.Errorf("asking for the lock: %w", err)
	}
	return k, ok, nil
}

// myTurn waits for the calls about the session before this one.
func (c *claims) myTurn(ctx context.Context) error {
	select {
	case c.turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// open is the copy's session, started when it has none, and whether
// advisory locks are taken too.
func (c *claims) open(ctx context.Context) (session string, both bool, err error) {
	if err := c.myTurn(ctx); err != nil {
		return "", false, fmt.Errorf("asking for the lock: %w", err)
	}
	defer func() { <-c.turn }()
	c.mu.Lock()
	c.dropLostLocked()
	session, both = c.session, c.both
	c.mu.Unlock()
	if session != "" {
		return session, both, nil
	}
	if both, err = c.db.bothLocks(ctx); err != nil {
		return "", false, fmt.Errorf("asking for the lock: %w", err)
	}
	var b [12]byte
	rand.Read(b[:]) //nolint:errcheck // it never fails
	session = hex.EncodeToString(b[:])
	sent := time.Now()
	if err := c.db.openSession(ctx, session, claimTTL); err != nil {
		return "", false, fmt.Errorf("asking for the lock: %w", err)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped {
		return "", false, errClaimsStopped
	}
	c.session, c.both, c.until = session, both, sent.Add(claimTTL-claimMargin)
	clear(c.left) // rows of an ended session go with it
	c.nextLocked()
	return session, both, nil
}

// nextLocked sets the next renewal. c.mu must be held.
func (c *claims) nextLocked() {
	if c.timer != nil {
		c.timer.Stop()
	}
	if c.stopped || c.session == "" {
		return
	}
	c.timer = time.AfterFunc(claimEvery, func() {
		ctx, cancel := context.WithTimeout(context.Background(), claimEvery)
		defer cancel()
		if safe.Do("lock renewal", func() { c.renew(ctx) }) {
			c.mu.Lock()
			c.nextLocked()
			c.mu.Unlock()
		}
	})
}

// dropLostLocked forgets the session, and every lock with it, once this
// copy can't count it as its own any more. c.mu must be held.
func (c *claims) dropLostLocked() {
	if c.session != "" && !time.Now().Before(c.until) {
		c.loseLocked()
	}
}

// loseLocked forgets the session and its locks, and lets go of their
// advisory locks, if any. c.mu must be held.
func (c *claims) loseLocked() {
	c.session = ""
	for _, k := range c.held {
		if k.old != nil {
			safe.Go("lost lock", k.old.Unlock)
		}
	}
	clear(c.held)
	clear(c.left)
}

// renew is one round of keeping the session: with no lock held since the
// last one it is ended, else renewed; then the advisory locks follow
// whether an old copy runs.
func (c *claims) renew(ctx context.Context) {
	if c.idle(ctx) {
		return
	}
	c.touch(ctx)
	c.dropLeft(ctx)
	if both, err := c.db.bothLocks(ctx); err == nil {
		c.follow(ctx, both)
	}
	c.mu.Lock()
	c.dropLostLocked()
	c.nextLocked()
	c.mu.Unlock()
}

// idle ends the session when nothing here needs it, so a copy with no lock
// asks the database nothing.
func (c *claims) idle(ctx context.Context) bool {
	if c.myTurn(ctx) != nil {
		return false
	}
	defer func() { <-c.turn }()
	c.mu.Lock()
	if c.session == "" || len(c.held)+len(c.asking) > 0 {
		none := c.session == ""
		c.mu.Unlock()
		return none
	}
	session := c.session
	c.loseLocked()
	c.mu.Unlock()
	_ = c.db.endSession(ctx, session) // else it ends by itself
	return true
}

// touch renews the session, and says whether the database confirmed it. A
// session the database ended is lost here too.
func (c *claims) touch(ctx context.Context) bool {
	if c.myTurn(ctx) != nil {
		return false
	}
	defer func() { <-c.turn }()
	c.mu.Lock()
	c.dropLostLocked()
	session := c.session
	c.mu.Unlock()
	if session == "" {
		return false
	}
	sent := time.Now()
	ok, err := c.db.renewSession(ctx, session, claimTTL)
	if err != nil {
		return false // tried again until it ends
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !ok {
		if c.session == session {
			c.loseLocked()
		}
		return false
	}
	c.until = sent.Add(claimTTL - claimMargin)
	return true
}

// dropLeft deletes the rows of locks nobody here holds.
func (c *claims) dropLeft(ctx context.Context) {
	c.mu.Lock()
	session := c.session
	var keys []int64
	for k := range c.left {
		if c.held[k] == nil && !c.asking[k] {
			keys = append(keys, k)
			c.asking[k] = true // nobody takes it while its row goes
		}
	}
	c.mu.Unlock()
	for _, k := range keys {
		err := c.db.dropClaim(ctx, k, session)
		c.mu.Lock()
		delete(c.asking, k)
		if err == nil {
			delete(c.left, k)
		}
		c.mu.Unlock()
	}
}

// follow makes the held locks' advisory locks match both: taken when an old
// copy may run, and a lock whose advisory lock an old copy holds, or that
// was lost with its connection, is given up; let go of when none does.
func (c *claims) follow(ctx context.Context, both bool) {
	if c.old == nil {
		return
	}
	c.mu.Lock()
	c.both = both // a try that ends from here on sees it
	var locks []*RepoLock
	for _, k := range c.held {
		locks = append(locks, k)
	}
	c.mu.Unlock()
	for _, k := range locks {
		c.mu.Lock()
		old := k.old
		c.mu.Unlock()
		switch {
		case !both && old != nil:
			c.mu.Lock()
			k.old = nil
			c.mu.Unlock()
			old.Unlock()
		case both && old != nil && !old.Held():
			k.Unlock()
		case both && old == nil:
			got, ok, err := c.old.trySessionLock(ctx, k.key)
			if err != nil || !ok {
				k.Unlock()
				continue
			}
			c.mu.Lock()
			mine := c.held[k.key] == k
			if mine {
				k.old = got
			}
			c.mu.Unlock()
			if !mine {
				got.Unlock()
			}
		}
	}
}

// stop lets go of every lock at once: the server is stopping.
func (c *claims) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), lockTimeout)
	defer cancel()
	mine := c.myTurn(ctx) == nil
	c.mu.Lock()
	session := c.session
	c.stopped = true
	c.loseLocked()
	if c.timer != nil {
		c.timer.Stop()
	}
	c.mu.Unlock()
	if session != "" {
		_ = c.db.endSession(ctx, session) // else it ends by itself
	}
	if mine {
		<-c.turn
	}
}

// Held reports whether the lock is still held, without asking the database.
// A run asks before each thing it does under the lock.
func (k *RepoLock) Held() bool {
	c := k.c
	c.mu.Lock()
	held, old := c.held[k.key] == k && time.Now().Before(c.until), k.old
	c.mu.Unlock()
	return held && (old == nil || old.Held())
}

// Alive reports whether the lock still holds, asking the database (within
// lockTimeout), which also renews it: false when it was let go or lost, or
// the database doesn't answer.
func (k *RepoLock) Alive(ctx context.Context) bool {
	if !k.Held() {
		return false
	}
	qctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), lockTimeout)
	defer cancel()
	return k.c.touch(qctx) && k.Held()
}

// Unlock lets go of the lock, within lockTimeout. Calling it again does
// nothing. A lock already lost is only forgotten.
func (k *RepoLock) Unlock() {
	k.once.Do(func() {
		c := k.c
		c.mu.Lock()
		mine := c.held[k.key] == k
		if mine {
			delete(c.held, k.key)
			c.asking[k.key] = true // nobody here takes it while its row goes
		}
		old := k.old
		c.mu.Unlock()
		if mine {
			ctx, cancel := context.WithTimeout(context.Background(), lockTimeout)
			err := c.db.dropClaim(ctx, k.key, k.session)
			cancel()
			c.mu.Lock()
			delete(c.asking, k.key)
			if err != nil {
				c.left[k.key] = true
			}
			c.mu.Unlock()
		}
		// After the row: an old copy may act as soon as this goes.
		if old != nil {
			old.Unlock()
		}
	})
}

// ---- The database -------------------------------------------------------

func (db *DB) openSession(ctx context.Context, id string, ttl time.Duration) error {
	_, err := db.pool.Exec(ctx, `INSERT INTO lock_sessions (id, expires)
		VALUES ($1, clock_timestamp() + $2 * interval '1 microsecond')`, id, ttl.Microseconds())
	return err
}

func (db *DB) renewSession(ctx context.Context, id string, ttl time.Duration) (bool, error) {
	tag, err := db.pool.Exec(ctx, `UPDATE lock_sessions SET expires = clock_timestamp() + $2 * interval '1 microsecond'
		WHERE id = $1 AND expires > clock_timestamp()`, id, ttl.Microseconds())
	return tag.RowsAffected() > 0, err
}

// endSession deletes id's session with its locks, and at most a few that
// ended long ago and nobody asked about.
func (db *DB) endSession(ctx context.Context, id string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM lock_sessions WHERE id = $1 OR id IN (
		SELECT id FROM lock_sessions WHERE expires < now() - interval '1 hour' LIMIT 20 FOR UPDATE SKIP LOCKED)`, id)
	return err
}

// takeClaim takes key in two statements of one transaction, each seeing
// what was saved before it began: the holder's session is deleted if it
// ended (its row's lock makes a renewal and this wait for each other, and
// the one that comes second sees the other's), then the lock is inserted
// if nobody has it. The primary key lets one copy in.
func (db *DB) takeClaim(ctx context.Context, key int64, session string) (bool, error) {
	var ok bool
	err := pgx.BeginFunc(ctx, db.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM lock_sessions WHERE expires <= clock_timestamp()
			AND id = (SELECT session FROM copy_locks WHERE key = $1)`, key); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `INSERT INTO copy_locks (key, session)
			SELECT $1, id FROM lock_sessions WHERE id = $2 AND expires > clock_timestamp() FOR KEY SHARE
			ON CONFLICT (key) DO UPDATE SET session = EXCLUDED.session WHERE copy_locks.session = EXCLUDED.session`, key, session)
		ok = tag.RowsAffected() > 0
		return err
	})
	return ok && err == nil, err
}

func (db *DB) dropClaim(ctx context.Context, key int64, session string) error {
	_, err := db.pool.Exec(ctx, `DELETE FROM copy_locks WHERE key = $1 AND session = $2`, key, session)
	return err
}

// oldCopyFor is how long after a copy of an older version was last seen
// advisory locks are still taken: one that is slow, or cut off for a while,
// may come back.
const oldCopyFor = 30 * time.Minute

func (db *DB) bothLocks(ctx context.Context) (both bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM lock_both WHERE until > now())
		OR EXISTS (SELECT 1 FROM worker_copies WHERE NOT locks AND seen > now() - $1 * interval '1 microsecond')`,
		oldCopyFor.Microseconds()).Scan(&both)
	return both, err
}

// OldCopyRuns says whether a server copy of a version before claims.go was
// seen in the last CopySeenWithin: it still runs the background jobs in
// loops of its own, so copies of this version leave them to it.
func (db *DB) OldCopyRuns(ctx context.Context) (runs bool, err error) {
	err = db.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM worker_copies
		WHERE NOT locks AND seen > now() - $1 * interval '1 microsecond')`, CopySeenWithin.Microseconds()).Scan(&runs)
	return runs, err
}
