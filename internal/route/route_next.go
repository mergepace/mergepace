package route

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// Next gives agent its next task in repo ("owner/name"). The claim records
// the holder in ctx (WithHolder). A task handed out (or renewed) carries
// its usage estimate (withEstimate).
func (r *Router) Next(ctx context.Context, repo, agent string) (Result, error) {
	// A task the agent holds that was canceled in its tool isn't renewed
	// (tooltask.go): it gets its next one, and is told why.
	ended := r.endHeld(ctx, repo, agent, HolderFrom(ctx))
	res, err := r.nextTask(ctx, repo, agent)
	if err != nil {
		return res, err
	}
	if res, err = r.ownTask(ctx, repo, agent, res); err != nil {
		return res, err
	}
	r.endReservation(ctx, repo, res)
	res = r.withEstimate(r.doneRefusedFor(ctx, repo, r.continueFor(ctx, repo, res)))
	if ended != "" {
		res.Reason = strings.TrimSpace(ended + " " + res.Reason)
	}
	return res, nil
}

// nextTask is Next without the estimate.
func (r *Router) nextTask(ctx context.Context, repo, agent string) (Result, error) {
	holder := HolderFrom(ctx)
	// An agent that already holds a task keeps it, even if the git host is
	// down right now.
	if res, ok, err := r.renewHeld(repo, agent, holder); ok || err != nil {
		// The task's own pull request is named only from open pull
		// requests read within CacheFor, so renewing never calls the git
		// host (it keeps working while the host is down); after that the
		// renewal says nothing about it, and claim_task names it again.
		if snap := r.cachedSnapshot(repo); ok && snap != nil && res.Task != nil {
			res.Own = firstOwn(ownPulls(snap, res.Task.Ref, agent))
		}
		return res, err
	}
	// Nothing new is handed out on settings that can't be read
	// (ConfigFor): the router stops by itself. Settings at levels not read
	// yet are a wait: they will be, soon (Effective).
	if _, err := r.cfg(repo); err != nil {
		if errors.Is(err, ErrSettingsUnavailable) {
			return Result{Status: Wait, Why: SettingsUnavailable, Reason: err.Error()}, nil
		}
		return Result{}, err
	}
	// Read the git host first, outside the lock (it can take a while and is
	// cached anyway).
	snap, err := r.decisionSnapshot(ctx, repo)
	if err != nil {
		return Result{}, err
	}
	// The usage limits, read fresh for this call (never from a page's
	// copy); nothing is handed out when they can't be read.
	h, err := r.readHandOut(ctx, repo, agent)
	if err != nil {
		r.logger().Warn("route: couldn't read the usage limits; nothing is handed out", "repo", repo, "err", err)
		h = &handOut{unread: true}
	}
	// Tasks held for builder starts on their way (starthold.go): read
	// fresh for each call; nothing is handed out when they can't be read.
	sh, err := r.readStartHolds(ctx, repo, agent)
	if err != nil {
		r.logger().Warn("route: couldn't read the tasks held for starts; nothing is handed out", "repo", repo, "err", err)
		return startHoldsUnread(), nil
	}
	ctx = context.WithValue(ctx, startHoldsKey{}, sh)
	res, err := r.nextOn(ctx, repo, agent, holder, snap, h)
	if err == nil && res.Reason == NoSourceReason && r.trackerConnected(ctx, repo) {
		res.Reason = NoTrackerTasks
	}
	if errors.Is(err, errReleaseDue) {
		// A release's grace ended since snap was read: decide again on a
		// read made after it (heldAfterRelease).
		if snap, err = r.afterRelease(ctx, repo); err != nil {
			return Result{}, err
		}
		res, err = r.nextOn(ctx, repo, agent, holder, snap, h)
	}
	if err != nil {
		return res, err
	}
	return r.endStartHold(ctx, repo, sh, res), nil
}

// nextOn is Next once the git host is read (snap), under the usage limits
// h (nil: none).
func (r *Router) nextOn(ctx context.Context, repo, agent, holder string, snap *snapshot, h *handOut) (Result, error) {
	// While main is red, the fix-main task comes before anything else. So
	// it does while main's state isn't known (its runs couldn't be read,
	// as right after a restart): a value that can't be read counts as the
	// strictest, and no ordinary task goes out on a guess about it.
	//
	// A red main stops merges, not work (docs/design/launch/README.md,
	// amendment of 2026-11-26, #3939): once the fix-main task isn't free
	// (someone holds it, or main is red only because CI runners were
	// lost), the other tasks are handed out as on a green main. Merges
	// still wait for the fix (the merge brake).
	if snap.signals.MainRed || !snap.mainKnown {
		res, err := r.nextFixMain(repo, agent, lease.By{Holder: holder, Program: ProgramFrom(ctx)}, snap, h)
		if err != nil || !snap.mainKnown || res.Why != MainBroken {
			return res, err
		}
	}
	tasks, read, err := r.readTasks(ctx, repo, false)
	if err != nil {
		return Result{}, hostErr(err)
	}
	cfg, err := r.cfg(repo)
	if err != nil {
		return Result{}, err
	}
	tasks = r.markEdited(ctx, repo, r.markNeedsPerson(ctx, repo, cfg, tasks))
	if tasks, err = r.markTaskHolds(ctx, repo, snap, tasks); err != nil {
		r.logger().Warn("route: couldn't read the review rounds or task sizes; nothing is handed out", "repo", repo, "err", err)
		return holdsUnread(), nil
	}
	ws := r.readWaits(ctx, repo, snap)
	tasks = markStartHolds(ctx, r.markPathsWait(ctx, repo, markInterrupted(markReserved(markPRWaits(tasks, ws.waits), ws.reserved, ws.since), ws.interrupted)))
	// Files reserved for tasks whose waits ended (addfiles_wait.go) are
	// held for every other task.
	// So are the files of pushed branches waiting for their pull requests
	// (handoff.go).
	reserved := r.heldFor(repo, ws)
	maxTier := MaxTierFrom(ctx)
	tasks = r.markAfterRefs(ctx, repo, snap, tasks)
	waits := r.orderWaits(ctx, repo, snap, tasks)
	if reader, ok := r.SrcOf(repo).(taskReader); ok {
		return r.nextChecked(ctx, repo, agent, holder, snap, tasks, waits, reserved, reader, h)
	}
	tools := r.newToolChecks()
	res, recheck, err := r.pickChecked(ctx, tools, repo, agent, holder, snap, tasks, waits, reserved, func(int) bool { return read }, false, maxTier, h)
	if err != nil {
		return res, err
	}
	if recheck == 0 {
		return r.withPathsNote(ctx, repo, snap, res), nil
	}
	// A task is about to go out from a cached list: make sure it still
	// carries the task label. One fresh read for the whole call, made
	// outside the lock so a slow git host doesn't hold up other agents; then
	// decide again from that list (a parallel call may have granted since).
	fresh, _, err := r.readTasks(ctx, repo, true)
	if err != nil {
		return Result{}, hostErr(err)
	}
	pulled := true
	for _, t := range fresh {
		if t.Number == recheck {
			pulled = false
			break
		}
	}
	if fresh, err = r.markTaskHolds(ctx, repo, snap, r.markEdited(ctx, repo, r.markNeedsPerson(ctx, repo, cfg, fresh))); err != nil {
		r.logger().Warn("route: couldn't read the review rounds or task sizes; nothing is handed out", "repo", repo, "err", err)
		return holdsUnread(), nil
	}
	fresh = markStartHolds(ctx, r.markPathsWait(ctx, repo, markInterrupted(markReserved(markPRWaits(fresh, ws.waits), ws.reserved, ws.since), ws.interrupted)))
	fresh = r.markAfterRefs(ctx, repo, snap, fresh)
	res, _, err = r.pickChecked(ctx, tools, repo, agent, holder, snap, fresh, r.orderWaits(ctx, repo, snap, fresh), reserved, func(int) bool { return true }, pulled, maxTier, h)
	if err != nil {
		return res, err
	}
	return r.withPathsNote(ctx, repo, snap, res), nil
}

// nextChecked is Next when the source can read one task: right before a
// task goes out, it is read again (outside the lock, so a slow git host
// doesn't hold up other agents) and granted only if it is still an open
// issue with the task label and without the question label (a question
// asked since the list was read). A task that isn't is dropped from the cached
// list and the next one is tried. One extra read per assignment, none for a
// wait; if the read fails, the answer is to wait, not an assignment.
func (r *Router) nextChecked(ctx context.Context, repo, agent, holder string, snap *snapshot, tasks []Task, waits map[int]string, reserved []InFlight, reader taskReader, h *handOut) (Result, error) {
	owner, name, _ := strings.Cut(repo, "/")
	cfg, err := r.cfg(repo)
	if err != nil {
		return Result{}, err
	}
	tc := cfg.Tasks
	label := tc.Label
	verified, pulled, tools := 0, false, r.newToolChecks()
	for checks := 0; ; checks++ {
		res, recheck, err := r.pickChecked(ctx, tools, repo, agent, holder, snap, tasks, waits, reserved, func(n int) bool { return n == verified }, pulled, MaxTierFrom(ctx), h)
		if err != nil {
			return res, err
		}
		if recheck == 0 {
			return r.withPathsNote(ctx, repo, snap, res), nil
		}
		if checks == maxTaskChecks {
			why := fmt.Sprintf("had lost the %q label, were assigned to someone or were closed", label)
			if tc.QuestionLabel != "" {
				why = fmt.Sprintf("had lost the %q label, had the %q label (a question isn't answered yet), were assigned to someone or were closed", label, tc.QuestionLabel)
			}
			return Result{Status: Wait, Why: NoFreeTask, Reason: fmt.Sprintf("The last %d tasks checked %s. Try again in a minute.", checks, why)}, nil
		}
		ready, err := reader.ReadyTask(ctx, owner, name, recheck, label, tc.QuestionLabel, cfg.Agents.Labels)
		if err != nil {
			return Result{Status: Wait, Reason: fmt.Sprintf("Couldn't read task #%d from the git host to check it is still ready. Try again in a minute.", recheck)}, nil
		}
		if ready {
			verified = recheck
			continue
		}
		// Taken away and no webhook said so (yet): forget the cached list and
		// keep the task out of lists read in the next couple of minutes.
		r.DropTask(repo, recheck)
		r.mu.Lock()
		delete(r.tasks, strings.ToLower(repo))
		r.mu.Unlock()
		pulled = true
	}
}

// pick decides, under repo's lock, which task from tasks agent gets,
// skipping the ones waits says wait for other tasks (orderWaits), the ones
// a claim holds (whoever's) and the ones an open pull request already does
// (its own pull request: it says it closes the task, or its branch is the
// task). It grants the first free task only when checked says that task was
// checked against the git host; otherwise it grants nothing and recheck is
// the task it would have handed out, so the caller can check it outside the
// lock and pick again. pulled says a task was already found to have lost
// its label during this call.
//
// Under usage limits (h), after the start checks: quiet hours and a plan
// limit hold every hand-out; while a budget is tight, tasks that fit go
// first (handOut.order); and the task granted reserves its estimate in its
// claim's own transaction: when that doesn't fit, nothing is granted and
// the answer is to wait (usage_budget or usage_pace).
//
// reserved are the files kept for tasks whose waits ended (reservedBusy):
// held for every task but their own.
//
// tools says which tasks of connected task tools were looked at there: one
// that wasn't is answered as the error toolCheckDue (pickChecked).
func (r *Router) pick(repo, agent, holder string, snap *snapshot, tasks []Task, waits map[int]string, reserved []InFlight, checked func(int) bool, pulled bool, maxTier string, h *handOut, tools *toolChecks) (res Result, recheck int, err error) {
	return r.pickAs(repo, agent, lease.By{Holder: holder}, snap, tasks, waits, reserved, checked, pulled, maxTier, h, tools)
}

// pickAs is pick for by: its claim keeps by's program too (#1800).
func (r *Router) pickAs(repo, agent string, by lease.By, snap *snapshot, tasks []Task, waits map[int]string, reserved []InFlight, checked func(int) bool, pulled bool, maxTier string, h *handOut, tools *toolChecks) (res Result, recheck int, err error) {
	holder := by.Holder
	// The settings in force, read once for this decision: none may be used
	// on an error, so nothing is granted (ConfigFor).
	cfg, err := r.cfg(repo)
	if err != nil {
		return Result{}, 0, err
	}
	ttl, lim := claimTTL(cfg), paceLimits(cfg)
	unlock := r.lockRepo(repo)
	defer unlock()
	now := r.now()
	key := strings.ToLower(repo)
	// Read once for this decision; claims that can't be read are an error,
	// never "none" (see lease.ErrUnread).
	active, err := r.Leases.ReadActive(repo, now)
	if err != nil {
		return Result{}, 0, err
	}
	// Checked again under the lock: a parallel call may have granted one.
	for _, l := range active {
		if mine(l, agent, holder) {
			nl, err := r.Leases.RenewBy(l.ID, holder, r.RenewTTL(repo, l), now)
			if err != nil {
				return Result{}, 0, err
			}
			return Result{Status: Assigned, Reason: "You already hold this task; your claim was renewed.",
				Task: &Task{Ref: l.Task, Paths: l.Paths}, Lease: &nl, Own: firstOwn(ownPulls(snap, l.Task, l.Agent))}, 0, nil
		}
	}
	reserve, lends := r.slotsFor(repo, agent, active)
	if res, ok := r.startCheck(repo, snap, active, lim, reserve); !ok {
		return res, 0, nil
	}
	if res, ok := openCheck(snap, lim, r.openWaiting(repo, snap, setAsidePulls(snap, tasks))); !ok {
		return res, 0, nil
	}
	if len(tasks) == 0 && len(r.sources(repo, cfg)) == 0 {
		return Result{Status: Empty, Why: NoFreeTask, Reason: NoSourceReason}, 0, nil
	}
	if len(tasks) == 0 {
		return Result{Status: Empty, Why: NoFreeTask, Reason: fmt.Sprintf("No open issues are labelled %q.", cfg.Tasks.Label)}, 0, nil
	}
	if res, ok := h.held(); ok {
		return res, 0, nil
	}
	tasks, wait, none := h.withoutHeld(tasks)
	if none {
		return wait, 0, nil
	}
	tasks, deferred := h.order(preferTier(tasks, maxTier))
	// The task held for this start goes first; those held for other
	// starts, and their files, are taken (starthold.go).
	// Tasks in folders with nothing open go first (folders.go), while
	// routing.folders_first is on (the default); off keeps the plain order.
	if cfg.FoldersFirstOn() {
		tasks = spreadFolders(tasks, folderWorkOf(r.busy(snap, active, agent, holder)))
	}
	// Tasks kept for their own work (an interrupted task, files reserved
	// for it) go first among the tasks of their label (interrupted.go).
	tasks = ownHeldFirst(keptFirst(tasks))

	busy := append(withoutAside(r.busy(snap, active, agent, holder), setAsidePulls(snap, tasks)), reserved...)
	busy = append(busy, startHeldBusy(tasks)...)
	leased := r.taken(repo, snap, active)
	released, err := r.heldAfterRelease(repo, snap, leased, now)
	if err != nil {
		return Result{}, 0, err
	}
	hc := &holdCtx{r: r, key: key, maxTier: maxTier, cfg: cfg, snap: snap, busy: busy, released: released, waits: waits}
	var skipped []Skip
	clashes, ordered, stronger, holds, people, done, aside, working := 0, 0, 0, 0, 0, 0, 0, 0
	busyFolders, firstFolder := 0, ""
	missingTasks, missingFirst := 0, ""
	for _, t := range tasks {
		t.Paths = slices.Clone(t.Paths) // the cached list stays as read
		ref := t.Ref
		if leased[ref] || t.otherStart {
			continue
		}
		if h := hc.holdOf(t); h.class != heldNone {
			skipped = append(skipped, h.skip)
			switch h.class {
			case heldReleased:
				holds++
			case heldPerson, heldForPerson:
				people++
			case heldAside:
				aside++
			case heldDone:
				done++
			case heldStronger:
				stronger++
			case heldPaths:
				working++
			case heldAfter:
				ordered++
				if first := h.missingFirst(ref); first != "" {
					missingTasks++
					missingFirst = cmp.Or(missingFirst, first)
				}
			case heldFiles:
				if h.skip.Kind == SkipFolderBusy {
					if busyFolders == 0 {
						firstFolder = folderBusyWith(h.skip.folder, h.skip.folderOpen)
					}
					busyFolders++
					break
				}
				clashes++
			}
			continue
		}
		// GitHub issues are checked against the git host before they go
		// out: a webhook may have taken one away after the list was read.
		if t.Number > 0 {
			if r.isDropped(key, t.Number, now) {
				pulled = true
				continue
			}
			if !checked(t.Number) {
				return Result{}, t.Number, nil
			}
		}
		if ok, due := tools.look(t); due != nil {
			return Result{}, 0, due
		} else if !ok {
			pulled = true
			continue
		}
		var w Reservation
		if h != nil {
			w = h.forTask(t, false)
		}
		l, err := r.Leases.GrantReserved(repo, agent, by, ref, t.Paths, ttl, now, claimCheck(t, agent, holder, func(a []lease.Lease) (Result, bool) { return r.startCheck(repo, snap, a, lim, reserve) }), r.withinFor(h, repo, w))
		if res, ok := h.usageRefused(err, w); ok {
			res.Skipped = skipped
			return res, 0, nil
		}
		if c, ok := asClash(err); ok {
			if c.wait != nil {
				return *c.wait, 0, nil
			}
			// Another server copy granted it, or its files, since the
			// claims were read: the next task, then.
			if c.sameTask {
				continue
			}
			skipped = append(skipped, c.skip)
			clashes++
			continue
		}
		if err != nil {
			return Result{}, 0, err
		}
		if lends {
			r.lend(repo, l.ID)
		}
		reason := "This task's files are free."
		if len(t.Paths) == 0 {
			reason = noPathsLine + " Add a \"Paths:\" line to the issue to route it better."
		}
		skipped = append(skipped, budgetSkips(t, deferred, tasks)...)
		return Result{Status: Assigned, Reason: reason, Task: &t, Lease: &l, Skipped: skipped}, 0, nil
	}
	if len(skipped) == 0 {
		if pulled {
			return Result{Status: Empty, Why: NoFreeTask, Reason: fmt.Sprintf("No free task still carries the %q label.", cfg.Tasks.Label)}, 0, nil
		}
		return Result{Status: Empty, Why: NoFreeTask, Reason: "Every ready task is already taken."}, 0, nil
	}
	if holds > 0 && holds+stronger == len(skipped) {
		return Result{Status: Wait, Why: NoFreeTask, Reason: justReleasedReason(skipped), Skipped: skipped}, 0, nil
	}
	if people > 0 && people+stronger == len(skipped) {
		return Result{Status: Wait, Why: NoFreeTask, Reason: needsPeopleReason, Skipped: skipped}, 0, nil
	}
	if done > 0 && done+stronger == len(skipped) {
		return Result{Status: Wait, Why: NoFreeTask, Reason: "Every free task is already done by a merged pull request (each skip says which); close those issues. Stop here.", Skipped: skipped}, 0, nil
	}
	if aside > 0 && aside+people+holds+done+stronger == len(skipped) {
		// Task-level holds are never a stop of their own (taskholds.go).
		return Result{Status: Empty, Why: NoFreeTask, Reason: asideMixedReason(aside == len(skipped), people > 0, holds > 0, done > 0, stronger > 0, maxTier), Skipped: skipped}, 0, nil
	}
	if working > 0 && working+stronger == len(skipped) {
		return Result{Status: Wait, Why: NoFreeTask, Reason: "Every free task is waiting while a planner works out its files. Try again in a few minutes.", Skipped: skipped}, 0, nil
	}
	if stronger == len(skipped) {
		return Result{Status: Wait, Why: NoFreeTask, Reason: fmt.Sprintf("Every free task needs a stronger agent than this %s one; leave them to it and stop here.", maxTier), Skipped: skipped}, 0, nil
	}
	// A task waiting for others isn't ready yet; the ones that are ready all
	// clash when clashes > 0 (tasks for a stronger agent aside).
	if busyFolders > 0 && ordered == 0 && clashes == 0 {
		return Result{Status: Wait, Why: FilesInUse, Reason: firstFolder + ". Every free task changes a folder that already has the most open pull requests; they merge one at a time there. Try again after the next merge.", Skipped: skipped}, 0, nil
	}
	clashes += busyFolders
	switch {
	case ordered == 0 && clashes > 0:
		return Result{Status: Wait, Why: FilesInUse, Reason: "Every free task touches files already in progress. Try again after the next merge.", Skipped: skipped}, 0, nil
	case clashes == 0 && ordered > 0:
		reason := "Every free task waits for other tasks to be done first (its \"After:\" line). Try again after they merge."
		if missingTasks > 0 {
			reason += " " + afterMissingSentence(missingTasks, missingFirst)
		}
		return Result{Status: Wait, Why: NoFreeTask, Reason: reason, Skipped: skipped}, 0, nil
	}
	reason := "Every free task touches files already in progress or waits for other tasks to be done first. Try again after the next merge."
	if missingTasks > 0 {
		reason += " " + afterMissingSentence(missingTasks, missingFirst)
	}
	return Result{Status: Wait, Why: FilesInUse, Reason: reason, Skipped: skipped}, 0, nil
}

// holdClass says what holds a task that isn't handed out now.
type holdClass int

const (
	heldNone      holdClass = iota // free: handed out now
	heldReleased                   // its claim was just given back
	heldPerson                     // held for a person (needsperson.go), or its Paths line can't be read
	heldForPerson                  // its text says only a person does it (forperson.go)
	heldUnread                     // its Paths line can't be read (a person corrects it)
	heldAside                      // set aside after review rounds, or too big
	heldDone                       // done by a merged pull request
	heldStronger                   // needs a stronger agent than maxTier
	heldAfter                      // waits for other tasks ("After:")
	heldPaths                      // waits for a planner to write its Paths (paths_wait.go)
	heldFiles                      // waits for files of an open pull request or claim
)

// hold is why one task isn't handed out now: its Skip, as next_task gives
// it, the same words as Queued.WaitsFor, and what kind of hold it is.
type hold struct {
	class holdClass
	skip  Skip
	waits string
	// missing: for heldAfter, the After: numbers that don't exist.
	missing []int
	// notInTool: for heldAfter, the After: refs of a connected task tool
	// that it doesn't have.
	notInTool []string
	// clash: the files of work in progress (firstClash), the only hold the
	// queue counts in FileWaits.
	clash bool
}

// holdCtx is what holdOf reads, gathered once per decision.
type holdCtx struct {
	r        *Router
	key      string
	maxTier  string // the asking agent's tier; "" for any
	cfg      config.Config
	snap     *snapshot
	busy     []InFlight
	released map[string]lease.Released
	waits    map[int]string
	// work is the open agent pull requests and claims by folder, read from
	// busy on first use (folders.go).
	work *folderWork
}

// folders is the open work by folder, read once per decision.
func (c *holdCtx) folders() folderWork {
	if c.work == nil {
		w := folderWorkOf(c.busy)
		c.work = &w
	}
	return *c.work
}

// holdOf is the one place that decides whether t is handed out now (held
// for a person, After:, files of an open pull request or claim, pull request
// waits, set aside, tier, given back, done elsewhere): next_task (pick) and
// the queue the dispatcher counts free tasks from (Queue) both use it, so
// no builder is started for a task next_task would not hand out (#4631).
// Claims on t itself (leased) and the git host check before a grant stay
// with the callers. Zero class: free.
func (c *holdCtx) holdOf(t Task) hold {
	ref := t.Ref
	if _, ok := c.released[ref]; ok {
		return hold{class: heldReleased, skip: Skip{Task: ref, With: justReleasedWith}, waits: "its claim was just given back"}
	}
	// With ideas at decide, held for a person (needsperson.go): a Paths
	// line that can't be read included.
	if t.needsPerson {
		w := NeedsPersonWaits
		if t.PathsUnread != "" {
			w = NeedsFixWaits
		}
		return hold{class: heldPerson, skip: needsPersonSkip(t), waits: w}
	}
	// Edited after it was labelled by someone without write access, or
	// who can't be identified (editedafterlabel.go): a person labels it
	// again.
	if t.edited != nil {
		return hold{class: heldPerson, skip: editedSkip(t), waits: editedWaits(t)}
	}
	// Its text says only a person does it (forperson.go), allowed or not.
	if t.forPerson {
		return hold{class: heldForPerson, skip: forPersonSkip(t), waits: ForPersonWaits}
	}
	// Set aside after too many review rounds, or too big (taskholds.go):
	// another task goes out instead.
	if s, ok := taskHoldSkip(t); ok {
		return hold{class: heldAside, skip: s, waits: taskHoldWaits(t)}
	}
	if by := c.r.doneByMerge(c.key, t.Number, c.snap.merged); by > 0 {
		reason := doneByMergeReason(t.Number, by)
		return hold{class: heldDone, skip: Skip{Task: ref, With: reason, Kind: SkipDone}, waits: reason}
	}
	if t.PathsUnread != "" && !t.PathsUnread.Dropped() {
		return hold{class: heldUnread, skip: Skip{Task: ref, With: unreadHead(t.PathsUnread) + " can't be read: " + t.PathsUnread.Entry() + ". Ask for the issue's " + t.PathsUnread.Line() + " to be corrected: " + t.PathsUnread.Fix() + "."}, waits: NeedsFixWaits}
	}
	if tierAbove(t.Tier, c.maxTier) {
		w := "needs a " + cmp.Or(t.Tier, TierStandard) + " agent"
		return hold{class: heldStronger, skip: Skip{Task: ref, With: w}, waits: w}
	}
	if t.pathsWait {
		w := pathsWaitReason(ref)
		return hold{class: heldPaths, skip: Skip{Task: ref, With: w}, waits: w}
	}
	if t.afterMany {
		return hold{class: heldAfter, skip: Skip{Task: ref, With: afterManyReason}, waits: afterManyReason}
	}
	if t.afterWait != "" {
		return hold{class: heldAfter, skip: Skip{Task: ref, With: "waits for " + t.afterWait, Kind: SkipAfter, Blockers: t.afterBlockers}, waits: t.afterWait,
			missing: missingWaits(t.afterWait), notInTool: NotInTool(t.afterWait)}
	}
	if w, ok := c.waits[t.Number]; ok && t.Number > 0 {
		return hold{class: heldAfter, skip: Skip{Task: ref, With: "waits for " + w, Kind: SkipAfter, Blockers: afterRefs(w)}, waits: w, missing: missingWaits(w)}
	}
	if t.waitsPR > 0 {
		s := prWaitSkip(ref, t.waitsPR, t.waitsFile)
		return hold{class: heldFiles, skip: s, waits: "PR #" + strconv.Itoa(t.waitsPR)}
	}
	if s, held := oneAtATimeSkip(t, c.snap.inFlight, c.cfg.Routing.OneAtATime); held {
		return hold{class: heldFiles, skip: s, waits: s.With}
	}
	if s, held := folderBusySkip(t, c.folders(), c.cfg); held {
		return hold{class: heldFiles, skip: s, waits: s.With}
	}
	if s, clash := firstClash(t, c.busy); clash {
		return hold{class: heldFiles, skip: s, waits: s.With, clash: true}
	}
	return hold{}
}

// releaseGrace is how long a task whose claim was given back
// (lease.Store.Release) isn't handed out again, by next_task or claim_task,
// unless a read of the git host that started at least this long after the
// release shows it free (#2214). An agent gives its claim back right after
// opening its pull request, and the git host can list that pull request a
// little later, or another server copy can still have the list from before:
// handing the task out then would set a second agent on the same work.
// One exception: claim_task lets the agent that gave the claim back (same
// name and holder, see gaveBack) claim it again at once while it has no
// open pull request for the task.
const releaseGrace = 2 * time.Minute

// justReleasedWith is a held task's Skip.With.
const justReleasedWith = "its claim was just given back"

// justReleasedReason is the answer when the tasks just given back are the
// only ones held.
func justReleasedReason(skipped []Skip) string {
	for _, s := range skipped {
		if s.With == justReleasedWith {
			return "Task " + s.Task + "'s claim was just given back; try again in " + graceWords(releaseGrace) + "."
		}
	}
	return "A task's claim was just given back; try again in " + graceWords(releaseGrace) + "."
}

// ReleaseGraceWords says how long a task whose claim was given back stays
// held (releaseGrace), in plain words, for answers such as release_claim's.
func ReleaseGraceWords() string {
	return graceWords(releaseGrace)
}

// graceWords is d in plain words: "about a minute", "about two minutes",
// or "about N minutes".
func graceWords(d time.Duration) string {
	m := int((d + 30*time.Second) / time.Minute)
	switch {
	case m <= 1:
		return "about a minute"
	case m < len(smallNumbers):
		return "about " + smallNumbers[m] + " minutes"
	}
	return fmt.Sprintf("about %d minutes", m)
}

// smallNumbers spells the numbers graceWords writes in words.
var smallNumbers = []string{"zero", "one", "two", "three", "four", "five", "six", "seven", "eight", "nine", "ten"}

// handedIn answers claim_task for task when the caller's own open pull
// request does it (own) and a claim on task was given back within
// releaseGrace of now: the work was just handed in, so nothing is granted
// (ok true). The release marks are shared by every server copy.
func (r *Router) handedIn(repo, task string, paths []string, own map[int]string, snap *snapshot, now time.Time) (Result, bool, error) {
	marks, err := r.Leases.ReadReleased(repo, now)
	if err != nil {
		return Result{}, false, err
	}
	for _, m := range marks {
		if m.Task != task || !now.Before(m.At.Add(releaseGrace)) {
			continue
		}
		// Tests failed or changes were asked after the give-back: the pull
		// request is known and there is work on it (fixnow.go).
		if r.fixNowFor(repo, task, m, snap) {
			continue
		}
		t := Task{Ref: task, Paths: paths}
		pr := firstOwn(own)
		reason := fmt.Sprintf("Task %s was already handed in with pull request #%d and its claim was just given back; nothing to do now. If the pull request needs changes, claim it again in %s.", task, pr.Number, graceWords(m.At.Add(releaseGrace).Sub(now)))
		return Result{Status: Wait, Why: NoFreeTask, Reason: reason, Task: &t, Own: pr}, true, nil
	}
	return Result{}, false, nil
}

// HandedIn lists the tasks in repo whose claim was given back within
// releaseGrace of now (lease.Store.ReadReleased, shared by every server
// copy): claim_task refuses them for that long (handedIn), so the
// dispatcher starts no builder for them until it ends; one started sooner
// is refused its claim and, as one start is made per head, isn't tried
// again.
func (r *Router) HandedIn(repo string, now time.Time) (map[string]bool, error) {
	marks, err := r.Leases.ReadReleased(repo, now)
	if err != nil {
		return nil, err
	}
	if len(marks) == 0 {
		return nil, nil
	}
	snap := r.cachedSnapshot(repo) // no read of the git host; nil waits
	var out map[string]bool
	for _, m := range marks {
		if !now.Before(m.At.Add(releaseGrace)) || r.fixNowFor(repo, m.Task, m, snap) {
			continue
		}
		if out == nil {
			out = map[string]bool{}
		}
		out[m.Task] = true
	}
	return out, nil
}

// errReleaseDue says a claim in the repository was given back more than
// releaseGrace ago and the snapshot a decision used was read before that
// grace ended: the caller reads the git host again (afterRelease), outside
// the repository's lock, and decides again from that read.
var errReleaseDue = errors.New("route: a claim's release grace ended after the snapshot was read")

// heldAfterRelease is the tasks given back in repo (lease.Store.ReadReleased,
// shared by every server copy) that snap, read before releaseGrace had
// passed since, may not show the pull request of yet. A task that an open
// pull request in snap already does (taken) isn't in it: that pull request
// holds it. Each held task maps to its mark, which says who gave it back
// (gaveBack). Marks end by themselves (lease.ReleasedFor), so the hold is
// bounded: releaseGrace and one read after it (afterRelease).
//
// The marks are read once per decision, here, under the repository's lock
// and after its claims (so a claim given back in between is seen in one or
// the other). When a mark's grace has ended but snap was read before then,
// the answer is errReleaseDue, unless snap is already the read made for it
// (snapshot.afterRelease): then the task stays held, the strict answer.
func (r *Router) heldAfterRelease(repo string, snap *snapshot, taken map[string]bool, now time.Time) (map[string]lease.Released, error) {
	marks, err := r.Leases.ReadReleased(repo, now)
	if err != nil {
		return nil, err
	}
	var out map[string]lease.Released
	for _, m := range marks {
		end := m.At.Add(releaseGrace)
		if taken[m.Task] || !snap.at.Before(end) {
			continue
		}
		if !now.Before(end) && !snap.afterRelease {
			return nil, errReleaseDue
		}
		if out == nil {
			out = map[string]lease.Released{}
		}
		out[m.Task] = m
	}
	return out, nil
}

// gaveBack reports whether m is a claim agent, as holder, gave back
// itself: both its session name and its holder match. A mark that doesn't
// name both matches nobody, so it holds everyone (fail closed).
func gaveBack(m lease.Released, agent, holder string) bool {
	return m.Agent != "" && m.Holder != "" &&
		lease.SameAgent(m.Agent, agent) && m.Holder == holder
}

// afterRelease is a fresh read of repo, made when heldAfterRelease says a
// release's grace has ended since snap was read: the read that ends the
// hold. It is one read, shared with everyone asking at the same time, made
// outside the repository's lock.
func (r *Router) afterRelease(ctx context.Context, repo string) (*snapshot, error) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	gen := r.snapGen(key)
	r.mu.Unlock()
	v, err := r.reads.do(ctx, readKey("released", key, gen), func(ctx context.Context) (any, error) {
		s, err := r.rebuild(ctx, repo, true) // every part read after the grace ended
		if err != nil {
			return nil, err
		}
		fresh := *s
		fresh.afterRelease = true
		return &fresh, nil
	})
	if err != nil {
		return nil, hostErr(err)
	}
	fresh := v.(*snapshot)
	if fresh.settingsErr != nil {
		return nil, fresh.settingsErr
	}
	return fresh, nil
}

// renewHeld renews and returns the task agent (as holder) already holds,
// if any.
func (r *Router) renewHeld(repo, agent, holder string) (Result, bool, error) {
	unlock := r.lockRepo(repo)
	defer unlock()
	now := r.now()
	active, err := r.Leases.ReadActive(repo, now)
	if err != nil {
		return Result{}, false, err
	}
	for _, l := range active {
		if mine(l, agent, holder) {
			nl, err := r.Leases.RenewBy(l.ID, holder, r.RenewTTL(repo, l), now)
			if err != nil {
				return Result{}, false, err
			}
			return Result{Status: Assigned, Reason: "You already hold this task; your claim was renewed.",
				Task: r.cachedTask(repo, l.Task, l.Paths, nl.ID), Lease: &nl}, true, nil
		}
	}
	return Result{}, false, nil
}

// cachedTask is the task ref with its text filled from the last task list
// read for repo, when that list has it: the same fields next_task gives
// (listedText), for every task source (#1824). It never calls the git
// host, so a held task is still renewed while the host is down. leaseID is
// the claim it is renewed under (the fix-main task names its branch,
// FixMainBranch).
func (r *Router) cachedTask(repo, ref string, paths []string, leaseID string) *Task {
	if ref == FixMainRef {
		snap := r.cachedSnapshot(repo)
		return r.fixMainTaskFor(repo, snap, r.fixBranch(repo, leaseID))
	}
	t := &Task{Ref: ref, Paths: paths}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.tasks[strings.ToLower(repo)].tasks {
		if c.Ref == ref {
			listedText(t, c)
			break
		}
	}
	return t
}

// listedText copies the fields of c, a task of the list, that tell an agent
// what it is (its number, title, link, text, done-when, attached files,
// source, order and tier) into t, keeping t's ref and paths.
func listedText(t *Task, c Task) {
	t.Number, t.Title, t.URL, t.Tier = c.Number, c.Title, c.URL, c.Tier
	t.DoneWhen, t.Body, t.CheckText, t.SourceName = c.DoneWhen, c.Body, c.CheckText, c.SourceName
	t.Attached, t.AttachedBy = c.Attached, c.AttachedBy
	t.Order, t.Priority = c.Order, c.Priority
}

// riskyPaths is the risky-files list in force for repo: RiskyPaths, or
// the presets' Sensitive list without it.
func (r *Router) riskyPaths(ctx context.Context, repo string) []string {
	if r.RiskyPaths != nil {
		if p := r.RiskyPaths(ctx, repo); len(p) > 0 {
			return p
		}
	}
	return mergerule.Sensitive
}

// CachedTier is task ref's tier from the last task list read for repo
// (never calling the git host); empty when it isn't in that list.
func (r *Router) CachedTier(repo, ref string) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.tasks[strings.ToLower(repo)].tasks {
		if strings.EqualFold(c.Ref, ref) {
			return c.Tier
		}
	}
	return ""
}

// needsPeopleReason is the wait answer when every free task needs a person.
const needsPeopleReason = "Every free task needs a person first: one whose Paths line is missing or could change agent rules, .mergepace.yml or CI must be allowed on the repository's Today page, one whose Paths or After: line can't be read must have that line corrected on the issue, one edited after it was labelled by someone without write access must be labelled again by a maintainer, and one whose text says 'For: a person' is done by a person (each skip says which). Stop here."
