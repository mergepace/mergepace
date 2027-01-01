package store

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

// A DB that isn't open, and one that follows a DB that isn't open yet,
// answer ErrNotOpen (or the error given) from every kind of call; once the
// followed DB is open, the same value reaches it.
func TestFollowNotOpenThenOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, db := range map[string]*DB{"zero": {}, "following": followOf(nil, nil)} {
		if err := db.Ping(ctx); !errors.Is(err, ErrNotOpen) {
			t.Fatalf("%s: Ping = %v, want ErrNotOpen", name, err)
		}
		if _, err := db.CIOffersOf(ctx, "acme/app"); !errors.Is(err, ErrNotOpen) {
			t.Fatalf("%s: read = %v, want ErrNotOpen", name, err)
		}
		if err := db.SaveCIOffer(ctx, CIOffer{Repo: "acme/app", Created: time.Now()}); !errors.Is(err, ErrNotOpen) {
			t.Fatalf("%s: write = %v, want ErrNotOpen", name, err)
		}
		// A connection of its own (the repository locks) fails the same way.
		if _, _, err := db.TryRepoLock(ctx, "acme/app"); !errors.Is(err, ErrNotOpen) {
			t.Fatalf("%s: lock = %v, want ErrNotOpen", name, err)
		}
		db.Close() // nothing to close, no panic
	}
	own := errors.New("not connected yet")
	if err := followOf(nil, own).Ping(ctx); !errors.Is(err, own) {
		t.Fatalf("own error: %v", err)
	}

	var open atomic.Pointer[DB]
	f := followOf(open.Load, nil)
	if err := f.Ping(ctx); !errors.Is(err, ErrNotOpen) {
		t.Fatalf("before open: %v", err)
	}
	open.Store(testDB(t))
	if err := f.Ping(ctx); err != nil {
		t.Fatalf("after open: %v", err)
	}
	o := CIOffer{Repo: "acme/app", Workflow: "w.yml", Created: time.Date(2026, 11, 11, 4, 0, 0, 0, time.UTC)}
	if err := f.SaveCIOffer(ctx, o); err != nil {
		t.Fatalf("write after open: %v", err)
	}
	if got, err := open.Load().CIOffersOf(ctx, "acme/app"); err != nil || len(got) != 1 || got[0].Workflow != "w.yml" {
		t.Fatalf("written to the followed DB: %+v %v", got, err)
	}
	f.Close()
	if err := open.Load().Ping(ctx); err != nil {
		t.Fatalf("Close on the follower closed the DB it follows: %v", err)
	}
}

func followOf(open func() *DB, notOpen error) *DB {
	if open == nil {
		open = func() *DB { return nil }
	}
	db := &DB{}
	db.Follow(open, notOpen)
	return db
}
