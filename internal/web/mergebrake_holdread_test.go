package web

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergecount"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/store"
)

// mergedHost is the code host with its merged pull requests set, counting
// how often they are read. during, when set, runs inside each read.
type mergedHost struct {
	*github.Client
	mu       sync.Mutex
	merged   map[int]time.Time
	cutShort bool
	err      error
	during   func()
	n        int
}

func (m *mergedHost) MergedAll(context.Context, string, string, time.Time) ([]github.PullRequest, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.n++
	if m.during != nil {
		m.during()
	}
	var out []github.PullRequest
	for pr, at := range m.merged {
		out = append(out, github.PullRequest{Number: pr, MergedAt: &at})
	}
	return out, !m.cutShort, m.err
}

func (m *mergedHost) AllMergedChanges(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, bool, error) {
	pulls, complete, err := m.MergedAll(ctx, owner, name, since)
	out, err := github.NeutralPulls(pulls, err)
	return out, complete, err
}

// The brake asks for this part, so one that no longer matches is silently off.
var _ mergedReader = (*github.Client)(nil)

func (m *mergedHost) reads() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.n
}

// missedSite is approvedSite with a cap of perHour, #40 merged by an agent
// ten minutes ago, and its code host saying #40 and #41 merged.
func missedSite(t *testing.T, clock *testClock, perHour int) (*Server, *mergedHost) {
	t.Helper()
	app, _ := approvedSite(t, true)
	app.Now = clock.Now
	setBrake(t, app, perHour, "")
	was := clock.Now().Add(-10 * time.Minute)
	app.Events.Add(events.Event{At: was, Repo: "acme/app", Kind: events.PRMerged, PR: 40, Detail: "agent claude/a"})
	host := &mergedHost{Client: app.GitHub, merged: map[int]time.Time{40: was, 41: clock.Now()}}
	app.Router.Src = host
	return app, host
}

func capOf(perHour int) mergerule.Policy {
	p := mergerule.Default()
	p.MaxPerHour = perHour
	return p
}

// After a missed update one read of the last hour's merges ends the hold,
// and the limit counts them, the missed one included (#510): with room left
// the held pull request is looked at again at once, and without room the
// limit itself holds it.
func TestMissedUpdateReadEndsTheHold(t *testing.T) {
	t.Parallel()
	for perHour, room := range map[int]bool{3: true, 2: false} {
		clock := &testClock{at: time.Now()}
		app, host := missedSite(t, clock, perHour)
		app.noteDroppedDelivery("Acme/App")
		app.noteHeld("acme/app", 42)
		app.brakeRecheck(context.Background(), "")
		if _, held := app.deliveryHold("acme/app"); !held || host.reads() != 0 {
			t.Fatalf("limit %d: held %v after %d reads; want held, the read not begun yet", perHour, held, host.reads())
		}
		clock.Add(time.Minute)
		app.brakeRecheck(context.Background(), "")
		if _, held := app.deliveryHold("acme/app"); held || host.reads() != 1 {
			t.Fatalf("limit %d: held %v after %d reads; want free after one", perHour, held, host.reads())
		}
		if full, n, _ := app.capFull("acme/app", capOf(perHour)); full == room || n != 2 {
			t.Fatalf("limit %d: full %v with %d counted; want 2 counted", perHour, full, n)
		}
		q := app.queue()
		q.mu.Lock()
		_, queued := q.due[checkKey("acme/app", 42)]
		q.mu.Unlock()
		if queued != room {
			t.Fatalf("limit %d: the held pull request is queued: %v, want %v", perHour, queued, room)
		}
		if ans, _ := canMergeNow(t, app); ans.Allowed != room {
			t.Fatalf("limit %d: can_merge %+v", perHour, ans)
		}
		if got := app.reserveMerge(context.Background(), "acme/app", 42, capOf(perHour)); got != room {
			t.Fatalf("limit %d: Mergepace's own merge passed: %v", perHour, got)
		}
		clock.Add(10 * time.Minute)
		app.brakeRecheck(context.Background(), "")
		if host.reads() != 1 {
			t.Fatalf("limit %d: %d reads for one hold", perHour, host.reads())
		}
	}
}

// Fails closed: with a read that fails or is cut short, the hold stays the
// full hour, and the read is tried a few times only (#510).
func TestMissedUpdateBadReadKeepsTheHold(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*mergedHost){
		"failed":    func(h *mergedHost) { h.err = errors.New("bad gateway") },
		"cut short": func(h *mergedHost) { h.cutShort = true },
	} {
		clock := &testClock{at: time.Now()}
		app, host := missedSite(t, clock, 5)
		set(host)
		app.noteDroppedDelivery("acme/app")
		for range 59 {
			clock.Add(time.Minute)
			app.brakeRecheck(context.Background(), "")
			if _, held := app.deliveryHold("acme/app"); !held {
				t.Fatalf("%s: the hold ended", name)
			}
		}
		if app.reserveMerge(context.Background(), "acme/app", 42, capOf(5)) {
			t.Fatalf("%s: a merge passed the hold", name)
		}
		if host.reads() != mergecount.MaxTries {
			t.Fatalf("%s: %d reads, want %d", name, host.reads(), mergecount.MaxTries)
		}
		clock.Add(time.Minute)
		if _, held := app.deliveryHold("acme/app"); held {
			t.Fatalf("%s: still held after the hour", name)
		}
	}
}

// An update missed while the merges are read, or after, holds again until a
// newer read (#510).
func TestMissedUpdateDuringTheRead(t *testing.T) {
	t.Parallel()
	clock := &testClock{at: time.Now()}
	app, host := missedSite(t, clock, 5)
	app.noteDroppedDelivery("acme/app")
	clock.Add(time.Minute)
	host.during = func() { app.noteDroppedDelivery("acme/app") }
	app.brakeRecheck(context.Background(), "")
	host.during = nil
	for i := 1; i <= 2; i++ {
		if _, held := app.deliveryHold("acme/app"); !held || host.reads() != i {
			t.Fatalf("held %v after %d reads; want held after %d", held, host.reads(), i)
		}
		clock.Add(time.Minute)
		app.brakeRecheck(context.Background(), "")
		if _, held := app.deliveryHold("acme/app"); held || host.reads() != i+1 {
			t.Fatalf("held %v after %d reads; want free after %d", held, host.reads(), i+1)
		}
		app.noteDroppedDelivery("acme/app") // after the read
	}
}

// With no update missed nothing is read, whatever else holds merges (#510).
func TestNoMissedUpdateNoRead(t *testing.T) {
	t.Parallel()
	clock := &testClock{at: time.Now()}
	app, host := missedSite(t, clock, 1)
	app.noteHeld("acme/app", 42)
	for range 3 {
		clock.Add(time.Minute)
		app.brakeRecheck(context.Background(), "")
	}
	if host.reads() != 0 {
		t.Fatalf("%d reads", host.reads())
	}
}

// Server copies on one database make one read for a hold between them, and
// each counts what it found, one started later too; a hold on every
// repository ends for the one that was read only (#510).
func TestMissedUpdateOneReadAcrossCopies(t *testing.T) {
	t.Parallel()
	for name, drop := range map[string]func(*testing.T, *Server, *store.DB, time.Time){
		"this repository": func(_ *testing.T, app *Server, _ *store.DB, _ time.Time) { app.noteDroppedDelivery("acme/app") },
		"every repository": func(t *testing.T, _ *Server, db *store.DB, now time.Time) {
			if err := db.NoteMergeHold(context.Background(), store.MergeHoldAll, now, now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
		},
	} {
		db := sharedDB(t)
		clock := &testClock{at: time.Now()}
		copyOn := func() (*Server, *mergedHost) {
			app, host := missedSite(t, clock, 5)
			app.MergeHolds = db
			app.noteHeld("acme/app", 42)
			return app, host
		}
		a, ha := copyOn()
		b, hb := copyOn()
		drop(t, a, db, clock.Now())
		clock.Add(time.Minute)
		b.brakeRecheck(context.Background(), "")
		a.brakeRecheck(context.Background(), "")
		c, hc := copyOn()
		c.brakeRecheck(context.Background(), "")
		if n := ha.reads() + hb.reads() + hc.reads(); n != 1 {
			t.Fatalf("%s: %d reads, want 1", name, n)
		}
		for i, app := range []*Server{a, b, c} {
			if _, held := app.deliveryHold("acme/app"); held {
				t.Fatalf("%s: copy %d still holds", name, i)
			}
			if _, n, _ := app.capFull("acme/app", capOf(5)); n != 2 {
				t.Fatalf("%s: copy %d counts %d merges, want 2", name, i, n)
			}
		}
		if _, held := c.deliveryHold("acme/other"); held != (name == "every repository") {
			t.Fatalf("%s: another repository is held: %v", name, held)
		}
	}
}

// While the saved read can't be read the hold stays, as for the saved hold
// itself (#510).
func TestMissedUpdateSavedReadUnreadable(t *testing.T) {
	t.Parallel()
	db := sharedDB(t)
	clock := &testClock{at: time.Now()}
	app, host := missedSite(t, clock, 5)
	app.MergeHolds = db
	app.noteDroppedDelivery("acme/app")
	if err := db.SetServerFact(context.Background(), "merge_hold_read:acme/app", store.ServerFact{Value: "{", At: clock.Now()}); err != nil {
		t.Fatal(err)
	}
	clock.Add(time.Minute)
	app.brakeRecheck(context.Background(), "")
	if _, held, err := app.deliveryHoldRead("acme/app"); !held || err == nil || host.reads() != 0 {
		t.Fatalf("held %v, err %v, %d reads", held, err, host.reads())
	}
}
