package setupcheck

import (
	"context"
	"errors"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRunnerSpreadsRepositoriesOverTheRound(t *testing.T) {
	h := &fakeHost{repos: []string{"acme/a", "acme/b", "acme/c"}}
	r := &Runner{Host: h, Settings: fakeSettings{}, Parallel: 1}
	// The clock moves only while Run waits (checks take no time).
	var mu sync.Mutex
	clock := runAt
	r.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return clock }
	waits := runRounds(t, r, 6, func(d time.Duration) { mu.Lock(); clock = clock.Add(d); mu.Unlock() })
	for i, d := range waits {
		if d != 5*time.Minute {
			t.Fatalf("wait %d is %s, want 5m (15 minutes over 3 repositories): %v", i, d, waits)
		}
	}
	if got := strings.Join(h.reads, ","); got != "acme/a,acme/b,acme/c,acme/a,acme/b,acme/c" {
		t.Fatalf("reads %s: want one repository per pause, every one each round", got)
	}
}

func TestRunnerTakesTheCheckTimeOffThePause(t *testing.T) {
	h := &fakeHost{repos: []string{"acme/a"}}
	var mu sync.Mutex
	clock := runAt
	r := &Runner{Host: h, Every: time.Minute, Now: func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(10 * time.Second) // each reading of the clock is 10 seconds later
		return clock
	}}
	waits := runRounds(t, r, 1)
	if len(waits) != 1 || waits[0] >= time.Minute || waits[0] <= 0 {
		t.Fatalf("waits %v: want less than the full minute", waits)
	}
}

func TestOneRepositoryFailingDoesntStopTheOthers(t *testing.T) {
	h := &fakeHost{repos: []string{"acme/a", "acme/b", "acme/c"}, fail: map[string]bool{"acme/b": true}}
	r := &Runner{Host: h, Settings: fakeSettings{}, Now: func() time.Time { return runAt }}
	runRounds(t, r, 3)
	for _, repo := range []string{"acme/a", "acme/c"} {
		rows, checked, ok := r.Latest(repo)
		if !ok || !checked.Equal(runAt) || len(rows) != 10 {
			t.Fatalf("%s: ok %v, checked %v, %d rows", repo, ok, checked, len(rows))
		}
		if rows[0].State != Done {
			t.Errorf("%s: installed row %s", repo, rows[0].State)
		}
	}
	// The failed one is still there, with what couldn't be read shown as
	// unknown (never as done).
	rows, _, ok := r.Latest("ACME/B")
	if !ok {
		t.Fatal("acme/b has no result")
	}
	for _, row := range rows {
		switch row.Key {
		case KeyRestart: // known without the code host
			if row.State != Done {
				t.Errorf("restart row %s", row.State)
			}
		case KeyAgent: // no events log: unknown too
			if row.State != Unknown {
				t.Errorf("agent row %s, want unknown", row.State)
			}
		default:
			if row.State != Unknown {
				t.Errorf("%s row %s, want unknown", row.Key, row.State)
			}
		}
	}
}

func TestUninstallDropsTheResult(t *testing.T) {
	h := &fakeHost{repos: []string{"acme/a", "acme/b"}}
	r := &Runner{Host: h, Now: func() time.Time { return runAt }}
	runRounds(t, r, 2)
	if _, _, ok := r.Latest("acme/b"); !ok {
		t.Fatal("acme/b wasn't checked")
	}
	h.mu.Lock()
	h.repos = []string{"acme/a"}
	h.mu.Unlock()
	runRounds(t, r, 1)
	if _, _, ok := r.Latest("acme/b"); ok {
		t.Fatal("acme/b's result is kept after the app was uninstalled")
	}
	if _, err := r.Refresh(context.Background(), "acme/b"); !errors.Is(err, ErrNotListed) {
		t.Fatalf("Refresh of an uninstalled repository: %v", err)
	}
	r.mu.Lock()
	n, l := len(r.results), len(r.locks)
	r.mu.Unlock()
	if n != 1 || l != 1 {
		t.Fatalf("%d results and %d locks kept, want 1 each", n, l)
	}
}

func TestRefreshChecksNowOneAtATime(t *testing.T) {
	t.Parallel()
	started, release := make(chan struct{}, 3), make(chan struct{})
	h := &fakeHost{repos: []string{"acme/a"}, onRead: func(string) { started <- struct{}{}; <-release }}
	r := &Runner{Host: h, Settings: fakeSettings{}, Now: func() time.Time { return runAt }}
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rows, err := r.Refresh(context.Background(), "Acme/A")
			if err == nil && len(rows) != 10 {
				err = errors.New("not 10 rows")
			}
			errs <- err
		}()
	}
	<-started // one read is under way; the other two ask for the same repository
	for range 100 {
		runtime.Gosched() // let them reach its lock (they finish after it either way)
	}
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.overlap {
		t.Fatal("one repository was read twice at once")
	}
	if len(h.reads) != 3 {
		t.Fatalf("%d reads, want 3", len(h.reads))
	}
	if _, _, ok := r.Latest("acme/a"); !ok {
		t.Fatal("Refresh didn't store the result")
	}
}
