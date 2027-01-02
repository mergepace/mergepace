package web

// Mergepace starts waiting workers directly (#469, #470; docs/design/launch
// "Fewer steps to start agents", "Mergepace starts waiting workers
// directly", "Delivery with acknowledgement"). A worker keeps one request
// open (GET /api/v1/work/wait); the dispatcher starts through a "worker"
// launcher (one per repository, role and tier, made when a worker serving
// them first waits), whose Start records the start as offered and answers
// one waiting worker's wait with it. The worker confirms it (POST
// /api/v1/work/ack), which alone makes the start key. The start's state
// (offered → answered → sent, or failed; launcher/offer.go) is kept in the
// database, so it survives a restart; a sweep every 10 seconds takes back
// answers nobody confirmed (the next waiting worker gets the start, at most
// launcher.MaxOffers times, then it fails, freeing its place in the
// budget) and offers waiting starts to workers that wait. Each server copy
// keeps its own waits in memory; with several copies, workcopies.go counts
// the limits over all of them and passes offers between them
// (LISTEN/NOTIFY, #921).
//
// Slots (#653; design "The agents you need, set up in one step", "4. One
// worker, many slots"): a wait says how many slots its worker has free for
// the key's role (?slots=N, 1 to maxSlots, default 1), and may get up to
// that many offers, each its own start ID, confirmed one by one. A wait
// that answered with offers and still has free slots stays counted as
// waiting for ackWithin after it ended (lingering), so a worker never looks
// empty between two waits: starts offered to it meanwhile are kept for its
// next wait. The limits (waitersPerRepo, waitersMax) count slots.

import (
	"container/list"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/prompts"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/workerstate"
)

const (
	// waitLengthMax is the longest a wait stays open; a server setting
	// (WaitLength) can make it shorter to fit the host's request timeout.
	waitLengthMax = 50 * time.Second
	// ackWithin is how long a worker has to confirm a start its wait got.
	ackWithin = 15 * time.Second
	// sweepEvery is how often answers nobody confirmed are taken back and
	// waiting starts offered again.
	sweepEvery = 10 * time.Second
	// sweepRepos is how many waited-for repositories one sweep reads
	// starts for; the next sweep goes on from there, so a thousand
	// repositories are spread over many sweeps, not read in one burst.
	sweepRepos = 50
	// healthEvery is every how many sweeps the held worker keys are read
	// again.
	healthEvery = 6
	silentFor   = 10 * time.Minute    // a confirmed start with no call in that long is silent
	silentMax   = 3                   // silent starts in a row before a worker key is held
	silentSince = 30 * 24 * time.Hour // starts kept (store.KeepStarts): a held key stays held until one of its runs calls in
	ackedMax    = 10000               // confirmed starts remembered, to clear a hold at once
	waitersMax  = 10000               // slots waiting at once, over every wait of this copy
	// waitersPerRepo is how many slots may wait for one repository at once
	// when nothing says otherwise (perRepoSlots).
	waitersPerRepo = 100
	// waitersPerRepoMax is the most a repository's own cap (workHub.repoSlots)
	// may be.
	waitersPerRepoMax = 10000
	// maxSlots is the most free slots one wait may say it has.
	maxSlots = 8
	// lingerFor is how long a wait that answered with offers keeps its other
	// free slots counted as waiting, until its worker waits again.
	lingerFor = ackWithin
)

// WorkerStarts keeps the states of the starts through waiting-worker
// launchers (store.DB, internal/store/workerstarts.go). The launcher store
// (Server.Launch.Store) implements it when it has a database; without it,
// starts through a waiting worker fail.
type WorkerStarts interface {
	OfferStart(ctx context.Context, repo, startID, tier string, now time.Time) (bool, error)
	AnswerStart(ctx context.Context, repo, startID, holder string, now time.Time) (bool, error)
	AckStart(ctx context.Context, startID, holder, runID, detail string, now time.Time) (launcher.Start, bool, error)
	FailStart(ctx context.Context, repo, startID, detail string, now time.Time) (bool, error)
	ExpireAnswers(ctx context.Context, before time.Time, detail string, now time.Time) ([]launcher.Start, error)
	OfferedStarts(ctx context.Context, repos []string) ([]launcher.Start, error)
	SilentWorkerKeys(ctx context.Context, since, silentBefore time.Time, n int) ([]string, error)
}

// CodeHostKeys reads which worker keys' runs reported the code host's API
// limit (usage end code_host_limit; store.DB.CodeHostLimitedKeys), each
// with until when it gets no work. The launcher store implements it with a
// database; without it, only the reports this server copy saved hold keys.
type CodeHostKeys interface {
	CodeHostLimitedKeys(ctx context.Context, since time.Time) (map[string]time.Time, error)
}

// AccountKeys reads which worker keys confirmed starts, since since, that
// called in as one of logins (lower-case code host logins;
// store.DB.KeysCalledInAs): worker key nonce → the logins. Starts that
// called in with no account (through the API) aren't tied to one.
type AccountKeys interface {
	KeysCalledInAs(ctx context.Context, logins []string, since time.Time) (map[string][]string, error)
}

// workerStarts is the launcher store's start states; nil without a
// database.
func (s *Server) workerStarts() WorkerStarts {
	ws, _ := s.Launch.Store.(WorkerStarts)
	return ws
}

// offer is a start answered to one waiting worker.
type offer struct {
	StartID string `json:"start_id"`
	Repo    string `json:"repo"`
	Role    string `json:"role"`
	Tier    string `json:"tier"`
	Reason  string `json:"reason"`
	Task    string `json:"task,omitempty"`
	PR      int    `json:"pr,omitempty"`
	// PRTasks: for a review start, the tasks its pull request closes
	// (reviewTasks), so a worker whose builder slot took one leaves the
	// offer, unconfirmed, for another worker (#1067).
	PRTasks *[]string `json:"pr_tasks,omitempty"`
}

type waiter struct {
	key   agenttoken.Claims
	tiers map[string]bool
	repos map[string]bool // lower-case repositories its maker may write to
	slots int             // free slots the wait carries (0 counts as 1)
	got   chan *offer     // buffered for slots offers: a send never blocks
	ended bool            // its wait has ended: nothing more is written to got (h.mu)
	// bump is closed when the wait is ended early to make room for an
	// organization under its fair share of the copy (makeRoom); bumpedFor
	// is the organization over its share it ended for (h.mu). bump is nil
	// for a wait that can't be bumped.
	bump      chan struct{}
	bumpedFor string
	// endable: where the wait sits in the hub's index of waits that may end
	// (workHub.endable), by organization; empty when it is in none (h.mu).
	endable map[string]*list.Element
	// The fields below are guarded by h.mu.
	taken int // offers given to this wait (being recorded, or written to got)
	// lingerUntil: the wait ended with offers and free slots left; until
	// then those slots still count as waiting, and starts offered to them
	// are kept in kept for the key's next wait.
	lingerUntil time.Time
	// joinedAt is the wait's ID in the database (store.Wait.Until), zero
	// when it was not recorded there.
	joinedAt time.Time
	kept     []keptStart
	// agentState: the wait says its agent isn't ready (workerstate; ""
	// when it is). Such a wait gets no offer and doesn't count as a
	// connected agent; the Agents screen says why. agentName is the agent
	// adapter it named, when Mergepace knows it ("" otherwise).
	agentState, agentName string
	// agentWhy is the agent's own last words (outside text, cleaned) and
	// agentNext when it is tried again, for one that couldn't work; machine
	// is the computer's name ("" when the worker didn't say).
	agentWhy  string
	agentNext time.Time
	machine   string
	// start is the command that starts the worker again on its computer
	// (workerstate.Start), shown under it on the Agents page (#1798).
	start string
	// agentOff is why its agent gets no work on this server (agentStopped),
	// with agentState workerstate.TurnedOff; "" otherwise.
	agentOff string
}

// ready reports whether the wait's agent is ready to take work.
func (w *waiter) ready() bool { return w.agentState == "" }

// keptStart is a start kept for a lingering wait's next wait; answered is
// true when it is already recorded as answered to that key.
type keptStart struct {
	st       launcher.Start
	answered bool
}

// n is the number of slots the wait carries.
func (w *waiter) n() int { return max(w.slots, 1) }

// free is how many more offers the wait may get (h.mu held).
func (w *waiter) free() int { return w.n() - w.taken - len(w.kept) }

// lingering reports whether w ended and still counts as waiting at now
// (h.mu held).
func (w *waiter) lingering(now time.Time) bool {
	return w.ended && now.Before(w.lingerUntil)
}

type skipUntil struct {
	until  time.Time
	misses int
}

// skipped reports whether key gets no offers at now (h.mu held).
func (h *workHub) skipped(key string, now time.Time) bool {
	s, ok := h.noAck[key]
	return ok && now.Before(s.until)
}

// missed notes that key didn't confirm an offer (h.mu held).
func (h *workHub) missed(key string, now time.Time) {
	if key == "" {
		return
	}
	if h.noAck == nil {
		h.noAck = map[string]skipUntil{}
	}
	s := h.noAck[key]
	s.misses++
	d := min(2*time.Minute<<min(s.misses-1, 4), 30*time.Minute)
	s.until = now.Add(d)
	h.noAck[key] = s
	if len(h.noAck) > waitersMax {
		for k, v := range h.noAck {
			if now.After(v.until) {
				delete(h.noAck, k)
			}
		}
	}
}

type workHub struct {
	mu      sync.Mutex
	waiting map[string]*waiter             // worker key nonce → its open wait
	acks    map[string]chan launcher.Start // start ID → its Start, waiting for the confirmation
	held    map[string]bool                // worker key nonces held for silent starts, or for runs that ended at once (from the database)
	// fastHeld: the keys in held for runs that ended at once (#6509), not
	// for silent starts: they are told another problem (fastHeldProblem).
	fastHeld map[string]bool
	// hostHeld: worker key nonce → until when it gets no offers, because
	// one of its runs reported the code host's API limit (#573). A worker
	// launcher serves every waiting worker of a repository, role and tier,
	// so only the key whose run hit the limit waits, not the launcher. Read
	// from the database with held (at most store's maxCodeHostKeys), and
	// noted at once when this copy saves such a report (hostLimited).
	hostHeld map[string]time.Time
	// hostNoted: worker key nonce → hostSeq when hostLimited last noted
	// it. A read keeps a local hold over the database's answer only when
	// it was noted after the read began; anything older follows the
	// database, so a later report with another end, or an ignored report,
	// lifts the hold at the next read. Bounded like hostHeld.
	hostNoted map[string]uint64
	hostSeq   uint64
	// writes counts each code host account's content-creating requests
	// from webhooks (AccountWritesHeld). acctHeld: worker key nonce →
	// until when it gets no offers, because a start it confirmed in the
	// last day called in as an account whose writes reached the hold
	// (readAccountHeld). Bounded by store's maxAccountKeys.
	writes   github.AccountWrites
	counted  deliveries // the webhook deliveries counted in writes
	acctHeld map[string]time.Time
	// hostRefused: worker key nonce → its last wait refused while the key
	// was held for the code host's limits (it isn't in waiting), for what
	// it serves (hostHeldFor). Only keys still held; at most waitersMax.
	hostRefused map[string]*waiter
	// ackedBy: ackKey (repository and lower-case start ID) → the worker
	// key nonce that confirmed it. Start IDs are unique only per
	// repository, so the key has both. Bounded by ackedMax: the oldest
	// goes when full, grouped by the repository's owner.
	ackedBy *listcache.LRU[string, ackedKey]
	// agents: what each worker key's last wait said of who its agents
	// run as (agentsSeparate or agentsSame; nothing for a worker that
	// doesn't say). Bounded by ackedMax.
	agents *listcache.LRU[string, string]
	// outdated: workers told to update (workversion.go), by key nonce.
	// Bounded by outdatedMax.
	outdated map[string]outdatedWorker
	// left: the workers that stopped waiting, with the command that starts
	// each again, for the Agents page (#1798). Bounded.
	left workerstate.Stops
	// tiers: the strongest task size each worker key's last wait on this
	// copy served, for the Agents tab's machine slots no launcher started
	// (keyTier). Bounded by ackedMax.
	tiers *listcache.LRU[string, string]
	// tierSaved: the tier each worker key's waits last saved with the
	// agents seen (saveWaitTier), so an unchanged one isn't written again.
	tierSaved tierSaves
	rows      map[string]bool // worker launcher rows known to exist
	stopped   bool
	stop      chan struct{} // closed by StopWaits
	// perRepo indexes the open and lingering waits by lower-case
	// repository, so picking a worker walks one repository's waits (at most
	// waitersPerRepo), not all.
	perRepo map[string]map[string]*waiter
	// endable: by lower-case organization, the open waits that may end to
	// make room for another organization (makeRoom): not ended, nothing
	// taken, nothing kept, with a bump channel; oldest first. A wait is in
	// it for each of its organizations, so it holds at most the waits in
	// waiting (waitersMax slots). Kept up by reindex.
	endable map[string]*list.List
	// repoSlots is how many slots may wait for one lower-case repository
	// (perRepoSlots); nil gives waitersPerRepo. WorkerKind sets it from the
	// repository's "Most waiting workers" (repoWaitingMax).
	repoSlots func(repo string) int
	// slotsAll and slotsPerRepo count the slots of the waits in waiting, for
	// the limits (waitersMax, waitersPerRepo).
	slotsAll     int
	slotsPerRepo map[string]int
	// slotsPerOrg counts them per lower-case organization, each wait once
	// however many of the organization's repositories it waits for, for
	// its cap of waiting slots (orglimits.WaitingSlots, Server.orgCaps).
	slotsPerOrg map[string]int
	// endedAnswers: starts answered to a wait that had ended; no worker
	// failed to confirm them, so they don't count as missed. Cleared when
	// it holds waitersMax (the oldest goes first), and an entry older than
	// ackWithin+2*sweepEvery (the start was taken back some other way)
	// no longer counts (endedAnswer).
	endedAnswers *listcache.LRU[string, time.Time]
	// keptFor: start ID → the lingering wait that keeps it, so the sweep
	// (which still sees it offered) doesn't give it again, to that wait or
	// another. Entries go with the wait (remove) or when its next wait
	// takes them.
	keptFor map[string]*waiter
	// sweepCursor: the last repository the sweep read, so the next sweep
	// goes on after it.
	sweepCursor string
	// noAck: worker keys that got an offer and didn't confirm it; they
	// get none until then (2 minutes, doubling to 30), so a worker that
	// never confirms can't make the dispatcher record start after start.
	noAck map[string]skipUntil
	// clashes: worker key nonce → when a wait of it first found the key
	// waiting on another server copy (the database said so). That copy
	// may have just died, so the wait is answered 503; only a clash at
	// least store.CopySeenWithin later (the other copy was seen after the
	// first one, so it is alive) counts as a copied key. When it holds
	// waitersMax the oldest mark goes (listcache.LRU); the sweep drops
	// stale entries.
	clashes *listcache.LRU[string, time.Time]
	sweeps  int
	// heldDue: the last read of the held worker keys found no database,
	// so the next sweep reads them again.
	heldDue bool
	looped  sync.Once
	// jobWanted: requests mode started no sweep loop (WorkerKind), so the
	// sweep is a job on the due-work scheduler; jobAdded: it is registered.
	jobWanted, jobAdded bool
	// share: this copy's link to the other server copies (ShareWaits);
	// nil with one copy.
	share *copyShare
}

// StopWaits answers every open wait 503 and refuses new ones: the server
// is shutting down. Workers come back after Retry-After. The sweep stops.
// With several copies, this copy's waits are removed from the database,
// so its workers can wait on another copy at once.
func (s *Server) StopWaits() {
	h := &s.hub
	h.mu.Lock()
	h.init()
	first := !h.stopped
	if first {
		h.stopped = true
		close(h.stop)
	}
	h.mu.Unlock()
	if first {
		s.dropWaits()
	}
}

// retrySoon answers 503 with a Retry-After spread over 0–30 s, so workers
// don't all come back at once.
func retrySoon(w http.ResponseWriter, msg string) {
	w.Header().Set("Retry-After", fmt.Sprint(time.Now().UnixNano()%31))
	writeErr(w, http.StatusServiceUnavailable, msg)
}

func (h *workHub) init() {
	if h.waiting == nil {
		h.stop = make(chan struct{})
		h.waiting, h.acks = map[string]*waiter{}, map[string]chan launcher.Start{}
		h.held, h.rows = map[string]bool{}, map[string]bool{}
		h.ackedBy = newAckedLRU()
	}
}

// calledIn notes that the run of repo's start startID called Mergepace:
// when its worker key confirmed the start and is held for silent starts,
// the hold ends now (the database says so too by the next health read).
// A start of another repository with the same ID lifts nothing.
func (h *workHub) calledIn(repo, startID string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.ackedBy == nil {
		return
	}
	if a, ok := h.ackedBy.Get(ackKey(repo, startID)); ok {
		delete(h.held, a.nonce)
	}
}

// ackedKey is the worker key that confirmed a start, and the start's
// repository.
type ackedKey struct{ repo, nonce string }

// ackKey is the key of a confirmed start in hub.ackedBy: its repository
// and start ID, lower case (start IDs are unique only per repository).
func ackKey(repo, startID string) string {
	return strings.ToLower(repo) + "\x00" + strings.ToLower(startID)
}

// newAckedLRU is the confirmed starts: at most ackedMax, the oldest goes
// first, and one owner's repositories take at most the whole of it.
func newAckedLRU() *listcache.LRU[string, ackedKey] {
	return listcache.NewLRU[string, ackedKey](ackedMax, ackedMax, func(k string) string {
		repo, _, _ := strings.Cut(k, "\x00")
		owner, _, _ := strings.Cut(repo, "/")
		return owner
	})
}

// hostLimited notes that the run of repo's start startID reported the
// code host's API limit: the worker key that confirmed it on this copy
// gets no offers until then. A start of another repository with the same
// ID holds nothing. The other copies, and this one after a restart, read
// it from the database with the held keys (readHeld). now is the server's
// clock (Server.Now).
func (h *workHub) hostLimited(repo, startID string, until, now time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	a, ok := h.ackedBy.Get(ackKey(repo, startID))
	if !ok || a.nonce == "" {
		return
	}
	key := a.nonce
	if h.hostHeld == nil {
		h.hostHeld = map[string]time.Time{}
	}
	if h.hostNoted == nil {
		h.hostNoted = map[string]uint64{}
	}
	// Without a database that keeps them (CodeHostKeys), nothing else
	// drops the holds that ended: drop them here.
	for k, u := range h.hostHeld {
		if !now.Before(u) {
			delete(h.hostHeld, k)
			delete(h.hostNoted, k)
		}
	}
	if until.After(h.hostHeld[key]) {
		h.hostHeld[key] = until
	}
	h.hostSeq++
	h.hostNoted[key] = h.hostSeq
}

// hostWaits reports whether key gets no offers at now because one of its
// runs hit the code host's API limit, or its account nears the limit on
// new content (h.mu held).
func (h *workHub) hostWaits(key string, now time.Time) bool {
	_, held := h.hostUntil(key, now)
	return held
}

// hostUntil is when key's hold for the code host's limits ends, and
// whether it is held at now (h.mu held).
func (h *workHub) hostUntil(key string, now time.Time) (time.Time, bool) {
	until := h.hostHeld[key]
	if a := h.acctHeld[key]; a.After(until) {
		until = a
	}
	return until, now.Before(until)
}

// hostProblem answers the waits of a worker key held for the code host's
// limits at now, with when it gets work again (with the day when that
// isn't today, as notifications say it).
func hostProblem(until, now time.Time) string {
	return "Your agent hit or came close to GitHub's limit; it gets work again at " + notify.ResetAt(until, now) + ". Nothing to do: this computer's key waits until then."
}

// hostRetryAfter is the Retry-After of a held key's answer: the whole
// seconds until its hold ends, so the worker waits until then rather than
// ask again and again (at least 1).
func hostRetryAfter(until, now time.Time) string {
	return strconv.Itoa(max(int((until.Sub(now)+time.Second-1)/time.Second), 1))
}

// noteHostRefused remembers what the refused wait w of a key held for the
// code host's limits serves, so the dispatcher's hold can name the limit
// when no other worker waits (hostHeldFor). Entries whose hold ended are
// dropped here, and there are at most waitersMax (h.mu held).
func (h *workHub) noteHostRefused(w *waiter, now time.Time) {
	if h.hostRefused == nil {
		h.hostRefused = map[string]*waiter{}
	}
	for k := range h.hostRefused {
		if !h.hostWaits(k, now) {
			delete(h.hostRefused, k)
		}
	}
	if _, ok := h.hostRefused[w.key.Nonce]; !ok && len(h.hostRefused) >= waitersMax {
		return // full: the dispatcher says no worker waits (stricter)
	}
	h.hostRefused[w.key.Nonce] = w
}

// hostHeldFor is when the first worker key serving repo, role and tier
// that is held only for the code host's limits gets work again (held
// true), from the waits open here and the waits refused for that hold
// (h.mu held).
func (h *workHub) hostHeldFor(repo, role, tier string, now time.Time) (time.Time, bool) {
	var first time.Time
	note := func(w *waiter) {
		// As pickLocked, but for the code host's hold.
		if w.free() <= 0 || !w.ready() || !serves(w, repo, role, tier, "") || h.skipped(w.key.Nonce, now) || h.held[w.key.Nonce] {
			return
		}
		if until, held := h.hostUntil(w.key.Nonce, now); held && (first.IsZero() || until.Before(first)) {
			first = until
		}
	}
	for _, w := range h.perRepo[strings.ToLower(repo)] {
		if !w.ended || w.lingering(now) {
			note(w)
		}
	}
	for _, w := range h.hostRefused {
		note(w)
	}
	return first, !first.IsZero()
}

// pickLocked is a waiting worker serving repo, role and tier with a free
// slot that may get an offer now, or nil (h.mu held). An open wait comes
// before a lingering one, which gets the offer only at its next wait.
func (h *workHub) pickLocked(repo, role, tier, launcherID string, now time.Time) *waiter {
	return h.pickExcept(repo, role, tier, launcherID, nil, now)
}

// pickExcept is pickLocked without the waits whose key is in paused (the
// keys a pause holds, workerPauses).
func (h *workHub) pickExcept(repo, role, tier, launcherID string, paused []string, now time.Time) *waiter {
	var later *waiter
	for _, w := range h.perRepo[strings.ToLower(repo)] {
		if slices.Contains(paused, w.key.Nonce) || w.free() <= 0 || !w.ready() || !serves(w, repo, role, tier, launcherID) || h.skipped(w.key.Nonce, now) || h.held[w.key.Nonce] || h.hostWaits(w.key.Nonce, now) {
			continue
		}
		if !w.ended {
			return w
		}
		if later == nil && w.lingering(now) {
			later = w
		}
	}
	return later
}

// pruneLocked drops the waits in repos (lower case; nil: every one) that
// stopped lingering, so their slots no longer count (h.mu held). The
// starts kept for them stay offered in the database: the sweep offers them
// again.
func (h *workHub) pruneLocked(repos map[string]bool, now time.Time) {
	var gone []*waiter
	if repos == nil {
		for _, w := range h.waiting {
			if w.ended && !w.lingering(now) {
				gone = append(gone, w)
			}
		}
	} else {
		for repo := range repos {
			for _, w := range h.perRepo[repo] {
				if w.ended && !w.lingering(now) {
					gone = append(gone, w)
				}
			}
		}
	}
	for _, w := range gone {
		h.remove(w)
	}
}

// workerKind is the launcher kind that starts waiting workers.
type workerKind struct{ s *Server }

// The dispatcher finds these by type assertion: a changed signature must
// not drop them silently.
var (
	_ launcher.Availability = workerKind{}
	_ launcher.HostHeld     = workerKind{}
)

// WorkerKind is the "worker" launcher kind of this server; register it
// with the dispatcher's kinds (cmd/mergepace). It also starts the sweep of
// the starts on their way to a worker, until StopWaits.
func (s *Server) WorkerKind() launcher.Kind {
	s.hub.looped.Do(func() {
		s.hub.mu.Lock()
		s.hub.init()
		if s.hub.repoSlots == nil {
			s.hub.repoSlots = s.repoWaitingMax
		}
		stop := s.hub.stop
		requests := s.requestsMode()
		s.hub.jobWanted = requests
		s.hub.mu.Unlock()
		if requests {
			// No timer (#4895): the sweep is a job the scheduler runs.
			if err := s.registerSweepJob(); err != nil {
				s.Log.Warn("work hub sweep: couldn't register as due work", "err", err)
			}
			return
		}
		go s.sweepLoop(stop)
	})
	return workerKind{s}
}

func (workerKind) Name() string { return launcher.KindWorker }
func (workerKind) CheckURL(string) error {
	return fmt.Errorf("worker launchers are made by Mergepace when a worker waits (mergepace work); they can't be added")
}
func (workerKind) PastedSecret() bool { return false }
func (workerKind) HourlyLimit() int   { return 0 }

// serves reports whether waiting worker w serves a start in repo, role
// and tier through launcher launcherID. A recovery start (#171) goes to a
// worker of any role, but only through the worker launcher it was made
// through (its connection: that worker's role and tier on repo).
func serves(w *waiter, repo, role, tier, launcherID string) bool {
	if role == string(launcher.RoleRecovery) {
		return launcherID != "" && w.tiers[tier] && w.repos[strings.ToLower(repo)] && workerRowID(repo, w.key.Role, tier) == launcherID
	}
	return w.key.Role == role && w.tiers[tier] && w.repos[strings.ToLower(repo)]
}

// Available reports whether a worker serving repo, role and tier waits,
// on this server copy or another.
func (k workerKind) Available(repo string, role launcher.Role, tier string) bool {
	paused, ok := k.s.workerPauses(repo)
	if !ok {
		return false // the pause can't be read: fail closed
	}
	h := &k.s.hub
	h.mu.Lock()
	h.init()
	here := h.pickExcept(repo, string(role), tier, "", paused, k.s.Now()) != nil
	h.mu.Unlock()
	return here || k.s.waitsElsewhere(context.Background(), repo, string(role), tier, paused)
}

// HeldUntil reports, when no worker serving repo, role and tier is
// available, whether one is held only for the code host's limits (its run
// hit them, or its account came close to the limit on new content), and
// until when the first of them is: the dispatcher's hold then names the
// limit and its reset rather than that no worker waits. It knows the keys
// whose waits came to this server copy.
func (k workerKind) HeldUntil(repo string, role launcher.Role, tier string) (time.Time, bool) {
	h := &k.s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	h.init()
	return h.hostHeldFor(repo, string(role), tier, k.s.Now())
}

// Start records the start as offered and answers a waiting worker's wait
// with it. It waits for that worker's confirmation while ctx lasts (only
// to answer sent at once); without one, the start is pending and the
// confirmation or the sweep ends it as sent or failed.
func (k workerKind) Start(ctx context.Context, l launcher.Launcher, _ string, req launcher.Request) (launcher.Outcome, error) {
	s, h := k.s, &k.s.hub
	ws := s.workerStarts()
	if ws == nil {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: "This server has no database, so it can't start waiting workers: set DATABASE_URL."}, nil
	}
	// The worker launcher's tier: the start goes to a worker serving it
	// (the dispatcher picked it: the task's tier or the nearest above).
	tier := launcher.TierOf(l)
	paused, readable := s.workerPauses(req.Repo)
	if !readable {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: pauseUnreadDetail}, nil
	}
	h.mu.Lock()
	h.init()
	anyone := h.pickExcept(req.Repo, string(req.Role), tier, l.ID, paused, s.Now()) != nil
	h.mu.Unlock()
	if !anyone {
		// Another copy's workers: a recovery start goes to a worker of
		// the launcher's own role.
		role := req.Role
		if role == launcher.RoleRecovery {
			role = l.Role
		}
		anyone = s.waitsElsewhere(ctx, req.Repo, string(role), tier, paused)
	}
	if !anyone {
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: h.noWorkerDetail(req.Repo, string(req.Role), tier, l.ID, paused, s.Now())}, nil
	}
	ok, err := ws.OfferStart(ctx, req.Repo, req.StartID, tier, s.Now())
	if err != nil || !ok {
		if err != nil {
			s.Log.Warn("offering a start to waiting workers", "repo", req.Repo, "start", req.StartID, "err", err)
		}
		return launcher.Outcome{Result: launcher.ResultFailed, Detail: "Couldn't record the start for waiting workers; the next run tries again."}, nil
	}
	acked := make(chan launcher.Start, 1)
	h.mu.Lock()
	h.acks[req.StartID] = acked
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		delete(h.acks, req.StartID)
		h.mu.Unlock()
	}()
	// To a wait here, or else to the other server copies.
	s.offerOrNotify(ctx, ws, launcher.Start{ID: req.StartID, Repo: req.Repo, LauncherID: l.ID, Role: req.Role, Reason: req.Reason,
		Task: req.Task, PR: req.PR, Tier: tier, Offer: launcher.OfferOffered})
	select {
	case st := <-acked:
		return launcher.Outcome{Result: launcher.ResultSent, RunID: "worker-key:" + keyRef(st.Holder), Detail: ackDetail(st.Holder, s)}, nil
	case <-ctx.Done():
		return launcher.Outcome{Result: launcher.ResultPending, Detail: "Offered to a waiting worker; Mergepace offers it on until one confirms it, or it fails."}, nil
	}
}

// keyRef is the first 8 characters of a worker key's nonce, for a run ID.
func keyRef(nonce string) string {
	if len(nonce) > 8 {
		return nonce[:8]
	}
	return nonce
}

// ackDetail is the outcome of a start the worker key nonce confirmed,
// with who its agents run as when its last wait said so. Display only: it
// reads the key from memory (Registry.Held; its wait just checked it),
// never the database.
func ackDetail(nonce string, s *Server) string {
	by := "this server"
	if t, ok := s.Issued.Held(nonce); ok && t.By != "" {
		by = t.By
	}
	s.hub.mu.Lock()
	agents := s.hub.agentsOf(nonce)
	s.hub.mu.Unlock()
	switch agents {
	case agentsSeparate:
		return "A waiting worker of " + by + " took it. Its agents run as separate users that can't read its keys."
	case agentsSame:
		return "A waiting worker of " + by + " took it. Its agents run as the worker's own user, so they could read its keys."
	}
	return "A waiting worker of " + by + " took it."
}

// offerStart gives st to one waiting worker serving it, and says whether
// it did. An open wait gets it at once, claimed in the database first
// (offered → answered); a lingering wait keeps it for the key's next wait.
// With no such worker, or when another took it, st stays as it is. While
// st's repository holds its starts (everything paused, or starts paused)
// it is given to nobody and stays offered: the sweep offers it again once
// they're resumed.
func (s *Server) offerStart(ctx context.Context, ws WorkerStarts, st launcher.Start) bool {
	if s.StartsPaused(st.Repo) {
		return false
	}
	// A repository its organization's cap refuses gets no start offered.
	if code, _ := s.checkOrgRepo(ctx, st.Repo); code != 0 {
		return false
	}
	paused, readable := s.workerPauses(st.Repo) // read before h.mu is held
	if !readable {
		return false
	}
	h := &s.hub
	h.mu.Lock()
	h.init()
	if k := h.keptFor[st.ID]; k != nil && h.waiting[k.key.Nonce] == k && k.lingering(s.Now()) && !h.hostWaits(k.key.Nonce, s.Now()) {
		// Already kept for a lingering wait: it stays that wait's, unless
		// that key is held for the code host's limit since (then it goes
		// to another worker).
		h.mu.Unlock()
		return true
	}
	w := h.pickExcept(st.Repo, string(st.Role), st.Tier, st.LauncherID, paused, s.Now())
	if w == nil {
		h.mu.Unlock()
		return false
	}
	if w.ended {
		// Lingering: its worker waits again at once and gets it then. Until
		// then it stays offered, so if the worker doesn't come back the
		// sweep offers it to another.
		h.keep(w, keptStart{st: st})
		h.mu.Unlock()
		return true
	}
	w.taken++ // nobody else gives this slot meanwhile
	h.reindex(w)
	h.mu.Unlock()
	return s.deliver(ctx, ws, w, st, false)
}

// deliver records st as answered to w's key (unless answered says it
// already is) and writes it to w's wait; w.taken already counts it. It
// says whether st is now answered to that key.
func (s *Server) deliver(ctx context.Context, ws WorkerStarts, w *waiter, st launcher.Start, answered bool) bool {
	h := &s.hub
	tasks := s.reviewTasks(ctx, st) // read before h.mu is held
	if !answered {
		ok, err := ws.AnswerStart(ctx, st.Repo, st.ID, w.key.Nonce, s.Now())
		if err != nil || !ok {
			if err != nil {
				s.Log.Warn("answering a waiting worker", "repo", st.Repo, "start", st.ID, "err", err)
			}
			h.mu.Lock()
			w.taken--
			h.reindex(w)
			h.mu.Unlock()
			return false
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if w.ended {
		// Its wait ended meanwhile: no confirmation comes from this wait.
		// A lingering wait keeps it for the key's next wait; otherwise the
		// sweep offers it again. Either way the worker didn't fail to
		// confirm, so the sweep doesn't count it as missed.
		h.endedAnswerLRU().Put(st.ID, s.Now())
		w.taken--
		h.reindex(w)
		if h.waiting[w.key.Nonce] == w && w.lingering(s.Now()) {
			h.keep(w, keptStart{st: st, answered: true})
		}
		return true
	}
	if answered {
		h.endedAnswerLRU().Delete(st.ID) // it reaches the worker after all
	}
	w.got <- &offer{StartID: st.ID, Repo: st.Repo, Role: string(st.Role), Tier: st.Tier,
		Reason: launcher.CleanReason(st.Reason), Task: shownRef(st.Task), PR: st.PR, PRTasks: tasks} // at most w.n() sends: never blocks
	return true
}

// shownRef is ref when it is written like a task ref (as start_info shows
// why.task), "" otherwise: the offer and the ack never carry free text.
func shownRef(ref string) string {
	if prompts.IsTaskRef(ref) {
		return ref
	}
	return ""
}

// StartReofferer is a WorkerStarts that can take a start back from the
// worker it was answered or confirmed to (store.DB.ReofferStart).
type StartReofferer interface {
	ReofferStart(ctx context.Context, repo, startID, holder string, now time.Time) (bool, error)
}

// reofferStart takes st back from the worker key holder, offered again
// with its outcome pending, and says whether it did: false without a
// store that can, or when the store refuses (then the caller fails st).
func (s *Server) reofferStart(ctx context.Context, ws WorkerStarts, st launcher.Start, holder string, now time.Time) bool {
	ro, ok := ws.(StartReofferer)
	if !ok {
		return false
	}
	ok, err := ro.ReofferStart(context.WithoutCancel(ctx), st.Repo, st.ID, holder, now)
	if err != nil {
		s.Log.Warn("offering a start again", "repo", st.Repo, "start", st.ID, "err", err)
		return false
	}
	return ok
}

// failStartTries is how many times failStart records a confirmed start
// that ran nothing as failed: left sent, it would count in the day's
// budget although nothing ran.
const failStartTries = 3

// failStart records the confirmed start st, that the worker was told not
// to run, as failed with detail, trying again after a short wait when the
// database refuses (even if the request is gone), until the server shuts
// down (StopWaits).
func (s *Server) failStart(ctx context.Context, ws WorkerStarts, st launcher.Start, detail string, now time.Time) {
	ctx = context.WithoutCancel(ctx)
	h := &s.hub
	h.mu.Lock()
	h.init()
	stop := h.stop
	h.mu.Unlock()
	for try := 1; ; try++ {
		_, err := ws.FailStart(ctx, st.Repo, st.ID, detail, now)
		if err == nil {
			return
		}
		if try == failStartTries {
			s.Log.Warn("recording a start as failed", "repo", st.Repo, "start", st.ID, "tries", try, "err", err)
			return
		}
		t := time.NewTimer(time.Duration(try) * 50 * time.Millisecond)
		select {
		case <-t.C:
		case <-stop:
			t.Stop()
			s.Log.Warn("recording a start as failed: the server is shutting down", "repo", st.Repo, "start", st.ID, "tries", try, "err", err)
			return
		}
	}
}

// keep keeps st for the lingering wait w's next wait, once (h.mu held).
func (h *workHub) keep(w *waiter, k keptStart) {
	if h.keptFor[k.st.ID] == w {
		return
	}
	if h.keptFor == nil {
		h.keptFor = map[string]*waiter{}
	}
	h.keptFor[k.st.ID] = w
	w.kept = append(w.kept, k)
	h.reindex(w)
}

// add and remove keep waiting, perRepo and the slot counts together (h.mu
// held).
func (h *workHub) add(w *waiter) {
	if h.perRepo == nil {
		h.perRepo = map[string]map[string]*waiter{}
	}
	if h.slotsPerRepo == nil {
		h.slotsPerRepo = map[string]int{}
	}
	if h.slotsPerOrg == nil {
		h.slotsPerOrg = map[string]int{}
	}
	if old := h.waiting[w.key.Nonce]; old != nil {
		h.remove(old)
	}
	h.waiting[w.key.Nonce] = w
	h.noteTier(w)
	h.slotsAll += w.n()
	for repo := range w.repos {
		h.slotsPerRepo[repo] += w.n()
		if h.perRepo[repo] == nil {
			h.perRepo[repo] = map[string]*waiter{}
		}
		h.perRepo[repo][w.key.Nonce] = w
	}
	for org := range waitOrgs(w.repos) {
		h.slotsPerOrg[org] += w.n()
	}
	h.reindex(w)
}

// canEnd reports whether makeRoom may end w (h.mu held).
func (w *waiter) canEnd() bool {
	return !w.ended && w.taken == 0 && len(w.kept) == 0 && w.bump != nil
}

// reindex puts w in the index of waits that may end (h.endable) when it is
// one of the hub's waits and canEnd, and takes it out otherwise. Call it
// wherever ended, taken, kept or membership of waiting changes (h.mu held).
func (h *workHub) reindex(w *waiter) {
	want := h.waiting[w.key.Nonce] == w && w.canEnd()
	if !want {
		for org, e := range w.endable {
			l := h.endable[org]
			l.Remove(e)
			if l.Len() == 0 {
				delete(h.endable, org)
			}
		}
		w.endable = nil
		return
	}
	if w.endable != nil {
		return
	}
	if h.endable == nil {
		h.endable = map[string]*list.List{}
	}
	w.endable = map[string]*list.Element{}
	for org := range waitOrgs(w.repos) {
		if h.endable[org] == nil {
			h.endable[org] = list.New()
		}
		w.endable[org] = h.endable[org].PushBack(w)
	}
}

// tightestRepoSlots is the smallest perRepoSlots of repos: the database
// counts one cap for a whole wait, so the strictest repository's cap is
// the one it applies (never looser than any repository's own).
func (h *workHub) tightestRepoSlots(repos []string) int {
	n := waitersPerRepoMax
	for _, r := range repos {
		n = min(n, h.perRepoSlots(r))
	}
	return n
}

// perRepoSlots is how many slots may wait for repo (lower-case) at once:
// its own cap when repoSlots gives one from 1 to waitersPerRepoMax, else
// waitersPerRepo (a number Mergepace can't read keeps today's value).
func (h *workHub) perRepoSlots(repo string) int {
	if h.repoSlots != nil {
		if n := h.repoSlots(repo); n >= 1 && n <= waitersPerRepoMax {
			return n
		}
	}
	return waitersPerRepo
}

func (h *workHub) remove(w *waiter) {
	if h.waiting[w.key.Nonce] != w {
		return
	}
	delete(h.waiting, w.key.Nonce)
	h.reindex(w)
	h.slotsAll -= w.n()
	for _, k := range w.kept {
		if h.keptFor[k.st.ID] == w {
			delete(h.keptFor, k.st.ID)
		}
	}
	for repo := range w.repos {
		if h.slotsPerRepo[repo] -= w.n(); h.slotsPerRepo[repo] <= 0 {
			delete(h.slotsPerRepo, repo)
		}
		delete(h.perRepo[repo], w.key.Nonce)
		if len(h.perRepo[repo]) == 0 {
			delete(h.perRepo, repo)
		}
	}
	for org := range waitOrgs(w.repos) {
		if h.slotsPerOrg[org] -= w.n(); h.slotsPerOrg[org] <= 0 {
			delete(h.slotsPerOrg, org)
		}
	}
}

// effectiveLevels is the repository's settings in force, read from what is
// kept in memory only: no database or code host read, so it is safe where
// a lock is held (the work hub's). ok is false when they aren't kept yet
// (a restart, or a repository not read since): callers then keep today's
// behaviour.
func (s *Server) effectiveLevels(repo string) (levels.Effective, bool) {
	s.levels.mu.Lock()
	o, ok := s.levels.ownerCache().Get(strings.ToLower(repo))
	s.levels.mu.Unlock()
	if !ok {
		return levels.Effective{}, false
	}
	lr, ok := s.levels.cache.Get(store.RepoKey(o.repo.Host, o.repo.RepoID))
	if !ok {
		return levels.Effective{}, false
	}
	return lr.eff, true
}

// repoWaitingMax is the repository's "Most waiting workers" in force
// (workHub.repoSlots), or 0 (the default, waitersPerRepo) when it isn't
// known. A value out of range is read as not known too, so a number
// Mergepace can't use never raises the cap.
func (s *Server) repoWaitingMax(repo string) int {
	eff, ok := s.effectiveLevels(repo)
	if !ok {
		return 0
	}
	if n, _ := eff.Get(levels.MaxWaiting).Value.(int); n >= settings.MinMaxWaiting && n <= settings.MaxMaxWaiting {
		return n
	}
	return 0
}

// RepoOpenTasksMax is the repository's "Most open tasks" in force
// (route.Builtin.MaxOpen), or 0 (the default, 1,000) when its settings
// can't be read: today's behaviour. It reads from what is kept (the code
// host is never asked), and from the database when the settings aren't
// kept yet.
func (s *Server) RepoOpenTasksMax(repo string) int {
	eff, ok := s.effectiveLevels(repo)
	if !ok {
		ctx, cancel := context.WithTimeout(keptIDsOnly(context.Background()), pageWait(levelsReadWait))
		defer cancel()
		lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
		if err != nil || lv == nil {
			return 0
		}
		eff = lv.eff
	}
	if n, _ := eff.Get(levels.MaxOpenTasks).Value.(int); n >= settings.MinMaxOpenTasks && n <= settings.MaxMaxOpenTasks {
		return n
	}
	return 0
}

// Waiting workers whose agent is paused on Agents get no start (#41).

// pauseUnreadDetail is the outcome of a start while a repository's pauses
// can't be read: nothing is offered (fail closed).
const pauseUnreadDetail = "Mergepace couldn't check whether the waiting workers are paused, so it offered the start to none. It tries again on the next run."

// workerPauses are the access keys a pause on Agents holds in repo (by the
// agent's name once it saved its key, or by the key), read from the saved
// settings with no call to the code host, so every server copy sees a pause
// or a resume at once. ok is false when the settings can't be read: the
// caller then offers nothing.
func (s *Server) workerPauses(repo string) (keys []string, ok bool) {
	_, st, err := s.pauseChecked(repo)
	if err != nil {
		return nil, false
	}
	return pausedKeys(st), true
}

// pausedKeys are the saved access keys of the agents st has paused. A pause
// by name with no saved key holds no worker yet: a wait carries only its key.
func pausedKeys(st settings.Settings) (keys []string) {
	for _, p := range st.PausedAgents {
		if p.Key != "" && !slices.Contains(keys, p.Key) {
			keys = append(keys, p.Key)
		}
	}
	return keys
}

// noWorkerDetail is the reason no worker took a start: it names the pause
// when a paused agent's worker would have served it.
func (h *workHub) noWorkerDetail(repo, role, tier, launcherID string, paused []string, now time.Time) string {
	if len(paused) > 0 {
		h.mu.Lock()
		h.init()
		n := h.pickExcept(repo, role, tier, launcherID, nil, now)
		h.mu.Unlock()
		if n != nil {
			return "The worker waiting for it is paused on Agents in Mergepace, so it got no start. Someone with write access resumes it there."
		}
	}
	return "No worker serving it was waiting."
}
