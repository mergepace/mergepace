package events

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

type pendingEvent struct {
	seq uint64
	e   Event
}

// Log holds events. It is safe for concurrent use; a nil *Log ignores
// everything.
type Log struct {
	mu     sync.Mutex
	recent map[string][]Event // lower-case repo → newest last
	longer map[string][]Event // lower-case repo → newest last, keptLonger kinds only
	// longerTrim is the length at which a repository's longer list is
	// trimmed next (at least KeepLongerPerRepo+longerSlack), so a list
	// full of young events is copied once per longerSlack events, not on
	// every one (#840).
	longerTrim map[string]int
	pending    []pendingEvent // not written to the database yet
	// written, while someone waits (WaitWritten), is closed and cleared
	// when pending events go (written or dropped), so waiters look again.
	written chan struct{}
	seq     uint64
	dropped int
	// droppedTotal counts every event dropped unsaved since the server
	// started (DroppedTotal), where dropped is what Written hasn't
	// reported yet.
	droppedTotal int
	lost         map[string]map[time.Time]bool // lower-case repo → UTC days with events dropped unsaved
	once         map[string]*onceKeys          // lower-case repo → AddOnce keys
	// asked is each repository's newest task_asked with an agent (a
	// stats-only kind, so Recent never holds it): LastAsked reads it, so
	// an agent that asked for work and got none still counts as
	// connected. At most keepRepos repositories.
	asked map[string]Event

	// be, once set (UseBackend), is the database every server copy writes
	// its events to: Recent and KeptLonger read it, so what another copy
	// recorded counts here too (#919). shared caches its answers per
	// repository for SharedFresh.
	be     Backend
	shared map[string]*sharedRead
	// built keeps KeptLonger's and Recent's last answer per repository
	// (and n), with the lists it was built from, so a call whose lists
	// haven't changed copies that answer instead of merging, sorting and
	// trimming again (builtAnswer).
	built   map[string]builtAnswer
	reading int // reads of shared running (fromSharedLocked)
	// renames are RenameAccount's latest, applied to reads of the shared
	// events that started before them (they may hold the old name). Kept
	// renameKeep, so at most a handful.
	renames []agentRename

	// claims, once set (UseClaims), reads the saved claims (ClaimsOn).
	claims ClaimReader

	// OnAdd, when set (before the log is used), is called with each event
	// recorded, after the log's lock is released, in the caller's goroutine.
	// It must not block, and it must not take the server's locks: callers
	// may hold their own lock (the merge queue's q.mu) while they Add, so
	// the order is theirs, then the log's, and OnAdd taking one of theirs
	// could deadlock. Events AddOnce skips and Restore reads back are not
	// passed to it.
	OnAdd func(Event)
}

// Backend reads the events every server copy wrote to the database (#919).
type Backend interface {
	// Recent returns up to n of the repository's newest events, newest
	// first, from the last 30 days, stats-only kinds left out.
	Recent(ctx context.Context, repo string, n int, now time.Time) ([]Event, error)
	// KeptLonger returns the repository's newest events of the kinds kept
	// longer (KeptLongerKinds), newest first, as the database keeps them.
	KeptLonger(ctx context.Context, repo string, now time.Time) ([]Event, error)
}

// Reading the shared events (UseBackend). Recent and KeptLonger are called
// under server-wide locks (the merge check queue, hand-outs), so they never
// wait: a caller uses the last read and reads again in the background.
// Only SharedKnown waits for a read that is too old to count
// (sharedMaxAge), at most sharedWait; callers ask it before they take
// such a lock, so what they read under it was just refreshed.
const (
	// SharedFresh is how long a repository's events read from the database
	// are used before they are read again. With events written within
	// about 2 seconds (the persister), an event recorded on one server
	// copy counts on the others within about 4, plus one read.
	SharedFresh = 2 * time.Second
	// sharedMaxAge is the oldest a read may be and still count:
	// SharedKnown, finding only an older one (a repository nobody asked
	// about lately), waits up to sharedWait for a new read. If none comes
	// in time, what other copies recorded is unknown.
	sharedMaxAge = 2 * SharedFresh
	// sharedWait is the longest SharedKnown waits for its reads, both
	// sorts together.
	sharedWait = time.Second
	// sharedTimeout bounds one read; on a failure this copy's own events
	// (and the last read, if any) are used.
	sharedTimeout = 5 * time.Second
	// sharedRetry is how long after a failed read the next one starts, so
	// a database that is down isn't asked on every call.
	sharedRetry = 5 * time.Second
	// sharedReads is the most reads running at once over all
	// repositories; more wait for a later call.
	sharedReads = 8
	// recentHeld is the most events Recent returns for a repository: as
	// many as memory may hold before it trims (remember).
	recentHeld = 2*KeepPerRepo - 1
)

// sharedRead is the last read of one repository's events of one sort from
// the database, and whether a read is running.
type sharedRead struct {
	list    []Event       // newest first, from the last read that worked
	at      time.Time     // when that read started; zero: none worked yet
	failed  time.Time     // when the last read failed; zero after one works
	running bool          // a read is running in the background
	done    chan struct{} // closed when the running read ends
	// waited: a caller (SharedKnown) already waited for the running read
	// in vain, so others don't wait for it too (a database that hangs
	// costs one caller one wait, not every caller).
	waited bool
}

// UseBackend makes Recent and KeptLonger read the events every server copy
// wrote (b) along with this copy's own, written or not. Call it once the
// database is open; events are still written through Pending and Written.
func (l *Log) UseBackend(b Backend) {
	if l == nil {
		return
	}
	l.mu.Lock()
	l.be = b
	l.shared = nil
	l.built = nil
	// WaitWritten's waiters look again: without a database nothing is
	// waited for.
	l.wroteLocked()
	l.mu.Unlock()
}

// fromSharedLocked gives repo's events of one sort ('r' Recent, 'l' KeptLonger)
// from the last read of the database. When that read is older than
// SharedFresh (or there is none), one read starts in the background, at
// most one per repository and sort, sharedReads in all, and none for
// sharedRetry after a failure. When it is older than sharedMaxAge and
// until isn't zero (SharedKnown only), the caller waits for that read,
// until then at the latest, with l.mu released; once one caller waited
// for a read in vain, others don't wait for it. With until zero (Recent,
// KeptLonger: called under server-wide locks) it never waits.
//
// ok is false without a database or before any read worked: the caller
// then uses this copy's own events. known is false when there is a
// database but no read younger than sharedMaxAge, even after the wait:
// what other copies recorded lately is then unknown. l.mu is held.
func (l *Log) fromSharedLocked(which byte, repo string, until time.Time) (list []Event, ok, known bool) {
	b := l.be
	if b == nil {
		return nil, false, true
	}
	k := string(which) + strings.ToLower(repo)
	now := time.Now()
	r := l.shared[k]
	if r == nil {
		if l.shared == nil {
			l.shared = map[string]*sharedRead{}
		}
		if len(l.shared) >= 2*keepRepos {
			l.evictSharedLocked()
		}
		if len(l.shared) >= 2*keepRepos {
			return nil, false, false
		}
		r = &sharedRead{}
		l.shared[k] = r
	}
	stale := r.at.IsZero() || now.Sub(r.at) >= SharedFresh
	if stale && !r.running && (r.failed.IsZero() || now.Sub(r.failed) >= sharedRetry) && l.reading < sharedReads {
		r.running = true
		r.done = make(chan struct{})
		r.waited = false
		l.reading++
		go l.readShared(b, which, repo, r)
	}
	if !until.IsZero() && (r.at.IsZero() || now.Sub(r.at) >= sharedMaxAge) && r.running && !r.waited {
		// Too old to count: wait for the read, without holding the log,
		// until the caller's deadline (none left: the read is late).
		done := r.done
		late := true
		if wait := until.Sub(now); wait > 0 {
			l.mu.Unlock()
			t := time.NewTimer(wait)
			select {
			case <-done:
				late = false
			case <-t.C:
			}
			t.Stop()
			l.mu.Lock()
		} else {
			select {
			case <-done:
				late = false
			default:
			}
		}
		if late && r.done == done {
			r.waited = true
		}
	}
	return r.list, !r.at.IsZero(), !r.at.IsZero() && time.Since(r.at) < sharedMaxAge
}

// SharedKnown says whether what other server copies recorded in repo is
// known here: true without a database (UseBackend), or when both of
// repo's reads (Recent's and KeptLonger's) are younger than sharedMaxAge,
// after waiting at most sharedWait for both together. It refreshes the
// reads that Recent and KeptLonger then use without waiting, so call it
// before taking a lock they are read under (the merge check queue's). It
// is false too when no read could start (sharedReads all busy). Merge
// decisions (decideMerge) hold when it is false; other callers of Recent
// and KeptLonger use what they have.
func (l *Log) SharedKnown(repo string) bool {
	if l == nil {
		return true
	}
	until := time.Now().Add(sharedWait)
	l.mu.Lock()
	defer l.mu.Unlock()
	// Start both reads first, so they run side by side; then wait.
	l.fromSharedLocked('r', repo, time.Time{})
	l.fromSharedLocked('l', repo, time.Time{})
	_, _, kr := l.fromSharedLocked('r', repo, until)
	_, _, kl := l.fromSharedLocked('l', repo, until)
	return kr && kl
}

// evictSharedLocked drops the reads not running, oldest first, down to
// three quarters of the limit; l.mu is held.
func (l *Log) evictSharedLocked() {
	type aged struct {
		k  string
		at time.Time
	}
	var idle []aged
	for k, r := range l.shared {
		if !r.running {
			at := r.at
			if r.failed.After(at) {
				at = r.failed
			}
			idle = append(idle, aged{k, at})
		}
	}
	sort.Slice(idle, func(i, j int) bool { return idle[i].at.Before(idle[j].at) })
	for _, a := range idle {
		if len(l.shared) <= 2*keepRepos*3/4 {
			break
		}
		delete(l.shared, a.k)
	}
}

// readShared reads repo's events of one sort into r, in the background.
func (l *Log) readShared(b Backend, which byte, repo string, r *sharedRead) {
	ctx, cancel := context.WithTimeout(context.Background(), sharedTimeout)
	defer cancel()
	started := time.Now()
	var list []Event
	var err error
	func() {
		defer func() {
			if p := recover(); p != nil {
				err = fmt.Errorf("reading events: %v", p)
			}
		}()
		if which == 'l' {
			list, err = b.KeptLonger(ctx, repo, time.Now())
		} else {
			list, err = b.Recent(ctx, repo, recentHeld, time.Now())
		}
	}()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.reading--
	r.running = false
	close(r.done)
	if err != nil {
		r.failed = time.Now()
		return
	}
	// A rename made after this read started, or at the same instant (a
	// coarse clock: the read may have asked before the database renamed),
	// may be missing from it. Renaming again is harmless.
	for _, rn := range l.renames {
		if !rn.at.Before(started) {
			list = rn.apply(list)
		}
	}
	// Its age counts from when it started: what was written after that
	// may be missing from it.
	r.list, r.at, r.failed = list, started, time.Time{}
}

// agentRename is one RenameAccount: events of kinds whose agent is old (or
// "<old> (access key)") now read new (or "<new> (access key)"). With an
// account (not 0), an event that has an AccountID is renamed only when it
// is that account's, whatever its agent; one without, by old.
type agentRename struct {
	at       time.Time
	kinds    map[string]bool
	account  int64
	old, new string
}

// renameKeep is how long a rename is applied to reads of the shared events
// that started before it: longer than a read may take (sharedTimeout).
const renameKeep = 2 * sharedTimeout

// to is e's agent renamed, and whether rn changes it.
func (rn agentRename) to(e Event) (string, bool) {
	if !rn.kinds[e.Kind] {
		return "", false
	}
	if rn.account != 0 && e.AccountID != 0 {
		if e.AccountID != rn.account {
			return "", false // another account that has the login now
		}
		if strings.HasSuffix(e.Agent, " (access key)") {
			return rn.new + " (access key)", e.Agent != rn.new+" (access key)"
		}
		return rn.new, e.Agent != rn.new
	}
	switch {
	case strings.EqualFold(e.Agent, rn.old):
		return rn.new, true
	case strings.EqualFold(e.Agent, rn.old+" (access key)"): // a page action through their key
		return rn.new + " (access key)", true
	}
	return "", false
}

// detail is e's Detail with the old login taken out of a merge record's
// approvals, and whether it changes. Approvals name logins and agents, not
// accounts, so this is by login whatever the event's account.
func (rn agentRename) detail(e Event) (string, bool) {
	if e.Kind != MergeRecorded {
		return "", false
	}
	return RenameMergeApprovals(e.Detail, rn.old)
}

// renamed is e with rn applied to its agent and its Detail, and whether
// anything changed.
func (rn agentRename) renamed(e Event) (Event, bool) {
	agent, a := rn.to(e)
	detail, d := rn.detail(e)
	if a {
		e.Agent = agent
	}
	if d {
		e.Detail = detail
	}
	return e, a || d
}

// apply returns list with rn applied: list itself when nothing changes,
// else a new list (callers may still read the old one outside the lock).
func (rn agentRename) apply(list []Event) []Event {
	var out []Event
	for i, e := range list {
		ne, ok := rn.renamed(e)
		if !ok {
			continue
		}
		if out == nil {
			out = append([]Event(nil), list...)
		}
		out[i] = ne
	}
	if out == nil {
		return list
	}
	return out
}

// RenameAgent puts newName in place of old as the agent of the events of
// kinds this copy holds: recent, kept longer, not written yet and the
// last reads of the shared events (and reads running now, once they
// end), and of those recorded for a while after it (renameAddKeep).
// "<old> (access key)" becomes "<newName> (access key)". It is for a
// person's login in what they did on a page once their account is
// deleted (#1905); the database's copies are renamed apart. Events are
// compared whole when merged with the database's, so renaming only one
// side would show them twice.
//
// It returns the mark of every event recorded before it, by anyone, or 0
// if none: a write may have taken one with the old name before the
// rename and save it after the database's copies were renamed (#2286,
// #2315), so once WaitWritten(mark) says it is done, rename the
// database's copies again. Events recorded after it are renamed as they
// are recorded, so they never save the old name.
//
// It matches by login alone: RenameAccount, with the account's ID, leaves
// another account's events that carry the same login alone.
func (l *Log) RenameAgent(kinds []string, old, newName string) (mark uint64) {
	return l.RenameAccount(kinds, 0, old, newName)
}

// RenameAccount is RenameAgent for the deleted account with ID account
// and login old: an event that carries an AccountID is renamed only when
// it is account (whatever its agent reads); one with none (recorded
// before IDs were kept, or without one) is renamed by old, as RenameAgent
// does. So every event the account recorded is renamed, and another
// account signing in with the same login soon after keeps its own
// (#2335). account 0 is RenameAgent.
func (l *Log) RenameAccount(kinds []string, account int64, old, newName string) (mark uint64) {
	if l == nil || old == "" || strings.EqualFold(old, newName) {
		return 0
	}
	if account < 0 {
		account = 0 // not an account: by login, as before
	}
	rn := agentRename{at: time.Now(), kinds: make(map[string]bool, len(kinds)), account: account, old: old, new: newName}
	for _, k := range kinds {
		rn.kinds[k] = true
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	for k, list := range l.recent {
		l.recent[k] = rn.apply(list)
	}
	for k, list := range l.longer {
		l.longer[k] = rn.apply(list)
	}
	for k, e := range l.asked {
		if ne, ok := rn.renamed(e); ok {
			l.asked[k] = ne
		}
	}
	for i := range l.pending {
		if ne, ok := rn.renamed(l.pending[i].e); ok {
			l.pending[i].e = ne
		}
	}
	for _, r := range l.shared {
		r.list = rn.apply(r.list)
	}
	l.built = nil
	keep := l.renames[:0]
	for _, p := range l.renames {
		// An earlier rename of the same name (the same deletion's first
		// one) goes: rn, newer, covers all it did, so each deletion
		// takes one entry.
		if rn.at.Sub(p.at) < max(renameKeep, renameAddKeep) && !p.same(rn) {
			keep = append(keep, p)
		}
	}
	if len(keep) >= renamesHeld { // the oldest goes
		keep = append(keep[:0], keep[len(keep)-renamesHeld+1:]...)
	}
	l.renames = append(keep, rn)
	return l.seq
}

// same says whether p renames the same name to the same, for the same
// kinds, as rn.
func (p agentRename) same(rn agentRename) bool {
	if p.account != rn.account || !strings.EqualFold(p.old, rn.old) || p.new != rn.new || len(p.kinds) != len(rn.kinds) {
		return false
	}
	for k := range rn.kinds {
		if !p.kinds[k] {
			return false
		}
	}
	return true
}

// renameAddKeep is how long after a RenameAgent the events recorded are
// renamed too: longer than a request that started before it may take,
// and than retrying the database's rename (the web server's account
// deletion), so the old name never reaches the database afterwards.
const renameAddKeep = 5 * time.Minute

// renamesHeld bounds the renames kept: one per account deleted lately
// (a deletion's later renames replace its first, see same).
const renamesHeld = 64

// renamed is e with the renames of the last renameAddKeep applied.
// Callers hold mu.
func (l *Log) renamed(e Event) Event {
	if len(l.renames) == 0 {
		return e
	}
	now := time.Now()
	for _, rn := range l.renames {
		if now.Sub(rn.at) >= renameAddKeep {
			continue
		}
		e, _ = rn.renamed(e)
	}
	return e
}

// WaitWritten waits until every event recorded up to mark (RenameAgent's)
// was written to the database or dropped, and says whether it was before
// ctx ended. Without a database (UseBackend) nothing is written, so it
// says true at once.
func (l *Log) WaitWritten(ctx context.Context, mark uint64) bool {
	if l == nil {
		return true
	}
	for {
		l.mu.Lock()
		done := l.be == nil || len(l.pending) == 0 || l.pending[0].seq > mark
		if l.written == nil && !done {
			l.written = make(chan struct{})
		}
		wake := l.written
		l.mu.Unlock()
		if done {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-wake:
		}
	}
}

// wroteLocked wakes WaitWritten's waiters: pending events went. Callers
// hold mu.
func (l *Log) wroteLocked() {
	if l.written != nil {
		close(l.written)
		l.written = nil
	}
}

// sameKey is e as it reads back from the database, which keeps times to
// the microsecond and gives no Paths: an event this copy recorded and the
// same event read back have the same key.
func sameKey(e Event) Event {
	e.At = e.At.UTC().Truncate(time.Microsecond)
	e.Paths = ""
	return e
}

// mergeNewest merges two lists of events, each newest first, into one,
// newest first, each event once (one this copy recorded is also among
// those read back once written: a's is kept), at most n.
func mergeNewest(a, b []Event, n int) []Event {
	out := make([]Event, 0, min(len(a)+len(b), n))
	seen := make(map[Event]bool, len(a)+len(b))
	i, j := 0, 0
	for len(out) < n && (i < len(a) || j < len(b)) {
		var e Event
		if j >= len(b) || (i < len(a) && !a[i].At.Before(b[j].At)) {
			e = a[i]
			i++
		} else {
			e = b[j]
			j++
		}
		if k := sameKey(e); !seen[k] {
			seen[k] = true
			out = append(out, e)
		}
	}
	return out
}

// clean keeps text the database accepts (no NUL, valid UTF-8), at most n
// bytes.
func clean(s string, n int) string {
	s = strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}

// Add records e.
func (l *Log) Add(e Event) {
	if l == nil {
		return
	}
	e, ok := prepare(e)
	if !ok {
		return
	}
	l.mu.Lock()
	e = l.add(e)
	l.mu.Unlock()
	l.notify(e)
}

// notify passes e to OnAdd. Callers must not hold mu.
func (l *Log) notify(e Event) {
	if l.OnAdd != nil {
		l.OnAdd(e)
	}
}

// AddOnce records e unless it was already recorded under key, or unless the
// repository's kept events already hold one of the same kind, pull request,
// agent (any case) and detail at or after since: the fallback after a
// restart, when the keys are gone but the events are restored. The check
// and the add hold one lock, so two callers at once record it once. The
// keys are bounded (keepOnce per repository, the oldest going first;
// keepRepos repositories); one forgotten falls back to the events, as after
// a restart. It says whether e was recorded.
//
// Stats-only kinds (test_run, pr_size…) are never kept among the events
// the fallback reads, so for them since is ignored and only key counts: a
// caller that must record one once across restarts or server copies keys
// it on the database too (as the webhook does for test_run).
func (l *Log) AddOnce(e Event, key string, since time.Time) bool {
	recorded, _ := l.AddOnceSeen(e, key, since)
	return recorded
}

// AddOnceSeen is AddOnce, also telling why e wasn't recorded (#2146):
// already is true when it was recorded before (under key, or found among
// the kept events), false when it can't be recorded at all (no log, or
// no repository or kind).
func (l *Log) AddOnceSeen(e Event, key string, since time.Time) (recorded, already bool) {
	if l == nil {
		return false, false
	}
	e, ok := prepare(e)
	if !ok {
		return false, false
	}
	k := strings.ToLower(e.Repo)
	l.mu.Lock()
	e = l.renamed(e) // compared with the kept events as add records it
	if l.once[k].has(key) {
		l.mu.Unlock()
		return false, true
	}
	if !statsOnly[e.Kind] { // a stats-only kind is never kept in recent
		for _, old := range l.recent[k] {
			if old.Kind == e.Kind && old.PR == e.PR && strings.EqualFold(old.Agent, e.Agent) &&
				old.Detail == e.Detail && !old.At.Before(since) {
				l.rememberOnce(k, key)
				l.mu.Unlock()
				return false, true
			}
		}
	}
	l.rememberOnce(k, key)
	e = l.add(e)
	l.mu.Unlock()
	l.notify(e)
	return true, false
}

// onceKeys is one repository's AddOnce keys, oldest first in order.
type onceKeys struct {
	set   map[string]bool
	order []string
}

func (o *onceKeys) has(key string) bool { return o != nil && o.set[key] }

// rememberOnce keeps key among repo k's AddOnce keys; at keepOnce keys the
// oldest goes, falling back to the events. Callers hold mu.
func (l *Log) rememberOnce(k, key string) {
	if l.once == nil {
		l.once = map[string]*onceKeys{}
	}
	keys, ok := l.once[k]
	if !ok {
		if len(l.once) >= keepRepos {
			for other := range l.once { // any one: the events are the fallback
				delete(l.once, other)
				break
			}
		}
		keys = &onceKeys{set: map[string]bool{}}
		l.once[k] = keys
	}
	if keys.set[key] {
		return
	}
	for len(keys.order) >= keepOnce {
		delete(keys.set, keys.order[0])
		keys.order[0] = ""
		keys.order = keys.order[1:]
	}
	keys.set[key] = true
	keys.order = append(keys.order, key)
}

// prepare cleans e's text and sets its time; false when e can't be kept.
func prepare(e Event) (Event, bool) {
	e.Repo, e.Kind = clean(e.Repo, 201), clean(e.Kind, 40)
	e.Agent, e.Task, e.Detail = clean(e.Agent, 120), clean(e.Task, 200), clean(e.Detail, 300)
	if e.Kind == "" || e.Repo == "" {
		return e, false
	}
	if (e.Kind == ClaimGranted || e.Kind == ClaimPathsAdded) && e.Paths != "" {
		e.Paths = ClaimPaths(e.Paths.List())
	} else {
		e.Paths = "" // none known: ClaimsOn reads them, and the database keeps AllPaths
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	e.At = e.At.UTC()
	return e, true
}

// add records a prepared e, renamed by a recent RenameAgent, and returns
// it as recorded. Callers hold mu.
func (l *Log) add(e Event) Event {
	e = l.renamed(e)
	if !statsOnly[e.Kind] {
		l.remember(e)
	}
	if e.Kind == TaskAsked && e.Agent != "" {
		l.rememberAsked(e)
	}
	if keptLonger[e.Kind] {
		l.rememberLonger(e)
	}
	l.seq++
	l.pending = append(l.pending, pendingEvent{l.seq, e})
	if len(l.pending) > keepPending {
		over := len(l.pending) - keepPending + keepPending/10
		l.dropped += over
		l.droppedTotal += over
		for _, p := range l.pending[:over] {
			l.markLost(p.e)
		}
		l.pending = append([]pendingEvent(nil), l.pending[over:]...)
		l.wroteLocked()
	}
	return e
}

// rememberAsked keeps e as its repository's newest task_asked. Callers
// hold mu.
func (l *Log) rememberAsked(e Event) {
	k := strings.ToLower(e.Repo)
	if l.asked == nil {
		l.asked = map[string]Event{}
	}
	if old, ok := l.asked[k]; ok && old.At.After(e.At) {
		return
	}
	if _, ok := l.asked[k]; !ok && len(l.asked) >= keepRepos {
		var oldest string
		for other, o := range l.asked {
			if oldest == "" || o.At.Before(l.asked[oldest].At) {
				oldest = other
			}
		}
		delete(l.asked, oldest)
	}
	l.asked[k] = e
}

// LastAsked returns repo's newest task_asked event that names an agent
// (an agent asked for work, whatever the answer) since the server
// started; ok is false when there is none.
func (l *Log) LastAsked(repo string) (e Event, ok bool) {
	if l == nil {
		return Event{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	e, ok = l.asked[strings.ToLower(repo)]
	return e, ok
}

// Limits on the days remembered as having lost events.
const (
	keepLostRepos = 1000
	keepLostDays  = 100
)

// markLost notes the UTC day of e, which is dropped unsaved. Callers hold
// mu.
func (l *Log) markLost(e Event) {
	k := strings.ToLower(e.Repo)
	if l.lost == nil {
		l.lost = map[string]map[time.Time]bool{}
	}
	days, ok := l.lost[k]
	if !ok {
		if len(l.lost) >= keepLostRepos {
			return
		}
		days = map[time.Time]bool{}
		l.lost[k] = days
	}
	if len(days) < keepLostDays {
		d := e.At.UTC()
		days[time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)] = true
	}
}

// LostDays lists the UTC days (00:00) on which repo had events dropped
// before they could be saved since the server started, oldest first. The
// stats mark those days as maybe incomplete.
func (l *Log) LostDays(repo string) []time.Time {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []time.Time
	for d := range l.lost[strings.ToLower(repo)] {
		out = append(out, d)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Before(out[j]) })
	return out
}

// remember keeps e among its repository's newest events. Callers hold mu.
func (l *Log) remember(e Event) {
	if l.recent == nil {
		l.recent = map[string][]Event{}
	}
	k := strings.ToLower(e.Repo)
	if _, ok := l.recent[k]; !ok && len(l.recent) >= keepRepos {
		forgetQuietest(l.recent)
	}
	list := append(l.recent[k], e)
	if len(list) >= 2*KeepPerRepo {
		list = append([]Event(nil), list[len(list)-KeepPerRepo:]...)
	}
	l.recent[k] = list
}

// rememberLonger keeps e among its repository's newest events of the kinds
// kept longer. Callers hold mu.
func (l *Log) rememberLonger(e Event) {
	if l.longer == nil {
		l.longer = map[string][]Event{}
	}
	k := strings.ToLower(e.Repo)
	if _, ok := l.longer[k]; !ok && len(l.longer) >= keepRepos {
		delete(l.longerTrim, forgetQuietest(l.longer))
	}
	list := append(l.longer[k], e)
	if len(list) >= max(KeepLongerPerRepo+longerSlack, l.longerTrim[k]) {
		list = trimLonger(list, e.At)
		if l.longerTrim == nil {
			l.longerTrim = map[string]int{}
		}
		l.longerTrim[k] = len(list) + longerSlack
	}
	l.longer[k] = list
}

// longerSlack is how far a repository's kept-longer tail may grow past
// what trimLonger keeps before it is trimmed again, so trimming is rare.
const longerSlack = 50

// trimLonger keeps list's (oldest first) newest KeepLongerPerRepo events
// and any younger than KeepLongerFor at now, at most KeepLongerMost; and
// apart from those, the CI hold's events (ciHoldKinds) younger than
// KeepCIHoldFor and the newest of each of their kinds, at most
// KeepCIHoldMost; and task_closed events younger than KeepClosedFor, at
// most KeepClosedMost; and the newest server_version_changed, however old;
// and the newest launcher fix (launcherFixKinds) of
// each launcher, however old, at most KeepLauncherFixesMost: on a busy
// repository an old fix would otherwise drop out and bring a reviewer hold
// back (#2234). It returns list itself when nothing is cut.
func trimLonger(list []Event, now time.Time) []Event {
	keep := make([]bool, len(list))
	kept, holds, closed, fixes, handoffs := 0, 0, 0, 0, 0
	newestHold := map[string]bool{}
	newestFix := map[string]bool{}
	deployKept := false
	for i := len(list) - 1; i >= 0; i-- { // newest first, so caps keep the newest
		e := list[i]
		if e.Kind == ServerVersionChanged {
			// The newest is kept however old: its commit says whether this
			// server's start was already counted. Older ones go by age.
			if !deployKept {
				deployKept = true
				keep[i] = true
				continue
			}
		}
		if launcherFixKinds[e.Kind] && fixes < KeepLauncherFixesMost {
			if id := FixedLauncher(e); id != "" && !newestFix[id] {
				newestFix[id] = true
				keep[i] = true
				fixes++
				continue
			}
		}
		if e.Kind == TaskClosed {
			if closed < KeepClosedMost && now.Sub(e.At) < KeepClosedFor {
				keep[i] = true
				closed++
			}
			continue
		}
		if e.Kind == HandoffPROpened {
			if handoffs < KeepHandoffMost && now.Sub(e.At) < KeepHandoffFor {
				keep[i] = true
				handoffs++
			}
			continue
		}
		if ciHoldKinds[e.Kind] {
			first := !newestHold[e.Kind]
			newestHold[e.Kind] = true
			if holds < KeepCIHoldMost && (first || now.Sub(e.At) < KeepCIHoldFor) {
				keep[i] = true
				holds++
			}
			continue
		}
		if kept < KeepLongerMost && (kept < KeepLongerPerRepo || now.Sub(e.At) < KeepLongerFor) {
			keep[i] = true
			kept++
		}
	}
	if kept+holds+closed+fixes+handoffs == len(list) {
		return list
	}
	// Room for the events until the next trim (rememberLonger), so they
	// are appended without copying the list again.
	out := make([]Event, 0, kept+holds+closed+fixes+handoffs+longerSlack)
	for i, e := range list {
		if keep[i] {
			out = append(out, e)
		}
	}
	return out
}

// forgetQuietest drops the repository whose newest event is oldest and
// returns its key.
func forgetQuietest(m map[string][]Event) string {
	var oldest string
	var at time.Time
	for k, list := range m {
		if last := list[len(list)-1].At; oldest == "" || last.Before(at) {
			oldest, at = k, last
		}
	}
	delete(m, oldest)
	return oldest
}

// Pending returns the events not written yet, oldest first, and a mark to
// pass to Written once they are saved.
func (l *Log) Pending() ([]Event, uint64) {
	if l == nil {
		return nil, 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]Event, len(l.pending))
	for i, p := range l.pending {
		out[i] = p.e
	}
	return out, l.seq
}

// PendingMarks is Pending with a mark for each event: pass marks[i] to
// Written once the events up to i are saved. It is empty when none wait.
func (l *Log) PendingMarks() (es []Event, marks []uint64) {
	if l == nil {
		return nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	es, marks = make([]Event, len(l.pending)), make([]uint64, len(l.pending))
	for i, p := range l.pending {
		es[i], marks[i] = p.e, p.seq
	}
	return es, marks
}

// Written drops the pending events up to mark (they were saved; events
// added since stay) and returns how many were dropped unsaved since the
// last call.
func (l *Log) Written(mark uint64) (dropped int) {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	i := 0
	for i < len(l.pending) && l.pending[i].seq <= mark {
		i++
	}
	l.pending = append([]pendingEvent(nil), l.pending[i:]...)
	if i > 0 {
		l.wroteLocked()
	}
	dropped, l.dropped = l.dropped, 0
	return dropped
}

// DroppedTotal is how many events were dropped before they could be saved
// since the server started: 0 in normal running. The Report's notes
// about lost days show it, so a loss is seen.
func (l *Log) DroppedTotal() int {
	if l == nil {
		return 0
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.droppedTotal
}

// Discard counts es as dropped unsaved: the database refused each of them
// alone (a row it can't keep), so waiting would hold every later event
// up. They are marked as lost days like an overflow, and Written reports
// them. Pending events are still dropped by Written, not here.
func (l *Log) Discard(es []Event) {
	if l == nil || len(es) == 0 {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dropped += len(es)
	l.droppedTotal += len(es)
	for _, e := range es {
		l.markLost(e)
	}
}

// Restore brings back events read from the database, without writing them
// again.
func (l *Log) Restore(list []Event) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// The database gives newest first: reverse, so equal times keep the
	// order they happened in.
	saved := make([]Event, len(list))
	for i, e := range list {
		saved[len(list)-1-i] = e
	}
	sort.SliceStable(saved, func(i, j int) bool { return saved[i].At.Before(saved[j].At) })
	byRepo := map[string][]Event{}
	for _, e := range saved {
		if statsOnly[e.Kind] {
			continue
		}
		k := strings.ToLower(e.Repo)
		byRepo[k] = append(byRepo[k], e)
	}
	for k, old := range byRepo {
		all := append(old, l.recent[k]...) // what happened since the start comes after
		if len(all) > KeepPerRepo {
			all = all[len(all)-KeepPerRepo:]
		}
		if _, ok := l.recent[k]; !ok && len(l.recent) >= keepRepos {
			continue
		}
		if l.recent == nil {
			l.recent = map[string][]Event{}
		}
		l.recent[k] = all
	}
}

// RestoreLonger brings back events of the kinds kept longer
// (KeptLongerKinds), read from the database, without writing them again:
// what Restore reads back is capped with the busy kinds, so these are read
// on their own. Events of other kinds in list are ignored.
func (l *Log) RestoreLonger(list []Event) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	saved := make([]Event, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- { // newest first: reverse
		if keptLonger[list[i].Kind] {
			saved = append(saved, list[i])
		}
	}
	sort.SliceStable(saved, func(i, j int) bool { return saved[i].At.Before(saved[j].At) })
	byRepo := map[string][]Event{}
	for _, e := range saved {
		k := strings.ToLower(e.Repo)
		byRepo[k] = append(byRepo[k], e)
	}
	for k, old := range byRepo {
		all := append(old, l.longer[k]...) // what happened since the start comes after
		if len(all) > KeepLongerPerRepo {
			all = trimLonger(all, all[len(all)-1].At)
		}
		if _, ok := l.longer[k]; !ok && len(l.longer) >= keepRepos {
			continue
		}
		if l.longer == nil {
			l.longer = map[string][]Event{}
		}
		l.longer[k] = all
	}
}

// KeptLonger returns repo's events of the kinds kept longer (review
// hand-outs and what ends them, the CI hold's), newest first: its newest
// KeepLongerPerRepo, and any younger than KeepLongerFor, at most
// KeepLongerMost; and the CI hold's younger than KeepCIHoldFor and the
// newest of each of their kinds, at most KeepCIHoldMost; and each
// launcher's newest fix, at most KeepLauncherFixesMost. Unlike Recent, no
// other kind can push them out. With several server copies, another copy's
// events show here only once the shared read refreshes (SharedFresh): a
// check that needs the earliest event can miss one made seconds ago on
// another copy.
func (l *Log) KeptLonger(repo string) []Event {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	shared, ok, _ := l.fromSharedLocked('l', repo, time.Time{})
	list := l.longer[strings.ToLower(repo)]
	key := "l" + strings.ToLower(repo)
	if out, hit := l.builtLocked(key, list, shared, ok); hit {
		l.mu.Unlock()
		return out
	}
	own, sharedIn := list, shared
	if ok {
		// Every copy's, read from the database, with this copy's own (some
		// maybe not written yet), each once, trimmed as memory trims them.
		own := make(map[Event]bool, len(list))
		for _, e := range list {
			own[sameKey(e)] = true
		}
		list = append([]Event(nil), list...)
		for i := len(shared) - 1; i >= 0; i-- { // oldest first, as memory holds them
			if !own[sameKey(shared[i])] {
				list = append(list, shared[i])
			}
		}
		sort.SliceStable(list, func(i, j int) bool { return list[i].At.Before(list[j].At) })
	}
	l.mu.Unlock()
	if len(list) > 0 {
		list = trimLonger(list, list[len(list)-1].At)
	}
	out := make([]Event, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		out = append(out, list[i])
	}
	l.mu.Lock()
	l.keepBuiltLocked(key, own, sharedIn, ok, out)
	l.mu.Unlock()
	return slices.Clone(out)
}

// Recent returns up to n of repo's newest events, newest first (stats-only
// kinds such as pr_phase left out).
func (l *Log) Recent(repo string, n int) []Event {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	shared, ok, _ := l.fromSharedLocked('r', repo, time.Time{})
	list := l.recent[strings.ToLower(repo)]
	key := fmt.Sprintf("r%d/%s", n, strings.ToLower(repo))
	if out, hit := l.builtLocked(key, list, shared, ok); hit {
		l.mu.Unlock()
		return out
	}
	var own []Event
	for i := len(list) - 1; i >= 0 && len(own) < n; i-- {
		own = append(own, list[i])
	}
	l.mu.Unlock()
	out := own
	if ok {
		// Every copy's events, read from the database, and this copy's own
		// (some maybe not written yet).
		out = mergeNewest(own, shared, min(n, recentHeld))
	}
	l.mu.Lock()
	l.keepBuiltLocked(key, list, shared, ok, out)
	l.mu.Unlock()
	return slices.Clone(out)
}

// builtAnswer is one kept answer of KeptLonger or Recent: out, built from
// this copy's list own and the database's shared (sharedOK: there was a
// read of it). The lists are kept, not just compared, so their arrays
// can't be reused for other events while the answer is kept.
type builtAnswer struct {
	own, shared []Event
	sharedOK    bool
	out         []Event
}

// builtKeepMost bounds the answers kept: past it they all go, which costs
// one more build each.
const builtKeepMost = 4 * keepRepos

// sameList reports whether a and b are the same list: the same array
// and length. Lists are never changed in place (an event is appended past
// the end, and trims and renames make new lists), so the same list holds
// the same events.
func sameList(a, b []Event) bool {
	return len(a) == len(b) && (len(a) == 0 || &a[0] == &b[0])
}

// builtLocked is a copy of key's kept answer when it was built from own
// and shared as they are now. Callers hold mu.
func (l *Log) builtLocked(key string, own, shared []Event, sharedOK bool) ([]Event, bool) {
	b, ok := l.built[key]
	if !ok || b.sharedOK != sharedOK || !sameList(b.own, own) || !sameList(b.shared, shared) {
		return nil, false
	}
	return slices.Clone(b.out), true
}

// keepBuiltLocked keeps out as key's answer, built from own and shared.
// Callers hold mu.
func (l *Log) keepBuiltLocked(key string, own, shared []Event, sharedOK bool, out []Event) {
	if l.built == nil || len(l.built) >= builtKeepMost {
		l.built = map[string]builtAnswer{}
	}
	l.built[key] = builtAnswer{own: own, shared: shared, sharedOK: sharedOK, out: out}
}
