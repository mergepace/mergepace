package store

import (
	"context"
	"errors"
	"testing"

	"github.com/mergepace/mergepace/internal/testdb"
)

// slotsUsed is how many of db's rename slots are taken.
func slotsUsed(db *DB) int {
	p := db.renameSlots.Load()
	if p == nil {
		return 0
	}
	return len(*p)
}

// #3379: two server copies on one database take one repository's rename
// lock one after the other (whatever the host's case), different
// repositories don't wait on each other, and a lock not taken before the
// context ends gives the context's error and leaves nothing behind.
func TestLockRenameAcrossCopies(t *testing.T) {
	t.Parallel()

	url := testdb.Fresh(t, SchemaKey(), buildTemplate)
	a, b := openTest(t, url), openTest(t, url)
	ctx := context.Background()

	unlockA, err := a.LockRename(ctx, "github.com", "42")
	if err != nil {
		t.Fatal(err)
	}
	type got struct {
		unlock func()
		err    error
	}
	took := make(chan got, 1)
	go func() {
		u, err := b.LockRename(ctx, "GitHub.com", "42")
		took <- got{u, err}
	}()
	if !waitForAdvisoryWaiters(t, a, took, 1) {
		g := <-took
		t.Fatalf("copy b took the lock copy a holds (err %v)", g.err)
	}

	// Another repository: taken at once, while 42's is held and waited for.
	unlockOther, err := b.LockRename(ctx, "github.com", "43")
	if err != nil {
		t.Fatalf("another repository's lock: %v", err)
	}
	unlockOther()

	// Not taken before the context ends: the context's error, its slot free
	// again. The call ends once it waits for the lock (two now wait: b's and
	// this one).
	giveUp, cancel := context.WithCancel(ctx)
	defer cancel()
	late := make(chan error, 1)
	go func() {
		_, err := a.LockRename(giveUp, "github.com", "42")
		late <- err
	}()
	if !waitForAdvisoryWaiters(t, a, late, 2) {
		t.Fatalf("a lock held elsewhere was taken: %v", <-late)
	}
	cancel()
	if err := <-late; !errors.Is(err, context.Canceled) {
		t.Fatalf("a lock held elsewhere until the context ended: %v, want context.Canceled", err)
	}
	if n := slotsUsed(a); n != 1 {
		t.Fatalf("copy a uses %d rename slots, want 1 (its own lock)", n)
	}

	unlockA()
	unlockA() // again: nothing
	g := <-took
	if g.err != nil {
		t.Fatalf("copy b, once copy a let go: %v", g.err)
	}
	g.unlock()
	if n := slotsUsed(a) + slotsUsed(b); n != 0 {
		t.Fatalf("%d rename slots still taken after every lock let go", n)
	}
	// Free for anyone now.
	again, err := a.LockRename(ctx, "github.com", "42")
	if err != nil {
		t.Fatal(err)
	}
	again()
}

// A context already ended takes no lock and no connection.
func TestLockRenameEndedContext(t *testing.T) {
	t.Parallel()

	db := testDB(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := db.LockRename(ctx, "github.com", "42"); !errors.Is(err, context.Canceled) {
		t.Fatalf("ended context: %v", err)
	}
	if n := slotsUsed(db); n != 0 {
		t.Fatalf("%d slots taken", n)
	}
}
