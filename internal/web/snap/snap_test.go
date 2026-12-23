package snap

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// fakeHost is the server the cache runs on, with a clock the test sets.
type fakeHost struct{ now *time.Time }

func (f fakeHost) Now() time.Time      { return *f.now }
func (fakeHost) Log() *slog.Logger     { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
func (fakeHost) Listening(string) bool { return false }
func (fakeHost) Notify(string)         {}
func (fakeHost) ByJob(string) bool     { return false }
func (fakeHost) RegisterJob(string, func(context.Context, string, time.Time) (time.Time, error)) error {
	return nil
}
func (fakeHost) WakeJob(context.Context, string, string) error { return nil }
func (fakeHost) AsPerson(ctx context.Context, _ *http.Request, _ string) context.Context {
	return ctx
}

// copyOf is one server copy with a test page whose reads wait for release
// and count in reads.
type copyOf struct {
	h       fakeHost
	page    *Page[fakeHost, string]
	cache   *Cache[string]
	reads   atomic.Int64
	release chan struct{}
}

func newCopy(t *testing.T, name string, st Store, now *time.Time) *copyOf {
	t.Helper()
	c := &copyOf{h: fakeHost{now}, cache: &Cache[string]{Store: st}, release: make(chan struct{})}
	c.page = &Page[fakeHost, string]{
		Name: name, Job: "test-" + name,
		Fresh: 5 * time.Minute, MaxAge: 10 * time.Minute, Timeout: time.Minute, Coalesce: 10 * time.Second,
		Cache: func(fakeHost) *Cache[string] { return c.cache },
		Read: func(_ fakeHost, ctx context.Context, _ string) (string, bool) {
			c.reads.Add(1)
			select {
			case <-c.release:
			case <-ctx.Done():
			}
			return name + " read", false
		},
		Keep:   func(d string) bool { return d != "failed" },
		Encode: func(d string) ([]byte, error) { return []byte(d), nil },
		Decode: func(b []byte) (string, error) {
			if string(b) == "garbage" {
				return "", errors.New("another shape")
			}
			return string(b), nil
		},
	}
	t.Cleanup(func() {
		select {
		case <-c.release:
		default:
			close(c.release)
		}
		c.cache.WG.Wait()
	})
	return c
}

func (c *copyOf) started() int {
	c.cache.Mu.Lock()
	defer c.cache.Mu.Unlock()
	return c.cache.Reads
}

// A new copy with saved data answers from it at once and starts one read
// behind it.
func TestNewCopyAnswersFromSaved(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	if err := st.SavePageSnap(context.Background(), "acme/app", "home", []byte("saved"), now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	c := newCopy(t, "home", st, &now)
	res, ok := c.page.Entry(c.h, nil, "acme/app")
	if !ok || res.D != "saved" || !res.Saved {
		t.Fatalf("got %+v, %v, want the saved data", res, ok)
	}
	if n := c.started(); n != 0 {
		t.Fatalf("%d reads for fresh saved data, want 0", n)
	}
}

// readsOnce checks that a visit to page finds nothing usable saved and starts
// exactly one read.
func readsOnce(t *testing.T, page, savedPage, saved string) {
	t.Helper()
	st := &MemoryStore{}
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	st.SavePageSnap(context.Background(), "acme/app", savedPage, []byte(saved), now)
	c := newCopy(t, page, st, &now)
	if res, ok := c.page.Entry(c.h, nil, "acme/app"); ok {
		t.Fatalf("showed %+v", res)
	}
	if n := c.started(); n != 1 {
		t.Fatalf("%d reads, want 1", n)
	}
}

// Each page reads only its own saved rows.
func TestPagesKeptApart(t *testing.T) {
	t.Parallel()
	readsOnce(t, "team", "today", "cards")
}

// A save never replaces newer data, and a failed or unreadable read is
// never saved.
func TestSaveKeepsNewer(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	a := newCopy(t, "rules", st, &now)
	b := newCopy(t, "rules", st, &now)
	b.page.Save(b.h, "acme/app", "newer", false, now.Add(time.Minute))
	a.page.Save(a.h, "acme/app", "older", false, now)
	a.page.Save(a.h, "acme/app", "failed", false, now.Add(2*time.Minute))
	a.page.Save(a.h, "acme/app", "unreadable", true, now.Add(3*time.Minute))
	data, at, _, _ := st.PageSnap(context.Background(), "ACME/app", "rules")
	if string(data) != "newer" || !at.Equal(now.Add(time.Minute)) {
		t.Fatalf("kept %q at %s, want the newer read", data, at)
	}
}

// Saved data that can't be decoded is skipped and one read starts.
func TestUnusableSavedSkipped(t *testing.T) {
	t.Parallel()
	readsOnce(t, "report", "report", "garbage")
}

// A read that panics ends alone (#397): the server goes on, whoever waited
// for it is let go, and the next visit reads again.
func TestReadPanicKeepsServer(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	c := newCopy(t, "home", nil, &now)
	close(c.release)
	read := c.page.Read
	c.page.Read = func(h fakeHost, ctx context.Context, repo string) (string, bool) {
		if c.reads.Load() == 0 {
			c.reads.Add(1)
			panic("a value the page can't read")
		}
		return read(h, ctx, repo)
	}
	_, has, _, wait := c.page.Peek(c.h, nil, "acme/app")
	if has || wait == nil {
		t.Fatalf("has %v, waits %v; want no data and a read under way", has, wait != nil)
	}
	<-wait // closed though the read panicked
	c.cache.WG.Wait()
	if _, ok := c.page.Kept(c.h, "acme/app"); ok {
		t.Fatal("a read that panicked left data")
	}
	if _, _, _, wait = c.page.Peek(c.h, nil, "acme/app"); wait == nil {
		t.Fatal("the next visit started no read")
	}
	<-wait
	if d, ok := c.page.Kept(c.h, "acme/app"); !ok || d != "home read" {
		t.Fatalf("got %q, %v after the second read", d, ok)
	}
}

// A read that panics leaves the last good data in place, marked out of date.
func TestReadPanicKeepsOldData(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	c := newCopy(t, "home", nil, &now)
	close(c.release)
	c.page.Peek(c.h, nil, "acme/app")
	c.cache.WG.Wait()
	c.page.Read = func(fakeHost, context.Context, string) (string, bool) { panic("a value the page can't read") }
	now = now.Add(time.Hour)
	c.page.Peek(c.h, nil, "acme/app")
	c.cache.WG.Wait()
	if d, ok := c.page.Kept(c.h, "acme/app"); !ok || d != "home read" {
		t.Fatalf("got %q, %v, want the data of the read before", d, ok)
	}
	c.cache.Mu.Lock()
	defer c.cache.Mu.Unlock()
	if sl := c.cache.M["acme/app"]; sl.Loading != nil || !sl.Stale {
		t.Fatalf("loading %v, stale %v; want no read under way and the data out of date", sl.Loading != nil, sl.Stale)
	}
}

// Saved data whose decoding panics, found by an event, ends alone too, and
// the slot isn't left looking for it.
func TestWarmPanicKeepsServer(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	st := &MemoryStore{}
	if err := st.SavePageSnap(context.Background(), "acme/app", "home", []byte("saved"), now); err != nil {
		t.Fatal(err)
	}
	c := newCopy(t, "home", st, &now)
	c.page.Decode = func([]byte) (string, error) { panic("saved data the page can't read") }
	c.page.Stale(c.h, "acme/app")
	c.cache.WG.Wait()
	c.cache.Mu.Lock()
	defer c.cache.Mu.Unlock()
	if sl := c.cache.M["acme/app"]; sl != nil && sl.Warming {
		t.Fatal("the slot still looks for its saved data")
	}
}

// Memory keeps at most MaxRepos repositories, the least recently asked
// for going first.
func TestMemoryBounded(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	c := newCopy(t, "home", nil, &now)
	close(c.release)
	for i := range MaxRepos + 5 {
		now = now.Add(time.Second)
		c.page.Peek(c.h, nil, "acme/r"+strconv.Itoa(i))
		c.cache.WG.Wait()
	}
	c.cache.Mu.Lock()
	defer c.cache.Mu.Unlock()
	if n := len(c.cache.M); n > MaxRepos {
		t.Fatalf("%d repositories kept, want at most %d", n, MaxRepos)
	}
	if _, ok := c.cache.M["acme/r0"]; ok {
		t.Fatal("the least recently asked for was kept")
	}
	if _, ok := c.cache.M["acme/r"+strconv.Itoa(MaxRepos+4)]; !ok {
		t.Fatal("the latest was dropped")
	}
}

// Held answers from memory or the saved data and starts no read; with the
// cache half full it loads nothing more, so counting over many repositories
// pushes out none that are open.
func TestHeldNeverReadsOrEvicts(t *testing.T) {
	t.Parallel()
	st := &MemoryStore{}
	now := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	for _, repo := range []string{"acme/old", "acme/late"} {
		st.SavePageSnap(context.Background(), repo, "home", []byte("saved"), now.Add(-24*time.Hour))
	}
	c := newCopy(t, "home", st, &now)
	if d, ok := c.page.Held(c.h, "acme/old"); !ok || d != "saved" {
		t.Errorf("old saved data: %q, %v; want it as it is", d, ok)
	}
	if _, ok := c.page.Held(c.h, "acme/none"); ok {
		t.Error("nothing saved, but Held has data")
	}
	c.cache.Mu.Lock()
	for i := len(c.cache.M); i < MaxRepos/2; i++ {
		c.cache.SlotLocked("acme/r" + strconv.Itoa(i))
	}
	c.cache.Mu.Unlock()
	if _, ok := c.page.Held(c.h, "acme/late"); ok {
		t.Error("a cache half full loaded one more for a count")
	}
	if _, ok := c.page.Held(c.h, "acme/old"); !ok {
		t.Error("what is in memory isn't answered")
	}
	if n := c.started(); n != 0 {
		t.Errorf("%d reads, want none", n)
	}
}
