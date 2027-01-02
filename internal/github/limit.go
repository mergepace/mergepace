package github

import (
	"context"
	"encoding/json"
	"log/slog"
	randv2 "math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
)

// Rate limits, call counts and conditional requests (#572, #573).
//
// GitHub gives each installation (or token) its own hourly budget. The
// client keeps, per installation, in memory:
//   - when a limit that is used up resets: until then no call is made
//     with that installation's token, and calls fail at once with a
//     *RateLimitError (one shared "limited until", so nothing loops);
//   - the latest X-RateLimit-* numbers GitHub sent, and how many calls each
//     caller made this hour (Usage), logged once an hour and when the
//     server stops, and saved for every server copy to sum with a
//     CallStore (callcount.go, #3138);
//   - a bounded cache of ETags and answers, so a read of something that
//     hasn't changed is asked with If-None-Match and a 304 (which GitHub
//     doesn't count against the limit) is served from the cache; with an
//     AnswerStore it is also kept in the database, so a new server copy
//     starts warm and copies share it (etagstore.go, #3162).
// Nothing is shared across installations.

// RateLimitError is GitHub refusing a call for a rate limit, or a call not
// made because one is in force. It is an integration.Limit.
type RateLimitError struct {
	// Scope is "installation" (a GitHub App) or "token".
	Scope string
	// Key is the installation's account (the owner, in lower case) or
	// "token"; never a token.
	Key string
	// Until is when the limit resets.
	Until time.Time
	// Secondary is true for GitHub's "secondary rate limit" (too many calls
	// at once or too fast), not the hourly budget.
	Secondary bool
	// Sent is true when this call was refused by GitHub; false when it
	// wasn't made because the limit was already in force.
	Sent bool
	now  time.Time
}

func (e *RateLimitError) Error() string {
	return e.LimitText(e.now) + " Mergepace makes no calls with it until then."
}

// LimitedUntil is when the limit resets.
func (e *RateLimitError) LimitedUntil() time.Time { return e.Until }

// ShortTerm is true for the secondary limit (too many calls at once), not the
// hourly budget.
func (e *RateLimitError) ShortTerm() bool { return e.Secondary }

// LimitText is "GitHub's API limit for this installation is used up until
// 13:00 UTC (in 8 min)."
func (e *RateLimitError) LimitText(now time.Time) string {
	return integration.LimitSentence("GitHub", e.Scope, e.Until, now)
}

func callerOf(ctx context.Context) string { return integration.CallerOf(ctx) }

// Bounds of what the client keeps in memory.
const (
	maxKeys       = 2000      // installations with state kept
	maxCached     = 4000      // answers kept for conditional requests, across installations
	maxCachedBody = 256 << 10 // the largest answer kept
	// maxCacheBytes bounds the kept bodies. Small next to the server's
	// memory (512 MiB on Cloud Run), so the cache never pushes the heap to
	// the limit and makes the garbage collector run all the time.
	maxCacheBytes = 16 << 20
	maxBody       = 64 << 20 // the most of an answer read
	// The signed-in people's own pools (#4244): their keys and answers
	// never share the installations' caps above, so many people never push
	// an installation's counts or cached answers out.
	maxPersonKeys       = 500     // person keys with state kept (oldest dropped first)
	maxPersonCached     = 500     // person answers kept for conditional requests
	maxPersonCacheBytes = 2 << 20 // the most their kept bodies hold
	maxWrites           = SecondaryPerHour
	// One installation (or person) may hold at most this share of the
	// answers and bytes: past it, its own oldest answers go first, so a
	// big organization never pushes the others' answers out (#3508).
	maxCachedShare     = maxCached / 4
	maxCacheShareBytes = maxCacheBytes / 4
	maxPersonShare     = 50
	maxPersonShareByte = maxPersonCacheBytes / 4
)

// The code host's limits on new work (launch design, "From 1 agent to
// 1,000 or more", step 2; #719). GitHub's secondary limits on
// content-creating requests are about 80 a minute and 500 an hour; it sends
// no remaining count for them.
const (
	// SecondaryPerMinute and SecondaryPerHour are those secondary limits.
	SecondaryPerMinute = 80
	SecondaryPerHour   = 500
	// SecondaryAtOnce is GitHub's secondary limit on requests in flight at
	// once (REST and GraphQL together).
	SecondaryAtOnce = 100
	// WriteHoldShare is the share of a secondary limit, counted by this
	// server, at which new work waits.
	WriteHoldShare = 0.80
	// NewWorkReserve is the share of the hourly limit below which new work
	// waits for the reset.
	NewWorkReserve = 0.10
	// maxAtOnce is how many requests the client keeps in flight at once
	// per installation: WriteHoldShare of SecondaryAtOnce. A further call
	// waits for one to end, and new work waits while calls do (#573).
	maxAtOnce = int(WriteHoldShare * SecondaryAtOnce)
	// fullHold is how long new work waits after calls last had to wait for
	// a free place.
	fullHold = time.Minute
)

// keyState is what the client knows about one installation.
type keyState struct {
	until     time.Time // a limit is in force until then (zero: none)
	secondary bool
	limit     int // the latest X-RateLimit-Limit; 0 when not seen
	remaining int // the latest X-RateLimit-Remaining; -1 when not seen
	reset     time.Time
	seenAt    time.Time
	hour      time.Time      // the hour calls are counted for
	calls     map[string]int // calls this hour, by caller
	notModded int            // answers served from the cache this hour
	// endpoints is this hour's calls GitHub counted (not 304s), by
	// endpoint (endpointOf), at most maxEndpoints kinds: which reads to
	// make less often or replace with events (#3121). This copy's only.
	endpoints map[string]int
	cachedBy  map[string]int // the same, by caller (nil: none yet)
	// unsaved: the counts changed since they were last saved (only when a
	// CallStore is in use; callcount.go). ended: the hour before's final
	// counts, until they are saved (nil: none waiting).
	unsaved bool
	ended   *HourCalls
	// The current rate-limit window (GitHub's, from X-RateLimit-Reset),
	// to tell this server's calls from everyone else's on the installation:
	// winCounted is this server's answers GitHub counts (not 304s), winMin
	// the fewest calls left it reported.
	winReset   time.Time
	winCounted int
	winMin     int
	// writes is when this server sent each write (content-creating
	// request) in the last hour, oldest first, at most maxWrites: GitHub
	// sends no remaining count for its secondary limits, so Mergepace
	// counts its own writes against them (#719).
	writes []time.Time
	// inFlight holds one place per request in flight with this
	// installation, at most maxAtOnce (made on first use); fullAt is when
	// a call last found every place taken and had to wait.
	inFlight chan struct{}
	fullAt   time.Time
	// shares counts the window's calls by repository, so one can't use up
	// what the others need (reposhare.go).
	shares repoShares
}

// elsewhere is how many calls in the current window GitHub counted that
// this server didn't make: other clients of the installation (another
// server or process with the App's key), or this server before a restart.
// Called with s.mu held.
func (e *keyState) elsewhere() (used, other int) {
	if e.winReset.IsZero() || e.limit <= 0 || e.winMin < 0 {
		return 0, 0
	}
	used = e.limit - e.winMin
	return used, max(0, used-e.winCounted)
}

// cached is one answer kept for a conditional request.
type cached struct {
	etag string
	body []byte
}

// state is the client's per-installation memory. The zero value is ready.
type state struct {
	mu     sync.Mutex
	keys   map[string]*keyState
	cache  map[string]cached // by key + "\n" + path
	order  []string          // cache keys, oldest first (eviction)
	cbytes int
	// gcount and gbytes count the cached answers and bytes per key
	// (installation or person), for each key's share.
	gcount map[string]int
	gbytes map[string]int
	// The person keys and their answers (isPersonKey), apart from the
	// installations': keys and cache keys oldest first, and the bytes.
	pkeys  []string
	porder []string
	pbytes int
	// saver keeps the call counts across server copies and restarts
	// (callcount.go); nil: this copy's counts only.
	saver *CallCounts
	// answers keeps the cache in the database too (etagstore.go); nil:
	// memory only.
	answers *StoredAnswers
	// clients is the shared client each key's calls go through
	// (redirect.go), at most maxClients.
	clients map[string]*integration.Client
	// onOut is told when an hourly limit runs out (limitout.go); nil: no
	// one.
	onOut func(LimitOut)
}

// keyFor is the installation a request path uses: with a GitHub App,
// repository paths use their owner's installation; everything else (and
// every call with a plain token) shares one key.
func (c *Client) keyFor(path string) (key, scope string) {
	if c.RepoToken == nil {
		return "token", "token"
	}
	rest, ok := strings.CutPrefix(path, "/repos/")
	if !ok {
		return "app", "installation"
	}
	owner, _, _ := strings.Cut(rest, "/")
	if o, err := url.PathUnescape(owner); err == nil {
		owner = o
	}
	return "installation:" + strings.ToLower(owner), "installation"
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) log() *slog.Logger {
	if c.Log != nil {
		return c.Log
	}
	return slog.Default()
}

// entry returns key's state, making it. Called with s.mu held.
func (s *state) entry(key string, now time.Time) *keyState {
	if s.keys == nil {
		s.keys = map[string]*keyState{}
	}
	if isPersonKey(key) {
		if s.keys[key] == nil && len(s.pkeys) >= maxPersonKeys {
			// Their own pool: drop the oldest person key, never an
			// installation's.
			delete(s.keys, s.pkeys[0])
			s.pkeys = s.pkeys[1:]
		}
	} else if len(s.keys)-len(s.pkeys) >= maxKeys && s.keys[key] == nil {
		// Full: forget first the installations that hold nothing back, so
		// a used-up limit, a low budget or the writes counted against a
		// secondary limit are never forgotten to make room; then those with
		// no limit in force, so a used-up limit is never asked again.
		for k, e := range s.keys {
			if !isPersonKey(k) && !e.holding(now) {
				delete(s.keys, k)
			}
		}
		if len(s.keys)-len(s.pkeys) >= maxKeys {
			for k, e := range s.keys {
				if !isPersonKey(k) && !now.Before(e.until) {
					delete(s.keys, k)
				}
			}
		}
		if len(s.keys)-len(s.pkeys) >= maxKeys {
			for k := range s.keys {
				if !isPersonKey(k) {
					delete(s.keys, k)
				}
			}
		}
	}
	e := s.keys[key]
	if e == nil {
		e = &keyState{remaining: -1, calls: map[string]int{}, winMin: -1}
		s.keys[key] = e
		if isPersonKey(key) {
			s.pkeys = append(s.pkeys, key)
		}
	}
	return e
}

// holding reports whether e holds anything back at now: a limit in force,
// a budget below the background reserve before its reset, or writes in
// the last hour (counted against the secondary limits). Called with s.mu
// held.
func (e *keyState) holding(now time.Time) bool {
	if now.Before(e.until) {
		return true
	}
	if now.Before(e.reset) && integration.Reserved(integration.Background, e.remaining, e.limit) {
		return true
	}
	if len(e.inFlight) > 0 || now.Before(e.fullAt.Add(fullHold)) {
		return true
	}
	return len(e.writes) > 0 && e.writes[len(e.writes)-1].After(now.Add(-time.Hour))
}

// acquire takes one of path's installation's places for a request in
// flight (maxAtOnce at most, against GitHub's secondary limit on requests
// at once), waiting for one to free up when all are taken, until ctx ends.
// Call release once the answer is read. The place belongs to the
// installation's state at the time, so release is right even if that
// state is forgotten meanwhile. A call that gives up waiting is never
// sent, so the count before made for it is taken back.
//
// The cap is per entry, not per installation: when an entry is forgotten
// while calls still hold or wait for places on its channel, the next
// lookup (also the one under the second lock, which notes when every place
// was taken) makes a fresh entry with a new channel, and for a moment the
// calls on the old channel and those on the new one aren't capped
// together, so up to twice maxAtOnce may be in flight. An entry with
// places taken holds (see holding), so entry forgets it only when maxKeys
// installations all hold something back at that moment. Known, and rare;
// it was so before #1461 too.
func (c *Client) acquire(ctx context.Context, path string) (release func(), err error) {
	key, _ := c.keyFor(path)
	return c.acquireKey(ctx, key)
}

func (c *Client) acquireKey(ctx context.Context, key string) (release func(), err error) {
	c.st.mu.Lock()
	e := c.st.entry(key, c.now())
	if e.inFlight == nil {
		e.inFlight = make(chan struct{}, maxAtOnce)
	}
	places := e.inFlight
	c.st.mu.Unlock()
	release = func() { <-places }
	select {
	case places <- struct{}{}:
		return release, nil
	default:
	}
	c.st.mu.Lock()
	// Looked up again: the entry may have been forgotten since, and the
	// hold must reach the one NewWorkHeldUntil reads. The clock is read
	// under the lock, as noteWrite does.
	now := c.now()
	c.st.entry(key, now).fullAt = now
	c.st.mu.Unlock()
	select {
	case places <- struct{}{}:
		return release, nil
	case <-ctx.Done():
		c.uncount(ctx, key)
		return nil, ctx.Err()
	}
}

// unsent takes back the count before made for a call on path that fails
// before it is sent: its request can't be made, or it gets no token (also
// one cancelled while waiting for the App's JWT).
func (c *Client) unsent(ctx context.Context, path string) {
	key, _ := c.keyFor(path)
	c.uncount(ctx, key)
}

// uncount takes back the count before made for a call that was never
// sent, if it is still this hour's.
func (c *Client) uncount(ctx context.Context, key string) {
	hour := c.now().UTC().Truncate(time.Hour)
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	e := c.st.keys[key]
	if e == nil || !e.hour.Equal(hour) {
		return
	}
	caller := callerOf(ctx)
	if n := e.calls[caller]; n > 1 {
		e.calls[caller] = n - 1
	} else if n == 1 {
		delete(e.calls, caller)
	}
	e.unsaved = true
}

// before is called before a request on path: it fails at once while the
// installation's limit is in force, or its rest is kept for the other
// repositories (beforeRepo), and otherwise counts the call. It also logs
// the end of a limit and the past hour's counts.
func (c *Client) before(ctx context.Context, path string) error {
	key, scope := c.keyFor(path)
	if err := c.beforeRepo(path, key, scope); err != nil {
		return err
	}
	return c.beforeKey(ctx, key, scope)
}

func (c *Client) beforeKey(ctx context.Context, key, scope string) error {
	now := c.now()
	c.st.mu.Lock()
	e := c.st.entry(key, now)
	if !e.until.IsZero() {
		if now.Before(e.until) {
			err := &RateLimitError{Scope: scope, Key: displayKey(key), Until: e.until, Secondary: e.secondary, now: now}
			c.st.mu.Unlock()
			return err
		}
		e.until, e.secondary = time.Time{}, false
		c.st.mu.Unlock()
		c.log().Info("github: rate limit ended", "installation", displayKey(key), "caller", callerOf(ctx))
		c.st.mu.Lock()
		e = c.st.entry(key, now)
	}
	summary := c.rollHour(e, key, now)
	var reserved error
	if now.Before(e.reset) && integration.Reserved(integration.PriorityOf(ctx), e.remaining, e.limit) {
		reserved = &BudgetError{Scope: scope, Key: displayKey(key), Remaining: e.remaining, Limit: e.limit, Until: e.reset, now: now}
	} else {
		e.calls[callerOf(ctx)]++
		e.unsaved = true
	}
	c.st.mu.Unlock()
	if summary != nil {
		c.log().Info("github: calls last hour", summary...)
	}
	return reserved
}

// beforePerson is beforeKey for a person's read: their limit and budget
// (kept under lkey, one for every owner) fail it at once, and otherwise
// the call is counted under key (the owner's and the login).
func (c *Client) beforePerson(ctx context.Context, key, lkey string) error {
	now := c.now()
	c.st.mu.Lock()
	e := c.st.entry(lkey, now)
	var err error
	if now.Before(e.until) {
		err = &RateLimitError{Scope: "person", Key: displayKey(lkey), Until: e.until, Secondary: e.secondary, now: now}
	} else if now.Before(e.reset) && integration.Reserved(integration.PriorityOf(ctx), e.remaining, e.limit) {
		err = &BudgetError{Scope: "person", Key: displayKey(lkey), Remaining: e.remaining, Limit: e.limit, Until: e.reset, now: now}
	}
	c.st.mu.Unlock()
	if err != nil {
		return err
	}
	// Counted only; their limit is never kept under the counting key.
	return c.beforeKey(ctx, key, "person")
}

// afterPerson is afterKey for a person's read: GitHub's numbers and any
// limit go to the person's limit key, a 304 is counted under key.
func (c *Client) afterPerson(ctx context.Context, key, lkey string, resp *http.Response, body []byte) error {
	if resp.StatusCode == http.StatusNotModified {
		now := c.now()
		c.st.mu.Lock()
		if e := c.st.entry(key, now); e.hour.Equal(now.UTC().Truncate(time.Hour)) {
			if e.cachedBy == nil {
				e.cachedBy = map[string]int{}
			}
			e.cachedBy[callerOf(ctx)]++
			e.notModded++
			e.unsaved = true
		}
		c.st.mu.Unlock()
	}
	return c.afterKey(ctx, lkey, "person", resp, body)
}

// rollHour starts a new hour's counts when now is in a later hour than
// e's, and returns the ended hour's summary fields (nil when there is
// none to log). Called with s.mu held.
func (c *Client) rollHour(e *keyState, key string, now time.Time) []any {
	hour := now.UTC().Truncate(time.Hour)
	if e.hour.Equal(hour) {
		return nil
	}
	var summary []any
	if !e.hour.IsZero() && len(e.calls) > 0 {
		summary = e.summaryAttrs(key, now)
	}
	if c.st.saver != nil && !e.hour.IsZero() && e.unsaved {
		// The hour's last counts are saved by the next save.
		e.ended, e.unsaved = e.snapshot(key), false
	}
	e.hour, e.calls, e.notModded, e.cachedBy, e.endpoints = hour, map[string]int{}, 0, nil, nil
	return summary
}

// countKept counts an answer served from the cache with no request at all
// (a finished attempt's jobs) as a cache hit of its caller in the hour's
// numbers, like a 304: the caller's calls include it.
func (c *Client) countKept(ctx context.Context, path string) {
	key, _ := c.keyFor(path)
	now := c.now()
	c.st.mu.Lock()
	e := c.st.entry(key, now)
	summary := c.rollHour(e, key, now)
	e.calls[callerOf(ctx)]++
	if e.cachedBy == nil {
		e.cachedBy = map[string]int{}
	}
	e.cachedBy[callerOf(ctx)]++
	e.notModded++
	e.unsaved = true
	c.st.mu.Unlock()
	if summary != nil {
		c.log().Info("github: calls last hour", summary...)
	}
}

// BudgetError is a call not made because the installation's budget is
// nearly used up and the rest is kept for more urgent calls (#573: below a
// fifth left, background reads wait; below 5%, everything but merge
// checks). It is an integration.Limit, until the hour resets.
type BudgetError struct {
	Scope, Key       string
	Remaining, Limit int
	Until            time.Time
	// Share is true when this repository alone used more than half of the
	// limit, and the rest is kept for the installation's other repositories
	// (reposhare.go).
	Share bool
	now   time.Time
}

func (e *BudgetError) Error() string { return e.LimitText(e.now) }

// LimitedUntil is when the budget resets.
func (e *BudgetError) LimitedUntil() time.Time { return e.Until }

// LimitText is "GitHub's API limit for this installation is nearly used
// up (412 of 5000 left until 13:00 UTC, in 8 min); …".
func (e *BudgetError) LimitText(now time.Time) string {
	if e.Share {
		return integration.ShareSentence("GitHub", e.Scope, e.Remaining, e.Limit, e.Until, now)
	}
	return integration.BudgetSentence("GitHub", e.Scope, "merge checks", e.Remaining, e.Limit, e.Until, now)
}

// summaryAttrs is the hourly log line's fields. Called with s.mu held.
func (e *keyState) summaryAttrs(key string, now time.Time) []any {
	total := 0
	names := make([]string, 0, len(e.calls))
	for n, k := range e.calls {
		total += k
		names = append(names, n)
	}
	sort.Strings(names)
	var by []string
	for _, n := range names {
		by = append(by, n+"="+strconv.Itoa(e.calls[n]))
	}
	out := []any{"installation", displayKey(key), "hour", e.hour.Format("15:04 UTC"), "calls", total, "from_cache", e.notModded, "by_caller", strings.Join(by, " ")}
	if len(e.cachedBy) > 0 {
		// Answers from the cache per caller: a caller's calls include them.
		cn := make([]string, 0, len(e.cachedBy))
		for n := range e.cachedBy {
			cn = append(cn, n)
		}
		sort.Strings(cn)
		var cby []string
		for _, n := range cn {
			cby = append(cby, n+"="+strconv.Itoa(e.cachedBy[n]))
		}
		out = append(out, "from_cache_by_caller", strings.Join(cby, " "))
	}
	if e.remaining >= 0 {
		out = append(out, "limit", e.limit, "remaining", e.remaining)
	}
	if used, other := e.elsewhere(); used > 0 && now.Before(e.winReset) { // only while GitHub's window is open
		// GitHub's own count for its current window, and the part of it this
		// server didn't make (#573 step 8).
		out = append(out, "window_used", used, "elsewhere", other)
	}
	return out
}

// after reads an answer's rate-limit numbers and, when it is a rate-limit
// refusal, returns the *RateLimitError and remembers the limit so no
// further call is made until the reset.
func (c *Client) after(ctx context.Context, path string, resp *http.Response, body []byte) error {
	key, scope := c.keyFor(path)
	if resp.StatusCode != http.StatusNotModified {
		c.countEndpoint(key, path, resp)
	}
	err := c.afterKey(ctx, key, scope, resp, body)
	c.afterRepo(path, key, resp)
	return err
}

// maxEndpoints bounds the kinds of endpoint counted per installation and
// hour; the rest count as "other".
const maxEndpoints = 100

// countEndpoint counts a call GitHub counted against its endpoint, for
// this hour (HourUse.Endpoints).
func (c *Client) countEndpoint(key, path string, resp *http.Response) {
	method := http.MethodGet
	if resp.Request != nil && resp.Request.Method != "" {
		method = resp.Request.Method
	}
	name := method + " " + endpointOf(path)
	now := c.now()
	hour := now.UTC().Truncate(time.Hour)
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	e := c.st.entry(key, now)
	if !e.hour.Equal(hour) {
		return // counted with the next hour's first call
	}
	if e.endpoints == nil {
		e.endpoints = map[string]int{}
	}
	if _, ok := e.endpoints[name]; !ok && len(e.endpoints) >= maxEndpoints {
		name = "other"
	}
	e.endpoints[name]++
}

// endpointOf is path without its query, its repository ("/repos/o/r" is
// left out) and its numbers and commit SHAs (each "*"): "pulls/*/files".
func endpointOf(path string) string {
	path, _, _ = strings.Cut(path, "?")
	if rest, ok := strings.CutPrefix(path, "/repos/"); ok {
		parts := strings.SplitN(rest, "/", 3)
		path = ""
		if len(parts) == 3 {
			path = parts[2]
		}
	} else {
		path = strings.TrimPrefix(path, "/")
	}
	parts := strings.Split(path, "/")
	for i, p := range parts {
		if _, err := strconv.ParseInt(p, 10, 64); err == nil || isSHA(p) {
			parts[i] = "*"
		}
	}
	if path == "" {
		return "(repository)"
	}
	return strings.Join(parts, "/")
}

// isSHA reports whether s looks like a commit SHA (40 or 64 hex digits).
func isSHA(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

func (c *Client) afterKey(ctx context.Context, key, scope string, resp *http.Response, body []byte) error {
	now := c.now()
	until, limited := integration.LimitReset(resp.StatusCode, resp.Header, body, now)
	secondary := limited && strings.Contains(strings.ToLower(string(body)), "secondary rate limit")
	c.st.mu.Lock()
	e := c.st.entry(key, now)
	if resp.StatusCode == http.StatusNotModified && e.hour.Equal(now.UTC().Truncate(time.Hour)) {
		// A 304 is an answer from the cache: GitHub doesn't count it, so
		// count it for its caller too (its call was counted before).
		if e.cachedBy == nil {
			e.cachedBy = map[string]int{}
		}
		e.cachedBy[callerOf(ctx)]++
		e.notModded++
		e.unsaved = true
	}
	if n, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Remaining")); err == nil {
		e.remaining, e.seenAt = n, now
		if l, err := strconv.Atoi(resp.Header.Get("X-RateLimit-Limit")); err == nil {
			e.limit = l
		}
		if r, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			reset := time.Unix(r, 0)
			if reset.After(e.winReset) { // a new window; a late answer from an older one changes nothing
				e.winReset, e.winCounted, e.winMin = reset, 0, n
			}
			if reset.Equal(e.winReset) { // an answer from the current window
				e.reset = reset
				if resp.StatusCode != http.StatusNotModified { // a 304 isn't counted by GitHub
					e.winCounted++
					e.unsaved = true
				}
				e.winMin = min(e.winMin, n) // answers can arrive out of order
			}
		}
	}
	if !limited {
		c.st.mu.Unlock()
		return nil
	}
	started := e.until.IsZero() || !now.Before(e.until)
	if until.After(e.until) {
		e.until, e.secondary = until, secondary
	}
	until = e.until
	var out LimitOut
	hook := c.st.onOut
	tell := started && !secondary && !isPersonKey(key) // a person's own limit is theirs, not the server's
	if tell {
		out = e.limitOut(key, now)
	}
	c.st.mu.Unlock()
	if tell {
		sendLimitOut(hook, out)
	}
	if started {
		c.log().Warn("github: rate limit started", "installation", displayKey(key), "caller", callerOf(ctx),
			"status", resp.StatusCode, "secondary", secondary, "until", until.UTC().Format(time.RFC3339))
	}
	return &RateLimitError{Scope: scope, Key: displayKey(key), Until: until, Secondary: secondary, Sent: true, now: now}
}

// The calls internal/ghapp makes share this state (#590). Calls with an
// installation token use the installation's own key, the same one the
// client's repository calls use, so one limit and one budget cover both.
// Calls made with the App's JWT (listing installations, looking one up,
// minting tokens) have a key of their own, because GitHub gives them a
// separate budget.
const appJWTKey = "app-jwt"

// InstallationGate is called before a call made with an installation
// token for owner's installation (the account's login). It fails at once
// with a *RateLimitError or *BudgetError while the installation's limit or
// reserve says so; otherwise it counts the call (caller "app") and takes a
// place in flight, shared with the client's own calls to the installation
// (maxAtOnce at most), waiting for one until ctx ends. Call release once
// the answer is read, whether or not the request succeeded.
func (c *Client) InstallationGate(ctx context.Context, owner string) (release func(), err error) {
	return c.gate(appCaller(ctx), "installation:"+strings.ToLower(owner), "installation")
}

// InstallationDone reads the answer to a call InstallationGate allowed:
// the rate-limit numbers and, for a rate-limit refusal, the
// *RateLimitError (the limit is remembered).
func (c *Client) InstallationDone(ctx context.Context, owner string, resp *http.Response, body []byte) error {
	return c.afterKey(appCaller(ctx), "installation:"+strings.ToLower(owner), "installation", resp, body)
}

// AppGate is InstallationGate for a call made with the App's JWT.
func (c *Client) AppGate(ctx context.Context) (release func(), err error) {
	return c.gate(appCaller(ctx), appJWTKey, "app")
}

// AppDone is InstallationDone for a call made with the App's JWT.
func (c *Client) AppDone(ctx context.Context, resp *http.Response, body []byte) error {
	return c.afterKey(appCaller(ctx), appJWTKey, "app", resp, body)
}

// gate is beforeKey then acquireKey.
func (c *Client) gate(ctx context.Context, key, scope string) (release func(), err error) {
	if err := c.beforeKey(ctx, key, scope); err != nil {
		return nil, err
	}
	return c.acquireKey(ctx, key)
}

func appCaller(ctx context.Context) context.Context { return integration.WithCaller(ctx, "app") }

// displayKey is the installation's account, or "token"/"app"/"app-jwt".
func displayKey(key string) string {
	return strings.TrimPrefix(key, "installation:")
}

// cachedFor returns the cached ETag and answer for path under its
// installation; etag is empty when none is kept. Both are read at once, so
// a 304 can always be answered even if the entry is dropped meanwhile. On
// a memory miss the stored answers are read (with an AnswerStore), and one
// found is kept in memory.
func (c *Client) cachedFor(ctx context.Context, path string) (etag string, body []byte) {
	key, _ := c.keyFor(path)
	c.st.mu.Lock()
	e := c.st.cache[key+"\n"+path]
	answers := c.st.answers
	c.st.mu.Unlock()
	if e.etag != "" || answers == nil {
		return e.etag, e.body
	}
	etag, body = answers.load(ctx, key, path)
	if etag != "" {
		_, evicted := c.keepMem(key, path, etag, body)
		answers.forget(evicted)
	}
	return etag, body
}

// servedFromCache notes the use of an answer served from the cache (a 304)
// for the stored answers; afterKey counts it.
func (c *Client) servedFromCache(path string) {
	key, _ := c.keyFor(path)
	now := c.now()
	c.st.mu.Lock()
	c.st.entry(key, now)
	answers := c.st.answers
	c.st.mu.Unlock()
	if answers != nil {
		answers.touch(key, path, now)
	}
}

// keep caches an answer with an ETag, within the bounds, dropping the
// oldest first, and queues it for the stored answers.
func (c *Client) keep(path, etag string, body []byte) {
	if etag == "" || len(body) > maxCachedBody {
		return
	}
	if finishedJobs(path, body) {
		etag = finishedMark + etag
	}
	key, _ := c.keyFor(path)
	answers, evicted := c.keepMem(key, path, etag, body)
	if answers != nil {
		answers.forget(evicted)
		answers.put(key, path, etag, body, c.now())
	}
}

// finishedMark starts the kept ETag of an answer that never changes: the
// jobs of a finished run attempt (#3695). It is kept in the ETag, in memory
// and in the stored row, so no column is needed; such an answer is served
// with no request, and its mark is never sent to GitHub.
const finishedMark = "mp-finished:"

// attemptJobsPath matches the path of one attempt's jobs.
var attemptJobsPath = regexp.MustCompile(`^/repos/[^/]+/[^/]+/actions/runs/[0-9]+/attempts/[0-9]+/jobs(\?|$)`)

// finishedJobs says whether body, GitHub's answer for path, is the jobs of
// one run attempt that has finished: every job completed and all of them
// on the page. A rerun is a new attempt with a path of its own, so a
// finished attempt's answer never changes. The latest-attempt path
// (without /attempts/<n>) is never final: a rerun changes it.
func finishedJobs(path string, body []byte) bool {
	if !attemptJobsPath.MatchString(path) {
		return false
	}
	var page struct {
		TotalCount int `json:"total_count"`
		Jobs       []struct {
			Status string `json:"status"`
		} `json:"jobs"`
	}
	if json.Unmarshal(body, &page) != nil || len(page.Jobs) == 0 || page.TotalCount > len(page.Jobs) {
		return false
	}
	for _, j := range page.Jobs {
		if j.Status != "completed" {
			return false
		}
	}
	return true
}

// keepMem caches an answer in memory, within the bounds, dropping the
// oldest first, and returns the stored answers (nil without them) and the
// keys it dropped, for StoredAnswers.forget.
func (c *Client) keepMem(key, path, etag string, body []byte) (answers *StoredAnswers, evicted []string) {
	if etag == "" || len(body) > maxCachedBody {
		return nil, nil
	}
	ck := key + "\n" + path
	person := isPersonKey(key)
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	if c.st.cache == nil {
		c.st.cache = map[string]cached{}
		c.st.gcount = map[string]int{}
		c.st.gbytes = map[string]int{}
	}
	// A person's answers have their own list and caps (#4244).
	order, bytes, maxN, maxB := &c.st.order, &c.st.cbytes, maxCached, maxCacheBytes
	shareN, shareB := maxCachedShare, maxCacheShareBytes
	if person {
		order, bytes, maxN, maxB = &c.st.porder, &c.st.pbytes, maxPersonCached, maxPersonCacheBytes
		shareN, shareB = maxPersonShare, maxPersonShareByte
	}
	if old, ok := c.st.cache[ck]; ok {
		*bytes -= len(old.body)
		c.st.gbytes[key] -= len(old.body)
		c.st.cache[ck] = cached{etag: etag, body: body}
		*bytes += len(body)
		c.st.gbytes[key] += len(body)
	} else {
		// The key's own oldest go first when it is over its share; then,
		// when the pool is full, the biggest key's oldest.
		for c.st.gcount[key] > 0 && (c.st.gcount[key] >= shareN || c.st.gbytes[key]+len(body) > shareB) {
			evicted = append(evicted, c.st.evictOldest(person, key))
		}
		for len(*order) > 0 && (len(*order) >= maxN || *bytes+len(body) > maxB) {
			evicted = append(evicted, c.st.evictOldest(person, c.st.biggest(*order, key)))
		}
		c.st.cache[ck] = cached{etag: etag, body: body}
		*order = append(*order, ck)
		*bytes += len(body)
		c.st.gcount[key]++
		c.st.gbytes[key] += len(body)
	}
	// A replaced answer can be larger than the one it replaces.
	for len(*order) > 0 && *bytes > maxB {
		evicted = append(evicted, c.st.evictOldest(person, c.st.biggest(*order, "")))
	}
	return c.st.answers, evicted
}

// keyOfCache is the installation or person key of a cache key.
func keyOfCache(ck string) string {
	k, _, _ := strings.Cut(ck, "\n")
	return k
}

// biggest is the key in order (a pool's cache keys) holding the most bytes,
// or fallback when order is empty. Called with s.mu held.
func (s *state) biggest(order []string, fallback string) string {
	best, bestBytes := fallback, -1
	seen := map[string]bool{}
	for _, ck := range order {
		k := keyOfCache(ck)
		if seen[k] {
			continue
		}
		seen[k] = true
		if s.gbytes[k] > bestBytes {
			best, bestBytes = k, s.gbytes[k]
		}
	}
	return best
}

// evictOldest drops the oldest cached answer of key (a person's, or an
// installation's) and returns its cache key. Called with s.mu held.
func (s *state) evictOldest(person bool, key string) string {
	order, bytes := &s.order, &s.cbytes
	if person {
		order, bytes = &s.porder, &s.pbytes
	}
	i := 0
	for i < len(*order)-1 && keyOfCache((*order)[i]) != key {
		i++
	}
	oldest := (*order)[i]
	k := keyOfCache(oldest)
	*order = slices.Delete(*order, i, i+1)
	(*order)[:len(*order)+1][len(*order)] = "" // the backing array doesn't keep the key
	n := len(s.cache[oldest].body)
	*bytes -= n
	s.gbytes[k] -= n
	if s.gcount[k]--; s.gcount[k] <= 0 {
		delete(s.gcount, k)
		delete(s.gbytes, k)
	}
	delete(s.cache, oldest)
	return oldest
}

// noteWrite counts a write (a content-creating request) about to be sent
// on path, against the installation's secondary limits. The clock is read
// under the lock, so writes noted at once stay oldest first.
func (c *Client) noteWrite(path string) {
	key, _ := c.keyFor(path)
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	now := c.now()
	e := c.st.entry(key, now)
	e.pruneWrites(now)
	if len(e.writes) >= maxWrites {
		// Already over the hour's hold: the oldest no longer changes when
		// it ends by much, and the list stays bounded.
		e.writes = e.writes[1:]
	}
	e.writes = append(e.writes, now)
}

// pruneWrites drops the writes older than an hour. Called with s.mu held.
func (e *keyState) pruneWrites(now time.Time) {
	i := 0
	for i < len(e.writes) && !e.writes[i].After(now.Add(-time.Hour)) {
		i++
	}
	if i > 0 {
		e.writes = append(e.writes[:0:0], e.writes[i:]...)
	}
}

// writeHold is until when the writes (oldest first) in the window ending
// now stay at threshold or more; ok is false when they are under it now.
func writeHold(writes []time.Time, now time.Time, window time.Duration, threshold int) (until time.Time, ok bool) {
	if threshold <= 0 {
		return time.Time{}, false
	}
	first := len(writes)
	for i, t := range writes {
		if t.After(now.Add(-window)) {
			first = i
			break
		}
	}
	n := len(writes) - first
	if n < threshold {
		return time.Time{}, false
	}
	// The count drops under threshold once the (n-threshold+1)th oldest in
	// the window has left it.
	return writes[first+n-threshold].Add(window), true
}

// NewWorkHeldUntil says until when owner/name's installation should start
// no new work, because the code host's budget is low (launch design, "From
// 1 agent to 1,000 or more"): a limit is in force (a secondary-limit
// answer included), less than NewWorkReserve of the hourly limit is left,
// this server's writes reached WriteHoldShare of a secondary limit, or
// calls had to wait for a place in flight (maxAtOnce) in the last
// fullHold. held is false when none applies or nothing is known yet. It never calls
// GitHub.
func (c *Client) NewWorkHeldUntil(owner, name string) (until time.Time, held bool) {
	key, _ := c.keyFor(repoPath(owner, name))
	now := c.now()
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	e := c.st.keys[key]
	if e == nil {
		return time.Time{}, false
	}
	later := func(t time.Time) {
		if t.After(until) {
			until = t
		}
	}
	if now.Before(e.until) {
		later(e.until)
	}
	if now.Before(e.reset) && e.limit > 0 && e.remaining >= 0 && float64(e.remaining) < NewWorkReserve*float64(e.limit) {
		later(e.reset)
	}
	e.pruneWrites(now)
	if t, ok := writeHold(e.writes, now, time.Minute, int(WriteHoldShare*SecondaryPerMinute)); ok {
		later(t)
	}
	if t, ok := writeHold(e.writes, now, time.Hour, int(WriteHoldShare*SecondaryPerHour)); ok {
		later(t)
	}
	if !e.fullAt.IsZero() {
		later(e.fullAt.Add(fullHold))
	}
	return until, now.Before(until)
}

// Usage is what the client knows about one installation's GitHub budget.
type Usage struct {
	// Installation is the installation's account ("token" for a plain
	// token, "app" for the App's own calls).
	Installation string
	// Limit and Remaining are the latest numbers GitHub sent (Remaining is
	// -1 when none came yet); Reset is when the hour resets; Seen is when
	// they came.
	Limit, Remaining int
	Reset, Seen      time.Time
	// Calls is the calls made this hour, by caller; FromCache those
	// answered from the cache (a 304, not counted by GitHub).
	Calls     map[string]int
	FromCache int
	// CachedBy is FromCache by caller (each caller's calls include them).
	CachedBy map[string]int
	// LimitedUntil is when a used-up limit resets; zero when none is in
	// force.
	LimitedUntil time.Time
}

// Usage lists each installation's numbers, by name.
func (c *Client) Usage() []Usage {
	now := c.now()
	hour := now.UTC().Truncate(time.Hour)
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	out := make([]Usage, 0, len(c.st.keys))
	for k, e := range c.st.keys {
		u := Usage{Installation: displayKey(k), Limit: e.limit, Remaining: e.remaining, Reset: e.reset, Seen: e.seenAt, Calls: map[string]int{}, CachedBy: map[string]int{}}
		if e.hour.Equal(hour) {
			for n, v := range e.calls {
				u.Calls[n] = v
			}
			u.FromCache = e.notModded
			for n, v := range e.cachedBy {
				u.CachedBy[n] = v
			}
		}
		if now.Before(e.until) {
			u.LimitedUntil = e.until
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Installation < out[j].Installation })
	return out
}

// Limited returns the *RateLimitError for owner/name's installation while
// a used-up limit is in force, or a *BudgetError while its budget is below
// the background reserve (reports and stats wait), nil otherwise. It never
// calls GitHub.
func (c *Client) Limited(owner, name string) error {
	key, scope := c.keyFor(repoPath(owner, name))
	now := c.now()
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	e := c.st.keys[key]
	if e == nil {
		return nil
	}
	if now.Before(e.until) {
		return &RateLimitError{Scope: scope, Key: displayKey(key), Until: e.until, Secondary: e.secondary, now: now}
	}
	if err := e.shareHeld(repoOfPath(repoPath(owner, name)), key, scope, now); err != nil {
		return err
	}
	if now.Before(e.reset) && integration.Reserved(integration.Background, e.remaining, e.limit) {
		return &BudgetError{Scope: scope, Key: displayKey(key), Remaining: e.remaining, Limit: e.limit, Until: e.reset, now: now}
	}
	return nil
}

// APIUse is owner/name's installation's numbers this hour, without calling
// GitHub: calls Mergepace made, how many were answered from the cache,
// the latest limit and calls left GitHub sent (remaining is -1 when none
// came yet), and how many of GitHub's current window this server didn't
// make (elsewhere: another client of the installation, or this server
// before a restart). ok is false when no call was made with it yet.
func (c *Client) APIUse(owner, name string) (calls, fromCache, limit, remaining, elsewhere int, reset time.Time, ok bool) {
	key, _ := c.keyFor(repoPath(owner, name))
	hour := c.now().UTC().Truncate(time.Hour)
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	e := c.st.keys[key]
	if e == nil {
		return 0, 0, 0, -1, 0, time.Time{}, false
	}
	if c.now().Before(e.winReset) {
		_, elsewhere = e.elsewhere()
	}
	if e.hour.Equal(hour) {
		for _, n := range e.calls {
			calls += n
		}
		fromCache = e.notModded
	}
	return calls, fromCache, e.limit, e.remaining, elsewhere, e.reset, true
}

// saveClock is the timing the background savers (CallCounts, StoredAnswers)
// share, with the two hooks tests set.
type saveClock struct {
	// After waits d (tests: a fake clock); a real timer when nil.
	After func(d time.Duration) <-chan time.Time
	// Spread picks a wait in [0, n); random when nil.
	Spread func(n time.Duration) time.Duration
}

// spread is a wait in [0, n).
func (t *saveClock) spread(n time.Duration) time.Duration {
	if n <= 0 {
		return 0
	}
	if t.Spread != nil {
		return t.Spread(n)
	}
	return time.Duration(randv2.Int64N(int64(n)))
}

// sleep waits d and says true, or says false when ctx ends first.
func (t *saveClock) sleep(ctx context.Context, d time.Duration) bool {
	if t.After != nil {
		select {
		case <-ctx.Done():
			return false
		case <-t.After(d):
			return true
		}
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}
