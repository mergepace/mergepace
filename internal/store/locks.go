package store

// A repository's rename lock across server copies (#3379): deliveries
// that rename or transfer one repository (by code host and ID) confirm
// and apply it one after the other, whichever copy each lands on.

import (
	"context"
	"hash/fnv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// renameLock is the first key of the repositories' rename locks (the
// second is renameLockKey).
const renameLock int32 = 0x726e6d65 // "rnme"

// renameLockKey is the second key of the rename lock of the repository
// with code host host and ID id: a hash of the lower-case host and the
// ID. Two repositories with the same hash only wait on each other.
func renameLockKey(host, id string) int32 {
	h := fnv.New32a()
	h.Write([]byte("mergepace rename " + strings.ToLower(strings.TrimSpace(host)) + "/" + strings.TrimSpace(id)))
	return int32(h.Sum32())
}

// maxRenameConns bounds the older rename locks one DB holds or waits for at
// once, each on a connection of its own; more wait for one to end (within
// their context). A copy's in-memory lock in front (web's renameLocks)
// keeps it to one per repository, so it only counts renames of different
// repositories at the same moment, which are rare. Two, so one waiting for
// another copy doesn't hold up the next, and a burst of renames can't use up
// the database's connections.
const maxRenameConns = 2

// slots is db's rename slots (a channel of maxRenameConns), made by the
// first rename lock taken.
func (db *DB) slots() chan struct{} {
	if p := db.renameSlots.Load(); p != nil {
		return *p
	}
	c := make(chan struct{}, maxRenameConns)
	db.renameSlots.CompareAndSwap(nil, &c)
	return *db.renameSlots.Load()
}

// LockRename takes the rename lock of the repository with code host host
// and ID id, waiting for another server copy holding it at most until ctx
// ends; the error is then ctx's, or the database's. unlock lets go of it;
// calling it again does nothing.
//
// It is a claim (claims.go), asked for again every renameRetry while another
// copy holds it. While a copy of an older version may run, the lock that
// version takes is taken first (lockRenameOld).
func (db *DB) LockRename(ctx context.Context, host, id string) (unlock func(), err error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	both, err := db.claimState().db.bothLocks(ctx)
	if err != nil {
		return nil, err
	}
	free := func() {}
	if both {
		if free, err = db.lockRenameOld(ctx, host, id); err != nil {
			return nil, err
		}
	}
	h := fnv.New64a()
	h.Write([]byte("mergepace rename " + strings.ToLower(strings.TrimSpace(host)) + "/" + strings.TrimSpace(id)))
	key := int64(h.Sum64())
	for {
		l, ok, err := db.tryLock(ctx, key)
		if err == nil && ok {
			return func() { l.Unlock(); free() }, nil
		}
		if err == nil {
			t := time.NewTimer(renameRetry)
			select {
			case <-t.C:
				continue
			case <-ctx.Done():
				t.Stop()
				err = ctx.Err()
			}
		}
		free()
		return nil, err
	}
}

// renameRetry is how often a rename lock held elsewhere is asked for again:
// a rename is rare, and holds it for a few database calls.
const renameRetry = 250 * time.Millisecond

// lockRenameOld is the rename lock of versions before claims.go: a
// pg_advisory_xact_lock on a connection of its own, outside the pool;
// closing it lets go.
func (db *DB) lockRenameOld(ctx context.Context, host, id string) (unlock func(), err error) {
	slots := db.slots()
	select {
	case slots <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	free := func() { <-slots }
	conn, err := pgx.ConnectConfig(ctx, db.pool.Config().ConnConfig.Copy())
	if err != nil {
		free()
		return nil, err
	}
	end := func() {
		cctx, cancel := context.WithTimeout(context.Background(), lockTimeout)
		conn.Close(cctx) //nolint:errcheck // closing lets go either way
		cancel()
		free()
	}
	// The transaction is never committed: closing the connection ends it
	// and lets go of the lock.
	if _, err := conn.Exec(ctx, "BEGIN"); err != nil {
		end()
		return nil, err
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_xact_lock($1, $2)`, renameLock, renameLockKey(host, id)); err != nil {
		end()
		return nil, err
	}
	return sync.OnceFunc(end), nil
}
