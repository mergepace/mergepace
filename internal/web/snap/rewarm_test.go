package snap

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// rewarmPage is a page whose data "old:..." is of another shape (ErrShape)
// and "new:..." is current. Its reads count, record their priority and
// wait for block, when it is set.
type rewarmPage struct {
	page     *Page[fakeHost, string]
	reads    atomic.Int64
	running  atomic.Int64
	peak     atomic.Int64
	priority atomic.Int64
	block    chan struct{}
	started  chan struct{} // gets one value as each read starts
}

func newRewarmPage(st Store, now *time.Time) *rewarmPage {
	r := &rewarmPage{started: make(chan struct{}, 100)}
	cache := &Cache[string]{Store: st}
	r.page = &Page[fakeHost, string]{
		Name: "today", Job: "test-today", Timeout: time.Minute,
		Cache: func(fakeHost) *Cache[string] { return cache },
		Read: func(_ fakeHost, ctx context.Context, _ string) (string, bool) {
			r.reads.Add(1)
			r.started <- struct{}{}
			r.priority.Store(int64(integration.PriorityOf(ctx)))
			n := r.running.Add(1)
			defer r.running.Add(-1)
			for {
				p := r.peak.Load()
				if n <= p || r.peak.CompareAndSwap(p, n) {
					break
				}
			}
			if r.block != nil {
				<-r.block
			}
			return "new:read", false
		},
		Keep:   func(string) bool { return true },
		Encode: func(d string) ([]byte, error) { return []byte(d), nil },
		Decode: func(b []byte) (string, error) {
			if strings.HasPrefix(string(b), "old:") {
				return "", ErrShape
			}
			return string(b), nil
		},
	}
	return r
}

func saveAt(t *testing.T, st Store, repo, data string, at time.Time) {
	t.Helper()
	if err := st.SavePageSnap(context.Background(), repo, "today", []byte(data), at); err != nil {
		t.Fatal(err)
	}
}

func rewarmOpts(now time.Time) RewarmOptions {
	return RewarmOptions{Since: now.Add(-24 * time.Hour), Max: 10, Parallel: 3}
}

// After a start with saved data of another shape, a repository opened in
// the last day is read once, at Background priority, without a visit; one
// opened longer ago, and one saved with the same shape, are not.
func TestRewarmReadsOnlyLatelyOpenedOtherShape(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	saveAt(t, st, "acme/lately", "old:1", now.Add(-time.Hour))
	saveAt(t, st, "acme/long-ago", "old:2", now.Add(-48*time.Hour))
	saveAt(t, st, "acme/same", "new:3", now.Add(-time.Hour))
	r := newRewarmPage(st, &now)
	if n := r.page.Rewarm(context.Background(), fakeHost{&now}, rewarmOpts(now)); n != 1 {
		t.Fatalf("read %d repositories, want 1", n)
	}
	if got := r.reads.Load(); got != 1 {
		t.Fatalf("%d reads, want 1", got)
	}
	if p := integration.Priority(r.priority.Load()); p != integration.Background {
		t.Fatalf("read at priority %v, want Background", p)
	}
	data, _, _, _ := st.PageSnap(context.Background(), "acme/lately", "today")
	if string(data) != "new:read" {
		t.Fatalf("saved %q, want the new read", data)
	}
	if data, _, _, _ := st.PageSnap(context.Background(), "acme/long-ago", "today"); string(data) != "old:2" {
		t.Fatalf("a repository nobody opened lately was read: %q", data)
	}
	// Run again: everything is current now, nothing is read.
	if n := r.page.Rewarm(context.Background(), fakeHost{&now}, rewarmOpts(now)); n != 0 || r.reads.Load() != 1 {
		t.Fatalf("second start read %d more", n)
	}
}

// Saved data of the same shape costs no read at all.
func TestRewarmSameShapeReadsNothing(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	for i := range 5 {
		saveAt(t, st, "acme/r"+strconv.Itoa(i), "new:x", now.Add(-time.Minute))
	}
	r := newRewarmPage(st, &now)
	if n := r.page.Rewarm(context.Background(), fakeHost{&now}, rewarmOpts(now)); n != 0 || r.reads.Load() != 0 {
		t.Fatalf("read %d repositories (%d reads), want none", n, r.reads.Load())
	}
}

// At most Max repositories are read, a few at a time.
func TestRewarmLimits(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	for i := range 8 {
		saveAt(t, st, "acme/r"+strconv.Itoa(i), "old:x", now.Add(-time.Duration(i+1)*time.Minute))
	}
	r := newRewarmPage(st, &now)
	r.block = make(chan struct{})
	o := rewarmOpts(now)
	o.Max, o.Parallel = 5, 2
	done := make(chan int)
	go func() { done <- r.page.Rewarm(context.Background(), fakeHost{&now}, o) }()
	<-r.started
	<-r.started // two reads are in flight, and a third waits for one of them
	close(r.block)
	if n := <-done; n != 5 {
		t.Fatalf("read %d repositories, want the Max of 5", n)
	}
	if p := r.peak.Load(); p > 2 {
		t.Fatalf("%d reads at once, want at most 2", p)
	}
}

// With the code host's limit low, no more repositories are read.
func TestRewarmStopsWhenLimitIsLow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	for i := range 4 {
		saveAt(t, st, "acme/r"+strconv.Itoa(i), "old:x", now.Add(-time.Duration(i+1)*time.Minute))
	}
	r := newRewarmPage(st, &now)
	o := rewarmOpts(now)
	o.Parallel = 1
	var asked atomic.Int64
	o.Held = func(string) bool { return asked.Add(1) > 2 } // low after two reads
	if n := r.page.Rewarm(context.Background(), fakeHost{&now}, o); n != 2 || r.reads.Load() != 2 {
		t.Fatalf("read %d repositories (%d reads), want 2 before the limit", n, r.reads.Load())
	}
}

// Two server copies that start together read a repository once.
func TestRewarmTwoCopiesReadOnce(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	saveAt(t, st, "acme/app", "old:x", now.Add(-time.Minute))
	a, b := newRewarmPage(st, &now), newRewarmPage(st, &now)
	a.block = make(chan struct{})
	done := make(chan int)
	go func() { done <- a.page.Rewarm(context.Background(), fakeHost{&now}, rewarmOpts(now)) }()
	<-a.started // copy A holds the lock
	if n := b.page.Rewarm(context.Background(), fakeHost{&now}, rewarmOpts(now)); n != 0 || b.reads.Load() != 0 {
		t.Fatalf("the second copy read %d repositories", n)
	}
	close(a.block)
	if n := <-done; n != 1 {
		t.Fatalf("the first copy read %d, want 1", n)
	}
	// A copy that starts after the read finds current data.
	if n := b.page.Rewarm(context.Background(), fakeHost{&now}, rewarmOpts(now)); n != 0 {
		t.Fatalf("a later copy read %d", n)
	}
}

// Another shape is never shown: until the new read is saved, a visit's
// load of the saved data refuses it.
func TestRewarmKeepsRefusingOtherShape(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	saveAt(t, st, "acme/app", "old:x", now.Add(-time.Minute))
	r := newRewarmPage(st, &now)
	r.page.loadSaved(fakeHost{&now}, "acme/app")
	if _, ok := r.page.Kept(fakeHost{&now}, "acme/app"); ok {
		t.Fatal("data of another shape was loaded")
	}
}
