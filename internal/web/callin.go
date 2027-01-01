package web

// Call-ins: matching agent calls to the starts that made them, marking
// launchers whose runs never call in as broken, and testing a launcher.
//
// A run Mergepace starts ends its agent name with its start ID
// ("builder-a-s-7f3c"). Every agent call through the API or the connector
// that carries one marks that start as called in, in the background, so the
// call isn't slowed. Design: docs/design/launch/README.md ("A start counts
// as working"). Docs: docs/launchers/README.md.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	secretpkg "github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/stuck"
)

// Limits of the call-in matching.
const (
	// callInQueue is how many call-ins wait to be saved, at most. When it
	// is full, new ones are dropped (and logged once a minute).
	callInQueue = 1024
	// callInWorkers save call-ins at once.
	callInWorkers = 4
	// callInIdle is how long a call-in worker waits on an empty queue
	// before it stops; the next call-in starts one again. Idle workers
	// would otherwise keep their Server alive for good (a test's server
	// stayed in memory with its whole guide: CI's -race run ran out of
	// memory, 2026-11-21).
	callInIdle = 30 * time.Second
	// callInMarked is how many start IDs (all repositories) are remembered
	// as already sent to the database, so each is saved at most once. Past
	// it the memory starts over; saving one again changes nothing.
	callInMarked = 10000
	// seenPerRepo and seenRepos bound the "last seen" times kept in memory.
	seenPerRepo = 200
	seenRepos   = 1000
	// callInTimeout bounds saving one call-in and the health check after it.
	callInTimeout = 10 * time.Second
	// healthStarts is how many of each launcher's newest starts the health
	// check reads (only those that count: called in, sent or pending):
	// launcher.BrokenAfter, plus room for the starts still within
	// launcher.CallInWindow, which don't count yet.
	healthStarts = launcher.BrokenAfter + 20
	// healthWindow is how far back the health check reads a repository's
	// starts with a store that can't read each launcher's newest
	// (LastStartsReader).
	healthWindow = 7 * 24 * time.Hour
	// testRule is the rule recorded on a start made by Test.
	testRule = "test"
	// testReason is what a Test start asks the agent to do.
	testReason = "Test from Mergepace: call next_task, then stop."
	// testTimeout is how long a launcher has to answer a Test start, like
	// the dispatcher's StartTimeout.
	testTimeout = 15 * time.Second
	// healthBy is who marks a launcher broken or fixed, in the event log.
	healthBy = "Mergepace"
)

type callIn struct {
	repo, startID string
	at            time.Time
	login         string // the connector session's login; "" through the API
	id            int64  // the connector session's account ID; 0 through the API
	// holder is the worker key's nonce for a call made with a worker key
	// ("" otherwise): it counts only for a start offered to that key
	// (launcher.Start.Holder, #2053).
	holder string
	mark   string // what callIns.first marked: the start ID, plus the login for a connector call or the worker key for a worker key's call
}

// callIns is the call-in queue and what it remembers. The zero value is
// ready; the workers start with the first call-in.
type callIns struct {
	once  sync.Once
	queue chan callIn

	mu     sync.Mutex
	marked map[string]bool // repo key + " " + start ID: queued or saved
	// held: the marks of worker keys' calls found to be for a start
	// offered to that key (#2053), and of connector calls found to be by
	// the start's owner, so their later calls keep the start's last seen.
	// Cleared with marked.
	held     map[string]bool
	seen     map[string]map[string]time.Time // repo key → start ID → last call
	newest   map[string]time.Time            // repo key → its newest call in seen
	lastDrop time.Time
	// tiers: repo key + " " + start ID → its launcher's tier (a tier
	// changed later applies to new starts only).
	tiers *listcache.LRU[string, string]
	// handled, if set, is called after each call-in is handled (tests).
	handled func(repo, startID string)
	// workers is how many call-in workers run (guarded by mu).
	workers int
	// inflight counts call-ins queued or being saved, so a test can wait
	// until a worker has finished with them (#6673).
	inflight sync.WaitGroup
	// idleFor, if set, replaces callInIdle (tests).
	idleFor time.Duration
}

func callInKey(repo, startID string) string { return strings.ToLower(repo) + " " + startID }

// first records that startID in repo is being saved, and reports whether
// it is the first time.
func (c *callIns) first(repo, startID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := callInKey(repo, startID)
	if c.marked[k] {
		return false
	}
	if c.marked == nil || len(c.marked) >= callInMarked {
		c.marked, c.held = map[string]bool{}, map[string]bool{}
	}
	c.marked[k] = true
	return true
}

// forget lets startID in repo be saved again (it was dropped or failed).
func (c *callIns) forget(repo, startID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.marked, callInKey(repo, startID))
	delete(c.held, callInKey(repo, startID))
}

// hold records that the calls with mark in repo (a worker key's or a
// connector session's) are for a start that is theirs, while mark is still
// remembered.
func (c *callIns) hold(repo, mark string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := callInKey(repo, mark)
	if c.marked[k] {
		c.held[k] = true
	}
}

// isHeld reports whether hold recorded mark in repo.
func (c *callIns) isHeld(repo, mark string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.held[callInKey(repo, mark)]
}

// see keeps when startID in repo last called.
func (c *callIns) see(repo, startID string, at time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := strings.ToLower(repo)
	if c.seen == nil {
		c.seen, c.newest = map[string]map[string]time.Time{}, map[string]time.Time{}
	}
	m, ok := c.seen[k]
	if !ok {
		if len(c.seen) >= seenRepos {
			q := quietestRepo(c.newest)
			delete(c.seen, q)
			delete(c.newest, q)
		}
		m = map[string]time.Time{}
		c.seen[k] = m
	}
	if _, ok := m[startID]; !ok && len(m) >= seenPerRepo {
		delete(m, oldestStart(m))
	}
	m[startID] = at
	if at.After(c.newest[k]) {
		c.newest[k] = at
	}
}

// lastSeen is when startID in repo last called, if this server copy saw it
// and still remembers it (for "reviewer running", #54).
func (c *callIns) lastSeen(repo, startID string) (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at, ok := c.seen[strings.ToLower(repo)][startID]
	return at, ok
}

func oldestStart(m map[string]time.Time) string {
	var id string
	var at time.Time
	for k, t := range m {
		if id == "" || t.Before(at) {
			id, at = k, t
		}
	}
	return id
}

// quietestRepo is the repository whose newest call is the oldest, from
// each repository's newest call (at most seenRepos to look through).
func quietestRepo(newest map[string]time.Time) string {
	var repo string
	var at time.Time
	for r, n := range newest {
		if repo == "" || n.Before(at) {
			repo, at = r, n
		}
	}
	return repo
}

// noteCallIn marks the start whose ID ends agent as called in for repo, in
// the background. The caller has already checked that the request may act
// on repo. A name without a start ID, or a server without a database,
// changes nothing.
func (s *Server) noteCallIn(repo, agent string) { s.noteCallInAs(repo, agent, "", 0) }

// noteMCPCallIn is noteCallIn for a call through the connector: the
// session's login is kept with the start when this is its first call-in
// (launcher.Start.MCPLogin, #486), with its account ID (MCPID, #796). A
// call without a session's person (no connector sign-in) is ignored: it
// can't be checked against the start's owner, and an API call's rules
// don't apply to it (fail closed, #2075).
func (s *Server) noteMCPCallIn(ctx context.Context, repo, agent string) {
	u := mcpUser(ctx)
	if u == nil || u.Login == "" {
		return
	}
	s.noteCallInAs(repo, agent, u.Login, u.ID)
}

// noteCallInBy is noteCallIn for a call by login ("" through the API)
// whose account ID isn't known here: the start keeps the login, and the
// same login's next connector call adds its ID.
func (s *Server) noteCallInBy(repo, agent, login string) { s.noteCallInAs(repo, agent, login, 0) }

// markCalledIn marks repo's start startID called in at at, keeping the
// connector session's login and account ID (both "" and 0 through the
// API; LauncherStore.MarkCalledInBy).
func (s *Server) markCalledIn(ctx context.Context, repo, startID string, at time.Time, login string, id int64) (bool, error) {
	return s.Launch.Store.MarkCalledInBy(ctx, repo, startID, at, login, id)
}

func (s *Server) noteCallInAs(repo, agent, login string, accountID int64) {
	s.noteCallInHeld(repo, agent, login, accountID, "")
}

// noteCallInHeld is noteCallInAs for a call made with a worker key (holder,
// its nonce; "" for any other caller): the call counts only for a start
// offered to that key, which saveCallIn checks in the background (#2053).
func (s *Server) noteCallInHeld(repo, agent, login string, accountID int64, holder string) {
	if s.Launch.Store == nil {
		return
	}
	_, id, ok := launcher.StartIDFromAgent(agent)
	if !ok {
		return
	}
	c := &s.Launch.callIns
	now := s.Now()
	// A connector call is marked per login, so a call that ties nothing
	// (an access key's, or another login's) doesn't stop the run's own
	// connector call from adding its login later; with its account ID,
	// so a call that knows the ID can add it after one that didn't. A
	// worker key's call is marked per key, so another worker key naming
	// the start can't stop the right one's call from counting.
	mark := callInMark(id, login, accountID, holder)
	if (holder == "" && login == "") || c.isHeld(repo, mark) {
		// A worker key's or connector session's call is seen only once
		// saveCallIn finds the start is theirs (offered to that key, or
		// owned by that account), so another key or account naming a
		// start can't keep it counted as called in and running.
		c.see(repo, id, now)
	}
	if !c.first(repo, mark) {
		return
	}
	if s.requestsMode() {
		// Requests mode (#4895): saved inside the request, before the
		// reply; no worker runs and nothing waits only in memory.
		s.saveCallIn(callIn{repo: repo, startID: id, at: now, login: login, id: accountID, holder: holder, mark: mark})
		if c.handled != nil {
			c.handled(repo, id)
		}
		return
	}
	c.once.Do(func() { c.queue = make(chan callIn, callInQueue) })
	// Sent under mu, so a worker that finds the queue empty under mu and
	// stops can't leave a call-in behind with no worker to save it.
	c.mu.Lock()
	sent := false
	// Counted before the send: a worker that takes the call-in at once
	// calls Done, which must never run before this Add.
	c.inflight.Add(1)
	select {
	case c.queue <- callIn{repo: repo, startID: id, at: now, login: login, id: accountID, holder: holder, mark: mark}:
		sent = true
	default:
		c.inflight.Done()
	}
	start := sent && c.workers < callInWorkers
	if start {
		c.workers++
	}
	c.mu.Unlock()
	if start {
		go s.callInWorker()
	}
	if !sent {
		c.forget(repo, mark)
		c.mu.Lock()
		logIt := now.Sub(c.lastDrop) >= time.Minute
		if logIt {
			c.lastDrop = now
		}
		c.mu.Unlock()
		if logIt {
			s.Log.Warn("call-ins: the queue is full, so some call-ins weren't saved; they are saved on the run's next call", "queue", callInQueue)
		}
	}
}

// callInMark is what callIns.first marks for a call naming start id:
// the start ID, plus the login (and account ID) for a connector call or
// the worker key for a worker key's call.
func callInMark(id, login string, accountID int64, holder string) string {
	switch {
	case holder != "":
		return id + " worker:" + holder
	case login != "":
		mark := id + " " + strings.ToLower(login)
		if accountID != 0 {
			mark += " " + strconv.FormatInt(accountID, 10)
		}
		return mark
	}
	return id
}

// noteStartInfoCallIn is noteCallInAs for a start_info call that just
// took start startID: the account's earlier calls naming the start, made
// before it took it, were checked and ignored, so its mark is cleared to
// check this one again (#2440).
func (s *Server) noteStartInfoCallIn(repo, startID, login string, accountID int64) {
	if s.Launch.Store == nil {
		return
	}
	s.Launch.callIns.forget(repo, callInMark(startID, login, accountID, ""))
	s.noteCallInAs(repo, "run-"+startID, login, accountID)
}

// callInWorker saves queued call-ins, and stops once the queue has been
// empty for callInIdle.
func (s *Server) callInWorker() {
	c := &s.Launch.callIns
	wait := callInIdle
	if c.idleFor > 0 {
		wait = c.idleFor
	}
	idle := time.NewTimer(wait)
	defer idle.Stop()
	for {
		select {
		case ci := <-c.queue:
			// One that panics is saved on the run's next call, like one
			// that fails; the worker and the count of those under way go on.
			if safe.Do("start call-in", func() { s.saveCallIn(ci) }) {
				c.forget(ci.repo, ci.mark)
			}
			if c.handled != nil {
				c.handled(ci.repo, ci.startID)
			}
			c.inflight.Done()
			idle.Reset(wait)
		case <-idle.C:
			c.mu.Lock()
			if len(c.queue) == 0 {
				c.workers--
				c.mu.Unlock()
				return
			}
			c.mu.Unlock()
			idle.Reset(wait)
		}
	}
}

// saveCallIn marks one start called in, then checks the repository's
// launchers.
func (s *Server) saveCallIn(ci callIn) {
	ctx, cancel := context.WithTimeout(context.Background(), callInTimeout)
	defer cancel()
	login, accountID := ci.login, ci.id
	if ci.holder != "" {
		// A worker key's call counts only for a start offered to it
		// (#2053). Start IDs show on the board, so naming one proves
		// nothing by itself.
		st, ok, err := s.callInStart(ctx, ci.repo, ci.startID, ci.at)
		if err != nil {
			s.Launch.callIns.forget(ci.repo, ci.mark) // try again on its next call
			if !errors.Is(err, ErrNoDatabase) {
				s.Log.Warn("call-ins: reading the start", "repo", ci.repo, "start", ci.startID, "err", err)
			}
			return
		}
		if !ok || st.Holder != ci.holder {
			if ok && st.Holder == "" {
				s.Launch.callIns.forget(ci.repo, ci.mark) // still offered: its next call is checked again
			}
			return // ignored, not refused: the call itself still works
		}
		s.Launch.callIns.hold(ci.repo, ci.mark)
		s.Launch.callIns.see(ci.repo, ci.startID, ci.at)
	}
	if login != "" {
		// A connector call marks the start called in only when the
		// session's account is the start's owner (startOwner: the account
		// its run called in as, else the one its launcher runs as); any
		// other account's call is ignored, not refused, so naming a start
		// (start IDs are on the board) can't hide a launcher whose runs
		// never call in. A launcher without runs_as (or removed) marks it
		// for anyone, tied to no login. A start that can't be found, or
		// whose owner can't be told, isn't marked (fail closed).
		from := usageFrom{login: login, id: accountID}
		st, ok, err := s.callInStart(ctx, ci.repo, ci.startID, ci.at)
		var owner, runsAs runOwner
		var ownerErr error
		if err == nil && ok {
			// The launcher (and its account) is read once, for both its
			// runs_as and the start's owner (#2075).
			var found bool
			runsAs, found, err = s.findLauncherRunsAs(ctx, ci.repo, st.LauncherID)
			if err == nil {
				owner, ownerErr = startOwnerFrom(st, runsAs, found)
			}
		}
		switch {
		case err != nil:
			s.Launch.callIns.forget(ci.repo, ci.mark) // try again on its next call
			if !errors.Is(err, ErrNoDatabase) {
				s.Log.Warn("call-ins: reading the start's launcher", "repo", ci.repo, "start", ci.startID, "err", err)
			}
			return
		case !ok:
			return // not a recent start of this repository
		case accountID > 0 && st.BoundTo == lease.AccountHolder(accountID):
			// This account took the start through start_info, which
			// answers only its first asker: it is the run's own account
			// even when it isn't the launcher's runs_as (a reviewer that
			// signs in as its own account, #2440). Its login isn't kept
			// with the start unless the launcher runs as it (below), so
			// whose usage the start is doesn't change.
		case errors.Is(ownerErr, errRunsAsUnread):
			// GitHub can't be read just now: the launcher's runs_as login
			// still marks it (tied to no login below), so an outage
			// doesn't make launchers look broken; anyone else waits. On
			// the login alone, but only that one login: narrower than
			// before, so nothing gets looser.
			if !strings.EqualFold(runsAs.login, login) {
				s.Launch.callIns.forget(ci.repo, ci.mark) // try again on its next call
				return
			}
		case errors.Is(ownerErr, errLauncherGone):
			// Its launcher was removed: no runs_as to keep it to, as for a
			// launcher without one.
		case errors.Is(ownerErr, errRunsAsDisputed), errors.Is(ownerErr, errOwnerUnknown):
			return // whose run it is can't be told: ignored
		case ownerErr != nil:
			s.Launch.callIns.forget(ci.repo, ci.mark) // try again on its next call
			if !errors.Is(ownerErr, ErrNoDatabase) {
				s.Log.Warn("call-ins: reading the start's owner", "repo", ci.repo, "start", ci.startID, "err", ownerErr)
			}
			return
		case owner.login != "" && !owner.is(from):
			return // another account's call: ignored
		}
		// The start is this account's: its calls count from now on.
		s.Launch.callIns.hold(ci.repo, ci.mark)
		s.Launch.callIns.see(ci.repo, ci.startID, ci.at)
		// The login is kept with the start only when its launcher runs as
		// it (#486), by account ID when the launcher keeps one (#796): a
		// renamed login still matches, whoever takes the old login doesn't.
		if runsAs.login == "" || !runsAs.is(from) {
			login, accountID = "", 0
		}
	}
	marked, err := s.markCalledIn(ctx, ci.repo, ci.startID, ci.at, login, accountID)
	if err != nil {
		s.Launch.callIns.forget(ci.repo, ci.mark) // try again on its next call
		if !errors.Is(err, ErrNoDatabase) {
			s.Log.Warn("call-ins: saving a call-in", "repo", ci.repo, "start", ci.startID, "err", err)
		}
		return
	}
	if !marked {
		return // not a start of this repository, or already marked
	}
	if err := s.launcherHealth(ctx, ci.repo, ci.startID); err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("call-ins: checking launchers", "repo", ci.repo, "err", err)
	}
}

// noteStartRefused keeps why start_info refused a run asking for st
// (#2447), when the store can: a launcher whose last starts were all
// refused then says why (launcher.Broken). A start that called in, or
// one already taken by its first asker for a no-access refusal, isn't
// changed: the refusal can't be why it never called. Only Mergepace's own
// refusal is kept, never anything the caller sent; failing to keep it
// changes no answer.
func (s *Server) noteStartRefused(ctx context.Context, st launcher.Start, why launcher.Refusal) {
	n, ok := s.Launch.Store.(StartRefusalNoter)
	if !ok || !st.CalledIn.IsZero() || st.Refused == why {
		return
	}
	if why == launcher.RefusedNoAccess && st.BoundTo != "" {
		return
	}
	if _, err := n.NoteStartRefused(ctx, st.Repo, st.ID, why); err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("start_info: keeping why a start was refused", "repo", st.Repo, "start", st.ID, "err", err)
	}
}

// noteNoAccess keeps "no write access" on the open starts with ID id (in
// repo when named) after start_info found none the connector caller may
// write to (#2447). The caller's answer doesn't change: the start still
// looks missing to them. Only a start whose launcher runs as the caller
// (runs_as, by account ID when the launcher keeps one) is marked: start
// IDs show on the board, so another account naming one says nothing about
// the run (#4112). A launcher that can't be read, was removed, has no
// runs_as or whose runs_as account can't be told marks nothing (fail
// closed).
func (s *Server) noteNoAccess(ctx context.Context, repo, id string) {
	u := mcpUser(ctx)
	if u == nil || u.ID == 0 {
		return
	}
	r, ok := s.Launch.Store.(StartReader)
	if !ok {
		return
	}
	var found []launcher.Start
	if repo != "" {
		st, ok, err := r.Start(ctx, repo, id)
		if err != nil || !ok {
			return
		}
		found = append(found, st)
	} else {
		all, err := r.StartsByID(ctx, id, maxStartsByID)
		if err != nil {
			return
		}
		found = all
	}
	now := s.Now()
	from := usageFrom{login: u.Login, id: u.ID}
	for _, st := range found {
		if !st.Open(now) || st.LauncherID == "" {
			continue
		}
		runsAs, found, err := s.findLauncherRunsAs(ctx, st.Repo, st.LauncherID)
		if err != nil || !found || runsAs.login == "" || !runsAs.is(from) {
			continue // not the launcher's own account, or it can't be told
		}
		s.noteStartRefused(ctx, st, launcher.RefusedNoAccess)
	}
}

// healthStartsOf reads the starts the health check needs: each of repo's
// launchers' newest ones that count (launcherID "" for all of them, or
// just that launcher's).
func (s *Server) healthStartsOf(ctx context.Context, repo, launcherID string, now time.Time) ([]launcher.Start, error) {
	if r, ok := s.Launch.Store.(LastStartsReader); ok {
		return r.LastStarts(ctx, repo, launcherID, healthStarts)
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, now.Add(-healthWindow))
	if err != nil || launcherID == "" {
		return starts, err
	}
	var out []launcher.Start
	for _, st := range starts {
		if st.LauncherID == launcherID {
			out = append(out, st)
		}
	}
	return out, nil
}

// sharedStartsReader is a LauncherStore that reads a launcher's starts in
// every repository (store.DB.SharedStarts).
type sharedStartsReader interface {
	SharedStarts(ctx context.Context, launcherIDs []string, since time.Time) ([]launcher.Start, error)
}

// sharedBrokenSetter is a LauncherStore that saves the broken state of a
// launcher set at an organization or a project, for every repository using
// it (store.DB.SetSharedBroken); ok is false when it already had that value.
type sharedBrokenSetter interface {
	SetSharedBroken(ctx context.Context, id, reason string) (bool, error)
}

// launcherHealth checks repo's launchers after a call-in (calledIn, the
// start ID) or a new start result (calledIn empty): a launcher whose last
// starts never called in is saved as broken, and a broken launcher whose
// Test start called in works again. It is safe with two server copies:
// both only set the broken field, only the one that changed it records the
// event, and the starts decide (read again just before saving "broken", so
// an old read can't undo a Test that just called in).
func (s *Server) launcherHealth(ctx context.Context, repo, calledIn string) error {
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		return err
	}
	now := s.Now()
	starts, err := s.healthStartsOf(ctx, repo, "", now)
	if err != nil {
		return err
	}
	byLauncher := map[string][]launcher.Start{}
	fixed, test := "", launcher.Start{}
	for _, st := range starts {
		byLauncher[st.LauncherID] = append(byLauncher[st.LauncherID], st)
		if calledIn != "" && st.ID == calledIn && st.Rule == testRule {
			fixed, test = st.LauncherID, st
			if test.CalledIn.IsZero() {
				test.CalledIn = now // the caller just marked it; this read may be older
			}
		}
	}
	if fixed != "" && !slices.ContainsFunc(ls, func(l launcher.Launcher) bool { return l.ID == fixed }) {
		// Not one of the repository's own: a launcher set at an
		// organization or a project, whose broken state is shared by every
		// repository using it (store.DB.SetSharedBroken).
		// Why it stopped says what the test has to show (launcher.TestPassed);
		// unknown, its call-in is enough, as for any other reason, and the
		// dispatcher looks again (sharedHealth).
		why := ""
		for _, in := range s.inheritedLaunchers(ctx, repo) {
			if in.l.ID == fixed {
				why = in.l.Broken
			}
		}
		if sb, ok := s.Launch.Store.(sharedBrokenSetter); ok && launcher.TestPassed(test, why) {
			changed, err := sb.SetSharedBroken(ctx, fixed, "")
			if err != nil {
				return err
			}
			if changed {
				s.Events.Add(events.Event{Repo: repo, Kind: events.LauncherFixed, Agent: healthBy, Launcher: fixed, Detail: fixed + " (set above this repository, for every repository using it): its Test start called Mergepace."})
			}
		}
	}
	for _, l := range ls {
		switch {
		case l.Broken != "" && l.ID == fixed && launcher.TestPassed(test, l.Broken):
			ok, err := s.Launch.Store.SetLauncherBroken(ctx, repo, l.ID, "")
			if err != nil {
				return err
			}
			if ok {
				s.Events.Add(events.Event{Repo: l.Repo, Kind: events.LauncherFixed, Agent: healthBy, Launcher: l.ID, Detail: describe(l) + ": its Test start called Mergepace."})
			}
		case l.Broken != "":
			// Skipped until a Test start calls in.
		case l.Kind == launcher.KindWorker:
			// Health is per worker key (workhub.go), never the pool's.
		default:
			broken, reason := launcher.Broken(byLauncher[l.ID], now)
			if !broken {
				continue
			}
			// Read its starts again: one may have called in since (a Test
			// whose call-in another server copy just saved).
			again, err := s.healthStartsOf(ctx, repo, l.ID, now)
			if err != nil {
				return err
			}
			if broken, reason = launcher.Broken(again, now); !broken {
				continue
			}
			ok, err := s.Launch.Store.SetLauncherBroken(ctx, repo, l.ID, reason)
			if err != nil {
				return err
			}
			if ok {
				s.Events.Add(events.Event{Repo: l.Repo, Kind: events.LauncherBroken, Agent: healthBy, Launcher: l.ID, Detail: describe(l) + ": " + reason})
			}
		}
	}
	return nil
}

// apiCallIn notes a call-in for an API request read by readReq: the agent
// and repository it names, or for renew and release the claim's. Only a
// repository the token may act on counts. A start key's call counts only
// for its own start, and a worker key's only for a start offered to it
// (#2053); a name that names another start is ignored, not refused.
func (s *Server) apiCallIn(r *http.Request, req apiRequest) {
	repo, agent, err := s.apiCallRun(r, req)
	if err != nil {
		return
	}
	if !validRepo(repo) || agent == "" || len(agent) > maxAgentName || notPlain(agent) {
		return
	}
	if sc := scope(r); sc != "" && !strings.EqualFold(sc, repo) {
		return
	}
	var holder string
	if c, ok := keyClaims(r); ok {
		switch c.Kind {
		case agenttoken.KindStart:
			_, id, named := launcher.StartIDFromAgent(agent)
			if !named || c.Start == "" || !strings.EqualFold(c.Start, id) {
				return
			}
		case agenttoken.KindWorker:
			// Worker keys reach only /api/v1/work/*, /starts/ and
			// /notifications, none of which notes call-ins, so this can't
			// run over HTTP today; kept so it fails closed if one does.
			if c.Nonce == "" {
				return
			}
			holder = c.Nonce
		}
	}
	s.noteCallInHeld(repo, agent, "", 0, holder)
}

// apiCallRun is the repository and agent name an API request is for: the
// ones it names, or for renew and release the claim's, when the caller
// holds it. err is set when the claim can't be read (lease.Lookup): then
// whose run this is can't be told, and callers refuse the call rather than
// use the body's repository and name.
func (s *Server) apiCallRun(r *http.Request, req apiRequest) (repo, agent string, err error) {
	agent, repo = req.Agent, strings.TrimSpace(req.Repo)
	if req.LeaseID != "" && s.Router != nil {
		l, ok, err := s.Router.Leases.Lookup(req.LeaseID, s.Now())
		if err != nil {
			return "", "", err
		}
		if ok && ownsClaim(r, l) {
			agent, repo = l.Agent, l.Repo
		}
	}
	return repo, agent, nil
}

// callInServer carries the server to readReq, which notes call-ins.
type callInServer struct{}

// noteAPICallIn is called by readReq for every API request it reads.
func noteAPICallIn(r *http.Request, req apiRequest) {
	if s, ok := r.Context().Value(callInServer{}).(*Server); ok {
		s.apiCallIn(r, req)
	}
}

// testAllowed answers and reports false when starting agents is paused for
// repo (or its pause can't be read yet): a test starts an agent too, and
// both pauses stop every start. The answer says which pause is on, and how
// it ends, built from one read of the pause (the same order as
// StartsPausedWhy).
func (s *Server) testAllowed(w http.ResponseWriter, repo string) bool {
	if s.Settings == nil {
		return true
	}
	p, st, err := s.pauseChecked(repo)
	switch {
	case errors.Is(err, errPauseLoading):
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "Saved settings are still loading, so Mergepace can't tell whether starts are paused for "+repo+" and starts nothing. Try again in a minute.")
	case err != nil:
		// The repository's ID can't be checked: StartsPausedWhy's words,
		// and try again later.
		w.Header().Set("Retry-After", "60")
		writeErr(w, http.StatusServiceUnavailable, "No agents start for "+repo+": "+err.Error()+" So Test started nothing.")
	case p != nil:
		writeErr(w, http.StatusConflict, pauseWords(repo, p)+" So Test started nothing. An admin presses Resume on the repository's Today page, then test again.")
	case st.ModeNow() == settings.ModeWatch:
		writeErr(w, http.StatusConflict, watchWords(repo)+" "+modeTurnOn+" So Test started nothing.")
	case st.StartsPaused:
		writeErr(w, http.StatusConflict, "Starting agents is paused for "+repo+", so Test started nothing. "+stuck.ResumeStartsFix+" Then test again.")
	default:
		return true
	}
	return false
}

// testLauncher is POST /api/v1/launchers/{id}/test with {"repo":
// "owner/name"} and, for a launcher with several roles, optionally the
// "role" to test (its first when left out): it starts one run through the
// launcher, recorded like any start. When that run calls in, a broken
// launcher works again. The platform's hourly limit still applies.
func (s *Server) testLauncher(w http.ResponseWriter, r *http.Request) {
	if !launcherAdmin(w, r) {
		return
	}
	id, ok := launcherID(w, r)
	if !ok {
		return
	}
	var req struct {
		Repo string        `json:"repo"`
		Role launcher.Role `json:"role"`
	}
	if !readLauncherReq(w, r, &req, `"repo" and "role"`) {
		return
	}
	repo, ok := launcherRepo(w, r, req.Repo)
	if !ok {
		return
	}
	l, found, err := s.findLauncher(r.Context(), repo, id)
	if err != nil {
		s.storeErr(w, err, "test", launchersCantRead)
		return
	}
	if !found {
		notALauncher(w, repo, id)
		return
	}
	role := l.Role
	if req.Role != "" {
		if !l.ServesRole(req.Role) {
			var names []string
			for _, sr := range l.Serves() {
				names = append(names, string(sr))
			}
			writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("This connection doesn't start a %q agent. Send one of its roles as \"role\": %s, or leave it out to test its first.", string(req.Role), strings.Join(names, ", ")))
			return
		}
		role = req.Role
	}
	if !s.testAllowed(w, repo) {
		return
	}
	st, out, terr := s.startTest(r.Context(), l, role)
	if terr != nil {
		terr.answer(s, w)
		return
	}
	s.recordTested(l, launcherBy)
	// role: the role the Test start was made for (the one asked, or the
	// launcher's first), so a launcher with several roles says which one
	// it tested.
	writeJSON(w, http.StatusOK, map[string]string{
		"id": l.ID, "start_id": st.ID, "role": string(st.Role), "result": string(out.Result), "detail": launcher.CleanReason(out.Detail),
	})
}

// testErr is why startTest started nothing: the API answers it with
// status and msg (retryAfter seconds when not 0); err, when set, is a store
// error, answered as storeErr does.
// launchersCantOpenNow answers a Test whose launcher's secret can't be
// opened because its organization's key can't be read now (#983).
const launchersCantOpenNow = "Couldn't read this workspace's key from the database, so the connection's secret can't be opened now. Try again in a minute."

type testErr struct {
	status     int
	msg        string
	retryAfter int
	err        error
	what       string
}

func (e *testErr) Error() string {
	if e.err != nil {
		return e.what + ": " + e.err.Error()
	}
	return e.msg
}

// answer writes e as the API's answer.
func (e *testErr) answer(s *Server, w http.ResponseWriter) {
	if e.err != nil {
		s.storeErr(w, e.err, e.what, e.msg)
		return
	}
	if e.retryAfter > 0 {
		w.Header().Set("Retry-After", fmt.Sprint(e.retryAfter))
	}
	writeErr(w, e.status, e.msg)
}

// startTest starts one Test run of l for role, recorded like any start, and
// checks the repository's launchers afterwards. The callers check first
// that starts aren't paused (testAllowed, or the trial's own check). Test
// (the API and the Agents page) and the trial of a broken launcher
// (launchertrial.go) share it.
func (s *Server) startTest(ctx context.Context, l launcher.Launcher, role launcher.Role) (launcher.Start, launcher.Outcome, *testErr) {
	kind, ok := s.Launch.kindFor(l.Kind)
	if !ok {
		return launcher.Start{}, launcher.Outcome{}, &testErr{status: http.StatusUnprocessableEntity, msg: fmt.Sprintf("This server has no connection kind %q, so it can't start this connection. Check that it was built with it, or remove the connection.", l.Kind)}
	}
	if s.Launch.Sealer == nil {
		return launcher.Start{}, launcher.Outcome{}, &testErr{status: http.StatusServiceUnavailable, msg: launchersNoKey}
	}
	if why := agentStopped(ctx, s, kindAgent(s, string(l.Kind))); why != "" {
		return launcher.Start{}, launcher.Outcome{}, &testErr{status: http.StatusConflict, msg: "Nothing was started: " + why + "."}
	}
	now := s.Now()
	var recent []launcher.Start
	var err error
	if ss, ok := s.Launch.Store.(sharedStartsReader); ok && l.Shared() {
		// A launcher set at a level has one hourly limit for every
		// repository using it, so count all their starts (as the dispatcher
		// and the trial do).
		recent, err = ss.SharedStarts(ctx, []string{l.ID}, now.Add(-time.Hour))
	} else {
		recent, err = s.Launch.Store.RecentStarts(ctx, l.Repo, now.Add(-time.Hour))
	}
	if err != nil {
		return launcher.Start{}, launcher.Outcome{}, &testErr{err: err, what: "test", msg: launchersCantRead}
	}
	if msg, until, limited := hourlyLimit(kind, l.ID, recent); limited {
		return launcher.Start{}, launcher.Outcome{}, &testErr{status: http.StatusTooManyRequests, msg: msg, retryAfter: max(1, int(until.Sub(now).Seconds()))}
	}
	secret, err := s.Launch.Sealer.OpenContext(ctx, l.ID, l.Sealed)
	if err != nil {
		if !errors.Is(err, secretpkg.ErrCantOpen) {
			// Its organization's key couldn't be read (the database, #983):
			// the secret is fine, so nothing to paste again.
			s.Log.Warn("launchers: reading an organization's key", "launcher", l.ID, "repo", l.Repo, "err", err)
			return launcher.Start{}, launcher.Outcome{}, &testErr{status: http.StatusServiceUnavailable, retryAfter: 60, msg: launchersCantOpenNow}
		}
		s.Log.Error("launchers: opening a secret", "launcher", l.ID, "repo", l.Repo)
		return launcher.Start{}, launcher.Outcome{}, &testErr{status: http.StatusInternalServerError, msg: "Couldn't open this connection's secret. If MERGEPACE_TOKEN_KEY changed, remove the connection and add it again."}
	}
	st := launcher.Start{Repo: l.Repo, LauncherID: l.ID, Role: role, Rule: testRule, Reason: testReason, At: now, Result: launcher.ResultPending}
	for tries := 0; ; tries++ {
		st.ID = launcher.NewStartID()
		err = s.Launch.Store.AddStart(ctx, st)
		if !errors.Is(err, store.ErrStartIDTaken) || tries == 2 {
			break
		}
	}
	if err != nil {
		return launcher.Start{}, launcher.Outcome{}, &testErr{err: err, what: "test", msg: launchersCantSave}
	}
	sctx, cancel := context.WithTimeout(ctx, testTimeout)
	out, startErr := kind.Start(sctx, l, secret, launcher.Request{Repo: l.Repo, Role: role, Reason: testReason, StartID: st.ID})
	cancel()
	if !out.Result.Valid() {
		out.Result = launcher.ResultPending // it may have started
	}
	if startErr != nil {
		s.Log.Warn("launchers: test start", "launcher", l.ID, "repo", l.Repo, "start", st.ID, "result", string(out.Result))
	}
	// Saved even when the request was cancelled meanwhile.
	save, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), callInTimeout)
	defer cancelSave()
	if _, err := s.Launch.Store.SetStartOutcome(save, l.Repo, st.ID, out.Result, out.RunID, out.Detail); err != nil {
		s.Log.Warn("launchers: saving a test start's result", "launcher", l.ID, "repo", l.Repo, "start", st.ID, "err", err)
	}
	if err := s.launcherHealth(save, l.Repo, ""); err != nil && !errors.Is(err, ErrNoDatabase) {
		s.Log.Warn("launchers: checking launchers", "repo", l.Repo, "err", err)
	}
	// The launcher started a run: the dispatcher may use it at once. A
	// broken one stays unused until its Test run calls in (then the next
	// run kicks), and a paused one until it is resumed.
	if startErr == nil && out.Result == launcher.ResultSent && l.Broken == "" && !l.Paused {
		s.Launch.kick(l.Repo)
	}
	st.Result = out.Result
	return st, out, nil
}

// hourlyLimit says whether launcher id may not start now: it already made
// its kind's HourlyLimit of starts in recent (the last hour), or its
// platform answered that its limit was reached within the hour. until is
// when it may start again.
func hourlyLimit(kind launcher.Kind, id string, recent []launcher.Start) (msg string, until time.Time, limited bool) {
	n := 0
	var oldest, hit time.Time
	for _, st := range recent {
		if st.LauncherID != id {
			continue
		}
		if st.Result == launcher.ResultLimited && st.At.After(hit) {
			hit = st.At
		}
		n++
		if oldest.IsZero() || st.At.Before(oldest) {
			oldest = st.At
		}
	}
	if !hit.IsZero() {
		at := hit.Add(time.Hour)
		return fmt.Sprintf("Its platform said its limit was reached at %s. Try again after %s.", hit.UTC().Format("15:04 UTC"), at.UTC().Format("15:04 UTC")), at, true
	}
	if lim := kind.HourlyLimit(); lim > 0 && n >= lim {
		at := oldest.Add(time.Hour)
		return fmt.Sprintf("This connection made %d starts in the last hour, its platform's limit. Try again after %s.", n, at.UTC().Format("15:04 UTC")), at, true
	}
	return "", time.Time{}, false
}

// tierCacheMax bounds the start tiers kept in memory; when full, the
// busiest organization's least recently used one goes (#3508).
const tierCacheMax = 10000

// withAgentTier puts in ctx the tier of the launcher that started agent
// (its name ends with the start ID), so next_task hands it only tasks of
// that tier or below (#82). A name without a start ID, a start Mergepace
// doesn't know or a database that can't be read leave no limit: the name
// is the agent's own word, so this keeps launcher-started runs on their
// tier; it is not an access check.
func (s *Server) withAgentTier(ctx context.Context, repo, agent string) context.Context {
	if s.Launch.Store == nil || route.MaxTierFrom(ctx) != "" {
		return ctx // a worker run's start key already set its tier
	}
	_, id, ok := launcher.StartIDFromAgent(agent)
	if !ok {
		return ctx
	}
	key := callInKey(repo, id)
	c := &s.Launch.callIns
	c.mu.Lock()
	var tier string
	known := false
	if c.tiers != nil {
		tier, known = c.tiers.Get(key)
	}
	c.mu.Unlock()
	if !known {
		t, found, err := s.Launch.Store.StartTier(ctx, repo, id)
		if err != nil {
			s.Log.Warn("next_task: couldn't read the tier of the agent's start; no tier limit this time", "repo", repo, "start", id, "err", err)
			return ctx
		}
		// An unknown start is kept too (as no tier), so a made-up name
		// doesn't cost a database read on every call.
		tier = t
		if !found {
			tier = ""
		}
		c.mu.Lock()
		if c.tiers == nil {
			c.tiers = listcache.NewLRU[string, string](tierCacheMax, tierCacheMax, ownerOf)
		}
		c.tiers.Put(key, tier)
		c.mu.Unlock()
	}
	if tier == "" {
		return ctx
	}
	return route.WithMaxTier(ctx, tier)
}
