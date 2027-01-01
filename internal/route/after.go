package route

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/listcache"
)

// Order between tasks: a task whose text says "After: #31" is not handed out
// while #31 is still open (ParseAfter reads the line).

// issueStater is what the router needs, beyond Source, to tell a closed
// issue from one it can't read (deleted, moved, no access), and to see an
// open pull request as open. The GitHub client has it. A Source without it
// learns which issues are open from one list of every open issue, and
// counts any other as done; see stateLookup.
type issueStater interface {
	// IssueState is "open" or "closed".
	IssueState(ctx context.Context, owner, name string, number int) (string, error)
}

// ClosedStore keeps the prerequisites read as closed in the database
// (*store.DB; #3696), so a new server copy, or the same one after a
// restart, uses a closed state read within closedFor instead of reading the
// issue again. Only closed states are kept; open and unreadable ones are
// read again, as before.
type ClosedStore interface {
	// SaveClosedIssue keeps that number was read as closed at at, and
	// deletes repo's rows older than keep and past most. It refuses a read
	// made before number was last reopened (ForgetClosedIssue, on any
	// copy) with an error that has IssueReopened() true (#3720).
	SaveClosedIssue(ctx context.Context, repo string, number int, at time.Time, keep time.Duration, most int) error
	// ClosedIssues is repo's issues read as closed after since, with when.
	ClosedIssues(ctx context.Context, repo string, since time.Time, most int) (map[int]time.Time, error)
	// ForgetClosedIssue marks number reopened now: its saved closed state
	// no longer counts, and a later save of a read made before now is
	// refused.
	ForgetClosedIssue(ctx context.Context, repo string, number int) error
}

// closedStoreWait bounds each database call of the After: lookup, so a
// slow database never holds a decision or a webhook long.
const closedStoreWait = 3 * time.Second

// Limits on the reads made to learn whether tasks are done.
const (
	// maxStateReads caps the single-issue reads one decision makes; a ref
	// past the cap counts as can't read until a later call reads it.
	maxStateReads = 20
	// maxStates caps the issue states remembered per repository.
	maxStates = 1000
	// maxStatesAll caps the states remembered in all: maxStates for each of
	// 100 repositories; past it the busiest organization's oldest goes.
	maxStatesAll = maxStates * 100
	// closedFor is how long a prerequisite read as closed is remembered.
	// Closed issues are seldom reopened, and with only maxStateReads reads
	// per decision a short memory would read the same first refs again each
	// time, so tasks waiting on later refs would never learn they are done.
	// Open and unreadable refs are read again after the task list's age.
	closedFor = 15 * time.Minute
)

// stateTTL is how long a remembered prerequisite state is used.
func (r *Router) stateTTL(s refState) time.Duration {
	if s == refClosed || s == refMissing {
		// A number the git host says doesn't exist is as settled as a
		// closed issue: remembered as long, so it costs no repeated reads.
		return closedFor
	}
	return r.taskTTL()
}

type refState int

const (
	refClosed refState = iota
	refOpen
	refUnreadable
	// refMissing: the git host says the issue doesn't exist (404 or 410).
	// For handing out work it counts exactly as refUnreadable (the task
	// waits); only the words differ (orderWait.missing).
	refMissing
)

type stateAt struct {
	at    time.Time
	state refState
	tool  string // the task tool that said so, for people; "" for the git host
}

// openList is every open issue number in a repository, read once a minute
// for Sources without issueStater.
type openList struct {
	at  time.Time
	ok  bool // false: the read failed
	set map[int]bool
}

// orderWaits says which of tasks wait for other tasks, by issue number:
// "#31", "#31 (can't read it)", or "each other: #31, #32" for a cycle. A
// task that waits for nothing is left out, and so is every task that isn't
// a GitHub issue (no Number) for now. It may read the git host, so callers
// hold no lock.
func (r *Router) orderWaits(ctx context.Context, repo string, snap *snapshot, tasks []Task) map[int]string {
	var out map[int]string
	for n, w := range r.orderWaitsDetail(ctx, repo, snap, tasks) {
		if out == nil {
			out = map[int]string{}
		}
		out[n] = w.text
	}
	return out
}

// missingNote follows a ref in a wait text when the git host says the issue
// doesn't exist; an unreadable one gets "(can't read it)" instead.
const missingNote = " (doesn't exist)"

// missingWaits is the numbers a wait text from orderWaits marks as not
// existing.
func missingWaits(w string) []int {
	var out []int
	for _, part := range strings.Split(w, ", ") {
		if ref, ok := strings.CutSuffix(part, missingNote); ok {
			if n := issueNumber(ref); n > 0 {
				out = append(out, n)
			}
		}
	}
	return out
}

// orderWait is one task's wait from orderWaitsDetail.
type orderWait struct {
	text string
	// notTasks are the open issues it waits for that aren't tasks: not
	// ready in any task source, no claim and no open pull request. only is
	// true when that is all it waits for, so only a person can release it.
	// An unreadable ref is never counted here (fail closed).
	notTasks []int
	only     bool
	// missing are the After: numbers the git host says don't exist. They
	// are also in text (missingNote): the task waits either way.
	missing []int
}

// orderWaitsDetail is orderWaits with what each wait is.
func (r *Router) orderWaitsDetail(ctx context.Context, repo string, snap *snapshot, tasks []Task) map[int]orderWait {
	deps := map[int][]int{}
	var order []int
	ready := map[int]bool{}
	for _, t := range tasks {
		if t.Number > 0 {
			ready[t.Number] = true
		}
	}
	for _, t := range tasks {
		if t.Number <= 0 {
			continue
		}
		var nums []int
		for _, ref := range t.after {
			n := issueNumber(ref)
			if n > 0 && n != t.Number { // a task never waits for itself
				nums = append(nums, n)
			}
		}
		if len(nums) > 0 {
			if _, dup := deps[t.Number]; !dup {
				order = append(order, t.Number)
			}
			deps[t.Number] = nums
		}
	}
	if len(deps) == 0 {
		return nil
	}
	out := map[int]orderWait{}
	for _, n := range order {
		if c := cycleOf(n, deps, ready); len(c) > 0 {
			out[n] = orderWait{text: "each other: " + refList(c)}
		}
	}
	openPR := map[int]bool{}
	claimed := map[int]bool{}
	for _, f := range snap.inFlight {
		if f.PR != 0 {
			openPR[f.PR] = true
		} else if n := issueNumber(f.holds); n > 0 {
			claimed[n] = true
		}
	}
	look := &stateLookup{r: r, ctx: ctx, repo: repo, budget: maxStateReads}
	for _, n := range order {
		if _, ok := out[n]; ok {
			continue
		}
		var waits []string
		var notTasks, missing []int
		other := false // waits for a task, or for a ref it can't read
		for _, p := range deps[n] {
			ref := "#" + strconv.Itoa(p)
			if ready[p] || openPR[p] || claimed[p] {
				waits = append(waits, ref)
				other = true
				continue
			}
			s := look.state(p)
			switch s {
			case refOpen:
				waits = append(waits, ref)
				notTasks = append(notTasks, p)
			case refUnreadable, refMissing:
				other = true
				if s == refMissing {
					waits = append(waits, ref+missingNote)
					missing = append(missing, p)
				} else {
					waits = append(waits, ref+" (can't read it)")
				}
			}
		}
		if len(waits) > 0 {
			out[n] = orderWait{text: strings.Join(waits, ", "), notTasks: notTasks, only: len(notTasks) > 0 && !other, missing: missing}
		}
	}
	return out
}

// cycleOf is the tasks that wait for each other with n (n included), in
// number order, or nil when n is in no cycle. Only ready tasks are
// followed: the router has not read the others' text.
func cycleOf[K cmp.Ordered](n K, deps map[K][]K, ready map[K]bool) []K {
	from := reach(n, deps, ready)
	if !from[n] {
		return nil
	}
	var c []K
	for m := range from {
		if reach(m, deps, ready)[n] {
			c = append(c, m)
		}
	}
	slices.Sort(c)
	return c
}

// reach is every ready task n waits for, directly or through others.
func reach[K comparable](n K, deps map[K][]K, ready map[K]bool) map[K]bool {
	seen := map[K]bool{}
	stack := []K{n}
	for len(stack) > 0 {
		m := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, p := range deps[m] {
			if ready[p] && !seen[p] {
				seen[p] = true
				stack = append(stack, p)
			}
		}
	}
	return seen
}

func refList(nums []int) string {
	refs := make([]string, len(nums))
	for i, n := range nums {
		refs[i] = "#" + strconv.Itoa(n)
	}
	return strings.Join(refs, ", ")
}

// stateLookup answers whether issues are open for one decision, reusing
// reads made within the task list's cache time.
//
// Sources with issueStater get one bounded single read per ref. The list
// path (one list of every open issue) is only for Sources without it, and
// it is weaker: a ref missing from the list counts as done, so a typo, a
// deleted or moved issue, or one the list leaves out counts as done, and a
// list cut short (GitHub's OpenIssues stops at 1,000) can count an open
// issue as done. New adapters should implement IssueState.
type stateLookup struct {
	r      *Router
	ctx    context.Context
	repo   string
	budget int
	list   *openList // the list read during this decision, even if it failed
	// saved: the closed states saved in the database (ClosedStore), read
	// once per decision at the first ref memory doesn't answer, under
	// savedGen; nil when none could be read.
	saved     map[int]time.Time
	savedRead bool
	savedGen  uint64
}

func (l *stateLookup) state(n int) refState {
	r := l.r
	key := strings.ToLower(l.repo)
	now := r.now()
	owner, name, _ := strings.Cut(l.repo, "/")
	reader, single := r.SrcOf(l.repo).(issueStater)
	r.mu.Lock()
	gen := r.gen[key]
	if single {
		if s, ok := r.stateOf(key, n); ok && now.Sub(s.at) < r.stateTTL(s.state) {
			r.mu.Unlock()
			return s.state
		}
	} else if o, ok := r.allOpen[key]; ok && now.Sub(o.at) < r.taskTTL() {
		r.mu.Unlock()
		return listState(o, n)
	}
	r.mu.Unlock()

	if !single {
		if l.list != nil {
			return listState(*l.list, n)
		}
		issues, err := r.openIssues(l.ctx, owner, name)
		o := openList{at: now, ok: err == nil, set: map[int]bool{}}
		for _, is := range issues {
			o.set[is.Number] = true
		}
		l.list = &o
		r.mu.Lock()
		if err == nil {
			r.rememberFollowUps(key, issues, now)
		}
		if r.gen[key] == gen && err == nil {
			if r.allOpen == nil {
				r.allOpen = map[string]openList{}
			}
			r.allOpen[key] = o
		}
		r.mu.Unlock()
		return listState(o, n)
	}

	if l.savedClosed(n) {
		return refClosed
	}
	if l.budget <= 0 {
		return refUnreadable
	}
	l.budget--
	st, err := reader.IssueState(l.ctx, owner, name, n)
	s := refUnreadable
	switch {
	case issueGone(err):
		s = refMissing
	case err != nil:
	case strings.EqualFold(st, "open"):
		s = refOpen
	case strings.EqualFold(st, "closed"):
		s = refClosed
	}
	r.mu.Lock()
	if r.gen[key] != gen {
		r.mu.Unlock()
		return s
	}
	r.remember(key, n, stateAt{at: now, state: s})
	r.mu.Unlock()
	if s == refClosed && r.saveClosed(l.ctx, l.repo, n, now, gen) {
		return refOpen // reopened since the read, on another copy
	}
	return s
}

// stateKey is one remembered prerequisite: repo (lower case) and issue.
type stateKey struct {
	repo string
	n    int
}

// stateOwner is the group states are evicted by: the repository's owner.
func stateOwner(k stateKey) string { return repoOwner(k.repo) }

// remember keeps n's state in memory for repo key. When the cache is full
// the busiest organization gives up its least recently used state (#3508),
// so no other organization's states are read again. The caller holds r.mu.
func (r *Router) remember(key string, n int, st stateAt) {
	if r.states == nil {
		r.states = listcache.NewLRU[stateKey, stateAt](maxStatesAll, maxStatesAll, stateOwner)
	}
	r.states.Put(stateKey{key, n}, st)
}

// stateOf is n's remembered state for repo key. The caller holds r.mu.
func (r *Router) stateOf(key string, n int) (stateAt, bool) {
	if r.states == nil {
		return stateAt{}, false
	}
	return r.states.Get(stateKey{key, n})
}

// forgetState drops n's remembered state for repo key. The caller holds
// r.mu.
func (r *Router) forgetState(key string, n int) {
	if r.states != nil {
		r.states.Delete(stateKey{key, n})
	}
}

// repoStates is a copy of repo key's remembered states, without marking
// them used. The caller holds r.mu.
func (r *Router) repoStates(key string) map[int]stateAt {
	out := map[int]stateAt{}
	if r.states == nil {
		return out
	}
	r.states.Range(func(k stateKey, v stateAt) bool {
		if k.repo == key {
			out[k.n] = v
		}
		return true
	})
	return out
}

// dropOpenStates forgets repo key's states other than closed and missing
// ones. The caller holds r.mu.
func (r *Router) dropOpenStates(key string) {
	for n, st := range r.repoStates(key) {
		if st.state != refClosed && st.state != refMissing {
			r.states.Delete(stateKey{key, n})
		}
	}
}

// savedClosed is whether n was saved as closed (ClosedStore) within
// closedFor, by any server copy; it then keeps that state in memory with
// the time it was read. Saved states are read once per decision. A
// database that can't be read, a change to the repository since they were
// read (a reopened issue among them), or a row older than a delete that
// failed (forgetSavedClosed) answers false: the git host is read, as without
// the database.
func (l *stateLookup) savedClosed(n int) bool {
	r := l.r
	if r.Closed == nil {
		return false
	}
	key := strings.ToLower(l.repo)
	if !l.savedRead {
		l.savedRead = true
		r.mu.Lock()
		l.savedGen = r.gen[key]
		r.mu.Unlock()
		ctx, cancel := context.WithTimeout(l.ctx, closedStoreWait)
		saved, err := r.Closed.ClosedIssues(ctx, l.repo, r.now().Add(-closedFor), maxStates)
		cancel()
		if err != nil {
			r.logger().Debug("after: couldn't read the saved closed issues; reading them from the git host", "repo", l.repo, "err", err)
		} else {
			l.saved = saved
		}
	}
	at, ok := l.saved[n]
	now := r.now()
	if !ok || now.Sub(at) >= closedFor || at.After(now) {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.gen[key] != l.savedGen {
		return false // something changed since they were read
	}
	if mark, ok := r.unforgotten[key]; ok {
		if now.Sub(mark) >= closedFor {
			delete(r.unforgotten, key)
		} else if !at.After(mark) {
			return false
		}
	}
	r.remember(key, n, stateAt{at: at, state: refClosed})
	return true
}

// saveClosed saves that n was read as closed at at (ClosedStore), for
// every server copy. If repo changed while it was saved (gen moved: a
// reopened issue bumps it, RestoreTask), the row is deleted again, so a
// read made before a reopen is never left saved. If the store refuses it
// (n was reopened on another copy after the read, #3720), this copy
// forgets the read too, reads n again at the next decision, and the answer
// is true: the decision counts n as open.
func (r *Router) saveClosed(ctx context.Context, repo string, n int, at time.Time, gen uint64) (reopenedSince bool) {
	if r.Closed == nil {
		return false
	}
	key := strings.ToLower(repo)
	c, cancel := context.WithTimeout(context.WithoutCancel(ctx), closedStoreWait)
	err := r.Closed.SaveClosedIssue(c, repo, n, at, closedFor, maxStates)
	cancel()
	if reopened(err) {
		// Another copy got the "reopened" event after this read: the read
		// is out of date, here too.
		r.mu.Lock()
		if s, ok := r.stateOf(key, n); ok && s.state == refClosed && !s.at.After(at) {
			r.forgetState(key, n)
		}
		r.mu.Unlock()
		return true
	}
	if err != nil {
		r.logger().Debug("after: couldn't save a closed issue; it is read again after a restart", "repo", repo, "issue", n, "err", err)
		return false
	}
	r.mu.Lock()
	moved := r.gen[key] != gen
	r.mu.Unlock()
	if moved {
		r.forgetSavedClosed(repo, n)
	}
	return false
}

// forgetSavedClosed marks n reopened in the database (ClosedStore): its
// saved closed state no longer counts, and no copy can save a read made
// before it (#3720). If that fails,
// this copy uses no saved state of repo read before now for closedFor, the
// longest any saved state counts (fail closed).
func (r *Router) forgetSavedClosed(repo string, n int) {
	if r.Closed == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), closedStoreWait)
	err := r.Closed.ForgetClosedIssue(ctx, repo, n)
	cancel()
	if err == nil {
		return
	}
	r.logger().Warn("after: couldn't delete a reopened issue's saved state; this server reads the repository's prerequisites again", "repo", repo, "issue", n, "err", err)
	key := strings.ToLower(repo)
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.unforgotten == nil {
		r.unforgotten = map[string]time.Time{}
	}
	for k, at := range r.unforgotten { // bounded: marks last closedFor
		if now.Sub(at) >= closedFor {
			delete(r.unforgotten, k)
		}
	}
	r.unforgotten[key] = now
}

// reopened is whether err is a ClosedStore's refusal of a read made before
// the issue was reopened.
func reopened(err error) bool {
	var r interface{ IssueReopened() bool }
	return errors.As(err, &r) && r.IssueReopened()
}

// listState reads n's state from a list of open issues: in it is open,
// missing is done, and a failed read can't tell.
func listState(o openList, n int) refState {
	switch {
	case !o.ok:
		return refUnreadable
	case o.set[n]:
		return refOpen
	}
	return refClosed
}

// NotTaskWait is a task that waits only for open issues that aren't tasks
// for agents, so nothing but a person can release it (#4394).
type NotTaskWait struct {
	Ref string   // the waiting task, "#355"
	On  []string // the issues it waits for, "#352"
	// Since is when the task was written (Task.Order).
	Since time.Time
}

// NotTaskWaits lists repo's tasks that wait only for open issues that
// aren't tasks (not ready, no claim, no open pull request), from the
// cached task list and the cached state reads orderWaits already makes. An
// unreadable ref is left out: it keeps its "(can't read it)" wait.
func (r *Router) NotTaskWaits(ctx context.Context, repo string) []NotTaskWait {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return nil
	}
	tasks, err := r.openTasks(ctx, repo)
	if err != nil {
		return nil
	}
	detail := r.orderWaitsDetail(ctx, repo, snap, tasks)
	var out []NotTaskWait
	for _, t := range tasks {
		if w, ok := detail[t.Number]; ok && t.Number > 0 && w.only {
			out = append(out, NotTaskWait{Ref: t.Ref, On: notTaskRefs(w.notTasks), Since: t.Order})
		}
	}
	return out
}

func notTaskRefs(nums []int) []string {
	refs := make([]string, len(nums))
	for i, n := range nums {
		refs[i] = "#" + strconv.Itoa(n)
	}
	return refs
}

// BlockerRoot is where a wait on one issue really ends (BlockerRoots).
type BlockerRoot struct {
	Ref string // the first thing nobody can take; "" when Gone
	// NotTask: Ref is open but isn't a task for agents, so only a person can
	// release the wait.
	NotTask bool
	// Gone: the issue is closed and nothing open follows it.
	Gone bool
}

// BlockerRoots follows each blocker's After: chain to the first thing
// nobody can take, for the report's "Waiting on one task". waiting maps a
// blocker ("#4134") to the tasks that waited on it. A task that is ready or
// held by an agent, with nothing it waits for still open, is its own root;
// an open issue that isn't a task is a NotTask root; a closed blocker is
// replaced by what the tasks that waited on it still wait for (Gone when
// nothing). It reads only the cached task list and state reads
// orderWaits makes, within their bounds. An unreadable ref is its own root
// (fail closed: nothing is rewritten).
func (r *Router) BlockerRoots(ctx context.Context, repo string, waiting map[string][]string) map[string]BlockerRoot {
	snap, err := r.view(ctx, repo)
	if err != nil {
		return nil
	}
	tasks, err := r.openTasks(ctx, repo)
	if err != nil {
		return nil
	}
	afters := map[int][]int{}
	byRef := map[string]Task{}
	for _, t := range tasks {
		byRef[t.Ref] = t
		if t.Number <= 0 {
			continue
		}
		afters[t.Number] = nil
		for _, ref := range t.after {
			if n := issueNumber(ref); n > 0 && n != t.Number {
				afters[t.Number] = append(afters[t.Number], n)
			}
		}
	}
	taken := map[int]bool{}
	for _, f := range snap.inFlight {
		if f.PR != 0 {
			taken[f.PR] = true
		} else if n := issueNumber(f.holds); n > 0 {
			taken[n] = true
		}
	}
	look := &stateLookup{r: r, ctx: ctx, repo: repo, budget: maxStateReads}
	var resolve func(n int, seen map[int]bool) (BlockerRoot, bool)
	resolve = func(n int, seen map[int]bool) (BlockerRoot, bool) {
		ref := "#" + strconv.Itoa(n)
		if seen[n] {
			return BlockerRoot{}, false
		}
		seen[n] = true
		if deps, ok := afters[n]; ok {
			for _, p := range deps {
				if root, ok := resolve(p, seen); ok {
					return root, true
				}
			}
			return BlockerRoot{Ref: ref}, true
		}
		if taken[n] {
			return BlockerRoot{Ref: ref}, true
		}
		switch look.state(n) {
		case refOpen:
			return BlockerRoot{Ref: ref, NotTask: true}, true
		case refUnreadable:
			return BlockerRoot{Ref: ref}, true
		}
		return BlockerRoot{}, false // closed or missing: over
	}
	out := make(map[string]BlockerRoot, len(waiting))
	for blocker, who := range waiting {
		n := issueNumber(blocker)
		if n <= 0 {
			continue
		}
		if root, ok := resolve(n, map[int]bool{}); ok {
			out[blocker] = root
			continue
		}
		// Closed: what the tasks that waited on it still wait for.
		found := false
		for _, w := range who {
			for _, p := range afters[byRef[w].Number] {
				if p == n {
					continue
				}
				if root, ok := resolve(p, map[int]bool{n: true}); ok {
					out[blocker], found = root, true
					break
				}
			}
			if found {
				break
			}
		}
		if !found {
			out[blocker] = BlockerRoot{Gone: true}
		}
	}
	return out
}

// afterOnlyPR is the number of the one open pull request a task waits only
// for through After: (#5593), or 0. waits is the wait text from
// orderWaitsDetail. It counts only when every ref is a plain open issue
// (none missing, unreadable or in a cycle) and exactly one open pull
// request closes all of them, isn't done elsewhere and isn't set aside.
// It reads the snapshot only: no git host call.
func afterOnlyPR(waits string, open []InFlight, aside map[int]bool) int {
	var nums []int
	for _, part := range strings.Split(waits, ", ") {
		n := issueNumber(part)
		if n <= 0 || part != "#"+strconv.Itoa(n) {
			return 0
		}
		nums = append(nums, n)
	}
	if len(nums) == 0 {
		return 0
	}
	found := 0
	for _, f := range open {
		if f.PR == 0 || f.doneBy != 0 || aside[f.PR] {
			continue
		}
		all := true
		for _, n := range nums {
			if !slices.Contains(f.closes, n) {
				all = false
				break
			}
		}
		if !all {
			continue
		}
		if found != 0 {
			return 0
		}
		found = f.PR
	}
	return found
}
