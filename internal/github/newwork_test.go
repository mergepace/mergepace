package github

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/launcher"
)

// New work waits while the hourly budget has less than a tenth left, until
// the reset (#719).
func TestNewWorkHeldByHourlyBudget(t *testing.T) {
	clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	reset := clk.t.Add(40 * time.Minute)
	var left atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Remaining", strconv.Itoa(int(left.Load())))
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet}
	if _, held := c.NewWorkHeldUntil("acme", "app"); held {
		t.Fatal("held with nothing known")
	}
	left.Store(600) // 12%
	c.GetRepo(context.Background(), "acme", "app")
	if _, held := c.NewWorkHeldUntil("acme", "app"); held {
		t.Fatal("held at 12% left")
	}
	left.Store(400) // 8%
	c.GetRepo(context.Background(), "acme", "app")
	until, held := c.NewWorkHeldUntil("acme", "app")
	if !held || !until.Equal(reset) {
		t.Fatalf("at 8%% left: held %v until %v, want until %v", held, until, reset)
	}
	clk.t = reset
	if _, held := c.NewWorkHeldUntil("acme", "app"); held {
		t.Fatal("still held after the reset")
	}
}

// A secondary-limit answer holds new work until the limit ends.
func TestNewWorkHeldBySecondaryLimit(t *testing.T) {
	clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "120")
		http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, http.StatusForbidden)
	}))
	defer srv.Close()
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), Now: clk.now, Log: quiet}
	c.MergePull(context.Background(), "acme", "app", 1, "abc", "merge")
	until, held := c.NewWorkHeldUntil("acme", "app")
	if !held || !until.Equal(clk.t.Add(2*time.Minute)) {
		t.Fatalf("held %v until %v", held, until)
	}
}

// Writes are counted against the secondary limits: at 80% of the per-minute
// one new work waits until enough of them are a minute old; the per-hour
// one likewise. Installations are counted apart.
func TestNewWorkHeldByWrites(t *testing.T) {
	start := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	clk := &clock{start}
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{}`))
	}))
	defer srv.Close()
	app := func(context.Context, string, string) (string, error) { return "ghs_installation", nil }
	c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), RepoToken: app, Now: clk.now, Log: quiet}
	minute := int(WriteHoldShare * SecondaryPerMinute)
	for i := 0; i < minute-1; i++ {
		clk.t = start.Add(time.Duration(i) * 100 * time.Millisecond)
		if err := c.MergePull(context.Background(), "acme", "app", 1, "abc", "merge"); err != nil {
			t.Fatal(err)
		}
	}
	if _, held := c.NewWorkHeldUntil("acme", "app"); held {
		t.Fatalf("held at %d writes a minute", minute-1)
	}
	c.MergePull(context.Background(), "acme", "app", 1, "abc", "merge")
	until, held := c.NewWorkHeldUntil("acme", "app")
	if !held || !until.Equal(start.Add(time.Minute)) {
		t.Fatalf("at %d writes: held %v until %v", minute, held, until)
	}
	if _, held := c.NewWorkHeldUntil("other", "app"); held {
		t.Fatal("another installation's account is held too")
	}
	clk.t = start.Add(time.Minute)
	if _, held := c.NewWorkHeldUntil("acme", "app"); held {
		t.Fatal("still held a minute later")
	}

	// The hour: spread so no minute reaches its own hold.
	c = &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv), RepoToken: app, Now: clk.now, Log: quiet}
	hour := int(WriteHoldShare * SecondaryPerHour)
	for i := 0; i < hour; i++ {
		clk.t = start.Add(time.Duration(i) * 6 * time.Second) // 10 a minute
		c.MergePull(context.Background(), "acme", "app", 1, "abc", "merge")
	}
	until, held = c.NewWorkHeldUntil("acme", "app")
	if !held || !until.Equal(start.Add(time.Hour)) {
		t.Fatalf("at %d writes an hour: held %v until %v", hour, held, until)
	}
}

func TestWritesStayBounded(t *testing.T) {
	clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
	c := &Client{Now: clk.now, Log: quiet}
	for i := 0; i < 3*maxWrites; i++ {
		c.noteWrite("/repos/acme/app/labels")
	}
	if n := len(c.st.keys["token"].writes); n != maxWrites {
		t.Fatalf("%d writes kept, want %d", n, maxWrites)
	}
	clk.t = clk.t.Add(time.Hour + time.Second)
	c.noteWrite("/repos/acme/app/labels")
	if n := len(c.st.keys["token"].writes); n != 1 {
		t.Fatalf("%d writes kept an hour later, want 1", n)
	}
}

// At most maxAtOnce requests are in flight at once per installation
// (GitHub's secondary limit of about 100 at once): a further call waits
// for a free place, until its context ends, and new work waits while calls
// had to wait (#573).
//
// It runs in a synctest bubble with an in-process fake: synctest.Wait returns
// once every call is at the fake or waiting for a place, and the 50ms wait
// passes on fake time.
func TestRequestsAtOnceCapped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
		var inFlight, most atomic.Int32
		arrived := make(chan struct{}, maxAtOnce+10)
		unblock := make(chan struct{})
		c := &Client{BaseURL: "https://github.invalid", Now: clk.now, Log: quiet,
			HTTP: inProcessClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				n := inFlight.Add(1)
				defer inFlight.Add(-1)
				for {
					m := most.Load()
					if n <= m || most.CompareAndSwap(m, n) {
						break
					}
				}
				arrived <- struct{}{}
				<-unblock
				w.Write([]byte(`{}`))
			})),
			RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}
		defer func() {
			select {
			case <-unblock:
			default:
				close(unblock) // a failed test never leaves requests hanging
			}
		}()

		done := make(chan error, maxAtOnce+1)
		for range maxAtOnce {
			go func() { _, err := c.GetRepo(context.Background(), "acme", "app"); done <- err }()
		}
		synctest.Wait()
		if n := len(arrived); n != maxAtOnce {
			t.Fatalf("%d requests reached the server, want %d", n, maxAtOnce)
		}
		if _, held := c.NewWorkHeldUntil("acme", "app"); held {
			t.Fatal("new work held before any call had to wait")
		}

		// One more waits; when its context ends it is never sent.
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		_, err := c.GetRepo(ctx, "acme", "app")
		cancel()
		if err == nil {
			t.Fatal("a call over the cap was answered while every place was taken")
		}
		if n := len(arrived); n != maxAtOnce {
			t.Fatalf("%d requests reached the server, want %d (the call over the cap was sent)", n, maxAtOnce)
		}
		until, held := c.NewWorkHeldUntil("acme", "app")
		if !held || !until.Equal(clk.t.Add(fullHold)) {
			t.Fatalf("after a call waited: held %v until %v, want until %v", held, until, clk.t.Add(fullHold))
		}
		// Another installation has places of its own.
		go func() { _, err := c.GetRepo(context.Background(), "other", "app"); done <- err }()
		synctest.Wait()
		if n := len(arrived); n != maxAtOnce+1 {
			t.Fatalf("%d requests reached the server, want %d (another installation's call waited)", n, maxAtOnce+1)
		}

		// Another call waits for a place and is sent once one frees up.
		late := make(chan error, 1)
		go func() { _, err := c.GetRepo(context.Background(), "acme", "app"); late <- err }()
		close(unblock)
		for range maxAtOnce + 1 {
			if err := <-done; err != nil {
				t.Fatal(err)
			}
		}
		if err := <-late; err != nil {
			t.Fatal(err)
		}
		if got := int(most.Load()); got > maxAtOnce+1 { // acme's cap plus other's one call
			t.Fatalf("%d requests in flight at once, want at most %d", got, maxAtOnce+1)
		}

		// The hold ends fullHold after calls last waited.
		clk.t = until
		if _, held := c.NewWorkHeldUntil("acme", "app"); held {
			t.Fatal("still held after fullHold")
		}
	})
}

// A write over the cap waits for a place like a read: it is never sent
// while every place is taken, new work is held, and it is sent once a
// place frees up. In a synctest bubble, so the 20ms wait is on fake time.
func TestWritesAtOnceCapped(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		clk := &clock{time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)}
		var sent atomic.Int32
		c := &Client{BaseURL: "https://github.invalid", Now: clk.now, Log: quiet,
			HTTP: inProcessClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				sent.Add(1)
				w.Write([]byte(`{}`))
			})),
			RepoToken: func(context.Context, string, string) (string, error) { return "t", nil }}
		free := fillPlaces(t, c, "/repos/acme/app")
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		err := c.MergePull(ctx, "acme", "app", 1, "abc", "merge")
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) || sent.Load() != 0 {
			t.Fatalf("a write over the cap: got %v with %d sent, want it to give up unsent", err, sent.Load())
		}
		if n := len(c.st.keys["installation:acme"].writes); n != 0 {
			t.Fatalf("%d writes counted against the secondary limits, want 0", n)
		}
		if until, held := c.NewWorkHeldUntil("acme", "app"); !held || !until.Equal(clk.t.Add(fullHold)) {
			t.Fatalf("held %v until %v, want until %v", held, until, clk.t.Add(fullHold))
		}
		free()
		if err := c.MergePull(context.Background(), "acme", "app", 1, "abc", "merge"); err != nil || sent.Load() != 1 {
			t.Fatalf("with a free place: got %v with %d sent", err, sent.Load())
		}
	})
}

// roundTripFunc is an http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A workflow start that can't get a place in flight before its context
// ends is never sent, and says so.
func TestDispatchWaitsForAPlace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var c *Client
	var posts atomic.Int32
	rt := roundTripFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != http.MethodGet {
			posts.Add(1)
			return &http.Response{StatusCode: http.StatusNoContent, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		// While the default branch is read, every place for the start fills
		// up (the read's own place frees up after it), and the start's
		// context ends.
		full := make(chan struct{}, maxAtOnce)
		for range maxAtOnce {
			full <- struct{}{}
		}
		c.st.mu.Lock()
		c.st.keys["token"].inFlight = full
		c.st.mu.Unlock()
		cancel()
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{},
			Body: io.NopCloser(strings.NewReader(`{"default_branch":"main"}`)), Request: r}, nil
	})
	c = &Client{BaseURL: "https://github.invalid", HTTP: &http.Client{Transport: rt}, Log: quiet}
	d := &Dispatcher{Client: c}
	out, err := d.Dispatch(ctx, "acme/app", "agent.yml", nil)
	if err == nil || out.Result != launcher.ResultFailed || !strings.Contains(out.Detail, "Nothing was sent; try again later.") {
		t.Fatalf("got %+v, %v; want failed, nothing sent", out, err)
	}
	if posts.Load() != 0 {
		t.Fatal("the start was sent without a place in flight")
	}
}
