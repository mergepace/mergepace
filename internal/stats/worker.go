package stats

// The background worker that keeps the stats rows up to date. Design:
// docs/design/stats/README.md ("Computed in the background", "Restart
// safety"). It reads events and writes rows through the small interfaces
// below, so this package knows neither the database nor the code host.

import (
	"context"
	"hash/fnv"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/integration"
)

// Worker timing (design, "Computed in the background").
const (
	// ActiveEvery is how often a repository with events in the last 24
	// hours, or open agent pull requests, is refreshed.
	ActiveEvery = 15 * time.Minute
	// QuietEvery is how often any other known repository is refreshed.
	QuietEvery = 24 * time.Hour
	// KickGap is the least time between two refreshes of one repository
	// when a merge or a close asks for one.
	KickGap = 5 * time.Minute
	// MaxAtOnce is the most repositories refreshed at once per server.
	MaxAtOnce = 4
	// Recent is how far back a refresh reads every event; days older than
	// this aren't rewritten.
	Recent = 48 * time.Hour
	// ActiveWindow is how recent an event makes a repository active.
	ActiveWindow = 24 * time.Hour
	// HookEvery is how often the worker runs Worker.Hook (#48's stored
	// 7-day reports share this timer; they read only what a visit or merge asked for, #3504).
	HookEvery = 5 * time.Minute
	// DeleteEvery is how often old rows are deleted.
	DeleteEvery = 24 * time.Hour
	// knownEvery is how often the list of known repositories is read.
	knownEvery = time.Hour
	// activeEvery is how often the list of active repositories is read:
	// the worker looks for work every minute, and the list is reused in
	// between, so database reads don't grow with the ticks.
	activeEvery = 5 * time.Minute
	// KeepRows is how far back known repositories are looked for (the
	// stats rows' keep time).
	KeepRows = 90 * 24 * time.Hour
)

// Limits on what the worker remembers and trusts.
const (
	// MaxOpenList is the length of the router's open pull request list at
	// which it may have been cut off (10 pages of 100): reconciliation is
	// skipped for a list this long.
	MaxOpenList = 1000
	// keepSeenRepos and keepSeenTasks bound the remembered task_seen set.
	keepSeenRepos = 1000
	keepSeenTasks = 2000
	// keepRepos bounds the kicked set and the failure counts: a flood of
	// names can't grow them.
	keepRepos = 10000
	// maxFails is the failure count past which the wait stops growing
	// (KickGap doubled this many times is far past any slot length).
	maxFails = 16
)

// OutcomeUnknownEnd is the outcome of a pull request that vanished from the
// open list with no pr_merged or pr_closed event (a missed webhook).
const OutcomeUnknownEnd = "unknown_end"

// Rows is everything one refresh of a repository computed, to save in one
// go. Days, files and blockers are only those of today and yesterday.
type Rows struct {
	Repo string
	Now  time.Time
	Days []Day
	// Agents are the per agent rows (stats_daily with agent set) and
	// HostReviews the code host reviews per account; both are kept apart
	// from Days, whose rows are the whole repository's (agent '').
	Agents      []AgentDay
	HostReviews []HostReviewDay
	Pulls       []Pull
	Tasks       []TaskRound
	Files       []FileDay
	Blockers    []BlockerDay
	Breaks      []Break
	// Runs are the stats_runs rows of the runs that started today or
	// yesterday, and AgentRuns the per agent runs columns of those days
	// (the whole repository's are in Days).
	Runs      []Run
	AgentRuns []AgentRunDay
	// Incomplete are the days (00:00 UTC) whose rows may be missing events:
	// events were dropped unsaved, deliveries failed, or a pull request
	// ended unseen. They are days in Days.
	Incomplete []time.Time
}

// OpenPull is an open pull request the router has cached.
type OpenPull struct {
	Number int
	Agent  bool // opened by an account the repository lists as an agent
	Opened time.Time
	Files  []string
}

// WorkerStore is what the worker needs from the database.
type WorkerStore interface {
	// EventRepos lists the repositories with events since since.
	EventRepos(ctx context.Context, since time.Time) ([]string, error)
	// Events reads repo's events since since, plus all events of the pull
	// requests and tasks given.
	Events(ctx context.Context, repo string, since time.Time, prs []int, tasks []string) ([]Event, error)
	// Save writes rows in one transaction, as upserts.
	Save(ctx context.Context, rows Rows) error
	// TryLock takes repo's refresh lock without waiting; ok is false when
	// another refresh (here or in another server copy) holds it.
	TryLock(ctx context.Context, repo string) (release func(), ok bool)
	// DeleteOld deletes the rows past their keep time.
	DeleteOld(ctx context.Context, now time.Time) error
}

// MarkStore is what a WorkerStore may also offer: what an earlier refresh
// saved, so a mark or a noticed time survives the next refresh and a
// restart. Without it, a refresh starts from what it can see now.
type MarkStore interface {
	// Marks lists repo's saved days (00:00 UTC) from since on that are
	// marked may-be-incomplete, and when each pull request saved as
	// unknown_end was noticed.
	Marks(ctx context.Context, repo string, since time.Time) (days []time.Time, noticed map[int]time.Time, err error)
}

// MainStore is what a WorkerStore may also offer: the events that say when
// the tests on main failed and passed again. Without it, a merge that broke
// main before Recent counts as failing until the next green it can see.
type MainStore interface {
	// MainEvents gives repo's events of events.MainEventKinds between from
	// and to, and the last red and green before from, oldest first.
	MainEvents(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error)
}

// StopStore is what a WorkerStore may also offer: the events that tell when
// nothing could merge (a pause, or the stop after a bad merge), so time to
// merge leaves those hours out (#5623). Without it, or when it can't read
// them, nothing is left out.
type StopStore interface {
	// PauseEvents gives repo's stop events between from and to, with the
	// last of each kind before from, oldest first.
	PauseEvents(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error)
}

// LevelStopStore is what a WorkerStore may also offer: the periods the
// repository's project or organization was paused, which also stop its
// merges, so time to merge leaves those hours out like the pace and All
// repositories do (#5727). Without it, or when it can't read them, nothing
// is left out for that source.
type LevelStopStore interface {
	// LevelPausePeriods gives the periods repo's project or organization was
	// paused between from and to.
	LevelPausePeriods(ctx context.Context, repo string, from, to time.Time) ([]events.StopPeriod, error)
}

// stopsFor reads the periods nothing could merge in repo (its own pauses
// and holds, and its project's or organization's pauses), from the oldest
// event of evs (a pull request opened before the window is among them) to
// now.
func (w *Worker) stopsFor(ctx context.Context, repo string, evs []Event, now time.Time) []events.StopPeriod {
	if len(evs) == 0 {
		return nil
	}
	from := evs[0].At
	for _, e := range evs {
		if e.At.Before(from) {
			from = e.At
		}
	}
	var out []events.StopPeriod
	if ss, ok := w.Store.(StopStore); ok {
		if list, err := ss.PauseEvents(ctx, repo, from, now); err != nil {
			w.warn("stats: couldn't read when merging was stopped; time to merge counts those hours for now", "repo", repo, "err", err)
		} else {
			out = events.StopPeriods(list, now)
		}
	}
	if ls, ok := w.Store.(LevelStopStore); ok {
		if lps, err := ls.LevelPausePeriods(ctx, repo, from, now); err != nil {
			w.warn("stats: couldn't read when the project or organization was paused; time to merge counts those hours for now", "repo", repo, "err", err)
		} else if len(lps) > 0 {
			// A level's pause that overlaps the repository's own counts once.
			out = events.JoinPeriods(append(out, lps...))
		}
	}
	return out
}

// Worker refreshes the stats rows. Set the fields before Run; Store is
// required, the others are optional.
type Worker struct {
	Store WorkerStore
	// OpenPulls reads the router's cached open pull requests (no code host
	// read); ok is false when none are cached.
	OpenPulls func(repo string) (pulls []OpenPull, ok bool)
	// OpenRepos lists repositories the router has cached open pull requests
	// for.
	OpenRepos func() []string
	// OpenAt is when the router's open pull request list for repo was read
	// (ok false: none cached). Reconciliation needs it.
	OpenAt func(repo string) (at time.Time, ok bool)
	// ReadyRepos lists repositories the router has a cached ready-task
	// list for; Ready reads that list's task references and when it was
	// read, without asking a task source.
	ReadyRepos func() []string
	Ready      func(repo string) (refs []string, at time.Time, ok bool)
	// Starts reads repo's stored launcher starts made since since, as
	// plain StartInfo (the caller maps its launcher's starts). Without it,
	// every run is a visit and none is silent.
	Starts func(ctx context.Context, repo string, since time.Time) ([]StartInfo, error)
	// Usage, when set, also rolls up the repository's usage on each
	// refresh (usage_rollup.go), under the same lock. A failure there is
	// reported like any refresh failure; the stats rows are already saved.
	Usage UsageStore
	// Checks says, for repo's cached ready tasks, whether each passed the
	// task check ("passed", "failed" or "unknown"; the router's
	// CachedTaskChecks). It reads nothing. Without it, or for a task it
	// doesn't list, task_seen says "unknown".
	Checks func(repo string) (map[string]string, bool)
	// Record writes an event to the events log (task_seen).
	Record func(events.Event)
	// LostDays lists the days (00:00 UTC) of repo that lost events: the
	// events log dropped them unsaved, or the Setup checker saw webhook
	// deliveries fail.
	LostDays func(repo string) []time.Time
	// HistorySince is the earliest time an event can be repo's own: when
	// the repository was created (known false while that isn't kept yet).
	// Events from before it are an older repository's with the same name
	// and are left out of every number (#481). Without it, or while the
	// time isn't known, nothing is dropped.
	HistorySince func(repo string) (since time.Time, known bool)
	// Hook runs every HookEvery on the worker's timer (it must return
	// soon or run its work itself in the background; one runs at a time).
	Hook func()
	Now  func() time.Time
	// Tick is how often the worker looks for work; 0 means a minute.
	Tick time.Duration
	// Requests is MERGEPACE_BACKGROUND=requests (duework.Requests): Run
	// starts no ticker and does nothing until ctx ends, and the work is
	// given as jobs (RepoJob, UpkeepJob) that the due-work scheduler runs
	// (#4895). This package can't import internal/duework (it imports the
	// store, which imports this package), so the jobs are given as plain
	// functions with duework.Job's own signatures. Off, Run is unchanged.
	Requests bool
	// OnKick, when set, is told of each Kick (the lower-case repository),
	// so the server can bring that repository's job forward
	// (duework.Scheduler.Wake) in Requests mode.
	OnKick func(repo string)
	// AutoApply turns on applying auto suggestions on each refresh
	// (applyAuto; the server sets it to AutoApplies, tests turn it on).
	// It needs Auto and Applier; without them nothing is applied.
	AutoApply bool
	Auto      AutoStore
	Applier   Applier
	// Log is told about failures; may be nil.
	Log func(msg string, args ...any)

	mu       sync.Mutex
	running  map[string]bool            // lower-case repo → refreshing now
	last     map[string]time.Time       // lower-case repo → when its last refresh began
	slot     map[string]slotKey         // lower-case repo → the schedule slot last refreshed
	kicked   map[string]bool            // lower-case repo → a merge or close asked
	fails    map[string]int             // lower-case repo → refreshes failed in a row
	seen     map[string]map[string]bool // lower-case repo → tasks task_seen was recorded for
	seenAt   map[string]time.Time       // lower-case repo → the ready list read already looked at
	cleaned  map[string]time.Time       // lower-case repo → the creation time its older rows were deleted for
	repaired map[string]bool            // lower-case repo → its days' main numbers were corrected (repairMain)
	known    []string
	knownAt  time.Time
	active   []string // EventRepos since ActiveWindow, read at activeAt
	activeAt time.Time
	hookAt   time.Time
	hookBusy bool
	deleteAt time.Time
	wake     chan struct{}
	wg       sync.WaitGroup
}

func (w *Worker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

func (w *Worker) warn(msg string, args ...any) {
	if w.Log != nil {
		w.Log(msg, args...)
	}
}

// Offset is how far into its period repo's refresh falls: a hash of its
// name, so repositories don't all run at once.
func Offset(repo string, period time.Duration) time.Duration {
	h := fnv.New64a()
	h.Write([]byte(strings.ToLower(strings.TrimSpace(repo))))
	return time.Duration(h.Sum64() % uint64(period/time.Second) * uint64(time.Second))
}

// slotOf numbers the periods of length period, shifted by repo's offset.
func slotOf(repo string, period time.Duration, now time.Time) int64 {
	return int64(now.Add(-Offset(repo, period)).Sub(time.Unix(0, 0)) / period)
}

// Kick asks for a refresh of repo soon (a merge or a close). It never
// blocks; refreshes of one repository are at least KickGap apart.
func (w *Worker) Kick(repo string) {
	key := strings.ToLower(strings.TrimSpace(repo))
	if key == "" {
		return
	}
	w.mu.Lock()
	if w.kicked == nil {
		w.kicked = map[string]bool{}
	}
	if len(w.kicked) < keepRepos { // bounded: a flood of names can't grow it
		w.kicked[key] = true
	}
	ch := w.wake
	w.mu.Unlock()
	if w.OnKick != nil {
		w.OnKick(key)
	}
	if ch != nil {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
}

// Run works until ctx ends, then waits for the refreshes under way.
func (w *Worker) Run(ctx context.Context) {
	ctx = integration.WithPriority(integration.WithCaller(ctx, "stats"), integration.Background)
	if w.Requests {
		<-ctx.Done() // no ticker: the scheduler runs RepoJob and UpkeepJob
		return
	}
	tick := w.Tick
	if tick <= 0 {
		tick = time.Minute
	}
	w.mu.Lock()
	w.wake = make(chan struct{}, 1)
	wake := w.wake
	w.mu.Unlock()
	t := time.NewTicker(tick)
	defer t.Stop()
	defer w.Wait()
	for {
		w.Step(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-wake:
		}
	}
}

// Wait waits for the refreshes under way to finish.
func (w *Worker) Wait() { w.wg.Wait() }

// Step looks for work once and starts what is due, without waiting for it.
func (w *Worker) Step(ctx context.Context) {
	if w.Store == nil || ctx.Err() != nil {
		return
	}
	now := w.now()
	w.runHook(now)
	w.recordSeen()
	w.deleteOld(ctx, now)

	active := w.activeSet(ctx, now) // lower-case → name

	w.mu.Lock()
	stale := w.knownAt.IsZero() || now.Sub(w.knownAt) >= knownEvery || w.knownAt.After(now)
	w.mu.Unlock()
	if stale { // the database read doesn't hold the lock
		known, err := w.Store.EventRepos(ctx, now.Add(-KeepRows))
		w.mu.Lock()
		if err != nil {
			w.warn("stats: couldn't list known repositories; will try again", "err", err)
		} else {
			w.known, w.knownAt = known, now
		}
		w.mu.Unlock()
	}

	w.mu.Lock()
	due := w.dueLocked(now, active)
	w.mu.Unlock()
	for _, d := range due {
		if !w.start(ctx, d, now) {
			break // all MaxAtOnce busy: the rest wait for the next tick
		}
	}
}

// activeRepos lists the repositories with events in the last ActiveWindow,
// read from the database at most every activeEvery (and again when the
// clock goes back). When a read fails, the last list read is used and the
// next tick reads again.
func (w *Worker) activeRepos(ctx context.Context, now time.Time) []string {
	w.mu.Lock()
	fresh := !w.activeAt.IsZero() && now.Sub(w.activeAt) < activeEvery && !w.activeAt.After(now)
	list := w.active
	w.mu.Unlock()
	if fresh {
		return list
	}
	repos, err := w.Store.EventRepos(ctx, now.Add(-ActiveWindow)) // not under the lock
	if err != nil {
		w.warn("stats: couldn't list active repositories; will try again", "err", err)
		return list
	}
	w.mu.Lock()
	w.active, w.activeAt = repos, now
	w.mu.Unlock()
	return repos
}

type dueRepo struct {
	name string
	slot slotKey
	kick bool
}

// slotKey is a period and which of its slots (shifted by the repository's
// offset) a refresh answered.
type slotKey struct {
	period time.Duration
	n      int64
}

// dueLocked lists repositories to refresh now, in name order. A repository
// is due when it has moved into a slot it hasn't been refreshed for, or a
// merge or close asked (kicked); never within its gap (KickGap, or longer
// after failures: gapLocked) of its last refresh.
// A server that has just started doesn't refresh every active repository
// at once: it takes the slot it finds as done, and the next slot (up to 15
// minutes on, at the repository's offset) is the first refresh. Quiet
// repositories are refreshed when first seen, as they have no other
// trigger for a day. Callers hold mu.
func (w *Worker) dueLocked(now time.Time, active map[string]string) []dueRepo {
	if w.last == nil {
		w.last, w.slot, w.running = map[string]time.Time{}, map[string]slotKey{}, map[string]bool{}
	}
	names := map[string]string{}
	for _, r := range w.known {
		names[strings.ToLower(r)] = r
	}
	for k, r := range active {
		names[k] = r
	}
	for k := range w.kicked {
		if _, ok := names[k]; !ok {
			names[k] = k
		}
	}
	keys := make([]string, 0, len(names))
	for k := range names {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var due []dueRepo
	for _, k := range keys {
		if w.running[k] {
			continue
		}
		period := QuietEvery
		if _, ok := active[k]; ok {
			period = ActiveEvery
		}
		last, had := w.last[k]
		gap := had && !last.After(now) && now.Sub(last) < w.gapLocked(k, period)
		cur := slotKey{period, slotOf(k, period, now)}
		prev, seen := w.slot[k]
		switch {
		case gap:
			continue // wait out the gap; a kick stays
		case w.kicked[k]:
			due = append(due, dueRepo{names[k], cur, true})
		case !seen && period == ActiveEvery:
			w.slot[k] = cur // just started: its next slot is the first
		case !seen || prev != cur:
			due = append(due, dueRepo{names[k], cur, false})
		}
	}
	return due
}

// gapLocked is the least time between two refreshes of the repository
// key, refreshed every period: KickGap, doubled for each refresh in a row
// that failed after the first, up to period. A repository that fails
// again and again is tried less often, not every KickGap forever.
// Callers hold mu.
func (w *Worker) gapLocked(key string, period time.Duration) time.Duration {
	n := min(w.fails[key], maxFails)
	if n <= 1 {
		return KickGap
	}
	return min(KickGap<<(n-1), max(period, KickGap))
}

// start begins refreshing d in the background, unless MaxAtOnce are
// already running; it says whether it began. A refresh that doesn't save
// (another copy holds the lock, or a read or the save fails) is tried again
// as a kick is: once the gap has passed since it began (KickGap, growing
// after failures, see gapLocked), so retries keep each repository's own
// spread and stay within MaxAtOnce. A saved refresh resets the failures.
func (w *Worker) start(ctx context.Context, d dueRepo, now time.Time) bool {
	key := strings.ToLower(d.name)
	w.mu.Lock()
	if len(w.running) >= MaxAtOnce {
		w.mu.Unlock()
		return false
	}
	w.running[key] = true
	w.last[key] = now
	delete(w.kicked, key)
	w.slot[key] = d.slot
	w.mu.Unlock()
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		saved, err := w.refresh(ctx, d.name, now)
		if err != nil {
			w.warn("stats: couldn't refresh a repository; will try again in a few minutes", "repo", d.name, "err", err)
		}
		w.mu.Lock()
		delete(w.running, key)
		switch {
		case saved:
			delete(w.fails, key)
		case err != nil && ctx.Err() == nil:
			if w.fails == nil {
				w.fails = map[string]int{}
			}
			if n, ok := w.fails[key]; ok || len(w.fails) < keepRepos {
				w.fails[key] = min(n+1, maxFails)
			}
		}
		if !saved && ctx.Err() == nil {
			if w.kicked == nil {
				w.kicked = map[string]bool{}
			}
			if len(w.kicked) < keepRepos {
				w.kicked[key] = true
			}
		}
		w.mu.Unlock()
	}()
	return true
}

func (w *Worker) runHook(now time.Time) {
	if w.Hook == nil {
		return
	}
	w.mu.Lock()
	if w.hookBusy || now.Sub(w.hookAt) < HookEvery && !w.hookAt.After(now) {
		w.mu.Unlock()
		return
	}
	w.hookBusy, w.hookAt = true, now
	w.mu.Unlock()
	w.wg.Add(1)
	go func() {
		defer w.wg.Done()
		defer func() {
			w.mu.Lock()
			w.hookBusy = false
			w.mu.Unlock()
		}()
		w.Hook()
	}()
}

func (w *Worker) deleteOld(ctx context.Context, now time.Time) {
	w.mu.Lock()
	if !w.deleteAt.IsZero() && now.Sub(w.deleteAt) < DeleteEvery && !w.deleteAt.After(now) {
		w.mu.Unlock()
		return
	}
	w.deleteAt = now
	w.mu.Unlock()
	if err := w.Store.DeleteOld(ctx, now); err != nil {
		w.warn("stats: couldn't delete old rows; will try again tomorrow", "err", err)
	}
}

// recordSeen records task_seen once for each task in the router's cached
// ready lists that wasn't seen before, with the time of the read that
// listed it. It reads no task source. The remembered set is bounded and
// starts empty after a restart (at most one extra event per task; the
// timeline ignores repeats). A task that leaves the list is forgotten, so
// the set holds only what is listed now.
func (w *Worker) recordSeen() {
	if w.ReadyRepos == nil || w.Ready == nil || w.Record == nil {
		return
	}
	for _, repo := range w.ReadyRepos() {
		refs, at, ok := w.Ready(repo)
		if !ok {
			continue
		}
		key := strings.ToLower(repo)
		w.mu.Lock()
		if w.seen == nil {
			w.seen, w.seenAt = map[string]map[string]bool{}, map[string]time.Time{}
		}
		if prev, had := w.seenAt[key]; had && prev.Equal(at) {
			w.mu.Unlock()
			continue // the same read as last tick
		}
		old, had := w.seen[key]
		if !had && len(w.seen) >= keepSeenRepos {
			w.mu.Unlock()
			continue
		}
		cur := map[string]bool{}
		var fresh []string
		for _, ref := range refs {
			if ref == "" || cur[ref] {
				continue
			}
			if len(cur) >= keepSeenTasks {
				break
			}
			cur[ref] = true
			if !old[ref] {
				fresh = append(fresh, ref)
			}
		}
		w.seen[key], w.seenAt[key] = cur, at
		w.mu.Unlock()
		var checks map[string]string
		if w.Checks != nil && len(fresh) > 0 {
			checks, _ = w.Checks(repo)
		}
		for _, ref := range fresh {
			w.Record(events.Event{At: at, Repo: repo, Kind: events.TaskSeen, Task: ref, Detail: seenCheck(checks[ref])})
		}
	}
}

// seenCheck is task_seen's Detail for a check result: only the three known
// words, so nothing from the task is ever saved; anything else is "unknown".
func seenCheck(result string) string {
	switch result {
	case "passed", "failed":
		return result
	}
	return "unknown"
}

// FirstSeenCheck is what task was found to be when it was first listed: the
// Detail of its first task_seen in evs (in time order). A later task_seen
// (a restart records one more) never changes it. "" when there is none.
func FirstSeenCheck(evs []events.Event, task string) string {
	for _, e := range evs {
		if e.Kind == events.TaskSeen && e.Task == task {
			return seenCheck(e.Detail)
		}
	}
	return ""
}
