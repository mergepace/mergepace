package route

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

type taskList struct {
	at    time.Time
	label string // the task and urgent labels it was read with
	tasks []Task
	held  []Task // ready tasks someone has on the source's side (Task.heldBy)
}

// maxTaskAge caps how old a cached task list may be when it is used,
// whatever CacheFor says: a task an owner pulled back must stop being
// handed out within a minute even if no webhook arrives.
const maxTaskAge = time.Minute

// dropFor is how long a task a webhook removed stays out of lists read
// from the git host, which can lag a few seconds behind its own events.
const dropFor = 2 * time.Minute

// maxDropped caps the removed tasks remembered per repository.
const maxDropped = 500

func (r *Router) taskTTL() time.Duration {
	ttl := r.CacheFor
	if ttl == 0 || ttl > maxTaskAge {
		ttl = maxTaskAge
	}
	return ttl
}

// openTasks reads repo's ready tasks (GitHub issues, or every task source
// set), reusing a read made within CacheFor (at most a minute; Invalidate,
// e.g. on an issue webhook, forgets it).
func (r *Router) openTasks(ctx context.Context, repo string) ([]Task, error) {
	tasks, _, err := r.readTasks(ctx, repo, false)
	return tasks, err
}

// readTasks is openTasks; fresh skips the cache. read reports whether this
// call read the sources and nothing invalidated the list while it did (so
// the list is as fresh as it gets).
func (r *Router) readTasks(ctx context.Context, repo string, fresh bool) (tasks []Task, read bool, err error) {
	tasks, _, read, err = r.readTaskLists(ctx, repo, fresh)
	return tasks, read, err
}

// readTaskLists is readTasks, with the ready tasks someone already has on
// their source's side (held: an issue assigned to someone, or labelled
// for another agent, Task.heldBy) apart: they are never in tasks, so
// nothing hands them out, counts them as free or starts an agent for them.
func (r *Router) readTaskLists(ctx context.Context, repo string, fresh bool) (tasks, held []Task, read bool, err error) {
	cfg, err := r.cfg(repo)
	if err != nil {
		return nil, nil, false, err // no settings to read the tasks by (ConfigFor)
	}
	tc := cfg.Tasks
	risky := r.riskyPaths(ctx, repo)
	kinds, err := r.kindsFor(ctx, repo)
	if err != nil {
		// No tiers the kinds set to keep: reading the list now could hand
		// a task a kind made strong to a weaker agent.
		return nil, nil, false, err
	}
	// A changed label (task, urgent, strong, light or question), or
	// risky-files list or sized kind of work (they set the tiers), makes a
	// new list.
	label := tc.Label + "\x00" + tc.UrgentLabel + "\x00" + tc.StrongLabel + "\x00" + tc.LightLabel + "\x00" + tc.QuestionLabel + "\x00" + strings.Join(risky, "\x01") + "\x00" + strings.Join(tc.Focus, "\x01") +
		"\x00" + teamKey(cfg) + "\x00" + strings.Join(cfg.Tasks.Sources, "\x01") + fmt.Sprint(cfg.Tasks.Sources == nil) +
		"\x00" + strings.Join(cfg.Agents.Labels, "\x01") + "\x00" + kindsKey(kinds)
	key := strings.ToLower(repo)
	now := r.now()
	first := firstRefs(cfg.Routing.First, now)
	label += "\x00" + strings.Join(first, "\x01") // a task handed out first, or one that stopped being
	r.mu.Lock()
	if c, ok := r.tasks[key]; !fresh && ok && c.label == label && now.Sub(c.at) < r.taskTTL() {
		r.mu.Unlock()
		return c.tasks, c.held, false, nil
	}
	gen := r.gen[key]
	r.mu.Unlock()
	// Docs and release-notes tasks go last, after every other task
	// (teamtasks.go), read in the same shared read.
	read1 := func(ctx context.Context) ([]Task, error) {
		tasks, err := readSources(ctx, r.taskSources(repo, cfg), repo, tc.Focus, first)
		if err != nil {
			return nil, err
		}
		return append(tasks, r.teamTasks(ctx, repo, cfg)...), nil
	}
	if fresh {
		tasks, err = r.freshRead(ctx, readKey("fresh", key, gen)+"\x00"+label, read1)
	} else { // callers asking at the same time share one read
		var v any
		// The key holds the generation, so a caller asking after a webhook
		// (Invalidate) never joins a read that started before it.
		v, err = r.reads.do(ctx, readKey("tasks", key, gen)+"\x00"+label, func(ctx context.Context) (any, error) {
			return read1(ctx)
		})
		if err == nil {
			tasks = slices.Clone(v.([]Task))
		}
	}
	if err != nil {
		return nil, nil, true, err
	}
	// An issue with the question label is never handed out, whatever its
	// other labels (launch design, "The question label").
	tasks = withoutQuestions(tasks, tc.QuestionLabel)
	// One someone has on the git host (assigned, or labelled for another
	// agent) counts as taken (UI design, new work item 6).
	tasks, held = splitHeld(tasks)
	// Tasks a person joined into a new one that Mergepace couldn't close
	// are set aside (joined.go, #34).
	if tasks, held, err = r.withoutJoined(ctx, repo, tasks, held); err != nil {
		return nil, nil, true, err
	}
	// Paths a person kept for a task with no Paths line route it (#4123).
	r.withKept(ctx, repo, tasks, held)
	r.markQuarantined(ctx, repo, tasks)
	tier := newTiers(risky, tc.StrongLabel, tc.LightLabel).withKinds(kinds)
	for i := range tasks {
		if tasks[i].late {
			continue // docs and release notes: light, whatever their paths
		}
		tasks[i].Tier = tier.of(tasks[i].labels, tasks[i].Paths)
	}
	r.mu.Lock()
	tasks = r.withoutDropped(key, tasks, now)
	held = r.withoutDropped(key, held, now)
	read = r.gen[key] == gen // not invalidated while reading
	if read {
		if r.tasks == nil {
			r.tasks = map[string]taskList{}
		}
		r.tasks[key] = taskList{at: now, label: label, tasks: tasks, held: held}
		r.rememberMarks(key, tasks, held)
	}
	r.mu.Unlock()
	return tasks, held, read, nil
}

// splitHeld parts tasks into those no one has yet (free) and those someone
// has on their source's side (held, Task.heldBy), each in its order.
func splitHeld(tasks []Task) (free, held []Task) {
	free = tasks[:0:0]
	for _, t := range tasks {
		if t.heldBy != "" {
			held = append(held, t)
		} else {
			free = append(free, t)
		}
	}
	return free, held
}

// freshRead runs read for a caller that needs a list read after it asked,
// shared with the others asking at the same time: a read already in
// flight started before this caller asked, so it waits for that one to end
// and then starts the next read, or joins it when another waiting caller
// started it first. However many agents ask at once, at most two reads of
// one key run back to back, never one per agent.
func (r *Router) freshRead(ctx context.Context, key string, read func(context.Context) ([]Task, error)) ([]Task, error) {
	fn := func(ctx context.Context) (any, error) { return read(ctx) }
	c, started := r.reads.start(ctx, key, fn)
	if !started {
		// In flight before this caller asked: wait for it to end, then
		// start or join the next one, which began after that.
		select {
		case <-c.done:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		c, _ = r.reads.start(ctx, key, fn)
	}
	select {
	case <-c.done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if c.err != nil {
		return nil, c.err
	}
	return slices.Clone(c.val.([]Task)), nil
}

// CachedReadyTasks lists the references ("#12") of repo's ready tasks from
// the list cached within the task cache time, and when it was read. ok is
// false when none is cached. It never calls a task source.
func (r *Router) CachedReadyTasks(repo string) (refs []string, at time.Time, ok bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, found := r.tasks[strings.ToLower(repo)]
	if !found || r.now().Sub(c.at) >= r.taskTTL() {
		return nil, time.Time{}, false
	}
	for _, t := range c.tasks {
		refs = append(refs, t.Ref)
	}
	return refs, c.at, true
}

// CachedTaskRepos lists the repositories (lower case) with a ready-task
// list cached within the task cache time.
func (r *Router) CachedTaskRepos() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for k, c := range r.tasks {
		if r.now().Sub(c.at) < r.taskTTL() {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// CachedOpenAt is when repo's cached open pull request list was read; ok is
// false when none is cached. It never calls the git host.
func (r *Router) CachedOpenAt(repo string) (at time.Time, ok bool) {
	if s := r.cachedSnapshot(repo); s != nil {
		return s.at, true
	}
	return time.Time{}, false
}

// MaxCachedPulls is the most open pull requests CachedOpenPulls returns; a
// list that long may have been cut off.
const MaxCachedPulls = maxCachedPulls

// pruneDropped forgets repo's drops older than dropFor, and the repository
// itself once none are left (r.mu held).
func (r *Router) pruneDropped(key string, now time.Time) {
	d := r.dropped[key]
	for n, at := range d {
		if now.Sub(at) >= dropFor {
			delete(d, n)
		}
	}
	if len(d) == 0 {
		delete(r.dropped, key)
	}
}

// isDropped reports whether a webhook took issue number away within
// dropFor (r.mu not held).
func (r *Router) isDropped(key string, number int, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	at, ok := r.dropped[key][number]
	return ok && now.Sub(at) < dropFor
}

// withoutDropped removes the issues a webhook recently took away (r.mu
// held). Only GitHub issues have a Number, so other tasks always stay.
func (r *Router) withoutDropped(key string, tasks []Task, now time.Time) []Task {
	r.pruneDropped(key, now)
	d := r.dropped[key]
	if len(d) == 0 {
		return tasks
	}
	out := make([]Task, 0, len(tasks))
	for _, t := range tasks {
		if _, gone := d[t.Number]; t.Number == 0 || !gone {
			out = append(out, t)
		}
	}
	return out
}

// DropTask takes issue number out of repo's cached task list at once, and
// out of lists read in the next couple of minutes. Webhooks call it when
// the issue loses the task label, is closed or is deleted.
func (r *Router) DropTask(repo string, number int) {
	key := strings.ToLower(repo)
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.dropped == nil {
		r.dropped = map[string]map[int]time.Time{}
	}
	r.pruneDropped(key, now)
	d := r.dropped[key]
	if d == nil {
		d = map[int]time.Time{}
		r.dropped[key] = d
	}
	if _, ok := d[number]; !ok && len(d) >= maxDropped {
		oldest, first := 0, true
		for n, at := range d {
			if first || at.Before(d[oldest]) {
				oldest, first = n, false
			}
		}
		delete(d, oldest)
	}
	d[number] = now
	if c, ok := r.tasks[key]; ok {
		c.tasks = r.withoutDropped(key, c.tasks, now)
		r.tasks[key] = c
	}
}

// RestoreTask undoes DropTask: the issue got the task label back or was
// reopened, so the next read of the git host may hand it out again; a
// remembered "closed" state for it (a prerequisite) is forgotten too, the
// one saved in the database (Closed) included. When it was put back is
// saved (Reopened), so no copy counts a merge before it as done (#1210).
func (r *Router) RestoreTask(repo string, number int) {
	key := strings.ToLower(repo)
	now := r.now()
	r.mu.Lock()
	delete(r.dropped[key], number)
	r.pruneDropped(key, now)
	r.noteReopened(key, number, now)
	r.forgetState(key, number) // reopened: no longer a done prerequisite
	if r.Closed != nil {
		// A prerequisite read in flight now isn't kept, in memory or
		// saved (after.go).
		if r.gen == nil {
			r.gen = map[string]uint64{}
		}
		r.gen[key]++
	}
	r.mu.Unlock()
	r.forgetSavedClosed(repo, number)
	r.saveReopened(repo, number, now)
}
