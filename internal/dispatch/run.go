package dispatch

// The runner turns Decide's answer into starts, safely: one run per
// repository at a time (a lock in the database), each start recorded
// before its request is sent, a timeout never retried, and a launcher that
// answered 429 left alone until it may start again. Design:
// docs/design/launch/README.md ("When Mergepace starts an agent", "No
// duplicates", "Budget and limits").

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
)

// Limits of the runner.
const (
	// DefaultBudget is a repository's daily start budget while neither it
	// nor the server sets one ("Starts a day", pace.daily_starts).
	DefaultBudget = 24
	// BudgetWindow is the "today" of the daily budget: the last 24 hours,
	// rolling, so there's no time zone to choose and no burst at midnight.
	BudgetWindow = 24 * time.Hour
	// StartTimeout is how long a launcher has to answer a start. A start
	// with no answer by then stays pending and is never sent again.
	StartTimeout = 15 * time.Second
	// NearLimit is how close to its hourly limit a launcher may come: it
	// isn't used once its starts in the last hour are within NearLimit of
	// the kind's HourlyLimit.
	NearLimit = 2
	// LimitWindow is how long a 429 answer keeps a launcher from starting,
	// at most (shorter when the launcher said when to try again).
	LimitWindow = time.Hour
	// failStreakGap is the longest pause between two failed answers of a
	// launcher that still counts as one run of failures (FailWait).
	failStreakGap = 2 * LimitWindow
	// KickDelay is how long Kick waits before it runs a repository, so a
	// burst of kicks becomes one run. It is under the design's 2 seconds.
	KickDelay = time.Second
	// MaxRuns is how many repositories Loop runs at once.
	MaxRuns = 4
	// BackstopLive is how often the backstop runs a busy repository while
	// its webhook deliveries arrive (a delivery seen within WebhookSilence):
	// events run it, the backstop only catches a missed one.
	BackstopLive = 10 * time.Minute
	// BackstopFallback is how often the backstop runs a busy repository
	// when no delivery has come for WebhookSilence (webhooks off or
	// broken): the fail-safe pace.
	BackstopFallback = time.Minute
	// WebhookSilence is how long without a delivery before the backstop
	// goes back to BackstopFallback.
	WebhookSilence = 15 * time.Minute
	// BusyFor is how long after an event (a kick or a delivery) a
	// repository counts as busy.
	BusyFor = 10 * time.Minute
	// StopAfter is how long a repository with no event, agent call or
	// visit may be quiet before its backstop stops. The next kick (a
	// delivery, an agent's call, a launcher change) or visit (Visited) runs
	// it once and starts the backstop again.
	StopAfter = 7 * 24 * time.Hour
	// maxPaced caps the repositories whose pace is remembered; one over
	// the cap has no pace kept and runs on the fail-safe pace.
	maxPaced = 10000
	// saveTimeout bounds saving a start's outcome, which is done even when
	// the run's context has ended.
	saveTimeout = 5 * time.Second
	// maxRetryMemory caps the 429 answers remembered for their RetryAfter.
	maxRetryMemory = 10000
	// RunTimeout bounds a whole run, so a hung call (the repository's
	// facts, the database) can't keep one of the MaxRuns slots and the
	// repository's lock.
	RunTimeout = 2 * time.Minute
	// maxHeldMemory caps the repositories whose held reasons are
	// remembered (to log a reason at Info only when it is new).
	maxHeldMemory = 10000
	// heldStale: Held returns nothing when this copy's last run of the
	// repository is older than this (a few runs, one a minute each): runs
	// that keep losing the repository's lock to another copy would
	// otherwise show reasons that are minutes old.
	heldStale = 3 * time.Minute
)

// RepoLock is a repository's dispatcher lock, from Store.TryLockRepo.
type RepoLock interface {
	// Held reports whether the lock is still held. A run asks before each
	// start it records, and stops once the lock is gone (its database
	// connection broke, so another run may hold it now).
	Held() bool
	// Unlock lets go of the lock; calling it again does nothing.
	Unlock()
}

// Store is what the runner reads and writes in the database. *store.DB
// has these methods, with TryRepoLock as TryLockRepo.
type Store interface {
	// TryLockRepo takes repo's dispatcher lock without waiting; ok is false
	// when another run holds it.
	TryLockRepo(ctx context.Context, repo string) (lock RepoLock, ok bool, err error)
	// RepoLaunchers returns repo's launchers, secrets sealed.
	RepoLaunchers(ctx context.Context, repo string) ([]launcher.Launcher, error)
	// RecentStarts returns repo's starts made at or after since.
	RecentStarts(ctx context.Context, repo string, since time.Time) ([]launcher.Start, error)
	// HeadStarts returns repo's reviewer, merger and CI-failing starts made for any of
	// heads, whatever their age.
	HeadStarts(ctx context.Context, repo string, heads []string) ([]launcher.Start, error)
	// AddStart records a start; an ID already used gives
	// store.ErrStartIDTaken.
	AddStart(ctx context.Context, s launcher.Start) error
	// SetStartOutcome records what a start's request answered.
	SetStartOutcome(ctx context.Context, repo, startID string, result launcher.Result, runID, detail string) (bool, error)
}

// LevelStore is a Store that also knows the launchers set at an
// organization or a project (projects design, "Launchers at a level").
// With one, a run starts agents through the launchers in force for the
// repository (LaunchersInForce, in place of RepoLaunchers), and those set
// at a level share their hourly limit, their 429 and failure holds and
// their broken state with every repository using them: their starts are
// read in every repository (SharedStarts), and a run marks one broken, or
// working again after a Test start called in, for all of them
// (SetSharedBroken). The daily start budget stays each repository's own.
// *store.DB has these methods, with LaunchersInForce taking the
// repository's IDs (cmd/mergepace passes them).
type LevelStore interface {
	// LaunchersInForce returns the launchers in force for repo, secrets
	// sealed. An error stops the run (fail closed).
	LaunchersInForce(ctx context.Context, repo string) ([]launcher.Launcher, error)
	// SharedStarts returns the starts made at or after since, in any
	// repository, by the launchers with these IDs.
	SharedStarts(ctx context.Context, launcherIDs []string, since time.Time) ([]launcher.Start, error)
	// SetSharedBroken saves the broken reason ("" for working) of the
	// launcher at a level id, and reports whether it changed.
	SetSharedBroken(ctx context.Context, id, reason string) (bool, error)
}

// LauncherLocker is a LevelStore that can hold one launcher's lock, shared
// by every repository and every server copy (store.DB.WithLauncherLock): a
// start of a launcher at a level checks its hourly limit again, over every
// repository's starts, and records itself while holding it, so two
// repositories can't both start the last place. Without one, a start
// trusts the count its run read.
type LauncherLocker interface {
	// WithLauncherLock runs fn while holding launcher id's lock, waiting for
	// it until ctx ends. An error from fn is returned as it is.
	WithLauncherLock(ctx context.Context, id string, fn func(ctx context.Context) error) error
}

// SharedLimitStore is a LevelStore that also reads which launchers at a
// level had a run report the code host's API limit, in any repository
// (store.DB.SharedCodeHostLimits), so the launcher waits in every
// repository using it.
type SharedLimitStore interface {
	// SharedCodeHostLimits returns, per launcher ID, until when its runs'
	// reports of the limit, received from since on, hold it.
	SharedCodeHostLimits(ctx context.Context, launcherIDs []string, since time.Time) (map[string]time.Time, error)
}

// RetryStore saves when a launcher that answered 429 to a start may start
// again (its Retry-After), with that start, so a restart or another server
// copy waits only that long (launcher.Start.RetryAt) rather than
// LimitWindow. *store.DB has it. The runner looks for it on Store, then on
// Usage; without one the time is kept in memory only.
type RetryStore interface {
	// SetStartRetryAt saves until when repo's start startID's launcher
	// waits.
	SetStartRetryAt(ctx context.Context, repo, startID string, until time.Time) error
}

// BrokenStore is a Store that can mark a repository's own launcher broken.
// With it, a kind that says why it can't start agents (Outcome.Broken: the
// label launcher without Issues: write) has its launcher skipped until
// someone fixes it. *store.DB has it.
type BrokenStore interface {
	// SetLauncherBroken saves why repo's launcher id is skipped, and
	// reports whether it changed.
	SetLauncherBroken(ctx context.Context, repo, id, reason string) (bool, error)
}

// Kinds finds a launcher's kind by name. *launcher.Registry has it.
type Kinds interface {
	KindFor(name string) (launcher.Kind, bool)
}

// Opener opens a launcher's sealed secret. *secret.Sealer has it.
type Opener interface {
	Open(id string, sealed []byte) (string, error)
}

// contextOpener is an Opener that reads an organization's key with the
// start's context (*secret.Sealer, #983), so a start that is cancelled
// doesn't wait for it.
type contextOpener interface {
	OpenContext(ctx context.Context, id string, sealed []byte) (string, error)
}

// openSecret opens launcher id's sealed secret with o, with ctx when o
// takes one.
func openSecret(ctx context.Context, o Opener, id string, sealed []byte) (string, error) {
	if c, ok := o.(contextOpener); ok {
		return c.OpenContext(ctx, id, sealed)
	}
	return o.Open(id, sealed)
}

// Runner starts the agents Decide asks for. Set the exported fields, then
// call Run, or Loop with Kick. A Runner must not be copied after first use.
type Runner struct {
	// RepoFacts describes a repository: main, tasks, pull requests and pace.
	RepoFacts func(ctx context.Context, repo string) (RepoFacts, error)
	Store     Store
	Kinds     Kinds
	Sealer    Opener
	// NotePlan notes the agent plan of a repository with no launchers, so
	// its Setup row shows without anyone asking; nil means none. It should
	// skip a repository nothing has read lately, so an idle one causes no
	// git host read; for one read lately its reads stay within what the
	// router caches (a task list whose cache ran out is read again).
	NotePlan func(ctx context.Context, repo string)
	// NoteFixWaits tells the router, after each decision, which fixes keep a
	// place of the pace target (Decision.FixWaits; none clears it); nil
	// means no place is kept.
	NoteFixWaits func(repo string, tasks []string)
	// Hold says why a repository's starts are held, in plain words ("" when
	// they aren't), and the hold's code (HoldWatchOnly for the mode, Watch
	// only; HoldPaused or "" for a pause). The words and the code always
	// come from the same read. A held repository's run starts nothing and
	// reads none of its facts; nil means never held.
	Hold func(repo string) (why string, code HoldCode)
	// LastSeen is the newest call to Mergepace with a start's ID, if one
	// was seen; nil means only the first call-in (the start's own record)
	// is known. A run that keeps calling counts as running from its newest
	// call, not its first.
	LastSeen func(repo, startID string) (time.Time, bool)
	// CodeHostLow says until when Mergepace's own budget at the code host
	// is low for repo's installation (held true): no builder for new work
	// starts until then, while fixing, reviewing and merging go on. nil
	// means never. It must not call the code host.
	CodeHostLow func(repo string) (until time.Time, held bool)
	// OrgCap says whether repo's organization is at its monthly merge cap
	// on a shared server (#90): no builder for new work starts until the
	// month ends, while fixing, reviewing and merging go on. It is asked
	// only while a task is free; nil means no cap.
	OrgCap OrgCapFunc
	// CodeHostLimits lists repo's starts whose runs reported the code
	// host's API limit (usage end code_host_limit), by start ID, each with
	// until when its launcher waits (usage.Report.CodeHostLimitUntil). The
	// launcher of such a start starts nothing until then. since is when
	// the run's window of recent starts begins (its now less
	// BudgetWindow), so both cover the same starts. nil means none; an
	// error stops the run (fail closed).
	CodeHostLimits func(ctx context.Context, repo string, since time.Time) (map[string]time.Time, error)
	// AccountWritesHeld says until when the agents that run as the code
	// host account login start no new work (held true), because that
	// account's pull requests and comments neared the code host's
	// secondary limits on content creation. The launcher of each recent
	// start that called in as such an account starts nothing until then,
	// as for CodeHostLimits. Starts that called in with no account (through
	// the API, launcher.Start.MCPLogin "") can't be tied to one and hold
	// nothing. nil means never. It must not call the code host.
	AccountWritesHeld func(login string) (until time.Time, held bool)
	// Credits keeps the accounts held for credits (#1468;
	// Runner.creditHolds): the launchers whose runs sign in as a held
	// account start nothing but its one try. nil means none is held; an
	// error stops the run (fail closed).
	Credits CreditStore
	// ReviewersCantApprove says which of repo's launchers (by ID) start
	// reviewers whose approvals can't count there: its newest reviewer run
	// that asked for a review was refused one because it signed in
	// through the connector as an account that has claimed tasks in repo,
	// and repo has no reviewer key (#1901). A launcher whose reviewer runs
	// get their own approval key from start_info isn't named for a run that
	// had none (#2383). Such a launcher starts no reviewer (its
	// builders go on), and the hold names it. It is asked once per run,
	// with the launchers and the recent starts the run read; nil means
	// none. It must not call the code host.
	ReviewersCantApprove func(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start) map[string]CantApprove
	// AddersGone says which of repo's launchers (by ID) start nothing
	// because of the person who added them (launcher.Launcher.CreatedBy):
	// they no longer have write access to repo, or that couldn't be checked
	// now (fail closed: the next run asks again), each with its plain-words
	// reason, which the hold shows after "is" ("Builder is stopped: …"). A
	// launcher with no person recorded as its adder isn't named. It is
	// asked once per run, before TryBroken (a named launcher gets no trial
	// start either), with the launchers the run read; nil means none. It
	// may call the code host, but only when no answer is kept (#5313).
	AddersGone func(ctx context.Context, repo string, launchers []launcher.Launcher) map[string]string
	// ComputerNames names repo's computers by worker key ID ("Codex on
	// build-1"), for the hold that says they are busy (#1901). Optional:
	// without it, or for a key it doesn't know, the hold says "A
	// computer".
	ComputerNames func(ctx context.Context, repo string) map[string]string
	// TryBroken gives each of repo's broken launchers whose trial is due
	// (launcher.TrialDue) a Test start, so one whose cause went away works
	// again with no one pressing Test (#2448). It is called once per run,
	// under the repository's lock and only while starts aren't paused, with
	// the launchers and the recent starts the run read. nil means broken
	// launchers wait for a Test.
	TryBroken func(ctx context.Context, repo string, launchers []launcher.Launcher, starts []launcher.Start)
	// UsageChain reads repo's usage settings, fresh, each run (usage
	// design, "The dispatcher"), and Usage reads the budgets and records
	// each start with its reservation. With either nil, no usage limit
	// applies and starts are recorded as before. A chain that can't be
	// read stops the run (fail closed).
	UsageChain func(ctx context.Context, repo string) (UsageChain, error)
	Usage      UsageStore
	// Now is the clock; time.Now when nil.
	Now func() time.Time
	// NewStartID makes each start's ID; launcher.NewStartID when nil. The
	// simulator sets a seeded one so runs with the same seed repeat.
	NewStartID func() string
	// Log gets one line per start and per reason work was held; slog's
	// default logger when nil. It never gets a secret, a URL or a response
	// body.
	Log *slog.Logger
	// KickDelay overrides the package's KickDelay when not zero.
	KickDelay time.Duration
	// KeepHolds saves the reasons work is held back in repo after a run at
	// now and returns when each started (store.DB.KeepHolds), so a hold
	// counts from its first start across restarts and server copies, and
	// its notice comes once (#1457). Reasons it leaves out, and every
	// reason when it fails, keep the start this copy remembers. nil means
	// memory only.
	KeepHolds func(ctx context.Context, repo string, reasons []string, now time.Time) (map[string]time.Time, error)
	// OpenPRs lists repo's open pull requests by number, from the same
	// read as RepoFacts (no other call to the code host): a rule-5 builder
	// refused its claim for files one of them holds is started again once
	// it isn't open (#3481). nil, or an error: every holder counts as
	// open.
	OpenPRs func(ctx context.Context, repo string) (map[int]bool, error)
	// Events gets a start_held event for each start held back, once per
	// code, role and pull request or task until the hold ends; nil means
	// none are recorded.
	Events *events.Log
	// Background is how background work runs (MERGEPACE_BACKGROUND). The
	// zero value is duework.Always: Loop runs it on timers. With
	// duework.Requests no timer or goroutine of the Runner's own is
	// started: Loop returns at once, a kick, a wake-up and the backstop
	// are saved as due times, and the work runs when the due-work
	// scheduler calls the jobs DueJobs gives (#4895).
	Background duework.Mode
	// Wake, when set, is called in requests mode after a due time is
	// saved for a job (JobBackstop, JobLaunch or JobUsage) and repo, so
	// the scheduler (duework.Scheduler.Wake) runs it at its next RunDue
	// rather than at its old pace. nil means the job's own pace.
	Wake func(job, repo string)
	// second is the backstop's second (time.Second), startTimeout the
	// time a launcher has to answer (StartTimeout) and runTimeout a whole
	// run's (RunTimeout); tests shorten them.
	second       time.Duration
	startTimeout time.Duration
	runTimeout   time.Duration

	mu sync.Mutex
	// retry remembers when a launcher that answered 429 may start again,
	// by repository and start ID: a cache only. The time is also saved
	// with the start (RetryStore, launcher.Start.RetryAt), so after a
	// restart, or in another server copy, it is read from there.
	retry map[string]time.Time
	// lastHeld is the reasons work was held in each repository's last run,
	// by lower-case name, each with when it was first seen in a row of
	// runs, so a reason is logged at Info only when it is new and at Debug
	// while it stays the same.
	lastHeld *listcache.LRU[string, map[string]time.Time]
	// lastCodes is the code and role of each reason in lastHeld that has
	// a code, a start held back's or Hold.Reason (by lower-case name, then
	// reason), for Held.
	lastCodes *listcache.LRU[string, map[string]Hold]
	// lastHolds is the keys of the holds recorded as start_held and still
	// in force after each repository's last run (by lower-case name).
	lastHolds *listcache.LRU[string, map[string]bool]
	// lastRun is when each repository's last complete run ended (by
	// lower-case name): Held ignores reasons older than heldStale, and
	// keep skips the database for a repository with no holds after its
	// first run here.
	lastRun *listcache.LRU[string, time.Time]
	// wakes are the pending wake-ups for held usage, by lower-case name
	// (wakeAt).
	wakes map[string]*wake
	// paces is what the backstop knows of each repository's pace, by
	// lower-case name (backstopEvery); bounded by maxPaced.
	paces map[string]*repoPace
	// kicks are the runs asked for with a delay in requests mode (Kick,
	// Visited), by lower-case name, each when it is due: the saved form of
	// schedule's time.AfterFunc.
	kicks map[string]time.Time
	// The loop's state: the context runs use while Loop runs, the
	// repositories waiting for their run, running, or kicked while
	// running, and the slots for runs at once, shared fairly between
	// organizations (fair.go).
	loopCtx context.Context
	waiting map[string]bool
	running map[string]bool
	again   map[string]bool
	slots   *fairSlots
	wg      sync.WaitGroup
	// kept are the repository locks this copy keeps between runs (by
	// lower-case name): see keepLock.
	kept map[string]keptLock
}

// keptLock is a repository lock a run left held, and when it last ran.
type keptLock struct {
	lock RepoLock
	last time.Time
}

const (
	// KeepLockFor is how long this copy keeps a repository's dispatcher
	// lock after its last run (#3506): while a repository is active, its
	// runs stay on the copy that ran it, so that copy's snapshot of the
	// repository is the one reused. After it, the lock is let go, and
	// another copy may take the repository over.
	KeepLockFor = 10 * time.Minute
	// maxKept caps the locks one copy keeps; past it a run lets go of its
	// lock as before.
	maxKept = 1000
)

// aliveLock is a RepoLock that can ask the database whether it still holds
// (store.RepoLock does). Held sees only a connection this copy already
// knows is closed; a connection that died unseen (a network drop) has
// lost its lock in PostgreSQL, and another copy may hold it.
type aliveLock interface {
	Alive(ctx context.Context) bool
}

// takeKept removes and returns repo's kept lock if it still holds, checked
// with the database; a lock that was lost is let go of and not returned,
// and the run then takes the lock afresh. The run has the lock to itself:
// a second run in this copy finds none and asks the database, which says
// the lock is taken.
func (r *Runner) takeKept(ctx context.Context, repo string) RepoLock {
	key := strings.ToLower(repo)
	r.mu.Lock()
	k, ok := r.kept[key]
	delete(r.kept, key)
	r.mu.Unlock()
	if !ok {
		return nil
	}
	alive := k.lock.Held()
	if a, ok := k.lock.(aliveLock); ok && alive {
		alive = a.Alive(ctx)
	}
	if !alive {
		k.lock.Unlock()
		r.log().Debug("dispatch: a kept lock was lost; taking it afresh", "repo", repo)
		return nil
	}
	return k.lock
}

// keepLock keeps repo's lock after a run, or lets go of it when it was
// lost, the copy keeps too many, or the run was cut short by shutdown.
func (r *Runner) keepLock(repo string, lock RepoLock) {
	key := strings.ToLower(repo)
	r.mu.Lock()
	// In requests mode nothing releases a kept lock later, and an idle
	// copy must hold no connection: let go at once.
	if lock.Held() && len(r.kept) < maxKept && r.Background != duework.Requests {
		if r.kept == nil {
			r.kept = map[string]keptLock{}
		}
		if old, ok := r.kept[key]; ok && old.lock != lock {
			defer old.lock.Unlock()
		}
		r.kept[key] = keptLock{lock: lock, last: r.now()}
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	lock.Unlock()
}

// releaseKept lets go of the kept locks of repositories that haven't run
// for KeepLockFor, or of all of them when all is true (shutdown), so
// another copy takes over at once.
func (r *Runner) releaseKept(all bool) {
	now := r.now()
	var free []RepoLock
	r.mu.Lock()
	for key, k := range r.kept {
		if all || now.Sub(k.last) >= KeepLockFor {
			free = append(free, k.lock)
			delete(r.kept, key)
		}
	}
	r.mu.Unlock()
	for _, l := range free {
		l.Unlock()
	}
	if len(free) > 0 {
		r.log().Debug("dispatch: let go of the locks of repositories that went quiet", "count", len(free), "all", all)
	}
}

func (r *Runner) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

func (r *Runner) newStartID() string {
	if r.NewStartID != nil {
		return r.NewStartID()
	}
	return launcher.NewStartID()
}

func (r *Runner) log() *slog.Logger {
	if r.Log != nil {
		return r.Log
	}
	return slog.Default()
}

// Run makes repo's starts now, unless another run (in this server copy or
// another one) holds the repository's lock, in which case it does nothing.
// A run takes at most RunTimeout.
func (r *Runner) Run(ctx context.Context, repo string) (runErr error) {
	if r.RepoFacts == nil || r.Store == nil || r.Kinds == nil || r.Sealer == nil {
		return errors.New("the dispatcher isn't set up: give the Runner its RepoFacts, Store, Kinds and Sealer")
	}
	limit := r.runTimeout
	if limit <= 0 {
		limit = RunTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	lock := r.takeKept(ctx, repo)
	if lock == nil {
		var ok bool
		var err error
		lock, ok, err = r.Store.TryLockRepo(ctx, repo)
		if err != nil {
			return fmt.Errorf("Couldn't take the dispatcher's lock for %s: %w", repo, err)
		}
		if !ok {
			r.log().Debug("dispatch: another run is starting agents for this repository", "repo", repo)
			return nil
		}
	}
	// The lock stays with this copy while the repository is active
	// (releaseKept lets go of it when it goes quiet).
	defer func() {
		if ctx.Err() != nil {
			lock.Unlock() // cut short: don't keep what may be half done
			return
		}
		r.keepLock(repo, lock)
	}()
	held := r.heldLog(repo)
	factsUnread := false
	defer func() { held.done(ctx, runErr == nil || factsUnread) }()

	now := r.now()
	launchers, err := r.launchersFor(ctx, repo)
	if err != nil {
		return fmt.Errorf("Couldn't load the connections of %s: %w", repo, err)
	}
	if len(launchers) == 0 {
		if r.NotePlan != nil {
			r.NotePlan(ctx, repo)
		}
		return nil
	}
	if r.paused(repo, now, held) {
		return nil
	}
	since := now.Add(-BudgetWindow)
	starts, err := r.Store.RecentStarts(ctx, repo, since)
	if err != nil {
		return fmt.Errorf("Couldn't load the recent starts of %s: %w", repo, err)
	}
	// The launchers at a level count their starts in every repository:
	// their hourly limit and broken state are shared (poolStarts). The
	// budget, the decisions and the holds below read this repository's
	// own starts.
	poolStarts, err := r.withSharedStarts(ctx, launchers, starts, since)
	if err != nil {
		return fmt.Errorf("Couldn't load the starts of the connections %s uses from its organization or project: %w", repo, err)
	}
	r.sharedHealth(ctx, repo, launchers, poolStarts, now)
	var gone map[string]string
	if r.AddersGone != nil {
		gone = r.AddersGone(ctx, repo, launchers)
	}
	gone = r.replacedLaunchers(ctx, repo, launchers, gone) // #56
	if r.TryBroken != nil {
		r.TryBroken(ctx, repo, withoutGone(launchers, gone), poolStarts)
	}
	p := r.newPool(repo, launchers, poolStarts, now)
	p.addersGone(gone)
	if r.CodeHostLimits != nil {
		limits, err := r.CodeHostLimits(ctx, repo, since)
		if err != nil {
			return fmt.Errorf("Couldn't read which runs of %s hit the code host's API limit: %w", repo, err)
		}
		p.codeHostLimits(starts, limits)
	}
	if err := r.sharedCodeHostLimits(ctx, p, launchers, since); err != nil {
		return fmt.Errorf("Couldn't read which runs of the connections %s uses from its organization or project hit the code host's API limit: %w", repo, err)
	}
	if r.AccountWritesHeld != nil {
		p.codeHostLimits(starts, accountLimits(starts, r.AccountWritesHeld))
	}
	if err := r.creditHolds(ctx, repo, p, poolStarts, now); err != nil {
		return fmt.Errorf("Couldn't read which accounts of %s's connections are out of credits: %w", repo, err)
	}
	if r.ReviewersCantApprove != nil {
		p.reviewersCantApprove(r.ReviewersCantApprove(ctx, repo, launchers, starts))
	}
	p.workersHeld(now)
	usable := p.usable(now)
	if len(usable) == 0 {
		// Nothing could be started: skip the repository's facts, which
		// may cost calls to the git host.
		h := Hold{Why: "no connection is working: each is paused, broken, of an unknown kind, limited, failing or near its hourly limit", Code: HoldNoLauncher}
		names := p.downOnce(now)
		if len(names) > 0 {
			h.Why = "no connection is working: " + joinNamed(names) + "." + genericNextStep(names)
		}
		if runs, ok := p.allBusy(now); ok && len(p.nearLimit(now)) == 0 {
			// Every computer that could take the work works (#1901): not
			// a connection to fix.
			h.Why = busyWhy(runs, r.computerNames(ctx, repo))
		}
		if len(p.nearLimit(now)) > 0 {
			h.Code = HoldHourlyLimit
		} else if held := p.codeHostHeld(now); len(held) > 0 {
			h.Code = HoldCodeHostLimit
			h.Why = "no connection is working: their runs hit or came close to the code host's API limit, so they wait for its reset"
			// The first role's reset: a start is possible again then.
			for _, until := range held {
				if h.Resets.IsZero() || until.Before(h.Resets) {
					h.Resets = until
				}
			}
		}
		held.addHold(h)
		return nil
	}
	facts, err := r.RepoFacts(ctx, repo)
	if err != nil {
		// Nothing starts. The previous run's reasons stay, so each is
		// logged once (#461); with none, held says why rather than
		// nothing: a run that starts nothing always names why (#3950).
		factsUnread = ctx.Err() == nil && len(held.prev) == 0
		if factsUnread {
			held.addHold(r.factsUnreadHold(repo, now))
		}
		return fmt.Errorf("Couldn't read the facts of %s: %w", repo, &FactsUnreadError{Err: err})
	}
	if facts.Repo == "" {
		facts.Repo = repo
	}
	r.addCIFailed(repo, &facts) // a flaky report's re-run ended? (#6561)
	// Reviewer, merger and CI-failing starts are found by head too, whatever their
	// age: a start for a head that is still the pull request's newest
	// isn't sent again after BudgetWindow.
	known := starts
	if heads := prHeads(facts); len(heads) > 0 {
		old, err := r.Store.HeadStarts(ctx, repo, heads)
		if err != nil {
			return fmt.Errorf("Couldn't load the starts of %s's pull request heads: %w", repo, err)
		}
		known = mergeStarts(starts, old)
	}
	orgCap := r.orgCap(ctx, repo, now)
	if orgCap.Slowed {
		slowFacts(&facts)
	}
	budget := facts.DailyStarts
	if budget <= 0 {
		budget = DefaultBudget
	}
	u, err := r.gatherUsage(ctx, repo, now)
	if err != nil {
		return err
	}
	var low time.Time
	if r.CodeHostLow != nil {
		if until, held := r.CodeHostLow(repo); held {
			low = until
		}
	}
	decided := decideStarts(known, r.lastSeen(repo))
	recordFixerEvents(r.Events, repo, now, decided)
	// The day's starts as the database counts them when the list was cut
	// (a limit above 1,000); that can't be read: nothing starts.
	startsToday, counted, err := UsedToday(ctx, r.Store, repo, since, starts, p.waitingIDs())
	if err != nil {
		return fmt.Errorf("Couldn't count the starts of %s in the last day, so none start now: %w", repo, err)
	}
	d := Decide(Facts{
		Now:       now,
		RepoFacts: facts,
		StartFacts: StartFacts{
			Budget:            budget,
			StartsToday:       startsToday,
			Counted:           counted,
			Launchers:         usable,
			NearLimit:         p.nearLimit(now),
			Down:              p.down(now),
			LauncherTiers:     p.usableTiers(now),
			ReviewerLaunchers: p.usableRefs(launcher.RoleReviewer, now),
			BuilderLaunchers:  p.usableRefs(launcher.RoleBuilder, now),
			CodeHostHeld:      p.codeHostHeld(now),
			CodeHostHeldTiers: p.codeHostHeldTiers(now),
			CodeHostLow:       low,
			OrgCap:            orgCap,
			Starts:            decided,
			OpenPRs:           r.openPRs(ctx, repo, decided),
			Usage:             u.factsOrZero(),
			RecoveryConn:      p.recoveryConn(repo, facts.RecoveryStart, now),
		},
	})
	if r.NoteFixWaits != nil {
		r.NoteFixWaits(repo, d.FixWaits)
	}
	for _, h := range d.Held {
		held.addHold(h)
	}
	if h, ok := p.noReviewerHold(repo, len(facts.WaitingReview) > 0, d.Held, now); ok {
		held.addHold(h)
	}
	r.nameSilentRun(repo, d, facts, held)
	r.wakeAt(repo, d.WakeAt, now)
	// A failing or limited launcher is tried again when its wait ends, with
	// no timer reading another service: the run reads only saved starts.
	r.wakeAt(repo, p.retryAt(now), now)
	r.noteBusy(repo, facts)
	r.silenceWake(repo, decided, now)
	freed := EndedIn(facts.ReviewEvents, facts.Handouts)
	for _, req := range d.Starts {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !lock.Held() {
			r.log().Warn("dispatch: the repository's lock was lost (its database connection broke), so this run stops without starting more", "repo", repo)
			return nil
		}
		// Checked again before each start: a pause made during this run
		// stops its later starts.
		if r.paused(repo, now, held) {
			return nil
		}
		s, ok := p.pickFor(req, now)
		if !ok {
			held.add(fmt.Sprintf("no %s connection is left to start with in this run", req.Role), "rule", string(req.Rule))
			continue
		}
		r.start(ctx, repo, s, req.Through(s.l.ID), p, now, freed, u, held)
	}
	return nil
}

// nameSilentRun gives held NoReasonWhy, and logs the bug, when decision d
// on facts starts nothing while a task is free and the run named no reason
// (a notice such as HeldBudgetNear isn't one). Every rule that leaves a
// free task waiting says why, so this is a bug in Mergepace: held says so
// rather than nothing (#3950).
func (r *Runner) nameSilentRun(repo string, d Decision, facts RepoFacts, held *heldRun) {
	if len(d.Starts) > 0 || !facts.FreeTask || held.named() {
		return
	}
	r.log().Error("dispatch: a run started nothing while a task was free and named no reason; this is a bug in Mergepace", "repo", repo)
	held.addHold(Hold{Why: NoReasonWhy, Reason: HeldNoReason, Role: RoleBuilder})
}

// factsUnreadHold is the hold of a run that couldn't read repo's facts at
// now: Mergepace's own budget at the code host, when that is low
// (CodeHostLow), else that they couldn't be read.
func (r *Runner) factsUnreadHold(repo string, now time.Time) Hold {
	if r.CodeHostLow != nil {
		if until, low := r.CodeHostLow(repo); low && now.Before(until) {
			return Hold{Why: fmt.Sprintf("Mergepace's own budget at the code host is low until %s, so it couldn't read %s and no agent started.", resetAt(until, now), repo),
				Code: HoldCodeHostLimit, Resets: until}
		}
	}
	return Hold{Why: fmt.Sprintf("Mergepace couldn't read %s's pull requests and tasks just now, so no agent started. It tries again on its next run.", repo),
		Reason: HeldFactsUnread}
}

// paused reports whether starting agents is paused for repo now, and then
// notes the pause on held.
func (r *Runner) paused(repo string, now time.Time, held *heldRun) bool {
	if r.Hold == nil {
		return false
	}
	why, code := r.Hold(repo)
	if why == "" {
		return false
	}
	watch := code == HoldWatchOnly
	d := Decide(Facts{Now: now, RepoFacts: RepoFacts{Repo: repo}, StartFacts: StartFacts{Paused: true, PausedWhy: why, WatchOnly: watch}})
	for _, h := range d.Held {
		held.addHold(h)
	}
	return true
}

// prHeads is the heads of the pull requests waiting for a reviewer agent,
// ready to merge, with failing CI or with a merge conflict: each one its
// pull request's newest. (The store's HeadStarts doesn't return conflict
// starts yet, so those are found only among the recent starts: a head
// still conflicted a day later gets one more builder.)
func prHeads(f RepoFacts) []string {
	var out []string
	// Questions first: an issue's planner starts count whatever their age
	// (the per-issue limit), and the lookup is capped.
	for _, q := range f.Questions {
		if q.Ref != "" {
			out = append(out, q.Ref)
		}
	}
	for _, list := range [][]PRHead{f.WaitingReview, f.ReadyToMerge, f.StartApproved} {
		for _, p := range list {
			if p.Head != "" {
				out = append(out, p.Head)
			}
		}
	}
	for _, c := range f.CIFailing {
		if c.Head != "" {
			out = append(out, c.Head)
		}
	}
	for _, c := range f.Conflicts {
		if c.Head != "" {
			out = append(out, c.Head)
		}
	}
	for _, c := range f.ChecksMissing {
		if c.Head != "" {
			out = append(out, c.Head)
		}
	}
	return out
}

// mergeStarts is recent with the starts of more that it doesn't have yet
// (by ID).
func mergeStarts(recent, more []launcher.Start) []launcher.Start {
	seen := make(map[string]bool, len(recent))
	for _, s := range recent {
		seen[s.ID] = true
	}
	out := append([]launcher.Start(nil), recent...)
	for _, s := range more {
		if !seen[s.ID] {
			seen[s.ID] = true
			out = append(out, s)
		}
	}
	return out
}

// heldRun collects the reasons one run of a repository held work back, and
// logs each at Info when the repository's last run didn't have it, else at
// Debug, so the same reason doesn't fill the log every minute.
type heldRun struct {
	r    *Runner
	repo string
	at   time.Time
	prev map[string]time.Time
	now  map[string]time.Time
	// holds are the start_held holds of this run, by Hold.Key.
	holds map[string]Hold
	// codes are this run's holds with a code, by reason.
	codes map[string]Hold
	// notices are this run's sentences that hold nothing back
	// (HeldBudgetNear), so they don't count as a reason (named).
	notices map[string]bool
}

// NoneCanStart reports whether h says no launcher can start an agent of
// role at all, whatever the tier: a no_launcher hold for role, or for no
// role (no launcher works), but not one for the work's tier only.
func (h HeldReason) NoneCanStart(role Role) bool {
	return h.Code == HoldNoLauncher && (h.Role == "" || h.Role == role) && !strings.Contains(h.Why, tierOnlyWhy)
}

// repoOwner is the owner part of a repository name, lower case: the group
// the held caches evict by.
func repoOwner(repo string) string {
	owner, _, _ := strings.Cut(strings.ToLower(repo), "/")
	return owner
}

// decideStarts turns the recorded starts into Decide's. Starts that
// answered failed or limited started nothing, so they don't hold the work
// back (they still count against the budget). Pending ones do: a timeout
// may have started an agent, so that start is never sent again. (A reviewer
// head still waiting once that start's hand-out ends may get a new,
// separate start.)
//
// lastSeen, when set, is the newest call-in of a start (Runner.LastSeen):
// the record keeps only the first.
func decideStarts(starts []launcher.Start, lastSeen func(startID string) (time.Time, bool)) []Start {
	out := make([]Start, 0, len(starts))
	for _, s := range starts {
		if s.Result == launcher.ResultFailed || s.Result == launcher.ResultLimited {
			continue
		}
		seen := s.CalledIn
		if lastSeen != nil {
			if at, ok := lastSeen(s.ID); ok && at.After(seen) {
				seen = at
			}
		}
		out = append(out, Start{
			ID:           s.ID,
			Role:         Role(s.Role),
			Rule:         Rule(s.Rule),
			PR:           s.PR,
			Head:         s.Head,
			ReviewID:     s.ReviewID,
			Task:         s.Task,
			At:           s.At,
			CalledIn:     !s.CalledIn.IsZero() || !seen.IsZero(),
			LastSeen:     seen,
			Ended:        !s.Ended.IsZero(),
			EndedAt:      s.Ended,
			Launcher:     s.LauncherID,
			HeldBy:       s.HeldBy,
			HeldFile:     s.HeldFile,
			HeldMain:     s.HeldMain,
			HeldClaim:    s.HeldClaim,
			HeldPerson:   s.HeldPerson,
			HeldPace:     s.HeldPace,
			ClaimGranted: s.ClaimGranted,
			Tier:         StartTier(s.WorkTier),
			SilentEnd:    s.SilentEnd,
			LastWords:    s.LastWords,
			Kind:         s.Kind,
		})
	}
	return out
}

// DecideStarts is decideStarts for a caller that decides as the dispatcher
// would (the web preview, #3628), so both read a saved start alike.
func DecideStarts(starts []launcher.Start, lastSeen func(startID string) (time.Time, bool)) []Start {
	return decideStarts(starts, lastSeen)
}

// openPRs is repo's open pull requests for StartFacts.OpenPRs, read only
// when a start's claim was refused for files one of them holds; nil when
// none was, or they can't be read (logged): then every holder counts as
// open (fail closed).
func (r *Runner) openPRs(ctx context.Context, repo string, starts []Start) map[int]bool {
	if r.OpenPRs == nil || !slices.ContainsFunc(starts, func(s Start) bool { return s.HeldBy > 0 }) {
		return nil
	}
	open, err := r.OpenPRs(ctx, repo)
	if err != nil {
		r.log().Warn("dispatch: couldn't read the open pull requests; builders refused for files they held wait", "repo", repo, "err", err)
		return nil
	}
	if open == nil {
		open = map[int]bool{}
	}
	return open
}

// lastSeen is r.LastSeen for repo, or nil.
func (r *Runner) lastSeen(repo string) func(string) (time.Time, bool) {
	if r.LastSeen == nil {
		return nil
	}
	return func(id string) (time.Time, bool) { return r.LastSeen(repo, id) }
}

// computerNames is ComputerNames' answer, or none.
func (r *Runner) computerNames(ctx context.Context, repo string) map[string]string {
	if r.ComputerNames == nil {
		return nil
	}
	return r.ComputerNames(ctx, repo)
}
