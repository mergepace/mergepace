package web

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/mcp"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/store"
)

// Rate limits on the API (/api/v1/*) and the MCP connector (/mcp), so a
// runaway agent loop, a leaked key or someone guessing keys can't send as
// many calls as they like (each call may read GitHub, and Mergepace's GitHub
// limit is shared by every repository). docs/hosting.md names them. GitHub's
// own signed webhooks aren't limited here; only webhook requests whose
// signature fails are counted, per client address (hookFails).
const (
	// rateCalls is how many calls one access key (or the server-wide access key) or
	// one signed-in person may make within rateWindow.
	rateCalls = 120
	// rateFails is how many failed sign-ins (missing or wrong token) one
	// client address may make within rateWindow. Only a token that is
	// missing, wrong, expired or cancelled counts. A 503 because the saved
	// tokens can't be read yet (agenttoken.ErrNotRead) and a 403 for a
	// repository outside a valid key's scope don't: neither is a guess at a
	// key, and counting them would lock out a client with a good key
	// while Mergepace's own storage is down.
	rateFails = 20
	// rateWindow is the sliding window both limits count over.
	rateWindow = time.Minute
	// downloadBuilds is how many builds (GET /download/mergepace-<os>-<arch>)
	// one client address may fetch within downloadWindow, so a team behind
	// one address can still install. SHA256SUMS isn't counted.
	downloadBuilds = 30
	// downloadWindow is the sliding window downloadBuilds counts over.
	downloadWindow = time.Hour
)

// rateMaxKeys is how many keys each limiter remembers at once (a variable
// so tests can lower it). Memory stays bounded: at most rateMaxKeys keys of
// at most the limit's own number of times each.
var rateMaxKeys = 4096

// The answers to a refused call.
const (
	msgTooManyCalls     = "Too many calls from this key. Wait a minute, then try again."
	msgTooManyMCP       = "Too many calls from your account. Wait a minute, then try again."
	msgTooManyFails     = "Too many failed sign-ins from this address. Wait a minute, then try again."
	msgTooManyDownloads = "Too many downloads from this address. Wait a few minutes, then try again."
	msgTooManyHooks     = "Too many webhook deliveries with a bad signature from this address. Check the webhook secret matches MERGEPACE_WEBHOOK_SECRET, wait a minute, then try again."
)

// rateLimiter counts events per key over a sliding window: an event is
// allowed while fewer than max were allowed in the last window. It keeps at
// most rateMaxKeys keys and never drops one that is being limited while
// another can go. It is safe for concurrent use.
type rateLimiter struct {
	max    int
	window time.Duration

	mu   sync.Mutex
	keys map[string]*rateKey
	// fullUntil is, while every key kept is being limited, the earliest time
	// one of them is not: makeRoom refuses without scanning until then.
	fullUntil time.Time
}

// rateKey holds one key's allowed events still within the window, oldest
// first (at most max).
type rateKey struct{ times []time.Time }

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{max: max, window: window, keys: map[string]*rateKey{}}
}

// recent drops the times that have left the window and returns how many are
// left.
func (k *rateKey) recent(now time.Time, window time.Duration) int {
	i := 0
	for i < len(k.times) && !now.Before(k.times[i].Add(window)) {
		i++
	}
	k.times = k.times[i:]
	return len(k.times)
}

// limited reports whether k is at its limit now (after recent).
func (l *rateLimiter) limited(k *rateKey, now time.Time) bool {
	return k.recent(now, l.window) >= l.max
}

// wait is how long until k may go again: until its oldest counted event
// leaves the window. Call with k limited.
func (l *rateLimiter) wait(k *rateKey, now time.Time) time.Duration {
	return k.times[0].Add(l.window).Sub(now)
}

// allow counts one event for key at now if the key is under its limit. If
// not, it returns false and how long to wait before trying again; refused
// events aren't counted.
func (l *rateLimiter) allow(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k, ok := l.keys[key]
	if ok && l.limited(k, now) {
		return false, l.wait(k, now)
	}
	if !ok {
		if !l.makeRoom(now) {
			// Every key kept is being limited: refuse rather than forget
			// one of them (fail closed); room comes back within a window.
			return false, l.window
		}
		k = &rateKey{times: make([]time.Time, 0, min(l.max, 8))}
		l.keys[key] = k
	}
	k.times = append(k.times, now)
	return true, 0
}

// blocked reports whether key is at its limit, without counting anything,
// and how long to wait if it is.
func (l *rateLimiter) blocked(key string, now time.Time) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	k, ok := l.keys[key]
	if !ok || !l.limited(k, now) {
		return false, 0
	}
	return true, l.wait(k, now)
}

// evictBatch is the share of the table (1/evictBatch) makeRoom frees at
// once when it is full, so a flood of new keys costs a scan per
// rateMaxKeys/evictBatch keys, not one per key.
const evictBatch = 8

// makeRoom makes room for one more key: it drops keys with nothing left in
// the window and, if the table is still full, a batch of the keys not being
// limited whose latest events are oldest. It never drops a key being
// limited, and reports false when every key is. Call with mu held.
func (l *rateLimiter) makeRoom(now time.Time) bool {
	if len(l.keys) < rateMaxKeys {
		return true
	}
	if now.Before(l.fullUntil) {
		return false // every key is still limited: no need to look again
	}
	type idleKey struct {
		key  string
		last time.Time
	}
	var idle []idleKey
	var frees time.Time // when the first limited key is no longer limited
	for key, k := range l.keys {
		if k.recent(now, l.window) == 0 {
			delete(l.keys, key)
			continue
		}
		if len(k.times) >= l.max {
			if until := k.times[0].Add(l.window); frees.IsZero() || until.Before(frees) {
				frees = until
			}
			continue // being limited: kept
		}
		idle = append(idle, idleKey{key, k.times[len(k.times)-1]})
	}
	if len(l.keys) < rateMaxKeys {
		return true
	}
	if len(idle) == 0 {
		l.fullUntil = frees
		return false
	}
	sort.Slice(idle, func(i, j int) bool { return idle[i].last.Before(idle[j].last) })
	n := max(1, rateMaxKeys/evictBatch)
	for _, e := range idle[:min(n, len(idle))] {
		delete(l.keys, e.key)
	}
	return true
}

// orgCallLimiter counts each organization's API and connector calls over
// a sliding window, against its cap of calls a minute (org_limits
// calls_per_minute), on this server copy alone: with several copies each
// enforces the full cap (docs/hosting.md). Caps go up to 1,000,000, so it
// keeps two counts per organization (this window's and the last one's,
// weighted by how much of it is still in the sliding window) rather than
// each call's time. It keeps at most rateMaxKeys organizations, drops
// idle ones first and never one being limited (fail closed). It is safe
// for concurrent use.
type orgCallLimiter struct {
	window time.Duration

	mu   sync.Mutex
	orgs map[string]*orgCalls
}

// orgCalls are one organization's calls allowed in the fixed window
// starting at start (cur) and in the one before it (prev).
type orgCalls struct {
	start     time.Time
	cur, prev int
	limit     int // its cap at its last call
}

func newOrgCallLimiter(window time.Duration) *orgCallLimiter {
	return &orgCallLimiter{window: window, orgs: map[string]*orgCalls{}}
}

// roll moves c on to the fixed window holding now.
func (c *orgCalls) roll(now time.Time, window time.Duration) {
	start := now.Truncate(window)
	switch {
	case !start.After(c.start):
		return
	case start.Sub(c.start) == window:
		c.prev, c.cur = c.cur, 0
	default:
		c.prev, c.cur = 0, 0
	}
	c.start = start
}

// count is c's calls within the sliding window ending at now (after roll).
func (c *orgCalls) count(now time.Time, window time.Duration) float64 {
	left := 1 - float64(now.Sub(c.start))/float64(window)
	return float64(c.prev)*left + float64(c.cur)
}

// wait is how long until c may count one more call under limit (after
// roll, c at it).
func (c *orgCalls) wait(now time.Time, window time.Duration, limit int) time.Duration {
	room := float64(limit - 1) // what the window may hold before the call
	if float64(c.cur) <= room && c.prev > 0 {
		// Within this window, once enough of the last one has left it.
		f := 1 - (room-float64(c.cur))/float64(c.prev)
		return time.Duration(f*float64(window)) - now.Sub(c.start)
	}
	// In the next window, once enough of this one has left it.
	next := c.start.Add(window).Sub(now)
	return next + time.Duration((1-room/float64(max(c.cur, 1)))*float64(window))
}

// allow counts one call for org at now if it is under limit. If not, it
// returns false and how long to wait; refused calls aren't counted.
func (l *orgCallLimiter) allow(org string, limit int, now time.Time) (bool, time.Duration) {
	_, ok, wait := l.allowAll([]string{org}, []int{limit}, now)
	return ok, wait
}

// allowAll counts one call for each of orgs (with its limit in limits) at
// now only if every one is under its limit. If not, it returns the index
// of the first one refused, false and how long to wait; nothing is
// counted then, for any of them.
func (l *orgCallLimiter) allowAll(orgs []string, limits []int, now time.Time) (int, bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	calls := make([]*orgCalls, len(orgs))
	for i, org := range orgs {
		limit := limits[i]
		c, ok := l.orgs[org]
		if ok {
			c.limit = limit
			c.roll(now, l.window)
			if c.count(now, l.window)+1 > float64(limit) {
				return i, false, max(c.wait(now, l.window, limit), time.Second)
			}
		} else {
			if !l.makeRoom(now) {
				return i, false, l.window
			}
			c = &orgCalls{start: now.Truncate(l.window), limit: limit}
			l.orgs[org] = c
		}
		calls[i] = c
	}
	for i, c := range calls {
		c.cur++
		// Kept again in case making room for a later one dropped it.
		l.orgs[orgs[i]] = c
	}
	return 0, true, 0
}

// makeRoom makes room for one more organization, as rateLimiter's does:
// it drops those with no calls left in the window and, if still full, a
// batch of those not being limited with the fewest calls. It never drops
// one being limited, and reports false when every one is. Call with mu
// held.
func (l *orgCallLimiter) makeRoom(now time.Time) bool {
	if len(l.orgs) < rateMaxKeys {
		return true
	}
	type idle struct {
		org string
		n   float64
	}
	var some []idle
	for org, c := range l.orgs {
		c.roll(now, l.window)
		n := c.count(now, l.window)
		switch {
		case n <= 0:
			delete(l.orgs, org)
		case n+1 <= float64(c.limit):
			some = append(some, idle{org, n})
		}
	}
	if len(l.orgs) < rateMaxKeys {
		return true
	}
	if len(some) == 0 {
		return false
	}
	sort.Slice(some, func(i, j int) bool { return some[i].n < some[j].n })
	for _, e := range some[:min(max(1, rateMaxKeys/evictBatch), len(some))] {
		delete(l.orgs, e.org)
	}
	return true
}

// serverLimits are one Server's limiters.
type serverLimits struct {
	calls *rateLimiter // per access key, server-wide access key or signed-in person
	fails *rateLimiter // failed sign-ins per client address
	// hookFails is webhook requests whose signature failed, per client
	// address (#1768), apart from fails so neither locks out the other.
	hookFails *rateLimiter
	// downloads is CLI builds fetched from /download, per client address.
	downloads *rateLimiter
	orgs      *orgCallLimiter // per organization (org_limits calls_per_minute)
	// caps, when set (tests), are this Server's caps per organization
	// instead of the server's (store.OrgLimits).
	caps *orglimits.Limits
}

// limits is this Server's limiters.
func (s *Server) limits() *serverLimits {
	return s.per.limits.get(func() *serverLimits {
		return &serverLimits{
			calls:     newRateLimiter(rateCalls, rateWindow),
			fails:     newRateLimiter(rateFails, rateWindow),
			hookFails: newRateLimiter(rateFails, rateWindow),
			downloads: newRateLimiter(downloadBuilds, downloadWindow),
			orgs:      newOrgCallLimiter(rateWindow),
		}
	})
}

// orgCaps are the caps per organization this Server counts against: the
// server's org_limits (store.OrgLimits).
func (s *Server) orgCaps() orglimits.Limits {
	if l := s.limits().caps; l != nil {
		return *l
	}
	return store.OrgLimits()
}

// orgCallsAllow counts one call for each of orgs (any case) against its
// cap of calls a minute, only if every one is under it. Over one, it
// returns that organization (as given) and how long to wait, and counts
// nothing; a call with no organization is only counted per key.
func (s *Server) orgCallsAllow(orgs []string, now time.Time) (string, time.Duration, bool) {
	if len(orgs) == 0 {
		return "", 0, true
	}
	caps := s.orgCaps()
	lower := make([]string, len(orgs))
	limits := make([]int, len(orgs))
	for i, org := range orgs {
		lower[i] = strings.ToLower(org)
		limits[i] = caps.Cap(org, orglimits.CallsPerMinute)
	}
	if i, ok, wait := s.limits().orgs.allowAll(lower, limits, now); !ok {
		return orgs[i], wait, false
	}
	return "", 0, true
}

// msgTooManyOrgCalls is the answer to a call over org's cap of calls a
// minute. It names only org.
func msgTooManyOrgCalls(org string) string {
	return "Too many calls from " + org + " this minute. Wait a minute, then try again."
}

// claimOrgs are the organizations c's key is for, as written, each once
// (any case): its repository's owner, or a worker key's repositories'.
func claimOrgs(c agenttoken.Claims) []string {
	var out []string
	for _, repo := range append([]string{c.Repo}, c.Repos...) {
		org := orglimits.OrgOf(repo)
		if org == "" || slices.ContainsFunc(out, func(o string) bool { return strings.EqualFold(o, org) }) {
			continue
		}
		out = append(out, org)
	}
	return out
}

// apiKeyID is the key an API call is counted under: "shared" for the shared
// token, otherwise a hash of the token itself (never the token), so each
// access key, worker key and start key has its own count.
func apiKeyID(token string) string {
	sum := sha256.Sum256([]byte(token))
	return "key:" + hex.EncodeToString(sum[:16])
}

// tooMany answers a refused call: 429 with Retry-After (whole seconds,
// rounded up) and msg.
func tooMany(w http.ResponseWriter, wait time.Duration, msg string) {
	w.Header().Set("Retry-After", retryAfter(wait))
	writeErr(w, http.StatusTooManyRequests, msg)
}

// retryAfter is wait in whole seconds, rounded up, at least 1.
func retryAfter(wait time.Duration) string {
	secs := int((wait + time.Second - 1) / time.Second)
	if secs < 1 {
		secs = 1
	}
	return strconv.Itoa(secs)
}

// apiFailed counts a failed API sign-in from r's address, then answers it:
// with code and msg, or 429 once the address is over its limit.
func (s *Server) apiFailed(w http.ResponseWriter, r *http.Request, code int, msg string) {
	if ok, wait := s.limits().fails.allow(s.clientAddr(r), s.Now()); !ok {
		tooMany(w, wait, msgTooManyFails)
		return
	}
	writeErr(w, code, msg)
}

// failsBlocked answers 429 and returns true when r's address made too many
// failed sign-ins: its token isn't even checked then, so guessing stops.
func (s *Server) failsBlocked(w http.ResponseWriter, r *http.Request) bool {
	if over, wait := s.limits().fails.blocked(s.clientAddr(r), s.Now()); over {
		tooMany(w, wait, msgTooManyFails)
		return true
	}
	return false
}

// mcpLimitKey marks an MCP request over its person's limit; tool calls then
// answer with a tool error before reading anything.
type mcpLimitKey struct{}

// mcpOverLimit is the tool error for a request over its limit, or nil.
func mcpOverLimit(ctx context.Context) error {
	if msg, ok := ctx.Value(mcpLimitKey{}).(string); ok {
		return &mcp.UserError{Msg: msg}
	}
	return nil
}

// mcpFailed counts a failed connector sign-in from r's address. Over the
// limit it answers 429 itself and returns false; otherwise the caller
// answers.
func (s *Server) mcpFailed(w http.ResponseWriter, r *http.Request) bool {
	if ok, wait := s.limits().fails.allow(s.clientAddr(r), s.Now()); !ok {
		tooMany(w, wait, msgTooManyFails)
		return false
	}
	return true
}

// mcpPersonKey is the key a signed-in person's connector calls are counted
// under: their GitHub account ID, or their login for a sign-in without one.
func mcpPersonKey(u *oauth.User) string {
	if u.ID != 0 {
		return "person:" + strconv.FormatInt(u.ID, 10)
	}
	return "login:" + strings.ToLower(u.Login)
}

// hookFailed counts a webhook request from r's address whose signature
// failed, then answers it: with code and msg, or 429 once the address is
// over its limit (or, when every address kept is being limited, at once:
// fail closed for a sender that already failed).
func (s *Server) hookFailed(w http.ResponseWriter, r *http.Request, code int, msg string) {
	if ok, wait := s.limits().hookFails.allow(s.clientAddr(r), s.Now()); !ok {
		hookTooMany(w, wait)
		return
	}
	http.Error(w, msg, code)
}

// hookBlocked answers 429 and returns true when r's address sent too many
// webhook requests with a bad signature in the last minute: its body isn't
// read then (#1768). An address not counted is never blocked, so a full
// table never holds GitHub's signed deliveries back.
func (s *Server) hookBlocked(w http.ResponseWriter, r *http.Request) bool {
	if over, wait := s.limits().hookFails.blocked(s.clientAddr(r), s.Now()); over {
		hookTooMany(w, wait)
		return true
	}
	return false
}

// hookTooMany answers a refused webhook request: 429 with Retry-After, in
// plain text as the webhook's other answers. The connection is closed, so
// the server doesn't read the unread body to reuse it either.
func hookTooMany(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", retryAfter(wait))
	w.Header().Set("Connection", "close")
	http.Error(w, msgTooManyHooks, http.StatusTooManyRequests)
}
