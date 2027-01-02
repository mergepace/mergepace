package web

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/principles"
)

// The merge rules check: on each open pull request, Mergepace posts a check
// run named CheckName on its head commit: success when the rules allow the
// merge, in progress while it waits (for CI or approvals), failure when the
// rules don't allow it. Made a required check, it holds every merge,
// agents' and people's, to the rules. Webhooks say when to look again.

const (
	checkDelay = 5 * time.Second // a burst of events about one pull request becomes one check
	// A CI run's jobs finish one after another: events from CI (check runs,
	// suites, runs and statuses) wait checkBurst after the latest one, but
	// never more than checkBurstMax after the first, so one burst makes one
	// check and steady CI can't hold a check back for long (#3466).
	checkBurst    = 15 * time.Second
	checkBurstMax = time.Minute
	checkQueued   = 1000 // pull requests waiting for a check, at most
	checkWorkers  = 2
	checkOffFor   = 10 * time.Minute // after GitHub refuses (no Checks permission), wait this long
	checkSameFor  = 10 * time.Minute // an unchanged result isn't posted again within this time
	// Every checkEvery, pull requests whose check is green or waiting are
	// checked again (at most checkSweep of them), so a change no webhook
	// reports (a new alert, a reviewer losing access, a dropped delivery)
	// still reaches the check.
	checkEvery = 15 * time.Minute
	checkSweep = 200
	checkKeep  = 7 * 24 * time.Hour // pull requests are swept for this long after their last post
	// commitPullsFor is how long the open pull requests found for a
	// commit (queueCommitChecks) are kept, so a burst of CI status events
	// on one commit makes one lookup. Kept for at most checkQueued commits.
	commitPullsFor = 10 * time.Minute
)

// commitPulls is what queueCommitChecks found for one commit: the open
// pull requests whose head it is, found at at; busy while the lookup is
// being made (events meanwhile are covered by it: it queues what it finds
// after them).
type commitPulls struct {
	at   time.Time
	prs  []int
	busy bool
}

type waitingLookup struct{ key, repo, sha string }

type checkQueue struct {
	mu      sync.Mutex
	due     map[string]checkJob          // "repo#pr" → when to look
	running map[string]bool              // "repo#pr" → a check is being made now (one at a time)
	off     map[string]time.Time         // lower-case repo → when GitHub refused a check
	last    map[string]postedCheck       // "repo#pr" → what was posted last
	force   *listcache.LRU[string, bool] // "repo#pr" → post the next result even if unchanged (Re-run)
	wake    chan struct{}
	// host is the GitHub adapter revertHost made for hostFor and hostApp, and
	// repoIDs the stable IDs it read (lower-case repo → ID, bounded), so a
	// check post reads no repository first.
	host    codehost.Host
	hostFor *github.Client
	hostApp int64
	repoIDs map[string]string
	// noReporter is set once the "no check reporter" log was written.
	noReporter bool
	lookups    chan struct{}   // finding pull requests for a commit, a few at a time
	listing    map[string]bool // lower-case repo → its open pull requests are being listed
	brakes     int             // brake rechecks running (brakeBackground); they read the git host
	ctx        context.Context // the check loop's; background work stops with it
	fullLog    time.Time       // last "too many waiting" line
	// answers keeps each pull request's latest decision, by repository,
	// so the dispatcher reuses it instead of reading GitHub again (see
	// dispatch.go). Dropped when the pull request or the rules change.
	answers keptAnswers
	// dropped: when each pull request's or head's kept decision was last
	// dropped (dropAnswer, dropHeadAnswers), so a decision that began
	// before the drop isn't kept after it: it may have read CI or reviews
	// as they were (#2758). Bounded by droppedMax.
	dropped keptDrops
	// dispatch holds the dispatcher's other cached reads (dispatch.go).
	dispatch dispatchCache
	// phases: each pull request's last pr_phase recorded ("repo#pr";
	// notePhase in merge.go), bounded by phasesMax.
	phases *listcache.LRU[string, seenPhase]
	// since: when each pull request's conflict and stopped CI were first
	// seen on its head ("repo#pr"; firstSeen). Kept apart from answers,
	// which events drop just before the next decision, so a re-decision
	// doesn't move them. Bounded and swept like answers.
	since map[string]seenSince
	// built: who built each pull request ("repo#pr"; noteBuilders), as
	// its latest decision under Only another person found them. Kept
	// apart from answers, which events drop (a new review among them),
	// so a review can be told apart from its builder's when it arrives.
	// Bounded and swept like answers.
	built map[string]seenBuilt
	// sendBack: each pull request's failing Send-back principles on its
	// head ("repo#pr"; noteSendBack, #3471), as its latest check found
	// them, for the dispatcher's rule 5. Bounded and swept like answers.
	sendBack map[string]keptSendBack
	// mustRead: each pull request's must-read lines on its head
	// ("repo#pr"; keepMustRead, #1228), and mustReadUnread each
	// repository's must-read references that can't be read, as the latest
	// check found them. Bounded like answers.
	mustRead       map[string]keptMustRead
	mustReadUnread map[string][]unreadRef
	// factReads: when a page last had a repository's own facts (its ID,
	// owner and whether it is private) read behind it, and whether that
	// read still runs (factsBehind, taskpage.go). Bounded by
	// visibilityMost.
	factReads map[string]factRead
	// brake is the merge brake's memory (mergebrake.go): use brakeLocked.
	brake brakeState
	// lock, when set (LockChecks), keeps each pull request's check to one
	// server copy at a time.
	lock CheckLock
	// recheckLock, when set (LockRechecks), keeps queueing a repository's
	// pull requests after a settings change to one copy at a time.
	recheckLock RecheckLock
	// yes, when set (KeepMergeYes), keeps the "may merge" results posted
	// in the database; yesAfter is where recheckStaleSaved goes on.
	yes func() MergeYesStore
	// posted keeps what each check last posted across restarts and
	// copies (KeepPostedChecks, #4008); nil without a database.
	posted   func() PostedCheckStore
	yesAfter yesCursor
	// runRefs: the check run made on each commit ("repo@sha"; #2011),
	// used only without a database that keeps them (CheckRunIDStore).
	// Bounded by checkQueued.
	runRefs *listcache.LRU[string, codehost.CheckRef]
	// principles, when set (KeepPrincipleResults), keeps the rule-checked
	// principles' results per head in the database (principlecheck.go).
	principles PrincipleResultStore
	// patternDB, when set (KeepPrinciplePatterns), keeps each
	// repository's code and test patterns in force in the database
	// (principlecheck.go, #3677); patterns is the last ones read or saved
	// here (lower-case repo), used when the database can't be read, and
	// the only copy without one. Bounded by patternsMost.
	patternDB PrinciplePatternStore
	patterns  map[string]principles.Patterns
	// visible: whether each repository is private, as last read or sent
	// by a webhook (lower-case repo → answer), so the merge check asks the
	// code host only when it isn't known (principlecheck.go; bounded).
	visible map[string]repoVisibility
	// visibleDB, when set (KeepVisibility), saves each answer in the
	// database for what pages say (#1756); the checks never read it.
	visibleDB VisibilityStore
	// sweepPos: where the open pull request sweep starts in a repository
	// it cut off last round (lower-case repo → index into its agent pull
	// requests); sweepFails: how it backs off agent pull requests whose
	// check keeps failing (lower-case repo → pull request). Both bounded
	// (sweepOpenPulls).
	// Not saved: starting again from 0 is safe (sweepDue skips repositories
	// that aren't due), and a saved position could go stale (#5036).
	sweepPos   map[string]int
	sweepFails map[string]map[int]sweepFail
	// paces: what the sweep knows of each repository's pace (lower-case
	// repo; paceEvery), bounded by repoSweepMax. events: when each pull
	// request last had an event ("repo#pr"), so the sweep skips one checked
	// since (sweepDue); bounded by repoSweepMax.
	paces  map[string]*repoSweep
	events map[string]time.Time
	// ciDone: when CI last said it finished on each pull request ("repo#pr";
	// a completed check run, suite or workflow run), so a check that still
	// waits for CI after it is decided again soon (ciDoneRecheck) instead
	// of after ciWaitRecheck: GitHub can show the finished run a moment
	// after its event (#4). Made on first use (noteCIDone).
	ciDone *listcache.LRU[string, time.Time]
	// limited: when each pull request's check, refused by the code host's
	// rate limit, goes on ("repo#pr"; waitLimit, #2011): until then no
	// event, sweep or recheck brings it sooner. Made on first use.
	limited *listcache.LRU[string, time.Time]
	// facts, when set (KeepSweepFacts), keeps the sweep's facts in the
	// database, so a new server copy or a restart starts from them (#3697):
	// sweepfacts below.
	facts sweepFacts
	// commits: the open pull requests found for each commit lately
	// (lower-case repo + "@" + head SHA; queueCommitChecks), kept for
	// commitPullsFor, at most checkQueued.
	commits map[string]commitPulls
	// waiting: commits whose lookup found every slot busy, in order, one
	// per commit, at most checkQueued (waitLookupLocked).
	waiting []waitingLookup
	// looping: StartChecks is running, so queued checks run here; ran is
	// closed (and replaced) each time one of them ends, waking those
	// waiting for theirs (waitChecked).
	looping bool
	ran     chan struct{}
	// Requests mode (CheckJobs, below): timers is when the queue
	// job's looks last ran; queueNext when this copy last asked for the
	// queue job to run (so a burst of events wakes it once); savedAt when
	// the saved results were last looked at for older settings;
	// sweepWoke: when this copy last woke a lower-case repository's sweep
	// job (a burst of events wakes it once; bounded by repoSweepMax; the oldest of the busiest organization goes first). It
	// only thins the wakes: whether the job had stopped is read from its
	// saved row by the wake itself, so any copy can bring it back.
	timers    checkTimers
	timersSet bool
	queueNext time.Time
	savedAt   time.Time
	sweepWoke *listcache.LRU[string, time.Time]
	// started counts the checks queued at start (queueStartupCheck), so
	// each gets its own time.
	started int
}

// CheckLock takes the lock of pull request pr's merge rules check without
// waiting, across server copies (#920): ok is false when another copy is
// checking it now; err when that can't be told (the database can't be
// reached). unlock lets go of it.
type CheckLock func(ctx context.Context, repo string, pr int) (unlock func(), ok bool, err error)

// LockChecks makes each pull request's check run on one server copy at a
// time, so a result is posted, and a merge tried, once. Call it before
// StartChecks. Without it (one copy, no database) every check runs.
func (s *Server) LockChecks(lock CheckLock) {
	q := s.queue()
	q.mu.Lock()
	q.lock = lock
	q.mu.Unlock()
}

// checkBusyRetry is how long a check waits when another server copy is
// checking the same pull request: it then decides again, since the event
// it was queued for may be newer than the other copy's.
const checkBusyRetry = 15 * time.Second

// checkLocked takes j's check lock (LockChecks). ok is false when another
// copy is checking it now. When whether one is can't be told (the database
// is down), the check runs: a result posted twice is the same result, and
// a merge is only of the exact commit, which the code host refuses twice.
func (s *Server) checkLocked(ctx context.Context, j checkJob) (unlock func(), ok bool) {
	q := s.queue()
	q.mu.Lock()
	lock := q.lock
	q.mu.Unlock()
	if lock == nil {
		return func() {}, true
	}
	unlock, ok, err := lock(ctx, j.repo, j.pr)
	switch {
	case err != nil:
		s.Log.Debug("merge check: couldn't tell whether another server copy is checking it; checking here", "repo", j.repo, "pr", j.pr, "err", err)
		return func() {}, true
	case !ok:
		return nil, false
	}
	return unlock, true
}

// seenSince is when a pull request's conflict and stopped CI were first
// seen on head (zero: not now), and when it was last updated.
type seenSince struct {
	head      string
	conflict  time.Time
	ciStopped time.Time
	allowed   time.Time // the rules first allowed it on this head
	at        time.Time
}

// builtFor is who a decision under Only another person found built a pull
// request (prBuildersOf): their logins (lowercased) and account IDs, the
// repository it was made for (readRepoID's key: one made again under the
// same name is another) and the head it was made on.
type builtFor struct {
	repoID string
	head   string
	logins map[string]bool
	ids    map[int64]bool
}

// seenBuilt is builtFor and when the decision that found them was made.
type seenBuilt struct {
	builtFor
	at time.Time
}

// reviewOn is a review's commit (its first characters at least, as review
// events keep it) and when it was recorded.
type reviewOn struct {
	commit string
	at     time.Time
}

type checkJob struct {
	repo  string
	pr    int
	at    time.Time
	tries int       // failed attempts so far, for backoff
	first time.Time // when the job was first queued (kept while it waits), to cap a burst's wait
	event bool      // queued for a real event (putFrom), kept when passed to the leader (leader.go)
}

type postedCheck struct {
	repo   string
	pr     int
	head   string // the commit it was posted on
	key    string // head + status + conclusion + title
	status string // what was posted: success, failure, in_progress
	// settings is the chain of settings versions the posted result was
	// decided with (mergeAnswer.settingsKey; "" while levels aren't read).
	settings string
	at       time.Time
	// decided is when a check here last decided this result on head,
	// posted or found unchanged (so not posted again); zero when not known
	// (a result read back from the database). The open pull request sweep
	// skips a pull request decided on its head within half a round.
	decided time.Time
	// ciSince: since when the check has waited for CI on head (Waiting
	// for CI to finish, or no CI checks yet), as first decided here; zero
	// when it doesn't wait for CI. Such a check waits for an event that
	// may never come (a delivery lost in a restart, or a read made just
	// before GitHub showed the finished run), so it is decided again once
	// no event or check came for ciWaitEvery (recheckCIWaits, #3622).
	ciSince time.Time
	// saved: read back from the database, not posted by this copy. A saved
	// row with the same result counts as unchanged for as long as it is
	// kept, not only checkSameFor (#4029).
	saved bool
}

// ciWaitRecheck is how long a check waiting for CI may go with no event
// and no check before it is decided again, while it has waited less than
// an hour: a lost "CI finished" never holds a pull request longer.
const ciWaitRecheck = 10 * time.Minute

// ciDoneRecheck is how long a check still waiting for CI after CI said it
// finished may go with no event and no check before it is decided again,
// for ciWaitRecheck after that event (#4): the read right after a
// "completed" event can still see the run in progress, and no later event
// may come to correct it.
const ciDoneRecheck = 2 * time.Minute

// ciDoneFor is how long after CI said it finished a check still waiting for
// CI is followed up every ciDoneRecheck. A suite queued with no check runs
// (an app that builds nothing on this push) counts as running for ten
// minutes after it was made, before CI finished, and no event ends it, so
// the follow-ups last that long and one more (#4).
const ciDoneFor = 10*time.Minute + ciDoneRecheck

// ciWaitScan is how often StartChecks looks for checks waiting for CI that
// are due again (recheckCIWaits): a look through memory, no reads.
const ciWaitScan = time.Minute

// ciWaitEvery is how long a check that has waited for CI for waited may
// go with no event or check before it is decided again: ciWaitRecheck for
// the first hour, then every 30 minutes, then every 3 hours (CI that
// doesn't start for hours isn't read every few minutes).
func ciWaitEvery(waited time.Duration) time.Duration {
	switch {
	case waited < time.Hour:
		return ciWaitRecheck
	case waited < 6*time.Hour:
		return 30 * time.Minute
	}
	return sweepBackstop
}

// quietFor is how long l, a pull request's last check, may stand with no
// event before the sweeps check it again: ciWaitEvery while it waits for
// CI, sweepBackstop otherwise.
func (l postedCheck) quietFor(now time.Time) time.Duration {
	if l.ciSince.IsZero() {
		return sweepBackstop
	}
	return ciWaitEvery(now.Sub(l.ciSince))
}

// checkedAt is when l was last decided here (or posted, when that isn't
// known).
func (l postedCheck) checkedAt() time.Time {
	if l.decided.IsZero() {
		return l.at
	}
	return l.decided
}

// After a change that can change merge decisions (docs/design/projects
// /README.md, "After a change: recheck open pull requests"): first every
// "may merge" result this copy posted in scope is changed to "in progress"
// (one write each, nothing read), so nothing merges on an old "yes"; then
// every open pull request there is queued for the check again. The
// database queue (levels.Rechecker) calls RecheckRepos on the copy that
// saved the change, and on any copy for what was left. Each "may merge"
// result is saved in the database before it is posted (KeepMergeYes), so
// the hold finds those posted by any copy, before a restart included. A
// result decided on an older chain of settings versions (one in flight
// during the change) is held and rechecked too: each copy looks at its own
// every recheckStaleEvery (recheckStale), and through the saved ones every
// recheckSavedEvery (recheckStaleSaved).

// rulesChangedTitle is a held result's title (checkmsg.RulesChanged).
var rulesChangedTitle = checkmsg.RulesChanged.Title()

// recheckStaleEvery is how often each copy looks for its own "may merge"
// results decided on settings older than those in force: as often as it
// reads the settings version (levelsCheckEvery).
const recheckStaleEvery = levelsCheckEvery

// holdTries is how many times one hold is posted before the recheck is
// left for later (each wait the check's backoff).
const holdTries = 3

// RecheckLock takes the lock of repo's recheck without waiting, across
// server copies: ok is false when another copy is queueing it now; err
// when that can't be told.
type RecheckLock func(ctx context.Context, repo string) (unlock func(), ok bool, err error)

// checkRefused reports whether the code host refused Mergepace's check
// (codehost.RefusedError: the permission isn't accepted), as opposed to a
// gone repository or a rate limit, which are tried again.
func checkRefused(err error) bool {
	var re *codehost.RefusedError
	return errors.As(err, &re)
}

// maxRepoIDs bounds the repository IDs kept for check posts.
const maxRepoIDs = 10000

// checkReporter is the core's code host as a codehost.CheckReporter. ok is
// false for a host that can't report a check (or none): nothing is posted,
// and it is logged once.
func (s *Server) checkReporter() (codehost.CheckReporter, bool) {
	if h := s.revertHost(); h != nil {
		if r, ok := h.(codehost.CheckReporter); ok {
			return r, true
		}
	}
	q := s.queue()
	q.mu.Lock()
	first := !q.noReporter
	q.noReporter = true
	q.mu.Unlock()
	if first {
		s.Log.Warn("merge check: this code host can't take Mergepace's check, so none is posted")
	}
	return nil, false
}

// checkRepoID is repo's stable ID on the code host, read once and kept.
func (s *Server) checkRepoID(ctx context.Context, repo string, fresh bool) (string, error) {
	h := s.revertHost()
	if h == nil {
		return "", codehost.ErrUnsupported
	}
	key := strings.ToLower(repo)
	q := s.queue()
	q.mu.Lock()
	if fresh {
		delete(q.repoIDs, key)
	}
	id, ok := q.repoIDs[key]
	q.mu.Unlock()
	if ok {
		return id, nil
	}
	info, err := h.Repo(ctx, repo)
	if err != nil {
		return "", err
	}
	q.mu.Lock()
	if q.repoIDs == nil || len(q.repoIDs) >= maxRepoIDs {
		q.repoIDs = map[string]string{}
	}
	q.repoIDs[key] = info.ID
	q.mu.Unlock()
	return info.ID, nil
}

// checkOf turns the check run the core decided into the host-neutral check.
// A state it doesn't know is a failure (fail closed).
func checkOf(run github.CheckRun, fresh bool) codehost.Check {
	c := codehost.Check{Title: run.Output.Title, Summary: run.Output.Summary, URL: run.DetailsURL, Fresh: fresh}
	switch {
	case run.Status == "in_progress" && run.Conclusion == "":
		c.State = codehost.CheckPending
	case run.Status == "completed" && run.Conclusion == "success":
		c.State = codehost.CheckPass
	case run.Status == "completed" && run.Conclusion == "neutral":
		c.State = codehost.CheckNeutral
	default:
		c.State = codehost.CheckFail
	}
	return c
}

// postMergeCheck posts run, the merge check on run.HeadSHA of repo, through
// the code host's CheckReporter, as a "merge check" call of the highest
// priority. codehost.ErrUnsupported when the host can't take it; a gone
// repository is codehost.ErrNotFound, a refused check a RefusedError.
func (s *Server) postMergeCheck(ctx context.Context, repo string, run github.CheckRun, fresh bool) error {
	_, err := s.postMergeCheckPrevious(ctx, repo, run, fresh)
	return err
}

// postMergeCheckPrevious is postMergeCheck that also says what the check
// said before ("" when the host didn't say). With fresh set it is a plain
// write: no earlier check is looked for, so none is told.
func (s *Server) postMergeCheckPrevious(ctx context.Context, repo string, run github.CheckRun, fresh bool) (string, error) {
	ctx = integration.WithPriority(integration.WithCaller(ctx, "merge check"), integration.Urgent)
	c := checkOf(run, fresh)
	if acts, elsewhere, err := actsElsewhere(s, repo); elsewhere {
		if err == nil {
			err = acts.ReportCheck(ctx, run.HeadSHA, c)
		}
		return "", err
	}
	rep, ok := s.checkReporter()
	if !ok {
		return "", codehost.ErrUnsupported
	}
	for reread := false; ; reread = true {
		id, err := s.checkRepoID(ctx, repo, reread)
		if err != nil {
			return "", err
		}
		var prev codehost.CheckState
		if br, ok := rep.(codehost.CheckByRef); ok {
			prev, err = reportByRef(ctx, s, br, repo, id, run.HeadSHA, c)
		} else if cp, ok := rep.(codehost.CheckPrevious); ok {
			prev, err = cp.ReportCheckPrevious(ctx, id, run.HeadSHA, c)
		} else {
			err = rep.ReportCheck(ctx, id, run.HeadSHA, c)
		}
		if errors.Is(err, codehost.ErrNotFound) && !reread {
			continue // the kept ID may be stale: read it once more before calling it gone
		}
		return runWord(prev), err
	}
}

// runWord is a check state in the words postedCheck keeps ("success"...).
func runWord(c codehost.CheckState) string {
	switch c {
	case codehost.CheckPass:
		return "success"
	case codehost.CheckFail:
		return "failure"
	case codehost.CheckNeutral:
		return "neutral"
	case codehost.CheckPending:
		return "in_progress"
	}
	return ""
}
