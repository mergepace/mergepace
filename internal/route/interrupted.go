package route

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
)

// Interrupted tasks (docs/design/resume/README.md, section 3; #1467). A run
// that stops while it holds a claim (out of credits, a time limit, a crash)
// with no hand-off of its own and no pull request for its task leaves the
// task interrupted, not failed. The web side tells the router when such a
// claim ends (NoteInterrupted: the claim ran out, stalled, or its run
// ended), after it looked on the git host for the branch the run pushed.
// The stop is saved in the database (InterruptedStore), so a restart or
// another server copy reads the same, and while it is saved:
//
//   - the claim given back with it isn't counted toward "given back twice"
//     (NoteGiveBack);
//   - the files the claim held stay held for every other task
//     (interruptedBusy), and the next claim on the task takes them;
//   - the task goes first among the tasks of its label (markInterrupted,
//     keptFirst);
//   - after interrupted.Most stops in a row with nothing new pushed, the
//     task is set aside for a person like one given back too often
//     (markGiveBacksBy): its files are free then, and Hand it out again on
//     Today starts it over (HandOutAgain).
//
// The stop ends when a pull request for the task opens or its issue
// closes (read on each decision, as the hand-offs are), when a claim on it
// is given back and counted, or after interruptedKeep.

// InterruptedStore keeps the interrupted tasks (*store.DB). A HandoffStore
// that is one keeps them beside the hand-offs (Router.Handoffs): without
// it no stop is kept, and every claim ends as before.
type InterruptedStore interface {
	// SaveInterrupted keeps s for repo, counted after the task's stop
	// before it (interrupted.After), returns it as kept, and bounds repo's
	// rows by keep and most.
	SaveInterrupted(ctx context.Context, repo string, s interrupted.Stop, keep time.Duration, most int) (interrupted.Stop, error)
	// InterruptedTasks is repo's stops, at most most, the newest first.
	InterruptedTasks(ctx context.Context, repo string, most int) ([]interrupted.Stop, error)
	// EndInterrupted deletes repo's stop of task saved at or before
	// through.
	EndInterrupted(ctx context.Context, repo, task string, through time.Time) error
}

const (
	// interruptedKeep is how long a stop is kept at most.
	interruptedKeep = 7 * 24 * time.Hour
	// maxInterrupted caps a repository's saved stops, and those one
	// decision reads.
	maxInterrupted = 200
)

// interruptedStore is the router's InterruptedStore, nil when none.
func (r *Router) interruptedStore() InterruptedStore {
	s, _ := r.Handoffs.(InterruptedStore)
	return s
}

// RunWork is what the web side found on the git host of an ended run's
// work: the head of the branch Mergepace named for its task ("" when none
// was found), when that commit was made (zero: not known), and whether its
// work was handed in (a pull request is open or merged from it).
type RunWork struct {
	Head     string
	SavedAt  time.Time
	HandedIn bool
}

// NoteInterrupted saves that claim l ended with its run stopped (why, one
// of interrupted's Why words, "" when not known) and w found of its work,
// unless a pull request for its task is open (w, or the cached read of the
// open pull requests: no call to the git host): the work was handed in. The
// fix-main claim is never one. It is called before l is given back, so the
// give-back that follows isn't counted. It says whether the stop was saved;
// a save that fails is logged, and the claim ends as before.
func (r *Router) NoteInterrupted(ctx context.Context, l lease.Lease, why string, w RunWork) bool {
	st := r.interruptedStore()
	if st == nil || l.Task == "" || l.Task == FixMainRef || w.HandedIn {
		return false
	}
	if snap := r.cachedSnapshot(l.Repo); snap != nil && takenFold(r.taken(l.Repo, snap, nil), l.Task) {
		return false
	}
	_, start, _ := launcher.StartIDFromAgent(l.Agent)
	s := interrupted.Stop{Task: l.Task, Start: start, Account: lease.Owner(l.Agent), Agent: l.Agent, Why: why,
		Head: w.Head, SavedAt: w.SavedAt, Paths: slices.Clone(l.Paths), At: r.now()}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	saved, err := st.SaveInterrupted(cctx, l.Repo, s, interruptedKeep, maxInterrupted)
	cancel()
	if err != nil {
		r.logger().Warn("route: couldn't save an interrupted task; its claim ends as before", "repo", l.Repo, "task", l.Task, "err", err)
		return false
	}
	r.noteRelease(l.Repo, l.Task, func(n *releaseNote) { n.interrupted = true })
	if err := r.Leases.NoteInterrupted(l); err != nil {
		r.logger().Warn("route: couldn't remember a stopped run's claim; it won't be told when its task goes on", "repo", l.Repo, "task", l.Task, "err", err)
	}
	r.logger().Info("route: a run stopped holding its claim: its task is interrupted", "repo", l.Repo, "task", l.Task,
		"why", why, "in_a_row", saved.InARow)
	return true
}

// takenFold is taken[task], any case.
func takenFold(taken map[string]bool, task string) bool {
	for ref := range taken {
		if strings.EqualFold(ref, task) {
			return true
		}
	}
	return false
}

// readInterrupted is repo's stops in force, by task ref (lower case). Each
// one whose task a pull request in snap is open for, or whose issue is
// closed, ends here: it is deleted, and left out. One older than
// interruptedKeep is left out (the next save deletes it). Without an
// InterruptedStore, or when the rows can't be read, none is in force.
func (r *Router) readInterrupted(ctx context.Context, repo string, snap *snapshot) map[string]interrupted.Stop {
	st := r.interruptedStore()
	if st == nil || snap == nil {
		return nil
	}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	saved, err := st.InterruptedTasks(cctx, repo, maxInterrupted)
	cancel()
	if err != nil {
		r.logger().Warn("route: couldn't read the interrupted tasks", "repo", repo, "err", err)
		return nil
	}
	if len(saved) == 0 {
		return nil
	}
	taken := r.taken(repo, snap, nil)
	now := r.now()
	out := map[string]interrupted.Stop{}
	var ended []interrupted.Stop
	for _, s := range saved {
		key := strings.ToLower(s.Task)
		if _, dup := out[key]; dup || now.Sub(s.At) >= interruptedKeep {
			continue
		}
		if takenFold(taken, s.Task) {
			ended = append(ended, s)
			continue
		}
		out[key] = s
	}
	for _, key := range r.handoffsClosed(ctx, repo, slices.Sorted(maps.Keys(out))) {
		ended = append(ended, out[key])
		delete(out, key)
	}
	for _, s := range ended {
		// Through the row's own time: a stop another copy saves after
		// the read is kept.
		r.endInterrupted(ctx, repo, s.Task, s.At)
	}
	return out
}

// endInterrupted deletes repo's stop of task saved at or before through. A
// failure is logged; the next decision tries again.
func (r *Router) endInterrupted(ctx context.Context, repo, task string, through time.Time) {
	st := r.interruptedStore()
	if st == nil {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	err := st.EndInterrupted(cctx, repo, task, through)
	cancel()
	if err != nil {
		r.logger().Warn("route: couldn't end an interrupted task", "repo", repo, "task", task, "err", err)
	}
}

// interruptedBusy is the files of the stops in force as work in progress:
// each one holds its claim's files for every other task, never for its own,
// until its continuation claims them. A task set aside for a person holds
// none.
func interruptedBusy(stops map[string]interrupted.Stop) []InFlight {
	var out []InFlight
	for _, key := range slices.Sorted(maps.Keys(stops)) {
		s := stops[key]
		if len(s.Paths) == 0 || s.SetAside() {
			continue
		}
		out = append(out, InFlight{Source: "the stopped run of " + s.Task + ", kept for its next run",
			Paths: slices.Clone(s.Paths), holds: s.Task, reservedFor: key})
	}
	return out
}

// markInterrupted returns tasks with the interrupted ones (not set aside)
// marked as kept for their continuation: the files their stopped claim
// held join their Paths (reserved: its claim takes them), and each goes
// first among the tasks of its group (its priority and focus label). The
// cached list stays as read: marked tasks are copies.
func markInterrupted(tasks []Task, stops map[string]interrupted.Stop) []Task {
	if len(stops) == 0 {
		return tasks
	}
	out := make([]Task, len(tasks))
	for i, t := range tasks {
		if s, ok := stops[strings.ToLower(t.Ref)]; ok && !s.SetAside() {
			// Only the files beyond its own Paths are reserved; never nil:
			// it marks the task as kept (keptFirst).
			own := t.Paths
			t.Paths, _ = withReserved(t.Paths, s.Paths)
			t.reserved = slices.Clone(t.reserved)
			for _, p := range t.Paths[len(own):] {
				if !slices.Contains(t.reserved, p) {
					t.reserved = append(t.reserved, p)
				}
			}
			if t.reserved == nil {
				t.reserved = []string{}
			}
			if t.reservedSince.IsZero() || s.At.Before(t.reservedSince) {
				t.reservedSince = s.At
			}
		}
		out[i] = t
	}
	return keptFirst(out)
}

// keptFirst puts the tasks kept for their own work (files reserved for
// them, or interrupted: reserved isn't nil) first within each group, in
// their order; no task crosses a priority or the focus order.
func keptFirst(tasks []Task) []Task {
	return eachGroup(tasks, func(group []Task) []Task {
		out := make([]Task, 0, len(group))
		var rest []Task
		for _, t := range group {
			if t.reserved != nil {
				out = append(out, t)
			} else {
				rest = append(rest, t)
			}
		}
		return append(out, rest...)
	})
}

// interruptedAside is repo's stops that set their task aside for a person
// (interrupted.Most in a row with nothing new pushed), by task ref (lower
// case), from the saved rows; nil when there are none. An error when they
// can't be read: the caller hands nothing out (fail closed).
func (r *Router) interruptedAside(ctx context.Context, repo string) (map[string]interrupted.Stop, error) {
	st := r.interruptedStore()
	if st == nil {
		return nil, nil
	}
	cctx, cancel := context.WithTimeout(ctx, handoffStoreWait)
	saved, err := st.InterruptedTasks(cctx, repo, maxInterrupted)
	cancel()
	if err != nil {
		return nil, err
	}
	var out map[string]interrupted.Stop
	now := r.now()
	for _, s := range saved {
		key := strings.ToLower(s.Task)
		if _, dup := out[key]; dup || !s.SetAside() || now.Sub(s.At) >= interruptedKeep {
			continue
		}
		if out == nil {
			out = map[string]interrupted.Stop{}
		}
		out[key] = s
	}
	return out, nil
}

// markStopped returns tasks with those set aside for their runs that
// stopped (interruptedAside) marked: givenBack is the stops in a row and stopped is set,
// givenBackAt the newest (a copy when any is). A task already set aside for
// its claims given back keeps that mark, and one a pull request in snap is
// open for isn't set aside. An error when the stops can't be read: the
// caller hands nothing out (fail closed).
func (r *Router) markStopped(ctx context.Context, repo string, snap *snapshot, tasks []Task) ([]Task, error) {
	if r.interruptedStore() == nil || len(tasks) == 0 {
		return tasks, nil
	}
	aside, err := r.interruptedAside(ctx, repo)
	if err != nil || len(aside) == 0 {
		return tasks, err
	}
	var taken map[string]bool
	if snap != nil {
		taken = r.taken(repo, snap, nil)
	}
	var out []Task
	for i, t := range tasks {
		s, ok := aside[strings.ToLower(t.Ref)]
		if !ok || t.Ref == FixMainRef || t.givenBack != 0 || takenFold(taken, t.Ref) {
			continue
		}
		if out == nil {
			out = slices.Clone(tasks)
		}
		out[i].givenBack, out[i].givenBackAt, out[i].stopped = s.InARow, s.At, true
	}
	if out == nil {
		return tasks, nil
	}
	return out, nil
}

// SetAsideForStops says t waits for a person because its runs stopped
// interrupted.Most times in a row with nothing new pushed (markStopped),
// not because builders gave it back. Its Queued.WaitsFor is GivenBackWaits
// all the same (the same hold and the same Hand it out again): pages use
// this to say what happened.
func (t Task) SetAsideForStops() bool { return t.givenBack != 0 && t.stopped }
