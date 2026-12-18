package github

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/integration"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

// clock is a settable time for a client.
type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func TestRateLimitIsTypedAndStopsCalls(t *testing.T) {
	clk := &clock{time.Date(2026, 11, 6, 12, 52, 0, 0, time.UTC)}
	reset := time.Date(2026, 11, 6, 13, 0, 0, 0, time.UTC)
	var calls atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		http.Error(w, `{"message":"API rate limit exceeded for installation ID 1."}`, http.StatusForbidden)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet,
		RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}

	_, err := c.GetRepo(context.Background(), "acme", "app")
	var rl *RateLimitError
	if !errors.As(err, &rl) || !rl.Until.Equal(reset) || !rl.Sent || rl.Scope != "installation" || rl.Key != "acme" {
		t.Fatalf("got %v (%+v), want a RateLimitError until 13:00", err, rl)
	}
	want := "GitHub's API limit for this installation is used up until 13:00 UTC (in 8 min)."
	if !strings.HasPrefix(err.Error(), want) {
		t.Fatalf("message %q, want it to start %q", err, want)
	}
	if l, ok := integration.AsLimit(err); !ok || l.LimitText(clk.t) != want {
		t.Fatalf("not an integration.Limit: %v", err)
	}
	// While limited: no call, the same error at once, for every caller of
	// this installation.
	for i := 0; i < 5; i++ {
		_, err := c.OpenIssues(integration.WithCaller(context.Background(), "page"), "acme", "app", "agent-ready")
		if !errors.As(err, &rl) || rl.Sent {
			t.Fatalf("call %d: got %v, want a not-sent RateLimitError", i, err)
		}
	}
	if n := calls.Load(); n != 1 {
		t.Fatalf("GitHub was asked %d times while limited, want 1", n)
	}
	if lerr := c.Limited("acme", "app"); lerr == nil {
		t.Fatal("Limited says no limit")
	}
	// Another installation isn't held up.
	if _, err := c.GetRepo(context.Background(), "other", "repo"); !errors.As(err, &rl) || !rl.Sent {
		t.Fatalf("other installation: got %v, want it asked", err)
	}
	if n := calls.Load(); n != 2 {
		t.Fatalf("other installation wasn't asked: %d calls", n)
	}
	// After the reset, calls go out again.
	clk.t = reset.Add(time.Second)
	if c.Limited("acme", "app") != nil {
		t.Fatal("still limited after the reset")
	}
	c.GetRepo(context.Background(), "acme", "app")
	if n := calls.Load(); n != 3 {
		t.Fatalf("after the reset: %d calls, want 3", n)
	}
}

func TestSecondaryRateLimit(t *testing.T) {
	clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	for _, tc := range []struct {
		name   string
		status int
		header map[string]string
		wait   time.Duration
	}{
		{"retry-after", http.StatusForbidden, map[string]string{"Retry-After": "90"}, 90 * time.Second},
		{"body only", http.StatusForbidden, nil, time.Minute},
		{"429", http.StatusTooManyRequests, nil, time.Minute},
	} {
		srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			for k, v := range tc.header {
				w.Header().Set(k, v)
			}
			http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, tc.status)
		}))
		c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet}
		_, err := c.GetRepo(context.Background(), "acme", "app")
		var rl *RateLimitError
		if !errors.As(err, &rl) || !rl.Secondary || !rl.Until.Equal(clk.t.Add(tc.wait)) || rl.Scope != "token" {
			t.Errorf("%s: got %v (%+v)", tc.name, err, rl)
		}
		srv.Close()
	}
}

// A 403 that isn't a rate limit stays a plain *Error (a refused token or
// a repository the app can't see).
func TestForbiddenIsNotALimit(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "4999")
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Log: quiet}
	_, err := c.GetRepo(context.Background(), "acme", "app")
	var ge *Error
	if !errors.As(err, &ge) || ge.Status != 403 {
		t.Fatalf("got %v, want a 403 *Error", err)
	}
	if _, ok := integration.AsLimit(err); ok {
		t.Fatal("a refused token taken for a limit")
	}
	if c.Limited("acme", "app") != nil {
		t.Fatal("limited after a plain 403")
	}
}

func TestNotModifiedServedFromCache(t *testing.T) {
	var full, notMod atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		etag := `"v1-` + r.Header.Get("Authorization") + `"`
		if r.Header.Get("If-None-Match") == etag {
			notMod.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		full.Add(1)
		w.Header().Set("ETag", etag)
		w.Write([]byte(`{"id":7,"full_name":"` + strings.TrimPrefix(r.URL.Path, "/repos/") + `","default_branch":"main"}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Log: quiet,
		RepoToken: func(_ context.Context, owner, _ string) (string, error) { return "tok-" + owner, nil }}
	ctx := context.Background()
	for i := 0; i < 3; i++ {
		r, err := c.GetRepo(ctx, "acme", "app")
		if err != nil || r.ID != 7 || r.FullName != "acme/app" {
			t.Fatalf("read %d: %+v %v", i, r, err)
		}
	}
	if full.Load() != 1 || notMod.Load() != 2 {
		t.Fatalf("full answers %d, 304s %d; want 1 and 2", full.Load(), notMod.Load())
	}
	// Another installation never gets this one's ETag or answer.
	if r, err := c.GetRepo(ctx, "other", "app"); err != nil || r.FullName != "other/app" {
		t.Fatalf("other installation: %+v %v", r, err)
	}
	if full.Load() != 2 {
		t.Fatalf("other installation was answered from acme's cache")
	}
	if _, ok := c.st.cache["installation:other\n/repos/acme/app"]; ok {
		t.Fatal("cache key isn't per installation")
	}
	calls, cached, _, _, _, _, ok := c.APIUse("acme", "app")
	if !ok || calls != 3 || cached != 2 {
		t.Fatalf("APIUse: %d calls, %d cached, ok %v; want 3, 2", calls, cached, ok)
	}
}

func TestCacheIsBounded(t *testing.T) {
	c := &Client{}
	big := make([]byte, maxCachedBody)
	for i := 0; i < maxCacheBytes/maxCachedBody+10; i++ {
		c.keep("/repos/a/b/x"+strconv.Itoa(i), `"e"`, big)
	}
	if c.st.cbytes > maxCacheBytes || len(c.st.cache) != len(c.st.order) {
		t.Fatalf("cache holds %d bytes in %d entries (%d in order)", c.st.cbytes, len(c.st.cache), len(c.st.order))
	}
	c.keep("/repos/a/b/huge", `"e"`, make([]byte, maxCachedBody+1))
	if etag, _ := c.cachedFor(context.Background(), "/repos/a/b/huge"); etag != "" {
		t.Fatal("an answer over the size cap was kept")
	}
}

func TestCallsCountedByCaller(t *testing.T) {
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", "4321")
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Log: quiet}
	c.GetRepo(integration.WithCaller(context.Background(), "dispatcher"), "a", "b")
	c.GetRepo(integration.WithCaller(context.Background(), "page"), "a", "b")
	c.GetRepo(integration.WithCaller(context.Background(), "page"), "a", "b")
	u := c.Usage()
	if len(u) != 1 || u[0].Calls["page"] != 2 || u[0].Calls["dispatcher"] != 1 || u[0].Remaining != 4321 || u[0].Limit != 5000 {
		t.Fatalf("usage: %+v", u)
	}
}

// Below a fifth of the budget left, background reads wait; below 5%, only
// merge checks (urgent) go on (#573).
func TestBudgetReserve(t *testing.T) {
	clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	reset := clk.t.Add(30 * time.Minute)
	var left atomic.Int32
	var calls atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(int(left.Load())))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet}
	bg := integration.WithPriority(context.Background(), integration.Background)
	urgent := integration.WithPriority(context.Background(), integration.Urgent)
	normal := context.Background()
	try := func(ctx context.Context) error { _, err := c.GetRepo(ctx, "a", "b"); return err }

	left.Store(900) // 18%: background waits
	try(normal)     // learn the numbers
	var be *BudgetError
	if err := try(bg); !errors.As(err, &be) || be.Remaining != 900 || !be.Until.Equal(reset) {
		t.Fatalf("background at 18%%: got %v", err)
	}
	if !strings.Contains(be.Error(), "900 of 5000 left until 12:30 UTC") {
		t.Fatalf("message: %q", be.Error())
	}
	if _, ok := integration.AsLimit(be); !ok {
		t.Fatal("not an integration.Limit")
	}
	if err := try(normal); err != nil {
		t.Fatalf("normal at 18%%: %v", err)
	}
	if c.Limited("a", "b") == nil {
		t.Fatal("Limited doesn't tell the page the budget is low")
	}
	left.Store(200) // 4%: only urgent
	try(normal)
	if err := try(normal); !errors.As(err, &be) {
		t.Fatalf("normal at 4%%: got %v", err)
	}
	n := calls.Load()
	if err := try(urgent); err != nil || calls.Load() != n+1 {
		t.Fatalf("urgent at 4%%: %v", err)
	}
	// After the reset the numbers are old: everyone goes again.
	clk.t = reset.Add(time.Second)
	if err := try(bg); err != nil {
		t.Fatalf("background after the reset: %v", err)
	}
}

// Full of installations, the client forgets the ones with no limit in
// force first: a used-up limit isn't forgotten to make room.
func TestKeysKeepLimits(t *testing.T) {
	c := &Client{RepoToken: func(context.Context, string, string) (string, error) { return "", nil }}
	now := time.Now()
	c.st.entry("installation:limited", now).until = now.Add(time.Hour)
	for i := 0; i < maxKeys+5; i++ {
		c.st.entry("installation:o"+strconv.Itoa(i), now)
	}
	if c.Limited("limited", "x") == nil {
		t.Fatal("a limit in force was forgotten when the list filled up")
	}
	if len(c.st.keys) > maxKeys {
		t.Fatalf("%d installations kept, cap %d", len(c.st.keys), maxKeys)
	}
}

// Full of installations, the client keeps the writes counted against an
// installation's secondary limits and a budget below the reserve: the
// holds on new work they make aren't forgotten to make room (#573).
func TestKeysKeepWritesAndLowBudgets(t *testing.T) {
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	c := &Client{RepoToken: func(context.Context, string, string) (string, error) { return "", nil },
		Now: func() time.Time { return now }}
	for range int(WriteHoldShare*SecondaryPerMinute) + 1 {
		c.noteWrite("/repos/busy/app/issues/1/comments")
	}
	low := c.st.entry("installation:low", now)
	low.limit, low.remaining, low.reset = 5000, 100, now.Add(30*time.Minute)
	old := c.st.entry("installation:old", now)
	old.writes = []time.Time{now.Add(-2 * time.Hour)} // no longer counts
	for i := 0; i < maxKeys+5; i++ {
		c.st.entry("installation:o"+strconv.Itoa(i), now)
	}
	if _, held := c.NewWorkHeldUntil("busy", "app"); !held {
		t.Error("the writes counted against a secondary limit were forgotten when the list filled up")
	}
	if _, held := c.NewWorkHeldUntil("low", "app"); !held {
		t.Error("a budget below the reserve was forgotten when the list filled up")
	}
	if c.st.keys["installation:old"] != nil {
		t.Error("writes older than an hour kept an installation")
	}
	if len(c.st.keys) > maxKeys {
		t.Fatalf("%d installations kept, cap %d", len(c.st.keys), maxKeys)
	}
}

// Writes noted at once stay oldest first: each reads the clock under the
// lock.
func TestNoteWriteKeepsOrder(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 11, 10, 12, 0, 0, 0, time.UTC)
	c := &Client{RepoToken: func(context.Context, string, string) (string, error) { return "", nil },
		Now: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			now = now.Add(time.Millisecond)
			return now
		}}
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c.noteWrite("/repos/acme/app/issues/1/comments")
		}()
	}
	wg.Wait()
	w := c.st.keys["installation:acme"].writes
	if len(w) != 50 {
		t.Fatalf("%d writes, want 50", len(w))
	}
	for i := 1; i < len(w); i++ {
		if w[i].Before(w[i-1]) {
			t.Fatalf("write %d at %s comes before %s", i, w[i], w[i-1])
		}
	}
}

// A replaced answer that grows the cache past its cap drops the oldest.
func TestCacheReplaceStaysBounded(t *testing.T) {
	c := &Client{}
	half := make([]byte, maxCachedBody/2)
	n := maxCacheBytes / len(half)
	for i := 0; i < n; i++ {
		c.keep("/repos/a/b/x"+strconv.Itoa(i), `"e"`, half)
	}
	c.keep("/repos/a/b/x0", `"f"`, make([]byte, maxCachedBody))
	if c.st.cbytes > maxCacheBytes {
		t.Fatalf("cache holds %d bytes, cap %d", c.st.cbytes, maxCacheBytes)
	}
}

// GitHub's own count for its window, less the calls this server made (304s
// aren't counted by GitHub), is what something else spent on the
// installation (#573 step 8).
func TestCallsMadeElsewhere(t *testing.T) {
	reset := time.Date(2026, 11, 6, 16, 0, 0, 0, time.UTC)
	var left atomic.Int32
	left.Store(4000) // 1000 used before this server's first call
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		if r.Header.Get("If-None-Match") == `"e"` {
			w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(int(left.Load())))
			w.WriteHeader(http.StatusNotModified) // not counted
			return
		}
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(int(left.Add(-1))))
		w.Header().Set("ETag", `"e"`)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	clk := &clock{time.Date(2026, 11, 6, 15, 30, 0, 0, time.UTC)}
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet}
	ctx := context.Background()
	c.GetRepo(ctx, "a", "b") // counted: 3999 left
	c.GetRepo(ctx, "a", "b") // 304: not counted
	left.Add(-500)           // someone else spends 500
	c.GetRepo(ctx, "a", "c") // counted: 3498 left
	_, _, _, remaining, elsewhere, _, ok := c.APIUse("a", "b")
	if !ok || remaining != 3498 || elsewhere != 1500 {
		t.Fatalf("remaining %d, elsewhere %d; want 3498 and 1500 (1000 before, 500 during)", remaining, elsewhere)
	}
	// A new window starts the count again.
	reset = reset.Add(time.Hour)
	left.Store(5000)
	clk.t = clk.t.Add(time.Hour)
	c.GetRepo(ctx, "a", "d")
	if _, _, _, _, elsewhere, _, _ := c.APIUse("a", "b"); elsewhere != 0 {
		t.Fatalf("new window: elsewhere %d, want 0", elsewhere)
	}
}

// The hourly line carries GitHub's window numbers only while that window is
// open, and a late answer from an older window changes nothing (#591 review).
func TestHourlyLineWindowFields(t *testing.T) {
	var reset atomic.Int64
	var left atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Load(), 10))
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(int(left.Load())))
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	var buf strings.Builder
	var mu sync.Mutex
	log := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return buf.Write(p)
	}), nil))
	lines := func() string { mu.Lock(); defer mu.Unlock(); s := buf.String(); buf.Reset(); return s }
	clk := &clock{time.Date(2026, 11, 6, 15, 30, 0, 0, time.UTC)}
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: log}
	ctx := context.Background()

	// Window open past the next hour: the 15:00 line has the fields.
	reset.Store(time.Date(2026, 11, 6, 16, 30, 0, 0, time.UTC).Unix())
	left.Store(4000)
	c.GetRepo(ctx, "a", "b")
	clk.t = time.Date(2026, 11, 6, 16, 5, 0, 0, time.UTC)
	c.GetRepo(ctx, "a", "b")
	if l := lines(); !strings.Contains(l, "window_used=1000") || !strings.Contains(l, "elsewhere=999") {
		t.Fatalf("open window: %q", l)
	}
	// A late answer from an older window doesn't reset the count.
	reset.Store(time.Date(2026, 11, 6, 15, 30, 0, 0, time.UTC).Unix())
	left.Store(4900)
	c.GetRepo(ctx, "a", "b")
	if _, _, _, _, elsewhere, _, _ := c.APIUse("a", "b"); elsewhere != 998 { // 1000 used, 2 of them this server's
		t.Fatalf("after a late answer: elsewhere %d, want 998", elsewhere)
	}
	// The window closed before the next hour's first call: no fields.
	clk.t = time.Date(2026, 11, 6, 17, 5, 0, 0, time.UTC)
	reset.Store(time.Date(2026, 11, 6, 18, 0, 0, 0, time.UTC).Unix())
	c.GetRepo(ctx, "a", "b")
	if l := lines(); !strings.Contains(l, "calls last hour") || strings.Contains(l, "window_used") || strings.Contains(l, "elsewhere") {
		t.Fatalf("closed window: %q", l)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// fillPlaces takes every one of path's installation's places in flight;
// the returned func gives them back.
func fillPlaces(t *testing.T, c *Client, path string) (free func()) {
	t.Helper()
	var releases []func()
	for range maxAtOnce {
		r, err := c.acquire(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	return func() {
		for _, r := range releases {
			r()
		}
	}
}

// A call that gives up waiting for a place in flight is never sent, so it
// isn't counted among the hour's calls; a call that was sent still is.
func TestCallGivenUpWaitingIsNotCounted(t *testing.T) {
	t.Parallel()
	// In a synctest bubble with an in-process fake: the 20ms waits below
	// pass on fake time, once every goroutine is blocked.
	synctest.Test(t, func(t *testing.T) {
		clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
		var sent atomic.Int32
		c := &Client{BaseURL: "https://github.invalid", Now: clk.now, Log: quiet,
			HTTP: inProcessClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				w.Write([]byte(`{}`))
			})),
			RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}
		ctx := integration.WithCaller(context.Background(), "sweep")
		if _, err := c.GetRepo(ctx, "acme", "app"); err != nil {
			t.Fatal(err)
		}
		free := fillPlaces(t, c, "/repos/acme/app")
		defer free()
		for _, call := range []func(context.Context) error{
			func(ctx context.Context) error { _, err := c.GetRepo(ctx, "acme", "app"); return err },
			func(ctx context.Context) error { return c.MergePull(ctx, "acme", "app", 1, "abc", "merge") },
		} {
			wctx, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
			err := call(wctx)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("a call over the cap: got %v, want it to give up waiting", err)
			}
		}
		if n := sent.Load(); n != 1 {
			t.Fatalf("%d requests sent, want 1", n)
		}
		for _, u := range c.Usage() {
			if u.Installation == "acme" && u.Calls["sweep"] != 1 {
				t.Fatalf("calls counted: %v, want sweep=1 (the calls given up aren't)", u.Calls)
			}
		}
	})
}

// #1381: a call whose token can't be had (also one cancelled while waiting
// for the App's JWT) is never sent, so it leaves the hour's count as it was,
// for reads and writes alike.
func TestCallWithoutTokenIsNotCounted(t *testing.T) {
	clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	var sent atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sent.Add(1)
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	var fail atomic.Bool
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet,
		RepoToken: func(ctx context.Context, _, _ string) (string, error) {
			if fail.Load() {
				return "", context.Canceled
			}
			return "t", nil
		}}
	ctx := integration.WithCaller(context.Background(), "sweep")
	if _, err := c.GetRepo(ctx, "acme", "app"); err != nil {
		t.Fatal(err)
	}
	fail.Store(true)
	for name, call := range map[string]func() error{
		"read":  func() error { _, err := c.GetRepo(ctx, "acme", "app"); return err },
		"write": func() error { return c.MergePull(ctx, "acme", "app", 1, "abc", "merge") },
	} {
		if err := call(); !errors.Is(err, context.Canceled) {
			t.Fatalf("%s without a token: got %v, want the token's error", name, err)
		}
	}
	if n := sent.Load(); n != 1 {
		t.Fatalf("%d requests sent, want 1", n)
	}
	found := false
	for _, u := range c.Usage() {
		if u.Installation == "acme" {
			found = true
			if u.Calls["sweep"] != 1 {
				t.Fatalf("calls counted: %v, want sweep=1 (the calls without a token aren't)", u.Calls)
			}
		}
	}
	if !found {
		t.Fatal("no usage for acme")
	}
}

// When every place is taken, the time calls had to wait is kept on the
// installation's entry even if the entry was forgotten while the call
// looked for a place, so new work is still held.
func TestFullHoldSurvivesForgottenEntry(t *testing.T) {
	start := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	c := &Client{Log: quiet, RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}
	const key = "installation:acme"
	var drop atomic.Int32 // the clock reading that forgets the entry; 0: none
	var reads atomic.Int32
	c.Now = func() time.Time {
		if n := reads.Add(1); drop.Load() != 0 && n == drop.Load() {
			delete(c.st.keys, key) // the caller holds c.st.mu
		}
		return start
	}
	free := fillPlaces(t, c, "/repos/acme/app")
	defer free()
	// The call over the cap reads the clock once for the entry, and once,
	// under the second lock, for the time it found every place taken: the
	// entry is forgotten between the two.
	reads.Store(0)
	drop.Store(2)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.acquire(ctx, "/repos/acme/app"); err == nil {
		t.Fatal("a place was given while every one was taken")
	}
	drop.Store(0)
	until, held := c.NewWorkHeldUntil("acme", "app")
	if !held || !until.Equal(start.Add(fullHold)) {
		t.Fatalf("held %v until %v, want until %v", held, until, start.Add(fullHold))
	}
}

// #3253: answers from the cache are counted per caller; a caller's calls
// include them.
func TestNotModifiedCountedPerCaller(t *testing.T) {
	var n atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		n.Add(1)
		w.Header().Set("ETag", `"v1"`)
		w.Write([]byte(`{"id":7,"full_name":"acme/app","default_branch":"main"}`))
	}))
	defer srv.Close()
	var logs strings.Builder
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Log: slog.New(slog.NewTextHandler(&logs, nil)),
		RepoToken: func(context.Context, string, string) (string, error) { return "tok", nil }}
	ctx := integration.WithCaller(context.Background(), "merge check")
	for i := 0; i < 3; i++ { // one 200, two 304s
		if _, err := c.GetRepo(ctx, "acme", "app"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := c.GetRepo(integration.WithCaller(context.Background(), "page"), "acme", "app"); err != nil { // a 304 for another caller
		t.Fatal(err)
	}
	u := c.Usage()
	if len(u) != 1 || u[0].Calls["merge check"] != 3 || u[0].CachedBy["merge check"] != 2 || u[0].CachedBy["page"] != 1 || u[0].FromCache != 3 {
		t.Fatalf("usage %+v; want merge check 3 calls, 2 from cache, page 1 from cache, 3 in all", u)
	}
	hu, _ := c.HourUse(context.Background(), "acme", "app")
	if hu.CachedBy["merge check"] != 2 || hu.FromCache != 3 {
		t.Fatalf("hour use %+v", hu)
	}
	c.LogStopping()
	if !strings.Contains(logs.String(), "from_cache_by_caller") || !strings.Contains(logs.String(), "merge check=2") {
		t.Fatalf("log line: %q; want the answers from the cache per caller", logs.String())
	}
}

// The cache's caps stay small next to the server's 512 MiB, so the heap
// never sits near the limit.
func TestCacheCaps(t *testing.T) {
	t.Parallel()
	if maxCachedBody != 256<<10 || maxCacheBytes != 16<<20 {
		t.Fatalf("caps %d per answer, %d in all; want 256 KiB and 16 MiB", maxCachedBody, maxCacheBytes)
	}
}

// An answer the memory cache drops leaves the queue of answers to store,
// so the queue never keeps a body alive that memory let go.
func TestEvictedAnswersLeaveTheQueue(t *testing.T) {
	t.Parallel()
	c := &Client{}
	k := c.KeepAnswers(&memAnswers{rows: map[string]StoredAnswer{}})
	big := make([]byte, maxCachedBody)
	for i := 0; i < 2*maxCacheBytes/maxCachedBody; i++ {
		c.keep("/repos/a/b/x"+strconv.Itoa(i), `"e"`, big)
	}
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.pbytes > c.st.cbytes {
		t.Fatalf("queue holds %d bytes, memory %d", k.pbytes, c.st.cbytes)
	}
	for key, p := range k.pending {
		if _, ok := c.st.cache[key]; p.etag != "" && !ok {
			t.Fatalf("queue keeps %q, which memory dropped", key)
		}
	}
	if len(k.pending) != len(c.st.cache) {
		t.Fatalf("queue holds %d answers, memory %d", len(k.pending), len(c.st.cache))
	}
}

// #4244: signed-in people have their own, smaller caps for keys and kept
// answers: filling them never drops an installation's counts or answer.
func TestPersonKeysNeverEvictInstallations(t *testing.T) {
	t.Parallel()

	c := &Client{}
	now := time.Now()
	c.st.mu.Lock()
	inst := c.st.entry("installation:acme", now)
	inst.calls["page"] = 7
	c.st.mu.Unlock()
	c.keepMem("installation:acme", "/repos/acme/app", `"e"`, []byte(`{}`))

	body := make([]byte, maxCachedBody)
	for i := 0; i < maxPersonKeys+50; i++ {
		login := fmt.Sprintf("user%d", i)
		c.st.mu.Lock()
		c.st.entry(personKey("acme", login), now)
		c.st.entry(personLimitKey(login), now)
		c.st.mu.Unlock()
		c.keepMem(personKey("acme", login), "/repos/acme/app", `"p"`, body)
	}
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if c.st.keys["installation:acme"] != inst || inst.calls["page"] != 7 {
		t.Fatal("filling the person keys dropped the installation's counts")
	}
	if _, ok := c.st.cache["installation:acme\n/repos/acme/app"]; !ok {
		t.Fatal("filling the person answers dropped the installation's answer")
	}
	if len(c.st.pkeys) > maxPersonKeys || len(c.st.keys) > maxPersonKeys+1 {
		t.Fatalf("%d person keys (%d keys in all), cap %d", len(c.st.pkeys), len(c.st.keys), maxPersonKeys)
	}
	if c.st.pbytes > maxPersonCacheBytes || len(c.st.porder) > maxPersonCached {
		t.Fatalf("person answers hold %d bytes in %d entries", c.st.pbytes, len(c.st.porder))
	}
	if _, ok := c.st.keys[personLimitKey("user0")]; ok {
		t.Fatal("the oldest person key was kept over newer ones")
	}
}

// One installation filling its share never pushes out another's answers
// (#3508): the busy one's own oldest go first.
func TestCacheShareIsPerInstallation(t *testing.T) {
	t.Parallel()
	c := &Client{}
	c.keepMem("installation:small", "/repos/s/app", `"e"`, []byte(`{}`))
	for i := 0; i < maxCachedShare*2; i++ {
		c.keepMem("installation:big", "/repos/b/app"+strconv.Itoa(i), `"e"`, []byte(`{}`))
	}
	if _, ok := c.st.cache["installation:small\n/repos/s/app"]; !ok {
		t.Fatal("a big installation pushed out another's answer")
	}
	if n := c.st.gcount["installation:big"]; n != maxCachedShare {
		t.Fatalf("big installation holds %d answers; want its share, %d", n, maxCachedShare)
	}
	if _, ok := c.st.cache["installation:big\n/repos/b/app0"]; ok {
		t.Fatal("the big installation's oldest answer stayed")
	}
	if len(c.st.cache) != len(c.st.order) {
		t.Fatalf("cache has %d entries, order %d", len(c.st.cache), len(c.st.order))
	}
}

// When the pool is full, the installation holding the most gives up its
// oldest, not the newcomer's or a small one's.
func TestFullCacheEvictsFromBiggest(t *testing.T) {
	t.Parallel()
	c := &Client{}
	for g := 0; g < 4; g++ {
		for i := 0; i < maxCachedShare; i++ {
			c.keepMem("installation:g"+strconv.Itoa(g), "/p"+strconv.Itoa(i), `"e"`, []byte(`{}`))
		}
	}
	c.keepMem("installation:new", "/p", `"e"`, []byte(`{}`))
	if _, ok := c.st.cache["installation:new\n/p"]; !ok {
		t.Fatal("the new answer wasn't kept")
	}
	if len(c.st.cache) != maxCached {
		t.Fatalf("pool holds %d; want %d", len(c.st.cache), maxCached)
	}
}
