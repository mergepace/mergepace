package github

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/integration"
)

// tries is how many times a read GitHub answers with a 5xx is sent: once,
// and again after each of the shared client's retries.
const tries = 1 + integration.DefaultRetries

// sharedFake is a fake GitHub that answers each request with h (given
// the request's number, from 1), in-process, and counts them; its client
// logs to the returned buffer. With no listener, a test using it can run in
// a synctest bubble, where its retries wait on fake time.
func sharedFake(t *testing.T, h func(w http.ResponseWriter, r *http.Request, n int32)) (c *Client, n *atomic.Int32, log *syncBuffer) {
	t.Helper()
	n = new(atomic.Int32)
	log = &syncBuffer{}
	c = &Client{BaseURL: "https://github.invalid", Log: slog.New(slog.NewTextHandler(log, nil)),
		HTTP: inProcessClient(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			h(w, r, n.Add(1))
		}))}
	return c, n, log
}

// syncBuffer is a bytes.Buffer safe for the log's concurrent writes.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

const repoJSON = `{"full_name":"acme/app","default_branch":"main"}`

// A 5xx on a read is tried again, and each attempt is counted as GitHub
// counts it (Report › GitHub calls stays exact, #3138). A write is sent
// once: GitHub may have acted on one that failed.
func TestServerErrorThenSuccess(t *testing.T) {
	t.Parallel()
	c, n, _ := sharedFake(t, func(w http.ResponseWriter, r *http.Request, n int32) {
		if r.Method != http.MethodGet || n == 1 {
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
			return
		}
		io.WriteString(w, repoJSON)
	})
	ctx := integration.WithCaller(context.Background(), "page")
	r, err := c.GetRepo(ctx, "acme", "app")
	if err != nil || r.DefaultBranch != "main" || n.Load() != 2 {
		t.Fatalf("GetRepo after a 502: %+v %v, %d requests; want the answer after 2", r, err, n.Load())
	}
	u, _ := c.HourUse(ctx, "acme", "app")
	if u.Calls["page"] != 2 || u.Endpoints["GET (repository)"] != 2 {
		t.Fatalf("counted calls %v, endpoints %v; want both attempts", u.Calls, u.Endpoints)
	}
	n.Store(0)
	if err := c.MergePull(ctx, "acme", "app", 1, "abc", "merge"); err == nil || n.Load() != 1 {
		t.Fatalf("a merge answered 502: %v after %d requests, want an error after 1", err, n.Load())
	}
}

// A primary rate limit: a 429 with a short Retry-After is waited and
// tried again; a 403 with a long one is a *RateLimitError, and no call is
// made until it resets.
func TestPrimaryLimitWithRetryAfter(t *testing.T) {
	t.Parallel()
	var long atomic.Bool
	c, n, _ := sharedFake(t, func(w http.ResponseWriter, r *http.Request, n int32) {
		switch {
		case long.Load():
			w.Header().Set("Retry-After", "600")
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
		case n == 1:
			w.Header().Set("Retry-After", "1")
			http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusTooManyRequests)
		default:
			io.WriteString(w, repoJSON)
		}
	})
	if _, err := c.GetRepo(context.Background(), "acme", "app"); err != nil || n.Load() != 2 {
		t.Fatalf("a 429 asking for a second: %v after %d requests, want the answer after 2", err, n.Load())
	}
	long.Store(true)
	n.Store(0)
	start := time.Now()
	_, err := c.GetRepo(context.Background(), "acme", "app")
	var rl *RateLimitError
	if !errors.As(err, &rl) || !rl.Sent || rl.Until.Before(start.Add(9*time.Minute)) || n.Load() != 1 {
		t.Fatalf("a 403 asking for 10 minutes: %v after %d requests, want a *RateLimitError until then", err, n.Load())
	}
	if _, err := c.GetRepo(context.Background(), "acme", "app"); !errors.As(err, &rl) || rl.Sent || n.Load() != 1 {
		t.Fatalf("while limited: %v, %d requests; want the limit and nothing sent", err, n.Load())
	}
}

// GitHub's secondary limit says so only in the body: a *RateLimitError
// with Secondary, never tried again at once, and nothing more is sent.
func TestSecondaryLimit(t *testing.T) {
	t.Parallel()
	c, n, _ := sharedFake(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		http.Error(w, `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`, http.StatusForbidden)
	})
	_, err := c.GetRepo(context.Background(), "acme", "app")
	var rl *RateLimitError
	if !errors.As(err, &rl) || !rl.Secondary || n.Load() != 1 {
		t.Fatalf("a secondary limit: %v after %d requests, want a secondary *RateLimitError after 1", err, n.Load())
	}
	if _, err := c.GetRepo(context.Background(), "acme", "app"); !errors.As(err, &rl) || n.Load() != 1 {
		t.Fatalf("after it: %v, %d requests; want nothing sent", err, n.Load())
	}
}

// X-RateLimit-Remaining: 0 with a reset in the future stops the
// installation's calls until the reset, and only that installation's.
func TestRemainingZeroUntilReset(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(20 * time.Minute).Truncate(time.Second)
	c, n, _ := sharedFake(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		if strings.HasPrefix(r.URL.Path, "/repos/acme/") {
			w.Header().Set("X-RateLimit-Remaining", "0")
			http.Error(w, `{"message":"API rate limit exceeded for installation"}`, http.StatusForbidden)
			return
		}
		w.Header().Set("X-RateLimit-Remaining", "4000")
		io.WriteString(w, repoJSON)
	})
	c.RepoToken = func(context.Context, string, string) (string, error) { return "ghs_x", nil }
	_, err := c.GetRepo(context.Background(), "acme", "app")
	var rl *RateLimitError
	if !errors.As(err, &rl) || !rl.Until.Equal(reset) || n.Load() != 1 {
		t.Fatalf("remaining 0: %v after %d requests, want a *RateLimitError until %v", err, n.Load(), reset)
	}
	if _, err := c.GetRepo(context.Background(), "acme", "other"); !errors.As(err, &rl) || n.Load() != 1 {
		t.Fatalf("the same installation: %v, %d requests; want nothing sent", err, n.Load())
	}
	if _, err := c.GetRepo(context.Background(), "globex", "app"); err != nil || n.Load() != 2 {
		t.Fatalf("another installation: %v, %d requests; want its own answer", err, n.Load())
	}
}

// A same-host 301 (a renamed repository) or 307 is followed, each hop a
// counted call, with the method, body and token kept; a redirect to
// another host isn't, nor a fourth hop, and those errors name no path or
// token.
func TestRedirects(t *testing.T) {
	t.Parallel()
	const token = "ghs_s3cret"
	var other string
	var mu sync.Mutex
	var seen []string
	c, n, log := sharedFake(t, func(w http.ResponseWriter, r *http.Request, _ int32) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization")+" "+string(b))
		mu.Unlock()
		switch r.URL.Path {
		case "/repos/acme/old":
			w.Header().Set("Location", "/repositories/7")
			w.WriteHeader(http.StatusMovedPermanently)
		case "/repositories/7":
			io.WriteString(w, repoJSON)
		case "/repos/acme/old/pulls/1/merge":
			w.Header().Set("Location", "/repositories/7/pulls/1/merge")
			w.WriteHeader(http.StatusTemporaryRedirect)
		case "/repositories/7/pulls/1/merge":
			io.WriteString(w, `{"merged":true}`)
		case "/repos/acme/away":
			w.Header().Set("Location", other+"/repos/acme/away?access_token="+token)
			w.WriteHeader(http.StatusFound)
		case "/repos/acme/loop":
			w.Header().Set("Location", "/repos/acme/loop")
			w.WriteHeader(http.StatusPermanentRedirect)
		}
	})
	c.Token = token
	other = "https://elsewhere.example"
	took := func() []string {
		mu.Lock()
		defer mu.Unlock()
		out := seen
		seen = nil
		return out
	}
	ctx := integration.WithCaller(context.Background(), "page")
	r, err := c.GetRepo(ctx, "acme", "old")
	if err != nil || r.DefaultBranch != "main" {
		t.Fatalf("a renamed repository: %+v %v, want its answer", r, err)
	}
	if got := took(); len(got) != 2 || got[1] != "GET /repositories/7 Bearer "+token+" " {
		t.Fatalf("requests %q, want the 301 then its Location with the token", got)
	}
	if u, _ := c.HourUse(ctx, "acme", "old"); u.Calls["page"] != 2 || u.Endpoints["GET (repository)"] != 2 {
		t.Fatalf("counted calls %v, endpoints %v; want both hops", u.Calls, u.Endpoints)
	}
	if err := c.MergePull(ctx, "acme", "old", 1, "abc", "merge"); err != nil {
		t.Fatalf("a 307 on a merge: %v", err)
	}
	if got := took(); len(got) != 2 || !strings.HasPrefix(got[1], "PUT /repositories/7/pulls/1/merge Bearer "+token+" {") {
		t.Fatalf("requests %q, want the merge sent again, as it was, to the Location", got)
	}

	n.Store(0)
	_, err = c.GetRepo(ctx, "acme", "away")
	if err == nil || n.Load() != 1 {
		t.Fatalf("a redirect to another host: %v after %d requests, want an error after 1", err, n.Load())
	}
	for e := err; e != nil; e = errors.Unwrap(e) {
		if msg := e.Error(); strings.Contains(msg, token) || strings.Contains(msg, "/repos") || strings.Contains(msg, "elsewhere") {
			t.Fatalf("the error shows a path, host or token: %q", msg)
		}
	}
	n.Store(0)
	if _, err := c.GetRepo(ctx, "acme", "loop"); err == nil || !strings.Contains(err.Error(), "more than 3 times") || n.Load() != 1+maxRedirects {
		t.Fatalf("a redirect loop: %v after %d requests, want an error after %d", err, n.Load(), 1+maxRedirects)
	}
	if strings.Contains(log.String(), token) {
		t.Fatalf("the log shows the token: %s", log.String())
	}
}

// The token never reaches an error or a log line: not when GitHub can't
// be reached, not on a refused call, not on a limit.
//
// It runs in a synctest bubble, so the retries wait on fake time.
func TestTokenInNoErrorOrLog(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const token = "ghs_n0tsh0wn"
		c, _, log := sharedFake(t, func(w http.ResponseWriter, r *http.Request, n int32) {
			switch r.URL.Path {
			case "/repos/acme/limited":
				w.Header().Set("X-RateLimit-Remaining", "0")
				w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
				http.Error(w, `{"message":"API rate limit exceeded"}`, http.StatusForbidden)
			default:
				http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			}
		})
		c.RepoToken = func(context.Context, string, string) (string, error) { return token, nil }
		var errs []error
		_, err := c.GetRepo(context.Background(), "acme", "app")
		errs = append(errs, err)
		_, err = c.GetRepo(context.Background(), "acme", "limited")
		errs = append(errs, err)
		_, err = c.GetRepo(context.Background(), "acme", "limited")
		errs = append(errs, err)
		// GitHub can't be reached: every try is refused, as by a closed port.
		var tries atomic.Int32
		refused := roundTripFunc(func(r *http.Request) (*http.Response, error) {
			tries.Add(1)
			return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
		})
		down := &Client{BaseURL: "https://github.invalid", Token: token, HTTP: &http.Client{Transport: refused}, Log: c.Log}
		_, err = down.GetRepo(context.Background(), "acme", "app")
		if err == nil {
			t.Fatal("GitHub can't be reached: no error")
		}
		if tries.Load() < 2 {
			t.Fatalf("GitHub can't be reached: %d tries, want it tried again", tries.Load())
		}
		errs = append(errs, err)
		for i, err := range errs {
			if err == nil {
				t.Fatalf("call %d: no error", i)
			}
			for e := err; e != nil; e = errors.Unwrap(e) {
				if strings.Contains(e.Error(), token) {
					t.Fatalf("call %d: the error shows the token: %q", i, e.Error())
				}
			}
		}
		if strings.Contains(log.String(), token) {
			t.Fatalf("the log shows the token: %s", log.String())
		}
	})
}

// Every call goes through the shared client: a BaseURL that isn't
// https:// is refused before anything is sent.
func TestPlainHTTPRefused(t *testing.T) {
	t.Parallel()
	var hits atomic.Int32
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hits.Add(1) }))
	c := &Client{BaseURL: "http://" + strings.TrimPrefix(srv.URL, "https://"), HTTP: githubtest.HTTP(srv)}
	if _, err := c.GetRepo(context.Background(), "acme", "app"); err == nil || !strings.Contains(err.Error(), "https://") || hits.Load() != 0 {
		t.Fatalf("http://: %v, %d requests; want refused, none sent", err, hits.Load())
	}
}

// GITHUB_API_URL must be https://: anything else fails at start with the
// plain error.
func TestFromEnvNeedsHTTPS(t *testing.T) {
	for _, tc := range []struct{ url, want string }{
		{"http://ghe.example/api/v3", ErrAPIURL.Error()},
		{"ghe.example/api/v3", ErrAPIURL.Error()},
		{"https://", ErrAPIURL.Error()},
		{"https://ghe.example/api/v3/", ""},
		{"", ""},
	} {
		t.Setenv("GITHUB_API_URL", tc.url)
		c, err := FromEnv()
		if tc.want != "" {
			if err == nil || err.Error() != tc.want || c != nil {
				t.Errorf("%q: %v, want %q", tc.url, err, tc.want)
			}
			continue
		}
		if err != nil || !strings.HasPrefix(c.BaseURL, "https://") || strings.HasSuffix(c.BaseURL, "/") {
			t.Errorf("%q: %+v %v, want a client", tc.url, c, err)
		}
	}
	if ErrAPIURL.Error() != "GITHUB_API_URL must start with https://: give your GitHub Enterprise server's HTTPS address." {
		t.Fatalf("message %q", ErrAPIURL.Error())
	}
}

// The shared clients are bounded: one per key, at most maxClients.
func TestSharedClientsBounded(t *testing.T) {
	t.Parallel()
	c := &Client{BaseURL: "https://api.github.example"}
	for i := 0; i < maxClients+10; i++ {
		c.apiClient("installation:o" + strconv.Itoa(i))
	}
	c.st.mu.Lock()
	got := len(c.st.clients)
	c.st.mu.Unlock()
	if got > maxClients {
		t.Fatalf("%d shared clients kept, want at most %d", got, maxClients)
	}
	if a, b := c.apiClient("installation:x"), c.apiClient("installation:x"); a != b {
		t.Fatal("a key's shared client isn't kept")
	}
}
