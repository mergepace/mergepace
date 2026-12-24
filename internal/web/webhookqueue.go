package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/store"
)

// The webhook work that reads the code host apart from the delivery (a
// default-branch result, a re-run's flaky jobs, a pull request's files
// outside its task's Paths) goes through one small queue per server
// instead of a goroutine each: a burst of check_run, check_suite and
// workflow deliveries otherwise starts as many reads, which pile up
// behind the per-installation call limit (github.Client's maxAtOnce)
// and hold memory and CPU while they wait.
const (
	// webhookWorkers is how many of those reads run at once.
	webhookWorkers = 4
	// webhookQueued is how many may wait; past it the oldest is dropped
	// (the next event about it tries again).
	webhookQueued = 100
)

// workQueue runs work by key on at most workers goroutines. Work whose key
// is already waiting replaces it (the newest delivery says the most);
// work whose key is running is dropped, or with again kept to run once
// more after it (at most one), so a result that came in during the read
// isn't lost. Every piece of work accepted is counted on wg until it has
// run or been dropped.
type workQueue struct {
	workers, max int
	wg           *sync.WaitGroup
	log          *slog.Logger
	// spawn starts a worker; go f() unless a test sets it.
	spawn func(f func())
	// inline, when it says so, runs work at once on the caller's
	// goroutine instead (requests mode with a store for webhook work:
	// work left for a worker would stall once the reply is finished).
	inline func() bool

	mu      sync.Mutex
	items   map[string]*workItem // waiting or running, by key
	order   []string             // the keys waiting, oldest first
	running int                  // workers started and not yet ended
}

type workItem struct {
	run     func()
	waiting bool
	next    func() // to run again after the running one (nil: none)
}

func newWorkQueue(workers, max int, wg *sync.WaitGroup, log *slog.Logger) *workQueue {
	return &workQueue{workers: workers, max: max, wg: wg, log: log, items: map[string]*workItem{},
		spawn: func(f func()) { go f() }}
}

// add queues run under key; again says what to do when key is running
// (see workQueue). It says whether run was taken (queued, merged or kept
// to run again).
func (q *workQueue) add(key string, again bool, run func()) bool {
	if q.inline != nil && q.inline() {
		q.wg.Add(1)
		defer q.wg.Done()
		q.runOne(run)
		return true
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if it, ok := q.items[key]; ok {
		switch {
		case it.waiting:
			it.run = run
		case again:
			if it.next == nil {
				q.wg.Add(1)
			}
			it.next = run
		default:
			return false
		}
		return true
	}
	q.wg.Add(1)
	q.items[key] = &workItem{run: run}
	q.push(key)
	if q.running < q.workers {
		q.running++
		q.spawn(q.work)
	}
	return true
}

// push puts key's item at the end of the queue, dropping the oldest when
// the queue is full. q.mu is held.
func (q *workQueue) push(key string) {
	if len(q.order) >= q.max {
		old := q.order[0]
		q.order = q.order[1:]
		delete(q.items, old)
		q.wg.Done()
		if q.log != nil {
			q.log.Warn("webhook: too much work waiting; dropped the oldest, the next event about it tries again", "work", old, "waiting", q.max)
		}
	}
	q.items[key].waiting = true
	q.order = append(q.order, key)
}

// work runs queued work until none is left.
func (q *workQueue) work() {
	for {
		q.mu.Lock()
		if len(q.order) == 0 {
			q.running--
			q.mu.Unlock()
			return
		}
		key := q.order[0]
		q.order = q.order[1:]
		it := q.items[key]
		it.waiting = false
		run := it.run
		q.mu.Unlock()

		q.runOne(run)

		q.mu.Lock()
		if it.next != nil {
			it.run, it.next = it.next, nil
			q.push(key)
		} else {
			delete(q.items, key)
		}
		q.mu.Unlock()
		q.wg.Done()
	}
}

// runOne runs one piece of work; a panic in it is logged and doesn't end
// the worker or the server.
func (q *workQueue) runOne(run func()) {
	defer func() {
		if r := recover(); r != nil && q.log != nil {
			q.log.Error("webhook: work apart from the delivery failed", "panic", r)
		}
	}()
	run()
}

var webhookWorkOf sync.Map // *Server → *workQueue

// webhookWork is the server's queue for webhook work that reads the code
// host; mainFollowing counts what it holds.
func (s *Server) webhookWork() *workQueue {
	if v, ok := webhookWorkOf.Load(s); ok {
		return v.(*workQueue)
	}
	q := newWorkQueue(webhookWorkers, webhookQueued, s.mainFollowing(), s.Log)
	q.inline = func() bool { return s.hookSetupNow() != nil }
	v, _ := webhookWorkOf.LoadOrStore(s, q)
	return v.(*workQueue)
}

// Webhook work in requests mode (#4907, part 10 of #4895). A host that
// bills per request takes the CPU away once a reply is finished, so work
// left for after it (the queue above, a follow-up's timer) would stall.
// With a store for it (UseWebhookWork), a delivery in requests mode does
// its work inside the request instead, within webhookWorkBudget of its
// arrival, and replies after it; what the budget leaves, and follow-ups
// due later, are saved (store.WebhookWork, keyed as the queue above keys
// them, so a newer delivery replaces the one waiting) for the due-work job
// webhookJobName, which runs them at the next tick or request. Each piece
// of work is a hookWork: its key and kind, and the facts it reads, which
// alone are saved (never a secret or the delivery's body). In always mode,
// or without a store, the work goes through the queue above and
// afterFunc as before.
const (
	// webhookWorkBudget is how long after a delivery arrives its work may
	// start inside the request: room under GitHub's 10 seconds.
	webhookWorkBudget = 7 * time.Second
	// webhookReplyBy is when work started inside the request is cut
	// short; work cut short is saved, to run again.
	webhookReplyBy = 9 * time.Second
	// webhookWorkKept is how long saved work may wait: older work is
	// dropped (the next event about it reads afresh).
	webhookWorkKept = 24 * time.Hour
	// webhookJobMost and webhookJobBudget bound one run of the due-work
	// job: the saved work it reads, and how long it starts new work (a
	// request's slice runs it too, so it stays short). What is left runs
	// at the next tick or request.
	webhookJobMost   = 20
	webhookJobBudget = 2 * time.Second
	// webhookSaveWait bounds saving or dropping one piece of work.
	webhookSaveWait = 5 * time.Second
)

// webhookJobName names the due-work job that runs saved webhook work, and
// its saved row: keep it the same between versions.
const webhookJobName = "webhook work"

// WebhookWorkStore keeps webhook work for later (UseWebhookWork):
// *store.DB once the database is up.
type WebhookWorkStore interface {
	SaveWebhookWork(ctx context.Context, w store.WebhookWork, most int) (dropped int64, err error)
	DueWebhookWork(ctx context.Context, now time.Time, n int) ([]store.WebhookWork, error)
	DoneWebhookWork(ctx context.Context, repo, key string, version int64) (bool, error)
	NextWebhookWork(ctx context.Context) (time.Time, bool, error)
	DropOldWebhookWork(ctx context.Context, before time.Time) (int64, error)
}

var _ WebhookWorkStore = (*store.DB)(nil)

// hookSetup is a server's store for webhook work and its budget.
type hookSetup struct {
	st     WebhookWorkStore
	budget time.Duration
}

var hookSetupOf sync.Map // *Server → *hookSetup

// UseWebhookWork gives the server a store for webhook work, so that in
// requests mode a delivery finishes its work inside the request and saves
// the rest, and registers the job that runs what is saved on the due-work
// scheduler: call it once, after UseDueWork and before serving. Without
// it, webhook work runs apart from the delivery, as in always mode.
func (s *Server) UseWebhookWork(st WebhookWorkStore) error {
	if st == nil {
		return nil
	}
	hookSetupOf.Store(s, &hookSetup{st: st, budget: webhookWorkBudget})
	if s.Due == nil {
		return nil
	}
	return s.Due.Register(duework.Job{Name: webhookJobName, Run: s.runSavedHookWork})
}

// hookSetupNow is the server's webhook work store while it is in requests
// mode; nil otherwise, or without one.
func (s *Server) hookSetupNow() *hookSetup {
	if !s.requestsMode() {
		return nil
	}
	if v, ok := hookSetupOf.Load(s); ok {
		return v.(*hookSetup)
	}
	return nil
}

// hookFacts is what a kind of webhook work reads: saved as JSON, and run
// for a repository.
type hookFacts interface {
	run(ctx context.Context, s *Server, repo string)
}

// hookKinds makes the empty facts of each kind of webhook work, to read
// saved work into. A saved kind not listed is dropped.
var hookKinds = map[string]func() hookFacts{
	"main":    func() hookFacts { return &mainFacts{} },
	"flaky":   func() hookFacts { return &flakyFacts{} },
	"rerunpr": func() hookFacts { return &stoppedPullFacts{} },
	"outside": func() hookFacts { return &outsideFacts{} },
	"kick":    func() hookFacts { return &kickFacts{} },
	"tasks":   func() hookFacts { return &tasksFacts{} },
	"asked":   func() hookFacts { return &askedFacts{} },
}

// hookWork is one piece of webhook work: its repository (as the delivery
// names it), key and kind, again as workQueue.add takes it, the facts it
// reads, and how long after now it is due (a follow-up; 0: now).
type hookWork struct {
	Repo  string
	Key   string
	Kind  string
	Again bool
	Facts hookFacts
	Wait  time.Duration
}

// savedHook is what a saved row's facts hold: the repository as the
// delivery named it (the row's is lower case) and the work's own facts.
type savedHook struct {
	Repo  string          `json:"repo"`
	Facts json.RawMessage `json:"facts"`
}

// hookCtx is the context webhook work runs in: its calls count as the
// webhook's, for at most mainRunWait.
func hookCtx(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(integration.WithCaller(parent, "webhook"), mainRunWait)
}

// addHookWork does w apart from the delivery in always mode (the queue,
// or afterFunc for a follow-up); in requests mode it joins the delivery's
// batch, to run before the reply, or, due later or outside a delivery, is
// saved for the due-work job.
func (s *Server) addHookWork(ctx context.Context, w hookWork) {
	if s.hookSetupNow() == nil {
		run := func() {
			ctx, cancel := hookCtx(context.Background())
			defer cancel()
			w.Facts.run(ctx, s, w.Repo)
		}
		if w.Wait > 0 {
			afterFunc(w.Wait, run)
			return
		}
		s.webhookWork().add(w.Key, w.Again, run)
		return
	}
	if b := hookBatchOf(ctx); b != nil && w.Wait <= 0 {
		b.add(w)
		return
	}
	s.saveHookWork(ctx, w)
}

// hookBatch is one delivery's webhook work in requests mode, run before
// its reply (finishHookBatch).
type hookBatch struct {
	arrived time.Time
	mu      sync.Mutex
	items   []hookWork // by key, oldest first
}

type hookBatchKey struct{}

func hookBatchOf(ctx context.Context) *hookBatch {
	b, _ := ctx.Value(hookBatchKey{}).(*hookBatch)
	return b
}

// add puts w in the batch; work under a key already in it replaces it
// (the newest says the most). The batch holds at most webhookQueued.
func (b *hookBatch) add(w hookWork) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for i := range b.items {
		if b.items[i].Key == w.Key {
			b.items[i] = w
			return
		}
	}
	if len(b.items) >= webhookQueued {
		b.items = b.items[1:]
	}
	b.items = append(b.items, w)
}

// next takes the batch's oldest work; ok is false when none is left.
func (b *hookBatch) next() (w hookWork, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.items) == 0 {
		return hookWork{}, false
	}
	w, b.items = b.items[0], b.items[1:]
	return w, true
}

// startHookBatch starts, in requests mode with a store, the batch of a
// delivery that arrived at arrived: its work runs, and then its reply is
// sent, when the returned finish is called; w and r are the ones to use
// until then. Otherwise it changes nothing.
func (s *Server) startHookBatch(w http.ResponseWriter, r *http.Request, arrived time.Time) (http.ResponseWriter, *http.Request, func()) {
	if s.hookSetupNow() == nil {
		return w, r, func() {}
	}
	b := &hookBatch{arrived: arrived}
	held := &heldReply{to: w}
	r = r.WithContext(context.WithValue(r.Context(), hookBatchKey{}, b))
	return held, r, func() {
		s.finishHookBatch(r.Context(), b)
		held.send()
	}
}

// finishHookBatch runs b's work, oldest first, while the delivery is
// within its budget; work left when it runs out, and work cut short at
// webhookReplyBy, is saved for the due-work job. Work done here drops
// any saved under its key: this newer delivery did it.
func (s *Server) finishHookBatch(ctx context.Context, b *hookBatch) {
	h := s.hookSetupNow()
	if h == nil {
		return
	}
	for {
		w, ok := b.next()
		if !ok {
			return
		}
		took := s.Now().Sub(b.arrived)
		if took >= h.budget {
			s.saveHookWork(ctx, w)
			continue
		}
		wctx, cancel := hookCtx(context.WithoutCancel(ctx))
		wctx, cut := context.WithTimeout(wctx, webhookReplyBy-took)
		w.Facts.run(wctx, s, w.Repo)
		short := wctx.Err() != nil
		cut()
		cancel()
		if short {
			s.saveHookWork(ctx, w)
			continue
		}
		s.dropSavedHook(ctx, w.Repo, w.Key, 0)
	}
}

// saveHookWork saves w for the due-work job and wakes it. Work that can't
// be saved is dropped (the next event about it tries again), as the full
// queue drops it.
func (s *Server) saveHookWork(ctx context.Context, w hookWork) {
	h := s.hookSetupNow()
	if h == nil {
		return
	}
	facts, err := json.Marshal(w.Facts)
	if err == nil {
		facts, err = json.Marshal(savedHook{Repo: w.Repo, Facts: facts})
	}
	if err != nil {
		s.Log.Warn("webhook: couldn't save work for later; the next event about it tries again", "work", w.Key, "err", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookSaveWait)
	defer cancel()
	now := s.Now()
	dropped, err := h.st.SaveWebhookWork(ctx, store.WebhookWork{Repo: w.Repo, Key: w.Key, Kind: w.Kind, Facts: facts, Due: now.Add(max(w.Wait, 0)), Added: now}, webhookQueued)
	if err != nil {
		s.Log.Warn("webhook: couldn't save work for later; the next event about it tries again", "work", w.Key, "err", err)
		return
	}
	if dropped > 0 {
		s.Log.Warn("webhook: too much work waiting; dropped the oldest, the next event about it tries again", "repo", w.Repo, "dropped", dropped, "waiting", webhookQueued)
	}
	if s.Due != nil {
		if err := s.Due.Wake(ctx, webhookJobName, ""); err != nil {
			s.Log.Warn("webhook: saved work for later, but couldn't wake its job; it runs at its next turn", "err", err)
		}
	}
}

// dropSavedHook deletes the saved work under repo and key at version (0:
// whatever its version).
func (s *Server) dropSavedHook(ctx context.Context, repo, key string, version int64) {
	h := s.hookSetupNow()
	if h == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), webhookSaveWait)
	defer cancel()
	if _, err := h.st.DoneWebhookWork(ctx, repo, key, version); err != nil {
		s.Log.Warn("webhook: couldn't drop saved work that is done; it may run once more", "work", key, "err", err)
	}
}

// runSavedHookWork is the due-work job webhookJobName (server-wide, so one
// server copy runs it at a time): it drops work saved too long ago, runs
// the saved work that is due, the one due longest first and one at a
// time, and says when it is next due: now while more is due, the next
// follow-up's time, or zero when nothing is saved (a save wakes it).
func (s *Server) runSavedHookWork(ctx context.Context, _ string, now time.Time) (time.Time, error) {
	h := s.hookSetupNow()
	if h == nil {
		return time.Time{}, nil
	}
	if _, err := h.st.DropOldWebhookWork(ctx, now.Add(-webhookWorkKept)); err != nil {
		return time.Time{}, fmt.Errorf("webhook work: dropping old work: %w", err)
	}
	list, err := h.st.DueWebhookWork(ctx, now, webhookJobMost)
	if err != nil {
		return time.Time{}, fmt.Errorf("webhook work: reading what is due: %w", err)
	}
	start := s.Now()
	for _, w := range list {
		if ctx.Err() != nil || s.Now().Sub(start) >= webhookJobBudget {
			return now, nil
		}
		s.runSavedHook(ctx, w)
	}
	if len(list) >= webhookJobMost {
		return now, nil
	}
	at, ok, err := h.st.NextWebhookWork(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("webhook work: reading when work is next due: %w", err)
	}
	if !ok {
		return time.Time{}, nil
	}
	return at, nil
}

// runSavedHook runs one saved piece of work and deletes it, unless a
// newer delivery replaced it meanwhile, or it was cut short (it then runs
// again). Work that can't be read (a kind this version doesn't know) is
// dropped.
func (s *Server) runSavedHook(ctx context.Context, w store.WebhookWork) {
	var saved savedHook
	mk, known := hookKinds[w.Kind]
	if !known || json.Unmarshal(w.Facts, &saved) != nil || saved.Repo == "" || !strings.EqualFold(saved.Repo, w.Repo) {
		s.Log.Warn("webhook: dropped saved work that can't be read", "work", w.Key, "kind", w.Kind)
		s.dropSavedHook(ctx, w.Repo, w.Key, w.Version)
		return
	}
	f := mk()
	if json.Unmarshal(saved.Facts, f) != nil {
		s.Log.Warn("webhook: dropped saved work that can't be read", "work", w.Key, "kind", w.Kind)
		s.dropSavedHook(ctx, w.Repo, w.Key, w.Version)
		return
	}
	wctx, cancel := hookCtx(ctx)
	f.run(wctx, s, saved.Repo)
	short := wctx.Err() != nil
	cancel()
	if short {
		return
	}
	s.dropSavedHook(ctx, w.Repo, w.Key, w.Version)
}

// heldReply holds a delivery's reply until its work is done (send), so in
// requests mode the reply goes out after the work, while the host still
// gives the request CPU.
type heldReply struct {
	to   http.ResponseWriter
	code int
	body bytes.Buffer
}

func (h *heldReply) Header() http.Header { return h.to.Header() }

// Unwrap lets http.ResponseController reach the connection.
func (h *heldReply) Unwrap() http.ResponseWriter { return h.to }

func (h *heldReply) WriteHeader(code int) {
	if h.code == 0 {
		h.code = code
	}
}

func (h *heldReply) Write(p []byte) (int, error) {
	if h.code == 0 {
		h.code = http.StatusOK
	}
	return h.body.Write(p)
}

// send writes the held reply (nothing when none was written: the server
// answers 200).
func (h *heldReply) send() {
	if h.code == 0 {
		return
	}
	h.to.WriteHeader(h.code)
	_, _ = h.to.Write(h.body.Bytes())
}
