package route

// Task-level holds (docs/design/usage/README.md, "Per task" and "What
// agents are told"; build step U14, #316). A task whose pull requests got
// "changes asked" as many times as "Most review rounds" allows (3 unless
// changed) is set aside: next_task doesn't hand it out (task_held
// review_rounds) until a person with write access, signed in on the web,
// presses "Hand it out again", which resets its count. With "Biggest task"
// set and "Also hold big tasks" on, a task whose estimate's median is above
// it isn't handed out either (task_held too_big): a planner splits it.
// Neither reason ever reaches an agent as a stop: next_task hands out
// another task, or answers no_free_task.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/usage"
)

// Skip.Kind and task_held Detail of the task-level holds.
const (
	// SkipReviewRounds: the task is set aside after too many review rounds.
	SkipReviewRounds = "review_rounds"
	// SkipTooBig: the task is estimated over the biggest task, and big tasks
	// are held.
	SkipTooBig = "too_big"
	// SkipGivenBack: the task is set aside after its claims were given
	// back GiveBacksMost times in a row with no pull request (#5114).
	SkipGivenBack = "given_back"
)

// Queued.WaitsFor of a task held by a task-level hold.
const (
	// ReviewRoundsWaits: set aside after too many review rounds.
	ReviewRoundsWaits = "a person: it reached the most review rounds"
	// TooBigWaits: estimated over the biggest task while big tasks are held.
	TooBigWaits = "a split: it is estimated over the biggest task"
	// GivenBackWaits: set aside after its claims were given back twice in
	// a row with no pull request.
	GivenBackWaits = "a person: builders gave it back twice"
)

// TaskLimits are a repository's per-task limits in force.
type TaskLimits struct {
	// ReviewRounds is "Most review rounds": a task with this many rounds
	// counted is set aside. Less than 1 counts as 1.
	ReviewRounds int
	// Biggest is "Biggest task" in tokens (0: off), and HoldBig "Also hold
	// big tasks".
	Biggest int64
	HoldBig bool
}

// TaskHolds reads what the task-level holds are decided from. The server
// sets it (Router.Holds) when it keeps a database; nil holds nothing.
type TaskHolds interface {
	// TaskLimits reads repo's per-task limits in force, fresh.
	TaskLimits(ctx context.Context, repo string) (TaskLimits, error)
	// TaskRounds reads how many review rounds each of tasks (refs) has had
	// since a person last handed it out again; a task not in the answer
	// has none.
	TaskRounds(ctx context.Context, repo string, tasks []string) (map[string]int, error)
}

// holdsUnread is next_task's answer when the task-level holds can't be
// read: nothing new is handed out until they are (fail closed).
func holdsUnread() Result {
	return Result{Status: Wait, Reason: "Mergepace couldn't read this repository's review rounds, claims given back or task sizes just now, so no task is handed out. Try again in a minute."}
}

// markTaskHolds returns tasks with the task-level holds marked (a copy;
// the cached list stays as read): the claims given back of a task set
// aside for them (markGiveBacks, decided on snap), the review rounds of a
// task set aside, and the estimate's median of a task held as too big. An
// error when what they are decided from can't be read: the caller hands
// nothing out.
func (r *Router) markTaskHolds(ctx context.Context, repo string, snap *snapshot, tasks []Task) ([]Task, error) {
	tasks, err := r.markGiveBacks(ctx, repo, snap, tasks)
	if err != nil {
		return tasks, err
	}
	// Held while a reviewer checks that it is already done (alreadydone.go).
	if tasks, err = r.markDoneChecks(ctx, repo, tasks); err != nil {
		return tasks, err
	}
	if r.Holds == nil || len(tasks) == 0 {
		return tasks, nil
	}
	lim, err := r.Holds.TaskLimits(ctx, repo)
	if err != nil {
		return tasks, err
	}
	refs := make([]string, 0, len(tasks))
	for _, t := range tasks {
		refs = append(refs, t.Ref)
	}
	rounds, err := r.Holds.TaskRounds(ctx, repo, refs)
	if err != nil {
		return tasks, err
	}
	var medians []int64
	if lim.Biggest > 0 && lim.HoldBig && r.Estimates != nil {
		// The same estimate the Overview's "Big task" line and the
		// answer show (TaskEstimates); with no estimates kept nothing is
		// flagged, so nothing is held.
		ectx, cancel := context.WithTimeout(ctx, estimateRead)
		rows, err := r.Estimates(ectx, repo)
		cancel()
		if err != nil {
			return tasks, err
		}
		now := r.now()
		medians = make([]int64, len(tasks))
		for i, t := range tasks {
			medians[i] = pickEstimate(rows, cmp.Or(t.Tier, TierStandard), t.Paths, now).Median
		}
	}
	most := max(lim.ReviewRounds, 1)
	var out []Task
	for i, t := range tasks {
		n := rounds[t.Ref]
		big := medians != nil && medians[i] > lim.Biggest
		if n < most && !big {
			continue
		}
		if out == nil {
			out = make([]Task, len(tasks))
			copy(out, tasks)
		}
		if n >= most {
			out[i].rounds = n
		}
		if big {
			out[i].bigMedian, out[i].biggest = medians[i], lim.Biggest
		}
	}
	if out == nil {
		return tasks, nil
	}
	return out, nil
}

// taskHoldSkip is the Skip of t when a task-level hold keeps it from being
// handed out (ok true): a set-aside first.
func taskHoldSkip(t Task) (Skip, bool) {
	switch {
	case t.doneCheck != "":
		return doneCheckSkip(t), true
	case HasExampleText(t.CheckText):
		return Skip{Task: t.Ref, Kind: SkipExampleText, With: exampleTextSays}, true
	case t.rounds > 0:
		return Skip{Task: t.Ref, Kind: SkipReviewRounds, heldKey: strconv.Itoa(t.rounds),
			With: fmt.Sprintf("set aside after %d review rounds: a person splits it or hands it out again", t.rounds)}, true
	case t.givenBack != 0:
		return Skip{Task: t.Ref, Kind: SkipGivenBack, heldKey: strconv.FormatInt(t.givenBackAt.Unix(), 10),
			With: givenBackText(t)}, true
	case t.bigMedian > 0:
		return Skip{Task: t.Ref, Kind: SkipTooBig,
			With: fmt.Sprintf("big task: about %s tokens, over this repository's biggest task (%s); split it", usage.Short(t.bigMedian), usage.Short(t.biggest))}, true
	}
	return Skip{}, false
}

// taskHoldWaits is the Queued.WaitsFor of t under a task-level hold, empty
// when none holds it.
func taskHoldWaits(t Task) string {
	switch {
	case t.doneCheck != "":
		return AlreadyDoneWaits
	case HasExampleText(t.CheckText):
		return ExampleTextWaits
	case t.rounds > 0:
		return ReviewRoundsWaits
	case t.givenBack != 0:
		return GivenBackWaits
	case t.bigMedian > 0:
		return TooBigWaits
	}
	return ""
}

// asideReason is next_task's answer when every task it could hand out is
// held by a task-level hold (or needs a stronger agent): no_free_task, never
// a stop of its own.
const asideReason = "No free task: the ready ones are set aside (after too many review rounds, or given back twice with no pull request) or too big to hand out (each skip says which). A person hands them out again or splits them. Stop here."

// asideMixedReason is asideReason for the case that other skips come with
// the tasks set aside: it names each kind (people, given back just now, done
// by a merged pull request, needing a stronger agent). Only set-aside tasks:
// asideReason itself.
func asideMixedReason(only, people, holds, done, stronger bool, maxTier string) string {
	if only {
		return asideReason
	}
	var parts []string
	if people {
		parts = append(parts, "some need a person first (allow them on the repository's Today page, correct their Paths or After: line, or, for one edited after it was labelled, have a maintainer label it again)")
	}
	if holds {
		parts = append(parts, "some had their claim just given back")
	}
	if done {
		parts = append(parts, "some are already done by a merged pull request (close those issues)")
	}
	if stronger {
		parts = append(parts, "some need a stronger agent than this "+maxTier+" one")
	}
	return "No free task: some ready ones are set aside (after too many review rounds, or given back twice with no pull request) or too big to hand out; " + strings.Join(parts, "; ") + " (each skip says which). Stop here."
}

// ReadyRefs are the refs of repo's ready tasks, from the cached task list
// (read when it is older than CacheFor): what "Too many review rounds"
// keeps its tasks to, so the alert goes away once a task is done.
func (r *Router) ReadyRefs(ctx context.Context, repo string) (map[string]bool, error) {
	tasks, err := r.openTasks(ctx, repo)
	if err != nil {
		return nil, hostErr(err)
	}
	out := make(map[string]bool, len(tasks))
	for _, t := range tasks {
		out[t.Ref] = true
	}
	return out, nil
}

// SetAsideNote is shown for an open pull request whose task is set aside
// after too many review rounds (Queue.SetAside, InFlight.SetAside): it holds
// no files, so other tasks may touch them.
const SetAsideNote = "set aside: its files are free"

// setAsidePulls says which of snap's open pull requests hold no files
// because their task is set aside for review rounds (#4634). tasks are the
// ready tasks already marked by markTaskHolds, the one read next_task
// decides from: no second check. A pull request counts only when it names
// the issues it closes and every one of them is a set-aside task in tasks;
// one whose task can't be told holds its files (fail closed). Handing the
// task out again clears its rounds, so the pull request holds again from
// the next read.
func setAsidePulls(snap *snapshot, tasks []Task) map[int]bool {
	if snap == nil || len(snap.inFlight) == 0 {
		return nil
	}
	var rounds map[int]bool
	for _, t := range tasks {
		if t.rounds > 0 && t.Number > 0 {
			if rounds == nil {
				rounds = map[int]bool{}
			}
			rounds[t.Number] = true
		}
	}
	if rounds == nil {
		return nil
	}
	var out map[int]bool
	for _, f := range snap.inFlight {
		if f.PR == 0 || f.doneBy != 0 || len(f.closes) == 0 {
			continue
		}
		all := true
		for _, n := range f.closes {
			all = all && rounds[n]
		}
		if !all {
			continue
		}
		if out == nil {
			out = map[int]bool{}
		}
		out[f.PR] = true
	}
	return out
}

// asideNow is setAsidePulls for a call that hasn't marked the tasks yet
// (claim_task, add_files, the board): one read of the cached task list and
// of the rounds, only when an open pull request could be set aside. When
// they can't be read nothing is set aside (fail closed).
func (r *Router) asideNow(ctx context.Context, repo string, snap *snapshot) map[int]bool {
	if r.Holds == nil || snap == nil {
		return nil
	}
	has := false
	for _, f := range snap.inFlight {
		has = has || (f.PR != 0 && len(f.closes) > 0)
	}
	if !has {
		return nil
	}
	tasks, err := r.openTasks(ctx, repo)
	if err != nil {
		return nil
	}
	marked, err := r.markTaskHolds(ctx, repo, snap, tasks)
	if err != nil {
		return nil
	}
	return setAsidePulls(snap, marked)
}

// withoutAside is list without the pull requests in aside: they hold no
// files. A copy; list stays as it is.
func withoutAside(list []InFlight, aside map[int]bool) []InFlight {
	if len(aside) == 0 {
		return list
	}
	out := make([]InFlight, 0, len(list))
	for _, f := range list {
		if f.PR == 0 || !aside[f.PR] {
			out = append(out, f)
		}
	}
	return out
}

// markAside is list with SetAside set on the pull requests in aside (a copy).
func markAside(list []InFlight, aside map[int]bool) []InFlight {
	if len(aside) == 0 {
		return list
	}
	out := slices.Clone(list)
	for i := range out {
		if out[i].PR != 0 && aside[out[i].PR] {
			out[i].SetAside = SetAsideNote
		}
	}
	return out
}

// Claims given back (#5114). Each claim given back (lease.Store.Release)
// is saved with a mark of the task's text and Paths line (NoteGiveBack).
// A task whose newest GiveBacksMost give-backs have no pull request for it
// in between is set aside: next_task and claim_task skip it (task_held
// given_back), its files are free, and Today's Needs you shows it with
// Hand it out again. Facts only: claims, pull requests and the task's own
// text and changed time, never what a comment says. The count starts over
// when
//   - a pull request for the task is open (from the same read of the open
//     pull requests every decision makes; a fork's doesn't count);
//   - the task's Paths line changed since a give-back: those with another
//     mark don't count (a comment, a note, an "After:" line or any other
//     change to the issue that leaves its Paths line alone doesn't:
//     builders and people comment on a task all the time, and the issue's
//     updated time says nothing about who or why);
//   - a give-back made within releaseGrace before a pull request for the
//     task closed or merged isn't counted (the work was handed in), and
//     none is saved while one is open (NoteGiveBack);
//   - a person hands it out again on Today (HandOutAgain).
//
// Nor is a claim given back because add_files said the task waits for an
// open pull request that holds a file (#6496).
//
// A claim given back with its pushed branch (a hand-off, handoff.go) isn't
// saved either: its work was handed in. Nor is one given back as already
// done (alreadydone.go): a reviewer checks it.

// GiveBacksMost is how many claims given back in a row with no pull
// request set a task aside.
const GiveBacksMost = 2

// givenBackWith is a task set aside for its claims given back, as a skip
// says it.
const givenBackWith = "given back twice with no pull request: a person hands it out again on Today, or closes it"

// stoppedWith is a task set aside because its runs stopped
// interrupted.Most times in a row with nothing new pushed, as a skip says
// it.
const stoppedWith = "its runs stopped %d times in a row with nothing new pushed: a person hands it out again on Today, or closes it"

// givenBackText is the skip's words for t, set aside for its claims given
// back or its runs that stopped (stopped).
func givenBackText(t Task) string {
	if t.stopped {
		return fmt.Sprintf(stoppedWith, interrupted.Most)
	}
	return givenBackWith
}

// giveBackIO bounds one read or write of the saved give-backs.
const giveBackIO = 5 * time.Second

// GiveBack is one claim on a task given back.
type GiveBack struct {
	// At is when it was given back.
	At time.Time
	// Mark is taskMark of the task when it was given back, "" when the
	// task wasn't in the cached list (it then counts whatever the task
	// says now).
	Mark string
	// Why is the one line the agent sent with release_claim, "" for none
	// (#6491): its own words, outside text, shown and never acted on.
	Why string
}

// GiveBackStore keeps the claims given back per task (*store.DB), so every
// server copy and a restart count the same ones.
type GiveBackStore interface {
	// SaveGiveBack saves one claim on task given back.
	SaveGiveBack(ctx context.Context, repo, task string, g GiveBack) error
	// GiveBacks reads the newest give-backs (at least GiveBacksMost) of
	// each of tasks that has any, newest first.
	GiveBacks(ctx context.Context, repo string, tasks []string) (map[string][]GiveBack, error)
	// EndGiveBacks forgets task's give-backs at or before upTo.
	EndGiveBacks(ctx context.Context, repo, task string, upTo time.Time) error
}

// taskMark is a hash of what t may change: its Paths line. An edit to it
// changes the mark (a rewritten task starts afresh); notes, "After:" lines
// and other text don't (#5339).
func taskMark(t Task) string {
	sum := sha256.Sum256([]byte(strings.Join(t.Paths, "\n")))
	return hex.EncodeToString(sum[:12])
}

// NoteGiveBack saves that a claim on task in repo was given back at at,
// with the task's mark from the cached task list: lease.Store.GaveBack.
// The fix-main task isn't counted (it is a new task each time main
// breaks). A save that fails is logged: that give-back isn't counted.
func (r *Router) NoteGiveBack(repo, task string, at time.Time) {
	if r.GiveBacks == nil || task == "" || task == FixMainRef {
		return
	}
	// A claim given back by a run whose agent ended at once (NoteFastEnd)
	// says something about the agent, not the task: not counted (#6509).
	// Its why, if any (NoteGiveBackWhy), is saved with it (#6491).
	note := r.takeReleaseNote(repo, task)
	if note.fast {
		return
	}
	// Nor is a claim whose run stopped with its task interrupted
	// (interrupted.go, #1467): interrupted, not failed.
	if note.interrupted {
		return
	}
	// A claim given back while a pull request for the task is open was
	// handed in, not given up on: it isn't saved. Only the cached read is
	// used (no call to the git host); with none, it is saved and the
	// count's own read drops it if a pull request closed just after.
	if snap := r.cachedSnapshot(repo); snap != nil && r.handedInTo(repo, snap)[task] {
		return
	}
	// Nor is one given back while the task carries the question label: the
	// label takes it off the ready list before the claim is given back, and
	// the builder asked rather than gave up. Unread counts (fail closed).
	if r.askedNow(repo, task) {
		return
	}
	// Nor is one given back with its pushed branch (handoff.go, #6256):
	// the work was handed in, only its pull request couldn't be opened.
	if _, ok := r.savedHandoff(context.Background(), repo, task); ok {
		return
	}
	// Nor is one given back as already done (alreadydone.go, #64): a
	// reviewer checks it, and nothing was given up on.
	if r.savedDoneClaim(repo, task) {
		return
	}
	// Nor is one Mergepace's own answer asked for: add_files found a file
	// held by an open pull request and the task now waits for it
	// (savePRWaits, #6496). Same saved read the decisions use.
	if r.waitsForPR(repo, task) {
		return
	}
	mark := r.markOf(repo, task)
	ctx, cancel := context.WithTimeout(context.Background(), giveBackIO)
	defer cancel()
	if err := r.GiveBacks.SaveGiveBack(ctx, repo, task, GiveBack{At: at, Mark: mark, Why: note.why}); err != nil {
		r.logger().Warn("route: couldn't save a claim given back; it isn't counted", "repo", repo, "task", task, "err", err)
		return
	}
	// A claim given back and counted ends the task's interrupted state:
	// its files are no longer kept for a continuation.
	r.endInterrupted(ctx, repo, task, at)
}

// handedInTo is the tasks a pull request of snap stands for when a claim on
// them is given back: the ones taken (they close it, or its branch is it)
// and the ones an open pull request says it is part of ("Part of #12": one
// slice of a bigger task). A fork's pull request stands for nothing. taken
// itself stays as it is: a "Part of" pull request doesn't take the task.
func (r *Router) handedInTo(repo string, snap *snapshot) map[string]bool {
	out := r.taken(repo, snap, nil)
	for _, f := range snap.inFlight {
		if f.PR == 0 || f.fork {
			continue
		}
		for _, n := range f.partOf {
			out["#"+strconv.Itoa(n)] = true
		}
	}
	return out
}

// askedNow is whether task carries the question label, from the cached
// list of such tasks or a read within giveBackIO; false when it can't be
// told (the give-back then counts).
func (r *Router) askedNow(repo, task string) bool {
	ctx, cancel := context.WithTimeout(context.Background(), giveBackIO)
	defer cancel()
	refs, unread, _ := r.Asked(ctx, repo)
	return !unread && refs[task]
}

// rememberMarks keeps the mark of each of tasks (key: the repository,
// lower case) for markOf, at most maxMarks per repository: past it the
// oldest are forgotten all at once, and a give-back then counts whatever
// the Paths line says (fail closed). The caller holds r.mu.
func (r *Router) rememberMarks(key string, lists ...[]Task) {
	m := r.marks[key]
	if m == nil {
		if r.marks == nil {
			r.marks = map[string]map[string]string{}
		}
		m = map[string]string{}
		r.marks[key] = m
	}
	for _, l := range lists {
		for _, t := range l {
			if len(m) >= maxMarks {
				clear(m)
			}
			m[t.Ref] = taskMark(t)
		}
	}
}

// maxMarks caps the marks remembered per repository.
const maxMarks = 5000

// markOf is the mark of task's Paths line: from the cached task list, or,
// once the task has left it, as it was when last read ("" when never).
func (r *Router) markOf(repo, task string) string {
	if t, ok := r.cachedFull(repo, task); ok {
		return taskMark(t)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.marks[strings.ToLower(repo)][task]
}

// waitsForPR is whether task has a saved wait for a pull request that is
// still open (readTaskWaits, from the cached read: no call to the git
// host). Without a cached read or a PRWaitStore it is false.
func (r *Router) waitsForPR(repo, task string) bool {
	snap := r.cachedSnapshot(repo)
	if snap == nil || r.PRWaits == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), giveBackIO)
	defer cancel()
	_, ok := r.readTaskWaits(ctx, repo, snap).waits[strings.ToLower(task)]
	return ok
}

// cachedFull is task ref as the last task list read for repo has it.
func (r *Router) cachedFull(repo, ref string) (Task, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, c := range r.tasks[strings.ToLower(repo)].tasks {
		if c.Ref == ref {
			return c, true
		}
	}
	return Task{}, false
}

// givenBackRun is how many of list (newest first) count for a task whose
// mark is now mark ("" when it can't be told: all of them), and when the
// newest of them was given back. The run stops at the first give-back
// made on another text or Paths line.
func givenBackRun(list []GiveBack, mark string) (n int, last time.Time) {
	for _, g := range list {
		if mark != "" && g.Mark != "" && g.Mark != mark {
			break
		}
		if n == 0 {
			last = g.At
		}
		n++
	}
	return n, last
}

// markGiveBacks returns tasks with those set aside for their claims given
// back marked (givenBack; a copy when any is). snap is the read of the open
// pull requests the decision uses: a task one of them does has its count
// started over (nil: none is known). An error when the give-backs can't be
// read: the caller hands nothing out (fail closed).
func (r *Router) markGiveBacks(ctx context.Context, repo string, snap *snapshot, tasks []Task) ([]Task, error) {
	return r.markAsideBy(ctx, repo, snap, tasks, taskMark)
}

// markAsideBy is markGiveBacksBy, then markStopped: a task set aside for
// its claims given back, or for its runs that stopped.
func (r *Router) markAsideBy(ctx context.Context, repo string, snap *snapshot, tasks []Task, markOf func(Task) string) ([]Task, error) {
	tasks, err := r.markGiveBacksBy(ctx, repo, snap, tasks, markOf)
	if err != nil {
		return tasks, err
	}
	return r.markStopped(ctx, repo, snap, tasks)
}

// markGiveBacksBy is markGiveBacks with markOf saying each task's mark now
// ("" when it can't be told: every give-back counts).
func (r *Router) markGiveBacksBy(ctx context.Context, repo string, snap *snapshot, tasks []Task, markOf func(Task) string) ([]Task, error) {
	if r.GiveBacks == nil || len(tasks) == 0 {
		return tasks, nil
	}
	refs := make([]string, 0, len(tasks))
	for _, t := range tasks {
		if t.Ref != FixMainRef {
			refs = append(refs, t.Ref)
		}
	}
	if len(refs) == 0 {
		return tasks, nil
	}
	rctx, cancel := context.WithTimeout(ctx, giveBackIO)
	got, err := r.GiveBacks.GiveBacks(rctx, repo, refs)
	cancel()
	if err != nil {
		return tasks, err
	}
	if len(got) == 0 {
		return tasks, nil
	}
	var prs map[string]bool
	if snap != nil {
		prs = r.handedInTo(repo, snap)
	}
	now := r.now()
	var out []Task
	for i, t := range tasks {
		list := got[t.Ref]
		if len(list) == 0 {
			continue
		}
		if prs[t.Ref] {
			r.endGiveBacks(ctx, repo, t.Ref, now)
			continue
		}
		list = withoutHandedIn(list, closedAfter(snap, t.Ref))
		n, last := givenBackRun(list, markOf(t))
		if n < GiveBacksMost {
			continue
		}
		if out == nil {
			out = slices.Clone(tasks)
		}
		out[i].givenBack, out[i].givenBackAt = n, last
	}
	if out == nil {
		return tasks, nil
	}
	return out, nil
}

// closedAfter is when the pull requests of snap that closed or merged say
// they closed task (an issue "#N"), from the read the decision uses: none
// when snap is nil.
func closedAfter(snap *snapshot, task string) []time.Time {
	if snap == nil || !strings.HasPrefix(task, "#") {
		return nil
	}
	n, err := strconv.Atoi(task[1:])
	if err != nil {
		return nil
	}
	var out []time.Time
	for _, m := range snap.merged {
		if !m.at.IsZero() && (slices.Contains(m.closes, n) || slices.Contains(m.partOf, n)) {
			out = append(out, m.at)
		}
	}
	for _, f := range snap.inFlight {
		if f.fork || f.PR == 0 || !(slices.Contains(f.closes, n) || slices.Contains(f.partOf, n)) {
			continue
		}
		if at, ok := snap.endedPulls[f.PR]; ok {
			out = append(out, at)
		}
	}
	return out
}

// withoutHandedIn is list without the give-backs made within releaseGrace
// before any of closed (a pull request for the task closed then: the work
// was handed in, the claim given back as part of it).
func withoutHandedIn(list []GiveBack, closed []time.Time) []GiveBack {
	if len(closed) == 0 {
		return list
	}
	return slices.DeleteFunc(slices.Clone(list), func(g GiveBack) bool {
		for _, c := range closed {
			if !c.Before(g.At) && c.Sub(g.At) <= releaseGrace {
				return true
			}
		}
		return false
	})
}

// endGiveBacks starts task's count over (its give-backs at or before upTo
// are forgotten). A failure is logged; the next decision tries again.
func (r *Router) endGiveBacks(ctx context.Context, repo, task string, upTo time.Time) {
	wctx, cancel := context.WithTimeout(ctx, giveBackIO)
	defer cancel()
	if err := r.GiveBacks.EndGiveBacks(wctx, repo, task, upTo); err != nil {
		r.logger().Warn("route: couldn't start a task's claims given back over", "repo", repo, "task", task, "err", err)
	}
}

// givenBackClaim answers claim_task for task when it is set aside for its
// claims given back (ok true): nothing is granted. snap is the decision's
// read of the open pull requests. When the give-backs can't be read,
// nothing is granted either (fail closed).
func (r *Router) givenBackClaim(ctx context.Context, repo, task string, paths []string, snap *snapshot) (Result, bool) {
	if r.GiveBacks == nil || task == FixMainRef {
		return Result{}, false
	}
	markOf := taskMark
	t, ok := r.cachedFull(repo, task)
	if !ok {
		// Not in the cached list: its mark can't be told, so every
		// give-back counts (the strict answer).
		t = Task{Ref: task, Paths: paths}
		markOf = func(Task) string { return "" }
	}
	marked, err := r.markAsideBy(ctx, repo, snap, []Task{t}, markOf)
	if err != nil {
		r.logger().Warn("route: couldn't read the claims given back; nothing is granted", "repo", repo, "task", task, "err", err)
		return holdsUnread(), true
	}
	if marked[0].givenBack == 0 {
		return Result{}, false
	}
	s, _ := taskHoldSkip(marked[0])
	held := Task{Ref: task, Paths: paths}
	why := "builders gave it back twice in a row with no pull request"
	if marked[0].stopped {
		why = fmt.Sprintf("its runs stopped %d times in a row with nothing new pushed", interrupted.Most)
	}
	return Result{Status: Wait, Why: NoFreeTask, Task: &held, Skipped: []Skip{s},
		Reason: "Task " + task + " is set aside: " + why + ". A person hands it out again on the repository's Today page, or closes it. Take another task with next_task, or stop here."}, true
}

// GivenBack says whether task is set aside in repo now because its claims
// were given back GiveBacksMost times in a row with no pull request, from
// the saved give-backs and the task's text in the cached task list (not in
// it: every give-back counts). An error when they can't be read.
func (r *Router) GivenBack(ctx context.Context, repo, task string) (bool, error) {
	if r.GiveBacks == nil || task == FixMainRef {
		return false, nil
	}
	markOf := taskMark
	t, ok := r.cachedFull(repo, task)
	if !ok {
		t, markOf = Task{Ref: task}, func(Task) string { return "" }
	}
	marked, err := r.markAsideBy(ctx, repo, nil, []Task{t}, markOf)
	if err != nil {
		return false, err
	}
	return marked[0].givenBack != 0, nil
}

// HandOutAgain starts task's claims given back over in repo: a person
// pressed Hand it out again on Today, so the next next_task may hand it
// out. The caller checks who may.
func (r *Router) HandOutAgain(ctx context.Context, repo, task string) error {
	if r.GiveBacks == nil {
		return errors.New("route: this server keeps no claims given back")
	}
	now := r.now()
	wctx, cancel := context.WithTimeout(ctx, giveBackIO)
	defer cancel()
	if err := r.GiveBacks.EndGiveBacks(wctx, repo, task, now); err != nil {
		return err
	}
	// Its runs' stops start over too (interrupted.go).
	if st := r.interruptedStore(); st != nil {
		return st.EndInterrupted(wctx, repo, task, now)
	}
	return nil
}

// Fast ends (#6509). A worker whose agent ends within two minutes of its
// start with its claim held gives the claim back saying so (release with
// ended_fast). That says the agent is broken, not that the task is: the
// give-back isn't counted toward setting the task aside (NoteGiveBack).
//
// Why it was given back (#6491): release_claim's one line, saved with the
// give-back (GiveBack.Why) and shown where the task is set aside, as the
// agent's own words: outside text, never acted on and never part of the
// count.
//
// Both live only between the web handler's call (NoteFastEnd,
// NoteGiveBackWhy) and the give-back that follows it in the same request,
// so they are kept in memory (the same copy answers both) and a restart
// loses nothing.

// releaseNoteFor is how long a note waits for its give-back; a note nobody
// used by then is dropped.
const releaseNoteFor = time.Minute

// releaseNotesMost bounds the notes kept at once; when full, expired ones
// go first, then the oldest.
const releaseNotesMost = 1000

type releaseNoteKey struct {
	r          *Router
	repo, task string
}

// releaseNote is what the web handler said about the next claim on a task
// given back.
type releaseNote struct {
	at   time.Time
	fast bool // its agent ended at once: not counted
	// interrupted: its run stopped and the stop is saved
	// (NoteInterrupted): not counted
	interrupted bool
	why         string // the agent's one line, "" for none
}

var releaseNotes = struct {
	mu sync.Mutex
	at map[releaseNoteKey]releaseNote
}{at: map[releaseNoteKey]releaseNote{}}

// NoteFastEnd marks that the next claim on task in repo given back at
// about now is from a run whose agent ended at once (NoteGiveBack skips
// it).
func (r *Router) NoteFastEnd(repo, task string) {
	r.noteRelease(repo, task, func(n *releaseNote) { n.fast = true })
}

// NoteGiveBackWhy notes why, the one line the agent sent with
// release_claim, for the next claim on task in repo given back at about
// now: NoteGiveBack saves it with the give-back. Only its first
// MaxGiveBackWhy characters are kept; an empty one notes nothing.
func (r *Router) NoteGiveBackWhy(repo, task, why string) {
	why = strings.TrimSpace(why)
	if why == "" {
		return
	}
	if rs := []rune(why); len(rs) > MaxGiveBackWhy {
		why = string(rs[:MaxGiveBackWhy])
	}
	r.noteRelease(repo, task, func(n *releaseNote) { n.why = why })
}

// noteRelease changes task's note in repo with set, dated now.
func (r *Router) noteRelease(repo, task string, set func(*releaseNote)) {
	if task == "" {
		return
	}
	now := r.now() // only to drop a note nobody used; no rule reads it
	k := releaseNoteKey{r, strings.ToLower(repo), task}
	releaseNotes.mu.Lock()
	defer releaseNotes.mu.Unlock()
	if _, ok := releaseNotes.at[k]; !ok && len(releaseNotes.at) >= releaseNotesMost {
		var oldest releaseNoteKey
		var oldestAt time.Time
		for k, n := range releaseNotes.at {
			if now.Sub(n.at) > releaseNoteFor {
				delete(releaseNotes.at, k)
			} else if oldestAt.IsZero() || n.at.Before(oldestAt) {
				oldest, oldestAt = k, n.at
			}
		}
		if len(releaseNotes.at) >= releaseNotesMost {
			delete(releaseNotes.at, oldest)
		}
	}
	n := releaseNotes.at[k]
	set(&n)
	n.at = now
	releaseNotes.at[k] = n
}

// takeReleaseNote is task's fresh note, if any, and removes it.
func (r *Router) takeReleaseNote(repo, task string) releaseNote {
	k := releaseNoteKey{r, strings.ToLower(repo), task}
	releaseNotes.mu.Lock()
	defer releaseNotes.mu.Unlock()
	n, ok := releaseNotes.at[k]
	delete(releaseNotes.at, k)
	if !ok || r.now().Sub(n.at) > releaseNoteFor {
		return releaseNote{}
	}
	return n
}

// MaxGiveBackWhy is the longest why a give-back keeps (release_claim's
// why: route.MaxCloseWhy).
const MaxGiveBackWhy = MaxCloseWhy

// NoReasonGiven is what a give-back saved without a why says where it is
// shown.
const NoReasonGiven = "no reason given"

// MaxGiveBackWhys is how many whys GiveBackWhys gives per task: the
// give-backs that set it aside.
const MaxGiveBackWhys = GiveBacksMost

// GiveBackWhys reads, for each of tasks (refs) set aside in repo for its
// claims given back, the whys of the newest give-backs that set it aside
// (at most MaxGiveBackWhys, newest first; NoReasonGiven for one saved
// without a why), from the saved give-backs and the tasks' marks in the
// cached task list: no call to the git host. A task not set aside for its
// give-backs isn't in the answer. The whys are the agents' own words:
// outside text, to show, never to act on. An error when they can't be
// read.
func (r *Router) GiveBackWhys(ctx context.Context, repo string, tasks []string) (map[string][]string, error) {
	out := map[string][]string{}
	if r.GiveBacks == nil || len(tasks) == 0 {
		return out, nil
	}
	refs := slices.DeleteFunc(slices.Clone(tasks), func(t string) bool { return t == "" || t == FixMainRef })
	if len(refs) == 0 {
		return out, nil
	}
	rctx, cancel := context.WithTimeout(ctx, giveBackIO)
	got, err := r.GiveBacks.GiveBacks(rctx, repo, refs)
	cancel()
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		list := got[ref]
		mark := ""
		if t, ok := r.cachedFull(repo, ref); ok {
			mark = taskMark(t)
		}
		n, _ := givenBackRun(list, mark)
		if n < GiveBacksMost {
			continue
		}
		whys := make([]string, 0, MaxGiveBackWhys)
		for _, g := range list[:min(n, MaxGiveBackWhys)] {
			whys = append(whys, cmp.Or(strings.TrimSpace(g.Why), NoReasonGiven))
		}
		out[ref] = whys
	}
	return out, nil
}
