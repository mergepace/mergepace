package route

import (
	"context"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

// gateFake holds every read of the repository until released, so many
// callers are in flight at once.
type gateFake struct {
	*fake
	gate    chan struct{}
	entered chan struct{} // gets one value per read that reached the gate (when set)
}

func (g *gateFake) DefaultBranch(ctx context.Context, owner, name string) (string, error) {
	if g.entered != nil {
		g.entered <- struct{}{}
	}
	<-g.gate
	return g.fake.DefaultBranch(ctx, owner, name)
}

// Many tabs and agents asking at once cost one read of the git host
// (#573).
func TestManyAskersOneRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := baseFake()
		f.open = nil // no agent pull requests
		g := &gateFake{fake: f, gate: make(chan struct{})}
		r := newRouter(t, f)
		r.Src = g
		var wg sync.WaitGroup
		for i := 0; i < 20; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := r.Status(context.Background(), "acme/app"); err != nil {
					t.Error(err)
				}
			}()
		}
		synctest.Wait() // let them all ask
		close(g.gate)
		wg.Wait()
		if f.reads != 1 || f.pulls != 1 {
			t.Fatalf("20 askers made %d repository reads and %d pull request reads, want 1 each", f.reads, f.pulls)
		}
	})
}

// A quiet repository is read again only every few minutes, with pages
// shown the last read meanwhile; a webhook wakes it at once (#573).
func TestQuietRepositoryBacksOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		f := baseFake()
		f.open = nil
		r := newRouter(t, f)
		clock := now
		r.Now = func() time.Time { return clock }
		reads := func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.reads }
		waitReads := func(want int) {
			t.Helper()
			synctest.Wait() // the background read, if any, has finished
			if got := reads(); got != want {
				t.Fatalf("%d reads, want %d", got, want)
			}
		}
		if _, err := r.Status(ctx, "acme/app"); err != nil {
			t.Fatal(err)
		}
		waitReads(1)
		// Two minutes on, still quiet: shown from the last read, no new read.
		clock = clock.Add(2 * time.Minute)
		for i := 0; i < 10; i++ {
			st, err := r.Status(ctx, "acme/app")
			if err != nil || !st.At.Equal(now) {
				t.Fatalf("got %v %v, want the read from %v", st.At, err, now)
			}
		}
		synctest.Wait()
		waitReads(1)
		// Past the quiet wait: one read in the background, the page isn't held up.
		clock = clock.Add(quietRefresh)
		for i := 0; i < 10; i++ {
			r.Status(ctx, "acme/app")
		}
		waitReads(2)
		// The background read has started counting; let it store its snapshot
		// too, so it cannot finish after the webhook's read and cause another.
		synctest.Wait()
		stored := false
		if st, err := r.Status(ctx, "acme/app"); err == nil && st.At.Equal(clock) {
			stored = true
		}
		if !stored {
			t.Fatalf("the background read's snapshot wasn't stored within 1s: Status still shows an older read than %v", clock)
		}
		// A webhook: the next page reads at once.
		r.Invalidate("acme/app")
		if _, err := r.Status(ctx, "acme/app"); err != nil {
			t.Fatal(err)
		}
		waitReads(3)
	})
}

// A busy repository (a claim held) is read again after CacheFor.
func TestBusyRepositoryKeepsUp(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := context.Background()
		f := baseFake()
		r := newRouter(t, f) // pull request #7 is open
		clock := now
		r.Now = func() time.Time { return clock }
		if _, err := r.Next(ctx, "acme/app", "builder-1"); err != nil {
			t.Fatal(err)
		}
		f.mu.Lock()
		before := f.reads
		f.mu.Unlock()
		clock = clock.Add(90 * time.Second)
		r.Status(ctx, "acme/app")
		synctest.Wait() // the background read has finished
		f.mu.Lock()
		n := f.reads
		f.mu.Unlock()
		if n > before {
			return
		}
		t.Fatal("a busy repository wasn't read again after a minute and a half")
	})
}

// A decision made after a webhook (Invalidate) never joins a read that
// started before it: it reads again and sees what changed (#577 review).
func TestReadAfterWebhookIsFresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := baseFake()
		g := &gateFake{fake: f, gate: make(chan struct{}), entered: make(chan struct{}, 4)}
		r := newRouter(t, f)
		r.Src = g
		first := make(chan *snapshot)
		go func() {
			s, _ := r.snapshot(context.Background(), "acme/app")
			first <- s
		}()
		<-g.entered // the first read is in flight, held
		r.Invalidate("acme/app")
		second := make(chan *snapshot)
		go func() {
			s, _ := r.snapshot(context.Background(), "acme/app")
			second <- s
		}()
		synctest.Wait()
		close(g.gate)
		<-first
		s := <-second
		r.mu.Lock()
		gen := r.snapGen("acme/app")
		r.mu.Unlock()
		if s.gen != gen || f.reads != 2 {
			t.Fatalf("after the webhook: snapshot of gen %d (now %d) from %d reads; want a read of its own", s.gen, gen, f.reads)
		}
	})
}

// issueGate holds the task list read until released.
type issueGate struct {
	*fake
	gate    chan struct{}
	entered chan struct{}
}

// OpenIssues answers with the issues open when the read started, like a
// read already on its way back.
func (g *issueGate) OpenIssues(ctx context.Context, owner, name, label string) ([]github.Issue, error) {
	out, err := g.fake.OpenIssues(ctx, owner, name, label)
	g.entered <- struct{}{}
	<-g.gate
	return out, err
}

// The same for the task list: a list read before a webhook isn't handed
// to a caller who asked after it, nor cached as fresh.
func TestTaskListAfterWebhookIsFresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := baseFake()
		g := &issueGate{fake: f, gate: make(chan struct{}), entered: make(chan struct{}, 16)}
		r := newRouter(t, f)
		r.Src = g
		done := make(chan struct{})
		go func() { r.openTasks(context.Background(), "acme/app"); close(done) }()
		<-g.entered // the first read has its answer, held
		r.Invalidate("acme/app")
		f.mu.Lock()
		f.issues = f.issues[:1] // closed meanwhile
		f.mu.Unlock()
		got := make(chan []Task)
		go func() { ts, _ := r.openTasks(context.Background(), "acme/app"); got <- ts }()
		synctest.Wait()
		close(g.gate)
		<-done
		if ts := <-got; len(ts) != 1 {
			t.Fatalf("after the webhook: %d tasks, want the 1 still open", len(ts))
		}
		if ts, _ := r.openTasks(context.Background(), "acme/app"); len(ts) != 1 {
			t.Fatalf("cached list has %d tasks, want 1", len(ts))
		}
	})
}

// The dispatcher reads fresh (Fresh): on a quiet repository it doesn't
// wait out the back-off pages get, and it lists the open pull requests
// from the same snapshot, with no read of its own (#573 step 6).
func TestFreshReadsAndOneList(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	f.open = nil // quiet: no agent pull requests
	r := newRouter(t, f)
	clock := now
	r.Now = func() time.Time { return clock }
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	clock = clock.Add(2 * time.Minute) // past CacheFor, within the quiet wait
	st, err := r.Status(Fresh(ctx), "acme/app")
	if err != nil || !st.At.Equal(clock) {
		t.Fatalf("fresh status from %v (%v), want a read at %v", st.At, err, clock)
	}
	f.mu.Lock()
	reads, pulls := f.reads, f.pulls
	f.mu.Unlock()
	if reads != 2 {
		t.Fatalf("%d reads, want 2 (the fresh one didn't wait for the back-off)", reads)
	}
	f.open = []github.PullRequest{{Number: 9}} // changed on the host, not read yet
	open, err := r.OpenPulls(Fresh(ctx), "acme/app")
	if err != nil || len(open) != 0 {
		t.Fatalf("got %v %v, want the snapshot's list (none)", open, err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pulls != pulls {
		t.Fatalf("OpenPulls listed the pull requests again (%d → %d)", pulls, f.pulls)
	}
}

// OpenPulls hands out a copy: changing it doesn't change the snapshot.
func TestOpenPullsIsACopy(t *testing.T) {
	r := newRouter(t, baseFake())
	a, err := r.OpenChanges(context.Background(), "acme/app")
	if err != nil || len(a) != 1 {
		t.Fatalf("got %v %v", a, err)
	}
	a[0].Number = 999
	b, _ := r.OpenChanges(context.Background(), "acme/app")
	if b[0].Number != 7 {
		t.Fatal("the snapshot's list was changed through a copy")
	}
}

// The slices inside each pull request are copied too.
func TestOpenPullsCopiesSlices(t *testing.T) {
	f := baseFake()
	f.open = []github.PullRequest{{Number: 7, Files: []string{"a.go"}, Closes: []int{3}}}
	r := newRouter(t, f)
	a, err := r.OpenChanges(context.Background(), "acme/app")
	if err != nil || len(a) != 1 || len(a[0].Files) == 0 || len(a[0].Closes) == 0 {
		t.Fatalf("got %+v %v", a, err)
	}
	a[0].Files[0] = "changed"
	a[0].Closes[0] = 99
	b, _ := r.OpenChanges(context.Background(), "acme/app")
	if b[0].Files[0] == "changed" || b[0].Closes[0] == 99 {
		t.Fatal("the snapshot's slices were changed through a copy")
	}
}

// Two reads of the same generation can finish out of order: the one that
// started first and finished last never replaces the newer one (#696).
func TestSlowReadKeepsNewerSnapshot(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	r := newRouter(t, f)
	clock := now.Add(time.Minute)
	r.Now = func() time.Time { return clock }
	fresh, err := r.readSnapshot(ctx, "acme/app") // started later, finished first
	if err != nil {
		t.Fatal(err)
	}
	clock = now
	slow, err := r.readSnapshot(ctx, "acme/app") // started first, finished last
	if err != nil {
		t.Fatal(err)
	}
	if slow.gen != fresh.gen {
		t.Fatalf("generations %d and %d, want the same", slow.gen, fresh.gen)
	}
	if got := r.last["acme/app"]; got != fresh {
		t.Fatalf("last snapshot read at %v, want the newer one read at %v", got.at, fresh.at)
	}
	// A read that started later still replaces it.
	clock = now.Add(2 * time.Minute)
	later, err := r.readSnapshot(ctx, "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if got := r.last["acme/app"]; got != later {
		t.Fatalf("last snapshot read at %v, want the latest read at %v", got.at, later.at)
	}
}

// A read of an older generation never replaces a newer one, even one read
// earlier; a newer generation always does (#696).
func TestOlderGenerationKeepsNewerSnapshot(t *testing.T) {
	r := newRouter(t, baseFake())
	newGen := &snapshot{gen: 2, at: now}
	oldGen := &snapshot{gen: 1, at: now.Add(time.Minute)}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.keepLast("acme/app", newGen)
	r.keepLast("acme/app", oldGen)
	if got := r.last["acme/app"]; got != newGen {
		t.Fatalf("last snapshot of gen %d, want gen 2", got.gen)
	}
	newest := &snapshot{gen: 3, at: now.Add(-time.Minute)}
	r.keepLast("acme/app", newest)
	if got := r.last["acme/app"]; got != newest {
		t.Fatalf("last snapshot of gen %d, want gen 3", got.gen)
	}
}

// A background read that finds a newer last snapshot of the same
// generation reads nothing and returns it; one that finds only its own,
// or one of another generation, reads the git host (#696).
func TestBackgroundReadSkipsWhenNewer(t *testing.T) {
	ctx := context.Background()
	f := baseFake()
	r := newRouter(t, f)
	r.Now = func() time.Time { return now }
	reads := func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.reads }
	old := &snapshot{gen: 0, at: now.Add(-2 * time.Minute)}
	cur := &snapshot{gen: 0, at: now.Add(-time.Second)}
	r.mu.Lock()
	r.keepLast("acme/app", cur)
	r.mu.Unlock()
	got, err := r.refresh(ctx, "Acme/App", old)
	if err != nil {
		t.Fatal(err)
	}
	if got != cur || reads() != 0 {
		t.Fatalf("with a newer snapshot kept: %d reads, got it back %v; want no read and the newer one", reads(), got == cur)
	}
	// Its own snapshot is still the last one: due, so it reads.
	if _, err := r.refresh(ctx, "acme/app", cur); err != nil {
		t.Fatal(err)
	}
	if reads() != 1 {
		t.Fatalf("%d reads, want 1", reads())
	}
	// A newer generation's caller never takes an older generation's read.
	r.Invalidate("acme/app")
	r.mu.Lock()
	gen := r.gen["acme/app"]
	r.mu.Unlock()
	if _, err := r.refresh(ctx, "acme/app", &snapshot{gen: gen, at: now.Add(-2 * time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if reads() != 2 {
		t.Fatalf("%d reads, want 2", reads())
	}
}

// A caller that looked at the stored snapshot just before another read ended
// and asks just after it gets that read's stored answer, not a second read of
// the git host (#5359): the shared read looks again before it reads.
func TestSharedReadUsesStoredSnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := baseFake()
	r := newRouter(t, f)
	clock := now
	r.Now = func() time.Time { return clock }
	key := "acme/app"
	ttl := time.Minute
	if s := r.reusableSnapshot(ctx, "acme/app", key, ttl); s != nil {
		t.Fatalf("nothing was read yet, but a snapshot was served: %+v", s)
	}
	if _, err := r.Status(ctx, "acme/app"); err != nil {
		t.Fatal(err)
	}
	reads := f.reads
	s := r.reusableSnapshot(ctx, "acme/app", key, ttl)
	if s == nil {
		t.Fatal("a snapshot read a moment ago was not served")
	}
	// Asking through the shared read costs the git host nothing more.
	if got, err := r.snapshot(ctx, "acme/app"); err != nil || got != s {
		t.Fatalf("snapshot = %v, %v; want the stored one", got, err)
	}
	if f.reads != reads {
		t.Fatalf("the git host was read %d more times, want 0", f.reads-reads)
	}
	// Older than ttl, or changed by a webhook a decision must see: read again.
	clock = clock.Add(2 * ttl)
	if r.reusableSnapshot(ctx, "acme/app", key, ttl) != nil {
		t.Fatal("a snapshot older than its reuse time was served")
	}
	clock = clock.Add(-2 * ttl)
	r.Invalidate("acme/app")
	if r.reusableSnapshot(ctx, "acme/app", key, ttl) != nil {
		t.Fatal("a snapshot a webhook invalidated was served")
	}
}

// A read started while wait is under way must not trip the race detector
// (the simulator's waitReads meets this when a callback starts a read).
func TestFlightsAddDuringWait(t *testing.T) {
	t.Parallel()
	var f flights
	release := make(chan struct{})
	f.start(context.Background(), "a", func(context.Context) (any, error) {
		<-release
		return nil, nil
	})
	done := make(chan struct{})
	go func() { f.wait(); close(done) }()
	f.start(context.Background(), "b", func(context.Context) (any, error) {
		close(release)
		return nil, nil
	})
	<-done
}
