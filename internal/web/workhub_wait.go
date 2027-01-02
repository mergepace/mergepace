package web

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	agentpkg "github.com/mergepace/mergepace/internal/agent"
	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/orglimits"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workerstate"
)

// WaitLength is the wait's length for this server: the smaller of 50 s and
// MERGEPACE_WAIT_SECONDS (set it to the host's request timeout − 10 s).
func (s *Server) waitLength() time.Duration {
	if s.WaitLength > 0 && s.WaitLength < waitLengthMax {
		return s.WaitLength
	}
	return waitLengthMax
}

// What a wait says of who its worker's agents run as (?agents=, #654):
// separate users that can't read the worker's keys, or the worker's own
// user.
const (
	agentsSeparate = "separate"
	agentsSame     = "same"
)

// waitAgents is a wait's ?agents= value: "separate" only when said so
// exactly; any other value counts as "same" (fail closed), and none as
// not said ("": an older worker).
func waitAgents(v string) string {
	switch strings.TrimSpace(v) {
	case "":
		return ""
	case agentsSeparate:
		return agentsSeparate
	}
	return agentsSame
}

// tryingWait is how long a wait stays open while the worker tries its
// agent: the next one says how that went.
const tryingWait = 5 * time.Second

// waitLengthOf is how long w stays open.
func (s *Server) waitLengthOf(w *waiter) time.Duration {
	if w.agentState == workerstate.Trying {
		return min(tryingWait, s.waitLength())
	}
	return s.waitLength()
}

// waitAgentName is a wait's ?agent_name= when it names an agent adapter
// Mergepace knows; "" otherwise (the screen then names no command).
func waitAgentName(v string) string {
	if a, ok := agentpkg.For(strings.TrimSpace(v)); ok {
		return a.Name()
	}
	return ""
}

// noteTier keeps the strongest tier w serves for its key (keyTier; h.mu
// held).
func (h *workHub) noteTier(w *waiter) {
	top := topTier(w.tiers)
	if top == "" {
		return
	}
	if h.tiers == nil {
		h.tiers = newNonceLRU[string](ackedMax)
	}
	h.tiers.Put(w.key.Nonce, top)
}

// newNonceLRU is a cache keyed by a worker key's nonce that drops its
// oldest entry when full. A nonce doesn't say which organization it is
// for, so every entry is in one group.
func newNonceLRU[V any](total int) *listcache.LRU[string, V] {
	return listcache.NewLRU[string, V](total, total, nil)
}

// endedAnswerLRU is the ended answers, made on first use (h.mu held).
func (h *workHub) endedAnswerLRU() *listcache.LRU[string, time.Time] {
	if h.endedAnswers == nil {
		h.endedAnswers = newNonceLRU[time.Time](waitersMax)
	}
	return h.endedAnswers
}

// endedAnswer reports whether start id was answered to a wait that had
// ended, not longer ago than the sweep waits for its confirmation (h.mu
// held).
func (h *workHub) endedAnswer(id string, now time.Time) bool {
	at, ok := h.endedAnswerLRU().Get(id)
	return ok && now.Sub(at) <= ackWithin+2*sweepEvery
}

// topTier is the strongest of tiers, "" when there is none.
func topTier(tiers map[string]bool) string {
	top := ""
	for t, ok := range tiers {
		if ok && (top == "" || tierOrder(t) > tierOrder(top)) {
			top = t
		}
	}
	return top
}

// tierResave is how long a tier saved for a key's wait (saveWaitTier) isn't
// written again while its waits stay the same; tierRetry is how long when
// some of the wait's repositories had no agent using the key yet. Bounded,
// so copies that saw different waits of one key settle on the latest.
const (
	tierResave = 10 * time.Minute
	tierRetry  = time.Minute
)

// tierSaves remembers, per worker key, the last tier saveWaitTier wrote:
// bounded (ackedMax), safe for concurrent use.
type tierSaves struct {
	mu sync.Mutex
	m  *listcache.LRU[string, tierSave]
}

type tierSave struct {
	tier, repos string
	until       time.Time // not written again before
}

// due reports whether key's tier for repos must be written at now.
func (t *tierSaves) due(key, tier, repos string, now time.Time) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		return true
	}
	v, ok := t.m.Get(key)
	return !ok || v.tier != tier || v.repos != repos || !now.Before(v.until)
}

// done records a write of key's tier for repos at now; all is false when
// some repository had no agent using the key yet (tried again sooner).
func (t *tierSaves) done(key, tier, repos string, now time.Time, all bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.m == nil {
		t.m = newNonceLRU[tierSave](ackedMax)
	}
	after := tierResave
	if !all {
		after = tierRetry
	}
	t.m.Put(key, tierSave{tier: tier, repos: repos, until: now.Add(after)})
}

// saveWaitTier saves the strongest task size w waits with on the agents
// seen in each of w's repositories that use its key (#1585), from the wait
// itself, so every server copy, and this one after a restart, shows it on
// the Agents tab, whichever copy the agents call. An unchanged tier isn't
// written again for tierResave (tierRetry while some repository has no
// agent using the key yet: its first agent may call any moment). A failed
// write is tried again on the next wait.
func (s *Server) saveWaitTier(ctx context.Context, w *waiter) {
	st := s.agentTiers()
	tier := topTier(w.tiers)
	if st == nil || tier == "" || w.key.Nonce == "" {
		return
	}
	repos := make([]string, 0, len(w.repos))
	for repo := range w.repos {
		repos = append(repos, repo)
	}
	slices.Sort(repos)
	list, now := strings.Join(repos, ","), s.Now()
	h := &s.hub
	if !h.tierSaved.due(w.key.Nonce, tier, list, now) {
		return
	}
	found, err := st.NoteKeyTier(ctx, repos, w.key.Nonce, tier)
	if err != nil {
		s.Log.Warn("saving a worker key's tier", "err", err)
		return
	}
	h.tierSaved.done(w.key.Nonce, tier, list, now, found >= len(repos))
}

// keyTier is the strongest task size worker key nonce's last wait on this
// copy served, "" when none was seen here.
func (h *workHub) keyTier(nonce string) string {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.tiers == nil {
		return ""
	}
	v, _ := h.tiers.Get(nonce)
	return v
}

// tierOrder is a tier's place, weakest first; anything else is standard.
func tierOrder(t string) int {
	switch t {
	case route.TierLight:
		return 0
	case route.TierStrong:
		return 2
	}
	return 1
}

// agentsOf is what key nonce's last wait said of its agents, "" when
// nothing (h.mu held).
func (h *workHub) agentsOf(nonce string) string {
	if h.agents == nil {
		return ""
	}
	v, _ := h.agents.Get(nonce)
	return v
}

// noteAgents keeps what key nonce's wait said of its agents (h.mu held).
func (h *workHub) noteAgents(nonce, agents string) {
	if h.agents == nil {
		h.agents = newNonceLRU[string](ackedMax)
	}
	if agents == "" {
		h.agents.Delete(nonce)
		return
	}
	h.agents.Put(nonce, agents)
}

// apiWorkWait is a worker's open wait: GET
// /api/v1/work/wait?tiers=light,standard&slots=2&agents=separate. It answers {"start":
// {...}, "starts": [{...}, ...]} with up to slots offers ("start" is the
// first, for workers that take one), {"start": null} when the wait ends
// with none, {"problem": "..."} while the key is held for silent starts,
// 409 when the same key already waits elsewhere, or 503 when it waits on
// another server copy that may have just stopped (waitsOnOtherCopy).
func (s *Server) apiWorkWait(w http.ResponseWriter, r *http.Request) {
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindWorker {
		writeErr(w, http.StatusForbidden, msgOnlyComputerKey)
		return
	}
	tiers := map[string]bool{}
	for _, t := range strings.Split(r.URL.Query().Get("tiers"), ",") {
		if t = strings.TrimSpace(t); launcher.ValidTier(t) && t != "" {
			tiers[t] = true
		}
	}
	if len(tiers) == 0 {
		tiers["standard"] = true
	}
	slots := 1
	if v := r.URL.Query().Get("slots"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxSlots {
			writeErr(w, http.StatusUnprocessableEntity, fmt.Sprintf("slots must be a number from 1 to %d: the free slots this worker has for the key's role.", maxSlots))
			return
		}
		slots = n
	}
	// A worker older than the server supports is told to update, and
	// gets no start (workversion.go).
	if v := r.URL.Query().Get("version"); workerTooOld(v, s.Commit) {
		line := s.updateLine(r)
		now := s.Now()
		o := outdatedWorker{by: c.By, role: c.Role, line: line, at: now}
		for _, repo := range c.Repos {
			o.repos = append(o.repos, strings.ToLower(repo))
		}
		s.hub.mu.Lock()
		s.hub.noteOutdated(c.Nonce, o, now)
		s.hub.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{"upgrade": map[string]string{"line": line, "version": s.Commit}})
		return
	}
	// ?repo= limits the wait to one of the key's repositories.
	only := r.URL.Query().Get("repo")
	if only != "" && !c.Serves(only) {
		writeErr(w, http.StatusNotFound, "This computer's key isn't for that repository. Leave out repo, or pick one of its repositories.")
		return
	}
	// Only repositories its maker may still write to. A wait ends in a
	// start key that takes and changes work, so it is checked as a write
	// (#1677): no kept answer past the cached one counts, so a worker isn't
	// handed a start it couldn't use.
	repos := map[string]bool{}
	var unchecked error
	for _, repo := range c.Repos {
		if only != "" && !strings.EqualFold(repo, only) {
			continue
		}
		if s.makerChecked(c.By, c.ID) {
			ok, err := s.makerMayWrite(r.Context(), c.By, c.ID, repo)
			if err != nil {
				s.Log.Warn("access key maker check", "repo", repo, "err", err)
				unchecked = err
				continue
			}
			if !ok {
				continue
			}
		}
		repos[strings.ToLower(repo)] = true
	}
	if len(repos) == 0 {
		if unchecked != nil {
			// Not for good: GitHub couldn't answer for at least one.
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusServiceUnavailable, "Couldn't check with GitHub whether "+c.By+", who made this access key, still has write access. Try again in a minute.")
			return
		}
		writeErr(w, http.StatusForbidden, "Stopped: "+c.By+" made this access key and no longer has write access to any of its repositories.")
		return
	}
	// Repositories holding their starts (everything paused, or starts
	// paused): their kept starts aren't given to this wait and stay
	// offered. Read before h.mu is held.
	holding := map[string]bool{}
	for _, repo := range c.Repos {
		if repos[strings.ToLower(repo)] && s.StartsPaused(repo) {
			holding[strings.ToLower(repo)] = true
		}
	}
	me := &waiter{key: c, tiers: tiers, repos: repos, slots: slots, got: make(chan *offer, slots), bump: make(chan struct{}),
		agentState: workerstate.Read(r.URL.Query().Get("agent_state")), agentName: waitAgentName(r.URL.Query().Get("agent_name")),
		machine: workerstate.Machine(r.URL.Query().Get(workerstate.MachineParam)), start: workerstate.Start(r.URL.Query().Get(workerstate.StartParam))}
	if me.agentState == workerstate.Failed {
		me.agentWhy = workerstate.ReadWhy(r.Header.Get(workerstate.WhyHeader))
		me.agentNext = workerstate.ReadNext(r.URL.Query().Get(workerstate.NextParam), s.Now())
	}
	// A worker whose agent is turned off on this server waits on, and gets
	// nothing (#1721). One from before it said its agent's name isn't known.
	if me.agentOff = agentStopped(r.Context(), s, me.agentName); me.agentOff != "" {
		me.agentState = workerstate.TurnedOff
	}
	h := &s.hub
	now := s.Now()
	// With several server copies, the wait is recorded in the database
	// first, so the limits count over every copy (#921). Not when this
	// copy refuses it anyway (checked again below, under the same lock as
	// the wait is added).
	h.mu.Lock()
	h.init()
	delete(h.outdated, c.Nonce) // it was updated, or never too old
	old := h.waiting[c.Nonce]
	_, hostHeld := h.hostUntil(c.Nonce, now)
	refused := h.held[c.Nonce] || hostHeld || old != nil && !old.ended || h.stopped
	h.mu.Unlock()
	var joined time.Time // the wait's ID in the database, if it was recorded
	if !refused {
		var elsewhere bool
		var full store.Full
		elsewhere, full, joined = s.joinWait(r.Context(), me, now)
		switch {
		case elsewhere:
			s.waitsOnOtherCopy(w, c, now)
			return
		case full.Repo != "":
			tooManyForRepo(w, repoCase(c.Repos, full.Repo), h.perRepoSlots(strings.ToLower(full.Repo)))
			return
		case full.Org != "":
			tooManyForOrg(w, orgCase(c.Repos, full.Org), s.orgCaps().Cap(full.Org, orglimits.WaitingSlots))
			return
		}
	}
	// undo removes the database record of a wait this copy refuses.
	undo := func() {
		if !joined.IsZero() {
			s.endWait(r.Context(), c.Nonce, joined, time.Time{}, 0)
		}
	}
	h.mu.Lock()
	h.noteAgents(c.Nonce, waitAgents(r.URL.Query().Get("agents")))
	if h.held[c.Nonce] {
		problem := heldProblem
		if h.fastHeld[c.Nonce] {
			problem = fastHeldProblem
		}
		h.mu.Unlock()
		undo()
		writeJSON(w, http.StatusOK, map[string]string{"problem": problem})
		return
	}
	// A key held for the code host's limits (#573) gets no offers: say so
	// and until when, rather than leave it waiting for nothing. Its wait
	// isn't recorded, so it counts nowhere as a waiting worker.
	if until, held := h.hostUntil(c.Nonce, now); held {
		if old := h.waiting[c.Nonce]; old != nil && old.ended {
			h.remove(old) // the starts kept for it go to other workers
			old.kept = nil
		}
		h.noteHostRefused(me, now)
		h.mu.Unlock()
		undo()
		// The worker waits until then (Retry-After) and says it once.
		w.Header().Set("Retry-After", hostRetryAfter(until, now))
		writeJSON(w, http.StatusOK, map[string]string{"problem": hostProblem(until, now)})
		return
	}
	old = h.waiting[c.Nonce]
	if old != nil && !old.ended {
		h.mu.Unlock()
		// Not undone: the record is the open wait's (the same key). The
		// join above replaced its slots, tiers and ready: write them back.
		if !joined.IsZero() && !old.joinedAt.IsZero() {
			s.restoreWait(r.Context(), old)
		}
		s.sameKeyTwice(w, c)
		return
	}
	// The key's last wait, lingering or not: this wait replaces it, and
	// gets the starts kept for it (as many as it has free slots; the
	// others stay offered and the sweep offers them again).
	var kept []keptStart
	if old != nil {
		if old.lingering(now) {
			kept = old.kept
		}
		h.remove(old) // its kept starts are no longer kept for it
		old.kept = nil
	}
	if h.stopped {
		h.mu.Unlock()
		undo()
		retrySoon(w, "Mergepace is restarting. Wait again in a few seconds.")
		return
	}
	h.pruneLocked(repos, now)
	if h.slotsAll+slots > waitersMax {
		// The copy is full: a wait of an organization under its fair share
		// takes the place of waits of those over theirs; one over its share
		// is refused (#722).
		over, room := h.makeRoom(waitOrgs(repos), slots)
		if !room {
			h.mu.Unlock()
			undo()
			if over != "" {
				overShare(w, orgCase(c.Repos, over))
				return
			}
			w.Header().Set("Retry-After", "60")
			writeErr(w, http.StatusTooManyRequests, "This server holds as many waiting workers as it can. Ask for work every minute instead, or try again later.")
			return
		}
	}
	for repo := range repos {
		if limit := h.perRepoSlots(repo); h.slotsPerRepo[repo]+slots > limit {
			h.mu.Unlock()
			undo()
			tooManyForRepo(w, repoCase(c.Repos, repo), limit)
			return
		}
	}
	caps := s.orgCaps()
	for org := range waitOrgs(repos) {
		if limit := caps.Cap(org, orglimits.WaitingSlots); h.slotsPerOrg[org]+slots > limit {
			h.mu.Unlock()
			undo()
			tooManyForOrg(w, orgCase(c.Repos, org), limit)
			return
		}
	}
	var give []keptStart
	seen := map[string]bool{}
	for _, k := range kept {
		// A worker whose agent isn't ready gets none: they stay offered,
		// and the sweep offers them again to another worker.
		// Nor does a key held for the code host's API limit (#573): its
		// run would hit the limit again at once.
		if me.ready() && !h.hostWaits(me.key.Nonce, now) && len(give) < slots && !seen[k.st.ID] && !holding[strings.ToLower(k.st.Repo)] && serves(me, k.st.Repo, string(k.st.Role), k.st.Tier, k.st.LauncherID) {
			seen[k.st.ID] = true
			give = append(give, k)
		}
	}
	me.taken = len(give)
	me.joinedAt = joined
	h.add(me)
	h.noteIDs(me)
	stop := h.stop
	h.mu.Unlock()
	// Bounded, so a slow database doesn't delay handing work out.
	tierCtx, cancelTier := context.WithTimeout(r.Context(), agentsSeenWait)
	s.saveWaitTier(tierCtx, me)
	cancelTier()
	if ws := s.workerStarts(); ws != nil {
		for _, k := range give {
			s.deliver(r.Context(), ws, me, k.st, k.answered)
		}
	}
	// Started before ensureWorkerRows: its time counts in the wait's length,
	// so the wait's row in the database (its length plus waitRowSlack) never
	// runs out while the wait is open.
	t := time.NewTimer(spreadWait(s.now(), s.waitLengthOf(me)))
	defer t.Stop()
	s.ensureWorkerRows(r.Context(), me)
	var got []*offer
	select {
	case o := <-me.got:
		got = append(got, o)
	case <-t.C:
	case <-r.Context().Done():
	case <-stop:
	case <-me.bump:
	}
	h.mu.Lock()
	me.ended = true // no offer is written to it from now on
	h.reindex(me)
	h.left.Note(goneOf(me, s.Now()))
	here := computerOf(me, s.Now())
	saveHere := h.left.SaveDue(here.KeyID, here.At)
	bumpedFor := me.bumpedFor
	for more := true; more; {
		select {
		case o := <-me.got: // given with the first, or just as the wait ended
			got = append(got, o)
		default:
			more = false
		}
	}
	// No gap between offers: a wait that carries offers keeps its other
	// free slots counted as waiting until the worker waits again. So does
	// a wait with answers still being recorded (taken counts them, got
	// doesn't): deliver then keeps them for the key's next wait.
	recording := me.taken > len(got)
	if (recording || len(got) > 0 && me.free() > 0) && r.Context().Err() == nil && !h.stopped {
		me.lingerUntil = s.Now().Add(lingerFor)
	} else {
		h.remove(me)
	}
	lingerUntil := me.lingerUntil
	lingerSlots := me.free() // the free slots that still count while it lingers
	h.mu.Unlock()
	// Saved for the Agents page of every copy, at most once a minute for
	// the key (#1860).
	if saveHere {
		if err := h.saveComputer(r.Context(), here); err != nil {
			s.warnOften("saving a worker's computer for the other server copies", err)
		}
	}
	if !joined.IsZero() {
		// Before answering: the worker's next wait may reach another copy.
		s.endWait(r.Context(), c.Nonce, joined, lingerUntil, lingerSlots)
	}
	if len(got) == 0 {
		select {
		case <-stop:
			retrySoon(w, "Mergepace is restarting. Wait again in a few seconds.")
		default:
			if bumpedFor != "" {
				overShare(w, orgCase(c.Repos, bumpedFor))
				return
			}
			writeJSON(w, http.StatusOK, map[string]any{"start": nil})
		}
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, map[string]any{"start": got[0], "starts": got})
}

// sameKeyTwice answers a wait whose key already waits elsewhere (on this
// server copy or another).
func (s *Server) sameKeyTwice(w http.ResponseWriter, c agenttoken.Claims) {
	w.Header().Set("Retry-After", "60")
	writeErr(w, http.StatusConflict, "This key is already waiting on another machine. Give each machine its own access key (mergepace login there).")
	s.Log.Warn("same access key waiting from two places", "by", c.By)
	for _, repo := range c.Repos {
		s.Events.Add(events.Event{Repo: repo, Kind: events.WorkerKeyTwice, Agent: c.By,
			Detail: "The same access key is waiting from two places: two machines share it, or it was copied. If you didn't copy it, run mergepace logout and log in again."})
	}
}

// waitsOnOtherCopy answers a wait whose key the database says already
// waits on another server copy. That copy may have died without warning
// (its rows count until store.CopySeenWithin after it was last seen), and
// its workers come back within a second or so: they get a 503 and wait
// again after CopySeenWithin, with no event. Only when the key clashes
// again at least CopySeenWithin after its first clash (so the other copy
// was seen after it, and is alive) is it taken for a copied key.
func (s *Server) waitsOnOtherCopy(w http.ResponseWriter, c agenttoken.Claims, now time.Time) {
	h := &s.hub
	h.mu.Lock()
	var first time.Time
	ok := false
	if h.clashes != nil {
		first, ok = h.clashes.Get(c.Nonce)
	}
	copied := ok && now.Sub(first) >= store.CopySeenWithin && now.Sub(first) <= clashForget
	if copied {
		h.clashes.Delete(c.Nonce)
	} else if !ok || now.Sub(first) > clashForget {
		if h.clashes == nil {
			// Worker key nonces have no repository: one group.
			h.clashes = listcache.NewLRU[string, time.Time](waitersMax, waitersMax, nil)
		}
		h.clashes.Put(c.Nonce, now)
	}
	h.mu.Unlock()
	if copied {
		s.sameKeyTwice(w, c)
		return
	}
	w.Header().Set("Retry-After", fmt.Sprint(int(store.CopySeenWithin/time.Second)))
	writeErr(w, http.StatusServiceUnavailable, fmt.Sprintf("This key is still waiting on another Mergepace server, which may have just stopped. Wait again in %d seconds.", int(store.CopySeenWithin/time.Second)))
}

// clashForget is how long a first clash with another copy (hub.clashes)
// is remembered: a later one starts again.
const clashForget = 4 * store.CopySeenWithin

// tooManyForRepo answers a wait when repo already has limit (its cap,
// perRepoSlots) worker slots waiting.
func tooManyForRepo(w http.ResponseWriter, repo string, limit int) {
	w.Header().Set("Retry-After", "60")
	writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("%d worker slots already wait for %s, the most at once. Ask for work every minute instead, or try again later.", limit, repo))
}

// overShare answers a wait of org when the server copy holds as many
// waiting worker slots as it can and org's agents already have their fair
// share of them (#722). It names only org.
func overShare(w http.ResponseWriter, org string) {
	w.Header().Set("Retry-After", "60")
	writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("This server holds as many waiting workers as it can, and %s's agents already have their share. Ask for work every minute instead, or try again later.", org))
}

// fairShare is each organization's share of the copy's waiting slots
// when orgs organizations wait: an equal part of waitersMax.
func fairShare(orgs int) int {
	return max(waitersMax/max(orgs, 1), 1)
}

// makeRoom is asked when a wait of slots slots for the organizations orgs
// (lower-case) doesn't fit in the copy (h.mu held). Each organization
// with waits gets a fair share of the copy's slots (fairShare, counting
// orgs too): while one of orgs would be over its share, the wait gets no
// room, and over names it. Otherwise open waits of the organizations
// most over their share, which no offer is being given to, end (each
// answered 429, as a refused wait is) until the wait fits, and room says
// whether it does. A wait tied to no organization gets no room this way.
// It reads only waits of the organizations over their share (h.endable),
// and only when the copy is full.
func (h *workHub) makeRoom(orgs map[string]bool, slots int) (over string, room bool) {
	if len(orgs) == 0 {
		return "", false
	}
	n := len(h.slotsPerOrg)
	for org := range orgs {
		if _, ok := h.slotsPerOrg[org]; !ok {
			n++
		}
	}
	share := fairShare(n)
	for _, org := range slices.Sorted(maps.Keys(orgs)) {
		if h.slotsPerOrg[org]+slots > share {
			return org, false
		}
	}
	for h.slotsAll+slots > waitersMax {
		// The organization most over its share; by name when they tie.
		// Only organizations in the index of endable waits are read, and
		// of those only waits of the one picked.
		pick := ""
		for org, l := range h.endable {
			if l.Len() == 0 || orgs[org] || h.slotsPerOrg[org] <= share {
				continue
			}
			if pick == "" || h.slotsPerOrg[org] > h.slotsPerOrg[pick] || h.slotsPerOrg[org] == h.slotsPerOrg[pick] && org < pick {
				pick = org
			}
		}
		if pick == "" {
			return "", false
		}
		v := h.endable[pick].Back().Value.(*waiter) // the newest
		v.ended, v.bumpedFor = true, pick
		h.remove(v) // takes it out of the index
		close(v.bump)
	}
	return "", true
}

// tooManyForOrg answers a wait when org's agents already have its cap of
// worker slots waiting (org_limits waiting_slots). It names only org.
func tooManyForOrg(w http.ResponseWriter, org string, cap int) {
	w.Header().Set("Retry-After", "60")
	writeErr(w, http.StatusTooManyRequests, fmt.Sprintf("%s's agents already have %s worker slots waiting, the most at once. Ask for work every minute instead, or try again later.", org, orglimits.Thousands(cap)))
}

// waitOrgs are the lower-case organizations of repos (lower-case
// repositories), each once.
func waitOrgs(repos map[string]bool) map[string]bool {
	orgs := make(map[string]bool, 1)
	for repo := range repos {
		if org := orglimits.OrgOf(repo); org != "" {
			orgs[org] = true
		}
	}
	return orgs
}

// orgCase is the lower-case organization org as repos write its owner.
func orgCase(repos []string, org string) string {
	for _, r := range repos {
		if o := orglimits.OrgOf(r); strings.EqualFold(o, org) {
			return o
		}
	}
	return org
}

// spreadWait is d minus up to 20% (never more than asked), so waits don't
// all end together. The spread comes from now, the server's clock
// (s.now()), so a test or the simulator driving it drives the wait too.
func spreadWait(now time.Time, d time.Duration) time.Duration {
	if d <= 0 {
		return d
	}
	off := now.UnixNano() % int64(d/5+1)
	if off < 0 { // a clock before 1970
		off = -off
	}
	return d - time.Duration(off)
}

// heldProblem answers the waits of a worker key whose last silentMax
// confirmed starts never called Mergepace.
const heldProblem = "Your agent isn't calling Mergepace: its last 3 runs never called it. Check that it runs (try mergepace work --once), has network access to Mergepace and uses MERGEPACE_TOKEN. This computer's key gets no work until one of those runs calls Mergepace; once it's fixed, you can also make a new key (mergepace login)."

// StartAckerAs is a start store that also saves the program a worker said
// it runs when it confirms a start (store.DB.AckStartAs, #1800).
type StartAckerAs interface {
	AckStartAs(ctx context.Context, startID, holder, runID, detail, program string, now time.Time) (launcher.Start, bool, error)
}

// ackStart is ws.AckStart keeping program (cut by agentname.Program) with
// the start, where ws can save it; a store that can't confirms it without.
func ackStart(ctx context.Context, ws WorkerStarts, startID, holder, runID, detail, program string, now time.Time) (launcher.Start, bool, error) {
	if p := agentname.Program(program); p != "" {
		if as, ok := ws.(StartAckerAs); ok {
			return as.AckStartAs(ctx, startID, holder, runID, detail, p, now)
		}
	}
	return ws.AckStart(ctx, startID, holder, runID, detail, now)
}

// apiWorkAck confirms a start a worker's wait got: {"start_id": "s-…"}.
// Only the worker key it was answered to, while it is still answered to
// it (also after ackWithin, until the sweep takes it back); the start key
// is made here, once.
func (s *Server) apiWorkAck(w http.ResponseWriter, r *http.Request) {
	c, ok := keyClaims(r)
	if !ok || c.Kind != agenttoken.KindWorker {
		writeErr(w, http.StatusForbidden, msgOnlyComputerKey)
		return
	}
	var req struct {
		StartID string `json:"start_id"`
		// Agent is the program the worker runs ("Codex", "Claude
		// Code"; #1800): outside text, optional, saved with the start
		// for showing only (ackStart).
		Agent string `json:"agent"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<10)
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.StartID == "" {
		writeErr(w, http.StatusUnprocessableEntity, `Send "start_id".`)
		return
	}
	ws := s.workerStarts()
	if ws == nil {
		writeErr(w, http.StatusConflict, "This start isn't offered to this worker (any more): wait for the next one.")
		return
	}
	now := s.Now()
	st, ok, err := ackStart(r.Context(), ws, req.StartID, c.Nonce, "worker-key:"+keyRef(c.Nonce), ackDetail(c.Nonce, s), req.Agent, now)
	if err != nil {
		s.Log.Warn("confirming a start", "start", req.StartID, "err", err)
		w.Header().Set("Retry-After", "2")
		writeErr(w, http.StatusServiceUnavailable, "Couldn't confirm the start. Confirm it again in a few seconds.")
		return
	}
	if !ok {
		writeErr(w, http.StatusConflict, "This start isn't offered to this worker (any more): wait for the next one.")
		return
	}
	if why := s.StartsPausedWhy(st.Repo); why != "" {
		// Paused after the start was answered to this worker: no start key.
		// The start goes back to offered (nothing ran, and this offer
		// doesn't count), so the sweep offers it again once resumed. A
		// store that can't take it back fails it instead (it started
		// nothing, so it frees its place in the budget; once resumed the
		// dispatcher decides again).
		if !s.reofferStart(r.Context(), ws, st, c.Nonce, now) {
			s.failStart(r.Context(), ws, st, "Paused before the worker began it; nothing ran.", now)
		}
		s.hub.mu.Lock()
		delete(s.hub.noAck, c.Nonce) // it confirmed: not the worker's fault
		s.hub.mu.Unlock()
		writeErr(w, http.StatusConflict, why+" This start is off: don't run it. Wait for the next one.")
		return
	}
	var tok string
	var sc agenttoken.Claims
	if st.Role == launcher.RoleRecovery {
		// Never the worker's own role key: a recovery start's key allows
		// only start_info and recovery_answer (#171).
		tok, sc, err = s.recoveryStartKey(r.Context(), recoveryWorkerRepo(c, st.Repo), st)
	} else {
		tok, sc, err = s.Tokens.MakeStartTier(c, st.Repo, st.ID, st.Tier, now)
		if err == nil {
			err = s.Issued.Add(sc, now)
		}
	}
	if err != nil {
		s.Log.Warn("making a confirmed start's key", "repo", st.Repo, "start", st.ID, "err", err)
		s.failStart(r.Context(), ws, st, "The worker that confirmed it couldn't get its start key.", now)
		s.Launch.kick(st.Repo)
		writeErr(w, http.StatusServiceUnavailable, "Couldn't make the start key. Try the next start.")
		return
	}
	h := &s.hub
	h.mu.Lock()
	h.init()
	delete(h.noAck, c.Nonce)
	h.ackedBy.Put(ackKey(st.Repo, st.ID), ackedKey{repo: st.Repo, nonce: c.Nonce})
	ch := h.acks[st.ID]
	h.mu.Unlock()
	if ch != nil {
		st.Holder = c.Nonce
		select {
		case ch <- st: // its Start answers sent at once
		default:
		}
	}
	// rule: why the start was made, as start_info's why.rule says it.
	rule := ""
	if ruleRe.MatchString(st.Rule) {
		rule = st.Rule
	}
	writeJSON(w, http.StatusOK, map[string]any{"token": tok, "start_id": st.ID, "repo": st.Repo, "role": string(st.Role), "tier": st.Tier,
		"reason": launcher.CleanReason(st.Reason), "task": shownRef(st.Task), "pr": st.PR, "rule": rule})
}
