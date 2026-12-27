package web

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/launcher"
)

// #630: waits are indexed by repository, and the sweep reads the offered
// starts of one repository at a time, so one repository's stale starts
// can't use up another's cap.
func TestWaitsIndexedByRepoAndSweepReadsPerRepo(t *testing.T) {
	t.Parallel()

	app, _, db := workHubServer(t)
	a := &waiter{key: agenttoken.Claims{Nonce: "ka", Role: "builder"}, tiers: map[string]bool{"standard": true}, repos: map[string]bool{"acme/app": true, "acme/web": true}, got: make(chan *offer, 1)}
	b := &waiter{key: agenttoken.Claims{Nonce: "kb", Role: "builder"}, tiers: map[string]bool{"standard": true}, repos: map[string]bool{"acme/web": true}, got: make(chan *offer, 1)}
	h := &app.hub
	h.mu.Lock()
	h.init()
	h.add(a)
	h.add(b)
	if w := h.pickLocked("acme/app", "builder", "standard", "", app.Now()); w != a {
		t.Errorf("pick for acme/app: %v", w)
	}
	if len(h.perRepo["acme/web"]) != 2 || len(h.perRepo["acme/app"]) != 1 {
		t.Errorf("index: %v", h.perRepo)
	}
	h.mu.Unlock()
	app.sweepWorkerStarts(context.Background())
	db.mu.Lock()
	asked := slices.Clone(db.askedRepos)
	db.mu.Unlock()
	if len(asked) != 2 || len(asked[0]) != 1 || len(asked[1]) != 1 {
		t.Errorf("OfferedStarts calls: %v", asked)
	}
	h.mu.Lock()
	h.remove(a)
	h.remove(b)
	left := len(h.perRepo)
	h.mu.Unlock()
	if left != 0 {
		t.Errorf("index not emptied: %d", left)
	}
}

// The sweep reads at most sweepRepos repositories at a time and goes on
// after the last one, so every waited-for repository is read in turn.
func TestSweepBatchSpreadsRepositories(t *testing.T) {
	t.Parallel()

	h := &workHub{perRepo: map[string]map[string]*waiter{}}
	total := sweepRepos*2 + 5
	for i := 0; i < total; i++ {
		h.perRepo[fmt.Sprintf("acme/r%04d", i)] = map[string]*waiter{}
	}
	seen := map[string]int{}
	for sweep := 0; sweep < 3; sweep++ {
		b := h.sweepBatch()
		if len(b) != sweepRepos {
			t.Fatalf("sweep %d read %d repositories, want %d", sweep, len(b), sweepRepos)
		}
		for _, r := range b {
			seen[r]++
		}
	}
	if len(seen) != total {
		t.Fatalf("three sweeps read %d of %d repositories", len(seen), total)
	}
	if got := (&workHub{}).sweepBatch(); len(got) != 0 {
		t.Fatalf("nothing waits: %v", got)
	}
}

// An ended-answer entry whose start was taken back another way is dropped
// by a later sweep.
func TestSweepDropsStaleEndedAnswers(t *testing.T) {
	t.Parallel()

	app, _, _ := workHubServer(t)
	c := newClock(time.Now()).set(app)
	app.hub.mu.Lock()
	app.hub.endedAnswerLRU().Put("s-old", c.now())
	app.hub.endedAnswerLRU().Put("s-new", c.now().Add(ackWithin))
	app.hub.mu.Unlock()
	c.add(ackWithin + 3*sweepEvery)
	app.sweepWorkerStarts(context.Background())
	app.hub.mu.Lock()
	defer app.hub.mu.Unlock()
	if app.hub.endedAnswer("s-old", c.now()) {
		t.Error("stale entry counts")
	}
	if !app.hub.endedAnswer("s-new", c.now()) {
		t.Error("fresh entry dropped")
	}
}

// noDBStarts is stateLaunchers whose sweep reads find no database while
// down (or, with heldDown, only the read of the held worker keys).
type noDBStarts struct {
	*stateLaunchers
	down, heldDown bool
}

func (f *noDBStarts) ExpireAnswers(ctx context.Context, before time.Time, why string, now time.Time) ([]launcher.Start, error) {
	if f.down {
		return nil, ErrNoDatabase
	}
	return f.stateLaunchers.ExpireAnswers(ctx, before, why, now)
}

func (f *noDBStarts) OfferedStarts(ctx context.Context, repos []string) ([]launcher.Start, error) {
	if f.down {
		return nil, ErrNoDatabase
	}
	return f.stateLaunchers.OfferedStarts(ctx, repos)
}

func (f *noDBStarts) SilentWorkerKeys(ctx context.Context, since, silentBefore time.Time, n int) ([]string, error) {
	if f.down || f.heldDown {
		return nil, ErrNoDatabase
	}
	return f.stateLaunchers.SilentWorkerKeys(ctx, since, silentBefore, n)
}

// warnings counts the warnings logged.
type warnings struct {
	mu   sync.Mutex
	msgs []string
}

func (w *warnings) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }
func (w *warnings) WithAttrs([]slog.Attr) slog.Handler           { return w }
func (w *warnings) WithGroup(string) slog.Handler                { return w }
func (w *warnings) Handle(_ context.Context, r slog.Record) error {
	w.mu.Lock()
	w.msgs = append(w.msgs, r.Message)
	w.mu.Unlock()
	return nil
}

// #894: a sweep that finds no database yet (just after a start) logs no
// warning and runs again on the next tick, held worker keys included.
func TestSweepWaitsForTheDatabase(t *testing.T) {
	t.Parallel()

	app, _, db := workHubServer(t)
	c := newClock(time.Now()).set(app)
	ctx := context.Background()
	logs := &warnings{}
	app.Log = slog.New(logs)
	_, w := worker(t, app, "builder")
	for i, id := range []string{"s-1", "s-2", "s-3"} {
		at := c.now().Add(-time.Hour + time.Duration(i)*time.Minute)
		record(t, db, id, "builder", at)
		db.OfferStart(ctx, "acme/app", id, "standard", at)
		db.AnswerStart(ctx, "acme/app", id, w.Nonce, at)
		db.AckStart(ctx, id, w.Nonce, "", "", at)
	}
	held := func() bool {
		app.hub.mu.Lock()
		defer app.hub.mu.Unlock()
		return app.hub.held[w.Nonce]
	}
	ws := &noDBStarts{stateLaunchers: db, down: true}
	app.Launch.Store = ws

	app.sweepWorkerStarts(ctx)
	if held() || len(logs.msgs) != 0 {
		t.Fatalf("before the database is up: held %v, warnings %v", held(), logs.msgs)
	}
	// Up, but the held keys can't be read yet: read on the next tick, not
	// healthEvery sweeps later.
	ws.down, ws.heldDown = false, true
	app.sweepWorkerStarts(ctx)
	if held() || len(logs.msgs) != 0 {
		t.Fatalf("held keys not readable: held %v, warnings %v", held(), logs.msgs)
	}
	ws.heldDown = false
	app.sweepWorkerStarts(ctx)
	if !held() || len(logs.msgs) != 0 {
		t.Fatalf("on the next tick: held %v, warnings %v", held(), logs.msgs)
	}
}
