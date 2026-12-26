package operator

import (
	"context"
	"errors"
	"testing"
	"time"
)

// connFake is the database's use and the saved state in memory.
type connFake struct {
	use      ConnUse
	readErr  error
	since    time.Time
	open     bool
	opened   int // cases opened
	joined   int // looks that joined the open case
	closed   int
	lastWhy  string
	lastName string
}

func (f *connFake) ReadConnUse(context.Context) (ConnUse, error) { return f.use, f.readErr }

func (f *connFake) MarkConnOver(_ context.Context, now time.Time) (time.Time, error) {
	if f.since.IsZero() {
		f.since = now
	}
	return f.since, nil
}

func (f *connFake) ClearConnOver(context.Context) error { f.since = time.Time{}; return nil }

func (f *connFake) OpenConnCase(_ context.Context, title string, _ time.Time) (int64, bool, error) {
	f.lastName = title
	if f.open {
		f.joined++
		return 1, false, nil
	}
	f.open = true
	f.opened++
	return 1, true, nil
}

func (f *connFake) CloseConnCase(_ context.Context, why string, _ time.Time) (bool, error) {
	if !f.open {
		return false, nil
	}
	f.open, f.lastWhy = false, why
	f.closed++
	return true, nil
}

// At 80% or more for 5 minutes one case opens, looks while it stays high
// join it, between 70% and 80% it stays open, and under 70% it closes. A
// dip under 80% before the 5 minutes starts the count again.
func TestWatchConnsOpensAfterFiveMinutesAndClosesUnder70(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	t0 := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	f := &connFake{use: ConnUse{InUse: 80, Most: 100}}
	look := func(at time.Duration) time.Time {
		t.Helper()
		next, err := WatchConns(ctx, f, t0.Add(at))
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	if next := look(0); f.open || !next.Equal(t0.Add(ConnLookOver)) {
		t.Fatalf("at once: open %v, next %v; want no case and a look in a minute", f.open, next)
	}
	if next := look(4 * time.Minute); f.open || !next.Equal(t0.Add(5*time.Minute)) {
		t.Fatalf("after 4 minutes: open %v, next %v; want no case and a look when the 5 minutes are up", f.open, next)
	}
	f.use.InUse = 79 // a dip starts the count again
	look(4*time.Minute + 30*time.Second)
	f.use.InUse = 95
	look(5 * time.Minute)
	if look(9 * time.Minute); f.open {
		t.Fatal("4 minutes over since the dip opened a case")
	}
	if next := look(10 * time.Minute); !f.open || f.opened != 1 || !next.Equal(t0.Add(15*time.Minute)) {
		t.Fatalf("5 minutes over: open %v (%d), next %v; want one case and the usual look", f.open, f.opened, next)
	}
	if f.lastName != "95% of the database's connections are in use (95 of 100)." {
		t.Fatalf("title %q", f.lastName)
	}
	look(15 * time.Minute)
	if f.opened != 1 || f.joined != 1 {
		t.Fatalf("still high: opened %d, joined %d; want the same case", f.opened, f.joined)
	}
	f.use.InUse = 75
	if look(20 * time.Minute); !f.open {
		t.Fatal("75% closed the case; it closes under 70%")
	}
	f.use.InUse = 69
	if look(25 * time.Minute); f.open || f.closed != 1 || f.lastWhy != ConnClosedWhy {
		t.Fatalf("69%%: open %v, closed %d, why %q", f.open, f.closed, f.lastWhy)
	}
}

// A database that doesn't say its most, or a read that fails, changes
// nothing: the case stays open and the saved time stays.
func TestWatchConnsUnknownChangesNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	since := now.Add(-time.Minute)
	f := &connFake{use: ConnUse{InUse: 3}, open: true, since: since}
	next, err := WatchConns(ctx, f, now)
	if err != nil || !f.open || !f.since.Equal(since) || !next.Equal(now.Add(ConnLook)) {
		t.Fatalf("not known: err %v, open %v, since %v, next %v", err, f.open, f.since, next)
	}
	f.readErr = errors.New("down")
	if _, err := WatchConns(ctx, f, now); err == nil || !f.open || !f.since.Equal(since) {
		t.Fatalf("unread: err %v, open %v, since %v", err, f.open, f.since)
	}
}

func TestConnUsePercent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		u    ConnUse
		want int
		know bool
	}{{ConnUse{InUse: 8, Most: 10}, 80, true}, {ConnUse{InUse: 2, Most: 3}, 66, true}, {ConnUse{InUse: 5}, 0, false}, {ConnUse{Most: 10}, 0, true}} {
		if got := c.u.Percent(); got != c.want || c.u.Known() != c.know {
			t.Errorf("%+v: %d %v, want %d %v", c.u, got, c.u.Known(), c.want, c.know)
		}
	}
}
