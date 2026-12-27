package route

import (
	"cmp"
	"context"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/taskform"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/match"
)

// A task that waits for an open pull request (#3522). When add_files
// refuses a file the task needs because an open pull request (not the
// task's own) holds it, Mergepace saves that the task waits for that pull
// request (PRWaitStore), so next_task and claim_task skip the task until
// the pull request merges or closes, instead of handing it to the next
// builder into the same wall. Only Mergepace's own refusal saves a wait,
// never text from an issue or a comment. A file another claim holds (no
// pull request) is refused as before and saves nothing.
//
// The wait ends with the pull request: a decision whose open pull requests
// list (read again on the git host's pull_request events) no longer has
// it skips the task no more. No timer reads anything for it.
//
// A wait that ends keeps its file for the task (#4977): the saved row
// becomes a reservation. The next next_task or claim_task that hands the
// task out claims the reserved files with its Paths (no add_files round
// trip) and deletes the reservation; until then any other task whose Paths
// include a reserved file is skipped, as a file clash with "waits for
// <task>, which waited for this file first". A reservation older than
// prWaitKeep ends by itself, and so does one whose task's issue is closed
// (#4992): that task will never be handed out.
// The reserved task still needs its other files free, and may still be
// held for any other reason: its reservation then stays.
//
// A reservation is a scheduling preference, so it never deadlocks a task
// with its own After: (#5112). For a task that isn't in the ready list
// (split, waiting for a person, or After: another task), it ends when the
// task's issue no longer lists the file in its Paths, and at the latest
// after reservedIdleKeep; and it never holds a file against a task the
// reserved task names on its After: line. An issue that can't be read keeps
// the reservation (fail closed).
//
// A reservation holds its files only while its task could start now
// (#5479): one whose task waits for an open task or pull request, or whose
// other files an open pull request holds, stays saved but holds nothing, so
// reservations of tasks that can't start never keep free tasks back.

// PRWait is one saved wait: Task (as its ref, any case) waits for the open
// pull request PR, which held File when add_files refused it at SavedAt.
// ReservedAt, when set, says PR merged or closed and File has been kept
// for Task since then (a reservation).
type PRWait struct {
	Task       string
	PR         int
	File       string
	SavedAt    time.Time
	ReservedAt time.Time
}

// PRWaitStore keeps the waits in the database (*store.DB), so every server
// copy, and the same one after a restart, skips the same tasks.
type PRWaitStore interface {
	// SaveTaskWait keeps that task of repo waits for pr, which holds
	// file, as of at, and bounds repo's waits by keep and most.
	SaveTaskWait(ctx context.Context, repo, task string, pr int, file string, at time.Time, keep time.Duration, most int) error
	// TaskWaits is repo's waits, at most most, the newest first.
	TaskWaits(ctx context.Context, repo string, most int) ([]PRWait, error)
	// EndTaskWaits ends repo's waits for pr saved before before: each one
	// with a file becomes a reservation made at before, the others are
	// deleted.
	EndTaskWaits(ctx context.Context, repo string, pr int, before time.Time) error
	// EndTaskReservations deletes repo's reservations for task of files
	// made at or before through (the claim that took them).
	EndTaskReservations(ctx context.Context, repo, task string, files []string, through time.Time) error
}

const (
	// prWaitKeep is how long a wait is kept at most: a pull request open
	// longer than that no longer holds the task back by itself (the files
	// it holds still do, as for any task). A reservation is kept as long
	// at most, from when its wait ended.
	prWaitKeep = 30 * 24 * time.Hour
	// reservedIdleKeep is how long a reservation is kept for a task that
	// isn't in the ready list (#5112): it may not be handed out for a long
	// time, if ever, and the file is wanted by others.
	reservedIdleKeep = 24 * time.Hour
	// reservedReadyKeep is how long a file a ready task's Paths don't list
	// stays reserved for it (#5834): long enough for a builder to be
	// started and take it, not so long that a reservation nobody takes
	// keeps free tasks back for hours.
	reservedReadyKeep = time.Hour
	// maxPRWaits caps a repository's saved waits, and those one decision
	// reads.
	maxPRWaits = 500
	// prWaitStoreWait bounds each database call, so a slow database never
	// holds a decision or an add_files long.
	prWaitStoreWait = 3 * time.Second
	// prWaitSkew: a wait ends only when it was saved this long before the
	// open pull requests list that no longer has its pull request was
	// read, so a server copy whose clock is a little behind another's
	// never ends a wait saved after its list.
	prWaitSkew = 30 * time.Second
)

// savePRWaits saves that task waits for each open pull request among
// conflicts (add_files' refusals), with the first file it holds, and
// returns those pull requests' numbers, lowest first. Nothing is saved for
// refusals by another claim, or without a PRWaitStore; a save that fails
// leaves its pull request out (the answer then says what it said before).
// Nor for the fix-main task: an open pull request never holds a file
// against it, and a claim's refusal waits on the fixer's start instead
// (addfiles_fixmain.go, #6492).
func (r *Router) savePRWaits(ctx context.Context, repo, task string, conflicts []Skip, now time.Time) []int {
	if r.PRWaits == nil || task == "" || task == FixMainRef {
		return nil
	}
	var prs []int
	for _, s := range conflicts {
		if s.pr <= 0 || slices.Contains(prs, s.pr) {
			continue
		}
		file := ""
		if len(s.Conflicts) > 0 {
			// "a ↔ b" pairs a file asked for with the file held.
			file, _, _ = strings.Cut(s.Conflicts[0], " ↔ ")
		}
		cctx, cancel := context.WithTimeout(ctx, prWaitStoreWait)
		err := r.PRWaits.SaveTaskWait(cctx, repo, task, s.pr, file, now, prWaitKeep, maxPRWaits)
		cancel()
		if err != nil {
			r.logger().Warn("route: couldn't save that a task waits for a pull request", "repo", repo, "task", task, "pr", s.pr, "err", err)
			continue
		}
		prs = append(prs, s.pr)
	}
	slices.Sort(prs)
	return prs
}

// prWaits is readWaits' waits only.
func (r *Router) prWaits(ctx context.Context, repo string, snap *snapshot) map[string]PRWait {
	return r.readWaits(ctx, repo, snap).waits
}

// waitState is what the saved rows say for one decision: waits by task ref
// (lower case), the first one whose pull request is still open, and
// reserved, the files kept for tasks whose waits ended, by task ref (lower
// case).
type waitState struct {
	waits    map[string]PRWait
	reserved map[string][]string
	// since is when each reserved task's oldest reservation was made.
	since map[string]time.Time
	// handoffs are the pushed branches waiting for their pull requests, by
	// task ref (lower case; handoff.go).
	handoffs map[string]Handoff
	// interrupted are the tasks whose runs stopped holding their claims,
	// by task ref (lower case; interrupted.go).
	interrupted map[string]interrupted.Stop
}

// readWaits reads repo's saved waits and reservations, and its hand-offs
// (readHandoffs) and interrupted tasks (readInterrupted). Waits whose pull
// request snap no longer lists open, saved before its list was read, end:
// the merge or close ended them, and each one's file is reserved for its
// task from then on (once the store says so). Reservations older than
// prWaitKeep are left out (the next save deletes them). Without a
// PRWaitStore, or when the rows can't be read, no task waits and no file is
// reserved (as before the waits were kept).
func (r *Router) readWaits(ctx context.Context, repo string, snap *snapshot) waitState {
	ws := r.readTaskWaits(ctx, repo, snap)
	ws.handoffs = r.readHandoffs(ctx, repo, snap)
	ws.interrupted = r.readInterrupted(ctx, repo, snap)
	return ws
}

// readTaskWaits is readWaits without the hand-offs.
func (r *Router) readTaskWaits(ctx context.Context, repo string, snap *snapshot) waitState {
	if r.PRWaits == nil || snap == nil {
		return waitState{}
	}
	cctx, cancel := context.WithTimeout(ctx, prWaitStoreWait)
	saved, err := r.PRWaits.TaskWaits(cctx, repo, maxPRWaits)
	cancel()
	if err != nil {
		r.logger().Warn("route: couldn't read the tasks waiting for pull requests", "repo", repo, "err", err)
		return waitState{}
	}
	if len(saved) == 0 {
		return waitState{}
	}
	open := make(map[int]bool, len(snap.open))
	for _, p := range snap.open {
		open[p.Number] = true
	}
	listedAt := snap.partAt[partPulls]
	now := r.now()
	ws := waitState{waits: map[string]PRWait{}, reserved: map[string][]string{}, since: map[string]time.Time{}}
	reserve := func(w PRWait) {
		key := strings.ToLower(w.Task)
		if w.File != "" && !slices.Contains(ws.reserved[key], w.File) {
			ws.reserved[key] = append(ws.reserved[key], w.File)
		}
		if at := w.ReservedAt; w.File != "" && !at.IsZero() {
			if cur, ok := ws.since[key]; !ok || at.Before(cur) {
				ws.since[key] = at
			}
		}
	}
	ended := map[int]time.Time{}
	endedRows := map[int][]PRWait{}
	for _, w := range saved {
		key := strings.ToLower(w.Task)
		if !w.ReservedAt.IsZero() {
			if now.Sub(w.ReservedAt) < prWaitKeep {
				reserve(w)
			}
			continue
		}
		switch {
		case open[w.PR]:
			if cur, ok := ws.waits[key]; !ok || w.PR < cur.PR {
				ws.waits[key] = w
			}
		case !snap.endedPulls[w.PR].IsZero() && w.SavedAt.Before(snap.endedPulls[w.PR]):
			// A merge or close event said it ended after the wait was
			// saved, whatever the list's time.
			ended[w.PR] = snap.endedPulls[w.PR]
			endedRows[w.PR] = append(endedRows[w.PR], w)
		case !listedAt.IsZero() && w.SavedAt.Before(listedAt.Add(-prWaitSkew)):
			ended[w.PR] = listedAt.Add(-prWaitSkew)
			endedRows[w.PR] = append(endedRows[w.PR], w)
		default:
			// Saved after the list was read: the pull request may be
			// newer than the list, so the task still waits.
			if cur, ok := ws.waits[key]; !ok || w.PR < cur.PR {
				ws.waits[key] = w
			}
		}
	}
	for _, pr := range slices.Sorted(maps.Keys(ended)) {
		cctx, cancel := context.WithTimeout(ctx, prWaitStoreWait)
		err := r.PRWaits.EndTaskWaits(cctx, repo, pr, ended[pr])
		cancel()
		if err != nil {
			// Still a wait in the store: the next decision ends it again,
			// and only then is its file reserved.
			r.logger().Warn("route: couldn't end the waits for a closed pull request", "repo", repo, "pr", pr, "err", err)
			continue
		}
		for _, w := range endedRows[pr] {
			w.ReservedAt = ended[pr]
			reserve(w)
		}
	}
	r.dropClosedReservations(ctx, repo, snap, ws.reserved)
	r.dropStaleReservations(ctx, repo, ws.reserved, ws.since)
	for key := range ws.reserved {
		slices.Sort(ws.reserved[key])
	}
	return ws
}

// dropClosedReservations ends the reservations (by task ref, lower case)
// whose task's issue is closed (#4992): it is deleted from the database
// and from reserved, so the file isn't kept for a task that will never be
// handed out. A task with no issue (a plain name, its branch) ends the
// same way once its own pull request has merged or closed with none open
// (taskPullEnded, #1001), from the snapshot's recent pull requests. A task in the cached ready list is open, with no read. For
// any other issue the state is read as After: reads it (remembered in
// memory and, when closed, in the database, a bounded number a decision),
// and only a closed state ends it: open, unreadable, a task that isn't an
// issue or a task list that can't be read keep it (fail closed).
func (r *Router) dropClosedReservations(ctx context.Context, repo string, snap *snapshot, reserved map[string][]string) {
	if len(reserved) == 0 {
		return
	}
	ready := map[string]bool{}
	list, err := r.openTasks(ctx, repo)
	if err != nil {
		return
	}
	for _, t := range list {
		ready[strings.ToLower(t.Ref)] = true
	}
	look := &stateLookup{r: r, ctx: ctx, repo: repo, budget: maxStateReads}
	for _, key := range slices.Sorted(maps.Keys(reserved)) {
		n := issueNumber(key)
		if ready[key] {
			continue
		}
		// A task with no issue is over once its own pull request has
		// merged or closed with none open (#1001): saved facts only.
		if n > 0 && look.state(n) != refClosed || n <= 0 && !taskPullEnded(snap, key) {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, prWaitStoreWait)
		err := r.PRWaits.EndTaskReservations(cctx, repo, key, reserved[key], r.now())
		cancel()
		if err != nil {
			// Kept for this decision; the next one ends it again.
			r.logger().Warn("route: couldn't end the reserved files of a closed task", "repo", repo, "task", key, "err", err)
			continue
		}
		delete(reserved, key)
	}
}

// resText is what a reserved task's issue said when it was read: its Paths
// and After lines. found is false when the issue isn't among the open
// issues; unread says its Paths line can't be read in full.
type resText struct {
	at     time.Time
	found  bool
	unread bool
	paths  []string
	after  []string
}

// reservedTexts is the text of the issues numbered nums (reserved tasks
// that aren't in the ready list), reusing reads made within the task list's
// cache time. One list of the repository's open issues (as After: reads
// them for a source without single reads) answers all of them, so a
// decision makes at most one read, and none while the answers are fresh. A
// list that can't be read leaves the issues out: the caller keeps their
// reservations.
func (r *Router) reservedTexts(ctx context.Context, repo string, nums []int) map[int]resText {
	key := strings.ToLower(repo)
	now := r.now()
	out := map[int]resText{}
	var missing []int
	r.mu.Lock()
	for _, n := range nums {
		if c, ok := r.resText(key, n); ok && now.Sub(c.at) < r.taskTTL() {
			out[n] = c
		} else {
			missing = append(missing, n)
		}
	}
	gen := r.gen[key]
	r.mu.Unlock()
	if len(missing) == 0 {
		return out
	}
	owner, name, _ := strings.Cut(repo, "/")
	issues, err := r.openIssues(ctx, owner, name)
	if err != nil {
		r.logger().Warn("route: couldn't read the open issues of the tasks with reserved files", "repo", repo, "err", err)
		return out
	}
	byNumber := make(map[int]openIssue, len(issues))
	for _, is := range issues {
		if !is.Pull {
			byNumber[is.Number] = is
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.rememberFollowUps(key, issues, now)
	for _, n := range missing {
		c := resText{at: now}
		if is, ok := byNumber[n]; ok {
			var unread PathsUnread
			c.found = true
			c.paths, unread = issueFilePaths(is.Body)
			c.unread = unread != ""
			c.after = lowerRefs(ParseAfter(is.Body))
		}
		out[n] = c
		if r.gen[key] == gen {
			r.rememberResText(key, n, c)
		}
	}
	return out
}

// resText is the remembered text of issue n of repo key (lower case). The
// caller holds r.mu.
func (r *Router) resText(key string, n int) (resText, bool) {
	if r.resTexts == nil {
		return resText{}, false
	}
	return r.resTexts.Get(stateKey{key, n})
}

// rememberResText keeps c for issue n of repo key. When the cache is full
// the busiest organization gives up its least recently used text (#3508),
// so no other organization's texts are read again. The caller holds r.mu.
func (r *Router) rememberResText(key string, n int, c resText) {
	if r.resTexts == nil {
		r.resTexts = listcache.NewLRU[stateKey, resText](maxPRWaits, maxPRWaits, stateOwner)
	}
	r.resTexts.Put(stateKey{key, n}, c)
}

// lowerRefs is refs in lower case, trimmed.
func lowerRefs(refs []string) []string {
	out := make([]string, len(refs))
	for i, s := range refs {
		out[i] = strings.ToLower(strings.TrimSpace(s))
	}
	return out
}

// dropStaleReservations ends the reservations (by task ref, lower case,
// made at since) of tasks that aren't in the ready list and won't be
// handed out for the reserved file (#5112): one older than reservedIdleKeep
// is deleted whole; for one whose issue is open, each reserved file the
// issue's Paths no longer cover is deleted. It is deleted from the
// database and from reserved. A task in the ready list keeps a reservation
// for a file its Paths don't list only for reservedReadyKeep (#5834). An issue that
// isn't among the open issues or can't be read, a Paths line that can't be
// read in full, and a task list that can't be read keep the reservation
// (fail closed).
func (r *Router) dropStaleReservations(ctx context.Context, repo string, reserved map[string][]string, since map[string]time.Time) {
	if len(reserved) == 0 {
		return
	}
	list, err := r.openTasks(ctx, repo)
	if err != nil {
		return
	}
	ready := map[string]bool{}
	readyTask := map[string]Task{}
	for _, t := range list {
		ready[strings.ToLower(t.Ref)] = true
		readyTask[strings.ToLower(t.Ref)] = t
	}
	now := r.now()
	stale := map[string][]string{}
	var nums []int
	for _, key := range slices.Sorted(maps.Keys(reserved)) {
		if ready[key] {
			// A ready task's reservation for a file its Paths don't list
			// ends too, after reservedReadyKeep (#5834): it was never
			// taken, and holds the file against free tasks meanwhile. A
			// Paths line that can't be read keeps it (fail closed).
			t := readyTask[key]
			if at, ok := since[key]; ok && now.Sub(at) >= reservedReadyKeep && t.PathsUnread == "" {
				for _, f := range reserved[key] {
					if !slices.Contains(t.Paths, f) && !match.Any(t.Paths, f) {
						stale[key] = append(stale[key], f)
					}
				}
			}
			continue
		}
		if at, ok := since[key]; ok && now.Sub(at) >= reservedIdleKeep {
			stale[key] = slices.Clone(reserved[key])
			continue
		}
		if n := issueNumber(key); n > 0 && len(nums) < maxStateReads {
			nums = append(nums, n)
		}
	}
	if len(nums) > 0 {
		texts := r.reservedTexts(ctx, repo, nums)
		for _, key := range slices.Sorted(maps.Keys(reserved)) {
			c, ok := texts[issueNumber(key)]
			if _, done := stale[key]; done || ready[key] || !ok || !c.found || c.unread {
				continue
			}
			for _, f := range reserved[key] {
				if !slices.Contains(c.paths, f) && !match.Any(c.paths, f) {
					stale[key] = append(stale[key], f)
				}
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(stale)) {
		cctx, cancel := context.WithTimeout(ctx, prWaitStoreWait)
		err := r.PRWaits.EndTaskReservations(cctx, repo, key, stale[key], now)
		cancel()
		if err != nil {
			r.logger().Warn("route: couldn't end the reserved files of a task that isn't ready", "repo", repo, "task", key, "err", err)
			continue
		}
		reserved[key] = slices.DeleteFunc(reserved[key], func(f string) bool { return slices.Contains(stale[key], f) })
		if len(reserved[key]) == 0 {
			delete(reserved, key)
		}
	}
}

// markReserved adds to each task the files reserved for it (readWaits):
// it is handed out with them, and they are its own, never a clash with
// itself. A task that holds a reservation goes first (#4978), whatever the
// usual order, so its file isn't kept reserved while other tasks are
// handed out; among several, the one reserved longest (since, from
// readWaits) goes first, and each group keeps its own order. The cached
// list stays as read: marked tasks are copies.
func markReserved(tasks []Task, reserved map[string][]string, since map[string]time.Time) []Task {
	if len(reserved) == 0 {
		return tasks
	}
	out := make([]Task, len(tasks))
	for i, t := range tasks {
		key := strings.ToLower(t.Ref)
		if files, ok := reserved[key]; ok {
			t.Paths, t.reserved = withReserved(t.Paths, files)
			t.reservedSince = since[key]
		}
		out[i] = t
	}
	// A reservation with no known time counts as the newest.
	slices.SortStableFunc(out, func(a, b Task) int {
		switch {
		case a.reserved == nil || b.reserved == nil:
			return cmp.Compare(boolRank(b.reserved != nil), boolRank(a.reserved != nil))
		case a.reservedSince.IsZero() || b.reservedSince.IsZero():
			return cmp.Compare(boolRank(a.reservedSince.IsZero()), boolRank(b.reservedSince.IsZero()))
		}
		return a.reservedSince.Compare(b.reservedSince)
	})
	return out
}

func boolRank(b bool) int {
	if b {
		return 1
	}
	return 0
}

// withReserved is paths with files added, but those paths already cover,
// and the files reserved (all of them: a claim on paths takes them all).
func withReserved(paths, files []string) ([]string, []string) {
	out := slices.Clone(paths)
	for _, f := range files {
		if !slices.Contains(out, f) && !match.Any(out, f) {
			out = append(out, f)
		}
	}
	return out, slices.Clone(files)
}

// reservedBusy is the files reserved for tasks (readWaits) as work in
// progress: each task's reservation holds its files for every other task (firstClash
// passes over the task's own), until the task is handed out or the
// reservation is older than prWaitKeep, whether or not the task is in the
// list read now (one with a question, say, still keeps them). A claim for a
// fix round (the task's own pull request is open) isn't held by them. A task is
// named as repo's cached list writes its ref, or as saved.
func (r *Router) reservedBusy(repo string, reserved map[string][]string) []InFlight {
	if len(reserved) == 0 {
		return nil
	}
	r.mu.Lock()
	var refs []string
	afters := map[string][]string{} // by task ref, lower case
	cached := r.tasks[strings.ToLower(repo)].tasks
	for _, t := range cached {
		refs = append(refs, t.Ref)
		afters[strings.ToLower(t.Ref)] = lowerRefs(t.after)
	}
	snap := r.cachedLocked(strings.ToLower(repo))
	states := r.repoStates(strings.ToLower(repo))
	for key := range reserved {
		if _, ok := afters[key]; !ok {
			c, _ := r.resText(strings.ToLower(repo), issueNumber(key))
			afters[key] = c.after
		}
	}
	r.mu.Unlock()
	var out []InFlight
	for _, key := range slices.Sorted(maps.Keys(reserved)) {
		if !reservationHolds(key, reserved[key], cached, snap, states) {
			continue
		}
		ref := key
		if i := slices.IndexFunc(refs, func(s string) bool { return strings.EqualFold(s, key) }); i >= 0 {
			ref = refs[i]
		}
		out = append(out, InFlight{Source: "waits for " + ref + ", which waited for this file first", Paths: slices.Clone(reserved[key]), holds: ref, reservedFor: key, reservedAfter: afters[key]})
	}
	return out
}

// reservationHolds says whether the reservation of task key (lower case)
// holds its files against other tasks now (#5479): only while the task could
// be handed out now except for the reserved file. A task in the cached
// ready list whose After: lists a task that is still open (ready, with an
// open pull request, or remembered open), or whose other files an open pull
// request holds, can't start, so its reservation holds nothing: it stays
// saved and holds again once the task can start. That ends the loops where
// reservations of tasks that can't start keep the free ones back. Saved
// facts only (the cached task list, the last snapshot, remembered issue
// states), no read. A task that isn't in the list, or no snapshot, holds
// (fail closed), as does a ref whose state isn't remembered.
func reservationHolds(key string, files []string, tasks []Task, snap *snapshot, states map[int]stateAt) bool {
	if snap == nil {
		return true
	}
	i := slices.IndexFunc(tasks, func(t Task) bool { return strings.EqualFold(t.Ref, key) })
	if i < 0 {
		return true
	}
	t := tasks[i]
	for _, ref := range t.after {
		n := issueNumber(ref)
		if n <= 0 || n == t.Number {
			continue
		}
		if slices.ContainsFunc(tasks, func(o Task) bool { return o.Number == n }) {
			return false
		}
		if slices.ContainsFunc(snap.inFlight, func(f InFlight) bool { return f.PR != 0 && f.doneBy == 0 && slices.Contains(f.closes, n) }) {
			return false
		}
		if st, ok := states[n]; ok && st.state == refOpen {
			return false
		}
	}
	// The task's other files (the reserved ones are its own) held by an open
	// pull request that isn't its own: it can't start yet.
	var rest []string
	for _, p := range t.Paths {
		if !slices.Contains(files, p) {
			rest = append(rest, p)
		}
	}
	if len(rest) == 0 {
		return true
	}
	for _, f := range snap.inFlight {
		if f.PR == 0 || f.doneBy != 0 || f.SetAside != "" || slices.Contains(f.closes, t.Number) {
			continue
		}
		if len(lease.OverlapAny(rest, f.Paths)) > 0 {
			return false
		}
	}
	return true
}

// endReservation deletes the reservation res's task was just handed out
// with (its claim has the files now). A delete that fails leaves it to
// end with prWaitKeep, or with the next claim on the task.
func (r *Router) endReservation(ctx context.Context, repo string, res Result) {
	if r.PRWaits == nil || res.Status != Assigned || res.Task == nil || res.Lease == nil || len(res.Task.reserved) == 0 {
		return
	}
	cctx, cancel := context.WithTimeout(ctx, prWaitStoreWait)
	err := r.PRWaits.EndTaskReservations(cctx, repo, res.Task.Ref, res.Task.reserved, res.Lease.Granted)
	cancel()
	if err != nil {
		r.logger().Warn("route: couldn't end a task's reserved files after its claim", "repo", repo, "task", res.Task.Ref, "err", err)
	}
}

// markPRWaits sets each task's wait from waits (prWaits). The cached list
// stays as read: marked tasks are copies.
func markPRWaits(tasks []Task, waits map[string]PRWait) []Task {
	if len(waits) == 0 {
		return tasks
	}
	out := make([]Task, len(tasks))
	for i, t := range tasks {
		if w, ok := waits[strings.ToLower(t.Ref)]; ok {
			t.waitsPR, t.waitsFile = w.PR, w.File
		}
		out[i] = t
	}
	return out
}

// prWaitSkip is the Skip of a task waiting for pull request pr, which
// holds file: a file clash with that pull request, as the claim would have
// met had the task needed the file from the start.
func prWaitSkip(ref string, pr int, file string) Skip {
	s := Skip{Task: ref, With: "PR #" + strconv.Itoa(pr), Kind: SkipFiles, Blockers: []string{"#" + strconv.Itoa(pr)}, pr: pr}
	if file != "" {
		s.Conflicts = []string{file}
	}
	return s
}

// claimPRWait is claim_task's answer for a task waiting (waits, from
// readWaits) for an open pull request other than its own (own), and
// whether it waits.
func claimPRWait(task string, paths []string, waits map[string]PRWait, own map[int]string) (Result, bool) {
	w, ok := waits[strings.ToLower(task)]
	if !ok {
		return Result{}, false
	}
	if _, mine := own[w.PR]; mine {
		return Result{}, false
	}
	t := Task{Ref: task, Paths: paths}
	n := "#" + strconv.Itoa(w.PR)
	return Result{Status: Conflict, Reason: "This task waits for " + n + ": an earlier claim on it needed a file " + n +
		" holds (add_files). Mergepace hands it out again once " + n + " merges or closes. Stop here.",
		Task: &t, Skipped: []Skip{prWaitSkip(task, w.PR, w.File)}}, true
}

// waitsReason is add_files' words for a task now waiting for prs.
func waitsReason(prs []int) string {
	refs := make([]string, len(prs))
	for i, n := range prs {
		refs[i] = "#" + strconv.Itoa(n)
	}
	who := strings.Join(refs, " and ")
	them := "it merges or closes"
	if len(prs) > 1 {
		them = "they merge or close"
	}
	return "This task now waits for " + who + ". Release the claim (release_claim) and stop: Mergepace hands the task out again once " + them + "."
}

// issueFilePaths reads an issue's files as the task form does: its "Paths:"
// line, or, when it has none, the list under a "## Paths" heading
// (taskform.Read), so a task written with headings counts when files are
// added. A line that can't be read is still reported (fail closed).
func issueFilePaths(body string) ([]string, PathsUnread) {
	paths, unread := ParsePathsChecked(body)
	if len(paths) > 0 || unread != "" {
		return paths, unread
	}
	t := taskform.Read(body)
	return t.PathNames(), PathsUnread(t.PathsUnread)
}
