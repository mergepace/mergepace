package web

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/web/snap"
)

// Page snapshots (#6046, #6052): the cache itself is internal/web/snap.
// This file plugs Server into it (snapHost) and keeps the names the pages
// use, so each page's snapshot (homesnap.go, reportsnap.go, rulessnap.go,
// teamsnap.go, Today's in overview.go) describes itself as before.

// snapMaxRepos caps the repositories each page keeps in memory.
const snapMaxRepos = snap.MaxRepos

type (
	// snapCache is a page's data for each repository, in this copy's
	// memory.
	snapCache[T any] = snap.Cache[T]
	// snapSlot is one repository's data and its read in flight, if any.
	snapSlot[T any] = snap.Slot[T]
	// inflight counts the reads in flight.
	inflight = snap.Inflight
	// PageSnapStore keeps each repository's saved page data, per page.
	PageSnapStore = snap.Store
)

// MemoryPageSnaps is a PageSnapStore in memory, for server copies that
// share one without a database (the simulation, tests). It is a local type
// so Today's cards (overview.go) can add methods to it.
type MemoryPageSnaps struct{ snap.MemoryStore }

// Timeouts of the saved-data reads and saves (snap.SavedTimeout, snap.SaveTimeout).
const (
	snapSavedTimeout = snap.SavedTimeout
	snapSaveTimeout  = snap.SaveTimeout
)

// KeepPageSnaps keeps every page's data in st as well as in memory. Set it
// before the server answers.
func (s *Server) KeepPageSnaps(st PageSnapStore) {
	s.live.Store = st
	s.orgLast.snap.Store = st
	s.reportFacts.Store = st
	s.teamFacts.Store = st
	s.rulesSnapFacts.Store = st
}

// snapHost is Server as the cache's snap.Host.
type snapHost struct{ s *Server }

func (h snapHost) Now() time.Time             { return h.s.Now() }
func (h snapHost) Log() *slog.Logger          { return h.s.Log }
func (h snapHost) Listening(repo string) bool { return h.s.changes.has(repo) }
func (h snapHost) Notify(repo string)         { h.s.changes.notify(repo) }

// ByJob: requests mode, a scheduler, and repo in the saved settings the
// job lists.
func (h snapHost) ByJob(repo string) bool {
	s := h.s
	if !s.requestsMode() || s.Due == nil || s.Settings == nil {
		return false
	}
	_, ok := s.Settings.Get(repo)
	return ok
}

func (h snapHost) RegisterJob(name string, run func(ctx context.Context, repo string, now time.Time) (time.Time, error)) error {
	return h.s.Due.Register(duework.Job{Name: name, Repos: h.s.savedDeployRepos, Run: func(ctx context.Context, repo string, now time.Time) (time.Time, error) {
		next, err := run(ctx, repo, now)
		if name == liveJobName && err == nil {
			next = liveNextRead(h.s.Config, repo, next, now)
		}
		return next, err
	}})
}

func (h snapHost) WakeJob(ctx context.Context, name, repo string) error {
	return h.s.Due.Wake(ctx, name, repo)
}

func (h snapHost) AsPerson(ctx context.Context, r *http.Request, repo string) context.Context {
	return h.s.asPerson(ctx, r, repo)
}

// snapPage is one page whose data is kept per repository: the fields of
// snap.Page, read and kept on a Server.
type snapPage[T any] struct {
	page, job                        string
	fresh, maxAge, timeout, coalesce time.Duration
	cache                            func(s *Server) *snapCache[T]
	read                             func(s *Server, ctx context.Context, repo string) (d T, unreadable bool)
	keep                             func(d T) bool
	encode                           func(d T) ([]byte, error)
	decode                           func(data []byte) (T, error)
	// decodeOlder (snap.Page.DecodeOlder) is nil on a page that never shows
	// data saved by code with fewer fields.
	decodeOlder func(data []byte) (T, error)
}

// snapResult is a page's data as last read (snap.Result).
type snapResult[T any] struct {
	d          T
	unreadable bool
	age        time.Duration // how old the data is (entryFor)
	updating   bool          // a read is running behind it (entryFor)
	saved      bool          // it is the saved data, not this copy's read
	older      bool          // saved by code whose data had fewer fields (entryOlderFor)
}

func resultOf[T any](r snap.Result[T]) snapResult[T] {
	return snapResult[T]{d: r.D, unreadable: r.Unreadable, age: r.Age, updating: r.Updating, saved: r.Saved, older: r.Older}
}

// entryOf is resultOf for an answer that may be none.
func entryOf[T any](r snap.Result[T], ok bool) (snapResult[T], bool) { return resultOf(r), ok }

// on is p as the cache's page.
func (p *snapPage[T]) on() *snap.Page[snapHost, T] {
	return &snap.Page[snapHost, T]{
		Name: p.page, Job: p.job,
		Fresh: p.fresh, MaxAge: p.maxAge, Timeout: p.timeout, Coalesce: p.coalesce,
		Cache: func(h snapHost) *snap.Cache[T] { return p.cache(h.s) },
		Read: func(h snapHost, ctx context.Context, repo string) (T, bool) {
			return p.read(h.s, ctx, repo)
		},
		Keep: p.keep, Encode: p.encode, Decode: p.decode, DecodeOlder: p.decodeOlder,
	}
}

// peekFor is snap.Page.Peek.
func (p *snapPage[T]) peekFor(s *Server, r *http.Request, repo string) (res snapResult[T], has bool, age time.Duration, wait chan struct{}) {
	sr, has, age, wait := p.on().Peek(snapHost{s}, r, repo)
	return resultOf(sr), has, age, wait
}

// entryFor is snap.Page.Entry.
func (p *snapPage[T]) entryFor(s *Server, r *http.Request, repo string) (snapResult[T], bool) {
	return entryOf(p.on().Entry(snapHost{s}, r, repo))
}

// entryOlderFor is snap.Page.EntryOlder: for showing only.
func (p *snapPage[T]) entryOlderFor(s *Server, r *http.Request, repo string) (snapResult[T], bool) {
	return entryOf(p.on().EntryOlder(snapHost{s}, r, repo))
}

// waitFor is snap.Page.Wait.
func (p *snapPage[T]) waitFor(s *Server, ctx context.Context, r *http.Request, repo string) (snapResult[T], bool) {
	sr, ok := p.on().Wait(snapHost{s}, ctx, r, repo)
	return resultOf(sr), ok
}

// stale is snap.Page.Stale.
func (p *snapPage[T]) stale(s *Server, repo string) (held bool) {
	return p.on().Stale(snapHost{s}, repo)
}

// registerJob is snap.Page.RegisterJob.
func (p *snapPage[T]) registerJob(s *Server) { p.on().RegisterJob(snapHost{s}) }

// jobRun is snap.Page.JobRun.
func (p *snapPage[T]) jobRun(s *Server, ctx context.Context, repo string, now time.Time) (time.Time, error) {
	return p.on().JobRun(snapHost{s}, ctx, repo, now)
}

// save is snap.Page.Save.
func (p *snapPage[T]) save(s *Server, repo string, d T, unreadable bool, at time.Time) {
	p.on().Save(snapHost{s}, repo, d, unreadable, at)
}

// kept is snap.Page.Kept.
func (p *snapPage[T]) kept(s *Server, repo string) (T, bool) { return p.on().Kept(snapHost{s}, repo) }

// known is snap.Page.Known.
func (p *snapPage[T]) known(s *Server, repo string) bool { return p.on().Known(snapHost{s}, repo) }

// held is snap.Page.Held.
func (p *snapPage[T]) held(s *Server, repo string) (T, bool) { return p.on().Held(snapHost{s}, repo) }

// put is snap.Page.Put.
func (p *snapPage[T]) put(s *Server, repo string, d T) { p.on().Put(snapHost{s}, repo, d) }

// savedUpdated is the line over saved data a minute old or more: when it
// was read ("Updated 3 minutes ago"), and "· updating" while a read runs
// behind it. "" for this copy's own data (the page says when it is
// updating). Data saved by code with fewer fields always says it.
func savedUpdated[T any](res snapResult[T]) string {
	if !res.saved || res.age < time.Minute && !res.older {
		return ""
	}
	line := "Updated " + agoText(res.age)
	if res.updating {
		line += " · updating"
	}
	return line
}

// Reading Today's and Work's data again after an update: how far back
// "opened lately" goes, how many repositories one start reads, and how many
// at a time. Each is at most one read of the repository's cards (a few
// calls to the code host), at Background priority.
const (
	rewarmSince    = 24 * time.Hour
	rewarmMax      = 50
	rewarmParallel = 3
)

// RewarmPages reads again, in the background, the repositories opened in
// the last day whose saved Today data (which Work uses too) has another
// shape than this version's, so the first visit after an update finds it
// (snap.Page.Rewarm). Call it once the server has started. Saved data of
// the same shape costs no read. The App's name, which every page's header
// links with, is read here too (one call, kept for good), so the first visit
// doesn't wait for it (#939).
func RewarmPages(ctx context.Context, s *Server) {
	if s.App != nil {
		s.goBackground("the app's name", func() { s.App.Slug(ctx) })
	}
	s.goBackground("page data after an update", func() {
		n := todaySnap.on().Rewarm(ctx, snapHost{s}, snap.RewarmOptions{
			Since: s.Now().Add(-rewarmSince), Max: rewarmMax, Parallel: rewarmParallel,
			Want: func(repo string) bool {
				if s.Settings == nil {
					return true
				}
				_, ok := s.Settings.Get(repo)
				return ok
			},
			Held: s.gitHubHeld,
		})
		if n > 0 {
			s.Log.Info("page data: read again after an update", "repositories", n)
		}
	})
}

// snapGob encodes and decodes one page's saved data (snap.Gob).
type snapGob[T any] struct{ g snap.Gob[T] }

func newSnapGob[T any]() snapGob[T] { return snapGob[T]{snap.NewGob[T]()} }

func (g snapGob[T]) encode(d T) ([]byte, error) { return g.g.Encode(d) }

func (g snapGob[T]) decode(data []byte) (T, error) { return g.g.Decode(data) }
