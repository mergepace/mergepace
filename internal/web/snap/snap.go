// Package snap is the page snapshot cache (#6046, #6052): a page's data
// comes from a cache per repository, not from the page request. A request
// gets the last data at once, however old ("Updated 3 minutes ago ·
// updating"), and one background read at a time per repository brings it
// up to date. Each read is also saved in the database per repository and
// page, so a new server copy (every deploy) or another copy answers the
// first visit from it instead of reading the git host while the person
// waits.
//
// One Page describes a page (its name, how to read and encode its data);
// its Cache holds the repositories' data in this copy's memory. What the
// cache needs from the server (its clock, log, streams, due-work job and
// the viewer's token) comes through Host, so the package needs nothing
// from internal/web.
package snap

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/safe"
)

// MaxRepos caps the repositories each page keeps in memory (the least
// recently asked for go first), so memory stays bounded however many are
// open.
const MaxRepos = 256

const (
	// SavedTimeout bounds the database read of a repository's saved data:
	// past it the visit answers as with none saved.
	SavedTimeout = 2 * time.Second
	// SaveTimeout bounds the write of a read's data.
	SaveTimeout = 10 * time.Second
)

// Host is what the cache uses from the server.
type Host interface {
	// Now is the server's clock.
	Now() time.Time
	// Log is where the cache reports what went wrong.
	Log() *slog.Logger
	// Listening reports whether pages listen for repo's changes (open
	// streams); Notify tells them repo's data changed.
	Listening(repo string) bool
	Notify(repo string)
	// ByJob reports whether repo's reads that wait run as the page's
	// due-work job rather than on a timer.
	ByJob(repo string) bool
	// RegisterJob registers the due-work job name, which runs run per
	// repository; WakeJob asks it to run for repo.
	RegisterJob(name string, run func(ctx context.Context, repo string, now time.Time) (time.Time, error)) error
	WakeJob(ctx context.Context, name, repo string) error
	// AsPerson is ctx reading with the viewer of r's own token when they
	// are signed in and may open repo (#4243), else ctx unchanged.
	AsPerson(ctx context.Context, r *http.Request, repo string) context.Context
}

// Page is one page whose data is kept per repository; H is the server it
// runs on.
type Page[H Host, T any] struct {
	// Name names the page's saved rows ("today", "home", "team", "rules",
	// "report").
	Name string
	// Job names the page's due-work job (reads events start in requests
	// mode) and its saved rows.
	Job string
	// Fresh is how long read data is current: a request inside it starts
	// no read, unless an event marked it stale. MaxAge is how old data may
	// be before an action's answer (Wait) waits for a new read. Timeout
	// bounds one read. Coalesce is the least time between two reads events
	// start: a burst of events makes one read.
	Fresh, MaxAge, Timeout, Coalesce time.Duration
	// Cache is the page's memory on h.
	Cache func(h H) *Cache[T]
	// Read reads repo's data; unreadable: the repository can't be read.
	Read func(h H, ctx context.Context, repo string) (d T, unreadable bool)
	// Keep reports whether a read's data may be saved for other copies: a
	// failed read would replace good data with an error shown as current.
	Keep func(d T) bool
	// Encode and Decode turn the data into the saved bytes and back;
	// Decode refuses bytes saved by code whose data had another shape.
	Encode func(d T) ([]byte, error)
	Decode func(data []byte) (T, error)
	// DecodeOlder, when set, reads the bytes Decode refused with ErrShape
	// if the code that saved them only had fewer fields (Grown). Only
	// EntryOlder gives such data out.
	DecodeOlder func(data []byte) (T, error)
}

// Slot is one repository's data and its read in flight, if any.
type Slot[T any] struct {
	D          T
	Unreadable bool // the repository can't be read at all
	At         time.Time
	Has        bool          // D is a finished read
	Stale      bool          // an event changed something since the read began
	Used       time.Time     // when a request last asked
	Loading    chan struct{} // closed when the read in flight ends; nil when none
	Started    time.Time     // when the last read began
	Pending    bool          // a read is due at Started+Coalesce
	Woke       time.Time     // when the job was last woken for it (wakeLocked)
	Wake       bool          // the read in flight tells the streams when done
	Warming    bool          // an event is looking for saved data (warm)
	// Saved: D is the data saved in the database (loadSaved), read by this
	// or another copy at At, until this copy's own read replaces it.
	Saved bool
	// Older: D was saved by code whose data had fewer fields (DecodeOlder).
	// Only EntryOlder gives it out; to everyone else there is no data yet.
	Older bool
	// SavedLoad is closed when the read of the saved data ends; nil until
	// one starts. Each slot reads it once.
	SavedLoad chan struct{}
}

// Cache is a page's data for each repository, in this copy's memory. Its
// zero value is empty and keeps nothing in the database.
type Cache[T any] struct {
	Mu sync.Mutex
	M  map[string]*Slot[T]
	WG Inflight // reads in flight, for tests
	// After is time.AfterFunc when nil: it runs a read that waits for
	// Coalesce. Tests set it.
	After func(time.Duration, func())
	Reads int // reads started, for tests
	// jobOnce registers the page's due-work job (RegisterJob).
	jobOnce sync.Once
	// Store keeps each repository's data in the database, so a deploy or
	// another copy answers the first visit from it; nil keeps it in this
	// copy's memory only.
	Store Store
}

// Result is a page's data as last read.
type Result[T any] struct {
	D          T
	Unreadable bool
	Age        time.Duration // how old the data is (Entry)
	Updating   bool          // a read is running behind it (Entry)
	Saved      bool          // it is the saved data, not this copy's read
	Older      bool          // saved by code whose data had fewer fields (EntryOlder)
}

// Inflight counts the reads in flight. It is a sync.WaitGroup that may be
// added to while someone waits: a WaitGroup's Add from zero racing with
// Wait is a data race, and an event starts a read at any time.
type Inflight struct {
	mu   sync.Mutex
	n    int
	idle *sync.Cond
}

func (f *Inflight) Add(d int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.n += d
	if f.n <= 0 && f.idle != nil {
		f.idle.Broadcast()
	}
}

func (f *Inflight) Done() { f.Add(-1) }

// Running is how many reads are in flight now.
func (f *Inflight) Running() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.n
}

// Wait returns when no read is in flight.
func (f *Inflight) Wait() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for f.n > 0 {
		f.cond().Wait()
	}
}

// cond is the condition Wait sleeps on, made at first use. f.mu is held.
func (f *Inflight) cond() *sync.Cond {
	if f.idle == nil {
		f.idle = sync.NewCond(&f.mu)
	}
	return f.idle
}

// SlotLocked is repo's slot, made when there is none; the least recently
// asked for goes first when MaxRepos are kept. c.Mu is held.
func (c *Cache[T]) SlotLocked(repo string) *Slot[T] {
	key := strings.ToLower(repo)
	if c.M == nil {
		c.M = map[string]*Slot[T]{}
	}
	sl := c.M[key]
	if sl != nil {
		return sl
	}
	for len(c.M) >= MaxRepos {
		oldest := ""
		for k, o := range c.M {
			if o.Loading == nil && (oldest == "" || o.Used.Before(c.M[oldest].Used)) {
				oldest = k
			}
		}
		if oldest == "" {
			break
		}
		delete(c.M, oldest)
	}
	sl = &Slot[T]{}
	c.M[key] = sl
	return sl
}

// Peek starts a read of repo's data when the last is older than Fresh and
// none runs, and returns the last data (has: there is some), its age and
// the channel that closes when the read in flight ends. A read it starts
// is made with the viewer of r's own token when they are signed in and may
// open repo (Host.AsPerson; #4243), so the installation's limit stays for
// merges and starts; the token goes with that one read only and is never
// kept in the slot. Nil r, or nobody signed in, reads as the installation.
// Older data is not given out, but a read behind it starts.
func (p *Page[H, T]) Peek(h H, r *http.Request, repo string) (res Result[T], has bool, age time.Duration, wait chan struct{}) {
	res, has, age, wait = p.peek(h, r, repo)
	if res.Older {
		return Result[T]{}, false, 0, wait
	}
	return res, has, age, wait
}

// peek is Peek with older data given out too (Result.Older).
func (p *Page[H, T]) peek(h H, r *http.Request, repo string) (res Result[T], has bool, age time.Duration, wait chan struct{}) {
	base := context.Background()
	if r != nil {
		base = h.AsPerson(base, r, repo)
	}
	p.loadSaved(h, repo)
	if h.ByJob(repo) {
		p.RegisterJob(h)
	}
	c, now := p.Cache(h), h.Now()
	c.Mu.Lock()
	defer c.Mu.Unlock()
	sl := c.SlotLocked(repo)
	sl.Used = now
	p.expirePendingLocked(h, repo, sl)
	// A read an event scheduled (Pending) covers a visit while pages listen;
	// with none listening, a visit whose data is stale reads at once.
	if sl.Loading == nil && (!sl.Pending || sl.Stale && !h.Listening(repo)) && (!sl.Has || sl.Older || sl.Stale || now.Sub(sl.At) >= p.Fresh) {
		// A visit reads with the viewer's own token, inside the request.
		// Only the reads events start wait on the job.
		p.startLocked(h, base, repo, sl, sl.Stale)
	}
	if sl.Has {
		res, has, age = Result[T]{D: sl.D, Unreadable: sl.Unreadable, Saved: sl.Saved, Older: sl.Older}, true, max(now.Sub(sl.At), 0)
		if sl.Loading != nil && (age >= p.Fresh || sl.Older) {
			// Old data goes out with "· updating": tell the streams when
			// the read ends so the page swaps in the new data (#4692).
			sl.Wake = true
		}
	}
	return res, has, age, sl.Loading
}

// Entry is repo's data for a page's live part: the last read at once,
// however old, and never waits (#4692). When it is older than Fresh, one
// background read is already running (Peek starts it); Updating says so,
// and Age how old the data shown is. ok is false while there is none yet:
// the caller answers with a loading row.
func (p *Page[H, T]) Entry(h H, r *http.Request, repo string) (Result[T], bool) {
	res, has := p.EntryOlder(h, r, repo)
	if res.Older {
		return Result[T]{Updating: res.Updating}, false
	}
	return res, has
}

// EntryOlder is Entry, and also gives out data saved by code whose data had
// fewer fields (Result.Older), with a read always running behind it. The
// added fields are empty in it, so it is for showing only: what draws it
// says it is being updated, never that all is well, and offers no press.
func (p *Page[H, T]) EntryOlder(h H, r *http.Request, repo string) (Result[T], bool) {
	res, has, age, wait := p.peek(h, r, repo)
	res.Age, res.Updating = age, wait != nil
	return res, has
}

// Wait is the data for an action's answer: like Entry, but when there is
// none or it is older than MaxAge it waits (as long as ctx allows) for the
// read in flight, so what an action shows is checked when it runs. ok is
// false when there is none.
func (p *Page[H, T]) Wait(h H, ctx context.Context, r *http.Request, repo string) (Result[T], bool) {
	res, has, age, wait := p.Peek(h, r, repo)
	if !has || age >= p.MaxAge {
		if wait != nil {
			select {
			case <-wait:
			case <-ctx.Done():
			}
		}
		c := p.Cache(h)
		c.Mu.Lock()
		sl := c.M[strings.ToLower(repo)]
		if sl != nil && sl.Has && !sl.Older {
			res, has = Result[T]{D: sl.D, Unreadable: sl.Unreadable}, true
		}
		c.Mu.Unlock()
	}
	return res, has
}

// Stale marks repo's data as out of date. Data that someone looked at (in
// memory, or saved in the database, #4736) is read again in the background
// right away, at most one read per Coalesce, with nobody watching too, so
// the next visit shows current data instead of old data "· updating". A
// repository nobody ever looked at has no data and is not read. The
// streams are told when the read ends: held says so, and the caller
// doesn't tell them itself.
func (p *Page[H, T]) Stale(h H, repo string) (held bool) {
	listen := h.Listening(repo)
	c := p.Cache(h)
	c.Mu.Lock()
	sl := c.M[strings.ToLower(repo)]
	if sl == nil {
		// No slot: after a deploy the data may still be saved. Look once,
		// off the event's path; an empty answer leaves nothing behind.
		if c.Store != nil {
			sl = c.SlotLocked(repo)
			sl.Stale = true
			sl.Warming = true
			c.WG.Add(1)
			safe.Go("page saved data "+p.Name, func() { p.warm(h, repo, sl) })
		}
		c.Mu.Unlock()
		return false
	}
	sl.Stale = true
	if sl.Warming {
		c.Mu.Unlock()
		return false // warm starts the read when the saved data is in
	}
	if !listen && !sl.Has {
		c.Mu.Unlock()
		return false
	}
	wake := p.kickLocked(h, repo, sl)
	c.Mu.Unlock()
	p.wakeJob(h, repo, sl, wake)
	return true
}

// warm reads repo's saved data for an event that found no slot and, when
// there is some, reads it again (kickLocked). With none saved, nobody
// looked at the repository: the empty slot goes and nothing is read.
func (p *Page[H, T]) warm(h H, repo string, sl *Slot[T]) {
	c := p.Cache(h)
	defer c.WG.Done()
	loaded := false
	defer func() {
		if !loaded { // it panicked: a later event looks again
			c.Mu.Lock()
			sl.Warming = false
			c.Mu.Unlock()
		}
	}()
	p.loadSaved(h, repo)
	loaded = true
	c.Mu.Lock()
	sl.Warming = false
	if c.M[strings.ToLower(repo)] != sl {
		c.Mu.Unlock()
		return
	}
	if !sl.Has {
		if sl.Used.IsZero() && sl.Loading == nil && !sl.Pending {
			delete(c.M, strings.ToLower(repo))
		}
		c.Mu.Unlock()
		return
	}
	wake := sl.Stale && p.kickLocked(h, repo, sl)
	c.Mu.Unlock()
	p.wakeJob(h, repo, sl, wake)
}

// kickLocked starts a read of repo's stale data now, or schedules it for
// Coalesce after the last one began; a read in flight or one already due
// covers it. c.Mu is held. It returns true when repo's job has to be
// woken: the caller does that with wakeJob after releasing c.Mu, inside
// its own request, never in a goroutine that outlives it.
func (p *Page[H, T]) kickLocked(h H, repo string, sl *Slot[T]) (wake bool) {
	c := p.Cache(h)
	if sl.Loading != nil {
		sl.Wake = true // the streams hear when it ends; it reads again then
		return false
	}
	p.expirePendingLocked(h, repo, sl)
	if sl.Pending {
		return false
	}
	wait := sl.Started.Add(p.Coalesce).Sub(h.Now())
	if wait <= 0 {
		p.startLocked(h, context.Background(), repo, sl, true)
		return false
	}
	if h.ByJob(repo) {
		return p.wakeLocked(h, sl)
	}
	sl.Pending = true
	after := c.After
	if after == nil {
		after = func(d time.Duration, f func()) { time.AfterFunc(d, f) }
	}
	key := strings.ToLower(repo)
	after(wait, func() {
		c.Mu.Lock()
		sl.Pending = false
		wake := c.M[key] == sl && sl.Stale && p.kickLocked(h, repo, sl)
		c.Mu.Unlock()
		p.wakeJob(h, repo, sl, wake)
	})
	return false
}

// expirePendingLocked clears a wake flag of the job path that is older
// than Coalesce: the job may have run on another copy, which never clears
// this copy's flag, so the flag can't outlast that. c.Mu is held.
func (p *Page[H, T]) expirePendingLocked(h H, repo string, sl *Slot[T]) {
	if sl.Pending && sl.Loading == nil && h.ByJob(repo) && h.Now().Sub(sl.Woke) >= p.Coalesce {
		sl.Pending = false
	}
}

// wakeLocked marks that repo's job is to be asked for a read of its stale
// data (no timer), and reports whether the caller must ask now with
// wakeJob, after releasing c.Mu. The job waits out Coalesce itself
// (jobRun). A wake made less than Coalesce ago covers this one; the flag
// never outlasts that, so a job that ran on another copy can't leave this
// one silent. c.Mu is held.
func (p *Page[H, T]) wakeLocked(h H, sl *Slot[T]) bool {
	now := h.Now()
	if sl.Pending && now.Sub(sl.Woke) < p.Coalesce {
		return false
	}
	sl.Pending, sl.Woke = true, now
	return true
}

// wakeJob asks repo's job for the read wakeLocked marked (wake), on the
// caller's own request: in requests mode CPU is given only during one
// (#4895), so nothing is left running after the reply. c.Mu is not held.
func (p *Page[H, T]) wakeJob(h H, repo string, sl *Slot[T], wake bool) {
	if !wake {
		return
	}
	p.RegisterJob(h)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := h.WakeJob(ctx, p.Job, strings.ToLower(repo)); err != nil {
		h.Log().Warn("page data: couldn't ask for a read; the next event asks again", "page", p.Name, "repo", repo, "err", err)
		c := p.Cache(h)
		c.Mu.Lock()
		sl.Pending = false
		c.Mu.Unlock()
	}
}

// RegisterJob registers the page's job, once. Every copy registers it on
// its first visit or event for a repository that runs by the job, not only
// the copy that woke it, so any such copy can lease and run a repository's
// pair.
func (p *Page[H, T]) RegisterJob(h H) {
	p.Cache(h).jobOnce.Do(func() {
		err := h.RegisterJob(p.Job, func(ctx context.Context, repo string, now time.Time) (time.Time, error) {
			return p.JobRun(h, ctx, repo, now)
		})
		if err != nil {
			h.Log().Warn("page data: couldn't register its job", "page", p.Name, "err", err)
		}
	})
}

// JobRun is one run of the page's job for repo, on any copy: from this
// copy's slot, or, with none, from the saved data (read as stale: the wake
// came from an event). It reads once when Coalesce has passed since the
// last read began (else it says when to come back), and the result reaches
// every copy through the save. It returns zero: nothing is due until an
// event wakes it.
func (p *Page[H, T]) JobRun(h H, ctx context.Context, repo string, now time.Time) (time.Time, error) {
	c := p.Cache(h)
	p.loadSaved(h, repo)
	c.Mu.Lock()
	sl := c.SlotLocked(repo)
	sl.Pending = false
	if sl.Loading != nil {
		// A read runs; one that ends with stale data and listeners kicks
		// again itself.
		c.Mu.Unlock()
		return time.Time{}, nil
	}
	if !sl.Has && !sl.Stale {
		// Nothing saved and nothing asked for: nobody looked at it.
		c.Mu.Unlock()
		return time.Time{}, nil
	}
	last := sl.Started
	if last.IsZero() && sl.Has {
		last = sl.At // a copy that never read: the saved read's time
	}
	if wait := last.Add(p.Coalesce).Sub(now); wait > 0 {
		sl.Pending, sl.Woke = true, now
		c.Mu.Unlock()
		return now.Add(wait), nil
	}
	if ctx.Err() != nil {
		// The run already ended: start no read. The router's reads run
		// past their caller's cancel (shared flights), so one started now
		// would still call the code host. The data stays stale, so the
		// next wake reads it.
		c.Mu.Unlock()
		return time.Time{}, nil
	}
	p.startLocked(h, ctx, repo, sl, true)
	done := sl.Loading
	c.Mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
	}
	return time.Time{}, nil
}

// startLocked starts a background read of repo's data on base (whose token
// reads: see Peek); wake: the streams are told when it ends. c.Mu is held.
func (p *Page[H, T]) startLocked(h H, base context.Context, repo string, sl *Slot[T], wake bool) {
	c := p.Cache(h)
	done := make(chan struct{})
	sl.Loading = done
	sl.Stale = false
	sl.Started = h.Now()
	sl.Wake = wake
	c.Reads++
	c.WG.Add(1)
	safe.Go("page read "+p.Name, func() { p.runRead(h, base, repo, sl, done) })
}

// runRead reads repo's data in the background and stores it in sl. When
// an event came during the read, and pages listen, the next read is due
// (kickLocked); the streams hear of the new data.
func (p *Page[H, T]) runRead(h H, base context.Context, repo string, sl *Slot[T], done chan struct{}) {
	c := p.Cache(h)
	defer c.WG.Done()
	ctx, cancel := context.WithTimeout(integration.WithCaller(base, "page"), p.Timeout)
	defer cancel()
	ended := false
	defer func() {
		if ended {
			return
		}
		// The read panicked (safe.Go logs it): the last data stays, out of
		// date, whoever waits is let go, and the next visit reads again.
		c.Mu.Lock()
		sl.Loading, sl.Wake, sl.Stale = nil, false, true
		c.Mu.Unlock()
		close(done)
	}()
	d, unreadable := p.Read(h, ctx, repo)
	listen := h.Listening(repo)
	at := h.Now()
	ended = true
	c.Mu.Lock()
	sl.D, sl.Unreadable, sl.At, sl.Has, sl.Saved, sl.Older = d, unreadable, at, true, false, false
	sl.Loading = nil
	wake := sl.Wake
	sl.Wake = false
	wakeJob := sl.Stale && listen && c.M[strings.ToLower(repo)] == sl && p.kickLocked(h, repo, sl)
	c.Mu.Unlock()
	p.wakeJob(h, repo, sl, wakeJob)
	close(done)
	if wake {
		h.Notify(repo)
	}
	p.Save(h, repo, d, unreadable, at)
}

// loadSaved fills repo's empty slot with the saved data, once per slot:
// the first request reads it from the database, and those that come
// meanwhile wait for that read (at most SavedTimeout). Data that can't be
// read or decoded is skipped (logged): the visit answers as with none
// saved, and the read in the background brings new data.
func (p *Page[H, T]) loadSaved(h H, repo string) {
	c := p.Cache(h)
	if c.Store == nil {
		return
	}
	c.Mu.Lock()
	sl := c.SlotLocked(repo)
	if sl.Has {
		c.Mu.Unlock()
		return
	}
	if wait := sl.SavedLoad; wait != nil {
		c.Mu.Unlock()
		t := time.NewTimer(SavedTimeout)
		defer t.Stop()
		select {
		case <-wait:
		case <-t.C:
		}
		return
	}
	done := make(chan struct{})
	sl.SavedLoad = done
	c.Mu.Unlock()
	defer close(done)

	ctx, cancel := context.WithTimeout(context.Background(), SavedTimeout)
	defer cancel()
	data, at, found, err := c.Store.PageSnap(ctx, repo, p.Name)
	if err != nil {
		h.Log().Warn("page data: reading the saved data", "page", p.Name, "repo", repo, "err", err)
		return
	}
	if !found || at.IsZero() {
		return
	}
	d, err := p.Decode(data)
	older := false
	if errors.Is(err, ErrShape) && p.DecodeOlder != nil {
		d, err = p.DecodeOlder(data)
		older = err == nil
	}
	if err != nil {
		h.Log().Info("page data: skipping the saved data", "page", p.Name, "repo", repo, "err", err)
		return
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if !sl.Has {
		sl.D, sl.At, sl.Has, sl.Saved, sl.Older = d, at, true, true, older
	}
}

// Save keeps a read's data in the database for the next copy. Only a read
// that went through is kept (unreadable, or one Keep refuses, is not).
func (p *Page[H, T]) Save(h H, repo string, d T, unreadable bool, at time.Time) {
	st := p.Cache(h).Store
	if st == nil || unreadable || !p.Keep(d) {
		return
	}
	data, err := p.Encode(d)
	if err != nil {
		h.Log().Warn("page data: encoding", "page", p.Name, "repo", repo, "err", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), SaveTimeout)
	defer cancel()
	if err := st.SavePageSnap(ctx, repo, p.Name, data, at); err != nil {
		h.Log().Warn("page data: saving", "page", p.Name, "repo", repo, "err", err)
	}
}

// Kept is repo's data as last read, however old, for work nobody waits on:
// it never starts a read, not even of the saved copy.
func (p *Page[H, T]) Kept(h H, repo string) (d T, ok bool) {
	c := p.Cache(h)
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if sl := c.M[strings.ToLower(repo)]; sl != nil && sl.Has && !sl.Older && !sl.Unreadable {
		return sl.D, true
	}
	return d, false
}

// Known reports whether repo has data to show (a finished read in memory,
// or saved in the database), without starting a read: a page that builds
// its own data when there is none asks this first.
func (p *Page[H, T]) Known(h H, repo string) bool {
	p.loadSaved(h, repo)
	c := p.Cache(h)
	c.Mu.Lock()
	defer c.Mu.Unlock()
	sl := c.M[strings.ToLower(repo)]
	return sl != nil && sl.Has && !sl.Older
}

// Held is repo's data in memory or saved, without starting a read and
// without counting as a visit. Saved data is loaded only while the cache has
// room to spare, so counting over many repositories never pushes out the
// ones people have open.
func (p *Page[H, T]) Held(h H, repo string) (d T, ok bool) {
	c := p.Cache(h)
	c.Mu.Lock()
	sl := c.M[strings.ToLower(repo)]
	load := (sl == nil || !sl.Has) && (sl != nil || len(c.M) < MaxRepos/2)
	c.Mu.Unlock()
	if load {
		p.loadSaved(h, repo)
	}
	c.Mu.Lock()
	defer c.Mu.Unlock()
	if sl = c.M[strings.ToLower(repo)]; sl == nil || !sl.Has || sl.Older || sl.Unreadable {
		return d, false
	}
	return sl.D, true
}

// Put keeps data the page itself just built as repo's data, read now, and
// saves it for the other copies, so the page's own build and the snapshot
// are one read, not two.
func (p *Page[H, T]) Put(h H, repo string, d T) {
	c := p.Cache(h)
	at := h.Now()
	c.Mu.Lock()
	sl := c.SlotLocked(repo)
	sl.Used = at
	if sl.Loading == nil {
		sl.D, sl.Unreadable, sl.At, sl.Has, sl.Saved, sl.Older = d, false, at, true, false, false
	}
	c.Mu.Unlock()
	p.Save(h, repo, d, false, at)
}
