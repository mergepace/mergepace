package github

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/safehttp"
	"github.com/mergepace/mergepace/internal/slowpage"
)

// How each call reaches GitHub (#3918): every request the client builds
// goes through roundTrip, on the integrations base's shared client
// (integration.Client) in its configured-host mode (safehttp's
// ConfiguredHost: GitHub's API, or a GitHub Enterprise server, is set by
// the server's operator, never typed into a form). That gives every call
// the base's time limits, its retries of reads after a 5xx or a 429 that
// follow Retry-After and the rate-limit headers, and its errors in plain
// words with no path, query or token. The rate limits, call counts and
// kept answers stay this package's (limit.go), per installation: one
// shared client per installation (or person) key, so one installation's
// used-up limit never holds back another's.
//
// The base follows no redirects. GitHub answers one for a renamed or
// transferred repository, so roundTrip follows it itself: a 301, 302,
// 307 or 308 whose Location has BaseURL's scheme and host, at most
// maxRedirects hops, each a counted call. A redirect anywhere else is
// refused with a plain error.

const (
	// maxRedirects is the most redirects one call follows.
	maxRedirects = 3
	// attemptTimeout bounds one attempt, as the client's own did before.
	attemptTimeout = 30 * time.Second
	// callTimeout bounds a whole call: its attempts and the waits between.
	callTimeout = 60 * time.Second
)

// callInfo says how a call is counted: count is the key its calls and
// endpoints count under, limit the key its rate limit is kept under
// (the same, except for a person's read), scope the limit's scope, path
// the path it counts as.
type callInfo struct {
	count, limit, scope, path, method string
}

type callInfoKey struct{}

// infoFor is the callInfo of a call on path: its installation's key.
func (c *Client) infoFor(path string) callInfo {
	key, scope := c.keyFor(path)
	return callInfo{count: key, limit: key, scope: scope, path: path}
}

// redirectError is a redirect roundTrip doesn't follow. Its message names
// no address, path or token. location is the address of a redirect to
// another host, for a caller that fetches it itself without GitHub's token
// (JobLogEnd: a job's log is kept elsewhere); never put in a message or a
// log.
type redirectError struct {
	msg      string
	location string
}

func (e *redirectError) Error() string { return e.msg }

// roundTrip sends req (made by newRequest or bareRequest) through the
// shared client and returns GitHub's answer, read in full, whatever its
// status, as an *http.Response the caller reads and closes as before. The
// call was counted by before (or beforePerson); a retry or a redirect
// followed is counted here as one more call.
func (c *Client) roundTrip(ctx context.Context, info callInfo, req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		b, err := io.ReadAll(req.Body)
		req.Body.Close()
		if err != nil {
			c.uncount(ctx, info.count)
			return nil, &RequestError{Err: errors.New("the request's body can't be read")}
		}
		body = b
	}
	base, err := url.Parse(c.BaseURL)
	if err != nil {
		c.uncount(ctx, info.count)
		return nil, &RequestError{Err: errors.New("the GitHub address can't be read")}
	}
	info.method = req.Method
	ic := c.apiClient(info.limit)
	ctx = context.WithValue(ctx, callInfoKey{}, info)
	cur := req.URL
	for hop := 0; ; hop++ {
		began := c.now()
		endWait := slowpage.Begin(ctx, slowpage.CodeHost, req.Method+" "+endpointOf(info.path))
		resp, err := ic.Do(ctx, integration.Request{Method: req.Method, URL: cur.String(), Header: req.Header, Body: body})
		endWait()
		c.noteHealth(ctx, cur.String(), began, resp, err)
		if err == nil {
			return &http.Response{
				Status:        strconv.Itoa(resp.Status) + " " + http.StatusText(resp.Status),
				StatusCode:    resp.Status,
				Header:        resp.Header,
				Body:          io.NopCloser(bytes.NewReader(resp.Body)),
				ContentLength: int64(len(resp.Body)),
				Request:       req,
			}, nil
		}
		var ie *integration.Error
		if !errors.As(err, &ie) {
			return nil, err
		}
		if ie.RateLimited && !ie.Sent {
			// The shared client's own memory of the limit (the same
			// answers limit.go reads): nothing was sent.
			c.uncount(ctx, info.count)
			now := c.now()
			return nil, &RateLimitError{Scope: info.scope, Key: displayKey(info.limit), Until: ie.Until, now: now}
		}
		if !errors.Is(err, safehttp.ErrRedirect) {
			return nil, err
		}
		// A redirect is an answer GitHub counted.
		c.countEndpoint(info.count, info.path, &http.Response{StatusCode: ie.Status, Request: req})
		switch ie.Status {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		default:
			return nil, &redirectError{msg: fmt.Sprintf("github: GitHub answered %d, a redirect Mergepace doesn't follow.", ie.Status)}
		}
		next, perr := cur.Parse(ie.Location)
		if ie.Location == "" || perr != nil || next.User != nil || next.Scheme != base.Scheme || !strings.EqualFold(next.Host, base.Host) {
			re := &redirectError{msg: "github: GitHub redirected the call to another address, which Mergepace doesn't follow. Check that GITHUB_API_URL is your GitHub server's API address."}
			if perr == nil && ie.Location != "" && next.User == nil && next.Scheme == "https" {
				re.location = next.String()
			}
			return nil, re
		}
		if hop >= maxRedirects {
			return nil, &redirectError{msg: fmt.Sprintf("github: GitHub redirected the call more than %d times; Mergepace stopped following. Try again later.", maxRedirects)}
		}
		// The same request again, on the new address: one more call.
		c.countAgain(ctx, info)
		if req.Method != http.MethodGet && req.Method != http.MethodHead {
			c.noteWrite(info.path)
		}
		cur = next
	}
}

// onRetry counts an attempt the shared client is about to make again: one
// more call, and the answer GitHub gave (counted against its endpoint and
// read for its rate-limit numbers, as after does).
func (c *Client) onRetry(ctx context.Context, resp *integration.Response, _ error) {
	info, ok := ctx.Value(callInfoKey{}).(callInfo)
	if !ok {
		return
	}
	if resp != nil {
		hr := &http.Response{StatusCode: resp.Status, Header: resp.Header, Request: &http.Request{Method: info.method}}
		c.countEndpoint(info.count, info.path, hr)
		_ = c.afterKey(ctx, info.limit, info.scope, hr, resp.Body)
	}
	c.countAgain(ctx, info)
}

// countAgain counts one more call under info's key for ctx's caller.
func (c *Client) countAgain(ctx context.Context, info callInfo) {
	now := c.now()
	c.st.mu.Lock()
	e := c.st.entry(info.count, now)
	summary := c.rollHour(e, info.count, now)
	e.calls[callerOf(ctx)]++
	e.unsaved = true
	c.st.mu.Unlock()
	if summary != nil {
		c.log().Info("github: calls last hour", summary...)
	}
}

// quietLog drops the shared client's own rate-limit lines: limit.go logs
// them per installation ("github: rate limit started").
var quietLog = slog.New(slog.DiscardHandler)

// testRetryWait is the first wait before a retry for a client whose HTTP
// field a test set.
const testRetryWait = time.Millisecond

// maxClients bounds the shared clients kept, one per key.
const maxClients = maxKeys + maxPersonKeys

// apiClient is key's shared client, made on first use. When too many are
// kept, those whose key limit.go no longer keeps go first, then any: a
// client dropped while a call uses it finishes that call, and a new one
// starts from limit.go's memory, which holds the limits that matter.
func (c *Client) apiClient(key string) *integration.Client {
	if c.Call != nil {
		return c.Call
	}
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if ic := c.st.clients[key]; ic != nil {
		return ic
	}
	if c.st.clients == nil {
		c.st.clients = map[string]*integration.Client{}
	}
	if len(c.st.clients) >= maxClients {
		for k := range c.st.clients {
			if _, kept := c.st.keys[k]; !kept {
				delete(c.st.clients, k)
			}
		}
		for k := range c.st.clients {
			if len(c.st.clients) < maxClients {
				break
			}
			delete(c.st.clients, k)
		}
	}
	hc := &safehttp.Client{ConfiguredHost: true, Timeout: attemptTimeout}
	wait := c.retryWait
	if c.HTTP != nil {
		// Tests only: the fake GitHub's transport, read on each call so a
		// test may swap it, and a short wait before a retry, so a fake
		// that fails doesn't make the test wait out the real backoff
		// (a Retry-After the fake sends still counts).
		hc.Transport = testTransport{c}
		if c.HTTP.Timeout > 0 {
			hc.Timeout = c.HTTP.Timeout
		}
		if wait == 0 {
			wait = testRetryWait
		}
	}
	ic := &integration.Client{
		Name:      "github",
		Title:     "GitHub",
		HTTP:      hc,
		Timeout:   callTimeout,
		RetryWait: wait,
		PerHost:   maxAtOnce, // acquire already holds each installation to this
		MaxBody:   maxBody,
		Now:       c.now,
		Log:       quietLog,
		OnRetry:   c.onRetry,
	}
	c.st.clients[key] = ic
	return ic
}

// testTransport is the transport of the client's HTTP field, for tests:
// http.DefaultTransport when it has none.
type testTransport struct{ c *Client }

func (t testTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if hc := t.c.HTTP; hc != nil && hc.Transport != nil {
		return hc.Transport.RoundTrip(r)
	}
	return http.DefaultTransport.RoundTrip(r)
}
