package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/auth"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/deploy"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/identity"
	"github.com/mergepace/mergepace/internal/identity/oidc"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/integration/secret"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/oauth"
	"github.com/mergepace/mergepace/internal/pathsuggest"
	"github.com/mergepace/mergepace/internal/principles"
	"github.com/mergepace/mergepace/internal/savework"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/web"
	operatorpage "github.com/mergepace/mergepace/internal/web/operator"
	"github.com/mergepace/mergepace/internal/web/snap"
)

// taskHooksDB is the task webhook's secrets in the database
// (web.TaskHookStore). Until the database is connected every call fails,
// so no request is let in (fail closed).
type taskHooksDB struct{ conn func() *store.DB }

var _ web.TaskHookStore = taskHooksDB{}

func (d taskHooksDB) MakeTaskHookSecret(ctx context.Context, repo string, s *secret.Sealer, now time.Time) (string, bool, error) {
	db := d.conn()
	if db == nil {
		return "", false, errNoDB
	}
	return db.MakeTaskHookSecret(ctx, repo, s, now)
}

func (d taskHooksDB) RotateTaskHookSecret(ctx context.Context, repo string, s *secret.Sealer, now time.Time) (string, error) {
	db := d.conn()
	if db == nil {
		return "", errNoDB
	}
	return db.RotateTaskHookSecret(ctx, repo, s, now)
}

func (d taskHooksDB) OpenTaskHookSecret(ctx context.Context, repo string, s *secret.Sealer) (string, bool, error) {
	db := d.conn()
	if db == nil {
		return "", false, errNoDB
	}
	return db.OpenTaskHookSecret(ctx, repo, s)
}

func (d taskHooksDB) FirstTaskHookRequest(ctx context.Context, repo, sig string, at, expired time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.FirstTaskHookRequest(ctx, repo, sig, at, expired)
}

func (d taskHooksDB) ForgetTaskHookRequest(ctx context.Context, repo, sig string) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.ForgetTaskHookRequest(ctx, repo, sig)
}

// mergeHoldsDB is the merge holds in the database (web.MergeHoldStore)
// and the heads Mergepace added to the merge queue (web.MergeQueuedStore,
// #4839). Until the database is connected every call fails: a read holds
// merges (fail closed), and a hold or a queued head is kept only in this
// copy's memory.
type mergeHoldsDB struct{ conn func() *store.DB }

var (
	_ web.MergeHoldStore   = mergeHoldsDB{}
	_ web.MergeQueuedStore = mergeHoldsDB{}
	_ web.MergeTrainStore  = mergeHoldsDB{}
	_ web.TrainPauser      = mergeHoldsDB{}
)

// The merge train's saved state (web.MergeTrainStore, #5870, #5975). Without
// it on the merge holds store no train runs, so each method is the
// database's, and fails until the database is connected.

func (d mergeHoldsDB) StartMergeTrain(ctx context.Context, repo string, at, staleBefore time.Time) (int, bool, error) {
	db := d.conn()
	if db == nil {
		return 0, false, errNoDB
	}
	return db.StartMergeTrain(ctx, repo, at, staleBefore)
}

func (d mergeHoldsDB) SaveMergeTrain(ctx context.Context, repo string, t store.MergeTrain, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveMergeTrain(ctx, repo, t, at)
}

func (d mergeHoldsDB) MergeTrainRunning(ctx context.Context, repo string) (store.MergeTrain, bool, error) {
	db := d.conn()
	if db == nil {
		return store.MergeTrain{}, false, errNoDB
	}
	return db.MergeTrainRunning(ctx, repo)
}

func (d mergeHoldsDB) EndedMergeTrains(ctx context.Context, repo string, since time.Time) ([]store.EndedMergeTrain, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.EndedMergeTrains(ctx, repo, since)
}

func (d mergeHoldsDB) MoveMergeTrain(ctx context.Context, repo string, n int, from, to string, at time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.MoveMergeTrain(ctx, repo, n, from, to, at)
}

func (d mergeHoldsDB) EndMergeTrain(ctx context.Context, repo string, n int, why string, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.EndMergeTrain(ctx, repo, n, why, at)
}

// TrainPauses is the database itself: trains paused because a required
// check never ran on one (#418).
func (d mergeHoldsDB) TrainPauses() (web.TrainPauseStore, error) {
	if db := d.conn(); db != nil {
		return db, nil
	}
	return nil, errNoDB
}

func (d mergeHoldsDB) NextMergeTrain(ctx context.Context, repo string, n int, why string, next store.MergeTrain, at time.Time) (int, error) {
	db := d.conn()
	if db == nil {
		return 0, errNoDB
	}
	return db.NextMergeTrain(ctx, repo, n, why, next, at)
}

func (d mergeHoldsDB) MergeTrainFailed(ctx context.Context, repo string, pr int, head string) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.MergeTrainFailed(ctx, repo, pr, head)
}

func (d mergeHoldsDB) SaveMergeTrainLeft(ctx context.Context, repo string, l store.MergeTrainLeft, staleBefore time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveMergeTrainLeft(ctx, repo, l, staleBefore)
}

func (d mergeHoldsDB) MergeTrainLeftOut(ctx context.Context, repo string, since time.Time) ([]store.MergeTrainLeft, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.MergeTrainLeftOut(ctx, repo, since)
}

func (d mergeHoldsDB) SaveMergeQueued(ctx context.Context, repo string, pr int, head string, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveMergeQueued(ctx, repo, pr, head, at)
}

func (d mergeHoldsDB) MergeQueued(ctx context.Context, repo string, pr int) (string, time.Time, bool, error) {
	db := d.conn()
	if db == nil {
		return "", time.Time{}, false, errNoDB
	}
	return db.MergeQueued(ctx, repo, pr)
}

func (d mergeHoldsDB) DropMergeQueued(ctx context.Context, repo string, prs []int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.DropMergeQueued(ctx, repo, prs)
}

func (d mergeHoldsDB) NoteMergeHold(ctx context.Context, repo string, at, expired time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.NoteMergeHold(ctx, repo, at, expired)
}

func (d mergeHoldsDB) MergeHold(ctx context.Context, repo string, expired time.Time) (time.Time, error) {
	db := d.conn()
	if db == nil {
		return time.Time{}, errNoDB
	}
	return db.MergeHold(ctx, repo, expired)
}

// autoRevertsDB is the merges Mergepace reverted by itself
// (web.AutoRevertStore). Until the database is connected every call fails,
// so nothing is reverted by itself (fail closed: another copy may have).
type autoRevertsDB struct{ conn func() *store.DB }

var _ web.AutoRevertStore = autoRevertsDB{}

func (d autoRevertsDB) TakeAutoRevert(ctx context.Context, repoKey, commit string, pr int, at time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.TakeAutoRevert(ctx, repoKey, commit, pr, at)
}

func (d autoRevertsDB) SetAutoRevert(ctx context.Context, repoKey, commit string, revert int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SetAutoRevert(ctx, repoKey, commit, revert)
}

func (d autoRevertsDB) AutoRevertOf(ctx context.Context, repoKey, commit string) (int, int, error) {
	db := d.conn()
	if db == nil {
		return 0, 0, errNoDB
	}
	return db.AutoRevertOf(ctx, repoKey, commit)
}

// freshPassesDB is the fresh-base rule's passes and holds in the database
// (web.FreshPassStore). Until the database is connected every call fails:
// a pass can't be taken, so merges wait (fail closed), and holds are kept
// only in this copy's memory.
type freshPassesDB struct{ conn func() *store.DB }

var (
	_ web.FreshPassStore   = freshPassesDB{}
	_ web.FreshPassDropper = freshPassesDB{}
)

func (d freshPassesDB) TakeFreshPass(ctx context.Context, repo string, p store.FreshPass, expired, kept time.Time, gone []int, blocks func(store.FreshPass) bool) (store.FreshPass, bool, error) {
	db := d.conn()
	if db == nil {
		return store.FreshPass{}, false, errNoDB
	}
	return db.TakeFreshPass(ctx, repo, p, expired, kept, gone, blocks)
}

func (d freshPassesDB) NoteFreshHold(ctx context.Context, repo string, h store.FreshHold, now, kept time.Time) (time.Time, error) {
	db := d.conn()
	if db == nil {
		return time.Time{}, errNoDB
	}
	return db.NoteFreshHold(ctx, repo, h, now, kept)
}

func (d freshPassesDB) DropFreshPass(ctx context.Context, repo string, pr int, upTo time.Time) (bool, []int, error) {
	db := d.conn()
	if db == nil {
		return false, nil, errNoDB
	}
	return db.DropFreshPass(ctx, repo, pr, upTo)
}

func (d freshPassesDB) FreshHold(ctx context.Context, repo string, pr int) (store.FreshHold, bool, error) {
	db := d.conn()
	if db == nil {
		return store.FreshHold{}, false, errNoDB
	}
	return db.FreshHold(ctx, repo, pr)
}

// unknownSinceDB is since when each open pull request's review state has
// been unknown, in the database (web.UnknownSinceStore). Until the database
// is connected every call fails, and no pull request is counted for being
// unknown too long.
type unknownSinceDB struct{ conn func() *store.DB }

var _ web.UnknownSinceStore = unknownSinceDB{}

func (d unknownSinceDB) NoteUnknown(ctx context.Context, repo string, unknown []store.UnknownPR, now time.Time) (map[int]time.Time, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.NoteUnknown(ctx, repo, unknown, now)
}

// droppedStatusesDB is the green statuses left out for who posted them, in
// the database (web.DroppedStatusStore). Until the database is connected
// every call fails, and nothing is saved.
type droppedStatusesDB struct{ conn func() *store.DB }

var _ web.DroppedStatusStore = droppedStatusesDB{}

func (d droppedStatusesDB) NoteDroppedStatuses(ctx context.Context, repo string, read store.DroppedRead, now time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.NoteDroppedStatuses(ctx, repo, read, now)
}

// NextToMerge and TakeNextToMerge are each repository's "next to merge"
// slot (web.NextToMergeStore, #5117): until the database is connected they
// fail, so no catch-up is let through (fail closed).
var _ web.NextToMergeStore = freshPassesDB{}

func (d freshPassesDB) NextToMerge(ctx context.Context, repo string) (store.NextToMerge, bool, error) {
	db := d.conn()
	if db == nil {
		return store.NextToMerge{}, false, errNoDB
	}
	return db.NextToMerge(ctx, repo)
}

func (d freshPassesDB) TakeNextToMerge(ctx context.Context, repo string, pick func(store.NextToMerge, bool) (store.NextToMerge, bool)) (store.NextToMerge, bool, error) {
	db := d.conn()
	if db == nil {
		return store.NextToMerge{}, false, errNoDB
	}
	return db.TakeNextToMerge(ctx, repo, pick)
}

// replayJobsDB is the Report reads every server copy shares
// (web.ReplayJobStore). Until the database is connected every call fails,
// and each copy reads on its own.
type replayJobsDB struct{ conn func() *store.DB }

var _ web.ReplayJobStore = replayJobsDB{}

func (d replayJobsDB) ClaimReplayJob(ctx context.Context, j store.ReplayJob, basis, staleBefore time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.ClaimReplayJob(ctx, j, basis, staleBefore)
}

func (d replayJobsDB) UpdateReplayJob(ctx context.Context, j store.ReplayJob) (int64, bool, error) {
	db := d.conn()
	if db == nil {
		return 0, false, errNoDB
	}
	return db.UpdateReplayJob(ctx, j)
}

func (d replayJobsDB) ReplayJob(ctx context.Context, repo string, days int, knownID string, knownRev int64) (store.ReplayJob, bool, error) {
	db := d.conn()
	if db == nil {
		return store.ReplayJob{}, false, errNoDB
	}
	return db.ReplayJob(ctx, repo, days, knownID, knownRev)
}

// replayListsDB keeps the Report's kept lists (web.ReplayListStore, #3452).
// Until the database is connected every call fails, and each copy starts
// with an empty list.
type replayListsDB struct{ conn func() *store.DB }

var _ web.ReplayListStore = replayListsDB{}

func (d replayListsDB) SaveReplayList(ctx context.Context, repo string, data []byte, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveReplayList(ctx, repo, data, at)
}

func (d replayListsDB) ReplayList(ctx context.Context, repo string) ([]byte, bool, error) {
	db := d.conn()
	if db == nil {
		return nil, false, errNoDB
	}
	return db.ReplayList(ctx, repo)
}

// pageSnapsDB keeps each repository's page data (web.PageSnapStore,
// #4704, #6052). Until the database is connected every call fails, and each
// copy keeps the data in memory only, as before.
type pageSnapsDB struct{ conn func() *store.DB }

var (
	_ web.PageSnapStore = pageSnapsDB{}
	_ snap.Lister       = pageSnapsDB{}
	_ snap.Locker       = pageSnapsDB{}
)

func (d pageSnapsDB) SavePageSnap(ctx context.Context, repo, page string, data []byte, readAt time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SavePageSnap(ctx, repo, page, data, readAt)
}

func (d pageSnapsDB) PageSnap(ctx context.Context, repo, page string) ([]byte, time.Time, bool, error) {
	db := d.conn()
	if db == nil {
		return nil, time.Time{}, false, errNoDB
	}
	return db.PageSnap(ctx, repo, page)
}

func (d pageSnapsDB) RecentPageSnapRepos(ctx context.Context, page string, since time.Time, limit int) ([]string, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.RecentPageSnapRepos(ctx, page, since, limit)
}

func (d pageSnapsDB) WithPageSnapLock(ctx context.Context, repo, page string, fn func(ctx context.Context) error) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.WithPageSnapLock(ctx, repo, page, fn)
}

// branchPushesDB is the saved branch pushes (web.BranchPushStore) and
// Mergepace's tries to update pull requests' branches (web.BranchTryStore,
// #4706). Until the database is connected every call fails: branches are
// suggested as is, and tries are kept in memory only.
type branchPushesDB struct{ conn func() *store.DB }

var (
	_ web.BranchPushStore = branchPushesDB{}
	_ web.BranchTryStore  = branchPushesDB{}
)

func (d branchPushesDB) SaveBranchTry(ctx context.Context, repo string, t store.BranchTry, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveBranchTry(ctx, repo, t, at)
}

func (d branchPushesDB) BranchTries(ctx context.Context, repo string) ([]store.BranchTry, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.BranchTries(ctx, repo)
}

func (d branchPushesDB) SaveBranchPush(ctx context.Context, repo, branch string, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveBranchPush(ctx, repo, branch, at)
}

func (d branchPushesDB) DropBranchPush(ctx context.Context, repo, branch string) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.DropBranchPush(ctx, repo, branch)
}

func (d branchPushesDB) BranchPushes(ctx context.Context, repo, branch string) (map[string]time.Time, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.BranchPushes(ctx, repo, branch)
}

func (d branchPushesDB) PushesUnder(ctx context.Context, repo, prefix string, before time.Time, most int) ([]savework.Push, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.PushesUnder(ctx, repo, prefix, before, most)
}

// deployDB is the deploy facts in the database (deploy.Store). Until the
// database is connected every call fails, so nothing is read or given.
type deployDB struct{ conn func() *store.DB }

var _ deploy.Store = deployDB{}

func (d deployDB) DeployFact(ctx context.Context, repo string) (deploy.Fact, bool, error) {
	db := d.conn()
	if db == nil {
		return deploy.Fact{}, false, errNoDB
	}
	return db.DeployFact(ctx, repo)
}

func (d deployDB) SaveDeployFact(ctx context.Context, f deploy.Fact) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveDeployFact(ctx, f)
}

// agentChecksDB is the agent checks in the database (web.AgentCheckStore).
// Until the database is connected every call fails: a report isn't saved,
// and merge.agent_checks lets nothing merge (fail closed).
type agentChecksDB struct{ conn func() *store.DB }

func (a agentChecksDB) ReportAgentChecks(ctx context.Context, repo string, pr int, head, agent string, checks []store.AgentCheck, at time.Time) error {
	db := a.conn()
	if db == nil {
		return errNoDB
	}
	return db.ReportAgentChecks(ctx, repo, pr, head, agent, checks, at)
}

func (a agentChecksDB) AgentChecks(ctx context.Context, repo string, pr int, head string) ([]store.AgentCheck, error) {
	db := a.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.AgentChecks(ctx, repo, pr, head)
}

// inFlightDB is the time with a request in flight in the database
// (web.InFlightStore). Until the database is connected every call fails:
// the hours stay in memory and are saved at a later save.
type inFlightDB struct{ conn func() *store.DB }

func (d inFlightDB) SaveInFlight(ctx context.Context, copy string, hours []store.InFlightHour, now time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveInFlight(ctx, copy, hours, now)
}

func (d inFlightDB) InFlightSince(ctx context.Context, since time.Time) (time.Duration, time.Duration, error) {
	db := d.conn()
	if db == nil {
		return 0, 0, errNoDB
	}
	return db.InFlightSince(ctx, since)
}

func (d inFlightDB) ClaimInFlightLog(ctx context.Context, at time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.ClaimInFlightLog(ctx, at)
}

// principleResultsDB is the saved principle results in the database
// (web.PrincipleResultStore). Until the database is connected every call
// fails: the check then decides the principles again and saves nothing.
// closedIssuesDB is route.ClosedStore on the database the persister holds
// now; without one each call is an error, and the router reads the git
// host as without the database.
type closedIssuesDB struct{ conn func() *store.DB }

func (d closedIssuesDB) SaveClosedIssue(ctx context.Context, repo string, number int, at time.Time, keep time.Duration, most int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveClosedIssue(ctx, repo, number, at, keep, most)
}

func (d closedIssuesDB) ClosedIssues(ctx context.Context, repo string, since time.Time, most int) (map[int]time.Time, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.ClosedIssues(ctx, repo, since, most)
}

func (d closedIssuesDB) ForgetClosedIssue(ctx context.Context, repo string, number int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.ForgetClosedIssue(ctx, repo, number)
}

// snapshotsDB is route.SnapshotStore on the database the persister holds
// now; without one each call is an error, and the router reads the git
// host as without the database.
type snapshotsDB struct{ conn func() *store.DB }

func (d snapshotsDB) SnapshotParts(ctx context.Context, repo string, since time.Time) ([]store.SnapshotPart, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.SnapshotParts(ctx, repo, since)
}

func (d snapshotsDB) WriteSnapshotParts(ctx context.Context, parts []store.SnapshotPart, keep time.Duration, most int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.WriteSnapshotParts(ctx, parts, keep, most)
}

type principleResultsDB struct{ conn func() *store.DB }

// principlePatternsDB is web.PrinciplePatternStore on the database the
// persister holds now; without one each call is an error, and the merge
// check uses the patterns last read here (or fails code_without_tests
// closed when there are none).
type principlePatternsDB struct{ conn func() *store.DB }

func (d principlePatternsDB) PrinciplePatterns(ctx context.Context, repo string) (principles.Patterns, bool, error) {
	db := d.conn()
	if db == nil {
		return principles.Patterns{}, false, errNoDB
	}
	return db.PrinciplePatterns(ctx, repo)
}

func (d principlePatternsDB) UpdatePrinciplePatterns(ctx context.Context, repo string, fn func(principles.Patterns, bool) (principles.Patterns, bool)) (principles.Patterns, error) {
	db := d.conn()
	if db == nil {
		return principles.Patterns{}, errNoDB
	}
	return db.UpdatePrinciplePatterns(ctx, repo, fn)
}

// sweepFactsDB is web.SweepFactStore on the database the persister holds
// now; without one each call is an error, and the sweep works from memory
// as without the database.
type sweepFactsDB struct{ conn func() *store.DB }

func (d sweepFactsDB) SweepFacts(ctx context.Context, repo string, most int) (store.SweepRepo, []store.SweepPull, error) {
	db := d.conn()
	if db == nil {
		return store.SweepRepo{}, nil, errNoDB
	}
	return db.SweepFacts(ctx, repo, most)
}

func (d sweepFactsDB) SaveSweepFacts(ctx context.Context, b store.SweepBatch) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveSweepFacts(ctx, b)
}

func (d principleResultsDB) SavePrincipleResults(ctx context.Context, repo string, pr int, head, version string, results []store.PrincipleResult, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SavePrincipleResults(ctx, repo, pr, head, version, results, at)
}

// securityFindingsDB is web.SecurityFindingStore and
// web.SecurityFindingPage on the database the
// persister holds now; without one each save is an error, and nothing is
// kept.
type securityFindingsDB struct{ conn func() *store.DB }

var _ web.SecurityFindingPage = securityFindingsDB{}

func (d securityFindingsDB) SaveSecurityFinding(ctx context.Context, f store.SecurityFinding) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveSecurityFinding(ctx, f)
}

func (d securityFindingsDB) SecurityFindings(ctx context.Context, repo string) ([]store.SecurityFinding, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.SecurityFindings(ctx, repo)
}

func (d securityFindingsDB) CountSecurityFindings(ctx context.Context, repo string) (int, error) {
	db := d.conn()
	if db == nil {
		return 0, errNoDB
	}
	return db.CountSecurityFindings(ctx, repo)
}

func (d securityFindingsDB) DismissSecurityFinding(ctx context.Context, repo, id string) (string, bool, error) {
	db := d.conn()
	if db == nil {
		return "", false, errNoDB
	}
	return db.DismissSecurityFinding(ctx, repo, id)
}

// triageNotesDB is web.TriageNoteStore and web.TriageNeedsStore on the database the persister
// holds now; without one each save is an error, and nothing is kept.
type triageNotesDB struct{ conn func() *store.DB }

var _ web.TriageNoteStore = triageNotesDB{}

func (d triageNotesDB) SaveTriageNote(ctx context.Context, n store.TriageNote) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveTriageNote(ctx, n)
}

var _ web.TriageNeedsStore = triageNotesDB{}

func (d triageNotesDB) TriageNotesWaiting(ctx context.Context, repo string, limit int) ([]store.TriageNote, int, error) {
	db := d.conn()
	if db == nil {
		return nil, 0, errNoDB
	}
	return db.TriageNotesWaiting(ctx, repo, limit)
}

func (d triageNotesDB) DismissTriageNote(ctx context.Context, repo string, issue int, by string, at time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.DismissTriageNote(ctx, repo, issue, by, at)
}

func (d triageNotesDB) NoteTriageIssue(ctx context.Context, repo string, issue int, st store.TriageIssue) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.NoteTriageIssue(ctx, repo, issue, st)
}

func (d triageNotesDB) MarkTriageIssueLabelled(ctx context.Context, repo string, issue int) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.MarkTriageIssueLabelled(ctx, repo, issue)
}

// needsHiddenDB is web.NeedsHiddenStore on the database the persister
// holds now; without one each call is an error: nothing is hidden, and a
// read counts as nothing hidden, so the row shows.
type needsHiddenDB struct{ conn func() *store.DB }

var _ web.NeedsHiddenStore = needsHiddenDB{}

func (d needsHiddenDB) HideNeedsYou(ctx context.Context, repo, kind string, keys []string, by string, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.HideNeedsYou(ctx, repo, kind, keys, by, at)
}

func (d needsHiddenDB) NeedsYouHidden(ctx context.Context, repo, kind string) ([]string, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.NeedsYouHidden(ctx, repo, kind)
}

// mergedFilesDB is web.MergedFileStore on the database the persister
// holds now (#6195); without one each call is an error: no merge is saved
// and none is read for it.
type mergedFilesDB struct{ conn func() *store.DB }

var _ web.MergedFileStore = mergedFilesDB{}

func (d mergedFilesDB) SaveMergedFiles(ctx context.Context, repo string, pull int, mergedAt time.Time, files []string) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveMergedFiles(ctx, repo, pull, mergedAt, files)
}

func (d mergedFilesDB) HasMergedFiles(ctx context.Context, repo string, pull int) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.HasMergedFiles(ctx, repo, pull)
}

func (d mergedFilesDB) WouldKeepMerged(ctx context.Context, repo string, pull int, mergedAt time.Time) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.WouldKeepMerged(ctx, repo, pull, mergedAt)
}

func (d mergedFilesDB) MergedFiles(ctx context.Context, repo string) ([]pathsuggest.Merge, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	list, err := db.MergedFiles(ctx, repo)
	if err != nil {
		return nil, err
	}
	out := make([]pathsuggest.Merge, 0, len(list))
	for _, m := range list {
		out = append(out, pathsuggest.Merge{Number: m.Number, Files: m.Files})
	}
	return out, nil
}

// principleWaiversDB is web.PrincipleWaiverStore on the database the
// persister holds now; without one each call is an error: nothing is let
// merge, and a waiver that can't be read counts as none (fail closed).
type principleWaiversDB struct{ conn func() *store.DB }

func (d principleWaiversDB) SavePrincipleWaiver(ctx context.Context, w store.PrincipleWaiver) (bool, error) {
	db := d.conn()
	if db == nil {
		return false, errNoDB
	}
	return db.SavePrincipleWaiver(ctx, w)
}

func (d principleWaiversDB) PrincipleWaivers(ctx context.Context, repo string, pr int, head string) ([]store.PrincipleWaiver, error) {
	db := d.conn()
	if db == nil {
		return nil, errNoDB
	}
	return db.PrincipleWaivers(ctx, repo, pr, head)
}

func (d principleResultsDB) PrincipleResults(ctx context.Context, repo string, pr int, head string) (string, []store.PrincipleResult, bool, error) {
	db := d.conn()
	if db == nil {
		return "", nil, false, errNoDB
	}
	return db.PrincipleResults(ctx, repo, pr, head)
}

// The reviewers' principle answers on each head are kept with the rule
// checks' results (web.PrincipleReviewStore, #5528), so Let it merge and
// the send back see a review's Fail after a restart or on another copy.
var _ web.PrincipleReviewStore = principleResultsDB{} // checked here: the merge check finds it by type

func (d principleResultsDB) SavePrincipleReviewAnswers(ctx context.Context, repo string, pr int, head, version string, answers []store.PrincipleResult, at time.Time) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SavePrincipleReviewAnswers(ctx, repo, pr, head, version, answers, at)
}

func (d principleResultsDB) PrincipleReviewAnswers(ctx context.Context, repo string, pr int, head string) (string, []store.PrincipleResult, bool, error) {
	db := d.conn()
	if db == nil {
		return "", nil, false, errNoDB
	}
	return db.PrincipleReviewAnswers(ctx, repo, pr, head)
}

// agentsDB is the agents seen in the database (agents.Store). Until the
// database is connected every call fails, so "Only known agents" holds
// work (fail closed) rather than trusting a list this copy can't read.
type agentsDB struct{ *store.DB }

// dbOpener is an adapter that hands out the database, or says why it can't
// (web.ErrNoDatabase and the like, before the database is reached). Only a
// method that does more than forward one call needs it: a call that only
// forwards is the embedded store.DB's own (conn, followingDB), which answers
// "no database yet" itself.
type dbOpener interface{ db() (*store.DB, error) }

// dbDo runs f on the database; without one it returns the opener's error
// and never calls f.
func dbDo(o dbOpener, f func(*store.DB) error) error {
	db, err := o.db()
	if err != nil {
		return err
	}
	return f(db)
}

var errAgentsNotConnected = errors.New("the database isn't connected yet")

// shareSignIns keeps what a browser or the CLI may bring back to another
// server copy in the database (#918): sign-in sessions, web password
// sessions and tries, mergepace login and device codes, keys shown once
// and the MCP connector's codes and grants. Secrets are sealed with
// MERGEPACE_TOKEN_KEY's sealer; without it they stay in each copy's
// memory (app.SignIns stays nil). It is part of useDatabase, so the tests
// of the wired server see a store method missing (#894); main runs the
// sweep of ended rows (app.SweepSignInsOnce, a due-work job) on one copy at a time.
func shareSignIns(app *web.Server, conn func() *store.DB, log *slog.Logger) {
	if app.Launch.Sealer == nil {
		log.Info("sign-ins stay in this server copy's memory (a restart signs everyone out); set MERGEPACE_TOKEN_KEY to keep them in the database")
		return
	}
	app.SignIns = func() web.SignInStore {
		if db := conn(); db != nil {
			return db
		}
		return nil
	}
	if app.Auth != nil {
		app.Auth.UseDatabase(func() auth.Backend {
			if db := conn(); db != nil {
				return db
			}
			return nil
		}, app.Launch.Sealer)
		shareHostSignIns(&app.MoreSignIns, conn, app.Launch.Sealer)
		readHostRepos(app, conn, log)
		// "Sign in with your company" (#5328): organizations' own sign-ins
		// from the database, through the registered provider adapter. Its
		// sessions are kept in the database only, so it is offered only
		// here, where they are.
		if k, ok := identity.KindFor(oidc.Name); ok {
			if kind, ok := k.(*oidc.Kind); ok {
				db := followingDB(conn, errNoDB)
				app.CompanySignIns = db
				app.MoreSignIns.Company = kind
				app.MoreSignIns.CompanySync = os.Getenv("MERGEPACE_COMPANY_SYNC") == "1"
				// Set up on each organization's People tab (#5330).
				app.CompanySetup = db
			}
		}
	}
	if app.OAuth != nil {
		app.OAuth.UseDatabase(func() oauth.Backend {
			if db := conn(); db != nil {
				return db
			}
			return nil
		}, app.Launch.Sealer)
	}
}

// launcherDB is the launcher API's store (web.LauncherStore): the
// persister's database, or web.ErrNoDatabase while it isn't connected.
type launcherDB struct{ *persister }

var _ web.LauncherStore = launcherDB{}

// launcherDB reads the database's connections for the operator's Cases
// page (#1208): without it, the page's type assertion fails and the row
// is left out.
var _ operatorpage.ConnReader = launcherDB{}

// launcherDB also records webhook events once across server copies; the
// check keeps the webhook's type assertion matching (#741).
var _ web.EventOnce = launcherDB{}

// launcherDB keeps the answers about access read from GitHub (#4009):
// without it, web's type assertion fails and they are kept in memory only.
var _ web.AccessFactStore = launcherDB{}

// launcherDB records which reviewer starts got their approval key (#2383).
var _ web.StartKeyStore = launcherDB{}

// launcherDB keeps the follow-ups the dispatcher collects (#2403):
// without it, web's type assertion fails and none is saved.
var _ web.FollowUpStore = launcherDB{}

// launcherDB keeps the decisions people record (#4937): without it, web's
// type assertion fails and recording is refused as needing a database.
var _ web.DecisionStore = launcherDB{}

// launcherDB keeps the "Decision:" comments suggested from the webhook
// (#6043): without it, web's type assertion fails and none is suggested.
var _ web.DecisionSuggestStore = launcherDB{}

// launcherDB reads and binds single starts too: without these, the
// web.StartReader type assertion fails and start_info answers "the
// database isn't available" for every start (#879).
var _ web.StartReader = launcherDB{}

// launcherDB keeps why start_info refused a start's run (#2447): without
// it, a launcher whose runs are refused says they never called.
var _ web.StartRefusalNoter = launcherDB{}

// launcherDB reads launchers by ID too, so approvals through a launcher
// past a repository's first 100 still count (#1750); without it the
// approval check falls back to the capped RepoLaunchers.
var _ web.LaunchersWithIDsReader = launcherDB{}

// launcherDB answers the connector's "did this account work here" from the
// saved event log (#1382).
var _ web.AccountClaimer = launcherDB{}

// launcherDB counts the repositories each organization has taken on
// against its cap (org_limits repositories, #1569): without it the
// web.OrgRepoStore type assertion fails and repositories aren't capped.
var _ web.OrgRepoStore = launcherDB{}

// launcherDB counts what each organization holds of its caps, for the 80%
// lines on All repositories and Setup (#1542): without it the
// web.OrgUseReader type assertion fails and the lines never show.
var _ web.OrgUseReader = launcherDB{}

// launcherDB counts what each role did for the rows of Agents: without it
// web's type assertion fails and no row says a count.
var _ web.RoleRunStore = launcherDB{}

// launcherDB lists the organizations using this server for its admin
// page (#1907): without it the web.OrgListStore type assertion fails and
// the page says the list needs the database.
var _ web.OrgListStore = launcherDB{}

// launcherDB remembers the webhook deliveries that changed state, so the
// same signed delivery sent again changes nothing on any server copy
// (#1648): without it the web.WebhookSeenStore type assertion fails and
// each copy remembers only its own.
var _ web.WebhookSeenStore = launcherDB{}

// The parts of the database internal/web looks for on the launcher store
// by type assertion (#2973). Each delegates to store.DB and, without a
// database, returns web.ErrNoDatabase; storeparts_test.go fails when one
// is missing.
var (
	_ web.AccountStore         = launcherDB{}
	_ web.AgentTierStore       = launcherDB{}
	_ web.FollowUpReader       = launcherDB{}
	_ web.LauncherRunsAsSetter = launcherDB{}
	_ web.OrgDeleteStore       = launcherDB{}
	_ web.OrgUsageReader       = launcherDB{}
)

// launcherDB saves a connection's roles, tier, account and token in one
// go for the Change form (#3310): without it the web.LauncherChanger type
// assertion fails and Change is never offered.
var _ web.LauncherChanger = launcherDB{}

// launcherDB counts what each kind of reviewer found for Agents › Reviewers
// (#1237): without it the web.KindsFoundReader type assertion fails and the
// rows never say it. Without a database it answers nothing, not an error.
var _ web.KindsFoundReader = launcherDB{}

func (l launcherDB) KindsFound(ctx context.Context, repo string, since time.Time) (map[string]stats.KindFound, error) {
	db := l.conn.Load()
	if db == nil {
		return nil, nil
	}
	return db.KindsFound(ctx, repo, since)
}

func (l launcherDB) db() (*store.DB, error) {
	if db := l.conn.Load(); db != nil {
		return db, nil
	}
	return nil, web.ErrNoDatabase
}

// launcherDB keeps each agent's launcher, so pausing an agent Mergepace
// started also pauses its launcher (#1335). Without these, the web server
// finds no agents' launchers and pauses only the name and key.
var _ web.AgentLauncherStore = launcherDB{}

// launcherDB saves and reads "Stop this run" (#1020): without these, the
// Agents page offers no stop and no call is refused as stopped.
var _ web.StartStopper = launcherDB{}

// launcherDB saves the runs_as account ID it reads for a launcher saved
// without one (#909); without it the ID is read from GitHub again on
// every use.
var _ web.RunsAsIDSetter = launcherDB{}

// launcherDB keeps the account ID of the person who added a launcher saved
// before those IDs were kept (#5342): without it, each server copy keeps
// it in memory only and reads it by login again after a restart.
var _ web.AdderIDSetter = launcherDB{}

// launcherDB tells whether a launcher's starts keep another connector
// account than the one its runs_as login belongs to now (#1159), so a
// login that changed hands isn't backfilled.
var _ web.StartAccountChecker = launcherDB{}

// launcherDB moves a renamed or transferred repository's saved settings,
// launchers and access keys to its new name (the repository webhook,
// #774); without it the webhook's type assertion fails and a rename moves
// only what memory holds.
var _ web.RepoRenamer = launcherDB{}

// launcherDB also hands the rename webhook's old name to the database, so a
// repository with only history keeps it when the organization it left is
// deleted (#4268); without it the webhook falls back to RenameRepo.
var _ web.RepoRenamerFrom = launcherDB{}

// launcherDB takes a repository's rename lock in the database, so renames
// of one repository apply one after the other across server copies
// (#3379); without it the webhook's type assertion fails and only each
// copy's own lock holds. Without a connection it fails, so the delivery
// is redelivered.
var _ web.RenameLocker = launcherDB{}

// launcherDB finds a repository's launchers not paused by code host and
// ID, a page at a time, so a transfer pauses them under any name, reading
// again until none is left, before anything moves; without it, only those
// under the delivery's old and new names.
var _ web.RepoLaunchersByIDReader = launcherDB{}

// TryLockRepo takes the dispatcher's lock for repo (dispatch.Store).
func (l launcherDB) TryLockRepo(ctx context.Context, repo string) (dispatch.RepoLock, bool, error) {
	db, err := l.db()
	if err != nil {
		return nil, false, err
	}
	lock, ok, err := db.TryRepoLock(ctx, repo)
	if !ok {
		return nil, false, err // a nil interface, not a nil *store.RepoLock
	}
	return lock, true, nil
}

// The start states of waiting-worker starts (web.WorkerStarts, #470).

var (
	_ web.WorkerStarts    = launcherDB{}
	_ web.StartReofferer  = launcherDB{}
	_ web.StartAckerAs    = launcherDB{} // saves the program a worker runs (#1800)
	_ web.StartKindReader = launcherDB{} // a start's connection names its agent (#1800)
)

// launcherDB keeps which CI jobs and runs failed (#26), so a task's
// history names the tests or jobs that failed: without these, the
// web.FailedNamesStore type assertion fails and it says only "Tests
// failed".
var _ web.FailedNamesStore = launcherDB{}

func (l launcherDB) SaveFailedJob(ctx context.Context, repo string, j events.FailedJob, at time.Time) error {
	return dbDo(l, func(db *store.DB) error { return db.SaveFailedJob(ctx, repo, j, at) })
}

func (l launcherDB) SaveFailedRun(ctx context.Context, repo string, runID int64, attempt int, sha, name string, prs []int, at time.Time) error {
	return dbDo(l, func(db *store.DB) error { return db.SaveFailedRun(ctx, repo, runID, attempt, sha, name, prs, at) })
}

func (l launcherDB) FailedRuns(ctx context.Context, repo string, pr int) (runs []events.FailedRun, err error) {
	err = dbDo(l, func(db *store.DB) error {
		runs, err = db.FailedRuns(ctx, repo, pr)
		return err
	})
	return runs, err
}

// notifyDB is the server's notification store (notify.Store): the
// persister's database, or web.ErrNoDatabase while it isn't connected.
type notifyDB struct{ *persister }

var _ notify.Store = notifyDB{}

// launcherDB is the server's CI sign-in store too: it finds the start a CI
// run belongs to and keeps each identity token, and each reviewer start's
// approval key, to one use (web.CILoginStore). Without it ciDeps finds no
// store, so CI sign-in is off and start_info gives reviewer runs no
// approval key (#2375 never worked on a real server).
var _ web.CILoginStore = launcherDB{}

// The server's launcher store keeps review findings, so they are saved
// and suggested on a real server, not only with a fake store (#868).
var _ web.FindingStore = launcherDB{}

// DropRepos forgets repos, the app removed from them (store.DB.DropRepos),
// and deletes their saved snapshot parts (#3698) and the computers their
// workers waited from (#1860).
func (l launcherDB) DropRepos(ctx context.Context, repos []string) error {
	return dbDo(l, func(db *store.DB) error {
		return errors.Join(db.DropRepos(ctx, repos), db.DeleteSnapshotParts(ctx, repos), db.DropComputers(ctx, repos))
	})
}

// launcherDB keeps the marks of repositories the app was removed from in
// the database (#1850), so a removal redelivered to any copy needn't be
// read from the code host again: without these, the web.DroppedRepoStore
// type assertion fails, and a server without MERGEPACE_TOKEN_KEY keeps
// each copy's own marks only (#2074).
var _ web.DroppedRepoStore = launcherDB{}

// launcherDB records each repository's owner account ID (#2052): without
// these, the web.RepoOwnerStore type assertion fails and "Delete this
// organization's data" never finds the owner recorded.
var _ web.RepoOwnerStore = launcherDB{}

// launcherDB carries the owner's account ID across an owner rename
// (#2222): without it, the web.RepoOwnerMover type assertion fails and a
// rename moves the repository without its ID.
var _ web.RepoOwnerMover = launcherDB{}

// launcherDB keeps what was read of the issue templates too (#1753), so a
// restart or another server copy asks the code host nothing again.
var _ web.IssueTemplateStore = launcherDB{}

// launcherDB keeps the "Add agents › CI" offers too (#259): without these,
// the server never saves an offer and no CI launcher is added on merge.
var _ web.CIOfferStore = launcherDB{}

// mergeQueueFactsDB is whether each repository's CI runs on its merge
// queue's event, as the Setup check read it (github.WorkflowEventStore,
// #4790). Until the database is connected every call fails: answers are
// kept in this copy's memory only, and read again after a restart.
type mergeQueueFactsDB struct{ conn func() *store.DB }

var _ github.WorkflowEventStore = mergeQueueFactsDB{}

func (d mergeQueueFactsDB) WorkflowEvent(ctx context.Context, repo, event string) (string, github.WorkflowEvent, bool, error) {
	db := d.conn()
	if db == nil {
		return "", "", false, errNoDB
	}
	commit, ci, found, err := db.MergeQueueCI(ctx, repo, event)
	return commit, github.WorkflowEvent(ci), found, err
}

func (d mergeQueueFactsDB) SaveWorkflowEvent(ctx context.Context, repo, commit, event string, answer github.WorkflowEvent) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveMergeQueueCI(ctx, repo, event, commit, string(answer))
}

// setupWithQueue is the Setup checker with the merge queue's facts as
// saved: whether CI runs on the queue's event (web.SetupMergeQueueCI,
// #4790) and whether Mergepace's own check gets it (web.SetupOwnCheck,
// #4791). The Setup page reads them from there, never from the code host.
type setupWithQueue struct {
	*setupcheck.Runner
	ci *github.WorkflowEvents
	// own is which events the GitHub App receives, read once for the
	// server and saved; nil leaves that fact NotRead.
	own *ghapp.OwnEvents
	log *slog.Logger
}

var (
	_ web.SetupMergeQueueCI = setupWithQueue{}
	_ web.SetupTrainCI      = setupWithQueue{}
	_ web.SetupOwnCheck     = setupWithQueue{}
)

func (s setupWithQueue) MergeQueueCI(ctx context.Context, repo, event string) setupcheck.Check {
	return s.ci.Known(ctx, repo, event)
}

func (s setupWithQueue) EnsureCI(ctx context.Context, repo, event string) {
	s.ci.Ensure(integration.WithPriority(integration.WithCaller(ctx, "setup checks"), integration.Background), repo, event)
}

func (s setupWithQueue) CarryCI(ctx context.Context, repo, event, before, after string, files []string) bool {
	return s.ci.Carry(ctx, repo, event, before, after, files)
}

func (s setupWithQueue) CICommit(ctx context.Context, repo, event string) string {
	return s.ci.KnownCommit(ctx, repo, event)
}

func (s setupWithQueue) OwnCheckEvent(ctx context.Context, event string) setupcheck.Check {
	if s.own == nil {
		return setupcheck.NotRead
	}
	e, found := s.own.Known(ctx)
	switch {
	case !found:
		return setupcheck.NotRead
	case e.Has(event):
		return setupcheck.Yes
	}
	return setupcheck.No
}

// ownCheckLinkText is the words of the link to the App's settings.
const ownCheckLinkText = "App settings on GitHub"

func (s setupWithQueue) OwnCheckLink(ctx context.Context) (codehost.Link, bool) {
	if s.own == nil {
		return codehost.Link{}, false
	}
	e, found := s.own.Known(ctx)
	if !found || !strings.HasPrefix(e.Settings, "https://") {
		return codehost.Link{}, false
	}
	return codehost.Link{Text: ownCheckLinkText, URL: e.Settings}, true
}

// ownCheckReadTime bounds one read of the App's events.
const ownCheckReadTime = 30 * time.Second

func (s setupWithQueue) OwnCheckNeeded() {
	s.ownRead("couldn't read which events GitHub sends the app; the merge queue's row says it couldn't check", (*ghapp.OwnEvents).Ensure)
}

func (s setupWithQueue) OwnCheckChanged() {
	s.ownRead("couldn't read again which events GitHub sends the app; the merge queue's row says it couldn't check", (*ghapp.OwnEvents).Refresh)
}

// ownRead runs read in the background, so neither the Setup check nor a
// webhook waits on GitHub; OwnEvents keeps it to one read at a time.
func (s setupWithQueue) ownRead(msg string, read func(*ghapp.OwnEvents, context.Context) error) {
	if s.own == nil {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(integration.WithPriority(integration.WithCaller(context.Background(), "app events"), integration.Background), ownCheckReadTime)
		defer cancel()
		if err := read(s.own, ctx); err != nil && s.log != nil && !errors.Is(err, errNoDB) {
			s.log.Warn(msg, "err", err)
		}
	}()
}

// appEventsDB keeps which events the GitHub App receives in the database
// (ghapp.EventsStore, #4791). Until the database is connected every call
// fails, so nothing is read from GitHub then (it isn't known whether an
// answer is saved) and the fact stays NotRead.
type appEventsDB struct{ conn func() *store.DB }

var _ ghapp.EventsStore = appEventsDB{}

func (d appEventsDB) AppEvents(ctx context.Context, appID int64) (ghapp.AppEvents, bool, error) {
	db := d.conn()
	if db == nil {
		return ghapp.AppEvents{}, false, errNoDB
	}
	events, settings, found, err := db.AppEvents(ctx, appID)
	return ghapp.AppEvents{Events: events, Settings: settings}, found, err
}

func (d appEventsDB) SaveAppEvents(ctx context.Context, appID int64, e ghapp.AppEvents) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.SaveAppEvents(ctx, appID, e.Events, e.Settings)
}

func (d appEventsDB) DropAppEvents(ctx context.Context, appID int64) error {
	db := d.conn()
	if db == nil {
		return errNoDB
	}
	return db.DropAppEvents(ctx, appID)
}

// launcherDB counts the runs that received each reference (#1230): without
// it the Knowledge panel never shows "how often" a must-read was sent.
var _ interface {
	ReferenceUses(ctx context.Context, repos []string, since time.Time) (map[string]store.ReferenceUse, error)
} = launcherDB{}

// ReferenceUses is how many runs of each of repos received each reference
// since the time, from the saved receipts. nil when the database isn't
// connected, so the page leaves the counts out.
func (l launcherDB) ReferenceUses(ctx context.Context, repos []string, since time.Time) (map[string]store.ReferenceUse, error) {
	db, err := l.db()
	if err != nil {
		return nil, nil
	}
	return db.ReferenceUses(ctx, repos, since)
}
