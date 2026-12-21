package web

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
)

var t0 = time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)

func TestRateLimiterUnderAtOver(t *testing.T) {
	t.Parallel()

	l := newRateLimiter(3, time.Minute)
	for i := 0; i < 3; i++ {
		if ok, _ := l.allow("a", t0.Add(time.Duration(i)*time.Second)); !ok {
			t.Fatalf("call %d refused under the limit", i+1)
		}
	}
	ok, wait := l.allow("a", t0.Add(3*time.Second))
	if ok {
		t.Fatal("call over the limit allowed")
	}
	if wait != 57*time.Second {
		t.Fatalf("wait %v, want 57s (until the first call leaves the minute)", wait)
	}
	// A refused call isn't counted: the window frees as calls leave it.
	if ok, _ := l.allow("a", t0.Add(time.Minute)); !ok {
		t.Fatal("refused after the first call left the window")
	}
	if ok, _ := l.allow("a", t0.Add(time.Minute+500*time.Millisecond)); ok {
		t.Fatal("allowed while three calls are still within the minute")
	}
}

func TestRateLimiterSlides(t *testing.T) {
	t.Parallel()

	l := newRateLimiter(2, time.Minute)
	// Two calls late in one fixed minute and two early in the next would
	// pass a fixed window; a sliding one refuses the third.
	l.allow("a", t0.Add(50*time.Second))
	l.allow("a", t0.Add(55*time.Second))
	if ok, _ := l.allow("a", t0.Add(65*time.Second)); ok {
		t.Fatal("window didn't slide: third call within a minute allowed")
	}
	if ok, _ := l.allow("a", t0.Add(110*time.Second)); !ok {
		t.Fatal("refused after the first call left the sliding minute")
	}
}

func TestRateLimiterKeysAreSeparate(t *testing.T) {
	t.Parallel()

	l := newRateLimiter(1, time.Minute)
	if ok, _ := l.allow("a", t0); !ok {
		t.Fatal("a refused")
	}
	if ok, _ := l.allow("b", t0); !ok {
		t.Fatal("b shares a's count")
	}
	if ok, _ := l.blocked("a", t0); !ok {
		t.Fatal("a not at its limit")
	}
	if ok, _ := l.blocked("c", t0); ok {
		t.Fatal("unknown key blocked")
	}
}

func TestRateLimiterFullTableKeepsLimitedKeys(t *testing.T) {
	old := rateMaxKeys
	rateMaxKeys = 3
	t.Cleanup(func() { rateMaxKeys = old })
	l := newRateLimiter(2, time.Minute)
	// "busy" is being limited; "idle1" and "idle2" are not.
	l.allow("busy", t0)
	l.allow("busy", t0)
	l.allow("idle1", t0.Add(time.Second))
	l.allow("idle2", t0.Add(2*time.Second))
	// Many new keys pass through the full table.
	for i := 0; i < 20; i++ {
		if ok, _ := l.allow(fmt.Sprint("new", i), t0.Add(3*time.Second)); !ok {
			t.Fatalf("new key %d refused while idle keys could go", i)
		}
	}
	if len(l.keys) > rateMaxKeys {
		t.Fatalf("table holds %d keys, more than %d", len(l.keys), rateMaxKeys)
	}
	if ok, _ := l.blocked("busy", t0.Add(4*time.Second)); !ok {
		t.Fatal("a key being limited was dropped to make room")
	}

	// When every key kept is being limited, a new key is refused rather
	// than one of them forgotten.
	l = newRateLimiter(1, time.Minute)
	for _, k := range []string{"a", "b", "c"} {
		l.allow(k, t0)
	}
	if ok, _ := l.allow("d", t0.Add(time.Second)); ok {
		t.Fatal("new key allowed by dropping a limited one")
	}
	for _, k := range []string{"a", "b", "c"} {
		if ok, _ := l.blocked(k, t0.Add(time.Second)); !ok {
			t.Fatalf("%s dropped", k)
		}
	}
	// Once the minute is over, there's room again.
	if ok, _ := l.allow("d", t0.Add(time.Minute)); !ok {
		t.Fatal("new key refused after the others' minute was over")
	}
}

func TestRateLimiterConcurrent(t *testing.T) {
	t.Parallel()

	l := newRateLimiter(50, time.Minute)
	var allowed atomic.Int32
	var wg sync.WaitGroup
	for i := 0; i < 200; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if ok, _ := l.allow("k", t0); ok {
				allowed.Add(1)
			}
			l.allow(fmt.Sprint("other", i%7), t0)
		}(i)
	}
	wg.Wait()
	if allowed.Load() != 50 {
		t.Fatalf("%d calls allowed, want exactly 50", allowed.Load())
	}
}

func TestRetryAfterRoundsUp(t *testing.T) {
	t.Parallel()

	for wait, want := range map[time.Duration]string{0: "1", 300 * time.Millisecond: "1", time.Second: "1", 1500 * time.Millisecond: "2", 57 * time.Second: "57"} {
		if got := retryAfter(wait); got != want {
			t.Errorf("retryAfter(%v) = %s, want %s", wait, got, want)
		}
	}
}

// rateClock is a settable clock for a Server.
type rateClock struct {
	mu sync.Mutex
	at time.Time
}

func (c *rateClock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.at }
func (c *rateClock) add(d time.Duration) {
	c.mu.Lock()
	c.at = c.at.Add(d)
	c.mu.Unlock()
}

// rateAPIServer is an API server with the server-wide access key "shared-secret",
// access keys, a settable clock and a count of the calls reaching GitHub.
func rateAPIServer(t *testing.T) (*Server, *httptest.Server, *rateClock, *atomic.Int32) {
	t.Helper()
	host := fakeHost(t)
	t.Cleanup(host.Close)
	var hits atomic.Int32
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		req, _ := http.NewRequest(r.Method, host.URL+r.URL.RequestURI(), r.Body)
		req.Header = r.Header
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()
		for k, v := range resp.Header {
			w.Header()[k] = v
		}
		w.WriteHeader(resp.StatusCode)
		io.Copy(w, resp.Body)
	}))
	t.Cleanup(gh.Close)
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	store, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	clock := &rateClock{at: time.Now()}
	app.Now = clock.now
	app.Router = &route.Router{Src: client, Leases: store, Config: cfg, Now: time.Now}
	app.APIToken = "shared-secret"
	app.Tokens, _ = agenttoken.NewSigner(testKey)
	srv := serveApp(t, app)
	return app, srv, clock, &hits
}

// rateCall makes one API call and returns its status, Retry-After and error
// message.
func rateCall(t *testing.T, srv *httptest.Server, token string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/status?repo=acme/app", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	msg, _ := out["error"].(string)
	return resp.StatusCode, resp.Header.Get("Retry-After"), msg
}

func TestAPICallsLimitedPerKey(t *testing.T) {
	t.Parallel()

	app, srv, clock, hits := rateAPIServer(t)
	key, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	other, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "kate", time.Now()))

	for i := 0; i < rateCalls; i++ {
		if code, _, msg := rateCall(t, srv, key); code == http.StatusTooManyRequests {
			t.Fatalf("call %d refused under the limit: %s", i+1, msg)
		}
	}
	before := hits.Load()
	code, retry, msg := rateCall(t, srv, key)
	if code != http.StatusTooManyRequests || msg != msgTooManyCalls {
		t.Fatalf("over the limit: %d %q", code, msg)
	}
	if retry != "60" {
		t.Fatalf("Retry-After %q, want 60", retry)
	}
	if hits.Load() != before {
		t.Fatal("a refused call read GitHub")
	}
	// Another key has its own count, and so does the server-wide access key.
	if code, _, msg := rateCall(t, srv, other); code == http.StatusTooManyRequests {
		t.Fatalf("another key refused: %s", msg)
	}
	if code, _, msg := rateCall(t, srv, "shared-secret"); code == http.StatusTooManyRequests {
		t.Fatalf("server-wide access key refused: %s", msg)
	}
	// After the minute, the key works again.
	clock.add(rateWindow)
	if code, _, msg := rateCall(t, srv, key); code == http.StatusTooManyRequests {
		t.Fatalf("still refused after a minute: %s", msg)
	}
}

func TestAPISharedTokenLimited(t *testing.T) {
	t.Parallel()

	_, srv, _, _ := rateAPIServer(t)
	for i := 0; i < rateCalls; i++ {
		rateCall(t, srv, "shared-secret")
	}
	if code, retry, _ := rateCall(t, srv, "shared-secret"); code != http.StatusTooManyRequests || retry == "" {
		t.Fatalf("server-wide access key over the limit: %d, Retry-After %q", code, retry)
	}
}

func TestAPIFailedSignInsLimitedPerAddress(t *testing.T) {
	t.Parallel()

	app, srv, clock, hits := rateAPIServer(t)
	key, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	for i := 0; i < rateFails; i++ {
		token := "wrong"
		if i%2 == 0 {
			token = "" // missing counts too
		}
		if code, _, msg := rateCall(t, srv, token); code != http.StatusUnauthorized {
			t.Fatalf("failed sign-in %d: %d %s, want 401", i+1, code, msg)
		}
	}
	before := hits.Load()
	code, retry, msg := rateCall(t, srv, "wrong")
	if code != http.StatusTooManyRequests || msg != msgTooManyFails || retry == "" {
		t.Fatalf("over the limit: %d %q Retry-After %q", code, msg, retry)
	}
	// While the address waits, even a right key isn't checked, so guessing
	// stops; nothing is read from GitHub.
	if code, _, _ := rateCall(t, srv, key); code != http.StatusTooManyRequests {
		t.Fatalf("right key from a blocked address: %d, want 429", code)
	}
	if hits.Load() != before {
		t.Fatal("a refused call read GitHub")
	}
	clock.add(rateWindow)
	if code, _, msg := rateCall(t, srv, key); code == http.StatusTooManyRequests || code == http.StatusUnauthorized {
		t.Fatalf("right key after the minute: %d %s", code, msg)
	}

	// Counted by the client address rule: with ClientIPHeader set, another
	// address has its own count.
	app.ClientIPHeader = "Fly-Client-IP"
	for i := 0; i < rateFails; i++ {
		rateCallFrom(t, srv, "wrong", "192.0.2.10")
	}
	if code := rateCallFrom(t, srv, "wrong", "192.0.2.10"); code != http.StatusTooManyRequests {
		t.Fatalf("192.0.2.10 over the limit: %d", code)
	}
	if code := rateCallFrom(t, srv, "wrong", "192.0.2.11"); code != http.StatusUnauthorized {
		t.Fatalf("another address shares the count: %d", code)
	}
}

func rateCallFrom(t *testing.T, srv *httptest.Server, token, addr string) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/status?repo=acme/app", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Fly-Client-IP", addr)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func TestMCPFailedSignInsLimitedPerAddress(t *testing.T) {
	t.Parallel()

	site := connectorSite(t)
	for i := 0; i < rateFails; i++ {
		token := "bad"
		if i%2 == 0 {
			token = ""
		}
		if code, _ := rpc(t, site.URL, token, "initialize", map[string]any{"protocolVersion": "2025-06-18"}); code != http.StatusUnauthorized {
			t.Fatalf("failed sign-in %d: %d, want 401", i+1, code)
		}
	}
	code, out := rpc(t, site.URL, "bad", "initialize", map[string]any{"protocolVersion": "2025-06-18"})
	if code != http.StatusTooManyRequests || out["error"] != msgTooManyFails {
		t.Fatalf("over the limit: %d %v", code, out)
	}
}

// connectorAccess walks the connector's sign-in (register, sign in with
// GitHub, allow, exchange the code) and returns an access token.
func connectorAccess(t *testing.T, site *httptest.Server) string {
	t.Helper()
	u := site.URL
	const cb = "https://claude.ai/api/mcp/auth_callback"
	resp, err := http.Post(u+"/oauth/register", "application/json", strings.NewReader(`{"redirect_uris":["`+cb+`"],"client_name":"Claude","token_endpoint_auth_method":"none"}`))
	if err != nil {
		t.Fatal(err)
	}
	var reg map[string]any
	json.NewDecoder(resp.Body).Decode(&reg)
	resp.Body.Close()
	clientID, _ := reg["client_id"].(string)
	verifier := strings.Repeat("v", 50)
	sum := sha256.Sum256([]byte(verifier))
	form := url.Values{"response_type": {"code"}, "client_id": {clientID}, "redirect_uri": {cb}, "state": {"st8"},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
		"scope": {"mergepace"}, "resource": {u + "/mcp"}, "decision": {"allow"}}
	browser, _ := signIn(t, site, "good")
	req, _ := http.NewRequest(http.MethodPost, u+"/oauth/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Origin", u)
	r, err := browser.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	loc, _ := url.Parse(r.Header.Get("Location"))
	code, tok := postForm(t, u+"/oauth/token", url.Values{"grant_type": {"authorization_code"}, "code": {loc.Query().Get("code")},
		"redirect_uri": {cb}, "client_id": {clientID}, "resource": {u + "/mcp"}, "code_verifier": {verifier}})
	access, _ := tok["access_token"].(string)
	if code != http.StatusOK || access == "" {
		t.Fatalf("token: %d %v", code, tok)
	}
	return access
}

func TestMCPCallsLimitedPerPerson(t *testing.T) {
	t.Parallel()

	site, app := connectorApp(t, "write")
	access := connectorAccess(t, site)
	clock := &rateClock{at: time.Now()}
	app.Now = clock.now

	// Fill octo's minute, as many calls would.
	for i := 0; i < rateCalls; i++ {
		if ok, _ := app.limits().calls.allow(mcpPersonKey(&oauth.User{Login: "octo", ID: 1}), clock.now()); !ok {
			t.Fatalf("call %d refused", i+1)
		}
	}
	code, out := rpc(t, site.URL, access, "tools/call", map[string]any{"name": "my_repos", "arguments": map[string]any{}})
	if code != http.StatusOK {
		t.Fatalf("tool call over the limit: HTTP %d %v, want a tool error", code, out)
	}
	res, _ := out["result"].(map[string]any)
	if res["isError"] != true || !strings.Contains(fmt.Sprint(res["content"]), msgTooManyMCP) {
		t.Fatalf("tool call over the limit: %v", out)
	}
	clock.add(rateWindow)
	code, out = rpc(t, site.URL, access, "tools/call", map[string]any{"name": "my_repos", "arguments": map[string]any{}})
	// The tool runs again (its own answer doesn't matter here).
	if code != http.StatusOK || strings.Contains(fmt.Sprint(out), msgTooManyMCP) {
		t.Fatalf("tool call after the minute: %d %v", code, out)
	}
}

// TestMCPOverLimitReadsNothing: a tool call over the limit returns before
// the tool runs.
func TestMCPOverLimitReadsNothing(t *testing.T) {
	t.Parallel()

	app := &Server{Now: time.Now}
	ran := false
	tools := app.wrapLimits([]mcp.Tool{{Name: "t", Call: func(context.Context, json.RawMessage) (any, error) {
		ran = true
		return nil, nil
	}}})
	ctx := context.WithValue(context.Background(), mcpLimitKey{}, msgTooManyMCP)
	_, err := tools[0].Call(ctx, json.RawMessage(`{}`))
	if err == nil || err.Error() != msgTooManyMCP || ran {
		t.Fatalf("over the limit: err %v, ran %v", err, ran)
	}
	if _, err := tools[0].Call(context.Background(), json.RawMessage(`{}`)); err != nil || !ran {
		t.Fatalf("under the limit: err %v, ran %v", err, ran)
	}
}

// A flood of new keys against a full table frees a batch at once, so most
// new keys find room without a scan, and keys being limited stay.
func TestRateLimiterFloodEvictsInBatches(t *testing.T) {
	old := rateMaxKeys
	rateMaxKeys = 64
	t.Cleanup(func() { rateMaxKeys = old })
	l := newRateLimiter(2, time.Minute)
	l.allow("busy", t0)
	l.allow("busy", t0)
	for i := 0; i < rateMaxKeys-1; i++ {
		l.allow(fmt.Sprint("old", i), t0.Add(time.Duration(i)*time.Millisecond))
	}
	if len(l.keys) != rateMaxKeys {
		t.Fatalf("table holds %d keys, want it full (%d)", len(l.keys), rateMaxKeys)
	}
	now := t0.Add(time.Second)
	l.allow("flood0", now)
	if want := rateMaxKeys - rateMaxKeys/evictBatch + 1; len(l.keys) != want {
		t.Fatalf("after the first new key the table holds %d keys, want %d (a batch freed)", len(l.keys), want)
	}
	// The oldest idle keys went first; the limited one stayed.
	if _, ok := l.keys["old0"]; ok {
		t.Fatal("the oldest idle key was kept")
	}
	if _, ok := l.keys[fmt.Sprint("old", rateMaxKeys-2)]; !ok {
		t.Fatal("the newest idle key was dropped")
	}
	for i := 1; i < 1000; i++ {
		if ok, _ := l.allow(fmt.Sprint("flood", i), now); !ok {
			t.Fatalf("new key %d refused while idle keys could go", i)
		}
		if len(l.keys) > rateMaxKeys {
			t.Fatalf("table holds %d keys, more than %d", len(l.keys), rateMaxKeys)
		}
	}
	if ok, _ := l.blocked("busy", now); !ok {
		t.Fatal("a key being limited was dropped in the flood")
	}
}

// With every key limited, refusing a new key doesn't scan the table until
// the first of them is free again.
func TestRateLimiterFullOfLimitedKeysRefusesWithoutScanning(t *testing.T) {
	old := rateMaxKeys
	rateMaxKeys = 3
	t.Cleanup(func() { rateMaxKeys = old })
	l := newRateLimiter(1, time.Minute)
	l.allow("a", t0.Add(10*time.Second))
	l.allow("b", t0)
	l.allow("c", t0.Add(20*time.Second))
	if ok, wait := l.allow("d", t0.Add(30*time.Second)); ok || wait != time.Minute {
		t.Fatalf("new key with every key limited: %v, wait %v", ok, wait)
	}
	if !l.fullUntil.Equal(t0.Add(time.Minute)) {
		t.Fatalf("fullUntil = %v, want when b is free (%v)", l.fullUntil, t0.Add(time.Minute))
	}
	// b frees first; the new key then finds room.
	if ok, _ := l.allow("d", t0.Add(time.Minute)); !ok {
		t.Fatal("new key refused after b's minute was over")
	}
}

// A valid key asking for a repository outside its scope (403) is not a
// failed sign-in: it never counts toward the address's limit.
func TestAPIOutOfScopeIsNotAFailedSignIn(t *testing.T) {
	t.Parallel()

	app, srv, _, _ := rateAPIServer(t)
	key, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	for i := 0; i < rateFails+5; i++ {
		req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/status?repo=other/repo", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Fatalf("call %d: %d, want 403", i+1, resp.StatusCode)
		}
	}
	if code, _, msg := rateCall(t, srv, "wrong"); code != http.StatusUnauthorized {
		t.Fatalf("a wrong key after 403s: %d %s, want 401 (the 403s weren't counted)", code, msg)
	}
}

// #1541: an organization's calls a minute (org_limits calls_per_minute)
// are allowed below its cap and refused at it, each organization on its
// own, sliding over the minute.
func TestOrgCallLimiterUnderAtOver(t *testing.T) {
	t.Parallel()

	l := newOrgCallLimiter(time.Minute)
	for i := range 3 {
		if ok, _ := l.allow("acme", 3, t0.Add(time.Duration(i)*time.Second)); !ok {
			t.Fatalf("call %d refused under the cap", i+1)
		}
	}
	ok, wait := l.allow("acme", 3, t0.Add(10*time.Second))
	if ok || wait <= 0 || wait > 2*time.Minute {
		t.Fatalf("at the cap: %v, wait %v", ok, wait)
	}
	if ok, _ := l.allow("other", 3, t0.Add(10*time.Second)); !ok {
		t.Fatal("another organization refused")
	}
	// A raised cap lets more through at once; refused calls weren't counted.
	if ok, _ := l.allow("acme", 4, t0.Add(10*time.Second)); !ok {
		t.Fatal("raised cap refused")
	}
	// Sliding: just into the next minute the last one still counts nearly
	// whole; once it has left, calls go again, and the wait said when.
	if ok, _ := l.allow("acme", 4, t0.Add(time.Minute+time.Second)); ok {
		t.Fatal("allowed while the last minute's calls still count")
	}
	_, wait = l.allow("acme", 4, t0.Add(time.Minute+time.Second))
	if ok, _ := l.allow("acme", 4, t0.Add(time.Minute+time.Second+wait)); !ok {
		t.Fatalf("refused after waiting %v as told", wait)
	}
	if ok, _ := l.allow("acme", 4, t0.Add(3*time.Minute)); !ok {
		t.Fatal("refused after two quiet minutes")
	}
}

// The organization limiter keeps at most rateMaxKeys organizations, never
// drops one being limited, and refuses a new one when every one is.
func TestOrgCallLimiterBounded(t *testing.T) {
	old := rateMaxKeys
	rateMaxKeys = 3
	t.Cleanup(func() { rateMaxKeys = old })
	l := newOrgCallLimiter(time.Minute)
	l.allow("busy", 1, t0)
	l.allow("idle1", 5, t0)
	l.allow("idle2", 5, t0)
	for i := range 20 {
		if ok, _ := l.allow(fmt.Sprint("new", i), 5, t0.Add(time.Second)); !ok {
			t.Fatalf("new organization %d refused while idle ones could go", i)
		}
	}
	if len(l.orgs) > rateMaxKeys {
		t.Fatalf("holds %d organizations, more than %d", len(l.orgs), rateMaxKeys)
	}
	if ok, _ := l.allow("busy", 1, t0.Add(2*time.Second)); ok {
		t.Fatal("an organization being limited was dropped to make room")
	}

	l = newOrgCallLimiter(time.Minute)
	for _, o := range []string{"a", "b", "c"} {
		l.allow(o, 1, t0)
	}
	if ok, _ := l.allow("d", 1, t0.Add(time.Second)); ok {
		t.Fatal("new organization allowed by dropping a limited one")
	}
	if ok, _ := l.allow("d", 1, t0.Add(3*time.Minute)); !ok {
		t.Fatal("new organization refused once the others' minutes were over")
	}
}

// rateCallRepo is rateCall for repo.
func rateCallRepo(t *testing.T, srv *httptest.Server, token, repo string) (int, string, string) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/v1/status?repo="+repo, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	json.NewDecoder(resp.Body).Decode(&out)
	msg, _ := out["error"].(string)
	return resp.StatusCode, resp.Header.Get("Retry-After"), msg
}

// #1541: API calls count against the key's organization across its keys:
// refused at the cap with 429, Retry-After and the organization's name
// only, reading nothing from the code host; an override wins both ways;
// another organization and the server-wide access key aren't refused.
func TestAPICallsLimitedPerOrganization(t *testing.T) {
	t.Parallel()

	app, srv, _, hits := rateAPIServer(t)
	l := orglimits.From(config.OrgLimits{CallsPerMinute: new(4),
		Orgs: map[string]config.OrgCaps{"big": {CallsPerMinute: new(6)}, "tiny": {CallsPerMinute: new(1)}}})
	app.limits().caps = &l
	octo, _, _ := listed(t, app)(app.Tokens.Make("acme/app", "octo", time.Now()))
	kate, _, _ := listed(t, app)(app.Tokens.Make("Acme/web", "kate", time.Now()))
	for i, k := range []string{octo, kate, octo, kate} {
		if code, _, msg := rateCall(t, srv, k); code == http.StatusTooManyRequests {
			t.Fatalf("call %d refused under the cap: %s", i+1, msg)
		}
	}
	before := hits.Load()
	code, retry, msg := rateCall(t, srv, kate)
	if code != http.StatusTooManyRequests || retry == "" || msg != "Too many calls from Acme this minute. Wait a minute, then try again." {
		t.Fatalf("at the cap: %d %q %q", code, retry, msg)
	}
	if hits.Load() != before {
		t.Fatal("a refused call read the code host")
	}
	other, _, _ := listed(t, app)(app.Tokens.Make("other/app", "octo", time.Now()))
	if code, _, msg := rateCallRepo(t, srv, other, "other/app"); code == http.StatusTooManyRequests {
		t.Fatalf("another organization refused: %s", msg)
	}
	if code, _, msg := rateCall(t, srv, "shared-secret"); code == http.StatusTooManyRequests {
		t.Fatalf("the server-wide access key (no organization) refused: %s", msg)
	}
	big, _, _ := listed(t, app)(app.Tokens.Make("big/app", "octo", time.Now()))
	for i := range 6 {
		if code, _, msg := rateCallRepo(t, srv, big, "big/app"); code == http.StatusTooManyRequests {
			t.Fatalf("raised override: call %d refused: %s", i+1, msg)
		}
	}
	if code, _, _ := rateCallRepo(t, srv, big, "big/app"); code != http.StatusTooManyRequests {
		t.Fatalf("raised override, over it: %d", code)
	}
	tiny, _, _ := listed(t, app)(app.Tokens.Make("tiny/app", "octo", time.Now()))
	rateCallRepo(t, srv, tiny, "tiny/app")
	if code, _, msg := rateCallRepo(t, srv, tiny, "tiny/app"); code != http.StatusTooManyRequests || strings.Contains(msg, "acme") {
		t.Fatalf("lowered override: %d %q", code, msg)
	}
}

// #1541: a connector tool call counts against its repository's
// organization (given, or the one used last) when the person is known to
// reach it; over the cap it is a tool error naming that organization, and
// the tool doesn't run. A call with no repository, or naming one the
// person isn't known to reach, counts only per person.
func TestMCPCallsLimitedPerOrganization(t *testing.T) {
	t.Parallel()

	app := &Server{Now: func() time.Time { return t0 }}
	l := orglimits.From(config.OrgLimits{CallsPerMinute: new(2)})
	app.limits().caps = &l
	runs := 0
	tools := app.wrapLimits([]mcp.Tool{{Name: "t", Call: func(context.Context, json.RawMessage) (any, error) {
		runs++
		return nil, nil
	}}})
	octo := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "octo", ID: 7})
	call := func(ctx context.Context, args string) error {
		t.Helper()
		_, err := tools[0].Call(ctx, json.RawMessage(args))
		return err
	}
	// octo can write to acme/app (a kept access answer).
	app.perms = permsFrom(map[string]permEntry{permKey("octo", 7, "acme/app", false): {perm: "write", at: t0}})
	for range 2 {
		if err := call(octo, `{"repo":"acme/app"}`); err != nil {
			t.Fatal(err)
		}
	}
	// The repository used last stands in for a left-out one.
	app.lastMCP = map[string]string{"7/octo/b1": "Acme/web"}
	err := call(octo, `{"agent":"b1"}`)
	if err == nil || err.Error() != "Too many calls from Acme this minute. Wait a minute, then try again." || runs != 2 {
		t.Fatalf("over the cap: %v, runs %d", err, runs)
	}
	// A repository octo isn't known to reach isn't counted for its
	// organization: other isn't refused however often it is named.
	for range 5 {
		if err := call(octo, `{"repo":"other/app"}`); err != nil {
			t.Fatalf("another organization: %v", err)
		}
	}
	if err := call(octo, `{}`); err != nil || runs != 8 {
		t.Fatalf("no repository: %v, runs %d", err, runs)
	}
}

// #1541 review: someone signed in without access to victim's repositories
// can't spend victim's calls by naming them; victim's own people still get
// their calls through.
func TestMCPCallsNamingAnotherOrganizationNotCounted(t *testing.T) {
	t.Parallel()

	app := &Server{Now: func() time.Time { return t0 }}
	l := orglimits.From(config.OrgLimits{CallsPerMinute: new(2)})
	app.limits().caps = &l
	tools := app.wrapLimits([]mcp.Tool{{Name: "t", Call: func(context.Context, json.RawMessage) (any, error) {
		return nil, nil
	}}})
	mallory := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "mallory", ID: 9})
	vic := context.WithValue(context.Background(), mcpUserKey{}, &oauth.User{Login: "vic", ID: 8})
	app.perms = permsFrom(map[string]permEntry{
		permKey("mallory", 9, "victim/x", false): {perm: "none", at: t0},
		permKey("vic", 8, "victim/x", false):     {perm: "write", at: t0},
	})
	for range 10 {
		tools[0].Call(mallory, json.RawMessage(`{"repo":"victim/x"}`))
		tools[0].Call(mallory, json.RawMessage(`{"repo":"victim/y"}`))
	}
	for i := range 2 {
		if _, err := tools[0].Call(vic, json.RawMessage(`{"repo":"victim/x"}`)); err != nil {
			t.Fatalf("victim's call %d refused after another person named its repositories: %v", i+1, err)
		}
	}
	// An access answer older than permTTL doesn't tie a call either.
	app.perms.Put(permKey("mallory", 9, "victim/z", false), permEntry{perm: "write", at: t0.Add(-permTTL)})
	if _, err := tools[0].Call(mallory, json.RawMessage(`{"repo":"victim/z"}`)); err != nil {
		t.Fatalf("an old access answer counted: %v", err)
	}
}

// #1541 review: a call for several organizations refused by one of them
// counts against none.
func TestOrgCallLimiterRefusedCountsNone(t *testing.T) {
	t.Parallel()

	l := newOrgCallLimiter(time.Minute)
	l.allow("full", 1, t0)
	for range 5 {
		if i, ok, _ := l.allowAll([]string{"free", "full"}, []int{1, 1}, t0); ok || i != 1 {
			t.Fatalf("refused by full: %v at %d", ok, i)
		}
	}
	if ok, _ := l.allow("free", 1, t0); !ok {
		t.Fatal("refused calls were counted against free")
	}
}

// When every address kept is being held for bad webhook signatures, a new
// address's failed request is answered 429 (fail closed for it), and an
// address with no count is never held, so GitHub's signed deliveries still
// get through (#1768). It lowers rateMaxKeys, so it doesn't run in
// parallel.
func TestHookFailsFullTable(t *testing.T) {
	old := rateMaxKeys
	rateMaxKeys = 2
	t.Cleanup(func() { rateMaxKeys = old })
	app := &Server{Now: func() time.Time { return t0 }, ClientIPHeader: "X-Forwarded-For"}
	fail := func(from string) int {
		r := httptest.NewRequest(http.MethodPost, "/webhooks/github", nil)
		r.Header.Set("X-Forwarded-For", from)
		w := httptest.NewRecorder()
		app.hookFailed(w, r, http.StatusUnauthorized, "Bad signature.")
		return w.Code
	}
	blocked := func(from string) bool {
		r := httptest.NewRequest(http.MethodPost, "/webhooks/github", nil)
		r.Header.Set("X-Forwarded-For", from)
		return app.hookBlocked(httptest.NewRecorder(), r)
	}
	for _, from := range []string{"192.0.2.1", "192.0.2.2"} {
		for range rateFails {
			if code := fail(from); code != http.StatusUnauthorized {
				t.Fatalf("%s: %d before its limit", from, code)
			}
		}
		if !blocked(from) {
			t.Fatalf("%s not held after %d failures", from, rateFails)
		}
	}
	if code := fail("192.0.2.3"); code != http.StatusTooManyRequests {
		t.Fatalf("new address with a full table: %d, want 429", code)
	}
	if blocked("192.0.2.4") {
		t.Fatal("an address with no failures is held")
	}
}
