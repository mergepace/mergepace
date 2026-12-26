package integration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/integration/pipetest"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
)

type oneAddr struct{ a netip.Addr }

func (r oneAddr) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return []netip.Addr{r.a}, nil
}

// fake starts a TLS server that answers in memory (no network) and a Client
// that reaches it as https://example.com. Call it inside a synctest bubble:
// the retries, waits and time limits then run on fake time.
func fake(t *testing.T, h http.HandlerFunc) (*Client, string) {
	t.Helper()
	srv := pipetest.New(t, h)
	c := &Client{Name: "test", Title: "The test service", HTTP: &safehttp.Client{ConfiguredHost: true, Transport: srv.Transport()}}
	return c, "https://example.com"
}

// A read is tried again after a 503 or a 429 (waiting as asked); a write
// that isn't Idempotent is sent once.
func TestRetries(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			switch n.Add(1) {
			case 1:
				w.WriteHeader(http.StatusServiceUnavailable)
			case 2:
				w.Header().Set("Retry-After", "0")
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", "1")
				w.WriteHeader(http.StatusTooManyRequests)
			default:
				w.Write([]byte(`{"ok":true}`))
			}
		})
		var out struct{ OK bool }
		start := time.Now()
		if _, err := c.JSON(context.Background(), Request{URL: base + "/x"}, nil, &out); err != nil || !out.OK || n.Load() != 3 {
			t.Fatalf("GET with retries: %v %+v after %d calls", err, out, n.Load())
		}
		if took := time.Since(start); took < 900*time.Millisecond {
			t.Fatalf("the rate-limit reset (1 second) wasn't waited: %v", took)
		}
		n.Store(0)
		resp, err := c.Do(context.Background(), Request{Method: http.MethodPost, URL: base + "/x", Body: []byte("{}")})
		if err != nil || resp.Status != http.StatusServiceUnavailable || n.Load() != 1 {
			t.Fatalf("POST: %v %+v after %d calls, want one 503", err, resp, n.Load())
		}
		// Idempotent writes are tried again.
		n.Store(0)
		if resp, err := c.Do(context.Background(), Request{Method: http.MethodPut, URL: base + "/x", Idempotent: true}); err != nil || resp.Status != http.StatusOK || n.Load() != 3 {
			t.Fatalf("idempotent PUT: %v %+v after %d calls", err, resp, n.Load())
		}
		// Retries: -1 is none.
		c.Retries = -1
		n.Store(0)
		if resp, _ := c.Do(context.Background(), Request{URL: base + "/x"}); resp.Status != http.StatusServiceUnavailable || n.Load() != 1 {
			t.Fatalf("no retries: %+v after %d calls", resp, n.Load())
		}
	})
}

// An answer that asks for a longer wait than fits is returned at once.
func TestLongRetryAfterIsReturned(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		})
		start := time.Now()
		_, err := c.JSON(context.Background(), Request{URL: base + "/x"}, nil, nil)
		var e *Error
		if !errors.As(err, &e) || e.Status != 429 || e.RetryIn != time.Hour || n.Load() != 1 || time.Since(start) > time.Second {
			t.Fatalf("got %v (%+v) after %d calls", err, e, n.Load())
		}
		if !strings.Contains(err.Error(), "try again in 1 hour") {
			t.Fatalf("message: %q", err)
		}
	})
}

// Errors are plain words: never the query, a header value, a secret or
// the answer's body.
func TestErrorsHoldNoSecrets(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const secret = "s3cr3t-9f"
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			fmt.Fprintf(w, "boom %s %s", r.URL.RawQuery, r.Header.Get("Authorization"))
		})
		c.Retries = -1
		_, err := c.JSON(context.Background(), Request{URL: base + "/items?token=" + secret, Header: http.Header{"Authorization": {"Bearer " + secret}}}, nil, nil)
		if err == nil || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "boom") || strings.Contains(err.Error(), "/items") {
			t.Fatalf("error: %v", err)
		}
		// A transport error too.
		block := make(chan struct{})
		defer close(block)
		// The time limit covers the connection too: the call is sent and waits
		// for an answer that never comes.
		c2, base2 := fake(t, func(w http.ResponseWriter, r *http.Request) { <-block })
		c2.HTTP.Timeout = 2 * time.Second
		c2.Retries = -1
		_, err = c2.Do(context.Background(), Request{URL: base2 + "/items?token=" + secret})
		var e *Error
		if !errors.As(err, &e) || !e.Timeout || !e.Sent || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "items") {
			t.Fatalf("timeout error: %v %+v", err, e)
		}
		// A private address is refused before anything is sent, and not
		// retried.
		c3 := &Client{HTTP: &safehttp.Client{Resolver: oneAddr{netip.MustParseAddr("10.0.0.1")}}}
		if _, err := c3.Do(context.Background(), Request{URL: "https://example.com/x?token=" + secret}); !errors.Is(err, safehttp.ErrBlocked) || strings.Contains(err.Error(), secret) {
			t.Fatalf("private address: %v", err)
		}
	})
}

// No more than PerHost calls run at once to one host, and the slots are
// forgotten when no call uses them.
func TestPerHostLimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var now, most atomic.Int32
		release := make(chan struct{})
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			n := now.Add(1)
			for {
				m := most.Load()
				if n <= m || most.CompareAndSwap(m, n) {
					break
				}
			}
			<-release
			now.Add(-1)
		})
		c.PerHost = 2
		var wg sync.WaitGroup
		for i := 0; i < 6; i++ {
			wg.Add(1)
			go func() { defer wg.Done(); c.Do(context.Background(), Request{URL: base + "/x"}) }()
		}
		// Every call that can get in is in once all are blocked: two, if the
		// limit holds.
		synctest.Wait()
		close(release)
		wg.Wait()
		if most.Load() != 2 {
			t.Fatalf("at most %d calls at once, want 2", most.Load())
		}
		c.mu.Lock()
		left := len(c.hosts)
		c.mu.Unlock()
		if left != 0 {
			t.Fatalf("%d host slots kept after the calls", left)
		}
	})
}

// Pages follows Link headers on the same host, stops at MaxItems, and
// refuses a next page elsewhere.
func TestPages(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var host string
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			p, _ := strconv.Atoi(r.URL.Query().Get("page"))
			if p == 0 {
				p = 1
			}
			switch {
			case r.URL.Path == "/elsewhere":
				w.Header().Set("Link", `<https://other.example/items?page=2>; rel="next"`)
			case p < 4:
				w.Header().Set("Link", fmt.Sprintf(`<%s/items?page=%d>; rel="next", <%s/items?page=4>; rel="last"`, host, p+1, host))
			}
			fmt.Fprintf(w, `[%d,%d]`, p*10, p*10+1)
		})
		host = base
		read := func(r *Response) ([]int, string, error) {
			var items []int
			if err := json.Unmarshal(r.Body, &items); err != nil {
				return nil, "", err
			}
			return items, NextLink(r.Header), nil
		}
		got, err := Pages(context.Background(), c, Request{URL: base + "/items"}, read)
		if err != nil || fmt.Sprint(got.Items) != "[10 11 20 21 30 31 40 41]" || got.More {
			t.Fatalf("all pages: %+v %v", got, err)
		}
		c.MaxItems = 3
		got, err = Pages(context.Background(), c, Request{URL: base + "/items"}, read)
		if err != nil || fmt.Sprint(got.Items) != "[10 11 20]" || !got.More {
			t.Fatalf("capped: %+v %v", got, err)
		}
		c.MaxItems = 0
		if _, err := Pages(context.Background(), c, Request{URL: base + "/elsewhere"}, read); err == nil || !strings.Contains(err.Error(), "another address") {
			t.Fatalf("next page on another host: %v", err)
		}
	})
}

func TestNextLinkAndPageNumber(t *testing.T) {
	h := http.Header{"Link": {`<https://a.example/x?page=1>; rel="prev", <https://a.example/x?page=3>; rel="next"`}}
	if got := NextLink(h); got != "https://a.example/x?page=3" {
		t.Fatalf("NextLink = %q", got)
	}
	if got := NextLink(http.Header{"Link": {`<https://a.example/x?page=9>; rel="last"`}}); got != "" {
		t.Fatalf("no next: %q", got)
	}
	if got := NextPageNumber("https://a.example/x?q=1", "page"); got != "https://a.example/x?page=2&q=1" {
		t.Fatalf("NextPageNumber = %q", got)
	}
	if got := NextPageNumber("https://a.example/x?page=7", "page"); got != "https://a.example/x?page=8" {
		t.Fatalf("NextPageNumber = %q", got)
	}
}

func TestRetryAfterHeaders(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		h    http.Header
		want time.Duration
		ok   bool
	}{
		{http.Header{}, 0, false},
		{http.Header{"Retry-After": {"30"}}, 30 * time.Second, true},
		{http.Header{"Retry-After": {"0"}}, 0, false},
		{http.Header{"Retry-After": {"999999999"}}, 24 * time.Hour, true},
		{http.Header{"Retry-After": {now.Add(2 * time.Minute).Format(http.TimeFormat)}}, 2 * time.Minute, true},
		{http.Header{"X-Ratelimit-Remaining": {"0"}, "X-Ratelimit-Reset": {strconv.FormatInt(now.Add(5*time.Minute).Unix(), 10)}}, 5 * time.Minute, true},
		{http.Header{"Ratelimit-Remaining": {"0"}, "Ratelimit-Reset": {"12"}}, 12 * time.Second, true},
		{http.Header{"X-Ratelimit-Remaining": {"4"}, "X-Ratelimit-Reset": {"12"}}, 0, false},
	} {
		got, ok := RetryAfter(c.h, now)
		if got != c.want || ok != c.ok {
			t.Errorf("RetryAfter(%v) = %v %v, want %v %v", c.h, got, ok, c.want, c.ok)
		}
	}
}

// With Health, a target that keeps failing is backed off and named
// unavailable; one good answer makes it working again.
func TestHealthBacksOff(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var down atomic.Bool
		down.Store(true)
		var n atomic.Int32
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			if down.Load() {
				w.WriteHeader(http.StatusBadGateway)
			}
		})
		now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
		c.Now = func() time.Time { return now }
		c.Health = &Health{}
		c.Retries = -1
		post := func() error {
			_, err := c.Do(context.Background(), Request{Method: http.MethodPost, URL: base + "/x"})
			return err
		}
		post()
		post()
		st := c.Health.Get("test", Target(base))
		if st.State != Unavailable || st.Failures != 2 || st.Reason != "answered 502" || !st.Since.Equal(now) {
			t.Fatalf("after two failures: %+v", st)
		}
		if !strings.HasPrefix(st.String(), "unavailable since Nov 1, 12:00 UTC (answered 502)") {
			t.Fatalf("String: %q", st)
		}
		err := post()
		var e *Error
		if !errors.As(err, &e) || !e.Unavailable || e.RetryIn <= 0 || e.RetryIn > 30*time.Second || n.Load() != 2 {
			t.Fatalf("backed off: %v %+v, %d calls", err, e, n.Load())
		}
		down.Store(false)
		now = now.Add(time.Minute)
		if err := post(); err != nil || c.Health.Get("test", Target(base)).State != Working {
			t.Fatalf("after recovery: %v %+v", err, c.Health.Get("test", Target(base)))
		}
	})
}

func TestHealthBackoffAndCap(t *testing.T) {
	at := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	h := &Health{MaxTargets: 10}
	for i := 0; i < 30; i++ {
		h.Record("x", "down.example", at, time.Second, "no answer in time")
	}
	st := h.Get("x", "down.example")
	if wait := st.RetryAt.Sub(at.Add(time.Second)); wait > LongestBackoff || wait < LongestBackoff*9/10 {
		t.Fatalf("after 30 failures the wait is %v, want about %v", wait, LongestBackoff)
	}
	h.Record("x", "slow.example", at, 6*time.Second, "")
	if st := h.Get("x", "slow.example"); st.State != Slow || st.String() != "slow" {
		t.Fatalf("slow: %+v", st)
	}
	for i := 0; i < 50; i++ {
		h.Record("x", fmt.Sprintf("t%d.example", i), at.Add(time.Duration(i)*time.Second), 0, "")
	}
	if n := len(h.Snapshot("x")); n > 10 {
		t.Fatalf("holds %d targets, want at most 10", n)
	}
	if st := h.Get("x", "down.example"); st.State != Unavailable {
		t.Fatalf("an unavailable target was forgotten before working ones: %+v", st)
	}
	var nilH *Health
	nilH.Record("x", "a", at, 0, "down")
	if st := nilH.Get("x", "a"); st.State != Working {
		t.Fatalf("nil health: %+v", st)
	}
}

// A negative Retry-After says nothing usable, and a very negative or huge
// one doesn't overflow.
func TestRetryAfterNegativeAndHuge(t *testing.T) {
	now := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	for _, v := range []string{"-1", "-9223372036854775808", "-9223372036"} {
		if got, ok := RetryAfter(http.Header{"Retry-After": {v}}, now); ok || got != 0 {
			t.Errorf("Retry-After %s = %v %v, want unusable", v, got, ok)
		}
	}
}

// A huge RetryWait saturates at the longest wait instead of overflowing.
func TestBackoffSaturates(t *testing.T) {
	for _, base := range []time.Duration{time.Millisecond, time.Hour, time.Duration(1<<62 + 1), time.Duration(1<<63 - 1)} {
		c := &Client{RetryWait: base}
		for attempt := 0; attempt < 40; attempt++ {
			d := c.backoff(attempt)
			if d <= 0 || d > maxRetryWait {
				t.Fatalf("RetryWait %v, attempt %d: backoff %v, want within (0, %v]", base, attempt, d, maxRetryWait)
			}
		}
	}
}

// A call that ran out of the caller's own time says nothing about the
// target: Health doesn't record "no answer in time".
func TestCallersDeadlineIsNotTheTargetsFault(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			<-r.Context().Done()
			// Never answer: returning normally would send an empty 200 that can
			// reach the client just as its deadline passes, and the call would
			// then (rightly) not be an error.
			panic(http.ErrAbortHandler)
		})
		c.Health = &Health{}
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if _, err := c.Do(ctx, Request{URL: base + "/x"}); err == nil {
			t.Fatal("no error from a call that ran out of time")
		}
		if st := c.Health.Get("test", Target(base+"/x")); st.State == Unavailable {
			t.Fatalf("health blamed the target for the caller's deadline: %v", st)
		}
	})
}

// A rate-limit refusal is a typed error with its reset time, and no call
// is made to that host until then.
func TestRateLimitStopsCallsUntilReset(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "600")
			w.WriteHeader(http.StatusForbidden)
		})
		now := time.Date(2026, 11, 6, 12, 50, 0, 0, time.UTC)
		c.Now = func() time.Time { return now }
		_, err := c.JSON(context.Background(), Request{URL: base + "/x"}, nil, nil)
		var e *Error
		if !errors.As(err, &e) || !e.RateLimited || !e.Sent || !e.Until.Equal(now.Add(10*time.Minute)) {
			t.Fatalf("got %v (%+v), want a rate limit until 13:00", err, e)
		}
		l, ok := AsLimit(err)
		if !ok || l.LimitText(now) != "Test service's API limit for this connection is used up until 13:00 UTC (in 10 min)." {
			t.Fatalf("limit: %v %q", ok, l.LimitText(now))
		}
		for i := 0; i < 3; i++ {
			_, err = c.Do(context.Background(), Request{URL: base + "/y"})
			if !errors.As(err, &e) || !e.RateLimited || e.Sent {
				t.Fatalf("while limited: got %v", err)
			}
		}
		if n.Load() != 1 {
			t.Fatalf("%d calls while limited, want 1", n.Load())
		}
		now = now.Add(11 * time.Minute)
		c.Do(context.Background(), Request{URL: base + "/y"})
		if n.Load() != 2 {
			t.Fatalf("no call after the reset")
		}
	})
}

// A 403 without a rate limit is a refused token, not a limit.
func TestForbiddenIsNotALimit(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
		})
		_, err := c.JSON(context.Background(), Request{URL: base + "/x"}, nil, nil)
		if _, ok := AsLimit(err); ok || !strings.Contains(err.Error(), "check the token") {
			t.Fatalf("got %v", err)
		}
	})
}

// With a fifth of the budget left, background calls wait for the reset and
// normal ones go on (#573).
func TestBudgetReserve(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			w.Header().Set("RateLimit-Limit", "100")
			w.Header().Set("RateLimit-Remaining", "10")
			w.Header().Set("RateLimit-Reset", "600")
		})
		now := time.Date(2026, 11, 6, 12, 50, 0, 0, time.UTC)
		c.Now = func() time.Time { return now }
		if _, err := c.Do(context.Background(), Request{URL: base + "/x"}); err != nil {
			t.Fatal(err)
		}
		_, err := c.Do(WithPriority(context.Background(), Background), Request{URL: base + "/x"})
		l, ok := AsLimit(err)
		if !ok || n.Load() != 1 || !strings.Contains(l.LimitText(now), "nearly used up (10 of 100 left until 13:00 UTC") {
			t.Fatalf("background: got %v after %d calls", err, n.Load())
		}
		if _, err := c.Do(context.Background(), Request{URL: base + "/x"}); err != nil || n.Load() != 2 {
			t.Fatalf("normal: %v after %d calls", err, n.Load())
		}
	})
}

// A full budget list keeps known hosts: updating a host it already holds
// keeps the others' numbers.
func TestBudgetListKeepsKnownHosts(t *testing.T) {
	c := &Client{}
	h := http.Header{}
	h.Set("RateLimit-Limit", "100")
	h.Set("RateLimit-Remaining", "50")
	h.Set("RateLimit-Reset", "60")
	for i := 0; i < maxLimited; i++ {
		c.noteBudget("h"+strconv.Itoa(i), h)
	}
	c.noteBudget("h0", h)
	if c.budget.Len() != maxLimited {
		t.Fatalf("updating a known host cleared the list: %d left", c.budget.Len())
	}
	c.noteBudget("new", h)
	if c.budget.Len() > maxLimited {
		t.Fatalf("list grew past its cap: %d", c.budget.Len())
	}
}

// A Client whose HTTP is a configured-host safehttp.Client (the git host's
// API, on a private address here) keeps retries, Retry-After, rate-limit
// waits, Health and secret-free errors.
func TestConfiguredHostKeepsTheClientsRules(t *testing.T) {
	t.Parallel()
	synctest.Test(t, testConfiguredHostKeepsTheClientsRules)
}

func testConfiguredHostKeepsTheClientsRules(t *testing.T) {
	const secret = "s3cr3t-token-4b"
	var mode atomic.Value
	mode.Store("retry")
	var n atomic.Int32
	srv := pipetest.New(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c := n.Add(1)
		switch mode.Load() {
		case "retry":
			if c == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			w.Write([]byte(`{"ok":true}`))
		case "retry-after":
			w.Header().Set("Retry-After", "3600")
			w.WriteHeader(http.StatusTooManyRequests)
		case "fail":
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprintf(w, "boom %s %s", r.URL.RawQuery, r.Header.Get("Authorization"))
		case "limit":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", "600")
			w.WriteHeader(http.StatusForbidden)
		}
	}))
	now := time.Date(2026, 11, 23, 12, 50, 0, 0, time.UTC)
	c := &Client{
		Name: "test", Title: "The test service",
		Now: func() time.Time { return now }, Health: &Health{},
		HTTP: &safehttp.Client{ConfiguredHost: true, Transport: srv.Transport()},
	}
	base := "https://example.com"
	auth := http.Header{"Authorization": {"Bearer " + secret}}

	var out struct{ OK bool }
	if _, err := c.JSON(context.Background(), Request{URL: base + "/x", Header: auth}, nil, &out); err != nil || !out.OK || n.Load() != 2 {
		t.Fatalf("a read after a 503: %v %+v after %d calls, want 2 calls", err, out, n.Load())
	}
	if st := c.Health.Get("test", Target(base)); st.State != Working {
		t.Fatalf("health after a good answer: %+v", st)
	}

	mode.Store("fail")
	c.Retries = -1
	_, err := c.JSON(context.Background(), Request{URL: base + "/items?token=" + secret, Header: auth}, nil, nil)
	for e := err; e != nil; e = errors.Unwrap(e) {
		if strings.Contains(e.Error(), secret) || strings.Contains(e.Error(), "boom") || strings.Contains(e.Error(), "/items") {
			t.Fatalf("an error in the chain holds the query, a secret or the body: %q", e.Error())
		}
	}
	if err == nil {
		t.Fatal("a 502: no error")
	}
	if st := c.Health.Get("test", Target(base)); st.Failures != 1 || st.Reason != "answered 502" || strings.Contains(st.String(), secret) {
		t.Fatalf("health after a 502: %+v", st)
	}

	mode.Store("limit")
	n.Store(0)
	_, err = c.JSON(context.Background(), Request{URL: base + "/x", Header: auth}, nil, nil)
	var e *Error
	if !errors.As(err, &e) || !e.RateLimited || !e.Until.Equal(now.Add(10*time.Minute)) {
		t.Fatalf("rate limit: got %v (%+v), want one until 13:00", err, e)
	}
	if _, err = c.Do(context.Background(), Request{URL: base + "/y", Header: auth}); !errors.As(err, &e) || !e.RateLimited || e.Sent || n.Load() != 1 {
		t.Fatalf("while limited: got %v after %d calls, want nothing sent", err, n.Load())
	}
	now = now.Add(11 * time.Minute)
	c.Do(context.Background(), Request{URL: base + "/y", Header: auth})
	if n.Load() != 2 {
		t.Fatal("no call after the reset")
	}

	// An answer asking for a longer wait than fits is returned at once.
	mode.Store("retry-after")
	c.Retries = 0
	now = now.Add(11 * time.Minute) // past the limit the last call met again
	n.Store(0)
	_, err = c.JSON(context.Background(), Request{URL: base + "/x", Header: auth}, nil, nil)
	if !errors.As(err, &e) || e.Status != 429 || e.RetryIn != time.Hour || n.Load() != 1 {
		t.Fatalf("Retry-After: got %v (%+v) after %d calls", err, e, n.Load())
	}
}

// A redirect is returned with its status and Location on the error, never
// followed and never tried again; OnRetry sees each attempt that is tried
// again, with its answer.
func TestRedirectAndOnRetry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var n atomic.Int32
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			n.Add(1)
			switch r.URL.Path {
			case "/moved":
				w.Header().Set("Location", "/new?token=s3cret")
				w.WriteHeader(http.StatusMovedPermanently)
			case "/flaky":
				if n.Load() < 3 {
					w.WriteHeader(http.StatusBadGateway)
					return
				}
				w.Write([]byte(`{}`))
			}
		})
		_, err := c.Do(context.Background(), Request{URL: base + "/moved"})
		var e *Error
		if !errors.As(err, &e) || e.Status != http.StatusMovedPermanently || e.Location != "/new?token=s3cret" || n.Load() != 1 {
			t.Fatalf("a 301: err = %v (%+v) after %d calls, want its status and Location, one call", err, e, n.Load())
		}
		if strings.Contains(err.Error(), "s3cret") || strings.Contains(err.Error(), "/new") {
			t.Fatalf("the message shows the Location: %q", err.Error())
		}
		var seen []int
		c.OnRetry = func(_ context.Context, resp *Response, err error) {
			if resp != nil {
				seen = append(seen, resp.Status)
			}
		}
		n.Store(0)
		if resp, err := c.Do(context.Background(), Request{URL: base + "/flaky"}); err != nil || resp.Status != http.StatusOK || n.Load() != 3 {
			t.Fatalf("flaky: %v after %d calls", err, n.Load())
		}
		if len(seen) != 2 || seen[0] != http.StatusBadGateway || seen[1] != http.StatusBadGateway {
			t.Fatalf("OnRetry saw %v, want two 502s", seen)
		}
	})
}

// A body that fails to read is an error without secrets; a body cut at
// MaxBody is still an answer.
func TestBodyReadFailureIsAnError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const secret = "s3cr3t-9f"
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "partial")
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler) // closes the connection mid-body
		})
		c.Retries = -1
		resp, err := c.Do(context.Background(), Request{URL: base + "/items?token=" + secret})
		var e *Error
		if err == nil || resp != nil || !errors.As(err, &e) || !e.Sent || strings.Contains(err.Error(), secret) || strings.Contains(err.Error(), "items") {
			t.Fatalf("closed body: resp=%v err=%v", resp, err)
		}

		// A body that stalls past the time limit.
		block := make(chan struct{})
		defer close(block)
		c2, base2 := fake(t, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "100")
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, "partial")
			w.(http.Flusher).Flush()
			<-block
		})
		c2.Retries = -1
		// On fake time the limit hits only once the call is blocked on the body.
		c2.HTTP.Timeout = 3 * time.Second
		resp, err = c2.Do(context.Background(), Request{URL: base2 + "/items?token=" + secret})
		if err == nil || resp != nil || !errors.As(err, &e) || !e.Timeout || !e.Sent || strings.Contains(err.Error(), secret) {
			t.Fatalf("stalled body: resp=%v err=%v", resp, err)
		}

		// A body cut at MaxBody is an answer.
		c3, base3 := fake(t, func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, "0123456789") })
		c3.MaxBody = 4
		resp, err = c3.Do(context.Background(), Request{URL: base3 + "/x"})
		if err != nil || string(resp.Body) != "0123" {
			t.Fatalf("cut body: %v %v", resp, err)
		}
	})
}

// Only a 401 is a refused sign-in: a 403 (a page or a rate limit), a 5xx
// (down) and a timeout (slow) aren't.
func TestSignInRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		status := map[string]int{"/401": 401, "/403": 403, "/limit": 403, "/503": 503}
		block := make(chan struct{})
		defer close(block)
		c, base := fake(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/slow" {
				<-block
				return
			}
			if r.URL.Path == "/limit" {
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			}
			w.WriteHeader(status[r.URL.Path])
		})
		c.Retries = -1
		c.HTTP.Timeout = time.Second
		// In order: a rate limit holds every later call to the host.
		for _, tc := range []struct {
			path string
			want bool
		}{{"/401", true}, {"/403", false}, {"/503", false}, {"/slow", false}, {"/limit", false}} {
			path, want := tc.path, tc.want
			_, err := c.JSON(context.Background(), Request{URL: base + path}, nil, nil)
			if err == nil {
				t.Fatalf("%s: no error", path)
			}
			if got := IsSignInRefused(err); got != want {
				t.Errorf("%s: refused %v, want %v (%v)", path, got, want, err)
			}
			if got := IsSignInRefused(fmt.Errorf("wrapped: %w", err)); got != want {
				t.Errorf("%s wrapped: refused %v, want %v", path, got, want)
			}
		}
		if IsSignInRefused(errors.New("401")) || !SignInRefusedStatus(401) || SignInRefusedStatus(403) || SignInRefusedStatus(0) {
			t.Fatal("SignInRefusedStatus")
		}
	})
}
