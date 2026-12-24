package web

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/operator"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// fakeStuckCases is operator.StuckStore in memory: the last write per
// repository, and how many there were.
type fakeStuckCases struct {
	mu     sync.Mutex
	writes int
	due    []operator.Found
	still  map[string]bool
}

func (f *fakeStuckCases) SyncStuckCases(_ context.Context, _ string, due []operator.Found, still map[string]bool, _ time.Time) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.writes++
	f.due, f.still = due, still
	if len(due) > 0 {
		return []int64{1}, nil
	}
	return nil, nil
}

func (f *fakeStuckCases) last() (int, []operator.Found) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.writes, f.due
}

// casesServer is a server with only what noteStuckCases uses: a clock, the
// repository's settings (cfg, or err) and the feed. It has no code host
// at all, so any read of one would fail the test.
func casesServer(now *time.Time, cfg config.Config, err error) (*Server, *fakeStuckCases) {
	st := &fakeStuckCases{}
	s := &Server{Recovery: Recovery{Cases: &operator.Feed{Store: st}}, Log: slog.New(slog.DiscardHandler)}
	s.Now = func() time.Time { return *now }
	s.Router = &route.Router{ConfigFor: func(string) (config.Config, error) { return cfg, err }}
	return s, st
}

// noteCases runs noteStuckCases for acme/app on s's clock, settings, feed
// and recoveryDueAt, with stuckOf as Stuck now's items.
func noteCases(ctx context.Context, s *Server, stuckOf func() []stuck.Item) {
	in := stuckCasesIn{Cases: s.Recovery.Cases, Config: s.Router.ConfigOf, Now: s.Now, Log: s.Log, DueAt: s.recoveryDueAt}
	noteStuckCases(ctx, in, "acme/app", func(now time.Time) recovery.Facts {
		return stuckFacts("acme/app", dispatch.RepoFacts{}, nil, stuckOf, now, s.mainRedSince)
	})
}

func stuckItems(since time.Time) func() []stuck.Item {
	return func() []stuck.Item {
		return []stuck.Item{{Kind: stuck.ReviewWaiting, Ref: "PR #4", Since: since}}
	}
}

// Work still stuck 2 hours after recovery's turn opens a case: with
// recovery off its turn is 30 minutes, with it on its own Recover after.
// Before then nothing is due, and the dispatcher is asked to run when it
// will be.
func TestStuckWorkOpensACase(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		cfg   config.Config
		after time.Duration
	}{
		"recovery off": {cfg: config.Config{Recovery: config.Recovery{Mode: "off"}}, after: 2*time.Hour + 30*time.Minute},
		"recovery on":  {cfg: config.Config{Recovery: config.Recovery{Mode: "tell", AfterMinutes: 60}}, after: 3 * time.Hour},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			since := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
			now := since.Add(tc.after - time.Minute)
			s, st := casesServer(&now, tc.cfg, nil)
			s.Launch.Kick = func(string) {}
			noteCases(context.Background(), s, stuckItems(since))
			if n, due := st.last(); n != 1 || len(due) != 0 {
				t.Fatalf("a minute early: %d writes, due %v", n, due)
			}
			m := s.recoveryMemory()
			m.mu.Lock()
			tm := m.timers["acme/app"]
			m.mu.Unlock()
			if tm == nil || !tm.at.Equal(since.Add(tc.after)) {
				t.Fatalf("the dispatcher is asked for at %+v, want %v", tm, since.Add(tc.after))
			}
			t.Cleanup(func() { tm.t.Stop() })
			now = since.Add(tc.after)
			noteCases(context.Background(), s, stuckItems(since))
			if n, due := st.last(); n != 2 || len(due) != 1 || due[0].Kind != stuck.ReviewWaiting || due[0].Ref != "PR #4" {
				t.Fatalf("on time: %d writes, due %v", n, due)
			}
			// The same stuck work again writes nothing.
			now = now.Add(time.Minute)
			noteCases(context.Background(), s, stuckItems(since))
			if n, _ := st.last(); n != 2 {
				t.Fatalf("%d writes for the same stuck work, want 2", n)
			}
		})
	}
}

// Settings that can't be read, or a run cut short (its list may be
// partial), change nothing: no write, so open cases stay open.
func TestStuckCasesUnreadableChangeNothing(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 24, 8, 0, 0, 0, time.UTC)
	now := since.Add(5 * time.Hour)
	s, st := casesServer(&now, config.Config{}, errors.New("settings unreadable"))
	noteCases(context.Background(), s, func() []stuck.Item { return nil })
	if n, _ := st.last(); n != 0 {
		t.Fatalf("unreadable settings wrote %d times", n)
	}
	s, st = casesServer(&now, config.Config{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	noteCases(ctx, s, func() []stuck.Item { return nil })
	if n, _ := st.last(); n != 0 {
		t.Fatalf("a run cut short wrote %d times", n)
	}
}

// The dispatcher's watchdog run notes stuck work for the cases, with
// recovery off (recoveryNote returns early then).
func TestWatchdogRunNotesStuckCases(t *testing.T) {
	t.Parallel()
	h, _ := watchdogHost(t, watchdogLaunchers{&fakeLaunchers{saved: map[string]launcher.Launcher{}}}, dispatchNow)
	st := &fakeStuckCases{}
	h.app.Recovery.Cases = &operator.Feed{Store: st}
	var f dispatch.RepoFacts
	h.app.watchdogRun(context.Background(), "acme/app", &f, nil, route.Queue{}, stuckItems(dispatchNow.Add(-4*time.Hour)))
	if n, due := st.last(); n != 1 || len(due) != 1 {
		t.Fatalf("%d writes, due %v: want the stuck review as a case", n, due)
	}
}
