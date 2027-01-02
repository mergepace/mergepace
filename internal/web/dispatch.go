package web

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/recovery"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
)

// The facts the dispatcher decides from (dispatch.RepoFacts), gathered
// from what Mergepace already keeps: the router's cached view, the claims,
// the event log and the merge rules check's latest decisions. New reads of
// the git host are few and bounded. Design: docs/design/launch/README.md
// ("When Mergepace starts an agent").

const (
	// dispatchMaxPulls is the most open agent pull requests looked at per
	// run (newest first), and, as its own cap, the most people's pull
	// requests waiting for a reviewer agent (#4044).
	dispatchMaxPulls = 50
	// dispatchFreshFor is how long a decision the dispatcher made itself
	// is used when the merge rules check isn't running (with the check on,
	// the check keeps it current; see prDecision).
	dispatchFreshFor = checkEvery
	// dispatchDecides is how many pull requests without a fresh decision
	// get one per run when the merge rules check isn't running (each costs
	// many reads); the others wait for the next run.
	dispatchDecides = 5
	// dispatchMergedFor is how long the git host's last merge is reused
	// when the event log has none.
	dispatchMergedFor = 10 * time.Minute
	// dispatchSeenMax bounds the cached review reads.
	dispatchSeenMax = 5000
	// dispatchSeenFor is how long a cached review read is trusted when the
	// pull request's update time hasn't moved. GitHub's update time has
	// one-second steps and can lag a new comment, so a verdict written
	// right after a read could otherwise stay unseen for good. Reads are
	// made at different times, so they expire at different times too.
	dispatchSeenFor = 10 * time.Minute
	// dispatchCappedFor is how long a reading kept while the outsiders'
	// lookups had run out (reviewSeen.capped) is trusted: shorter than
	// dispatchSeenFor, so it is read again while the readings that used up
	// the lookups are still kept, and its outsider is looked up then. With
	// the same life they would all expire together and be read again in
	// the same order, and that outsider would never be looked up (#2326).
	dispatchCappedFor = 2 * time.Minute
	// dispatchWriterChecks bounds the permission lookups per run, for
	// review verdicts written as comments.
	dispatchWriterChecks = 10
	// dispatchContributorChecks is the part of dispatchWriterChecks that
	// people GitHub lists only as contributors may use (not the pull
	// request's author or an agent account): anyone who ever
	// committed here is a contributor, and anyone at all can comment, so
	// many of them can't use up the lookups before the verdicts that
	// matter are checked (#776).
	//
	// The rest is shared: the pull request's author and the agent accounts
	// (checked first, one lookup per account and run, so few) and the
	// owner, organization members and collaborators (writerListed). So
	// listed people always keep at least dispatchWriterChecks -
	// dispatchContributorChecks lookups, less one per agent account
	// looked up (TestRepoFactsListedKeepTheirShare).
	dispatchContributorChecks = 5
	// dispatchOutsiderChecks bounds, apart from dispatchWriterChecks, the
	// lookups per run for requests for changes from people GitHub lists as
	// none of the repository's (writerOutsider, #2046). They have their own
	// count so that, across all the run's pull requests, they never take
	// a lookup listed people or contributors had before outsiders were
	// looked up at all. Past it, a reading that would lift a hold keeps
	// the last answer (commentsOutsidersUnchecked).
	dispatchOutsiderChecks = 5
	// dispatchUnknownChecks bounds, apart from the others, the lookups per
	// run for verdicts from people whose association GitHub didn't send or
	// Mergepace doesn't know (writerUnknown). They are looked up after
	// contributors (commentVerdict), so they can't crowd out a contributor
	// writer's request, and with a count of their own, so contributors
	// can't crowd out theirs either (#2326). GitHub sends an association
	// for nearly every comment, so this is rarely used.
	dispatchUnknownChecks = 5
	// dispatchOutsidersKeptFor is how long an outsider found, by a
	// lookup, not to write is kept for the head their request for changes
	// is on (reviewSeen.cleared), and dispatchOutsidersKept how many are
	// kept per head. The answer stands without a new lookup only while a
	// reading would on its own (dispatchSeenFor) and nobody has written on
	// the pull request since; after that it only orders the lookups: those
	// never looked up first, then the oldest answers. So a head with more
	// outsiders' requests than one run can look up gets through them over
	// a few readings, instead of looking up the same newest ones every
	// time and staying held for good (#2326).
	dispatchOutsidersKeptFor = time.Hour
	dispatchOutsidersKept    = 100
	// dispatchCIRereads is how many failing heads have their CI read again
	// per run, at most, looking for the one a fixer would be started for
	// (#910); reading stops at the first that still fails.
	dispatchCIRereads = 5
	// dispatchPendingReads is how many pull requests whose tests are
	// still running have their checks read per run, at most, to tell one
	// that waits only for another app's check (readOtherAppsPending,
	// #1733); dispatchPendingReread is how long a head read that way isn't
	// read again when nothing was found.
	dispatchPendingReads  = 5
	dispatchPendingReread = 10 * time.Minute
)

// reviewReader and pullGetter are what the dispatcher needs from the
// router's source beyond route.Source. A source without them reports no
// requested changes, and names a pull request's task by its branch.
type reviewReader interface {
	ChangeReviews(ctx context.Context, owner, name string, number int) ([]codehost.Review, error)
}

// ciReader reads a head's CI again just before a fixer is started for it:
// the kept failing decision can be minutes old, and CI may have been run
// again since (#910). It reads it as merge decisions do (CommitCIFor), so
// a success status from the pull request's author, an agent or anyone who
// made one of its commits (#2326) doesn't hide a failure from the fixer
// (#1755). A source without it starts from the kept decision.
type ciReader interface {
	CommitCIFor(ctx context.Context, owner, name, sha, skip string, skipApp int64, base string, untrusted []string, trusted []config.TrustedStatus) (github.CI, error)
	HeadRuns(ctx context.Context, owner, name, sha string) (github.ActionsRuns, error)
}

// commitPeopleReader is a git host that names a commit's author and
// committer (github.Client.CommitPeople), whose statuses don't count when
// ciStillFailing reads a head's CI again. Without it, only the pull
// request's author and the agent accounts are left out.
type commitPeopleReader interface {
	CommitPeople(ctx context.Context, owner, name, sha string) (author, committer string, err error)
}

// cleanupReader is a git host that can tell CI that failed only in a
// clean-up step (github.Client.CleanupOnly), from the head's CI and runs
// as ciReader read them. Without it, failing CI is always a failure to
// fix.
type cleanupReader interface {
	CleanupOnly(ctx context.Context, owner, name string, ci github.CI, runs github.ActionsRuns) (bool, error)
}

// noRunnerReader is a git host that can tell CI that failed only because
// its jobs never got a runner (github.Client.NoRunner).
type noRunnerReader interface {
	NoRunner(ctx context.Context, owner, name string, ci github.CI, runs github.ActionsRuns) (bool, error)
}

// otherAppReader is a git host that can tell CI that failed only in
// checks from other apps that aren't required (github.Client.OtherAppsOnly):
// a website preview, a linter app. A builder can't fix those.
type otherAppReader interface {
	OtherAppsOnly(ctx context.Context, owner, name string, pr int, ci github.CI) (string, error)
}

// otherAppPendingReader is a git host that can tell a head whose own CI
// finished while checks from other apps that aren't required still run
// (github.Client.OtherAppsPending).
type otherAppPendingReader interface {
	OtherAppsPending(ctx context.Context, owner, name string, pr int, sha, skip string, skipApp int64) (string, time.Time, error)
}

// What a head's failing CI needs instead of a fix (ciStillFailing,
// noteCleanup): a re-run after a failed clean-up step, a person to fix
// the runner or billing because no job got a runner, or a person to look
// at a check from another app that isn't required (#1365).
const (
	needsNothing = ""
	cleanupStep  = "cleanup"
	noRunner     = "no_runner"
	otherApp     = "other_app"
)

// What the dispatcher last read of a head whose tests are still running
// (readOtherAppsPending), kept with the same marks: only checks from
// other apps still run (otherAppPending, since the head's own CI
// finished), or read and nothing like that found (pendingNone). Neither
// is a failure: cleanupHead gives needsNothing for them.
const (
	otherAppPending = "other_app_pending"
	pendingNone     = "pending_none"
)

type pullGetter interface {
	GetPull(ctx context.Context, owner, name string, number int) (github.PullDetail, error)
}

// commentReader is what the dispatcher needs to read review verdicts
// written as comments ("Review on <sha>: Request changes"). A source
// without it counts reviews only.
type commentReader interface {
	ChangeNotes(ctx context.Context, owner, name string, number int) ([]codehost.Note, error)
	Permission(ctx context.Context, owner, name, login string) (string, int64, error)
}

// The router's source is asked whether it has these reads; a type that
// stopped matching would only turn them off, so it fails to build here.
var (
	_ reviewReader  = (*github.Client)(nil)
	_ commentReader = (*github.Client)(nil)
)

// writerChecks remembers, for one run of one repository, who may write to
// it, and counts the permission lookups so a run makes at most
// dispatchWriterChecks of them, and at most dispatchContributorChecks for
// contributors, plus at most dispatchUnknownChecks for an association not
// known and dispatchOutsiderChecks for outsiders.
type writerChecks struct {
	known        map[string]bool // lower-case login → may write
	n            int             // lookups made, outsiders' left out
	contributors int             // of them, for writerContributor
	unknowns     int             // lookups for writerUnknown, counted apart
	outsiders    int             // lookups for writerOutsider, counted apart
	authors      []string        // the repository's agent accounts (agents.authors)
}

// newWriterChecks starts the checks for one run; authors are the
// repository's agent accounts (agents.authors).
func newWriterChecks(authors ...string) *writerChecks {
	return &writerChecks{known: map[string]bool{}, authors: authors}
}

// writerKind is what a comment's author is to the repository before any
// permission lookup.
type writerKind int

const (
	writerNone        writerKind = iota // a bot or no login: skipped
	writerOwn                           // the pull request's author or an agent account
	writerListed                        // owner, organization member or collaborator
	writerContributor                   // listed only as a contributor
	writerUnknown                       // an association not sent or not known (codehost.StandingUnknown): looked up after contributors
	writerOutsider                      // listed as none of these (match.Outsider): only a request for changes is looked up, last
)

// mayHaveWritten screens a comment's author before any permission lookup:
// never a bot, and otherwise the pull request's author or one of the agent
// accounts (agents.authors) (writerOwn), or by the author association
// (codehost.Standing, as the merge rules read it):
// someone GitHub lists as the repository's owner, an organization member
// or a collaborator (writerListed), a contributor (writerContributor), an
// association not sent or not known (writerUnknown), or an outsider
// (writerOutsider).
// The permission lookup decides; this only spares lookups and orders them.
//
// CONTRIBUTOR counts because GitHub shows a member whose organization
// membership is private as a contributor to tokens that can't see private
// memberships, such as the GitHub App's: without it, every verdict written
// from such an account (often the owner's, which agents and their reviewer
// share) was skipped, so no builder was ever started to fix a review (#524).
// Anyone who ever committed here is a contributor, so their lookups have
// their own, smaller cap (dispatchContributorChecks). An association not
// sent or not known has a cap of its own (dispatchUnknownChecks) and is
// looked up after contributors (commentVerdict), so neither can crowd out
// the other's writer's request on the same pull request. Someone GitHub lists
// as none of these (NONE, FIRST_TIMER …) has never committed here: their
// approving verdicts are skipped, but a writer can show as one (#524), so
// their requests for changes are looked up after everyone else's
// (commentVerdict, #2046), within their own cap (dispatchOutsiderChecks).
//
// The pull request's author and the agent accounts count, as in "Changes
// asked" in docs/design/stats ("The phase of an open pull request"): agents
// and their reviewer often share the owner's account, and a verdict here
// only decides whether a builder is started to fix a review; it never lets
// anything merge. Their comments are checked first (commentVerdict).
func (w *writerChecks) mayHaveWritten(c codehost.Note, prAuthor string) writerKind {
	l := strings.ToLower(c.Login)
	if l == "" || strings.HasSuffix(l, "[bot]") {
		return writerNone
	}
	if strings.EqualFold(c.Login, prAuthor) {
		return writerOwn
	}
	for _, a := range w.authors {
		if strings.EqualFold(a, c.Login) {
			return writerOwn
		}
	}
	switch c.Standing {
	case codehost.StandingListed:
		return writerListed
	case codehost.StandingContributor:
		return writerContributor
	case codehost.StandingOutsider:
		return writerOutsider
	}
	return writerUnknown
}

// mayWrite says whether c's author, of kind k, may write to the
// repository, looking it up once per run. ranOut is true when the lookup
// was needed but the run's lookups (for k) are used up.
func (w *writerChecks) mayWrite(ctx context.Context, reader commentReader, owner, name string, c codehost.Note, k writerKind) (ok, ranOut bool, err error) {
	key := strings.ToLower(c.Login)
	if ok, seen := w.known[key]; seen {
		return ok, false, nil
	}
	switch {
	case k == writerOutsider:
		// Counted apart, so outsiders never use up the lookups the
		// others had (#2046).
		if w.outsiders >= dispatchOutsiderChecks {
			return false, true, nil
		}
		w.outsiders++
	case k == writerUnknown:
		// Counted apart too, so contributors can't crowd them out
		// (#2326).
		if w.unknowns >= dispatchUnknownChecks {
			return false, true, nil
		}
		w.unknowns++
	case w.n >= dispatchWriterChecks || (k == writerContributor && w.contributors >= dispatchContributorChecks):
		return false, true, nil
	default:
		w.n++
		if k == writerContributor {
			w.contributors++
		}
	}
	perm, _, err := reader.Permission(ctx, owner, name, c.Login)
	if err != nil {
		return false, false, err
	}
	ok = perm == "admin" || perm == "maintain" || perm == "write"
	w.known[key] = ok
	return ok, false, nil
}

// seenOwner is the group of a mark's key for the bounded marks: the
// repository's owner, lower case. A key starts with the repository
// ("owner/name"), then "#pr", "\x00sha" or nothing.
func seenOwner(key string) string {
	if i := strings.IndexAny(key, "#\x00"); i >= 0 {
		key = key[:i]
	}
	owner, _, _ := strings.Cut(key, "/")
	return strings.ToLower(owner)
}

// seenMarks is a bounded map of the dispatcher's marks: at most
// dispatchSeenMax entries, and when it is full the organization with the
// most entries gives up its oldest, never another organization's. The
// zero value is ready to use. Used under checkQueue.mu.
type seenMarks[V any] struct{ lru *listcache.LRU[string, V] }

func (m *seenMarks[V]) get(key string) (V, bool) {
	if m.lru == nil {
		var zero V
		return zero, false
	}
	return m.lru.Get(key)
}

func (m *seenMarks[V]) put(key string, v V) {
	if m.lru == nil {
		m.lru = listcache.NewLRU[string, V](dispatchSeenMax, dispatchSeenMax, seenOwner)
	}
	m.lru.Put(key, v)
}

func (m *seenMarks[V]) del(key string) {
	if m.lru != nil {
		m.lru.Delete(key)
	}
}

// deleteFunc removes every mark whose key del reports true for.
func (m *seenMarks[V]) deleteFunc(del func(string) bool) {
	if m.lru != nil {
		m.lru.DeleteFunc(del)
	}
}

func (m *seenMarks[V]) len() int {
	if m.lru == nil {
		return 0
	}
	return m.lru.Len()
}

// dispatchCache keeps the dispatcher's reads (under checkQueue.mu).
type dispatchCache struct {
	// seen: "repo#pr" → the review read for one head and update time.
	seen seenMarks[reviewSeen]
	// merged: lower-case repo → the last merge read from the git host.
	merged seenMarks[mergedSeen]
	// tasks: "repo#pr" → the task of a pull request whose CI failed, read
	// for one head, so a red pull request is read once, not on every run.
	tasks seenMarks[taskSeen]
	// empty: "repo#pr" → whether the head's changed-files count was 0, read
	// once per head (noChangesPRs), so a pull request is read once, not on
	// every run. Bounded by dispatchSeenMax.
	empty seenMarks[emptySeen]
	// cleanup: "repo#pr" → the head whose CI failed only in a clean-up
	// step, as ciStillFailing last read it, so the Stuck page shows it
	// without reading anything (cleanupHead). Bounded by dispatchSeenMax.
	cleanup seenMarks[cleanupMark]
	// ciRead: "repo#pr" → the head whose failing CI the dispatcher last
	// read, and when (noteCIRead), so a "Tests failed" for that head stops
	// waiting (ciRedHeld). Kept in memory only: after a restart the hold
	// applies in full. Bounded by dispatchSeenMax.
	ciRead seenMarks[ciReadMark]
	// orgRefused: lower-case repositories its organization's cap of
	// repositories refused at their last run → the refusal's words, so it
	// is logged once, not on every run (noteOrgRefused), and the Overview
	// says why nothing starts (orgRefusal). Bounded by dispatchSeenMax.
	orgRefused map[string]string
	// orgNear: the Setup page's list of organizations near this server's
	// caps as last counted, and when (orgsNearCaps), so the server-wide
	// count runs once a minute per copy, not on every view.
	orgNear     []string
	orgNearAt   time.Time
	orgNearRead bool
	// followUps: "repo#pr" → the follow-ups last saved for it, per source
	// (collectFollowUps), so an unchanged list isn't saved again on every
	// run. Bounded by dispatchSeenMax.
	followUps seenMarks[followUpSeen]
	// failed: "repo\x00sha" → the jobs that failed on that commit, with
	// their failing tests (failedJobs), and when they were read, so while
	// main is red a pull request waiting for main to be fixed, and main's
	// own failures, are read at most once each dispatchFailedReread, not
	// on every run (#4738). Bounded by dispatchSeenMax.
	failed seenMarks[failedMark]
}

// failedMark is the failed jobs read for one commit, and when.
type failedMark struct {
	jobs []dispatch.FailedJob
	at   time.Time
}

// dispatchFailedReread is how long the failed jobs read for a commit are
// used again before they are read again (keptFailed). A commit's failures
// change only when its CI is run again, which the kept CI state already
// sees (the head then isn't failing while the re-run goes), so this only
// bounds how long a re-run's new failures could go unseen.
const dispatchFailedReread = 10 * time.Minute

// failedKey is where the failed jobs of repo's commit sha are kept.
func failedKey(repo, sha string) string {
	return strings.ToLower(repo) + "\x00" + strings.ToLower(sha)
}

// keptFailed is the failed jobs read for repo's commit sha in the last
// dispatchFailedReread, if any (ok false: read them).
func (s *Server) keptFailed(repo, sha string) (jobs []dispatch.FailedJob, ok bool) {
	if sha == "" {
		return nil, false
	}
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	m, ok := q.dispatch.failed.get(failedKey(repo, sha))
	if !ok || s.Now().Sub(m.at) >= dispatchFailedReread || m.at.After(s.Now()) {
		return nil, false
	}
	return m.jobs, true
}

// keepFailed keeps the failed jobs just read for repo's commit sha.
func (s *Server) keepFailed(repo, sha string, jobs []dispatch.FailedJob) {
	if sha == "" {
		return
	}
	key := failedKey(repo, sha)
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.dispatch.failed.put(key, failedMark{jobs: jobs, at: s.Now()})
}

// othersFailing reports whether, while main is red, a pull request other
// than the fix-main one has failing CI: its failure is matched against
// main's (dispatch.FailsAsMain), so main's failures are needed.
func othersFailing(f dispatch.RepoFacts) bool {
	if !f.MainRed {
		return false
	}
	for _, c := range f.CIFailing {
		if !c.FixMain {
			return true
		}
	}
	return false
}

// ciReadMark is a head the dispatcher read the CI of, and when.
type ciReadMark struct {
	head string
	at   time.Time
}

// noteCIRead records that the dispatcher has just read pull request pr's
// head's CI (ciRedHeld).
func (s *Server) noteCIRead(repo string, pr int, head string) {
	if head == "" {
		return
	}
	key := checkKey(repo, pr)
	at := s.Now()
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	q.dispatch.ciRead.put(key, ciReadMark{head: head, at: at})
}

// ciReadSince says whether the dispatcher read pull request pr's head's
// CI at or after t.
func (s *Server) ciReadSince(repo string, pr int, head string, t time.Time) bool {
	q := s.queue()
	q.mu.Lock()
	defer q.mu.Unlock()
	m, ok := q.dispatch.ciRead.get(checkKey(repo, pr))
	return ok && head != "" && head12(m.head) == head12(head) && !m.at.Before(t)
}

// cleanupMark is a head and what its failing CI needs instead of a fix;
// app is the other apps' names, for otherApp and otherAppPending. For
// otherAppPending and pendingNone, since is when the head's own CI
// finished and read when the dispatcher read it.
type cleanupMark struct {
	head, kind, app string
	since, read     time.Time
}

// emptySeen is what the dispatcher read of one pull request's changed-files
// count: for head, whether it was 0 (#1135).
type emptySeen struct {
	head  string
	empty bool
}

type taskSeen struct {
	head, task string
}

type reviewSeen struct {
	head    string
	updated time.Time
	read    time.Time // when it was read
	// change is set when the newest review asked for changes (TaskHeld
	// is filled in on each run).
	change *dispatch.ChangeRequest
	// full: the comment list was full (commentsMax), so the newest
	// comments, and a verdict among them, may be missing: a change nil
	// then means "not known", never "nothing asked" (changesAskedOn).
	full bool
	// unchecked: change only holds the head for an outsider's request for
	// changes that couldn't be looked up (changeRequest, #2326): it
	// starts no builder.
	unchecked bool
	// capped: an outsider's request couldn't be looked up in this reading
	// (commentsOutsidersUnchecked), so it is trusted only for
	// dispatchCappedFor.
	capped bool
	// cleared: lower-case logins of outsiders whose request for changes
	// on head was looked up and who may not write → when it was looked
	// up (commentVerdict, which says when the answer stands). Kept only
	// for this head, each for dispatchOutsidersKeptFor, at most
	// dispatchOutsidersKept; never changed once kept (a reading copies
	// it).
	cleared map[string]time.Time
}

type mergedSeen struct {
	at   time.Time // when it was read
	last time.Time // the last merge; zero if none
}

// RepoFacts gathers what dispatch.Decide needs to know about repo,
// including a failing head's CI read again before a fixer is started.
func (s *Server) RepoFacts(ctx context.Context, repo string) (dispatch.RepoFacts, error) {
	return s.repoFactsActing(ctx, repo, true, true)
}

// repoFacts is RepoFacts; rereadCI says whether a failing head's CI is read
// again (#910). Only the dispatcher's decision needs that: a reviewer worker's
// work check never uses CIFailing, so it leaves it out and makes no CI reads.
// It writes nothing to the repository: the Watch only sweep and a reviewer
// worker's work check read it too.
func (s *Server) repoFacts(ctx context.Context, repo string, rereadCI bool) (dispatch.RepoFacts, error) {
	return s.repoFactsActing(ctx, repo, rereadCI, false)
}

// holdStartWait bounds holding a task for one start (HoldStartTask).
const holdStartWait = 10 * time.Second

// HoldStartTask holds a free task for st, a start the dispatcher just saved,
// when it is a builder start for new work (route.HoldForStart, #5876): the
// dispatcher started it because the queue counted a free task, and the
// run's first next_task gets that task, even if another agent asks first.
// The task is of the start's work tier and held until the start's call-in
// window ends. The reads are the ones the dispatcher's facts just made
// (route.Dispatch), so the usual hold costs no call to the git host. A hold
// that can't be made is logged: the start then takes its chances in the
// queue, as before.
func (s *Server) HoldStartTask(ctx context.Context, st launcher.Start) {
	if s.Router == nil || st.ID == "" || st.Role != launcher.RoleBuilder || st.Rule != string(dispatch.RuleNewWork) {
		return
	}
	hctx, cancel := context.WithTimeout(route.Dispatch(ctx), holdStartWait)
	defer cancel()
	if _, err := s.Router.HoldForStart(hctx, st.Repo, st.ID, st.WorkTier, st.At); err != nil {
		s.Log.Warn("dispatch: couldn't hold a task for a start; it takes the next free one", "repo", st.Repo, "start", st.ID, "err", err)
	}
}

// repoFactsActing is repoFacts; act says whether Mergepace may also update
// the branch of an agent's pull request held only because main moved
// (#3856). Only the dispatcher's run passes it, and even then the branch
// is updated only while branchUpdatesAllowed.
func (s *Server) repoFactsActing(ctx context.Context, repo string, rereadCI, act bool) (dispatch.RepoFacts, error) {
	reads := &baseChangeReads{} // the timelines this run reads, for the plan it notes
	if s.Router == nil {
		return dispatch.RepoFacts{}, errors.New("this server has no task router, so it can't start agents; run it with mergepace serve")
	}
	// A repository its organization's cap of repositories refuses is
	// skipped before anything is read for it or saved (items counted
	// only once it is taken on). That isn't a failed run: it has no
	// facts, so nothing starts for it, and the refusal is logged once
	// rather than on every run. When the repositories can't be counted
	// just now, nothing is decided (fail closed) and the run fails as any
	// failed read does.
	code, msg := s.checkOrgRepo(ctx, repo)
	switch {
	case code == http.StatusForbidden:
		if s.noteOrgRefused(repo, msg, true) {
			s.Log.Info("no agents start for this repository: its organization is at its cap of repositories", "repo", repo, "why", msg)
		}
		return dispatch.RepoFacts{Repo: repo}, nil
	case code != 0:
		return dispatch.RepoFacts{}, errors.New(msg)
	}
	s.noteOrgRefused(repo, "", false)
	// The settings of the repository with its current ID: when the ID
	// can't be checked, neither its saved settings nor the defaults may be
	// used, so nothing is decided and no agent starts (fail closed). A
	// replaced repository has the defaults.
	var own settings.Settings
	if s.Settings != nil {
		st, _, err := s.settingsChecked(ctx, repo)
		if settingsStop(err) {
			return dispatch.RepoFacts{}, err
		}
		own = st
	}
	// Starting agents is a decision: read like one, not like a page (#573),
	// reusing the last tick's read when nothing happened since (#3355).
	ctx = route.Dispatch(ctx)
	st, err := s.Router.Status(ctx, repo)
	if err != nil {
		return dispatch.RepoFacts{}, err
	}
	evs := s.Events.Recent(repo, events.KeepPerRepo)
	// Claims of silent starts (#542) end before the claims are counted;
	// not in Watch only, which acts on nothing (its sweep only reads what
	// would start): the claims are counted as they are.
	if own.ModeNow() != settings.ModeWatch && s.releaseSilentStarts(ctx, repo, evs) {
		if st, err = s.Router.Status(ctx, repo); err != nil {
			return dispatch.RepoFacts{}, err
		}
	}
	// One read of the settings in force for this decision (at levels once
	// the switch is on: route.Router.Effective, so agent detection below
	// is theirs too); none may be used on an error, so nothing is started
	// for the repository.
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return dispatch.RepoFacts{}, err
	}
	pace := cfg.Pace
	f := dispatch.RepoFacts{Repo: repo, MainRed: st.MainRed, PaceTarget: st.Target, FixPaceReached: st.FixPaceReached, ClaimRoom: st.ClaimRoom, ActiveAgents: st.Agents, AgentPulls: st.AgentPulls,
		MinAgents: pace.MinAgents, MaxAgents: pace.MaxAgents, DailyStarts: pace.DailyStarts,
		// The limit next_task hands work out by: one check for both.
		OpenLimit: st.OpenPulls()}
	if st.MainRed {
		// Main is red only because CI lost its runners (#957): no fixer,
		// the hold says to re-run the run.
		f.MainRunnerLost = st.MainRunnerLost.Ref()
		// Only a deploy failed: it may not be the code, so no fixer (#304).
		f.MainDeployOnly = st.MainDeployOnly
		f.MainCIRunning = st.MainCIRunning
		f.MainHead = st.MainHead
	}
	// Unknown (0) keeps today's behaviour.
	f.RunnerWait = time.Duration(st.RunnerWaitMinutes * float64(time.Minute))
	f.MergesPerHour = st.MergesPerHour
	held := map[string]bool{}
	for _, l := range st.Leases {
		held[l.Task] = true
		// A start whose agent holds a live claim is still on its way,
		// however long it works between calls (#880).
		if _, id, ok := launcher.StartIDFromAgent(l.Agent); ok {
			if f.Claiming == nil {
				f.Claiming = map[string]bool{}
			}
			f.Claiming[id] = true
		}
	}
	// A task whose claim was just given back (its pull request just
	// opened or updated) can't be claimed for a moment (route's release
	// grace): a builder started now to fix that pull request would be
	// refused its claim, and isn't started again for the same head. Its
	// fix waits for a run after the grace; its review doesn't.
	fixWait := held
	handedIn, err := s.Router.HandedIn(repo, s.Now())
	if err != nil {
		return dispatch.RepoFacts{}, err
	}
	if len(handedIn) > 0 {
		fixWait = make(map[string]bool, len(held)+len(handedIn))
		for task := range held {
			fixWait[task] = true
		}
		for task := range handedIn {
			fixWait[task] = true
		}
	}
	// The open pull requests that fix main (none while it is green), as the
	// merge brake counts them (route.MainState.FixPulls: one definition,
	// #3061): their reviews, merges and fixes go on while main is broken
	// (#693, #740), and while one is open the fix-main task is taken, so no
	// other fixer is started. One that isn't moving is named in the held
	// reasons, which the stuck list shows, and so is one that only says it
	// fixes main (Unrecognised): the brake refuses it.
	ms, err := s.Router.MainState(ctx, repo)
	if err != nil {
		return dispatch.RepoFacts{}, err
	}
	fixMain := map[int]bool{}
	for _, n := range ms.FixPulls {
		fixMain[n] = true
	}
	f.FixMainHeld = held[dispatch.FixMainTask] || len(ms.FixPulls) > 0
	f.FixMainRefused = ms.Unrecognised
	f.FixMainLauncher = s.fixMainLauncher(ctx, repo, st)

	queue, err := s.Router.Queue(ctx, repo)
	if err != nil {
		return dispatch.RepoFacts{}, err
	}
	f.FreeTask = queue.Ready > 0
	blocks := map[int]int{} // open pull request -> free tasks waiting for its files (#4632)
	for _, b := range queue.PullBlocks {
		blocks[b.PR] = len(b.Tasks)
	}
	mergeWait := s.mergeWait(repo)
	shares := pullsSharingFiles(st.InFlight)
	// The files of each pull request that agents never edit (#6137).
	personFiles := map[int][]string{}
	for _, in := range st.InFlight {
		if in.PR > 0 {
			if files := route.NeedsPersonChanged(in.Paths); len(files) > 0 {
				personFiles[in.PR] = files
			}
		}
	}
	f.NothingStartable = queue.NothingStartable
	// How many: each unclaimed new-work builder takes one, so this many may
	// be on their way at once (#2399).
	f.FreeTasks = queue.Ready
	f.FreeTaskTier = dispatch.ParseTier(queue.FreeTier)
	f.FreeTiers = map[dispatch.Tier]int{}
	for tier, n := range queue.FreeTiers {
		f.FreeTiers[dispatch.ParseTier(tier)] += n
	}
	f.StartHeld = map[dispatch.Tier]int{}
	for tier, n := range queue.StartHeld {
		f.StartHeld[dispatch.ParseTier(tier)] += n
	}

	f.StoppedRuns = queue.StoppedRuns

	if f.LastMerge, err = s.lastMerge(ctx, repo); err != nil {
		return dispatch.RepoFacts{}, err
	}

	owner, name, _ := strings.Cut(repo, "/")
	// The same list Status was read from: no second read of it (#573).
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		return dispatch.RepoFacts{}, err
	}
	s.forgetSeen(repo, open)
	passed := ciPassedAt(evs)
	// Reviewers at once (review.parallel), with a trial's value laid over
	// the saved one on its new days (#553; the organization's cap still
	// applies after it), and the heads already handed to a reviewer run
	// (#664).
	if s.Settings != nil {
		f.ReviewParallel = reviewersInForce(ctx, s.levelsStore(), repo, own.Reviewers(), s.Now())
	}
	// "Most reviews per run" in force: a reviewer start isn't sent for
	// every waiting head when the running ones reach the rest (#5229). Not
	// read: 0, one reviewer per head as before.
	lv, lerr := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	if lerr == nil && lv != nil {
		f.RunReviews = lv.eff.Limits().RunReviews
	}
	f.Kinds = kindsInForce(lv, lerr, cfg.Kinds, own.Kinds)
	f.FirstConnection = dispatch.FirstConnections(f.Kinds, freeTasksOf(queue))
	f.ReviewEvents = s.Events.KeptLonger(repo)
	// Tasks given back as already done wait for a reviewer of their own
	// (#64): saved rows, no call to the git host.
	if checks, err := s.Router.PendingDoneChecks(ctx, repo); err != nil {
		s.Log.Warn("dispatch: couldn't read the tasks already done; no reviewer is started for them", "repo", repo, "err", err)
	} else {
		for _, c := range checks {
			f.DoneChecks = append(f.DoneChecks, dispatch.DoneCheck{Task: c.Task, At: c.At, Reason: alreadydone.StartReason(c)})
		}
	}
	// As for can_merge, only reviews the merge rules would count (from
	// accounts with write access) end a hand-out, so a drive-by review
	// doesn't free a head its reviewer still works on.
	f.ReviewCounts = s.reviewCounts(ctx, repo, f.ReviewEvents, s.Now())
	f.Handouts = dispatch.LiveHandoutsCounting(f.ReviewEvents, s.Now(), f.ReviewCounts)
	looked, decides := 0, 0
	freshAgain := 0 // freshMovedAgain reads this run
	// Only in Full does a pull request ready to merge start a builder to
	// merge it: in Hand out work and Watch only (or while the mode can't
	// be read) nothing merges through Mergepace or its agents (#1015).
	mode, modeKnown := s.modeOf(repo)
	agentsMerge := modeKnown && mode == settings.ModeFull
	updateBranches := act && cfg.BranchUpdatesOn() && s.branchUpdatesAllowed(repo)
	writers := newWriterChecks(cfg.Agents.Authors...)
	var pending []pendingHead
	var movedPulls []movedPull     // agents' pull requests behind their base branch, for the "next to merge" slot
	var ciFor map[int]headCIFor    // per failing pull request, how freshCIFailing reads its CI
	var sendBackOpened []time.Time // when each of f.SendBack was opened
	var afterOwn map[int][]int
	var afterText map[int]string // the After lines of each agent pull request that has any (#132)
	var askedOn []string         // the head each of f.ChangesRequested was asked on
	var watched []watchdogPull   // the agent pull requests, for the watchdog (watchdog.go)
	peopleLooked := 0            // people's pull requests looked at: their own cap (#4044)
	for _, p := range open {
		if looked == dispatchMaxPulls && peopleLooked == dispatchMaxPulls {
			break
		}
		if !s.agentPull(ctx, repo, p, cfg) {
			// A person's pull request the merge rules send to a reviewer
			// agent waits for a review like any other (#1553). Only the
			// review is started: Mergepace never merges it.
			// It has its own cap, as in the agent plan (planWaiting), so
			// many of them never push an agent's pull request past the
			// cap (#4044).
			if !p.Draft && !p.FromFork && peopleLooked < dispatchMaxPulls {
				peopleLooked++
				if ans, ok := s.personWaitsForReview(ctx, repo, p, &decides); ok {
					s.addPersonWaiting(ctx, repo, &f, p, ans, passed[p.Number], reads, fixMain[p.Number])
				}
				// A bot's that isn't an agent's (a dependency updater's)
				// is named when it needs a builder none may own, as an
				// agent bot's is below (#927, #976): it was skipped here
				// before. The decision is the one just made (kept).
				if strings.HasSuffix(strings.ToLower(p.AuthorLogin), "[bot]") && !s.builderMayOwnPull(ctx, repo, p, st.DefaultBranch, cfg) {
					if ans, ok := s.prDecision(ctx, repo, p, &decides); ok && notOwnedBotPull(p, ans, s.appAuthoredPull(ctx, p)) {
						f.NotOwnedBot = append(f.NotOwnedBot, p.Number)
					}
				}
			}
			continue
		}
		if looked == dispatchMaxPulls {
			continue
		}
		// The router counts agents' pull requests by branch and account
		// alone: one found by its claimed task counts here too.
		if !replay.IsAgent(p, cfg) {
			f.AgentPulls++
		}
		looked++
		// The follow-ups its description lists, when an agent the
		// repository names wrote it (its branch or account; never a fork),
		// as the open pull request list kept them: nothing more is read
		// (#2403).
		if s.listedAgentPull(ctx, repo, p, cfg) {
			s.collectFollowUps(ctx, repo, p.Number, followUpsFromBody, p.FollowUps)
			// Its "After: #N" lines hold its fixers and reviewers (#132),
			// from the same list: no read.
			afterText = collectAfterText(afterText, p)
			afterOwn = collectAfterOwn(afterOwn, p)
		}
		// A builder that asked a question on a pull request with no task
		// labels the pull request (#1395): its labels came with the list,
		// so nothing more is read.
		if prAsked(p, cfg.Tasks.QuestionLabel) {
			if f.AskedPRs == nil {
				f.AskedPRs = map[int]bool{}
			}
			f.AskedPRs[p.Number] = true
		}
		// A builder is started for it only when a builder could claim it
		// as its own pull request, as the router's claims decide.
		fixable := s.builderMayOwnPull(ctx, repo, p, st.DefaultBranch, cfg)
		ans, ok := s.prDecision(ctx, repo, p, &decides)
		if !fixable && ok && s.notOwnedAppPull(ctx, repo, p, ans) {
			f.NotOwned = append(f.NotOwned, p.Number) // said, not skipped (#228)
		} else if !fixable && ok && notOwnedBotPull(p, ans, s.appAuthoredPull(ctx, p)) {
			f.NotOwnedBot = append(f.NotOwnedBot, p.Number) // any bot's too (#927)
		}
		if ok && !ans.Draft && ans.Head == p.HeadSHA {
			// Green and approved for an agent or Mergepace to merge: the
			// same reading as ReadyToMerge below.
			ready := ans.testsPass() && ans.Outcome.Kind == mergerule.AgentMerges && ans.Allowed && agentsMerge
			watched = append(watched, watchdogPull{pr: p.Number, head: p.HeadSHA, ready: ready, answer: ans.Why})
		}
		// Only failing CI starts a builder: stopped CI (cancelled, stale or
		// waiting for a person) needs running again, not fixing.
		if fixable && ok && !ans.Draft && ans.CI == github.ChecksFailing && ans.Head == p.HeadSHA {
			task, err := s.failingTask(ctx, repo, owner, name, p)
			if err != nil {
				if ctx.Err() != nil {
					return dispatch.RepoFacts{}, ctx.Err()
				}
				s.Log.Warn("dispatch: couldn't read a failing pull request's task; trying next time", "repo", repo, "pr", p.Number, "err", err)
			} else {
				held, tier := fixHeld(fixWait, task, fixMain[p.Number]), dispatch.ParseTier(s.Router.CachedTier(repo, task))
				c := dispatch.CIFailure{PR: p.Number, Head: p.HeadSHA, Task: task, TaskHeld: held, Tier: tier, FixMain: fixMain[p.Number]}
				if ciFor == nil {
					ciFor = map[int]headCIFor{}
				}
				ciFor[p.Number] = headCIFor{base: ans.base, untrusted: append(append([]string{p.AuthorLogin}, cfg.Agents.Authors...), ans.people...), trusted: cfg.CI.TrustedStatuses, head: ans.headPeople, headKnown: ans.headRead}
				if ans.risky {
					c.Tier = dispatch.TierStrong
				}
				f.CIFailing = append(f.CIFailing, c)
			}
		}
		// A merge conflict starts a builder too: GitHub runs no CI on a
		// conflicted pull request, so it would wait for nothing (#536).
		// Off in the repository's settings (conflicts): no fixer; Stuck now
		// still shows the conflict.
		// An agent's pull request held only because main moved under it
		// (#3757) starts one the same way: the fix is to merge main into
		// its branch (#3806). Same settings, limits and one start per head.
		// Only when the review is done (or none is needed): bringing a
		// pull request up to date starts its CI again, so before its review
		// it only delays the reviewer, who starts once tests pass on the
		// head (#5056). A real conflict is fixed right away, above.
		moved := false
		// One that lands by its label (#1563) may have no builder: then
		// Mergepace's own update is the only one it gets.
		mayUpdate := fixable && cfg.ConflictsOn() || updateBranches && ans.landLabel != ""
		if mayUpdate && ok && !ans.Draft && !ans.conflict && ans.Head == p.HeadSHA && reviewIsIn(ans) {
			// A hold saved before the repository turned fresh base off
			// starts nothing: the switch is read now, not the old hold
			// (#4923).
			if r, held := s.freshHeldOf(repo, p.Number, p.HeadSHA); held && r.moved {
				moved = s.freshBaseOn(ctx, repo)
			} else if !held && freshAgain < dispatchDecides && !s.freshKnown(repo, p.Number, p.HeadSHA) && ans.Allowed {
				// No answer on this copy (a restart, a deploy, another
				// copy): work it out again, at most dispatchDecides reads
				// a run (#4006).
				freshAgain++
				moved = s.freshMovedAgain(ans)
			}
			// Mergepace's own update of the branch was refused, or every
			// try failed, while the head is still allowed to merge: only a
			// builder can merge main into it now (#4285). Saved facts only:
			// the memory of updateMovedBranch.
			if !moved && ans.Allowed {
				if _, gaveUp := s.branchGivenUp(repo, p.Number, p.HeadSHA); gaveUp {
					moved = true
				}
			}
		}
		// Mergepace merges main into it itself (#3856): no builder, claim,
		// file check or CI try. One try per head; a refusal (a conflict,
		// or a head that moved) leaves it to a builder, as before. Not in
		// Watch only, while paused or while either can't be read: the
		// builder it would need is held then too.
		// With branch updates on, only the pull request holding the
		// repository's "next to merge" slot is brought up to date (#5116):
		// the others wait, so one catch-up merges before main moves again.
		// Which one is worked out after the loop, from all of them
		// (movedPulls). A real conflict isn't held by the slot: it starts
		// its builder at once, below.
		if moved && updateBranches && !ans.conflict {
			movedPulls = append(movedPulls, movedPull{p: p, ans: ans, fixable: fixable})
			moved = false
		}
		if fixable && cfg.ConflictsOn() && ok && !ans.Draft && (ans.conflict || moved) && ans.Head == p.HeadSHA {
			if c, ok := s.conflictStart(ctx, repo, owner, name, p, ans, moved, fixWait, fixMain[p.Number]); ok {
				f.Conflicts = append(f.Conflicts, c)
			} else if ctx.Err() != nil {
				return dispatch.RepoFacts{}, ctx.Err()
			}
		}
		// An agent's draft nobody works on (no claim on its task, no news for
		// a claim's length) hands its task out again to finish that same
		// branch (#4285): the same start as a conflict, worded to continue
		// the pull request. Only saved facts: the open pull request list and
		// the claims.
		if fixable && cfg.ConflictsOn() && ok && ans.Draft && ans.Head == p.HeadSHA && abandonedDraft(p, s.Now(), cfg) {
			task, err := s.failingTask(ctx, repo, owner, name, p)
			if err != nil {
				if ctx.Err() != nil {
					return dispatch.RepoFacts{}, ctx.Err()
				}
				s.Log.Warn("dispatch: couldn't read an abandoned draft's task; trying next time", "repo", repo, "pr", p.Number, "err", err)
			} else {
				f.Conflicts = append(f.Conflicts, dispatch.Conflict{PR: p.Number, Head: p.HeadSHA, Base: ans.base, Abandoned: true, Task: task, TaskHeld: fixHeld(fixWait, task, fixMain[p.Number]), Tier: dispatch.ParseTier(s.Router.CachedTier(repo, task)), FixMain: fixMain[p.Number]})
			}
		}
		// Approved, tests passing, waiting only for agent checks nobody
		// reported (#5607): a builder runs them and calls report_checks.
		// Read from the kept merge answer; the task is read once per head
		// like a failing pull request's. A claim or run on it is seen by
		// the dispatcher (TaskHeld, fixing).
		if fixable && ok && !ans.Draft && ans.Head == p.HeadSHA && ans.testsPass() && checksNotReported(ans) {
			task, err := s.failingTask(ctx, repo, owner, name, p)
			if err != nil {
				if ctx.Err() != nil {
					return dispatch.RepoFacts{}, ctx.Err()
				}
				s.Log.Warn("dispatch: couldn't read a pull request's task for its checks; trying next time", "repo", repo, "pr", p.Number, "err", err)
			} else {
				held, tier := fixHeld(fixWait, task, fixMain[p.Number]), dispatch.ParseTier(s.Router.CachedTier(repo, task))
				c := dispatch.ChecksMissing{PR: p.Number, Head: p.HeadSHA, Task: task, TaskHeld: held, Tier: tier, FixMain: fixMain[p.Number]}
				if ans.risky {
					c.Tier = dispatch.TierStrong
				}
				f.ChecksMissing = append(f.ChecksMissing, c)
			}
		}
		// Tests still running: the head may wait only for another app's
		// check (read below, for the Stuck page).
		if ok && !ans.Draft && ans.CI == github.ChecksPending && ans.Head == p.HeadSHA {
			pending = append(pending, pendingHead{pr: p.Number, head: p.HeadSHA})
		}
		waiting := -1 // its place in f.WaitingReview, if it waits for a reviewer
		ready := -1   // its place in f.ReadyToMerge, if it is ready to merge
		kinds := -1   // its place in f.WaitingKinds, if only kinds hold it
		if ok && !ans.Draft && ans.testsPass() {
			if stay := approvals.Staying(ans.kindLines); len(stay) > 0 && ans.Head == p.HeadSHA {
				if f.KindsStay == nil {
					f.KindsStay = map[int][]string{}
				}
				f.KindsStay[p.Number] = stay
			}
			var need reviewNeed // the runs that approved this head, and whether another launcher's run reviews it
			if waitsForReviewer(ans) {
				need = s.reviewNeedOn(ctx, repo, f.ReviewEvents, p.Number, p.HeadSHA, "dispatch", func() time.Time { return p.Updated }, reads)
			}
			switch {
			case waitsForReviewer(ans) && need.Reviewing:
				// A run of another launcher is reviewing this head: nothing
				// to start or hold (#4323).
			case waitsForReviewer(ans) && need.Approved():
				// A run Mergepace started already approved this head: a
				// reviewer of the same launcher started now would be the
				// same reviewer (#1484); the hold says so and what to do
				// (#1494). The launchers those runs came through let the
				// decider start the next one through another (#2879).
				f.StartApproved = append(f.StartApproved, dispatch.PRHead{PR: p.Number, Head: p.HeadSHA, FixMain: fixMain[p.Number], Strong: ans.risky || ans.alerts, WaitingSince: passed[p.Number], AuthorPerson: !p.AuthorIsBot})
				if len(need.Through) > 0 {
					if f.ApprovedThrough == nil {
						f.ApprovedThrough = map[int][]string{}
					}
					f.ApprovedThrough[p.Number] = need.Through
				}
			case waitsForReviewer(ans):
				w := dispatch.PRHead{PR: p.Number, Head: p.HeadSHA, Strong: ans.risky || ans.alerts, WaitingSince: passed[p.Number], FixMain: fixMain[p.Number]}
				// Reviewers skip a pull request whose task is still
				// claimed (its builder isn't done), so none is started
				// for it yet. Its task is read (once per head) only
				// while claims exist.
				// A task that can't be read leaves the pull request out
				// of this run (no start, a hold naming it in UnreadTask),
				// and the next run reads again.
				known := true
				if len(held) > 0 {
					task, err := s.failingTask(ctx, repo, owner, name, p)
					if err != nil {
						if ctx.Err() != nil {
							return dispatch.RepoFacts{}, ctx.Err()
						}
						s.Log.Warn("dispatch: couldn't read a pull request's task; trying next time", "repo", repo, "pr", p.Number, "err", err)
						known = false
						f.UnreadTask = append(f.UnreadTask, dispatch.UnreadPR{PR: p.Number, FixMain: w.FixMain})
					}
					// The fix for main is the fix-main task, whatever
					// its branch is called.
					w.TaskHeld = fixHeld(held, task, w.FixMain)
				}
				if known {
					// From the last reading; made again below once this
					// run has read the reviews.
					w.ChangesAsked = s.changesStand(ans)
					waiting = len(f.WaitingReview)
					f.WaitingReview = append(f.WaitingReview, w)
				}
			case ans.kindsHeld && !ans.kindsUnread:
				kinds = len(f.WaitingKinds)
				// The rules allow it and only needed kinds of reviewers
				// hold it (#1234): only their reviewers are started
				// (dispatch.RepoFacts.WaitingKinds), not the general one.
				f.WaitingKinds = append(f.WaitingKinds, dispatch.PRHead{PR: p.Number, Head: p.HeadSHA, Strong: ans.risky || ans.alerts,
					WaitingSince: passed[p.Number], FixMain: fixMain[p.Number], ChangesAsked: s.changesStand(ans)})
			case ans.Outcome.Kind == mergerule.AgentMerges && ans.Allowed && agentsMerge:
				// Changes asked on it hold its merger, as they hold
				// can_merge (#1110): the merge check's reading here, and
				// the dispatcher's own below.
				ready = len(f.ReadyToMerge)
				f.ReadyToMerge = append(f.ReadyToMerge, dispatch.PRHead{PR: p.Number, Head: p.HeadSHA, FixMain: fixMain[p.Number],
					ChangesAsked: s.changesStand(ans)})
			}
		}
		// A principle set to Send back fails on its head (#3471): as the
		// merge check found it on this head, so nothing more is read.
		if fixable && ok && !ans.Draft && ans.Head == p.HeadSHA {
			if failing := s.sendBackOn(ctx, repo, p.Number, p.HeadSHA); len(failing) > 0 {
				task, err := s.failingTask(ctx, repo, owner, name, p)
				if err != nil {
					if ctx.Err() != nil {
						return dispatch.RepoFacts{}, ctx.Err()
					}
					s.Log.Warn("dispatch: couldn't read the task of a pull request that fails a principle; trying next time", "repo", repo, "pr", p.Number, "err", err)
				} else {
					b := dispatch.SendBack{PR: p.Number, Head: p.HeadSHA, Task: task, TaskHeld: fixHeld(fixWait, task, fixMain[p.Number]),
						Tier: dispatch.ParseTier(s.Router.CachedTier(repo, task)), FixMain: fixMain[p.Number], Failing: failing}
					if ans.risky {
						b.Tier = dispatch.TierStrong
					}
					f.SendBack = append(f.SendBack, b)
					sendBackOpened = append(sendBackOpened, p.Created)
				}
			}
		}
		cr, unchecked, err := s.changeRequest(ctx, repo, p, writers)
		if err != nil {
			if ctx.Err() != nil {
				return dispatch.RepoFacts{}, ctx.Err()
			}
			s.Log.Warn("dispatch: couldn't read a pull request's reviews or comments; trying next time", "repo", repo, "pr", p.Number, "err", err)
			continue
		}
		// A needed kind of reviewer asked for changes on this head with
		// request_changes (#1514): saved, so no read. It starts a fixer as
		// a review does, when nothing else asks.
		if kc := kindChangeRequest(ans, p.Number, p.HeadSHA, ""); cr == nil && ok && kc != nil {
			task, err := s.prTask(ctx, owner, name, p)
			if err != nil {
				if ctx.Err() != nil {
					return dispatch.RepoFacts{}, ctx.Err()
				}
				s.Log.Warn("dispatch: couldn't read a pull request's task; trying next time", "repo", repo, "pr", p.Number, "err", err)
				continue
			}
			kc.Task, cr, unchecked = task, kc, false
		}
		if waiting >= 0 {
			// The merge check's reading is best-effort (a short deadline,
			// a lookup cap, and kept until something re-runs the check),
			// so the dispatcher's own reading of this head counts too: the
			// newest verdict on it, from an account with write access,
			// asks for changes. Either one holds the head (#845); Stuck
			// now reads the same (changesAskedOn), so it shows as
			// changes_not_fixed.
			f.WaitingReview[waiting].ChangesAsked = s.changesStand(ans) || (cr != nil && cr.Writer)
			if cr != nil && !unchecked {
				// Its builder answered the review without pushing: one
				// more reviewer looks at the same head (#895).
				f.WaitingReview[waiting].AnsweredAt = cr.AnsweredAt
			}
		}
		if kinds >= 0 && cr != nil && cr.Writer {
			// A kind's request on this head (or a writer's review) holds
			// its kinds' reviewers too, until the builder's push (#1514).
			f.WaitingKinds[kinds].ChangesAsked = true
		}
		if ready >= 0 {
			// Both readings, as can_merge holds it (changesHeld): a
			// request withdrawn since the dispatcher's reading no longer
			// holds the merger.
			f.ReadyToMerge[ready].ChangesAsked = s.changesHeld(ans)
		}
		// A hold for an outsider's request nobody could check starts no
		// builder (unchecked, #2326).
		if cr != nil && fixable && !unchecked {
			c := *cr
			c.FixMain = fixMain[p.Number]
			c.TaskHeld = fixHeld(fixWait, c.Task, c.FixMain)
			c.PersonFiles = personFiles[p.Number]
			// The fix needs the task's tier, or strong when the pull
			// request touches risky files (or its decision isn't known).
			c.Tier = dispatch.ParseTier(s.Router.CachedTier(repo, c.Task))
			if !ok || ans.Head != p.HeadSHA || ans.risky {
				c.Tier = dispatch.TierStrong
			}
			f.ChangesRequested = append(f.ChangesRequested, c)
			askedOn = append(askedOn, p.HeadSHA)
		}
	}
	s.sendBackRounds(ctx, repo, f.SendBack, sendBackOpened)
	// The agents' pull requests behind their base branch: only the one
	// holding the "next to merge" slot is brought up to date now (#5116).
	f.Conflicts = append(f.Conflicts, s.catchUpMoved(ctx, repo, owner, name, movedPulls, blocks, fixWait, fixMain)...)
	// The pull requests a merge train left out get their builder (#5975).
	s.trainFixFacts(ctx, repo, owner, name, st.DefaultBranch, open, cfg, fixWait, fixMain, &f)
	if ctx.Err() != nil {
		return dispatch.RepoFacts{}, ctx.Err()
	}
	s.reviewRounds(ctx, repo, f.ChangesRequested, askedOn)
	// Rank every waiting pull request, the person's too (added by helpers
	// near the end of this file), by the same count (#4698).
	for _, list := range [][]dispatch.PRHead{f.WaitingReview, f.StartApproved} {
		for i := range list {
			// WaitingSince is when CI passed on the head, not the merge
			// line's "approved and behind" time: enough to order reviewers.
			list[i].Blocks = reviewBlocks(blocks[list[i].PR], &queue, list[i].PR,
				pastMergeWait(list[i].WaitingSince, s.Now(), mergeWait))
			list[i].SharesFiles = shares[list[i].PR]
		}
	}
	if len(f.Kinds) > 0 {
		kindChanges(f.WaitingReview, st.InFlight, open)
		kindChanges(f.WaitingKinds, st.InFlight, open)
		fillPreviews(ctx, s, &f) // Try the app waits for a preview being made (fillPreviews, #1523)
	}
	// A pull request whose task waits for an answer to a question gets no
	// fixer (#895): the question label's tasks are read only when some pull
	// request could get one.
	if len(f.ChangesRequested)+len(f.CIFailing)+len(f.Conflicts)+len(f.ChecksMissing)+len(f.SendBack) > 0 {
		// The router's list, shared with claim_task: a webhook (an issue
		// labelled or unlabelled) reads it again.
		f.Asked, f.AskedUnread, f.QuestionLabel = s.Router.Asked(ctx, repo)
		// Tasks that say "For: a person" get no fixer (#1986), from the
		// same list.
		f.TaskForPerson, f.TaskForPersonUnread = s.Router.ForPersonTasks(ctx, repo)
	}
	fillQuestionLabel(&f, cfg.Tasks.QuestionLabel)
	// Pull requests that wait for another task (#132).
	f.AfterPRs = s.Router.PullAfterWaits(ctx, repo, afterText, afterOwn)
	// The planner (rule 3b): its setting, its daily limit and, only while it
	// is on and main isn't broken, the questions waiting for it. Questions
	// that can't be read start nothing (fail closed).
	f.PlannerLevel, f.PlannerDaily = cfg.PlannerLevel(), cfg.PlannerDailyStarts()
	f.IdeasLevel = cfg.IdeasLevel()
	if config.PlannerRank(f.PlannerLevel) >= config.PlannerRank(config.PlannerQuestions) {
		f.PlannerSeen, f.PlannerSeenUnread = s.plannerSeen(ctx, repo)
		// Kept-longer events carry the issue changes, which are not among
		// the newest (stats-only kinds never are).
		plannerChanges(&f, append(s.Events.KeptLonger(repo), evs...), s.Now())
	}
	if config.PlannerRank(f.PlannerLevel) >= config.PlannerRank(config.PlannerQuestions) && !f.MainRed {
		list, unread := questionsOf(s).Waiting(ctx, repo)
		for _, q := range list {
			f.Questions = append(f.Questions, dispatch.PlannerQuestion{Ref: q.Ref, At: q.At})
		}
		f.QuestionsUnread = unread
		// At questions_and_plans and up: the issues whose plan label an
		// account with write access added, and the plan starts made since
		// the oldest was added, so each label is planned once.
		if config.PlannerRank(f.PlannerLevel) >= config.PlannerRank(config.PlannerQuestionsAndPlans) {
			plans, unread := questionsOf(s).Plans(ctx, repo)
			for _, p := range plans {
				f.Plans = append(f.Plans, dispatch.PlannerQuestion{Ref: p.Ref, At: p.At})
			}
			f.PlansUnread = unread
			f.PlanStarts, f.PlanStartsFrom = s.plannerStarts(ctx, repo, dispatch.RulePlan, f.Plans)
			// The tasks the router holds while a planner writes their
			// Paths (#6247): the queue is already read.
			pathsFacts(&f, queue)
		}
		// At all: the merged pull requests with open follow-ups, and the
		// follow-up starts made since the oldest merged, so each gets one.
		if config.PlannerRank(f.PlannerLevel) >= config.PlannerRank(config.PlannerAll) {
			f.FollowUps, f.FollowUpsUnread = s.mergedFollowUps(ctx, repo, evs)
			f.WaitingFollowUps = len(s.Router.WaitingFollowUps(repo))
			if !f.FollowUpsUnread {
				f.FollowUpStarts, f.FollowUpStartsFrom = s.plannerStarts(ctx, repo, dispatch.RuleFollowUps, f.FollowUps)
			}
			// With ideas at decide too: the idea issues whose idea label an
			// account with write access added, and the idea starts made
			// since the oldest was added, so each idea gets one.
			if f.IdeasLevel == config.IdeasDecide {
				ideas, unread := questionsOf(s).Ideas(ctx, repo)
				for _, p := range ideas {
					f.Ideas = append(f.Ideas, dispatch.PlannerQuestion{Ref: p.Ref, At: p.At})
				}
				f.IdeasUnread = unread
				if !unread {
					f.IdeaStarts, f.IdeaStartsFrom = s.plannerStarts(ctx, repo, dispatch.RuleIdea, f.Ideas)
				}
			}
		}
	}
	// Stuck now's items, worked out at most once for the run and only when
	// asked: the improver, the CI hold and recovery (#256) share them.
	// Recovery reads them only on the dispatcher's own run with recovery
	// on: only then is the list with the task queue built for the CI hold.
	stuckList := &stuckLists{s: s, ctx: ctx, repo: repo, st: st, q: &queue,
		full:      act && rereadCI && s.Recovery.Store != nil && cfg.RecoveryMode() != string(recovery.ModeOff),
		readAsked: cfg.ImproverLevel() != config.ImproverOff && !f.MainRed}
	// The improver (rule 7a): its setting and, only while it is on and
	// main isn't broken, when it last started and when something last
	// merged or got stuck. Anything that can't be read starts none.
	f.ImproverLevel, f.ImproverDaily = cfg.ImproverLevel(), cfg.ImproverDailyStarts()
	if f.ImproverLevel != config.ImproverOff && !f.MainRed {
		s.improverFacts(ctx, repo, &f, stuckList.Full, evs)
	}
	// The QA tester (rule 7b): its setting, the app's address and, only
	// while it is on and main isn't broken, the saved deploy fact and when
	// it last started. Anything that can't be read starts none.
	f.QALevel = cfg.QALevel()
	if f.QALevel != config.QAOff && !f.MainRed {
		s.qaFacts(ctx, repo, &f, cfg)
	}
	// The security reviewer (rule 7c): its setting and, only while it is on
	// and main isn't broken, the saved merges and its last start.
	f.SecurityLevel = cfg.SecurityLevel()
	if f.SecurityLevel != config.SecurityOff && !f.MainRed {
		s.securityFacts(ctx, repo, &f, evs)
	}
	// Triage (rule 7d): its setting and, only while it is on and main
	// isn't broken, the saved outside issues and the triage starts.
	f.TriageLevel, f.TriageDaily = cfg.TriageLevel(), cfg.TriageDailyStarts()
	if f.TriageLevel == config.TriageOn && !f.MainRed {
		s.triageFacts(ctx, repo, &f, append(s.Events.KeptLonger(repo), evs...))
	}
	// A fixer is refused its claim while another claim or pull request
	// holds the files its pull request changes (#973): ask the router, which
	// makes that check for claim_task.
	f.FilesHeld, f.FilesUnread = s.filesHeld(ctx, repo, f)
	// A fixer refused its claim because another agent's claim held a file
	// its fix needed waits until that claim ends, and one refused because
	// its task is held for a person until a person allows it (#4393): the
	// claims are those read above, so nothing more is read for them.
	f.Claimed = make(map[string]bool, len(held))
	for task := range held {
		f.Claimed[strings.ToLower(task)] = true
	}
	f.ForPerson = s.forPerson(ctx, repo, f)
	// What the start texts say about flaky tests (docs/design/launch/README.md,
	// "Flaky tests don't stop the team"): the jobs flaky on main in the last
	// 7 days, and, for a fixer about to start, the jobs failing on main now.
	// While main is red, the jobs failing on main are also what other pull
	// requests' failures are matched against: one failing only in tests
	// that fail on main too waits for main to be fixed (#4738).
	f.Flaky = flakyKnown(evs, s.Now())
	if rereadCI && f.MainRed && f.MainRunnerLost == "" && !f.MainDeployOnly && !f.MainCIRunning {
		switch {
		case othersFailing(f):
			f.MainFailed = s.mainFailures(ctx, repo, owner, name, st.DefaultBranch)
		case !f.FixMainHeld && len(f.Flaky) > 0:
			f.MainFailed = s.mainFailedJobs(ctx, owner, name, st.DefaultBranch)
		}
	}
	// Only now that the whole list is known: the head a fixer would be
	// started for has its CI read again (#910).
	if rereadCI {
		if f.CIFailing, err = s.freshCIFailing(ctx, repo, owner, name, f, ciFor); err != nil {
			return dispatch.RepoFacts{}, err
		}
		f.CIFailing = s.markNotMine(repo, f, s.notMineOtherPRs(ctx, repo)) // from saved facts only (#6201)
	}
	// A pull request whose task another one did gets no agent: it isn't
	// needed. Unread, every one stays, as before.
	if s.Router != nil {
		done, err := s.Router.DoneElsewhere(ctx, repo)
		if err != nil {
			s.Log.Warn("dispatch: couldn't read which pull requests' tasks others did; trying next time", "repo", repo, "err", err)
		}
		notNeeded := func(pr int) bool { return done[pr].By > 0 }
		f.DropPulls(notNeeded)
		watched = slices.DeleteFunc(watched, func(w watchdogPull) bool { return notNeeded(w.pr) })
	}
	f.NoChanges = s.noChangesPRs(ctx, repo, owner, name, f, open, rereadCI)
	f.CIHold = s.ciHold(stuckList.Any, repo, evs)
	if rereadCI {
		if err := s.readOtherAppsPending(ctx, repo, owner, name, pending); err != nil {
			return dispatch.RepoFacts{}, err
		}
		// The dispatcher's run notes the agent plan too, from what it read.
		s.planForReads(ctx, repo, st, &queue, open, reads)
	}
	if act && rereadCI {
		// Only the dispatcher's own run: the no-stall rules, on what this
		// run read (#3950).
		s.watchdogRun(ctx, repo, &f, watched, queue, stuckList.Full)
	}
	return f, nil
}

// kindsInForce are the kinds of reviewers in force for a repository
// (docs/design/kinds/README.md): every level's added up (levels.Kinds) when
// settings at levels are on (lv), else the server's (server) and the
// repository's own (own) added up. Settings that can't be read (err) give
// none, so no reviewer of a kind is started this run: until approvals carry
// the kind its review is advice, so that waits for nothing and loosens no
// rule.
func kindsInForce(lv *levelsRead, err error, server, own []reviewkinds.Kind) []reviewkinds.Kind {
	switch {
	case err != nil:
		return nil
	case lv != nil:
		return lv.eff.Kinds()
	}
	return reviewkinds.Add(server, own)
}

// kindChanges sets each waiting head's Changes (dispatch.PRHead), which
// call the kinds of reviewers: the files the router read for the pull
// request (route.InFlight, read for its head) and its labels, from the
// reads already made, with no new call to the git host. A list the router
// has none for, or one of dispatch.HostFileCap files or more (where a host
// may stop listing), isn't whole, so it calls every needed kind (fail
// closed).
func kindChanges(waiting []dispatch.PRHead, inFlight []route.InFlight, open []codehost.Change) {
	files := map[int][]string{}
	read := map[int]bool{}
	for _, in := range inFlight {
		if in.PR > 0 && !read[in.PR] {
			files[in.PR], read[in.PR] = in.Paths, true
		}
	}
	labels := map[int][]string{}
	for _, p := range open {
		labels[p.Number] = p.Labels
	}
	for i := range waiting {
		n := waiting[i].PR
		waiting[i].Changes = &reviewkinds.Changes{Files: files[n], Labels: labels[n], Whole: read[n] && len(files[n]) < dispatch.HostFileCap}
	}
}

// freeTasksOf is what dispatch.FirstConnections reads of queue's free
// tasks (those waiting for nothing), in hand-out order: the queue already
// read, no new read.
func freeTasksOf(queue route.Queue) []dispatch.FreeTask {
	var out []dispatch.FreeTask
	for _, t := range queue.Tasks {
		if t.WaitsFor == "" {
			out = append(out, dispatch.FreeTask{Tier: dispatch.Tier(t.Tier), Paths: t.Paths, Labels: t.Labels()})
		}
	}
	return out
}

// dispatchBlocksMax caps the count reviewBlocks gives, so the order a
// reviewer sees never grows without limit.
const dispatchBlocksMax = 1000

// reviewBlocks is what waits behind pull request pr, for the reviewers'
// order (PRHead.Blocks, #1668): the tasks that wait only for its files
// (direct, at most route.MaxPullBlockTasks listed), and the longer chains
// (Queue.PullChains, After: lines counted whole). A security pull request
// (Queue.Security) and one past the repository's merge wait (pastWait) go
// first in the merge line, so they go first here too: the cap. From saved
// facts only, no read of the git host. At most dispatchBlocksMax.
func reviewBlocks(direct int, q *route.Queue, pr int, pastWait bool) int {
	if q == nil {
		return min(direct, dispatchBlocksMax)
	}
	if q.Security[pr] || pastWait {
		return dispatchBlocksMax
	}
	return min(max(direct, q.PullChains[pr]), dispatchBlocksMax)
}

// fillPreviews sets f.Previews: the saved preview of each waiting head
// (#1523), one read, only while Try the app is in force. A read that fails
// leaves them out: the run starts, and starts the app itself, as with no
// preview.
func fillPreviews(ctx context.Context, s *Server, f *dispatch.RepoFacts) {
	if !slices.ContainsFunc(f.Kinds, func(k reviewkinds.Kind) bool { return reviewkinds.IsTryIt(k.Name) }) {
		return
	}
	heads := map[int]string{}
	for _, w := range slices.Concat(f.WaitingReview, f.WaitingKinds) {
		if _, seen := heads[w.PR]; !seen && w.Head != "" {
			heads[w.PR] = w.Head
		}
	}
	p, err := deploy.OfHeads(ctx, previewStore(s), f.Repo, heads)
	if err != nil {
		s.Log.Warn("previews: couldn't read the saved previews", "repo", f.Repo, "err", err)
	}
	f.Previews = p
}
