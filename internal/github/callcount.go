package github

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
)

// Call counts across server copies and restarts (#3138).
//
// Each copy counts its calls per installation and caller in memory
// (limit.go). With a CallStore, CallCounts saves those counts, as absolute
// numbers under this copy's own ID (new at each start), about once a
// minute (spread, not on the minute), just after the hour's turn and when
// the copy stops, so a deploy loses at most about a minute of counts and a
// repeated save never counts twice. HourUse then sums every copy's counts
// for the hour. Without a CallStore the client counts this copy only, as
// before.

// HourCalls is one copy's (or, summed, every copy's) counts for one
// installation and UTC hour.
type HourCalls struct {
	// Installation is the installation's account ("token" for a plain
	// token, "app-jwt" for calls made with the App's JWT).
	Installation string
	// Hour is the UTC hour counted.
	Hour time.Time
	// Calls is the calls made, by caller; FromCache the answers served
	// from the cache (304s, which GitHub doesn't count).
	Calls     map[string]int
	FromCache int
	// CachedBy is FromCache by caller; its total can be less than FromCache
	// (answers no caller is named for).
	CachedBy map[string]int
	// WindowReset is when GitHub's rate-limit window the copy last saw
	// resets (zero when none was seen), and WindowCalls the copy's calls
	// GitHub counts in it.
	WindowReset time.Time
	WindowCalls int

	key string // the client's key for the installation (limit.go)
}

// CallStore keeps the copies' counts (store.DB, through cmd/mergepace).
type CallStore interface {
	// SaveCalls writes copy's counts, replacing what copy saved before
	// for the same installation, hour and caller.
	SaveCalls(ctx context.Context, copy string, counts []HourCalls, now time.Time) error
	// HourCalls sums installation's counts for hour over every copy but
	// except; WindowCalls is each copy's latest count in the window that
	// resets at windowReset.
	HourCalls(ctx context.Context, installation string, hour, windowReset time.Time, except string) (HourCalls, error)
}

// Defaults of CallCounts.
const (
	// callSaveEvery is about how often counts are saved; each wait is
	// spread by up to a quarter either way.
	callSaveEvery = time.Minute
	// callTurnSpread is the most a save after the hour's turn waits past
	// it, so the copies don't all save at once.
	callTurnSpread = 20 * time.Second
	// callReadWait caps the read of the hour's sums for a page.
	callReadWait = 2 * time.Second
	// PastHoursMax is the most past hours PastHours reads (a day).
	PastHoursMax = 24
	// pastReuse is how long a PastHours answer is reused: pages that poll
	// read the database once a minute at most, and past hours change only
	// by the last minute's save of the hour just ended.
	pastReuse = time.Minute
	// pastKept bounds the installations whose answer is kept.
	pastKept = 1000
)

// ErrNoCallStore is PastHours' error when no CallStore keeps the counts
// (no database): only this hour's counts, in memory, are known.
var ErrNoCallStore = errors.New("github: the call counts aren't kept (no database)")

// CallCounts saves a client's call counts to a CallStore. Make it with
// Client.KeepCalls, run Run until the server stops, then call Stop.
type CallCounts struct {
	client *Client
	store  CallStore
	copy   string
	// Every is about how often counts are saved; callSaveEvery when zero.
	Every     time.Duration
	saveClock // After and Spread, for tests

	mu sync.Mutex // one save at a time

	// past is PastHours' answers, by installation; when full the least
	// recently used goes first (#3508).
	past *listcache.LRU[string, pastRead]

	// redo is the people's counts (by owner and hour) a failed save left;
	// peopleSaved the most this copy summed for each, so a person key
	// dropped for room never lowers a saved count. Both under mu.
	redo        map[peopleHour]bool
	peopleSaved map[peopleHour]peopleSum
}

// A signed-in person's calls are saved by owner, never by person (#4244):
// as the "people:<owner>" installation, caller "people", so every server
// copy's add up in HourUse.People.
const (
	peopleInstallationPrefix = "people:"
	peopleCaller             = "people"
)

// peopleHour is one owner's people counts for one UTC hour.
type peopleHour struct {
	owner string
	hour  time.Time
}

type peopleSum struct{ calls, fromCache int }

// personOwner is the owner a person key counts calls on ("person:o/login").
func personOwner(key string) (string, bool) {
	rest, ok := strings.CutPrefix(key, personKeyPrefix)
	if !ok {
		return "", false
	}
	owner, _, ok := strings.Cut(rest, "/")
	return owner, ok
}

// peopleCalls sums the people's counts of each dirty owner and hour over
// every person key kept, as one HourCalls each. Called with c.st.mu and
// k.mu held.
func (k *CallCounts) peopleCalls(c *Client, dirty map[peopleHour]bool, now time.Time) []HourCalls {
	if len(dirty) == 0 {
		return nil
	}
	sums := make(map[peopleHour]peopleSum, len(dirty))
	for key, e := range c.st.keys {
		owner, ok := personOwner(key)
		if !ok {
			continue
		}
		add := func(h time.Time, calls map[string]int, fromCache int) {
			ph := peopleHour{owner, h}
			if !dirty[ph] {
				return
			}
			sum := sums[ph]
			for _, v := range calls {
				sum.calls += v
			}
			sum.fromCache += fromCache
			sums[ph] = sum
		}
		add(e.hour, e.calls, e.notModded)
		if e.ended != nil {
			add(e.ended.Hour, e.ended.Calls, e.ended.FromCache)
		}
	}
	if k.peopleSaved == nil {
		k.peopleSaved = map[peopleHour]peopleSum{}
	}
	for ph := range k.peopleSaved {
		if ph.hour.Before(now.UTC().Truncate(time.Hour).Add(-3 * time.Hour)) {
			delete(k.peopleSaved, ph)
		}
	}
	var out []HourCalls
	for ph := range dirty {
		sum := sums[ph]
		prev := k.peopleSaved[ph]
		sum.calls, sum.fromCache = max(sum.calls, prev.calls), max(sum.fromCache, prev.fromCache)
		k.peopleSaved[ph] = sum
		out = append(out, HourCalls{Installation: peopleInstallationPrefix + ph.owner, Hour: ph.hour, Calls: map[string]int{peopleCaller: sum.calls}, FromCache: sum.fromCache})
	}
	return out
}

// pastRead is one PastHours answer, reused for pastReuse.
type pastRead struct {
	at    time.Time // when it was read
	hour  time.Time // the UTC hour it was read in
	hours []HourCalls
}

// NewCopyID is a random ID for this server copy, new at each start, so a
// restarted copy never writes over the counts it saved before.
func NewCopyID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// KeepCalls saves the client's call counts to store under copy (NewCopyID
// when empty) from now on, and HourUse sums every copy's. Call it once,
// before the client is used.
func (c *Client) KeepCalls(store CallStore, copy string) *CallCounts {
	if copy == "" {
		copy = NewCopyID()
	}
	k := &CallCounts{client: c, store: store, copy: copy, past: listcache.NewLRU[string, pastRead](pastKept, pastKept, nil)}
	c.st.mu.Lock()
	c.st.saver = k
	c.st.mu.Unlock()
	return k
}

// Copy is this server copy's ID.
func (k *CallCounts) Copy() string { return k.copy }

// wait is how long Run waits from now before the next save: about Every,
// spread by up to a quarter either way, and never past a little after the
// hour's turn.
func (k *CallCounts) wait(now time.Time) time.Duration {
	every := k.Every
	if every <= 0 {
		every = callSaveEvery
	}
	d := every*3/4 + k.spread(every/2)
	turn := now.UTC().Truncate(time.Hour).Add(time.Hour).Sub(now) + time.Second + k.spread(callTurnSpread)
	return min(d, turn)
}

// Run saves the counts about every Every and just after each hour's turn,
// until ctx ends. A failed save is tried again at the next one.
func (k *CallCounts) Run(ctx context.Context) {
	for {
		d := k.wait(k.client.now())
		if !k.sleep(ctx, d) {
			return
		}
		if err := k.Save(ctx); err != nil && ctx.Err() == nil {
			k.client.log().Warn("github: couldn't save the call counts; will try again", "err", err)
		}
	}
}

// Save writes the counts that changed since the last save: each
// installation's current hour, and the hour before's last counts when the
// hour turned since. On failure they are saved again next time.
func (k *CallCounts) Save(ctx context.Context) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	c := k.client
	now := c.now()
	c.st.mu.Lock()
	var out []HourCalls
	dirty := k.redo // people's (owner, hour) counts to save again, from a failed save
	k.redo = nil
	if dirty == nil {
		dirty = map[peopleHour]bool{}
	}
	for key, e := range c.st.keys {
		if isPersonKey(key) {
			// A person's counts are saved apart, summed by owner (see
			// peopleCalls), never one row for a person.
			if owner, ok := personOwner(key); ok {
				if e.ended != nil {
					dirty[peopleHour{owner, e.ended.Hour}] = true
				}
				if e.unsaved && !e.hour.IsZero() {
					dirty[peopleHour{owner, e.hour}] = true
				}
			}
			continue
		}
		if e.ended != nil {
			out = append(out, *e.ended)
			e.ended = nil
		}
		if e.unsaved && !e.hour.IsZero() {
			out = append(out, *e.snapshot(key))
			e.unsaved = false
		}
	}
	out = append(out, k.peopleCalls(c, dirty, now)...)
	for key, e := range c.st.keys {
		if isPersonKey(key) {
			e.ended, e.unsaved = nil, false
		}
	}
	c.st.mu.Unlock()
	if len(out) == 0 {
		return nil
	}
	err := k.store.SaveCalls(ctx, k.copy, out, now)
	if err == nil {
		return nil
	}
	// Not saved: mark them again, unless newer counts took their place.
	c.st.mu.Lock()
	for i := range out {
		h := out[i]
		if owner, ok := strings.CutPrefix(h.Installation, peopleInstallationPrefix); ok {
			// Summed and saved again by the next save.
			if k.redo == nil {
				k.redo = map[peopleHour]bool{}
			}
			k.redo[peopleHour{owner, h.Hour}] = true
			continue
		}
		e := c.st.keys[h.key]
		if e == nil {
			continue
		}
		if e.hour.Equal(h.Hour) {
			e.unsaved = true
		} else if e.ended == nil && e.hour.After(h.Hour) && e.hour.Sub(h.Hour) <= time.Hour {
			e.ended = &h
		}
	}
	c.st.mu.Unlock()
	return err
}

// Stop saves the counts a last time and logs this hour's counts, as the
// hourly line does ("github: calls this hour (stopping)"). ctx bounds the
// save.
func (k *CallCounts) Stop(ctx context.Context) {
	if err := k.Save(ctx); err != nil {
		k.client.log().Warn("github: couldn't save the call counts at shutdown", "err", err)
	}
	k.client.LogStopping()
}

// LogStopping logs, for each installation with calls this hour, this
// copy's counts: "github: calls this hour (stopping)", with the hourly
// line's fields. Call it when the server stops.
func (c *Client) LogStopping() {
	now := c.now()
	hour := now.UTC().Truncate(time.Hour)
	c.st.mu.Lock()
	var lines [][]any
	keys := make([]string, 0, len(c.st.keys))
	for key := range c.st.keys {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		e := c.st.keys[key]
		if e.hour.Equal(hour) && (len(e.calls) > 0 || e.notModded > 0) {
			lines = append(lines, e.summaryAttrs(key, now))
		}
	}
	c.st.mu.Unlock()
	for _, l := range lines {
		c.log().Info("github: calls this hour (stopping)", l...)
	}
}

// snapshot is e's counts for its hour, to save. Called with s.mu held.
func (e *keyState) snapshot(key string) *HourCalls {
	calls := make(map[string]int, len(e.calls))
	for n, v := range e.calls {
		calls[n] = v
	}
	cachedBy := make(map[string]int, len(e.cachedBy))
	for n, v := range e.cachedBy {
		cachedBy[n] = v
	}
	return &HourCalls{key: key, Installation: displayKey(key), Hour: e.hour, Calls: calls, FromCache: e.notModded, CachedBy: cachedBy, WindowReset: e.winReset, WindowCalls: e.winCounted}
}

// HourUse is one installation's GitHub calls this hour.
type HourUse struct {
	// Calls is the calls Mergepace made this hour, by caller; FromCache
	// those answered from the cache (not counted by GitHub).
	Calls     map[string]int
	FromCache int
	// CachedBy is FromCache by caller (each caller's calls include them).
	CachedBy map[string]int
	// Limit and Remaining are the latest numbers GitHub sent (Remaining is
	// -1 when none came yet); Reset is when its window resets.
	Limit, Remaining int
	Reset            time.Time
	// Elsewhere is how many calls in GitHub's current window no copy of
	// Mergepace counted: another client of the installation (or, with
	// AllCopies false, another copy, or this one before a restart).
	Elsewhere int
	// Endpoints is this hour's calls GitHub counted (not 304s), by
	// endpoint ("GET pulls/*/files"): this server copy's only.
	Endpoints map[string]int
	// AllCopies is true when the counts are every server copy's, from the
	// CallStore; false when they are this copy's only (no CallStore, or it
	// didn't answer).
	AllCopies bool
	// People is this hour's calls to the installation's repositories made
	// with signed-in people's own tokens (AsPerson), PeopleFromCache those
	// answered from the cache: every copy's with a CallStore. They count against
	// each person's own limit, never in Calls or against Limit.
	People, PeopleFromCache int
}

// Used is how many of the limit's calls GitHub counted in its current
// window, from the numbers it sent (Limit less Remaining). ok is false
// when none came yet or the window has ended by now, so a stale count is
// never read as the current one.
func (u HourUse) Used(now time.Time) (used int, ok bool) {
	if u.Limit <= 0 || u.Remaining < 0 || u.Reset.IsZero() || !now.Before(u.Reset) {
		return 0, false
	}
	return max(0, u.Limit-u.Remaining), true
}

// LimitUse is owner/name's installation's limit as GitHub last sent it to
// this server copy (Limit, Remaining and Reset, as HourUse has them), from
// memory only: no counts, no database. ok is false when none came yet.
func (c *Client) LimitUse(owner, name string) (u HourUse, ok bool) {
	key, _ := c.keyFor(repoPath(owner, name))
	c.st.mu.Lock()
	defer c.st.mu.Unlock()
	e := c.st.keys[key]
	if e == nil {
		return HourUse{Remaining: -1}, false
	}
	return HourUse{Limit: e.limit, Remaining: e.remaining, Reset: e.reset}, true
}

// HourUse is owner/name's installation's calls this hour, summed over
// every server copy when a CallStore is kept (KeepCalls), this copy's
// otherwise. It never calls GitHub. ok is false when nothing is known.
func (c *Client) HourUse(ctx context.Context, owner, name string) (u HourUse, ok bool) {
	key, _ := c.keyFor(repoPath(owner, name))
	now := c.now()
	hour := now.UTC().Truncate(time.Hour)
	u = HourUse{Calls: map[string]int{}, CachedBy: map[string]int{}, Remaining: -1}
	c.st.mu.Lock()
	saver := c.st.saver
	var used, ownWindow int
	var winReset time.Time
	if e := c.st.keys[key]; e != nil {
		ok = true
		u.Limit, u.Remaining, u.Reset = e.limit, e.remaining, e.reset
		if e.hour.Equal(hour) {
			for n, v := range e.calls {
				u.Calls[n] = v
			}
			u.FromCache = e.notModded
			if len(e.endpoints) > 0 {
				u.Endpoints = make(map[string]int, len(e.endpoints))
				for n, v := range e.endpoints {
					u.Endpoints[n] = v
				}
			}
			for n, v := range e.cachedBy {
				u.CachedBy[n] = v
			}
		}
		if now.Before(e.winReset) {
			if used, _ = e.elsewhere(); used > 0 {
				winReset, ownWindow = e.winReset, e.winCounted
			}
		}
	}
	prefix := personKey(owner, "")
	for k, e := range c.st.keys {
		if !strings.HasPrefix(k, prefix) || !e.hour.Equal(hour) {
			continue
		}
		for _, v := range e.calls {
			u.People += v
		}
		u.PeopleFromCache += e.notModded
		if u.People > 0 {
			ok = true
		}
	}
	c.st.mu.Unlock()
	if saver != nil {
		rctx, cancel := context.WithTimeout(ctx, callReadWait)
		others, err := saver.store.HourCalls(rctx, displayKey(key), hour, winReset, saver.copy)
		cancel()
		if err != nil {
			c.log().Warn("github: couldn't read the other copies' call counts", "installation", displayKey(key), "err", err)
		} else {
			u.AllCopies = true
			for n, v := range others.Calls {
				u.Calls[n] += v
				ok = true
			}
			u.FromCache += others.FromCache
			for n, v := range others.CachedBy {
				u.CachedBy[n] += v
			}
			ownWindow += others.WindowCalls
		}
		// The people's calls on this owner's repositories, every copy's.
		rctx, cancel = context.WithTimeout(ctx, callReadWait)
		pe, err := saver.store.HourCalls(rctx, peopleInstallationPrefix+strings.ToLower(owner), hour, time.Time{}, saver.copy)
		cancel()
		if err != nil {
			c.log().Warn("github: couldn't read the other copies' people call counts", "owner", strings.ToLower(owner), "err", err)
		} else {
			for _, v := range pe.Calls {
				u.People += v
			}
			u.PeopleFromCache += pe.FromCache
			if u.People > 0 {
				ok = true
			}
		}
	}
	if used > 0 {
		u.Elsewhere = max(0, used-ownWindow)
	}
	return u, ok
}

// PastHours is owner/name's installation's calls in each of the n full UTC
// hours before this one (at most PastHoursMax), oldest first, summed over
// every server copy's saved counts (the hour just ended may lack about a
// minute of this copy's calls until its next save). Hours with no calls
// are left out; WindowReset and WindowCalls aren't filled. The error is
// ErrNoCallStore without a CallStore (KeepCalls), or the store's when it
// doesn't answer. It never calls GitHub, and an answer is reused for
// about a minute (within the same hour). Callers must not change the
// counts it returns.
func (c *Client) PastHours(ctx context.Context, owner, name string, n int) ([]HourCalls, error) {
	n = min(max(n, 0), PastHoursMax)
	key, _ := c.keyFor(repoPath(owner, name))
	inst := displayKey(key)
	now := c.now()
	hour := now.UTC().Truncate(time.Hour)
	c.st.mu.Lock()
	k := c.st.saver
	c.st.mu.Unlock()
	if k == nil {
		return nil, ErrNoCallStore
	}
	if p, ok := k.past.Get(inst); ok && p.hour.Equal(hour) && now.Sub(p.at) < pastReuse && now.Sub(p.at) >= 0 {
		return trimPast(p.hours, hour, n), nil
	}
	rctx, cancel := context.WithTimeout(ctx, callReadWait)
	defer cancel()
	var out []HourCalls
	for i := PastHoursMax; i >= 1; i-- {
		h := hour.Add(-time.Duration(i) * time.Hour)
		got, err := k.store.HourCalls(rctx, inst, h, time.Time{}, "")
		if err != nil {
			c.log().Warn("github: couldn't read the past hours' call counts", "installation", inst, "err", err)
			return nil, err
		}
		total := got.FromCache
		for _, v := range got.Calls {
			total += v
		}
		if total == 0 {
			continue
		}
		got.Installation, got.Hour = inst, h
		got.WindowReset, got.WindowCalls = time.Time{}, 0
		out = append(out, got)
	}
	k.past.Put(inst, pastRead{at: now, hour: hour, hours: out})
	return trimPast(out, hour, n), nil
}

// trimPast is the hours of past within the n hours before hour.
func trimPast(past []HourCalls, hour time.Time, n int) []HourCalls {
	from := hour.Add(-time.Duration(n) * time.Hour)
	for i, h := range past {
		if !h.Hour.Before(from) {
			return past[i:]
		}
	}
	return nil
}
