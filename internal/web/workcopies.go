package web

// Waiting workers on several server copies (#921; docs/design/launch,
// "Heavy load", "Several copies (later)"). Each copy keeps its own waits
// in memory (workhub.go) and also writes them to the database when they
// begin and end (CopyWaits.JoinWait, EndWait), so:
//   - the limits count over every copy: one open wait per worker key, and
//     perRepoSlots slots per repository (waitersMax stays per copy);
//   - a copy deciding a start knows a worker waits on another copy
//     (WaitsFor, read at most every remoteFor per repository, role and
//     tier).
//
// The deciding copy records the start as offered (as with one copy), gives
// it to one of its own waits if it can, and otherwise says so to every
// copy: NOTIFY work_offer with the repository's ID (CopyWaits.NotifyOffer).
// Each copy keeps one LISTEN connection (cmd/mergepace, store.ListenOffers):
// on a notification it reads the offered starts of that repository, if one
// of its workers waits for it, and offers them to its waits; the database
// lets only one copy answer each start (AnswerStart). After any
// (re)connection it reads the offered starts of every repository it has
// waits for, in case it missed one. Without LISTEN (turned off) it reads
// them every pollEvery instead.
//
// Each copy says it is alive at each sweep (SeeCopy, every sweepEvery);
// the other copies count its waits only while it was seen within
// store.CopySeenWithin, so a copy that died without warning (out of
// memory, a lost machine) never makes its workers' keys look copied when
// they wait again on another copy.
//
// On shutdown (StopWaits) a copy answers its waits 503 and removes its
// rows, so its workers wait again on another copy at once. A start
// answered to a wait on a copy that died is taken back by any copy's sweep
// after ackWithin, offered again and notified.

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/store"
)

// CopyWaits keeps every server copy's waits in the database and passes
// offers between copies (store.DB, internal/store/workerstarts.go).
type CopyWaits interface {
	SeeCopy(ctx context.Context, copy string, now time.Time) error
	JoinWait(ctx context.Context, w store.Wait, perRepo int, now time.Time) (elsewhere bool, full store.Full, err error)
	EndWait(ctx context.Context, copy, nonce string, joined, until time.Time, slots int) error
	DropCopyWaits(ctx context.Context, copy string) error
	WaitsFor(ctx context.Context, copy, repo, role, tier string, paused []string, now time.Time) (bool, error)
	ExpireWaits(ctx context.Context, before time.Time) (int64, error)
	NotifyOffer(ctx context.Context, repo, launcherID string) error
}

const (
	// pollEvery is how often a copy that doesn't LISTEN reads the offered
	// starts of the repositories its workers wait for.
	pollEvery = 2 * time.Second
	// remoteFor is how long a copy reuses what WaitsFor said.
	remoteFor = 2 * time.Second
	// copyCallWithin is the time limit of each database call made for a
	// wait, so a slow database never holds a wait up for long.
	copyCallWithin = 2 * time.Second
	// scanRepos is the most repositories one read of offered starts asks
	// for.
	scanRepos = 500
	// waitRowSlack is how long a wait's row outlives the wait's length,
	// so a copy that stops without saying so leaves no row for long.
	waitRowSlack = 10 * time.Second
	// warnEvery is the least time between two log lines about the database
	// failing for waits.
	warnEvery = time.Minute
)

// copyShare is this copy's link to the others (h.mu guards the maps and
// flags).
type copyShare struct {
	db     CopyWaits
	id     string // this copy, a random ID made at each start
	listen bool
	kick   chan struct{} // buffered 1: something is due
	due    map[string]bool
	all    bool                               // read every waited-for repository
	ids    *listcache.LRU[string, struct{}]   // repository ID + "\x00" + lower-case name (IDs are unique per git host only), from the waits and worker launchers; grouped by owner
	linked bool                               // the listener is connected (else the offered starts are read every pollEvery)
	remote *listcache.LRU[string, remoteSeen] // "repo|role|tier", grouped by the repository's owner
	seen   time.Time                          // when SeeCopy last succeeded
	seeing bool                               // a SeeCopy for a wait is running (one at a time)
	warned time.Time                          // when a database failure was last logged (warnOften)
}

type remoteSeen struct {
	at time.Time
	ok bool
}

// ShareWaits makes this copy one of several (#921): its waits are written
// to db, starts it can't give to its own waits are notified to the
// others, and it reads the offered starts others notify (OfferNotified,
// OffersListening), or, when listen is false, every pollEvery. Call it
// once, before serving.
func (s *Server) ShareWaits(db CopyWaits, listen bool) {
	h := &s.hub
	h.mu.Lock()
	h.init()
	if h.share != nil {
		h.mu.Unlock()
		return
	}
	sh := &copyShare{db: db, id: newCopyID(), listen: listen, kick: make(chan struct{}, 1),
		due: map[string]bool{}, ids: newIDCache(), remote: newRemoteCache()}
	h.share = sh
	stop := h.stop
	h.mu.Unlock()
	if s.requestsMode() && s.Due != nil {
		// No scan loop, ticker or LISTEN: the copy-reads job reads the
		// offered starts at the start of each tick and request (#4904).
		s.registerCopyJobs()
		return
	}
	go s.scanLoop(sh, stop)
}

func newCopyID() string {
	b := make([]byte, 8)
	rand.Read(b)
	return "c-" + hex.EncodeToString(b)
}

// shared is this copy's link to the others, or nil with one copy.
func (h *workHub) shared() *copyShare {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.share
}

// OfferNotified is a work_offer notification: payload is a repository's
// ID (or its lower-case name). If a worker here waits for it, its offered
// starts are read and offered to the waits here.
func (s *Server) OfferNotified(payload string) {
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	sh := h.share
	if sh == nil {
		return
	}
	repos := sh.reposFor(payload)
	if len(repos) == 0 {
		repos = []string{strings.ToLower(payload)}
	}
	for _, repo := range repos { // every repository this ID may name, on any host
		if _, waited := h.perRepo[repo]; waited {
			sh.due[repo] = true
			sh.poke()
		}
	}
}

// OffersListening says the listener is (again) connected: the offered
// starts of every repository waited for here are read, in case a
// notification was missed meanwhile.
func (s *Server) OffersListening() {
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.share != nil {
		h.share.linked = true
		h.share.all = true
		h.share.poke()
	}
}

// OffersLost says the listener is not connected (it failed, or its address
// is not valid): until it is again, the offered starts are read every
// pollEvery, as without LISTEN.
func (s *Server) OffersLost() {
	h := &s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.share != nil {
		h.share.linked = false
	}
}

func (sh *copyShare) poke() {
	select {
	case sh.kick <- struct{}{}:
	default:
	}
}

// noteIDs keeps which repository each of w's key's repository IDs names,
// for the notifications (h.mu held).
func (h *workHub) noteIDs(w *waiter) {
	sh := h.share
	if sh == nil {
		return
	}
	for i, repo := range w.key.Repos {
		if i < len(w.key.RepoIDs) {
			h.noteID(w.key.RepoIDs[i], repo)
		}
	}
}

// noteID keeps that the repository ID id names repo (h.mu held).
func (h *workHub) noteID(id, repo string) {
	sh := h.share
	if sh == nil || id == "" || id == launcher.RepoIDGone {
		return // "-" marks a repository whose name was lost: no ID to send
	}
	key := id + "\x00" + strings.ToLower(repo)
	if _, ok := sh.ids.Get(key); ok {
		return
	}
	if len(sh.reposFor(id)) < 8 { // a few hosts sharing one ID is the most there is; more is junk
		sh.ids.Put(key, struct{}{}) // full: the busiest organization gives up its oldest
	}
}

// newRemoteCache makes the remote-wait cache, grouped by the owner of the
// repository its keys start with.
func newRemoteCache() *listcache.LRU[string, remoteSeen] {
	return listcache.NewLRU[string, remoteSeen](ackedMax, ackedMax, ownerOf)
}

// newIDCache makes the repository ID cache: keys are "id\x00repo", grouped
// by the repository's owner, so one organization never evicts another's.
func newIDCache() *listcache.LRU[string, struct{}] {
	return listcache.NewLRU[string, struct{}](waitersMax, waitersMax, func(k string) string {
		_, repo, _ := strings.Cut(k, "\x00")
		return ownerOf(repo)
	})
}

// reposFor returns the lower-case names kept for the repository ID id
// (h.mu held). It doesn't count as a use.
func (sh *copyShare) reposFor(id string) []string {
	var out []string
	prefix := id + "\x00"
	sh.ids.DeleteFunc(func(k string) bool {
		if r, ok := strings.CutPrefix(k, prefix); ok {
			out = append(out, r)
		}
		return false
	})
	return out
}

// scanLoop reads the offered starts of the repositories that are due
// until stop closes: those notified, every waited-for one after the
// listener (re)connects, or, without LISTEN, every pollEvery.
func (s *Server) scanLoop(sh *copyShare, stop chan struct{}) {
	var tick <-chan time.Time
	t := time.NewTicker(pollEvery)
	defer t.Stop()
	tick = t.C
	h := &s.hub
	for {
		select {
		case <-stop:
			return
		case <-sh.kick:
		case <-tick:
			h.mu.Lock()
			if sh.listen && sh.linked {
				h.mu.Unlock()
				continue // notifications arrive
			}
			sh.all = true
			h.mu.Unlock()
		}
		if s.DatabaseReady != nil && !s.DatabaseReady() {
			continue // the sweep reads them once it is
		}
		h.mu.Lock()
		var repos []string
		if sh.all {
			for repo := range h.perRepo {
				repos = append(repos, repo)
			}
		} else {
			for repo := range sh.due {
				if _, ok := h.perRepo[repo]; ok {
					repos = append(repos, repo)
				}
			}
		}
		sh.all, sh.due = false, map[string]bool{}
		h.mu.Unlock()
		sort.Strings(repos)
		s.scanOffered(context.Background(), repos)
	}
}

// scanWaited reads the offered starts of every repository a worker waits
// for here, in requests mode (the copy-reads job), where no notification
// or ticker says which are due.
func (s *Server) scanWaited(ctx context.Context) {
	h := &s.hub
	h.mu.Lock()
	sh := h.share
	if sh == nil {
		h.mu.Unlock()
		return
	}
	repos := make([]string, 0, len(h.perRepo))
	for repo := range h.perRepo {
		repos = append(repos, repo)
	}
	sh.all, sh.due = false, map[string]bool{}
	h.mu.Unlock()
	if len(repos) == 0 || s.DatabaseReady != nil && !s.DatabaseReady() {
		return
	}
	sort.Strings(repos)
	s.scanOffered(ctx, repos)
}

// scanOffered reads the offered starts of repos (lower case), scanRepos
// at a time, and offers them to the waits here.
func (s *Server) scanOffered(ctx context.Context, repos []string) {
	ws := s.workerStarts()
	if ws == nil {
		return
	}
	for len(repos) > 0 {
		n := min(scanRepos, len(repos))
		ctx, cancel := context.WithTimeout(ctx, sweepEvery)
		offered, err := ws.OfferedStarts(ctx, repos[:n])
		if err != nil {
			cancel()
			if !errors.Is(err, ErrNoDatabase) {
				s.Log.Warn("reading the starts offered on another server copy", "err", err)
			}
			return
		}
		for _, st := range offered {
			s.offerStart(ctx, ws, st)
		}
		cancel()
		repos = repos[n:]
	}
}

// waitsElsewhere reports whether a worker serving repo, role and tier
// waits on another copy (what the database said at most remoteFor ago).
// false with one copy, or when the database can't say.
func (s *Server) waitsElsewhere(ctx context.Context, repo, role, tier string, paused []string) bool {
	h := &s.hub
	key := strings.ToLower(repo) + "|" + role + "|" + tier + "|" + strings.Join(paused, ",")
	now := s.Now()
	h.mu.Lock()
	sh := h.share
	if sh == nil {
		h.mu.Unlock()
		return false
	}
	if seen, ok := sh.remote.Get(key); ok && now.Sub(seen.at) < remoteFor && !seen.at.After(now) {
		h.mu.Unlock()
		return seen.ok
	}
	h.mu.Unlock()
	ctx, cancel := context.WithTimeout(ctx, copyCallWithin)
	defer cancel()
	ok, err := sh.db.WaitsFor(ctx, sh.id, repo, role, tier, paused, now)
	if err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.warnOften("reading the workers waiting on other server copies", err)
		}
		return false
	}
	h.mu.Lock()
	sh.remote.Put(key, remoteSeen{at: now, ok: ok})
	h.mu.Unlock()
	return ok
}

// notifyOffer tells the other copies that st is offered and none of the
// waits here took it.
func (s *Server) notifyOffer(ctx context.Context, repo, launcherID string) {
	sh := s.hub.shared()
	if sh == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyCallWithin)
	defer cancel()
	if err := sh.db.NotifyOffer(ctx, repo, launcherID); err != nil && !errors.Is(err, ErrNoDatabase) {
		// The other copies' sweeps still offer it, later.
		s.warnOften("telling the other server copies about a start", err)
	}
}

// seeCopy says this copy is alive (at each sweep, and before a wait when
// the last time is older than a sweep), so the other copies count its
// waits.
func (s *Server) seeCopy(ctx context.Context, now time.Time) {
	sh := s.hub.shared()
	if sh == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, copyCallWithin)
	defer cancel()
	if err := sh.db.SeeCopy(ctx, sh.id, now); err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.warnOften("saying this server copy is alive", err)
		}
		return
	}
	s.hub.mu.Lock()
	if now.After(sh.seen) {
		sh.seen = now
	}
	s.hub.mu.Unlock()
}

// joinWait records a wait in the database for the limits over every copy.
// It says whether the key waits on another copy, or which repository or
// organization (lower case) is full, and whether the wait was recorded (then endWait
// must follow). Without the database it records nothing and refuses
// nothing: this copy's limits still hold.
func (s *Server) joinWait(ctx context.Context, w *waiter, now time.Time) (elsewhere bool, full store.Full, joined time.Time) {
	sh := s.hub.shared()
	if sh == nil {
		return false, store.Full{}, time.Time{}
	}
	tiers := make([]string, 0, len(w.tiers))
	for t := range w.tiers {
		tiers = append(tiers, t)
	}
	repos := make([]string, 0, len(w.repos))
	for r := range w.repos {
		repos = append(repos, r)
	}
	sort.Strings(tiers)
	sort.Strings(repos)
	h := &s.hub
	h.mu.Lock()
	stale := now.Sub(sh.seen) >= sweepEvery && !sh.seeing
	if stale {
		sh.seeing = true // one row, one call: the other waits go on
	}
	h.mu.Unlock()
	if stale {
		// Not seen lately (just started, or the sweep is late): the other
		// copies would not count this wait.
		func() {
			defer func() { // a panic in seeCopy must not leave seeing set
				h.mu.Lock()
				sh.seeing = false
				h.mu.Unlock()
			}()
			s.seeCopy(ctx, now)
		}()
	}
	until := now.Add(s.waitLength() + waitRowSlack).Truncate(time.Microsecond) // the wait's ID: the database keeps microseconds
	cctx, cancel := context.WithTimeout(ctx, copyCallWithin)
	defer cancel()
	elsewhere, full, err := sh.db.JoinWait(cctx, store.Wait{Copy: sh.id, Nonce: w.key.Nonce, Role: w.key.Role, Tiers: tiers, Repos: repos,
		Slots: w.n(), Ready: w.ready(), Until: until}, h.tightestRepoSlots(repos), now)
	if err != nil {
		if !errors.Is(err, ErrNoDatabase) {
			s.warnOften("recording a wait for the other server copies", err)
			// The batch may have committed anyway, but only a time-out can
			// leave it so: take the rows back then. Any other error (the
			// database is down) would only cost another copyCallWithin.
			if errors.Is(err, context.DeadlineExceeded) {
				s.endWait(ctx, w.key.Nonce, until, time.Time{}, 0)
			}
		}
		return false, store.Full{}, time.Time{}
	}
	if elsewhere || full.Any() {
		return elsewhere, full, time.Time{}
	}
	return false, store.Full{}, until
}

// restoreWait writes the open wait w's rows again, as it recorded them
// (after a refused wait of the same key replaced them). A wait that has
// ended by then is left alone: its own end took its rows back already, or
// is about to.
func (s *Server) restoreWait(ctx context.Context, w *waiter) {
	sh := s.hub.shared()
	if sh == nil {
		return
	}
	h := &s.hub
	h.mu.Lock()
	if w.ended {
		h.mu.Unlock()
		return
	}
	tiers := make([]string, 0, len(w.tiers))
	for t := range w.tiers {
		tiers = append(tiers, t)
	}
	repos := make([]string, 0, len(w.repos))
	for r := range w.repos {
		repos = append(repos, r)
	}
	wait := store.Wait{Copy: sh.id, Nonce: w.key.Nonce, Role: w.key.Role, Tiers: tiers, Repos: repos, Slots: w.n(), Ready: w.ready(), Until: w.joinedAt}
	h.mu.Unlock()
	sort.Strings(wait.Tiers)
	sort.Strings(wait.Repos)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyCallWithin)
	defer cancel()
	elsewhere, full, err := sh.db.JoinWait(ctx, wait, h.tightestRepoSlots(wait.Repos), s.Now())
	switch {
	case err != nil:
		if !errors.Is(err, ErrNoDatabase) {
			s.warnOften("recording a wait for the other server copies", err)
		}
		return
	case elsewhere:
		s.warnOften("recording a wait for the other server copies", errors.New("another server copy holds a wait with the same key"))
		return
	case full.Any():
		s.warnOften("recording a wait for the other server copies", fmt.Errorf("%s has as many waiting workers as it can hold", full.Repo+full.Org))
		return
	}
	// The wait ended while its rows were being written: its end may have
	// run before the write, so take the rows back as that end did.
	h.mu.Lock()
	ended := w.ended
	until, slots := w.lingerUntil, w.free()
	h.mu.Unlock()
	if ended {
		s.endWait(ctx, wait.Nonce, wait.Until, until, slots)
	}
}

// endWait ends the key nonce's wait that joinWait recorded (joined): its
// slots free slots still count until until, or not at all when until is
// zero. A newer wait of the key is left alone.
func (s *Server) endWait(ctx context.Context, nonce string, joined, until time.Time, slots int) {
	sh := s.hub.shared()
	if sh == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), copyCallWithin)
	defer cancel()
	if err := sh.db.EndWait(ctx, sh.id, nonce, joined, until, slots); err != nil && !errors.Is(err, ErrNoDatabase) {
		// Its row runs out by itself (waitRowSlack after the wait's length).
		s.warnOften("ending a wait for the other server copies", err)
	}
}

// warnOften logs a failure of a database call made for a wait, at most
// once per warnEvery, so a database that is down doesn't fill the log with
// one line per wait.
func (s *Server) warnOften(what string, err error) {
	h := &s.hub
	now := s.Now()
	h.mu.Lock()
	sh := h.share
	if sh == nil || now.Sub(sh.warned) < warnEvery && !sh.warned.After(now) {
		h.mu.Unlock()
		return
	}
	sh.warned = now
	h.mu.Unlock()
	s.Log.Warn(what+" (further failures in the next minute aren't logged)", "err", err)
}

// dropWaits removes this copy's waits from the database (it is shutting
// down), so its workers can wait on another copy at once.
func (s *Server) dropWaits() {
	sh := s.hub.shared()
	if sh == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), copyCallWithin)
	defer cancel()
	if err := sh.db.DropCopyWaits(ctx, sh.id); err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("removing this server copy's waits", "err", err)
	}
}

// expireWaits deletes the wait rows of copies that stopped without saying
// so, a minute after they ran out.
func (s *Server) expireWaits(ctx context.Context, now time.Time) {
	sh := s.hub.shared()
	if sh == nil {
		return
	}
	if _, err := sh.db.ExpireWaits(ctx, now.Add(-time.Minute)); err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("removing old waits", "err", err)
	}
}

// offerOrNotify offers st to a wait here, or else tells the other copies.
func (s *Server) offerOrNotify(ctx context.Context, ws WorkerStarts, st launcher.Start) {
	if !s.offerStart(ctx, ws, st) && !s.StartsPaused(st.Repo) {
		s.notifyOffer(ctx, st.Repo, st.LauncherID)
	}
}
