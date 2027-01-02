package integration

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/listcache"
)

// The Client's defaults.
const (
	DefaultCallTimeout = 30 * time.Second // a whole call, retries included
	DefaultRetries     = 2                // extra tries of a call that may be sent again
	DefaultRetryWait   = 500 * time.Millisecond
	DefaultPerHost     = 4       // calls at once to one host
	DefaultMaxItems    = 500     // items one Pages call reads
	DefaultMaxBody     = 1 << 20 // bytes of an answer read
	// maxRetryWait is the longest a call waits before trying again; an
	// answer asking for longer is returned for the caller to back off.
	maxRetryWait = 30 * time.Second
	// maxPages bounds one Pages call even when pages come back empty.
	maxPages = 100
)

// Client is the outbound client every integration uses, on top of
// safehttp: JSON over HTTPS to public addresses only, a time limit per
// call, retries with backoff and jitter that honour Retry-After and the
// common rate-limit headers, a limit on calls at once per host, a page
// iterator (Pages), and errors in plain words that never hold the URL's
// path or query, a header value or a secret. With Health set, it records
// how each target answers and backs off a target that keeps failing.
//
// The zero value is ready to use and safe for concurrent use; set the
// fields before the first call.
type Client struct {
	// Name is the integration's registered name (its Spec's), for health
	// and for errors.
	Name string
	// Title is what errors call the service, e.g. "The webhook"; "The
	// service" when empty.
	Title string
	// HTTP makes each attempt; a default safehttp.Client when nil. Its
	// Timeout bounds one attempt. A configured host (the git host's API)
	// uses one with ConfiguredHost set; everything else here applies the
	// same.
	HTTP *safehttp.Client
	// Timeout bounds a whole call, retries and waits included;
	// DefaultCallTimeout when 0.
	Timeout time.Duration
	// Retries is how many more times a call that may be sent again
	// (Request.Idempotent) is tried after a failure, a 429 or a 5xx;
	// DefaultRetries when 0, none when negative. A call that isn't
	// Idempotent is sent at most once and never tried again.
	Retries int
	// RetryWait is the first wait between tries (doubled each time, with
	// jitter); DefaultRetryWait when 0.
	RetryWait time.Duration
	// PerHost is the most calls at once to one host; DefaultPerHost when 0.
	PerHost int
	// MaxItems is the most items one Pages call reads; DefaultMaxItems
	// when 0.
	MaxItems int
	// MaxBody is the most bytes of an answer read; the rest is dropped.
	// DefaultMaxBody when 0.
	MaxBody int64
	// Health, when set, records each target's state and backs off a
	// target that keeps failing (see Health).
	Health *Health
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// Log gets one line when a rate limit starts and one when it ends;
	// slog.Default() when nil.
	Log *slog.Logger
	// OnRetry, when set, is called each time an attempt is to be tried
	// again, before the wait, with that attempt's answer (nil when none
	// came) or its error: so an integration that counts its calls (the
	// git host's call counts) counts every attempt the service saw, not
	// one per Do. It must not block.
	OnRetry func(ctx context.Context, resp *Response, err error)

	mu    sync.Mutex
	hosts map[string]*hostSlot
	// limited is when each target's rate limit resets, while one is in
	// force: no call is made to it until then (see Do). One Client is one
	// connection, so this is per connection.
	// Bounded by maxLimited: when full, the target seen longest ago goes,
	// so a target still limited keeps its mark (#3508).
	limited *listcache.LRU[string, time.Time]
	// budget is each target's latest rate-limit numbers, for the reserve
	// (Reserved); bounded like limited.
	budget *listcache.LRU[string, budgetAt]
}

// byTarget makes each target its own group in the marks' caches.
func byTarget(target string) string { return target }

// budgetAt is a target's latest rate-limit numbers.
type budgetAt struct {
	limit, remaining int
	reset            time.Time
}

// maxLimited bounds the targets remembered as rate limited.
const maxLimited = 1000

// hostSlot limits the calls at once to one host. It is kept only while
// calls use it, so the map stays as small as the calls in flight.
type hostSlot struct {
	sem  chan struct{}
	refs int
}

// Request is one call.
type Request struct {
	Method string // GET when empty
	URL    string
	Header http.Header
	Body   []byte
	// Idempotent says the call may be sent again (a read, or a write the
	// other side de-duplicates). GET and HEAD always may. Anything else
	// that isn't Idempotent is sent at most once.
	Idempotent bool
}

// Response is an answer, read in full (up to MaxBody) and closed.
type Response struct {
	Status int
	Header http.Header
	Body   []byte
}

// Error is a call that got no usable answer. Its message is plain words:
// never the URL's path or query, a header value, a secret or the answer's
// body.
type Error struct {
	// Status is the HTTP status of the last answer; 0 when none came. For
	// a redirect, which is never followed, it is the 3xx status.
	Status int
	// Location is a redirect's Location header as the answer gave it ("",
	// also when it gave none, for anything else), so an integration for a
	// configured host may decide itself whether to follow it. It is never
	// in the message.
	Location string
	// Sent is true when the request may have reached the other side.
	Sent bool
	// Timeout is true when the call ran out of time.
	Timeout bool
	// Unavailable is true when the call wasn't made because the target
	// keeps failing (Health); RetryIn says when it may be tried again.
	Unavailable bool
	RetryIn     time.Duration
	// RateLimited is true when the service refused for a rate limit, or
	// the call wasn't made because one is in force; Until is when it
	// resets.
	RateLimited bool
	Until       time.Time
	service     string
	// budgetLeft and budgetLimit are set when the call waits for a reserve,
	// not a used-up limit.
	budgetLeft, budgetLimit int
	msg                     string
	err                     error
}

func (e *Error) Error() string { return e.msg }

// LimitedUntil is when the rate limit resets; zero when e isn't one.
func (e *Error) LimitedUntil() time.Time {
	if !e.RateLimited {
		return time.Time{}
	}
	return e.Until
}

// LimitText says the limit in a sentence (see LimitSentence).
func (e *Error) LimitText(now time.Time) string {
	if e.budgetLimit > 0 {
		return BudgetSentence(e.service, "connection", "the most urgent calls", e.budgetLeft, e.budgetLimit, e.Until, now)
	}
	return LimitSentence(e.service, "connection", e.Until, now)
}

// Unwrap returns the cause: a *safehttp.Error, a context error or nil.
func (e *Error) Unwrap() error { return e.err }

// SignInRefused reports whether the service refused the sign-in itself
// (SignInRefusedStatus): not a call that failed, timed out or was limited.
func (e *Error) SignInRefused() bool { return !e.RateLimited && SignInRefusedStatus(e.Status) }

// SignInRefusedStatus reports whether an answer's HTTP status says the
// service refused the sign-in (the token or key ran out, or was revoked
// there): a 401. A 403 is not one: it is a refusal of one page or call
// (no access to it, or a rate limit), and a service that is down or slow
// answers 5xx or nothing.
func SignInRefusedStatus(status int) bool { return status == http.StatusUnauthorized }

// IsSignInRefused reports whether err is, or wraps, an *Error whose
// service refused the sign-in.
func IsSignInRefused(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.SignInRefused()
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) title() string {
	if c.Title != "" {
		return c.Title
	}
	return "The service"
}

// Target is the health key of a URL: its host and port, in lower case.
func Target(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// Do sends r and returns the answer, whatever its status. It returns an
// error only when no usable answer came (see Error). A call that may be
// sent again is tried again after a failure, a 429 or a 5xx, waiting as
// the answer asks (Retry-After, rate-limit headers) or with backoff and
// jitter, within the call's time limit; an answer that asks for a longer
// wait is returned at once, for the caller to back off.
func (c *Client) Do(ctx context.Context, r Request) (*Response, error) {
	method := r.Method
	if method == "" {
		method = http.MethodGet
	}
	idem := r.Idempotent || method == http.MethodGet || method == http.MethodHead
	target := Target(r.URL)
	if g := GuardOf(ctx); g != nil {
		// Checked before anything else, so a refused call is never sent,
		// and every call made for a connection is logged.
		reach, err := g.check(method, r)
		if err != nil {
			g.log(ctx, method, target, reach, UseRefused, 0)
			return nil, err
		}
		resp, err := c.do(ctx, method, idem, r, target)
		outcome, status := UseOK, 0
		if resp != nil {
			status = resp.Status
		}
		if err != nil || status < 200 || status > 299 {
			outcome = UseFailed
		}
		g.log(ctx, method, target, reach, outcome, status)
		return resp, err
	}
	return c.do(ctx, method, idem, r, target)
}

// do is Do once the guard, if any, allowed the call.
func (c *Client) do(ctx context.Context, method string, idem bool, r Request, target string) (*Response, error) {
	if until, ok := c.limitedUntil(target); ok {
		return nil, c.limitError(0, until, false)
	}
	if err := c.reserved(ctx, target); err != nil {
		return nil, err
	}
	if c.Health != nil {
		if st, wait := c.Health.retryIn(c.Name, target, c.now()); wait > 0 {
			return nil, &Error{Unavailable: true, RetryIn: wait,
				msg: fmt.Sprintf("%s is unavailable since %s (%s); Mergepace tries it again in %s.", c.title(), st.Since.UTC().Format("Jan 2, 15:04 UTC"), st.Reason, InWords(wait))}
		}
	}
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultCallTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	retries := c.Retries
	if retries == 0 {
		retries = DefaultRetries
	}
	if !idem || retries < 0 {
		retries = 0
	}
	for attempt := 0; ; attempt++ {
		resp, err := c.once(ctx, method, r, target)
		retry := attempt < retries && ctx.Err() == nil
		var wait time.Duration
		var asked bool
		switch {
		case err != nil:
			var se *safehttp.Error
			if errors.As(err, &se) && (errors.Is(err, safehttp.ErrBlocked) || errors.Is(err, safehttp.ErrRedirect)) {
				retry = false // asking again changes nothing
			}
			if errors.Is(err, context.Canceled) {
				retry = false
			}
		case resp.Status == http.StatusTooManyRequests || resp.Status >= 500:
			wait, asked = RetryAfter(resp.Header, c.now())
		default:
			c.noteLimit(CallerOf(ctx), target, resp)
			return resp, nil
		}
		if !retry {
			c.noteLimit(CallerOf(ctx), target, resp)
			return resp, err
		}
		if !asked {
			wait = c.backoff(attempt)
		}
		if dl, ok := ctx.Deadline(); wait > maxRetryWait || (ok && time.Until(dl) <= wait) {
			c.noteLimit(CallerOf(ctx), target, resp)
			return resp, err // the wait doesn't fit: the caller backs off
		}
		if c.OnRetry != nil {
			c.OnRetry(ctx, resp, err)
		}
		t := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			t.Stop()
			return resp, err
		case <-t.C:
		}
	}
}

// once makes one attempt and records it in Health.
func (c *Client) once(ctx context.Context, method string, r Request, target string) (*Response, error) {
	release, err := c.acquire(ctx, target)
	if err != nil {
		return nil, &Error{Timeout: errors.Is(err, context.DeadlineExceeded), err: err,
			msg: fmt.Sprintf("%s had too many calls waiting; nothing was sent. Try again later.", c.title())}
	}
	defer release()
	var body io.Reader
	if r.Body != nil {
		body = bytes.NewReader(r.Body)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, r.URL, body)
	if err != nil {
		return nil, &Error{msg: "The address can't be used; check that it is a full https:// address."}
	}
	for k, vs := range r.Header {
		hreq.Header[k] = append([]string(nil), vs...)
	}
	hc := c.HTTP
	if hc == nil {
		hc = &safehttp.Client{}
	}
	start := c.now()
	hresp, err := hc.Do(hreq)
	if err != nil {
		var se *safehttp.Error
		e := &Error{msg: err.Error(), err: err}
		if errors.As(err, &se) {
			e.Sent, e.Timeout = se.Sent, se.Timeout
			if errors.Is(err, safehttp.ErrRedirect) {
				e.Status, e.Location = se.Status, se.Location
			}
			// Not recorded when the call's own context ended (the caller's
			// deadline or the call's time limit ran out): that says nothing
			// about the target. Only the attempt's own time limit does.
			if ctx.Err() == nil && !errors.Is(err, safehttp.ErrBlocked) && !errors.Is(err, safehttp.ErrRedirect) && !errors.Is(err, context.Canceled) {
				reason := "couldn't connect"
				if se.Timeout {
					reason = "no answer in time"
				} else if se.Sent {
					reason = "the connection closed before an answer"
				}
				c.Health.record(c.Name, target, start, c.now().Sub(start), reason)
			}
		}
		return nil, e
	}
	limit := c.MaxBody
	if limit <= 0 {
		limit = DefaultMaxBody
	}
	// A body cut at the size limit is still an answer: what was read is
	// kept. A read that fails (time ran out, connection closed) is not.
	raw, rerr := io.ReadAll(io.LimitReader(hresp.Body, limit))
	hresp.Body.Close()
	if rerr != nil {
		timeout := errors.Is(rerr, context.DeadlineExceeded)
		var ne net.Error
		if errors.As(rerr, &ne) && ne.Timeout() {
			timeout = true
		}
		reason := "the connection closed before the whole answer"
		msg := fmt.Sprintf("%s's answer was cut off before it was whole. Try again later.", c.title())
		if timeout {
			reason = "the answer didn't finish in time"
			msg = fmt.Sprintf("%s didn't finish its answer in time. Try again later.", c.title())
		}
		// Not recorded when the call's own context ended: that says
		// nothing about the target.
		if ctx.Err() == nil {
			c.Health.record(c.Name, target, start, c.now().Sub(start), reason)
		}
		return nil, &Error{Sent: true, Timeout: timeout, err: rerr, msg: msg}
	}
	resp := &Response{Status: hresp.StatusCode, Header: hresp.Header, Body: raw}
	reason := ""
	if hresp.StatusCode >= 500 {
		reason = fmt.Sprintf("answered %d", hresp.StatusCode)
	}
	c.Health.record(c.Name, target, start, c.now().Sub(start), reason)
	return resp, nil
}

// backoff is the wait before try attempt+2: RetryWait doubled per try,
// at most maxRetryWait, with up to half of it taken off at random so many
// callers don't come back at the same moment.
func (c *Client) backoff(attempt int) time.Duration {
	base := c.RetryWait
	if base <= 0 {
		base = DefaultRetryWait
	}
	shift := min(attempt, 16)
	d := maxRetryWait
	if base <= maxRetryWait>>shift { // saturate before shifting, so a huge RetryWait can't overflow
		d = base << shift
	}
	return d - time.Duration(rand.Int64N(int64(d)/2+1))
}

// acquire takes one of the host's call slots, waiting while all are in
// use. release gives it back.
func (c *Client) acquire(ctx context.Context, host string) (release func(), err error) {
	n := c.PerHost
	if n <= 0 {
		n = DefaultPerHost
	}
	c.mu.Lock()
	if c.hosts == nil {
		c.hosts = map[string]*hostSlot{}
	}
	s := c.hosts[host]
	if s == nil {
		s = &hostSlot{sem: make(chan struct{}, n)}
		c.hosts[host] = s
	}
	s.refs++
	c.mu.Unlock()
	done := func() {
		c.mu.Lock()
		if s.refs--; s.refs == 0 {
			delete(c.hosts, host)
		}
		c.mu.Unlock()
	}
	select {
	case s.sem <- struct{}{}:
		return func() { <-s.sem; done() }, nil
	case <-ctx.Done():
		done()
		return nil, ctx.Err()
	}
}

// JSON sends in (when not nil) as JSON and, on a 2xx answer, reads it
// into out (when not nil). Any other answer is an *Error with its Status,
// in plain words; the answer's body is never in it.
func (c *Client) JSON(ctx context.Context, r Request, in, out any) (*Response, error) {
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, &Error{msg: "Mergepace couldn't write the request; this is a bug in Mergepace."}
		}
		r.Body = b
	}
	h := http.Header{}
	for k, vs := range r.Header {
		h[k] = vs
	}
	if in != nil {
		h.Set("Content-Type", "application/json")
	}
	if h.Get("Accept") == "" {
		h.Set("Accept", "application/json")
	}
	r.Header = h
	resp, err := c.Do(ctx, r)
	if err != nil {
		return nil, err
	}
	if resp.Status < 200 || resp.Status >= 300 {
		return resp, c.statusError(resp)
	}
	if out != nil && len(resp.Body) > 0 {
		if err := json.Unmarshal(resp.Body, out); err != nil {
			return resp, &Error{Status: resp.Status, Sent: true,
				msg: fmt.Sprintf("%s answered with something Mergepace can't read. Check the address, or try again later.", c.title())}
		}
	}
	return resp, nil
}

// statusError is a non-2xx answer in plain words.
func (c *Client) statusError(resp *Response) error {
	e := &Error{Status: resp.Status, Sent: true}
	if until, ok := limitReset(resp, c.now()); ok && resp.Status != http.StatusTooManyRequests {
		// A 403 that is a rate limit, not a refused token.
		return c.limitError(resp.Status, until, true)
	}
	switch {
	case resp.Status == http.StatusTooManyRequests:
		wait, ok := RetryAfter(resp.Header, c.now())
		if !ok {
			wait = time.Minute
		}
		e.RetryIn = wait
		e.RateLimited, e.Until, e.service = true, c.now().Add(wait), c.service()
		e.msg = fmt.Sprintf("%s answered 429 (too many calls); try again in %s.", c.title(), InWords(wait))
	case resp.Status == http.StatusUnauthorized || resp.Status == http.StatusForbidden:
		e.msg = fmt.Sprintf("%s answered %d: check the token or key Mergepace uses for it.", c.title(), resp.Status)
	case resp.Status == http.StatusNotFound:
		e.msg = fmt.Sprintf("%s answered 404: check the address and the names in its settings.", c.title())
	case resp.Status >= 500:
		e.msg = fmt.Sprintf("%s answered %d (a problem on its side); try again later.", c.title(), resp.Status)
	default:
		e.msg = fmt.Sprintf("%s answered %d.", c.title(), resp.Status)
	}
	return e
}

// Page is what one Pages call read.
type Page[T any] struct {
	Items []T
	// More is true when there was more to read than the cap (MaxItems) or
	// the page limit allowed.
	More bool
}

// Pages reads first and the pages after it, until read returns no next
// URL, MaxItems items were read, or 100 pages. read turns one answer into
// its items and the next page's URL ("" for none): from a cursor, a page
// number (NextPageNumber) or a Link header (NextLink). Each page is a GET
// with first's headers. A next URL on another host or scheme than first
// is refused: an answer can't send Mergepace elsewhere.
func Pages[T any](ctx context.Context, c *Client, first Request, read func(*Response) (items []T, next string, err error)) (Page[T], error) {
	most := c.MaxItems
	if most <= 0 {
		most = DefaultMaxItems
	}
	start, err := url.Parse(first.URL)
	if err != nil {
		return Page[T]{}, &Error{msg: "The address can't be used; check that it is a full https:// address."}
	}
	var out Page[T]
	req := first
	seen := map[string]bool{}
	for page := 0; ; page++ {
		resp, err := c.Do(ctx, req)
		if err != nil {
			return out, err
		}
		if resp.Status < 200 || resp.Status >= 300 {
			return out, c.statusError(resp)
		}
		items, next, err := read(resp)
		if err != nil {
			return out, err
		}
		for _, it := range items {
			if len(out.Items) >= most {
				out.More = true
				return out, nil
			}
			out.Items = append(out.Items, it)
		}
		if next == "" {
			return out, nil
		}
		if page+1 >= maxPages || len(out.Items) >= most {
			out.More = true
			return out, nil
		}
		nu, err := start.Parse(next)
		if err != nil || nu.Scheme != start.Scheme || !strings.EqualFold(nu.Host, start.Host) {
			return out, &Error{Status: resp.Status, Sent: true,
				msg: fmt.Sprintf("%s pointed to its next page on another address; Mergepace doesn't follow it.", c.title())}
		}
		if seen[nu.String()] {
			return out, nil // the same page again: nothing new to read
		}
		seen[nu.String()] = true
		req = Request{Method: http.MethodGet, URL: nu.String(), Header: first.Header}
	}
}

// NextLink is the rel="next" URL of a Link header ("" for none).
func NextLink(h http.Header) string {
	for _, v := range h.Values("Link") {
		for _, part := range strings.Split(v, ",") {
			ref, params, ok := strings.Cut(part, ";")
			if !ok {
				continue
			}
			ref = strings.TrimSpace(ref)
			if !strings.HasPrefix(ref, "<") || !strings.HasSuffix(ref, ">") {
				continue
			}
			for _, p := range strings.Split(params, ";") {
				k, v, _ := strings.Cut(strings.TrimSpace(p), "=")
				if strings.EqualFold(strings.TrimSpace(k), "rel") {
					for _, rel := range strings.Fields(strings.Trim(strings.TrimSpace(v), `"`)) {
						if strings.EqualFold(rel, "next") {
							return ref[1 : len(ref)-1]
						}
					}
				}
			}
		}
	}
	return ""
}

// WithQuery returns rawURL with key set to value in its query (a page
// number or a cursor), or "" when rawURL can't be read.
func WithQuery(rawURL, key, value string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	q := u.Query()
	q.Set(key, value)
	u.RawQuery = q.Encode()
	return u.String()
}

// NextPageNumber is rawURL with its page-number parameter (key, e.g.
// "page") one higher; a URL without it is page 1, so the next is 2.
func NextPageNumber(rawURL, key string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	n, err := strconv.Atoi(u.Query().Get(key))
	if err != nil || n < 1 {
		n = 1
	}
	return WithQuery(rawURL, key, strconv.Itoa(n+1))
}

// RetryAfter reads how long an answer asks to wait: Retry-After (seconds
// or an HTTP date), else the common rate-limit headers when no calls are
// left (X-RateLimit-Remaining or RateLimit-Remaining at 0, with
// X-RateLimit-Reset or RateLimit-Reset as seconds to wait or a Unix
// time). ok is false when it says nothing usable. The wait is at most a
// day.
func RetryAfter(h http.Header, now time.Time) (d time.Duration, ok bool) {
	const most = 24 * time.Hour
	clamp := func(d time.Duration) (time.Duration, bool) {
		if d <= 0 {
			return 0, false
		}
		return min(d, most), true
	}
	if v := strings.TrimSpace(h.Get("Retry-After")); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			if n > int64(most/time.Second) {
				return most, true
			}
			if n > 0 { // zero and negative say nothing usable; checked before multiplying
				if d, ok := clamp(time.Duration(n) * time.Second); ok {
					return d, true
				}
			}
		} else if t, err := http.ParseTime(v); err == nil {
			if d, ok := clamp(t.Sub(now)); ok {
				return d, true
			}
		}
	}
	for _, pre := range []string{"X-RateLimit-", "RateLimit-"} {
		if strings.TrimSpace(h.Get(pre+"Remaining")) != "0" {
			continue
		}
		n, err := strconv.ParseInt(strings.TrimSpace(h.Get(pre+"Reset")), 10, 64)
		if err != nil || n <= 0 {
			continue
		}
		if n > 1_000_000_000 { // a Unix time
			return clamp(time.Unix(n, 0).Sub(now))
		}
		if n > int64(most/time.Second) {
			return most, true
		}
		return clamp(time.Duration(n) * time.Second)
	}
	return 0, false
}

// InWords writes a duration the way a person would: "10 seconds",
// "1 hour", "1 hour 30 minutes". It is rounded to the second.
func InWords(d time.Duration) string {
	d = d.Round(time.Second)
	if d < time.Second {
		return "less than a second"
	}
	unit := func(n int64, one string) string {
		if n == 1 {
			return "1 " + one
		}
		return strconv.FormatInt(n, 10) + " " + one + "s"
	}
	var parts []string
	if h := int64(d / time.Hour); h > 0 {
		parts = append(parts, unit(h, "hour"))
	}
	if m := int64(d % time.Hour / time.Minute); m > 0 {
		parts = append(parts, unit(m, "minute"))
	}
	if s := int64(d % time.Minute / time.Second); s > 0 {
		parts = append(parts, unit(s, "second"))
	}
	return strings.Join(parts, " ")
}

// service is the service's name for a limit sentence: Title without a
// leading "The ", or Name.
func (c *Client) service() string {
	if t := strings.TrimPrefix(c.Title, "The "); t != "" {
		return t
	}
	if c.Name != "" {
		return c.Name
	}
	return "the service"
}

func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

// limitedUntil reports whether target's rate limit is in force, and until
// when. A limit that has reset is forgotten (and logged as ended).
func (c *Client) limitedUntil(target string) (time.Time, bool) {
	now := c.now()
	c.mu.Lock()
	var until time.Time
	ok := false
	if c.limited != nil {
		until, ok = c.limited.Get(target)
	}
	if ok && !now.Before(until) {
		c.limited.Delete(target)
		c.mu.Unlock()
		c.log().Info("rate limit ended", "integration", c.Name, "host", target)
		return time.Time{}, false
	}
	c.mu.Unlock()
	return until, ok
}

// noteLimit remembers target as limited when resp is a rate-limit
// refusal, so no call is made to it until the reset.
func (c *Client) noteLimit(caller, target string, resp *Response) {
	if resp == nil {
		return
	}
	c.noteBudget(target, resp.Header)
	until, ok := limitReset(resp, c.now())
	if !ok {
		return
	}
	c.mu.Lock()
	if c.limited == nil {
		c.limited = listcache.NewLRU[string, time.Time](maxLimited, maxLimited, byTarget)
	}
	prev, had := c.limited.Get(target)
	if !had || until.After(prev) {
		c.limited.Put(target, until)
	}
	c.mu.Unlock()
	if !had {
		c.log().Warn("rate limit started", "integration", c.Name, "host", target, "caller", caller, "status", resp.Status, "until", until.UTC().Format(time.RFC3339))
	}
}

// limitError is the error for a call refused (sent) or not made (not
// sent) because of a rate limit until until.
func (c *Client) limitError(status int, until time.Time, sent bool) *Error {
	now := c.now()
	return &Error{Status: status, Sent: sent, RateLimited: true, Until: until, RetryIn: until.Sub(now), service: c.service(),
		msg: LimitSentence(c.service(), "connection", until, now) + " Mergepace makes no calls to it until then."}
}

// defaultLimitWait is how long a rate-limit refusal that doesn't say when
// it resets is taken to last.
const defaultLimitWait = time.Minute

// limitReset reports whether resp is a rate-limit refusal (a 429, or a 403
// with no calls left, a Retry-After or a body that says "rate limit"), and
// when it resets.
func limitReset(resp *Response, now time.Time) (time.Time, bool) {
	return LimitReset(resp.Status, resp.Header, resp.Body, now)
}

// LimitReset reports whether an answer is a rate-limit refusal and when the
// limit resets: a 429, or a 403 with X-RateLimit-Remaining (or
// RateLimit-Remaining) at 0, a Retry-After, or a body that mentions a rate
// limit (GitHub's "secondary rate limit" says so only there). The reset
// comes from RetryAfter, else a minute from now.
func LimitReset(status int, h http.Header, body []byte, now time.Time) (time.Time, bool) {
	if status != http.StatusTooManyRequests && status != http.StatusForbidden {
		return time.Time{}, false
	}
	wait, ok := RetryAfter(h, now)
	if status == http.StatusForbidden && !ok {
		zero := strings.TrimSpace(h.Get("X-RateLimit-Remaining")) == "0" || strings.TrimSpace(h.Get("RateLimit-Remaining")) == "0"
		if !zero && !strings.Contains(strings.ToLower(string(body)), "rate limit") {
			return time.Time{}, false // a refused token, not a limit
		}
	}
	if !ok {
		wait = defaultLimitWait
	}
	return now.Add(wait), true
}

// Limit is an error saying a service's rate limit is used up: an *Error
// with RateLimited set, or a git host client's own (github.RateLimitError).
type Limit interface {
	error
	// LimitedUntil is when the limit resets.
	LimitedUntil() time.Time
	// LimitText says it in one sentence (LimitSentence).
	LimitText(now time.Time) string
}

// AsLimit finds a rate limit in err's chain.
func AsLimit(err error) (Limit, bool) {
	var l Limit
	for e := err; e != nil; {
		if x, ok := e.(Limit); ok && !x.LimitedUntil().IsZero() {
			return x, true
		}
		switch u := e.(type) {
		case interface{ Unwrap() error }:
			e = u.Unwrap()
		case interface{ Unwrap() []error }:
			for _, inner := range u.Unwrap() {
				if found, ok := AsLimit(inner); ok {
					return found, true
				}
			}
			return l, false
		default:
			return l, false
		}
	}
	return l, false
}

// LimitSentence says a rate limit plainly: "GitHub's API limit for this
// installation is used up until 13:00 UTC (in 8 min)."
func LimitSentence(service, scope string, until, now time.Time) string {
	if service == "" {
		service = "The service"
	}
	service = strings.ToUpper(service[:1]) + service[1:] // it starts the sentence
	return fmt.Sprintf("%s's API limit for this %s is used up until %s UTC (%s).", service, scope, until.UTC().Format("15:04"), inMinutes(until.Sub(now)))
}

// inMinutes is "in 8 min", rounded up; "in less than a minute" under one.
func inMinutes(d time.Duration) string {
	if d < time.Minute {
		return "in less than a minute"
	}
	return fmt.Sprintf("in %d min", int((d+time.Minute-1)/time.Minute))
}

type callerKey struct{}

// WithCaller names who makes the calls made with ctx ("page",
// "connector", "dispatcher", "webhook", "stats", "merge check"), for call
// counts and rate-limit logs, in every integration and the git host
// client. Unnamed calls count as "other".
func WithCaller(ctx context.Context, name string) context.Context {
	return context.WithValue(ctx, callerKey{}, name)
}

// CallerOf is the name WithCaller gave ctx; "other" when none.
func CallerOf(ctx context.Context) string {
	if s, _ := ctx.Value(callerKey{}).(string); s != "" {
		return s
	}
	return "other"
}

// Priority says how much a call matters when a service's budget runs low
// (#573): background reads (stats, report history, replays, file trees)
// pause first, then normal ones (pages, agents, the dispatcher), and urgent
// ones (merge checks) go on until the limit is used up.
type Priority int

const (
	// Normal is a call's priority unless WithPriority says otherwise.
	Normal Priority = iota
	// Background calls pause when less than a fifth of the budget is left.
	Background
	// Urgent calls go on until the budget is used up.
	Urgent
)

type priorityKey struct{}

// WithPriority sets the priority of the calls made with ctx.
func WithPriority(ctx context.Context, p Priority) context.Context {
	return context.WithValue(ctx, priorityKey{}, p)
}

// PriorityOf is the priority WithPriority gave ctx; Normal when none.
func PriorityOf(ctx context.Context) Priority {
	p, _ := ctx.Value(priorityKey{}).(Priority)
	return p
}

// Budget reserves (#573): below ReserveBackground of the budget left,
// background calls pause; below ReserveUrgent, only urgent ones are made.
const (
	ReserveBackground = 0.20
	ReserveUrgent     = 0.05
)

// Reserved reports whether a call of priority p waits for the reset, with
// remaining of limit calls left.
func Reserved(p Priority, remaining, limit int) bool {
	if limit <= 0 || remaining < 0 {
		return false // nothing known: no reserve
	}
	left := float64(remaining) / float64(limit)
	switch p {
	case Urgent:
		return false
	case Background:
		return left < ReserveBackground
	}
	return left < ReserveUrgent
}

// BudgetSentence says a budget is nearly used up: "GitHub's API limit for
// this installation is nearly used up (412 of 5000 left until 13:00 UTC,
// in 8 min); Mergepace keeps the rest for merge checks, and other calls
// wait until then." keptFor says what the rest is kept for.
func BudgetSentence(service, scope, keptFor string, remaining, limit int, until, now time.Time) string {
	if service == "" {
		service = "The service"
	}
	service = strings.ToUpper(service[:1]) + service[1:]
	return fmt.Sprintf("%s's API limit for this %s is nearly used up (%d of %d left until %s UTC, %s); Mergepace keeps the rest for %s, and other calls wait until then.",
		service, scope, remaining, limit, until.UTC().Format("15:04"), inMinutes(until.Sub(now)), keptFor)
}

// ShareSentence says the rest of a budget is kept for others than the
// repository that used most of it: "This repository used more than half of
// GitHub's API limit for this installation (900 of 5000 left until 13:00
// UTC, in 8 min); Mergepace keeps the rest for your other repositories, and
// goes on with this one then."
func ShareSentence(service, scope string, remaining, limit int, until, now time.Time) string {
	if service == "" {
		service = "the service"
	}
	return fmt.Sprintf("This repository used more than half of %s's API limit for this %s (%d of %d left until %s UTC, %s); Mergepace keeps the rest for your other repositories, and goes on with this one then.",
		service, scope, remaining, limit, until.UTC().Format("15:04"), inMinutes(until.Sub(now)))
}

// noteBudget keeps target's latest rate-limit numbers, when the answer
// has them (X-RateLimit-* or RateLimit-*).
func (c *Client) noteBudget(target string, h http.Header) {
	now := c.now()
	for _, pre := range []string{"X-RateLimit-", "RateLimit-"} {
		limit, err1 := strconv.Atoi(strings.TrimSpace(h.Get(pre + "Limit")))
		left, err2 := strconv.Atoi(strings.TrimSpace(h.Get(pre + "Remaining")))
		n, err3 := strconv.ParseInt(strings.TrimSpace(h.Get(pre+"Reset")), 10, 64)
		if err1 != nil || err2 != nil || err3 != nil || limit <= 0 || n <= 0 {
			continue
		}
		reset := now.Add(time.Duration(min(n, int64(24*time.Hour/time.Second))) * time.Second)
		if n > 1_000_000_000 { // a Unix time
			reset = time.Unix(n, 0)
		}
		c.mu.Lock()
		if c.budget == nil {
			c.budget = listcache.NewLRU[string, budgetAt](maxLimited, maxLimited, byTarget)
		}
		c.budget.Put(target, budgetAt{limit: limit, remaining: left, reset: reset})
		c.mu.Unlock()
		return
	}
}

// reserved is the error for a call that waits because target's budget is
// kept for more urgent calls (Reserved); nil when it may go.
func (c *Client) reserved(ctx context.Context, target string) error {
	now := c.now()
	c.mu.Lock()
	var b budgetAt
	ok := false
	if c.budget != nil {
		b, ok = c.budget.Get(target)
	}
	c.mu.Unlock()
	if !ok || !now.Before(b.reset) || !Reserved(PriorityOf(ctx), b.remaining, b.limit) {
		return nil
	}
	return &Error{RateLimited: true, Until: b.reset, RetryIn: b.reset.Sub(now), service: c.service(),
		budgetLeft: b.remaining, budgetLimit: b.limit,
		msg: BudgetSentence(c.service(), "connection", "the most urgent calls", b.remaining, b.limit, b.reset, now)}
}
