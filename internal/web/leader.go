package web

// One leader copy per repository (#3953; #3506 for the dispatcher). With
// several server copies on one database, every decision for a repository
// is made on one copy, its leader: the merge rules checks (and what they
// do: the merge brake and its stop, merges, the fresh-base hold) and branch
// updates. So two copies never decide differently from what each has in
// memory.
//
//   - The leader is the copy holding the repository's leader lock (a
//     claim in the database, store.DB.TryLeadLock). A copy takes it the
//     first time it has work for the repository and nobody holds it, keeps
//     it, checks it every store.AloneEvery (spread), and lets go of it
//     on shutdown (once the checks running here for it end, at most
//     leadStopWithin later; #4283), after an hour without work for the repository, or
//     when it holds too many. It is lost when the
//     copy stops or can't reach the database.
//   - Another copy given work for the repository passes it to the leader
//     through the database (leader_handoffs): a verified webhook delivery
//     (webhook.go, handleDelivery) or a merge rules check (StartChecks).
//     The leader is told at once (NOTIFY leader_handoff on the listening
//     connection; without it, it looks every pollEvery) and acts on it as
//     if it had been given it.
//   - Work nobody took (its leader stopped) is looked for every
//     store.AloneEvery by every copy, which then takes the lead, so another
//     copy takes over within a minute. A copy that takes the lead rebuilds
//     what it decides from with the reconciler (reconcile.go: the open pull
//     requests not checked on their head lately are checked again) before
//     it takes the work waiting for it.
//   - While whether this copy leads can't be told (the database can't be
//     reached), checks wait (fail closed) and deliveries are acted on here,
//     as with one copy.
//
// Pages, the API and MCP are served by every copy. Without a database (one
// copy) or before LeadRepos, this copy leads every repository.

import (
	"bytes"
	"context"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/safe"
	"github.com/mergepace/mergepace/internal/store"
)

// LeadLock is a leader lock this copy holds (store.RepoLock).
type LeadLock interface {
	// Held says whether it still holds, without asking the database.
	Held() bool
	// Alive asks the database whether it still holds.
	Alive(ctx context.Context) bool
	Unlock()
}

// LeadTry takes repo's leader lock without waiting (store.DB.TryLeadLock):
// ok is false, with no error, when another copy holds it.
type LeadTry func(ctx context.Context, repo string) (lock LeadLock, ok bool, err error)

// Handoffs keeps the work passed to leaders (store.DB).
type Handoffs interface {
	HandOff(ctx context.Context, h store.Handoff, notBefore time.Time) error
	TakeHandoffs(ctx context.Context, repos []string, now time.Time, n int) ([]store.Handoff, error)
	HandoffRepos(ctx context.Context, waiting, now time.Time, n int) ([]string, error)
	DropOldHandoffs(ctx context.Context, before time.Time) (int64, error)
}

const (
	// leadIdle is how long a copy keeps leading a repository it has had
	// no work for; leadMost the most repositories it leads (past it, it
	// lets go of the idlest).
	leadIdle = time.Hour
	leadMost = 5000
	// handoffWaiting is how old waiting work is before a copy that
	// doesn't lead its repository tries to take the lead (its leader may
	// have stopped).
	handoffWaiting = 10 * time.Second
	// handoffKeep is how long passed work is kept: a delivery older than
	// that is too old to act on (webhookPayload.recent).
	handoffKeep = time.Hour
	// handoffTries is how many times a passed delivery the leader
	// couldn't finish is tried; handoffBatch how many are taken at once.
	handoffTries = 5
	handoffBatch = 50
	// handoffCallWithin is the time limit of each database call for a
	// handoff, so a slow database never holds a delivery or a check up.
	handoffCallWithin = 5 * time.Second
	// leadStopWithin is the most a copy waits at shutdown for its running
	// checks (each has 3 minutes) before it lets go of its leads anyway.
	leadStopWithin = 3 * time.Minute
)

// leadState is whether this copy leads a repository.
type leadState int

const (
	leadHere      leadState = iota
	leadElsewhere           // another copy holds its leader lock
	leadUnknown             // can't be told now (the database)
)

// leaders is the repositories this copy leads, and how work reaches it.
type leaders struct {
	mu        sync.Mutex
	try       LeadTry
	db        func() Handoffs // nil while the database isn't open
	held      map[string]*led // by lower-case name
	trying    map[string]chan struct{}
	listening bool
	wake      chan struct{} // a drain is due (buffered, 1)
	ctx       context.Context
	// jobs is the names of this copy's due-work jobs registered so far
	// (requests mode), so registering twice is harmless; id names them.
	jobs map[string]bool
	id   string
	// swept is when this copy last looked for stopped copies' rows.
	swept time.Time
	// after replaces time.After for the shutdown wait (tests only).
	after func(time.Duration) <-chan time.Time
}

// led is a repository this copy leads.
type led struct {
	lock LeadLock
	name string
	used time.Time // when it last had work here
}

// LeadRepos makes this copy decide only for the repositories it leads,
// and pass other work to their leaders through db (see above). Call it
// before StartChecks and RunLeader.
func (s *Server) LeadRepos(try LeadTry, db func() Handoffs) {
	l := &s.leaders
	l.mu.Lock()
	l.try = try
	l.db = db
	l.held = map[string]*led{}
	l.trying = map[string]chan struct{}{}
	l.wake = make(chan struct{}, 1)
	l.mu.Unlock()
	s.registerCopyJobs()
}

// leading says whether LeadRepos was called.
func (s *Server) leading() bool {
	l := &s.leaders
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.try != nil
}

// handoffs is the handoff store, or nil.
func (s *Server) handoffs() Handoffs {
	l := &s.leaders
	l.mu.Lock()
	db := l.db
	l.mu.Unlock()
	if db == nil {
		return nil
	}
	return db()
}

// leadOf says whether this copy leads repo, taking its leader lock when
// nobody holds it. A copy that takes it rebuilds and takes the work
// waiting for it (tookLead).
func (s *Server) leadOf(ctx context.Context, repo string) leadState {
	l := &s.leaders
	key := strings.ToLower(repo)
	for {
		l.mu.Lock()
		if l.try == nil {
			l.mu.Unlock()
			return leadHere
		}
		if e, ok := l.held[key]; ok {
			if e.lock.Held() {
				e.used = s.Now()
				l.mu.Unlock()
				return leadHere
			}
			delete(l.held, key)
			s.Log.Warn("lost the lead of a repository; another server copy takes it over", "repo", e.name)
		}
		if ch, busy := l.trying[key]; busy {
			// Another call here is taking it: its answer is this one's.
			l.mu.Unlock()
			select {
			case <-ch:
				continue
			case <-ctx.Done():
				return leadUnknown
			}
		}
		ch := make(chan struct{})
		l.trying[key] = ch
		try := l.try
		l.mu.Unlock()
		lock, ok, err := try(ctx, repo)
		l.mu.Lock()
		delete(l.trying, key)
		close(ch)
		switch {
		case err != nil:
			l.mu.Unlock()
			return leadUnknown
		case !ok:
			l.mu.Unlock()
			return leadElsewhere
		}
		l.held[key] = &led{lock: lock, name: repo, used: s.Now()}
		drop := l.overLocked(key)
		l.mu.Unlock()
		for _, d := range drop {
			d.lock.Unlock()
		}
		s.tookLead(repo)
		return leadHere
	}
}

// overLocked takes out of held the idlest repositories past leadMost
// (never keep), to be let go of. l.mu is held.
func (l *leaders) overLocked(keep string) []*led {
	var out []*led
	for len(l.held) > leadMost {
		var idlest string
		for k, e := range l.held {
			if k != keep && (idlest == "" || e.used.Before(l.held[idlest].used)) {
				idlest = k
			}
		}
		if idlest == "" {
			break
		}
		out = append(out, l.held[idlest])
		delete(l.held, idlest)
	}
	return out
}

// tookLead is what follows taking repo's lead: what its decisions are made
// from is rebuilt by the reconciler (the open pull requests not checked on
// their head lately are checked again), and the work waiting for it is
// taken.
func (s *Server) tookLead(repo string) {
	s.Log.Info("leading this repository on this server copy", "repo", repo)
	q := s.queue()
	q.mu.Lock()
	looping := q.looping
	q.mu.Unlock()
	if looping && !s.NoStartupChecks {
		s.queueRepoChecksFor(repo, true)
	}
	s.kickDrain()
}

// kickDrain asks for the work passed to this copy to be taken soon.
func (s *Server) kickDrain() {
	l := &s.leaders
	l.mu.Lock()
	wake := l.wake
	l.mu.Unlock()
	if wake == nil {
		return
	}
	select {
	case wake <- struct{}{}:
	default:
	}
}

// ledRepos is the repositories this copy leads now.
func (s *Server) ledRepos() []string {
	l := &s.leaders
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]string, 0, len(l.held))
	for k, e := range l.held {
		if e.lock.Held() {
			out = append(out, k)
		}
	}
	return out
}

// leadsNow says whether this copy holds repo's lead, without asking the
// database.
func (s *Server) leadsNow(repo string) bool {
	l := &s.leaders
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok := l.held[strings.ToLower(repo)]
	return ok && e.lock.Held()
}

type leadKey struct{}

// withLead is ctx for work decided as repo's leader: leadConfirmed asks
// about the lead held now.
func (s *Server) withLead(ctx context.Context, repo string) context.Context {
	l := &s.leaders
	l.mu.Lock()
	defer l.mu.Unlock()
	if e, ok := l.held[strings.ToLower(repo)]; ok {
		return context.WithValue(ctx, leadKey{}, e.lock)
	}
	return ctx
}

// leadConfirmed says whether the lead ctx's work was decided under
// (withLead) still holds, asking the database, which renews it; false when
// that can't be told. Work with no lead to keep (one copy) is always
// confirmed.
func leadConfirmed(ctx context.Context) bool {
	lock, ok := ctx.Value(leadKey{}).(LeadLock)
	return !ok || lock.Alive(ctx)
}

// HandoffNotified is told each payload on store.HandoffChannel: work was
// passed for that repository (lower case), taken here if this copy leads
// it.
func (s *Server) HandoffNotified(payload string) {
	if s.leadsNow(payload) {
		s.kickDrain()
	}
}

// HandoffsListening says the notifications arrive (after each
// (re)connection): the work that waited meanwhile is taken.
func (s *Server) HandoffsListening() {
	l := &s.leaders
	l.mu.Lock()
	l.listening = true
	l.mu.Unlock()
	s.kickDrain()
}

// HandoffsLost says the notifications stopped: the work passed here is
// looked for every pollEvery until they arrive again.
func (s *Server) HandoffsLost() {
	l := &s.leaders
	l.mu.Lock()
	l.listening = false
	l.mu.Unlock()
}

// RunLeader keeps this copy's leads until ctx ends: it checks them, takes
// the lead of repositories whose work waits for nobody, takes the work
// passed here, and drops passed work too old to act on. When ctx ends it
// lets go of each lead once its repository's running checks end (see
// letGoAfterChecks), so other copies take over soon after.
func (s *Server) RunLeader(ctx context.Context) {
	if !s.leading() {
		return
	}
	l := &s.leaders
	l.mu.Lock()
	l.ctx = ctx
	wake := l.wake
	l.mu.Unlock()
	if s.requestsMode() && s.Due != nil {
		// No drain goroutine, poll ticker or look timer: the scheduler's
		// jobs (copyjobs below) read handoffs at the start of each tick
		// and request and look at the leader locks, so nothing here waits
		// on a timer or a connection between requests. Only the shutdown
		// let-go stays.
		<-ctx.Done()
		s.letGoAfterChecks()
		return
	}
	var drains sync.WaitGroup
	drains.Add(1)
	safe.Go("leader handoffs", func() {
		defer drains.Done()
		for {
			select {
			case <-ctx.Done():
				return
			case <-wake:
			}
			safe.Step(ctx, "leader handoffs", func() { s.drainHandoffs(ctx) })
		}
	})
	defer func() {
		// Stop taking new work, wait for the checks still running here,
		// then let go (#4283).
		drains.Wait()
		s.letGoAfterChecks()
	}()
	poll := time.NewTicker(pollEvery)
	defer poll.Stop()
	look := time.NewTimer(store.Spread(store.AloneEvery))
	defer look.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
			l.mu.Lock()
			listening := l.listening
			l.mu.Unlock()
			if !listening {
				s.kickDrain()
			}
		case <-look.C:
			safe.Step(ctx, "leader", func() { s.leaderRound(ctx) })
			look.Reset(store.Spread(store.AloneEvery))
		}
	}
}

// leaderRound is one look of RunLeader: the leads still held, the idle
// ones let go of, the waiting work's repositories led, old work dropped.
func (s *Server) leaderRound(ctx context.Context) {
	s.checkLeads(ctx)
	now := s.Now()
	s.letGoLeads(func(e *led) bool { return now.Sub(e.used) >= s.leadIdleFor() })
	db := s.handoffs()
	if db == nil {
		return
	}
	c, cancel := context.WithTimeout(ctx, handoffCallWithin)
	repos, err := db.HandoffRepos(c, now.Add(-handoffWaiting), now, handoffBatch)
	cancel()
	if err != nil {
		s.warnOften("looking for work waiting for a server copy to lead its repository", err)
		return
	}
	for _, repo := range repos {
		if ctx.Err() != nil {
			return
		}
		if s.leadOf(ctx, repo) == leadHere {
			s.kickDrain() // already led here: a notification was missed
		}
	}
	c, cancel = context.WithTimeout(ctx, handoffCallWithin)
	defer cancel()
	if _, err := db.DropOldHandoffs(c, now.Add(-handoffKeep)); err != nil {
		s.warnOften("dropping passed work too old to act on", err)
	}
}

// checkLeads drops the leads no longer held, asking the database once
// whether its session still holds (every lead is under it).
func (s *Server) checkLeads(ctx context.Context) {
	l := &s.leaders
	l.mu.Lock()
	var any LeadLock
	for _, e := range l.held {
		any = e.lock
		break
	}
	l.mu.Unlock()
	if any != nil {
		any.Alive(ctx) // a connection that doesn't answer is closed: Held then says so
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, e := range l.held {
		if !e.lock.Held() {
			delete(l.held, k)
			if ctx.Err() == nil {
				s.Log.Warn("lost the lead of a repository; another server copy takes it over", "repo", e.name)
			}
		}
	}
}

// letGoLeads lets go of the leads drop picks.
func (s *Server) letGoLeads(drop func(*led) bool) {
	l := &s.leaders
	l.mu.Lock()
	var out []*led
	for k, e := range l.held {
		if drop(e) {
			out = append(out, e)
			delete(l.held, k)
		}
	}
	l.mu.Unlock()
	for _, e := range out {
		e.lock.Unlock()
	}
}

// letGoAfterChecks is the shutdown let-go: a lead is let go of once no
// check for its repository is running on this copy, so no other copy takes
// the lead and decides while this one still does (#4283). After
// leadStopWithin it lets go of the rest anyway and logs it.
func (s *Server) letGoAfterChecks() {
	l := &s.leaders
	l.mu.Lock()
	after := l.after
	l.mu.Unlock()
	if after == nil {
		after = time.After
	}
	limit := after(leadStopWithin)
	q := s.queue()
	for {
		q.mu.Lock()
		busy := map[string]bool{}
		for k, on := range q.running {
			if i := strings.LastIndex(k, "#"); on && i > 0 {
				busy[k[:i]] = true
			}
		}
		if q.ran == nil {
			q.ran = make(chan struct{})
		}
		ran := q.ran
		q.mu.Unlock()
		s.letGoLeads(func(e *led) bool { return !busy[strings.ToLower(e.name)] })
		l.mu.Lock()
		left := len(l.held)
		l.mu.Unlock()
		if left == 0 {
			return
		}
		select {
		case <-ran:
		case <-limit:
			s.Log.Warn("shutting down: checks still running; letting go of their repositories' leads anyway", "repos", left)
			s.letGoLeads(func(*led) bool { return true })
			return
		}
	}
}

// drainHandoffs takes the work passed for the repositories this copy leads
// and acts on it, a batch at a time, oldest first.
func (s *Server) drainHandoffs(ctx context.Context) {
	db := s.handoffs()
	if db == nil {
		return
	}
	for ctx.Err() == nil {
		repos := s.ledRepos()
		if len(repos) == 0 {
			return
		}
		c, cancel := context.WithTimeout(ctx, handoffCallWithin)
		list, err := db.TakeHandoffs(c, repos, s.Now(), handoffBatch)
		cancel()
		if err != nil {
			s.warnOften("taking the work passed to this server copy", err)
			return
		}
		for _, h := range list {
			if ctx.Err() != nil {
				return
			}
			s.actOnHandoff(ctx, db, h)
		}
		if len(list) < handoffBatch {
			return
		}
	}
}

// actOnHandoff acts on h as if this copy had been given it. A delivery
// that couldn't be finished (an answer of 500 or more) is passed again to
// be tried after a wait, up to handoffTries times; then, as for a delivery
// dropped when busy, the merges-per-hour brake holds its repository (fail
// closed).
func (s *Server) actOnHandoff(ctx context.Context, db Handoffs, h store.Handoff) {
	switch h.Kind {
	case store.HandoffCheck:
		s.takePassedCheck(h)
	case store.HandoffWebhook:
		code := s.replayDelivery(ctx, h)
		if code < http.StatusInternalServerError {
			return
		}
		if h.Tries+1 >= handoffTries || s.Now().Sub(h.Created) >= handoffKeep {
			s.Log.Warn("webhook: a delivery passed to this server copy couldn't be finished; giving up", "repo", h.Repo, "event", h.Event, "delivery", h.Delivery)
			s.noteDroppedDelivery(h.Repo)
			return
		}
		h.Tries++
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), handoffCallWithin)
		defer cancel()
		if err := db.HandOff(c, h, s.Now().Add(s.backoff(h.Tries))); err != nil {
			s.Log.Warn("webhook: couldn't keep a delivery to try again; it is dropped", "repo", h.Repo, "event", h.Event, "delivery", h.Delivery, "err", err)
			s.noteDroppedDelivery(h.Repo)
		}
	}
}

// takePassedCheck queues the check another copy passed here, as it was
// queued there.
func (s *Server) takePassedCheck(h store.Handoff) {
	if !s.checksOn() || h.PR <= 0 || !validRepo(h.Repo) {
		return
	}
	if h.Force {
		s.forgetPosted(h.Repo, h.PR)
	}
	if h.FromEvent {
		s.dropAnswer(h.Repo, h.PR)
	}
	s.forgetPR(h.Repo, h.PR)
	s.putFrom(checkJob{repo: h.Repo, pr: h.PR, at: s.Now(), event: h.FromEvent}, false, h.FromEvent)
}

// passCheck passes j to its repository's leader, with whether its result
// must be posted even if unchanged; false when it couldn't be (no
// database, or it failed).
func (s *Server) passCheck(ctx context.Context, j checkJob) bool {
	db := s.handoffs()
	if db == nil {
		return false
	}
	q := s.queue()
	key := checkKey(j.repo, j.pr)
	q.mu.Lock()
	force, _ := q.force.Get(key)
	q.mu.Unlock()
	c, cancel := context.WithTimeout(ctx, handoffCallWithin)
	defer cancel()
	err := db.HandOff(c, store.Handoff{Repo: j.repo, Kind: store.HandoffCheck, PR: j.pr, FromEvent: j.event, Force: force, Created: s.Now()}, s.Now())
	if err != nil {
		s.warnOften("passing a merge check to the server copy that leads its repository", err)
		return false
	}
	if force {
		q.mu.Lock()
		q.force.Delete(key)
		q.mu.Unlock()
	}
	return true
}

// passesDelivery says whether a delivery of event about repo goes to the
// repository's leader: one about a repository's own decisions does; one
// about installations, an organization, or a repository renamed,
// transferred or deleted (which moves or frees its place, not tied to one
// leader) is acted on where it arrives.
func passesDelivery(event, action, repo string) bool {
	if repo == "" {
		return false
	}
	switch event {
	case "installation", "installation_repositories", "organization", "ping":
		return false
	case "repository":
		return action != "renamed" && action != "transferred" && action != "deleted"
	}
	return true
}

// passDelivery passes a verified delivery to its repository's leader when
// another copy leads it; false when this copy acts on it (it leads it,
// whether it does can't be told, or passing it failed).
func (s *Server) passDelivery(ctx context.Context, event, action, delivery, repo string, body []byte) bool {
	if !s.leading() || !passesDelivery(event, action, repo) {
		return false
	}
	if s.leadOf(ctx, repo) != leadElsewhere {
		return false
	}
	db := s.handoffs()
	if db == nil {
		return false
	}
	c, cancel := context.WithTimeout(ctx, handoffCallWithin)
	defer cancel()
	now := s.Now()
	if err := db.HandOff(c, store.Handoff{Repo: repo, Kind: store.HandoffWebhook, Event: event, Delivery: delivery, Body: body, Created: now}, now); err != nil {
		s.Log.Warn("webhook: couldn't pass a delivery to the server copy that leads its repository; acting on it here", "repo", repo, "event", event, "err", err)
		return false
	}
	return true
}

// replayDelivery acts on a delivery passed here, as handleDelivery does
// for one received (its signature was checked where it arrived), and
// returns the status it answered.
func (s *Server) replayDelivery(ctx context.Context, h store.Handoff) int {
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/webhook", bytes.NewReader(h.Body))
	if err != nil {
		return http.StatusBadRequest
	}
	r.Header.Set("X-GitHub-Event", h.Event)
	r.Header.Set("X-GitHub-Delivery", h.Delivery)
	w := &replyCode{header: http.Header{}}
	s.handleDelivery(w, r, h.Created, h.Body, true)
	if w.code == 0 {
		return http.StatusOK
	}
	return w.code
}

// replyCode is a ResponseWriter that keeps only the status.
type replyCode struct {
	header http.Header
	code   int
}

func (w *replyCode) Header() http.Header { return w.header }
func (w *replyCode) Write(b []byte) (int, error) {
	if w.code == 0 {
		w.code = http.StatusOK
	}
	return len(b), nil
}
func (w *replyCode) WriteHeader(code int) {
	if w.code == 0 {
		w.code = code
	}
}

// LeadsRepo says whether this server copy leads repo (taking the lead when
// nobody holds it): false also while that can't be told.
func (s *Server) LeadsRepo(ctx context.Context, repo string) bool {
	return s.leadOf(ctx, repo) == leadHere
}

// requestsLeadIdle is how long a copy in requests mode keeps leading a
// repository it has had no work for: a lead is an open database
// connection, and none is held for long between requests.
const requestsLeadIdle = time.Minute

// leadIdleFor is how long this copy keeps an idle lead.
func (s *Server) leadIdleFor() time.Duration {
	if s.requestsMode() {
		return requestsLeadIdle
	}
	return leadIdle
}

// The copy jobs (#4904, part 7 of #4895). In requests mode no LISTEN
// connection, ticker or lock-checking timer runs; this copy's own reads of
// what other copies passed to it run as jobs on the server's scheduler,
// at the start of each tick and each request's slice of due work:
//   - copy-reads: the work passed to the repositories this copy leads
//     (store.TakeHandoffs) and the starts offered for the repositories its
//     workers wait for (store.OfferedStarts), in one pass, so a burst of
//     requests makes one read, not one each (a pair is leased to one
//     run at a time, and runs once per RunDue);
//   - leader-look: the lock check and take-over (leaderRound), at the
//     pace of store.AloneEvery.
//
// Each is this copy's own work (what it leads and what waits here), so
// each is a pair named by this copy: other copies' pairs are other names,
// and never lease this copy's reads away.
const (
	copyReadsJob  = "copy-reads:"
	leaderLookJob = "leader-look:"
)

// copyJobID is the ID that names this copy's jobs.
func (s *Server) copyJobID() string {
	l := &s.leaders
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.id == "" {
		l.id = newCopyID()
	}
	return l.id
}

// registerCopyJobs registers this copy's jobs on the scheduler, in
// requests mode with a scheduler: the reads always, the leader look once
// LeadRepos was called. Call it again after either; one that is
// registered stays registered. In always mode it does nothing.
func (s *Server) registerCopyJobs() {
	if s.Due == nil || !s.requestsMode() {
		return
	}
	id := s.copyJobID()
	s.registerCopyJob(copyReadsJob+id, s.readCopyWork)
	if s.leading() {
		s.registerCopyJob(leaderLookJob+id, s.lookLeaders)
	}
}

func (s *Server) registerCopyJob(name string, run func(context.Context, string, time.Time) (time.Time, error)) {
	l := &s.leaders
	l.mu.Lock()
	if l.jobs[name] {
		l.mu.Unlock()
		return
	}
	if l.jobs == nil {
		l.jobs = map[string]bool{}
	}
	l.jobs[name] = true
	l.mu.Unlock()
	if err := s.Due.Register(duework.Job{Name: name, Run: run}); err != nil {
		s.Log.Error("couldn't register background work for this server copy", "job", name, "err", err)
	}
}

// readCopyWork is the copy-reads job: take the work passed to the
// repositories this copy leads and act on it, and offer the starts waiting
// for its workers. It is due again at once, so each tick and each request
// reads once more.
func (s *Server) readCopyWork(ctx context.Context, _ string, now time.Time) (time.Time, error) {
	s.dropStoppedCopyJobs(ctx, now)
	if s.leading() {
		s.drainHandoffs(ctx)
	}
	s.scanWaited(ctx)
	return now, nil
}

const (
	// copyJobIdle is how long a per-copy job's row may go unrun before its
	// copy counts as stopped; copySweepEvery how often a copy looks for
	// such rows, copySweepBatch the most it drops at once.
	copyJobIdle    = time.Hour
	copySweepEvery = 10 * time.Minute
	copySweepBatch = 100
)

// dropStoppedCopyJobs drops the due-work rows of copies that stopped
// (#5033): each cold start of a pay-per-request host names new jobs, and
// nothing else removes the old ones. It runs inside the reads job, at most
// every copySweepEvery per copy, never touches this copy's own rows, and
// is safe with several copies at once (the store skips rows being
// deleted). Not saved: a copy that restarts just sweeps once more, and the
// delete only ever removes rows that are idle anyway.
func (s *Server) dropStoppedCopyJobs(ctx context.Context, now time.Time) {
	l := &s.leaders
	l.mu.Lock()
	if !l.swept.IsZero() && now.Sub(l.swept) < copySweepEvery {
		l.mu.Unlock()
		return
	}
	l.swept = now
	id := l.id
	l.mu.Unlock()
	db, ok := s.handoffs().(interface {
		DropStaleDueWork(ctx context.Context, prefixes, keep []string, idleBefore time.Time, n int) (int64, error)
	})
	if !ok {
		return
	}
	c, cancel := context.WithTimeout(ctx, handoffCallWithin)
	defer cancel()
	_, err := db.DropStaleDueWork(c, []string{copyReadsJob, leaderLookJob},
		[]string{copyReadsJob + id, leaderLookJob + id}, now.Add(-copyJobIdle), copySweepBatch)
	if err != nil {
		s.warnOften("dropping the background work of stopped server copies", err)
	}
}

// lookLeaders is the leader-look job.
func (s *Server) lookLeaders(ctx context.Context, _ string, now time.Time) (time.Time, error) {
	s.leaderRound(ctx)
	return now.Add(store.Spread(store.AloneEvery)), nil
}
