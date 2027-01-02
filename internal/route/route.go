// Package route hands agents their next task: an open issue whose files
// don't overlap work already in flight, at a pace the repository can absorb.
package route

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/attachments"
	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/learn"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/pace"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/usage"
)

// Source is what the router reads from the git host. *github.Client
// satisfies it; tests use a fake.
type Source interface {
	DefaultBranch(ctx context.Context, owner, name string) (string, error)
	OpenChanges(ctx context.Context, owner, name string) ([]codehost.Change, error)
	PullFiles(ctx context.Context, owner, name string, number int) ([]string, error)
	ChangesActiveSince(ctx context.Context, owner, name string, since time.Time) ([]codehost.Change, error)
	CIRuns(ctx context.Context, owner, name, branch string, n int) ([]codehost.Run, error)
	QueuedRuns(ctx context.Context, owner, name string) (int, error)
}

// CommitPulls is the optional part of a Source that finds the pull request
// whose merge commit is a commit (GitHub: GET
// /repos/{o}/{r}/commits/{sha}/pulls), 0 when none is. NoteMainRun reads it
// once per main_red to name the pull request that broke the default
// branch; a Source without it records main_red without one.
type CommitPulls interface {
	MergedPullForCommit(ctx context.Context, owner, name, sha string) (int, error)
}

// PullEntries is the optional part of a Source that lists a pull request's
// file entries as the git host lists them: one name per entry (a rename is
// one entry, under its new name). OutsidePaths counts with it; a Source
// without it falls back to PullFiles.
type PullEntries interface {
	PullEntryNames(ctx context.Context, owner, name string, number int) ([]string, error)
}

// LabelLister is the optional part of a Source that lists a repository's
// label names (at most 1,000), for pickers that offer them instead of
// asking people to type one.
type LabelLister interface {
	ListLabels(ctx context.Context, owner, name string) ([]string, error)
}

// Pickers is what the Rules page's pickers read from the code host: the
// default branch, its head and files (FileLister), and the
// labels (LabelLister). The GitHub client is one.
type Pickers interface {
	DefaultBranch(ctx context.Context, owner, name string) (string, error)
	FileLister
	LabelLister
}

// SrcOf is what repo ("owner/name") is read with: its own code host's
// reader, else Src.
func (r *Router) SrcOf(repo string) Source {
	if r.SourceOf != nil {
		if src := r.SourceOf(repo); src != nil {
			return src
		}
	}
	return r.Src
}

// Router decides who works on what.
type Router struct {
	// onHandoffs is OnHandoffsWaiting's function (handoff.go): the Router's own, so a Router that is dropped is freed.
	onHandoffs atomic.Pointer[func(string, []Handoff, time.Time)]
	fixers     map[string]waitingFixers // pull requests that need a fixer, by repository (filesbusy.go)
	ready      map[string]readyFixers   // fixes that can start now, by repository (filesbusy.go)
	lent       map[string]string        // the claim a person's own agent got on the place kept for a fix, by repository (filesbusy.go)
	Src        Source
	// SourceOf, when set, gives the reader of a repository on another code
	// host than Src's; nil from it (or no SourceOf) reads with Src. Every read
	// goes through SrcOf, so an optional part one host has is never taken for
	// what another can do.
	SourceOf func(repo string) Source
	Leases   *lease.Store
	Config   config.Config
	// ConfigFor, when set, gives one repository's settings (its own saved
	// settings over Config); nil uses Config for every repository. With an
	// error (the settings in force can't be told: the repository's ID
	// can't be read) no task is handed out or claimed and no claim granted
	// for it: the router stops by itself, and says err. Status still shows
	// the board (see snapshot.settingsErr).
	ConfigFor func(repo string) (config.Config, error)
	// Effective, when set, gives the settings in force for repo from
	// settings at levels (levels.Resolve's Effective; projects design,
	// "Resolving"), over cfg, what ConfigFor (or Config) gave: the settings
	// levels hold replace cfg's, the others stay. nil reads cfg alone (the
	// switch from #207 is off). An error stops the router as ConfigFor's
	// does; one that is ErrSettingsUnavailable makes next_task wait
	// (SettingsUnavailable) instead of failing.
	Effective func(repo string, cfg config.Config) (config.Config, error)
	// LauncherLabels, when set, gives the labels of repo's label launchers
	// (launcher.KindIssueLabel): each counts as an agents.labels label
	// while its launcher exists, so a task carrying it counts as taken.
	// They are added to the settings' own and never replace them; nil adds
	// none.
	LauncherLabels func(repo string) []string
	// Trial, when set, gives repo's open trial of "Try changes and keep
	// what helps" (learn.go): its value is laid over the settings in force
	// on its days, so next_task and the dispatcher use the same one. false
	// (none, or it can't be read) keeps the settings as they are.
	Trial func(repo string) (learn.Trial, bool)
	Now   func() time.Time
	// PlannerCanStart says whether a planner can be started for repo now
	// (paths_wait.go): while it does, a task with no Paths waits up to an
	// hour for one to write them. nil means false.
	PlannerCanStart func(ctx context.Context, repo string) bool
	// PauseEvents, when set, gives repo's "Pause everything" events from the
	// saved log (*store.DB.PauseEvents): the last before from and those up
	// to to. The pace leaves the hours paused out of a pull request's merge
	// time with them; nil, or an error, leaves nothing out (#5622).
	PauseEvents func(ctx context.Context, repo string, from, to time.Time) ([]events.Event, error)
	// LevelPauses, when set, gives the periods repo's organization or
	// project was paused between from and to (*store.DB.LevelPausePeriods):
	// a pause there stops the repository too, so the pace leaves those
	// hours out as well; nil, or an error, leaves none of them out (#5711).
	LevelPauses func(ctx context.Context, repo string, from, to time.Time) ([]events.StopPeriod, error)
	// CacheFor is how long git host reads are reused (default one minute).
	CacheFor time.Duration
	// Settle is how long a burst of webhook changes (Changed) is gathered
	// before pages and the dispatcher read the changed parts again: one
	// read per burst. Zero: changeSettle; below zero: none (read at once).
	// Decisions never wait for it.
	Settle time.Duration
	// TaskSources are where ready tasks come from, merged into one list
	// (mergeTasks). Empty means GitHub issues over Src.
	TaskSources []TaskSource
	// Events, when set, hears main_fixed when a red default branch turns
	// green (claims ending go through Leases.OnEvent).
	Events *events.Log
	// HeadStarts, when set, finds repo's reviewer, merger and CI-failing
	// starts made for any of heads (*store.DB.HeadStarts). It lets the pace
	// signals tell a pull request a reviewer was started for (and not yet
	// handed) from one still waiting for a reviewer (#681); nil counts only
	// hand-outs and verdicts in Events.
	HeadStarts func(ctx context.Context, repo string, heads []string) ([]launcher.Start, error)
	// ReviewCounts, when set, says which of logins' reviews end a pull
	// request's wait for a reviewer in repo for the pace signals: as the
	// merge rules count them, a trusted reviewer's or a write-access
	// account's, so a drive-by review doesn't (#1647). An account whose
	// access can't be found out counts (the pace then holds builders,
	// never starts extra). nil counts every review.
	ReviewCounts func(ctx context.Context, repo string, logins []string) dispatch.ReviewCounts
	// AgentPull, when set, says whether p is an agent's pull request under
	// cfg, for the board's agent count and the unreviewed list. The server
	// sets it to the check the dispatcher uses (a task claimed through
	// Mergepace counts whatever the branch is called); nil uses
	// replay.IsAgent alone.
	AgentPull func(ctx context.Context, repo string, p codehost.Change, cfg config.Config) bool
	// ListedPull, when set, says whether p counts as a listed agent's
	// pull request beyond agents.authors: the server sets it to its
	// hand-off check, a pull request Mergepace's own App opened for a
	// builder's pushed branch (#6643). A builder may then claim it as its
	// task's own, as it may a listed author's. nil: agents.authors alone.
	ListedPull func(ctx context.Context, repo string, p codehost.Change, cfg config.Config) bool
	// MergedPulls, when set, reads repo's agent pull request rows whose
	// merge falls from from to to (the stats rows): the merge ceiling of
	// the pace measures them (mergeceiling.go). nil, or an error: the
	// ceiling is unknown and today's pace applies.
	MergedPulls func(ctx context.Context, repo string, from, to time.Time) ([]stats.Pull, error)
	// Trains, when set, says how many pull requests a merge train holds at
	// most in repo and the median minutes its CI took, when Mergepace's
	// merge train runs there (0, 0 when it doesn't or they are unknown):
	// the merge ceiling then follows the train (pace.TrainCeiling).
	Trains func(ctx context.Context, repo string) (size int, minutes float64)
	// HeldReasons, when set, gives why the dispatcher held work back in
	// repo's last run (dispatch.Runner.Held). A pull request it holds for a
	// person (heldForPersonCodes) waits like a set-aside one: it takes no slot
	// of the open pull request limit (openlimit.go). nil, or no answer: none
	// is waiting, so every open pull request counts.
	HeldReasons func(repo string) []dispatch.HeldReason
	// NoteStartClaim, when set, records what Claim answered a run
	// Mergepace started (its agent name ends with the start ID) on that
	// start: granted, or refused for a file an open pull request holds or
	// for a broken main (claimrefused.go, #3481). The dispatcher doesn't
	// count such a refused start as a try at fixing a review. nil records
	// nothing, so every start counts as before.
	NoteStartClaim func(ctx context.Context, repo, startID, holder, task string, c StartClaim)
	// Estimates, when set, reads repo's stored usage estimates (the stats
	// worker keeps them up to date, stats.Estimates): each task handed out
	// then carries its estimate, and its claim_granted keeps it
	// (FixMainDetail). nil: no estimate is given.
	Estimates func(ctx context.Context, repo string) ([]stats.EstimateRow, error)
	// Usage, when set, puts the usage limits on hand-outs (usage.go): every
	// task handed out or claimed reserves its estimate in the claim's own
	// transaction, and quiet hours, a plan limit or a budget that doesn't
	// fit answer wait with their code. nil: no usage limits.
	Usage HandOutUsage
	// TaskAllows, when set, reads which of tasks (refs) a person allowed in
	// repo while the ideas setting is decide, each with the PathsKey of the
	// Paths line it was allowed for (*store.DB.TaskAllows). nil, or an
	// error, allows none: those tasks stay held (needsperson.go).
	TaskAllows func(ctx context.Context, repo string, tasks []string) (map[string]string, error)
	// TaskTexts, when set, keeps the approved text of tasks
	// (editedafterlabel.go): a task edited after it was labelled by
	// someone without write access, or who can't be identified, isn't
	// handed out or claimed. nil holds no task for it; an error holds every
	// task whose source reports its text.
	TaskTexts TaskTextStore
	// PlannerTasks, when set, keeps the tasks Mergepace writes for planner
	// starts (plannertasks.go), and SelfLogin gives Mergepace's own account
	// on the git host ("…[bot]"; "" when it can't be read): an issue that
	// account opened for a planner start counts as a task while its text
	// is the one saved. Either nil trusts no such issue.
	PlannerTasks PlannerTaskStore
	SelfLogin    func(ctx context.Context) string
	// Holds, when set, reads what the task-level holds are decided from
	// (taskholds.go): review rounds and the biggest task. nil holds no
	// task for those; an error hands nothing new out.
	Holds TaskHolds
	// GiveBacks, when set, keeps the claims given back per task in the
	// database (*store.DB; taskholds.go, #5114): a task given back twice
	// in a row with no pull request for it is set aside. nil counts none;
	// an error hands nothing new out.
	GiveBacks GiveBackStore
	// StartHolds, when set, keeps the tasks held for builder starts on
	// their way in the database (*store.DB; starthold.go, #5876): next_task
	// from that start gets its task first, and no other agent's does.
	// nil holds none; an error hands nothing new out.
	StartHolds StartHoldStore
	// Joined, when set, reads the tasks a person joined into a new one
	// that Mergepace couldn't close (*store.DB; joined.go, #34): none of
	// them is handed out. nil sets none aside; an error hands nothing out.
	Joined JoinedStore
	// Log, when set, gets the router's warnings (a task source whose
	// question label can't be read); nil uses slog.Default().
	Log *slog.Logger
	// RerunOn, when set, reports whether repo's own .mergepace.yml on its
	// default branch turns ci.rerun_failed_on_main on (the server's file
	// turns it on through Config, ConfigFor). nil: only the server's file
	// counts.
	RerunOn func(ctx context.Context, repo string) bool
	// RerunByDefault, when set, reports whether the re-run setting key
	// (config.RerunKeys) is on in repo only by Mergepace's default
	// (RerunDefault, #1918); act: a re-run is about to be asked for, so
	// the repository is told first when it wasn't. It is asked only when
	// nobody turned the setting on. nil: the default is off.
	RerunByDefault func(ctx context.Context, repo, key string, act bool) bool
	// RepoFile, when set, puts repo's own .mergepace.yml settings the
	// router reads (handoff.open_pull_request, agents.authors; #6598) on
	// top of the settings in force. It never fails: a file that can't be
	// read gives nothing. nil: only the server's file and saved settings.
	RepoFile func(repo string, c config.Config) config.Config
	// RerunRefused, when set, is told how each re-run of main's failed
	// jobs that Mergepace asked for went (rerunmain.go): refused true when
	// the code host answered it isn't allowed (the permission to re-run is
	// missing), false when it was accepted, at when. Other failures tell it
	// nothing. Setup notes it, so its row says why the re-run never
	// happens (#4307). nil: nobody is told.
	RerunRefused func(ctx context.Context, repo string, refused bool, at time.Time)
	// Closed, when set, keeps the prerequisites read as closed (After:,
	// after.go) in the database (*store.DB), so a new server copy, or the
	// same one after a restart, doesn't read each of them again (#3696).
	// nil, or an error, reads them from the git host as before.
	Closed ClosedStore
	// Reopened, when set, keeps when each issue was put back as a task
	// (reopened, or given the task label again) in the database
	// (*store.DB; doneelsewhere.go, #1210), so on every server copy and
	// after a restart a pull request merged before then doesn't count as
	// having done it. nil keeps it in memory only, as before.
	Reopened ReopenedStore
	// Saved, when set, keeps each repository's snapshot parts in the
	// database (*store.DB), so a new server copy, or the same one after a
	// restart, doesn't read the parts younger than CacheFor again
	// (savedsnapshot.go, #3698). nil, or an error, reads the git host as
	// before. SaveDelay is how long saves wait to be written together
	// (savedDelay when zero; below zero, only FlushSaved writes); drops
	// are written within a second.
	Saved     SnapshotStore
	SaveDelay time.Duration
	// SaveNow is requests mode (#4895, #4906): no timer writes the saved
	// snapshot parts; SaveWaiting does, at once, after each change.
	SaveNow bool
	// PRWaits, when set, keeps the tasks that wait for an open pull
	// request in the database (*store.DB; addfiles_wait.go, #3522):
	// add_files saves one when it refuses a file such a pull request
	// holds, and next_task and claim_task skip the task until that pull
	// request merges or closes. nil saves none, as before.
	PRWaits PRWaitStore
	// Handoffs, when set, keeps the pushed branches whose pull requests
	// couldn't be opened in the database (*store.DB; handoff.go, #6256):
	// release_claim saves one, and while it is kept the task's files stay
	// held and the task is handed out only to continue that branch. nil
	// keeps none: release_claim refuses a pushed branch.
	Handoffs HandoffStore
	// AlreadyDone, when set, keeps the tasks builders gave back as already
	// done in the database (*store.DB; alreadydone.go, #64): while one
	// waits for its reviewer the task is held, and the give-back isn't
	// counted. nil keeps none: release_claim refuses reason already_done.
	AlreadyDone alreadydone.Store
	// KeptPaths, when set, keeps the paths a person kept for a task with
	// no Paths line in the database (*store.DB; Today's "Use these",
	// #4123), so every server copy and a restart route the task with them
	// until a Paths line on the task replaces them. nil keeps none: such a
	// task routes with no paths, as before.
	KeptPaths KeptPathsStore
	// Quarantine, when set, keeps each repository's quarantined flaky
	// tests in the database (*store.DB; flaky.go, #3940): a test that
	// failed on the default branch and then passed on a re-run of the same
	// commit. While its flaky test issue is open, a failure of only such
	// tests doesn't count main as red. nil keeps no list: every failure
	// counts, as before.
	Quarantine QuarantineStore
	// PullWorkflows says which workflow files run on pull requests (kept
	// CI runs), to tell a deploy from a test run on main. Nil: every
	// failing run counts as a test run.
	PullWorkflows PullWorkflowStore
	// FlakyIssues, when set, finds the flaky test issue Mergepace opened
	// for a quarantined test (FlakyIssues.FindTitledIssue). nil finds
	// none, so no test is quarantined (fail closed).
	FlakyIssues FlakyIssueFinder
	// QuarantinedFailed, when set, is told when a quarantined test failed
	// on main and was left out of main's red, so the server can write it
	// on the test's flaky issue (once a day at most). It must return
	// quickly: do the writing elsewhere.
	QuarantinedFailed func(ctx context.Context, repo string, f QuarantinedFailure)

	mu    sync.Mutex
	saved savedState
	// cache: repo (lower case) → its snapshot, served within CacheFor. At
	// most maxLast entries; when full, the busiest organization gives up
	// its least recently used (#3508). Made on first use (snapCacheLocked).
	cache *listcache.LRU[string, *snapshot]
	// last: repo (lower case) → its last snapshot read, kept when Invalidate
	// drops cache, so pages can show it while a fresh one is read (view).
	last map[string]*snapshot
	// reads shares one git host read of a repository among everyone asking
	// at the same time (#573): many tabs and agents, one read.
	reads flights
	// rebuilt is called (OnRebuilt) when a read a page didn't wait for
	// (ShowLast) ends; telling holds the reads someone waits on to call it.
	rebuilt func(repo string)
	telling map[string]bool
	gen     map[string]uint64 // per repo (lower case); Invalidate bumps it
	// parts: repo (lower case) → what changed in its snapshot, part by
	// part (Changed, Invalidate). Kept like gen.
	parts map[string]*repoParts
	// changedAt is when Changed was last called for each repository
	// (lower case): while webhooks arrive, a dispatcher run reuses an
	// unchanged part longer (partTTL). At most maxLast entries; when full,
	// the busiest organization gives up its oldest (#3508).
	changedAt *listcache.LRU[string, time.Time]
	files     map[string]prFiles // "repo#number" → files at a head SHA
	// passed: "repo#number" → the head SHA whose checks all passed. A
	// passing head stays passing, so it is read once (unreviewedPulls).
	passed map[string]string
	tasks  map[string]taskList // repo (lower case) → ready tasks, cached like snapshots
	// kept: repo (lower case) → task ref (lower case) → paths kept on this
	// copy in the last keptMemory (KeepPaths), so a task list read while
	// the keep was being saved still has them.
	kept map[string]map[string]keptNow
	// asked: repo (lower case) → the refs carrying the question label
	// (question.go), cached like tasks.
	asked map[string]askedList
	// marks: repo (lower case) → task ref → the mark (taskMark) of its Paths
	// line as the last task list read had it, kept after the task leaves
	// that list (a question label, say) so a give-back is saved with it.
	marks map[string]map[string]string
	locks map[string]*sync.Mutex // one per repo: decide-and-grant is atomic
	// trees: repo (lower case) → its generation when its head was last
	// asked for; under the key "" the tree cache itself (paths.go, repoTree).
	trees map[string]repoTree
	// rulesIn: repo (lower case) → the NeedsPersonFiles its default-branch
	// tree holds, worked out once per tree (needsperson.go, rulesFiles).
	rulesIn *listcache.LRU[string, rulesTree]
	// dropped: repo (lower case) → issues a webhook took away, and when.
	dropped map[string]map[int]time.Time
	// reopened: repo (lower case) → issues put back (reopened or given the
	// task label again) and when, so a merged pull request that closes one
	// doesn't hide it again (doneelsewhere.go). Capped, and forgotten after
	// mergedFor.
	reopened map[string]map[int]time.Time
	// states: repo (lower case) → issue number → whether it is open, for
	// tasks that wait for it (after.go); allOpen is the same from one list.
	states  *listcache.LRU[stateKey, stateAt]
	allOpen map[string]openList
	// resTexts: (repo (lower case), issue number) → what a reserved task's
	// issue says (its Paths and After lines), for tasks not in the ready
	// list (addfiles_wait.go, #5112), evicted per organization.
	resTexts *listcache.LRU[stateKey, resText]
	// followUps: repo (lower case) → its unlabeled "Follow-ups from" issues
	// seen in a list of open issues (followups.go), evicted per owner.
	followUps *listcache.LRU[string, followUpList]
	// unforgotten: repo (lower case) → when deleting a reopened issue's
	// saved closed state failed: saved states read at or before it aren't
	// used for closedFor after it (after.go, savedClosed).
	unforgotten map[string]time.Time
	// shown: claim ID → the estimate given with it (estimate.go), so its
	// claim_granted and the answer show the same one; bounded.
	shown      map[string]usage.Estimate
	shownOrder []string
	// red: repo (lower case) → true while its default branch is red, as
	// last read (fixmain.go). Only red repositories are kept.
	red map[string]bool
	// lost: "repo#run.attempt" → whether that failed run on the default
	// branch failed only because its runner was lost (fixmain.go,
	// runnerLost). A finished attempt's answer never changes; capped at
	// maxLostKept; when full it gives up the busiest organization's
	// oldest entry (lostLocked).
	lost *listcache.LRU[string, bool]
	// reruns: "repo#run" → the re-run of a failing run on the default
	// branch Mergepace asked for (rerunmain.go, ci.rerun_failed_on_main);
	// capped at maxRerunsKept.
	reruns map[string]rerun
	// quarantineMiss: "repo|test" → when a quarantined test's flaky
	// issue was last looked for and not found (flaky.go); capped at
	// maxQuarantineMisses; when full it gives up the busiest
	// organization's oldest entry (quarantineMissLocked).
	quarantineMiss *listcache.LRU[string, time.Time]
	// waits: repo (lower case) → its runner wait as last read
	// (runnerwait.go); capped at maxWaitsKept.
	waits *listcache.LRU[string, waitRead]
	// ceilings is each repository's merge ceiling as last read
	// (mergeceiling.go), bounded by maxCeilingsKept and evicted per
	// organization.
	ceilings *listcache.LRU[string, ceilingRead]
	// mains: repo (lower case) → its default branch's runs as NoteMainRun
	// followed them, for main_red / main_green; mainLocks keep one
	// repository's runs in order.
	mains     map[string]*mainState
	mainLocks map[string]*sync.Mutex
	// mainChecksKept: repo (lower case) → main's check runs and statuses as
	// last read (mainchecks.go), capped at maxMainChecksKept;
	// mainChecksDrops counts the times one was dropped (any repository);
	// mainChecksDropped: repo → that count at its last drop, capped at
	// maxMainChecksKept; mainChecksFloor is the newest count of a repository
	// whose entry was evicted from it, so a read of a repository with no
	// entry is judged against it (fail closed).
	mainChecksKept    map[string]mainChecksRead
	mainChecksDrops   uint64
	mainChecksDropped map[string]uint64
	mainChecksFloor   uint64
	// RiskyPaths, when set, gives the risky-files list in force for a
	// repository (the presets' list and the paths its merge rules name);
	// a task touching one is strong (#82), read under the caller's ctx.
	// Nil: mergerule.Sensitive.
	RiskyPaths func(ctx context.Context, repo string) []string
	// Kinds, when set, gives the kinds of work in force for a repository
	// (docs/design/kinds/builders.md): one on for builders that asks for a
	// size raises the tier of the tasks it calls, never lowers it
	// (tiers.withKinds). Nil raises nothing. On an error the tiers never
	// get lower: the kinds last read for the repository stay (kindsFor),
	// and with none read before, the task list isn't read (fail closed).
	Kinds func(ctx context.Context, repo string) ([]reviewkinds.Kind, error)
	// lastKinds: repo (lower case) → the kinds Kinds last gave it, for a
	// later read that fails (kindsFor). Under mu.
	lastKinds map[string][]reviewkinds.Kind
	// release: repo (lower case) → its release-notes read (teamtasks.go);
	// merged: "repo#number" → a merged pull request's files.
	release *listcache.LRU[string, releaseState]
	merged  *listcache.LRU[string, []string]
	// joinedSeen: repo (lower case) → the tasks set aside as joined
	// (joined.go) that the last read of its sources still listed.
	joinedSeen *listcache.LRU[string, []string]
}

type prFiles struct {
	sha     string
	files   []string
	hasFile bool     // files was read (it may be empty)
	entries []string // one name per entry the host listed (PullEntries); nil until read
}

// lockRepo serializes decisions for one repository, so two agents asking at
// the same moment can't be given the same task or overshoot the pace.
func (r *Router) lockRepo(repo string) func() {
	r.mu.Lock()
	if r.locks == nil {
		r.locks = map[string]*sync.Mutex{}
	}
	repo = strings.ToLower(repo) // GitHub names ignore case
	l, ok := r.locks[repo]
	if !ok {
		l = &sync.Mutex{}
		r.locks[repo] = l
	}
	r.mu.Unlock()
	l.Lock()
	return l.Unlock
}

type snapshot struct {
	repo string    // owner/name, for the holds worked out from the cached task list (fixHolds)
	at   time.Time // when its oldest part was read from the git host
	// built is when it was put together; gen is its parts' change counts
	// added up then (snapGen), and parts each part's change count it holds.
	built  time.Time
	gen    uint64
	parts  partGens
	partAt [nParts]time.Time // when each part was read from the git host
	branch string            // the default branch
	open   []codehost.Change // the open pull requests as listed (OpenPulls)
	// endedPulls is when webhooks said each pull request merged or closed
	// since the list was read (carryPulls): the list's own time stays, so
	// waits for these end at once (prWaits).
	endedPulls map[int]time.Time
	inFlight   []InFlight
	// merged is what the pull requests merged into the default branch in the
	// last 24 hours say they close (read with the recent pull requests).
	merged []mergedCloses
	// endedBranches are the head branches (lower case) of the pull requests
	// merged or closed in the last 24 hours (read with the recent pull
	// requests): a task named by its branch is done with them
	// (endedtaskpulls.go).
	endedBranches map[string]bool
	signals       pace.Signals
	// runnerWait is the median wait of CI jobs for a runner over the last
	// 30 minutes (runnerwait.go); runnerWaitKnown is false when it can't be
	// told, and nothing is held for it.
	runnerWait      time.Duration
	runnerWaitKnown bool
	failing         []codehost.Run // the default branch's failing runs, newest first (fixmain.go)
	// greenAt is when the failing workflows last passed on the default
	// branch: a marked pull request opened before it is from an earlier
	// break. Zero when the runs don't show it (fixmain.go, breakStart).
	greenAt time.Time
	// redFrom is since when main has surely been red as the runs show
	// (fixmain.go, redStart): MainState counts fix-main claims from then
	// when greenAt and main_green don't tell when the break started. Zero
	// when the runs don't show it.
	redFrom time.Time
	// lost are the failing runs when every one of them failed only because
	// its CI runner was lost (fixmain.go, runnerLost): main stays red, but
	// no fix-main task is handed out. Nil otherwise.
	lost []codehost.Run
	// mainFixRunning: main is red, but CI is still running for a failing
	// run, on a newer commit or as a re-run on its own commit, started less
	// than two hours ago (mainstate.go, ciRunning).
	mainFixRunning bool
	// deployOnly: every failing run on main is a deploy workflow (onlyDeploys
	// in fixmain.go) that failed once (failedAgain), so no fixer is started
	// yet; merges still wait. False when in doubt.
	deployOnly bool
	// mainKnown: the default branch's runs could be read, so signals.MainRed
	// says whether its tests fail (false: it can't be told; MainState).
	mainKnown bool
	// mainUntested: main's runs were read and there is none.
	mainUntested bool
	// settingsErr: the settings in force couldn't be read (ConfigFor) when
	// this was read. The board is still shown (Status), but no account
	// counts as a listed agent, the agent pull request count and CI runners
	// follow the server's settings, and nothing is decided on it: Next and
	// Claim stop with this error, and it is never served (cache or last)
	// once the settings can be read again (usable).
	settingsErr error
	// afterRelease: read because a release's grace ended (afterRelease), so
	// a decision on it never asks for another such read (heldAfterRelease).
	afterRelease bool
}

// InFlight is work already under way: an open pull request's changed files.
//
// What a pull request says about itself is kept as plain facts read from
// the open pull requests' list (no git host types, no description text):
// which issues it says it closes or is part of, which Mergepace tasks it
// says it fixes, who opened it, and whether it comes from a fork or an
// account the repository lists as an agent.
type InFlight struct {
	Source string    `json:"source"` // "PR #12"
	Paths  []string  `json:"paths"`
	PR     int       `json:"pr,omitempty"`     // the pull request's number, 0 for a claim
	Branch string    `json:"branch,omitempty"` // the pull request's branch
	closes []int     // the issues the pull request says it closes ("Fixes #12")
	fixes  []string  // the Mergepace tasks it says it fixes ("Fixes mergepace:fix-main"), lower case
	partOf []int     // the issues it says it is part of ("Part of #12"): its author's own work on them, not taking them
	fork   bool      // the pull request comes from a fork
	author string    // who opened the pull request (a login on the git host)
	listed bool      // opened by an account listed in agents.authors
	agent  bool      // an agent's pull request (replay.IsAgent or the AgentPull hook)
	opened time.Time // when the pull request was opened, zero if unknown
	holds  string    // for a claim: the task it holds
	// reservedFor: files reserved for this task (addfiles_wait.go,
	// #4977), held for every other task, never for it.
	reservedFor string
	// reservedAfter: the tasks (lower case) the reserved task comes after:
	// the reservation never holds its files against them (#5112).
	reservedAfter []string
	// doneBy is the number of a pull request merged into the default branch
	// that closed every issue this pull request says it closes (doneelsewhere.go):
	// 0 when not. Such a pull request holds no files.
	doneBy int
	// doneIssue is the first issue it says it closes while doneBy is set.
	doneIssue int
	// SetAside is SetAsideNote for an open pull request whose task is set
	// aside after too many review rounds: it holds no files (taskholds.go).
	SetAside string `json:"set_aside,omitempty"`
}

// taskReader is what the router needs, beyond Source, to read one task
// again right before handing it out: whether it is still an open issue
// carrying label and not question (the question label, empty when off),
// assigned to no one and carrying none of held (agents.labels). A Source
// without it is checked by reading the whole task list again.
type taskReader interface {
	ReadyTask(ctx context.Context, owner, name string, number int, label, question string, held []string) (bool, error)
}

// maxTaskChecks caps the single-task reads one next_task makes when the
// tasks it reads keep turning out to be taken away.
const maxTaskChecks = 3

// ownPulls returns the open pull requests that do task (number → head
// branch), so a claim on task by agent isn't blocked by its own pull
// request and the answer can say to push to it. A pull request does task
// when its branch is the task's name, or the open pull requests' list says
// it closes the task ("Fixes #12"), is part of it ("Part of #12", #1137) or
// fixes a Mergepace task ("Fixes mergepace:fix-main"). Nothing more is read
// from the git host. "Part of" counts only here: unlike "Fixes", it doesn't
// take the task (see taken), so the issue's other parts are still handed out.
//
// Only a pull request agent may push to counts (see mayBeOwn): anyone can
// open one and write "Fixes #12" in it, and an agent told to push to its
// branch would push to someone else's repository, someone else's work or the
// default branch. Any other pull request that touches the claimed files
// still blocks the claim.
func ownPulls(snap *snapshot, task, agent string) map[int]string {
	return ownPullsBy(snap, task, agent, "")
}

// ownPullsBy is ownPulls for a claim made with an access key that owner (a
// code host login, from WithOwner) made: a pull request that owner opened
// on any branch of this repository (not a fork, not the default branch)
// counts as the task's own too, whatever the agent's name and whatever
// the branch is called (#6590).
func ownPullsBy(snap *snapshot, task, agent, owner string) map[int]string {
	own := map[int]string{}
	if task == "" {
		return own
	}
	for _, f := range snap.inFlight {
		byOwner := owner != "" && f.author != "" && strings.EqualFold(f.author, owner) && MayOwn(f.fork, f.Branch, snap.branch, false, true)
		if (byOwner || mayBeOwn(snap, f, agent)) && (f.Branch == task || closesTask(f.closes, task) || closesTask(f.partOf, task) || slices.Contains(f.fixes, task)) {
			own[f.PR] = f.Branch
		}
	}
	return own
}

// fixesOpenPull reports whether task already has an open pull request in
// repo: one on a branch of this repository (not a fork, not the default
// branch) whose branch is the task or that says it closes, is part of, or
// fixes it, whoever opened it. A claim on such a task is a fix round for
// that pull request (failing CI, requested changes, checks to report), not
// new work, so the open pull request limit doesn't hold it (#6590): the
// pull requests filling that limit are the ones it would fix. Whether the
// claimer may push to it is ownPulls's question, not this one.
func fixesOpenPull(snap *snapshot, task string) bool {
	if task == "" {
		return false
	}
	for _, f := range snap.inFlight {
		if f.PR == 0 || f.fork || f.Branch == "" || f.Branch == snap.branch {
			continue
		}
		if f.Branch == task || closesTask(f.closes, task) || closesTask(f.partOf, task) || slices.Contains(f.fixes, task) {
			return true
		}
	}
	return false
}

// mayBeOwn reports whether f may be named as agent's task's own pull
// request: a pull request on a known branch in the same repository (not a
// fork), not the default branch, opened by agent's owner or by an account
// listed in agents.authors. An agent branch prefix or a "[bot]" login alone
// isn't enough: anyone with write access can use the prefix, and any app's
// bot can open a pull request, so the claimer would be told to push to
// someone else's work. Such a pull request still blocks the files it
// touches.
func mayBeOwn(snap *snapshot, f InFlight, agent string) bool {
	return f.PR != 0 && MayOwn(f.fork, f.Branch, snap.branch, f.listed, f.author != "" && lease.OwnedBy(agent, f.author))
}

// MayOwn is the rule for a pull request an agent may be told to push to as
// its task's own (mayBeOwn here, and the dispatcher's choice of whom to
// start a builder for): on a known branch of the repository itself (fork
// false), not defaultBranch, and opened by an account listed in
// agents.authors (listed, see ListedAuthor) or by the agent's owner (owned).
func MayOwn(fork bool, branch, defaultBranch string, listed, owned bool) bool {
	return !fork && branch != "" && branch != defaultBranch && (listed || owned)
}

// ListedAuthor reports whether login is an account listed in authors
// (agents.authors), ignoring letter case.
func ListedAuthor(authors []string, login string) bool {
	if login == "" {
		return false
	}
	for _, a := range authors {
		if strings.EqualFold(a, login) {
			return true
		}
	}
	return false
}

// closesTask reports whether task is an issue ("#12") among closes (or any
// list of issue numbers).
func closesTask(closes []int, task string) bool {
	for _, n := range closes {
		if "#"+strconv.Itoa(n) == task {
			return true
		}
	}
	return false
}

// firstOwn is the lowest-numbered of a task's own pull requests, or nil.
func firstOwn(own map[int]string) *OwnPull {
	var first *OwnPull
	for n, b := range own {
		if first == nil || n < first.Number {
			first = &OwnPull{Number: n, Branch: b}
		}
	}
	return first
}

// Task is a unit of work an agent can take.
type Task struct {
	Ref    string `json:"ref"`              // "#12", "LIN-482": one form per source
	Number int    `json:"number,omitempty"` // set only for GitHub issues
	Title  string `json:"title,omitempty"`
	URL    string `json:"url,omitempty"`
	// DoneWhen is what must be true for the task to be done, when its
	// source says.
	DoneWhen string `json:"done_when,omitempty"`
	// Body is what to do, when the task's text is made by Mergepace (the
	// fix-main task); tasks from a source link to their text instead (URL).
	Body string `json:"body,omitempty"`
	// CheckText is the start of the task's text from its source, at most
	// MaxCheckText (CutCheckText), whatever its Paths: taskcheck reads the
	// "(new)" marks, the Done when list and the length from it
	// (Queued.Check). Every task source sets it. Never in JSON. Outside
	// text: only those fields count, and they change no rule.
	CheckText string `json:"-"`
	// Attached are the files its text links to at its platform's own file
	// addresses (attachments design, step 1), names cleaned, and
	// AttachedBy whether who wrote that text can write to the repository.
	// Only the GitHub source sets them yet. Never in JSON: agents are told
	// the names among the task's text, as outside text.
	Attached   []attachments.File `json:"-"`
	AttachedBy attachments.Author `json:"-"`
	Paths      []string           `json:"paths"`
	// Order is when the task was written; older tasks go first.
	Order time.Time `json:"order,omitzero"`
	// Priority is 0 to 3; higher goes first. UrgentPriority is urgent.
	Priority int `json:"priority,omitempty"`
	// SourceName is the TaskSource's Name.
	SourceName string `json:"source_name,omitempty"`
	// Tier is how strong an agent the task needs: "light", "standard" or
	// "strong" (TaskTier, #82). Empty means standard.
	Tier string `json:"tier,omitempty"`
	// after is the tasks this one waits for ("#31"), from its text.
	after []string
	// blocked is the part of after that came from the platform's "blocked
	// by" links (SetBlockedBy), not from an After: line.
	blocked []string
	// afterWait is why the task waits for a ref outside the GitHub issue
	// numbers (markAfterRefs), "" when it doesn't; afterBlockers are the
	// refs in it.
	afterWait     string
	afterBlockers []string
	// afterMany: its After lines name more than MaxAfter tasks, so it
	// waits (afterManyReason) rather than lose the refs past the limit.
	afterMany bool
	// PathsUnread is the entry of the Paths line that could not be read
	// (ParsePathsChecked; every task source sets it): the task is held for
	// a person, not handed out.
	// One whose entry was only dropped (PathsUnread.Dropped) is held only
	// while ideas is decide (needsperson.go).
	PathsUnread PathsUnread `json:"paths_unread,omitempty"`
	// quarantined: the open flaky issue of a quarantined test, handed out
	// first after urgent ones (flaky.go).
	quarantined bool
	// labels are the task's labels, when its source has them; the router
	// sets Tier from them and Paths (TaskTier).
	labels []string
	// securityOK: it carries SecurityLabel and someone with write access
	// added it (trustCheck.securityBy, #1381), so its pull request goes
	// first in the merge line. False whenever that can't be told.
	securityOK bool
	// focus is the place of its focus label (tasks.focus), set by
	// mergeTasks: tasks are sorted further only among those with the same.
	focus int
	// late: a docs or release-notes task, handed out after every other
	// task (teamtasks.go).
	late bool
	// needsPerson: held until a person allows it (needsperson.go).
	needsPerson bool
	// forPerson: its text has the line "For: a person" (forperson.go): no
	// builder is handed it, and it counts as no free work.
	forPerson bool
	// plannerOnly: it counts as a task only because Mergepace wrote it for
	// a planner start (plannertasks.go), so it is held for a person on a
	// risky Paths line whatever the ideas setting says.
	plannerOnly bool
	// plannerUnread: as plannerOnly, but its saved row couldn't be read
	// this time (plannerApproved), so whether it still counts can't be
	// told: it is held for a person whatever its Paths line says, and the
	// next read decides again (fail closed).
	plannerUnread bool
	// textKey is the TextKey of the task's whole text from its source (an
	// issue's body), "" when its source doesn't report it: such a task
	// counts as approved as it is. edited is set when it is held as
	// edited after it was labelled (editedafterlabel.go).
	textKey string
	edited  *editedHold
	// rounds: set aside after this many review rounds; bigMedian: held
	// as too big, its estimate's median over biggest (taskholds.go).
	rounds             int
	bigMedian, biggest int64
	// givenBack: set aside after this many claims given back in a row
	// with no pull request, the newest at givenBackAt (taskholds.go).
	givenBack   int
	givenBackAt time.Time
	// stopped: the set-aside is for runs that stopped (givenBack then
	// counts the stops in a row), not for claims given back.
	stopped bool
	// doneCheck: a builder said the task is already done, and that claim
	// holds it (its state, alreadydone.go).
	doneCheck alreadydone.State
	// updated is when the task's source last changed it (a GitHub issue's
	// updated_at: an edit, a comment, a label), zero when it doesn't say.
	updated time.Time
	// heldBy is who has the task on its source's side, when its source
	// says (a GitHub issue assigned to someone, or carrying one of
	// agents.labels): an assignee's login, or the label (heldByLabel).
	// Such a task counts as taken: it is never handed out (readTasks).
	heldBy      string
	heldByLabel bool
	// waitsPR is the open pull request the task waits for, and waitsFile
	// the file it holds (addfiles_wait.go): add_files refused that file
	// to a claim on the task. 0 when it waits for none.
	waitsPR   int
	waitsFile string
	// reserved are the files kept for the task since its wait ended
	// (addfiles_wait.go, #4977), already in Paths: its claim takes them,
	// and then they are no longer reserved.
	reserved []string
	// reservedSince is when the oldest of them was reserved.
	reservedSince time.Time
	// text is the task's text from its source (an issue's body), at most
	// MaxSuggestText, kept only for a task with no Paths line: Today
	// suggests files from it (SuggestText).
	text string
	// keptPaths: Paths are the ones a person kept on Today (KeepPaths),
	// not a Paths line.
	keptPaths bool
	// keptUnread: whether a person kept paths for it couldn't be read, so
	// it isn't known to have none (NoPathsKnown).
	keptUnread bool
	// pathsWait: waits for a planner to write its Paths (paths_wait.go).
	pathsWait bool
	// ownStart: held for the start asking next_task, tried first;
	// otherStart: held for another start, passed over (starthold.go).
	ownStart, otherStart bool
}

// Labels are the task's labels, when its source has them (a copy): the
// branch naming's own types are chosen from them (settings.Naming).
func (t Task) Labels() []string { return slices.Clone(t.labels) }

// GivenBackAt is when the newest of the claims given back that set the task
// aside was given back (taskholds.go), zero when it isn't set aside for
// them.
func (t Task) GivenBackAt() time.Time {
	if t.givenBack == 0 {
		return time.Time{}
	}
	return t.givenBackAt
}

// UrgentPriority is the priority of an urgent task: for GitHub issues, one
// that also carries the urgent label (config Tasks.UrgentLabel).
const UrgentPriority = 3

// Urgent reports whether the task is marked urgent ("Up next" tags it).
func (t Task) Urgent() bool { return t.Priority >= UrgentPriority }

// Skip explains why a task wasn't handed out.
type Skip struct {
	Task      string   `json:"task"`
	With      string   `json:"with"`
	Conflicts []string `json:"conflicts"`
	// Kind says what holds the task, as data: SkipFiles, SkipAfter,
	// SkipOneAtATime, SkipNeedsPerson, SkipEditedAfterLabel, SkipBudget, SkipReviewRounds,
	// SkipGivenBack or SkipTooBig, empty for any other reason (such as
	// the tier).
	// Blockers are what holds it: the pull request ("#12") or the task
	// holding the files, or the refs waited for.
	Kind     string   `json:"kind,omitempty"`
	Blockers []string `json:"blockers,omitempty"`
	heldKey  string   // SkipNeedsPerson: the held Paths line's PathsKey; SkipEditedAfterLabel: the text's TextKey
	pr       int      // SkipFiles: the open pull request holding the files, 0 for a claim
	// folder and folderOpen: for SkipFolderBusy, the folder at its limit and
	// how many pull requests and claims are open there (folders.go).
	folder     string
	folderOpen int
}

// Kinds of hold in Skip.Kind.
const (
	SkipFiles = "files" // its files clash with work in progress
	SkipAfter = "after" // it waits for another task ("After:")
	SkipDone  = "done"  // a merged pull request already did it (doneelsewhere.go)
)

// HeldNote is one task_held event a Skip calls for: its Detail, and a key
// that stays the same while the same hold lasts (it is recorded once per
// key).
type HeldNote struct {
	Detail, Key string
}

// Held lists the task_held events s calls for: one per blocker for
// SkipFiles and SkipAfter ("files #12", "after #44"), one SkipOneAtATime
// with the file ("one_at_a_time api/openapi.yaml"), one SkipNeedsPerson
// per Paths line the task was held with (a changed line is a new hold),
// one SkipEditedAfterLabel per text held, one SkipBudget ("budget"), and one SkipReviewRounds, SkipGivenBack or
// SkipTooBig;
// none for other skips.
func (s Skip) Held() []HeldNote {
	switch s.Kind {
	case SkipBudget:
		return []HeldNote{{Detail: SkipBudget, Key: SkipBudget}}
	case SkipNeedsPerson:
		return []HeldNote{{Detail: SkipNeedsPerson, Key: SkipNeedsPerson + " " + s.heldKey}}
	case SkipEditedAfterLabel:
		// One per text held: a new edit is a new hold.
		return []HeldNote{{Detail: SkipEditedAfterLabel, Key: SkipEditedAfterLabel + " " + s.heldKey}}
	case SkipReviewRounds, SkipTooBig, SkipGivenBack:
		// One per hold: a task handed out again and set aside again is a
		// new one (its count is part of the key).
		return []HeldNote{{Detail: s.Kind, Key: s.Kind + " " + s.heldKey}}
	case SkipOneAtATime:
		// The code and the file; the same hold lasts while the same pull
		// request changes it.
		if len(s.Conflicts) == 0 {
			return nil
		}
		d := SkipOneAtATime + " " + s.Conflicts[0]
		return []HeldNote{{Detail: d, Key: d + " " + strings.Join(s.Blockers, ",")}}
	case SkipFiles, SkipAfter:
		out := make([]HeldNote, 0, len(s.Blockers))
		for _, b := range s.Blockers {
			out = append(out, HeldNote{Detail: s.Kind + " " + b, Key: s.Kind + " " + b})
		}
		return out
	}
	return nil
}

// afterRefs is the refs a wait text from orderWaits names ("#31, #32",
// "each other: #4, #5", "#44 (can't read it)").
func afterRefs(w string) []string {
	var out []string
	for _, f := range strings.FieldsFunc(w, func(r rune) bool { return r == ',' || r == ' ' || r == ':' }) {
		if issueNumber(f) > 0 && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

// Status values.
const (
	Assigned = "assigned"
	Wait     = "wait"
	Empty    = "empty"
	Conflict = "conflict"
)

// Why codes say why an answer hands out no task. They are the same for
// every agent and every git host: an agent that gets one stops for now
// (docs/design/launch/README.md, "How a run decides to keep going or stop").
const (
	// NoFreeTask: no ready task, or every ready task is taken (or waits for
	// other tasks to be done first).
	NoFreeTask = "no_free_task"
	// FilesInUse: there are free ready tasks, but every one of them changes
	// files already being changed.
	FilesInUse = "files_in_use"
	// PaceReached: the pace target is reached.
	PaceReached = "pace_reached"
	// MainBroken: the default branch's CI is failing and the fix-main task
	// can't be handed out (someone holds it, CI only lost its runners, or
	// main's state isn't read yet). While main is red other tasks are still handed out (only
	// merges wait for the fix), so next_task answers it only while main's
	// state isn't known; claim_task answers it for the fix-main task.
	MainBroken = "main_broken"
	// SettingsUnavailable: the repository's settings at levels haven't been
	// read yet (after a start, or while the database can't be reached), so
	// no new work is handed out until they are (ErrSettingsUnavailable).
	SettingsUnavailable = "settings_unavailable"
)

// ErrSettingsUnavailable is the settings in force for a repository not read
// yet (projects design, "Restarts and database outages"): nothing is handed
// out, claimed or merged on them until they are. An error that is it (with
// errors.Is) says why in its own text.
var ErrSettingsUnavailable = errors.New(SettingsUnavailableReason)

// SettingsUnavailableReason is what next_task, can_merge and the merge rules
// check say while ErrSettingsUnavailable holds.
const SettingsUnavailableReason = "Mergepace is still reading this repository's settings. Ask again in a minute."

// mainBeingFixedReason is the answer to a claim on the fix-main task while
// the default branch's CI is failing and %s holds it. Other work goes on
// while main is red: only merges wait for the fix.
const mainBeingFixedReason = "Tests are failing on main and %s is fixing them. Merges wait for the fix; call next_task for other work."

// Result is the router's answer, in a form agents and people can read.
type Result struct {
	Status string `json:"status"`
	// Why is one of the Why codes when no task was handed out (NoFreeTask,
	// FilesInUse, PaceReached, MainBroken, SettingsUnavailable, or one of
	// the usage limits' UsageCodes). It is empty when a task was
	// assigned or renewed, and for a short wait that none of them fits (the
	// git host couldn't be read just now): try again in a minute.
	Why string `json:"why,omitempty"`
	// Cause says what kept the place from the agent when Why is
	// PaceReached ("" for the pace target itself): for Mergepace's own
	// records, not in the answer (pacecause.go).
	Cause   string         `json:"-"`
	Reason  string         `json:"reason"`
	Task    *Task          `json:"task,omitempty"`
	Lease   *lease.Lease   `json:"lease,omitempty"`
	Pace    *pace.Decision `json:"pace,omitempty"`
	Skipped []Skip         `json:"skipped,omitempty"`
	// Own is the task's own open pull request, when Claim found one: the
	// agent should push to its branch rather than open another.
	Own *OwnPull `json:"own_pull,omitempty"`
	// Unmatched are the task's paths that match no file at the default
	// branch (the Reason says so too).
	Unmatched []string `json:"unmatched_paths,omitempty"`
	// Estimate is the task's usage estimate, when a claim was granted or
	// renewed and estimates are kept (Router.Estimates).
	Estimate *Estimate `json:"estimate,omitempty"`
	// ContinueBranch, when a task is handed out, is the branch an earlier
	// claim pushed its work to without opening the pull request
	// (handoff.go): the agent finishes the work there and opens the pull
	// request from it.
	ContinueBranch string `json:"continue_branch,omitempty"`
	// Past, when a task an earlier run left is handed out, is what the
	// router knows of that run (pastFor); the web side makes the answer's
	// resume note from it.
	Past *interrupted.Past `json:"-"`
	// AlreadyDoneRefused, when a task is handed out, is what a reviewer
	// said when it disagreed that the task was already done
	// (alreadydone.go): outside text, quoted.
	AlreadyDoneRefused string `json:"already_done_refused,omitempty"`
}

// OwnPull is an open pull request that already does the claimed task.
type OwnPull struct {
	Number int    `json:"number"`
	Branch string `json:"branch,omitempty"`
}

func (r *Router) now() time.Time {
	if r.Now != nil {
		return r.Now()
	}
	return time.Now()
}

// cfg is the settings for repo; on an error none may be used. The error
// is a cfgError, never read as a git host error (hostErr).
func (r *Router) cfg(repo string) (config.Config, error) {
	c, err := r.savedCfg(repo)
	if err != nil {
		return c, err
	}
	return r.withTrial(repo, c), nil
}

// savedCfg is cfg without a trial's value laid over it (SavedConfigOf).
func (r *Router) savedCfg(repo string) (config.Config, error) {
	c := r.Config
	if r.ConfigFor != nil {
		var err error
		if c, err = r.ConfigFor(repo); err != nil {
			return config.Config{}, &cfgError{err: err}
		}
	}
	if r.Effective != nil {
		var err error
		if c, err = r.Effective(repo, c); err != nil {
			return config.Config{}, &cfgError{err: err}
		}
	}
	if r.RepoFile != nil {
		c = r.RepoFile(repo, c)
	}
	if r.LauncherLabels != nil {
		c.Agents.Labels = withLabels(c.Agents.Labels, r.LauncherLabels(repo))
	}
	return c, nil
}

// withLabels is have followed by the labels of extra it doesn't have yet
// (compared without regard to case), in a new slice: have is never changed.
func withLabels(have, extra []string) []string {
	if len(extra) == 0 {
		return have
	}
	out := slices.Clone(have)
	for _, l := range extra {
		if !slices.ContainsFunc(out, func(h string) bool { return strings.EqualFold(h, l) }) {
			out = append(out, l)
		}
	}
	return out
}

// cfgError is a failure to tell the settings in force (ConfigFor): it says
// what ConfigFor said, and errors.Is and errors.As see its error.
type cfgError struct{ err error }

func (e *cfgError) Error() string { return e.err.Error() }
func (e *cfgError) Unwrap() error { return e.err }

// TTL is how long a claim lasts unless renewed, by default.
func (r *Router) TTL() time.Duration {
	return time.Duration(r.Config.Leases.TTLMinutes) * time.Minute
}

// ConfigOf is the settings in force for repo (ConfigFor); on an error
// none may be used.
func (r *Router) ConfigOf(repo string) (config.Config, error) { return r.cfg(repo) }

// limits is repo's pace settings.
func (r *Router) limits(repo string) (pace.Limits, error) {
	cfg, err := r.cfg(repo)
	if err != nil {
		return pace.Limits{}, err
	}
	return paceLimits(cfg), nil
}

// paceLimits is cfg's pace settings.
func paceLimits(cfg config.Config) pace.Limits {
	c := cfg.Pace
	return pace.Limits{TargetMergeHours: c.TargetMergeHours, Min: c.MinAgents, Max: c.MaxAgents}
}

// claimTTL is how long a claim lasts under cfg unless renewed.
func claimTTL(cfg config.Config) time.Duration {
	return time.Duration(cfg.Leases.TTLMinutes) * time.Minute
}

// TTLFor is how long a new claim in repo lasts unless renewed; on an
// error no claim may be granted.
func (r *Router) TTLFor(repo string) (time.Duration, error) {
	cfg, err := r.cfg(repo)
	if err != nil {
		return 0, err
	}
	return claimTTL(cfg), nil
}

// RenewTTL is how long claim l in repo lasts from a renewal: repo's claim
// length (TTLFor), or while that can't be read the length l was last given
// (from the last time it was extended, its grant, renewal or the agent
// being seen (lease.Lease.LastNews), to its expiry), never the server's
// own: a claim keeps working while the code host doesn't answer, and its
// length doesn't change on settings that aren't the repository's. Only
// when that length can't be told either (l expired, or no times) the
// server's (TTL).
func (r *Router) RenewTTL(repo string, l lease.Lease) time.Duration {
	if ttl, err := r.TTLFor(repo); err == nil {
		return ttl
	}
	if d := ownTTL(l); d > 0 {
		return d
	}
	return r.TTL()
}

// ownTTL is the length claim l was last given: from the last time it was
// extended (its grant, renewal or the agent being seen) to its expiry; 0
// when that can't be told (l expired, or no times). Seen moves Expires to
// LastSeen+ttl without touching Renewed, so the length runs from the
// latest of the three (lease.Lease.LastNews).
func ownTTL(l lease.Lease) time.Duration {
	from := l.LastNews()
	if d := l.Expires.Sub(from); !from.IsZero() && d > 0 {
		return d
	}
	return 0
}

// NewsTTL is how long each claim in repo lasts from its agent's news
// (lease.Store.SeenEach): repo's claim length (TTLFor), or while that
// can't be read the length the claim was last given (as RenewTTL), so news
// is still recorded and no claim's length changes on settings that aren't
// the repository's. A claim whose own length can't be told either gets
// none, and SeenEach leaves it as it is (never the server's length).
func (r *Router) NewsTTL(repo string) func(lease.Lease) time.Duration {
	if ttl, err := r.TTLFor(repo); err == nil {
		return func(lease.Lease) time.Duration { return ttl }
	}
	return ownTTL
}

// HostError is a failure to read the git host (as opposed to a failure to
// save a claim).
type HostError struct{ Err error }

func (e *HostError) Error() string { return "reading the git host: " + e.Err.Error() }
func (e *HostError) Unwrap() error { return e.Err }

// hostErr marks err as a git host failure, unless it is none or a
// failure to tell the settings in force (cfgError), which is returned as
// it is.
func hostErr(err error) error {
	var ce *cfgError
	if err == nil || errors.As(err, &ce) {
		return err
	}
	return &HostError{Err: err}
}

type holderKey struct{}

// WithHolder says who is asking, for the claims Next and Claim make with
// ctx: "token:<nonce>" for an access key, "shared" for the shared API
// token, "account:<id>" for a connector session (see lease.Lease.Holder).
func WithHolder(ctx context.Context, holder string) context.Context {
	return context.WithValue(ctx, holderKey{}, holder)
}

type programKey struct{}

// WithProgram says which program the asking agent runs ("Codex", "Claude
// Code": the name its sign-in's app registered with, or what its start
// says), for the claims Next and Claim make with ctx (lease.Lease.Program,
// #1800). Outside text: it is cut by agentname.Program here, and only
// shown, never read by a rule, a limit or an approval.
func WithProgram(ctx context.Context, program string) context.Context {
	return context.WithValue(ctx, programKey{}, agentname.Program(program))
}

// WithProgramOf is WithProgram for a program that takes a read to know
// (a start key's start): of is called only when a claim is made, at most
// once per ctx if the caller makes it so (sync.OnceValue), and "" on any
// error.
func WithProgramOf(ctx context.Context, of func() string) context.Context {
	return context.WithValue(ctx, programKey{}, of)
}

// ProgramFrom is the program WithProgram or WithProgramOf put in ctx, cut
// by agentname.Program ("" when none).
func ProgramFrom(ctx context.Context) string {
	switch p := ctx.Value(programKey{}).(type) {
	case string:
		return p
	case func() string:
		return agentname.Program(p())
	}
	return ""
}

// byFrom is who claims with ctx: the holder and program in it.
func byFrom(ctx context.Context) lease.By {
	return lease.By{Holder: HolderFrom(ctx), Program: ProgramFrom(ctx)}
}

type maxTierKey struct{}

// WithMaxTier says the asking agent's tier ("light", "standard" or
// "strong", from the launcher that started it): Next then hands out only
// tasks of that tier or below (#82). No tier (an agent Mergepace didn't
// start): every task, as before.
func WithMaxTier(ctx context.Context, tier string) context.Context {
	return context.WithValue(ctx, maxTierKey{}, tier)
}

// MaxTierFrom is the tier WithMaxTier put in ctx ("" when none).
func MaxTierFrom(ctx context.Context) string {
	t, _ := ctx.Value(maxTierKey{}).(string)
	return t
}

type ownerKey struct{}

// WithOwner says whose access key is asking, for the claims Claim makes
// with ctx: the code host login of whoever made the key (agenttoken.Claims.By).
// A worker or start key's agent name carries no login (worker-<machine>-s-…),
// so without it no pull request counts as its task's own unless its author
// is listed in agents.authors, and a fix for an open pull request is treated
// as new work and held by the open pull request limit (#6590).
func WithOwner(ctx context.Context, login string) context.Context {
	return context.WithValue(ctx, ownerKey{}, login)
}

// OwnerFrom is the login WithOwner put in ctx ("" when none).
func OwnerFrom(ctx context.Context) string {
	o, _ := ctx.Value(ownerKey{}).(string)
	return o
}

// HolderFrom is the holder WithHolder put in ctx ("" when none).
func HolderFrom(ctx context.Context) string {
	h, _ := ctx.Value(holderKey{}).(string)
	return h
}

// mine reports whether l is the asking agent's own claim: its name, and
// not a claim another known holder made under the same name. Two holders
// can each hold a claim under one name; a caller with no holder matches
// both, and gets the first active one (the oldest).
func mine(l lease.Lease, agent, holder string) bool {
	return lease.SameAgent(l.Agent, agent) && l.MayBeHeldBy(holder)
}

// exactly reports whether l is agent's claim made by exactly holder: a
// claim with no holder matches only a caller with no holder (#416). It
// decides whose files are skipped as the caller's own, where the looser
// mine would let a caller ignore the files of another holder's claim under
// its name. Renewing stays on mine: #419 lets the first known holder that
// renews a holder-less claim take it, and a caller with no holder renew.
func exactly(l lease.Lease, agent, holder string) bool {
	return lease.SameAgent(l.Agent, agent) && l.Holder == holder
}
