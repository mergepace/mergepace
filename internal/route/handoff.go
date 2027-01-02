package route

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/lease"
)

// Pending hand-offs (#6256, part 2 of #6213). A builder that pushed its
// work but couldn't open the pull request gives its claim back with the
// branch (release_claim's pushed_branch). Mergepace saves it with the task
// (HandoffStore, in the database, so a restart or another server copy sees
// it), and while it is saved:
//
//   - the files the claim held stay held for every other task, as an open
//     pull request holds them (handoffBusy);
//   - the task itself is handed out only as a continuation: next_task and
//     claim_task answer with continue_branch, and the instructions say to
//     finish the work on that branch and open the pull request from it.
//
// The hand-off ends when a pull request opens from that branch (the open
// pull requests' list, read again on the git host's pull request events),
// or when the task's issue is closed (the ready list, or its state as
// After: reads it). Nothing polls for it. A row older than handoffKeep
// ends by itself, so a branch nobody finishes never holds files forever.
//
// The branch is a plain string, and only the branch Mergepace named for
// the task (or a numbered one after it) is saved: the web side checks it
// before it calls SaveHandoff.

// Handoff is one saved hand-off: Task's work is on Branch, whose pull
// request isn't open yet. Paths are the files the claim held. Why is the
// builder's one line, kept as data and never read as an instruction.
type Handoff struct {
	Task    string
	Branch  string
	Why     string
	Agent   string
	Paths   []string
	SavedAt time.Time
	// LastError is why Mergepace's last try at opening the pull request
	// failed, in plain words ("" when none did). It is saved beside the
	// hand-off; the builder never sends it.
	LastError string
}

// UnfinishedWhy is the Why of a hand-off Mergepace saved itself, for a run
// that stopped, or gave its task back, without handing its pushed branch
// over (#1453): the work on it may be half-done.
const UnfinishedWhy = "the run ended without handing its pushed branch back"

// Unfinished says whether h's work may be half-done: the next builder
// continues it, and no pull request is opened from it before that. A
// builder that sends the same words only makes its own branch wait for the
// next builder.
func (h Handoff) Unfinished() bool { return h.Why == UnfinishedWhy }

// HandoffStore keeps the hand-offs in the database (*store.DB).
type HandoffStore interface {
	// SaveHandoff keeps h for repo (one per task: a later one replaces
	// it), and bounds repo's rows by keep and most.
	SaveHandoff(ctx context.Context, repo string, h Handoff, keep time.Duration, most int) error
	// Handoffs is repo's saved hand-offs, at most most, the newest first.
	Handoffs(ctx context.Context, repo string, most int) ([]Handoff, error)
	// EndHandoff deletes repo's hand-off of task saved at or before
	// through.
	EndHandoff(ctx context.Context, repo, task string, through time.Time) error
}

const (
	// handoffKeep is how long a hand-off is kept at most.
	handoffKeep = 7 * 24 * time.Hour
	// maxHandoffs caps a repository's saved hand-offs, and those one
	// decision reads.
	maxHandoffs = 200
	// handoffStoreWait bounds each database call.
	handoffStoreWait = 3 * time.Second
	// MaxHandoffBranch is the longest branch name a hand-off keeps.
	MaxHandoffBranch = 255
)

// ErrNoHandoffs: hand-offs aren't kept on this server (no database).
var ErrNoHandoffs = errString("Mergepace can't keep a pushed branch on this server. Leave pushed_branch out, and comment on the task's issue which branch holds the work.")

type errString string

func (e errString) Error() string { return string(e) }

// SaveHandoff saves that l's task's work is on branch (checked by the
// caller), with why, as of now. It is called before the claim is given
// back, so no other task is handed l's files in between. An error saves
// nothing: the caller keeps the claim and says so.
func (r *Router) SaveHandoff(ctx context.Context, l lease.Lease, branch, why string) error {
	if r.Handoffs == nil {
		return ErrNoHandoffs
	}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	defer cancel()
	return r.Handoffs.SaveHandoff(cctx, l.Repo, Handoff{Task: l.Task, Branch: branch, Why: why, Agent: l.Agent,
		Paths: slices.Clone(l.Paths), SavedAt: r.now()}, handoffKeep, maxHandoffs)
}

// readHandoffs is repo's hand-offs in force, by task ref (lower case).
// Each one whose branch an open pull request (not a fork's) in snap comes
// from, or whose task's issue is closed, ends here: it is deleted, and
// left out. One older than handoffKeep is left out (the next save deletes
// it). Without a HandoffStore, or when the rows can't be read, none is in
// force (as before hand-offs were kept).
func (r *Router) readHandoffs(ctx context.Context, repo string, snap *snapshot) map[string]Handoff {
	if r.Handoffs == nil || snap == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	saved, err := r.Handoffs.Handoffs(cctx, repo, maxHandoffs)
	cancel()
	if err != nil {
		r.logger().Warn("route: couldn't read the pushed branches waiting for their pull requests", "repo", repo, "err", err)
		return nil
	}
	if len(saved) == 0 {
		return nil
	}
	opened := map[string]bool{}
	for _, f := range snap.inFlight {
		if f.PR != 0 && !f.fork && f.Branch != "" {
			opened[f.Branch] = true
		}
	}
	now := r.now()
	out := map[string]Handoff{}
	var ended []Handoff
	for _, h := range saved {
		key := strings.ToLower(h.Task)
		if _, dup := out[key]; dup || now.Sub(h.SavedAt) >= handoffKeep {
			continue
		}
		if opened[h.Branch] {
			ended = append(ended, h)
			continue
		}
		out[key] = h
	}
	for _, key := range r.handoffsClosed(ctx, repo, slices.Sorted(maps.Keys(out))) {
		ended = append(ended, out[key])
		delete(out, key)
	}
	for _, h := range ended {
		// Through the ended row's own time, never now: a hand-off another
		// copy saves for the task after the read is kept.
		cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
		err := r.Handoffs.EndHandoff(cctx, repo, h.Task, h.SavedAt)
		cancel()
		if err != nil {
			// Ended for this decision all the same; the next one deletes it.
			r.logger().Warn("route: couldn't end a pushed branch's hand-off", "repo", repo, "task", h.Task, "err", err)
		}
	}
	r.tellWaiting(repo, out)
	return out
}

// OnHandoffsWaiting sets f, told after each decision's read the hand-offs
// still waiting for their pull requests in repo (any order, never empty),
// and when the repository's last event arrived on this copy (zero: none
// seen). f runs on the decision's own goroutine, so it must return at
// once and start any slow work on its own. The web side opens their pull
// requests with it when handoff.open_pull_request is on (#6283): a
// decision follows each event, so no timer is needed.
func (r *Router) OnHandoffsWaiting(f func(repo string, waiting []Handoff, lastEvent time.Time)) {
	r.onHandoffs.Store(&f)
}

// tellWaiting tells OnHandoffsWaiting's function about waiting, when set.
func (r *Router) tellWaiting(repo string, waiting map[string]Handoff) {
	if len(waiting) == 0 {
		return
	}
	p := r.onHandoffs.Load()
	if p == nil || *p == nil {
		return
	}
	f := *p
	list := make([]Handoff, 0, len(waiting))
	for _, key := range slices.Sorted(maps.Keys(waiting)) {
		h := waiting[key]
		h.Paths = slices.Clone(h.Paths)
		list = append(list, h)
	}
	f(repo, list, r.lastEvent(repo))
}

// lastEvent is when Changed was last called for repo on this copy (zero:
// never, or forgotten).
func (r *Router) lastEvent(repo string) time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.changedAt == nil {
		return time.Time{}
	}
	at, _ := r.changedAt.Get(strings.ToLower(repo))
	return at
}

// handoffsClosed is the refs among keys (lower case) whose issue is closed:
// a task in the ready list is open with no read; any other issue's state
// is read as After: reads it (remembered, and a bounded number a
// decision). Open, unreadable, a task that isn't an issue or a task list
// that can't be read count as open (the hand-off stays: fail closed).
func (r *Router) handoffsClosed(ctx context.Context, repo string, keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	list, err := r.openTasks(ctx, repo)
	if err != nil {
		return nil
	}
	ready := map[string]bool{}
	for _, t := range list {
		ready[strings.ToLower(t.Ref)] = true
	}
	look := &stateLookup{r: r, ctx: ctx, repo: repo, budget: maxStateReads}
	var out []string
	for _, key := range keys {
		if n := issueNumber(key); n > 0 && !ready[key] && look.state(n) == refClosed {
			out = append(out, key)
		}
	}
	return out
}

// handoffBusy is the files of the hand-offs in force as work in progress:
// each one holds its claim's files for every other task, never for its
// own (firstClash passes over it).
func handoffBusy(handoffs map[string]Handoff) []InFlight {
	var out []InFlight
	for _, key := range slices.Sorted(maps.Keys(handoffs)) {
		h := handoffs[key]
		if len(h.Paths) == 0 {
			continue
		}
		out = append(out, InFlight{Source: "the pushed branch " + h.Branch + " of " + h.Task + ", waiting for its pull request",
			Paths: slices.Clone(h.Paths), holds: h.Task, reservedFor: key})
	}
	return out
}

// heldFor is what the saved rows hold for one decision (ws, from
// readWaits): the files reserved for tasks whose waits ended, those of
// the pushed branches waiting for their pull requests, and those of the
// interrupted tasks (interrupted.go).
func (r *Router) heldFor(repo string, ws waitState) []InFlight {
	return slices.Concat(r.reservedBusy(repo, ws.reserved), handoffBusy(ws.handoffs), interruptedBusy(ws.interrupted))
}

// continueFor sets res.ContinueBranch when res hands out a task with a
// hand-off saved (the decision that made res ended the ones a pull request
// or a closed issue ended): the claim continues the work on that branch. It
// also sets res.Past (pastFor). A read that fails leaves res as it is.
func (r *Router) continueFor(ctx context.Context, repo string, res Result) Result {
	if res.Status != Assigned || res.Task == nil || res.ContinueBranch != "" {
		return res
	}
	h, ok := r.savedHandoff(ctx, repo, res.Task.Ref)
	if ok {
		res.ContinueBranch = h.Branch
	}
	res.Past = r.pastFor(ctx, repo, res, h)
	return res
}

// pastFor is what is known of the runs before the claim res grants (#1473;
// docs/design/resume/README.md, section 4), nil when no run is known to have
// left the task unfinished: none stopped holding it (interrupted.go), left
// a branch without handing it over (h, the task's hand-off, if any), was
// taken over or gave it back with a line, and no pull request is open for it. A claim renewed goes on
// with its own work: nil. When another run stopped, its claim is told it was
// taken over at its next call (lease.Store.WentOn).
func (r *Router) pastFor(ctx context.Context, repo string, res Result, h Handoff) *interrupted.Past {
	if res.Lease == nil || !res.Lease.Renewed.IsZero() || res.Task.Ref == FixMainRef {
		return nil
	}
	p := &interrupted.Past{Stop: r.savedStop(ctx, repo, res.Task.Ref), Pushed: h.Branch}
	if p.Stop != nil {
		if _, err := r.Leases.WentOn(repo, res.Task.Ref, res.Lease.Agent); err != nil {
			r.logger().Warn("route: couldn't tell a stopped run that its task went on", "repo", repo, "task", res.Task.Ref, "err", err)
		}
	}
	if res.Own != nil {
		p.PR, p.Pushed = res.Own.Number, res.Own.Branch
	}
	p.Line = r.leftLine(ctx, repo, res.Task.Ref, h)
	if p.Stop == nil && !h.Unfinished() && p.PR == 0 && res.Lease.From == "" && p.Line == "" {
		return nil
	}
	if snap := r.cachedSnapshot(repo); snap != nil {
		p.Main = snap.branch
	}
	return p
}

// savedStop is repo's stop of task as saved now, nil when there is none or
// it can't be read.
func (r *Router) savedStop(ctx context.Context, repo, task string) *interrupted.Stop {
	st := r.interruptedStore()
	if st == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	defer cancel()
	saved, err := st.InterruptedTasks(cctx, repo, maxInterrupted)
	if err != nil {
		return nil
	}
	for _, s := range saved {
		if strings.EqualFold(s.Task, task) && r.now().Sub(s.At) < interruptedKeep {
			return &s
		}
	}
	return nil
}

// leftLine is the one line the last run of task sent about its work: the
// why of its hand-off h, or of its claim given back (release_claim's why).
// "" when it sent none, or that can't be read. Outside text.
func (r *Router) leftLine(ctx context.Context, repo, task string, h Handoff) string {
	if h.Why != "" && !h.Unfinished() {
		return h.Why
	}
	if r.GiveBacks == nil {
		return ""
	}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	defer cancel()
	all, err := r.GiveBacks.GiveBacks(cctx, repo, []string{task})
	if err != nil || len(all[task]) == 0 {
		return ""
	}
	if g := all[task][0]; g.Why != RunEndedWhy && r.now().Sub(g.At) < handoffKeep { // the newest is first
		return g.Why
	}
	return ""
}

// savedHandoff is repo's hand-off of task as saved now (one the next
// decision hasn't ended yet), and whether there is one. Without a
// HandoffStore, or when the rows can't be read, there is none.
func (r *Router) savedHandoff(ctx context.Context, repo, task string) (Handoff, bool) {
	if r.Handoffs == nil {
		return Handoff{}, false
	}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	saved, err := r.Handoffs.Handoffs(cctx, repo, maxHandoffs)
	cancel()
	if err != nil {
		return Handoff{}, false
	}
	for _, h := range saved {
		if strings.EqualFold(h.Task, task) && r.now().Sub(h.SavedAt) < handoffKeep {
			return h, true
		}
	}
	return Handoff{}, false
}

// HandedOutTask is repo's task ref as the cached ready list has it (its
// title, Paths, labels and tier, from which its branch is named), and
// whether it is there. It never reads the git host.
func (r *Router) HandedOutTask(repo, ref string) (Task, bool) {
	t, ok := r.cachedFull(repo, ref)
	t.Paths = slices.Clone(t.Paths)
	return t, ok
}
