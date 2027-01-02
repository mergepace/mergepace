package web

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/mergepace/mergepace/internal/checkmsg"
	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/apperrors"
	"github.com/mergepace/mergepace/internal/approvals"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	landlabel "github.com/mergepace/mergepace/internal/landing"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/prchecks"
	"github.com/mergepace/mergepace/internal/replay"
	"github.com/mergepace/mergepace/internal/reviewkinds"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/settings"
	"github.com/mergepace/mergepace/internal/stats"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/wording"
)

// Merge rules: who may merge a pull request, decided from what GitHub says
// about its head commit. Agents ask with can_merge; the Settings page edits
// the rules and tries them on a pull request.

// CheckName is Mergepace's own check on pull requests; it is left out when
// reading whether CI is green.
const CheckName = "Mergepace merge rules"

// errClosed means the pull request is no longer open.
var errClosed = errors.New("closed")

// closedError is errClosed saying whether the pull request was merged, so
// can_merge tells the run why to stop (#2752). errors.Is(err, errClosed)
// holds for it.
type closedError struct {
	merged bool
	tasks  []string // the tasks the pull request did (prTasks), for who may be told to stop
}

func (e *closedError) Error() string { return errClosed.Error() }

func (e *closedError) Is(target error) bool { return target == errClosed }

// errSavedBranch means the pull request was opened from a saved branch: a
// run's unfinished edits (savework.Named), which are never judged, checked
// or merged.
var errSavedBranch = errors.New("opened from a saved branch")

// tryMergedFor is how long after its merge a pull request can still be
// tried on Customize's "Try it on a pull request" (#1790).
const tryMergedFor = 30 * 24 * time.Hour

type tryMergedKey struct{}

// tryMergedCtx marks ctx as a try of the rules on a merged pull request:
// decideMerge then judges one merged in the last tryMergedFor as if it were
// open, and notes nothing about it (no since-when times, builders, holds or
// late merges). Only a question that changes nothing asks this way.
func tryMergedCtx(ctx context.Context) context.Context {
	return context.WithValue(ctx, tryMergedKey{}, true)
}

// triesMerged says whether ctx is a try on a merged pull request.
func triesMerged(ctx context.Context) bool {
	on, _ := ctx.Value(tryMergedKey{}).(bool)
	return on
}

// triedMerged says whether pr is a merged pull request that the try ctx
// asks about judges (triesMerged): merged at most tryMergedFor before now.
func triedMerged(ctx context.Context, pr github.PullDetail, now time.Time) bool {
	return triesMerged(ctx) && pr.Merged && !pr.MergedAt.IsZero() && now.Sub(pr.MergedAt) <= tryMergedFor
}

// notJudged is why nothing is decided about pr of repo, or nil: it is no
// longer open (unless tried: a try on one merged lately, triedMerged), or it
// is a saved branch's.
func notJudged(repo string, pr github.PullDetail, tried bool) error {
	switch {
	case (pr.State != "open" || pr.Merged) && !tried:
		return prClosed(pr)
	case pr.Head.Repo != nil && fromSavedBranch(repo, pr.Head.Repo.FullName, pr.Head.Ref):
		return errSavedBranch
	}
	return nil
}

// prClosed is the error for a pull request that is no longer open.
func prClosed(pr github.PullDetail) error { return &closedError{merged: pr.Merged, tasks: prTasks(pr)} }

// RiskyPaths is the risky-files list in force for repo
// (route.Router.RiskyPaths), from the merge rules of the repository with
// its current ID (policyChecked), read under the router's ctx. While those
// can't be read it is nil, so the router uses the presets' list; the
// router stops handing out work for the repository then anyway (its
// ConfigFor fails).
func (s *Server) RiskyPaths(ctx context.Context, repo string) []string {
	policy, err := s.policyChecked(ctx, repo)
	if settingsStop(err) {
		return nil
	}
	return policy.RiskyPaths()
}

// policyChecked is the merge rules in force for repo, for the repository
// with its current ID (configChecked): with settings.ErrReplaced the
// server's defaults; on any other error none may be used (fail closed).
func (s *Server) policyChecked(ctx context.Context, repo string) (mergerule.Policy, error) {
	return s.policyCheckedAt(ctx, repo, nil)
}

// policyCheckedAt is policyChecked for the ID rid reads, without reading
// the ID again (nil reads it). Without saved settings it is the server's
// own, as repoConfigChecked says.
func (s *Server) policyCheckedAt(ctx context.Context, repo string, rid func() repoIDRead) (mergerule.Policy, error) {
	var cfg config.Config
	var err error
	if rid == nil || s.Settings == nil {
		cfg, err = s.repoConfigChecked(ctx, repo)
	} else {
		cfg, _, err = s.configAt(ctx, repo, rid())
	}
	if settingsStop(err) {
		return mergerule.Policy{}, err
	}
	return cfg.Merge, err
}

// baseChangedAfter says whether a pull request's base branch changed at
// or after at, given the changes read from its timeline (PullBaseChanges);
// known is false when the timeline couldn't be read (or is longer than
// Mergepace reads), and then unknown is the answer: each caller keeps its
// strict one. skew is how far before at a change still counts as after (this
// server's clock may be ahead of GitHub's; 0 when at is GitHub's own).
// GitHub gives whole seconds: a change in the same second counts as after.
func baseChangedAfter(changes []time.Time, known bool, at time.Time, skew time.Duration, unknown bool) bool {
	if !known {
		return unknown
	}
	since := at.Add(-skew).Truncate(time.Second)
	for _, c := range changes {
		if !c.Before(since) {
			return true
		}
	}
	return false
}

// repoConfigChecked is configChecked, or the server's own settings when
// there are no saved settings (as repoConfig), with the repository's found
// entries joined in either way (withFound).
func (s *Server) repoConfigChecked(ctx context.Context, repo string) (config.Config, error) {
	return s.configChecked(ctx, repo) // without saved settings, the server's (configLevels)
}

// repoConfigSaved is repoConfigChecked without the found entries: the
// settings as saved, which the rules form shows and saves, and what every
// caller that reads neither the merge rules nor the generated files uses
// (labels, budgets, agent lists), so it reads no tree. Found entries are
// never saved into the rules: they are joined in when the rules are used.
//
// Once this copy reads levels, the settings levels hold are those in force
// at levels (savedInForce): the saved row's copies stay as they were at the
// copy.
func (s *Server) repoConfigSaved(ctx context.Context, repo string) (config.Config, error) {
	if s.Settings == nil {
		return s.Config, nil
	}
	if s.levelsOn(ctx) {
		return s.savedInForce(ctx, repo)
	}
	cfg, _, err := s.savedConfigAt(repo, s.readRepoID(ctx, repo))
	return cfg, err
}

// rulesBase is the server's settings (Settings.Base) with the merge rules
// and brake a repository that sets none of its own follows: once this copy
// reads levels, those in force from the levels above, as decisions read
// them (effectiveConfig), else the server's. A save of the rules compares
// with, and puts its rules over, this (settings.Settings.Apply).
func (s *Server) rulesBase(ctx context.Context, repo string) (config.Config, error) {
	base := s.Settings.Base
	if !s.levelsOn(ctx) {
		return base, nil
	}
	db := s.levelsStore()
	if db == nil {
		return config.Config{}, route.ErrSettingsUnavailable
	}
	rctx, cancel := context.WithTimeout(ctx, pageWait(levelsReadWait))
	defer cancel()
	r, err := s.levelsRepo(rctx, repo, s.readRepoID(rctx, repo))
	if err != nil {
		return config.Config{}, route.ErrSettingsUnavailable
	}
	chain, err := db.ReadChain(rctx, r)
	if err != nil {
		return config.Config{}, route.ErrSettingsUnavailable
	}
	// The repository's own rules and brake left out: what it follows
	// when it sets none of its own.
	c := chain.Chain()
	if c.Repo != nil {
		own := levels.Level{Ref: c.Repo.Ref, Settings: map[levels.Setting]levels.Entry{}}
		for k, v := range c.Repo.Settings {
			switch k {
			case levels.Merge, levels.RiskyFiles:
				continue
			}
			if slices.Contains(mergeSafetySettings, k) {
				continue
			}
			own.Settings[k] = v
		}
		c.Repo = &own
	}
	server, _ := s.serverLevel()
	eff, err := levels.Resolve(c, server)
	if err != nil {
		return config.Config{}, &levelsUnusableError{err: err}
	}
	above := false
	for _, k := range append([]levels.Setting{levels.Merge, levels.RiskyFiles}, mergeSafetySettings...) {
		res := eff.Get(k)
		above = above || res.Set && res.From.Kind != levels.Server || len(res.Floors) > 0
	}
	if !above {
		// Nothing above the repository sets them: the server's, as
		// before levels.
		return base, nil
	}
	cfg, _, err := effectiveConfig(base, eff)
	if err != nil {
		return config.Config{}, err
	}
	base.Merge = cfg.Merge
	return base, nil
}

// repoConfigIn is repoConfigChecked for the ID rid already read, under
// ctx (for reading the found entries).
func (s *Server) repoConfigIn(ctx context.Context, repo string, rid repoIDRead) (config.Config, error) {
	cfg, _, err := s.repoConfigFound(ctx, repo, rid)
	return cfg, err
}

// repoConfigFound is repoConfigIn, also saying whether its own read of the
// found entries could load the saved ones (withFound).
func (s *Server) repoConfigFound(ctx context.Context, repo string, rid repoIDRead) (config.Config, foundLoad, error) {
	return s.configAt(ctx, repo, rid) // without saved settings, the server's (configLevels)
}

// prFacts reads what the rules need to know about a pull request.
func (s *Server) prFacts(ctx context.Context, repo string, number int) (mergerule.Facts, error) {
	f, _, err := s.prFactsAsked(ctx, repo, number)
	return f, err
}

// prFactsAsked is prFacts, plus when the newest verdict asking for changes
// on the head was given (zero when Facts.ChangesAsked is false), for Stuck
// now (stuck.PR.ChangesAsked).
func (s *Server) prFactsAsked(ctx context.Context, repo string, number int) (mergerule.Facts, time.Time, error) {
	f, at, _, err := s.prFactsListed(ctx, repo, number)
	return f, at, err
}

// prWho is what Mergepace's own merging needs to know about who made a
// pull request, read from the pull request detail the rules read anyway.
type prWho struct {
	// kinds are the kinds of reviewers in force for the repository, read
	// before the facts (#1234), or kindsErr when they can't be read (no
	// merge then: fail closed). kindLines: where each needed kind the
	// head calls stands, worked out with the facts (kindLinesOn).
	kinds     []reviewkinds.Kind
	kindsErr  error
	kindLines []approvals.KindLine
	// kindAsks are the kinds' requests for changes the check shows
	// (#1514): each needed kind's that holds the head, and each advice
	// only kind's newest on the head.
	kindAsks []approvals.ChangeRequest
	// said: the pull request checklist's lines its description clears
	// with a fixed "none" line (prchecks.SaidIn), read from the
	// description the decision already read: nothing else in it is read.
	said prchecks.Said
	// agentChecks: the checks agents reported on the head (#154), as
	// read for Facts.AgentChecks, with their summaries, for can_merge.
	agentChecks []store.AgentCheck
	// serverAgent: the server's own agent detection (its file's agents:)
	// counts the pull request as an agent's, for the server's minimum
	// (floorFacts). trustedCounted: the trusted reviewer accounts (lower
	// case) whose approvals counted, which the server's minimum counts
	// only when the server trusts them too.
	serverAgent    bool
	trustedCounted []string
	// sets: the merge sets at levels the pull request is decided with
	// (configLevels), given before the read; nil while the switch is off.
	// agentBy: whether a detection counts it as an agent's (the caller's
	// replay.IsAgent with that detection); claimedAgent: it counts as an
	// agent's only because an agent claimed its task (or the claims
	// couldn't be read), for every set alike.
	sets         []levels.MergeSet
	agentBy      func(levels.Detection) bool
	claimedAgent bool
	// opener: who opened the pull request (its author's login), for the
	// count of people who can approve besides them (soloRules).
	opener string
	// headPeople: the head commit's author and committer logins as the
	// decision read them (headRead says it did), for ans.headPeople.
	headPeople []string
	headRead   bool
	// listed: an agent the repository names opened it
	// (replay.IsListedAgent).
	listed bool
	// landLabel: the landing label that lets Mergepace merge it without a
	// claimed task (landedPull), "" when none counts.
	landLabel string
	// fork: it comes from another repository.
	fork bool
	// tasks: the tasks it does (prTasks), whose claims say whether an
	// agent took its task through Mergepace (taskClaimed).
	tasks []string
	// closes: the tasks it closes ("Closes #N", closedTasks), which hold
	// Mergepace's own merge while they wait for an answer (questionHeld).
	closes []string
	// noTask: Facts.NeedsPerson holds and the pull request names no task
	// Mergepace can find, so there is no task to allow (needsPersonFacts).
	noTask bool
	// plannerUnread: it needs a person (Facts.NeedsPerson) because its
	// task's planner record couldn't be read. Kept in memory only.
	plannerUnread bool
	// conflict: GitHub says the head has a merge conflict with base (the
	// base branch). Unknown counts as no conflict.
	conflict bool
	base     string
	// baseSHA: the base branch's commit the pull request was last
	// compared with (its CI's base), for the fresh-base rule (#3757).
	baseSHA string
	// carryOn: merge.approval_carries_over is on in the settings the
	// decision read (#5062). carriedFrom: the earlier head whose
	// approvals through Mergepace counted for the head (headApprovals),
	// "" when none did.
	carryOn     bool
	carriedFrom string
	// ciQueued: since when the oldest CI check on the head has been
	// waiting for a runner (github.CI.QueuedSince), read with the checks
	// the rules read; zero when none waits. For Stuck now.
	ciQueued time.Time
	// ciFailed: the check runs that failed on the head, with ciFailedMore
	// when there were more (github.CI.Failed), from the same read as the
	// checks the rules read: no new read. For the stuck line and the
	// merge rules check.
	ciFailed     []github.FailedCheck
	ciFailedMore bool
	// ciStoppedFrom: when the oldest stopped check run on the head ended
	// (github.CI.StoppedSince); zero when not known or CI isn't stopped.
	ciStoppedFrom time.Time
	// requiredUnread: which checks the base branch requires couldn't be
	// read (github.CI.RequiredUnread), so CI stays pending (#1755).
	// requiredLimited: the same, because GitHub's rate limit refused the
	// read (github.CI.RequiredRateLimited): waiting fixes it (#2101).
	requiredUnread, requiredLimited bool
	// built, builtIDs: who built it under Only another person
	// (prBuildersOf's logins and account IDs), when builtKnown; kept for
	// hand-outs, the pace and notifications (noteBuilders, #2124).
	built      map[string]bool
	builtIDs   map[int64]bool
	builtKnown bool
	// changesKnown: the stats reading of Facts.ChangesAsked could tell
	// (changesAskedKnown): every read and lookup it needed answered, and
	// no review it leaves out asks for changes. Only then may its "nothing
	// asked" lift the dispatcher's older hold on the head (changesHeld).
	changesKnown bool
	// changesAskedBy: who asked for the changes the stats reading found
	// (changesAsked), so the hold names them; changesAskedLine the first
	// line of what they wrote (reviewLine), for the change's page (#1807).
	changesAskedBy   string
	changesAskedLine string
	// changesAskedNote: when that request was asked on an earlier head
	// and still holds (#1996), the line saying why (askFold.noteFor).
	changesAskedNote string
	// approvalsUnchecked: approvals made through Mergepace may have been
	// left out only because something they need couldn't be read just
	// now (mergepaceApprovals' unchecked, #1750). They don't count (fail
	// closed); a refused answer says to try again in a minute.
	approvalsUnchecked bool
	// baseUnread: why GitHub approvals and verdicts were left out only
	// because when the base branch changed couldn't be read (the
	// timeline's read error, github.ErrTimelineTooLong included); nil when
	// none was. They don't count (fail closed); a refused answer says why
	// (baseUnreadWhy, #2083).
	baseUnread error
	// baseKept: an earlier decision's read of when the base branch
	// changed, reused while it is for the same head, base branch and
	// updated_at (never a zero one) and younger than mergeCacheFor
	// (#2083); nil reads it. baseRead is this
	// decision's read (or the one it reused), kept with it.
	baseKept, baseRead *baseChangesRead
	// peopleKept: an earlier decision's read of who made the pull
	// request's commits, reused while it is for the same head and base
	// and younger than commitPeopleFor (#2046); nil reads it. peopleRead
	// is this decision's read (or the one it reused), kept with it.
	peopleKept, peopleRead *commitPeopleRead
	// answerers: whose verdict comments on the head may answer principles
	// (principlecheck.go, #3470): the same accounts left out here.
	answerers *reviewAnswerers
}

// commitPeopleRead is one read of who made a pull request's commits
// (PullCommitPeople), kept beside the merge decisions (under peopleKey) so
// later decisions on the same head don't list the commits again (#2046).
// The commits of a pull request are its head's less its base's, so a read
// is reused only for the same head commit, base branch and base commit
// (a base moved back or changed lists more commits), and no longer than
// commitPeopleFor. Server.merges bounds how many are kept (mergeCacheMax).
type commitPeopleRead struct {
	head, base, baseSHA string    // what it was read for
	at                  time.Time // when it was read
	// people: the accounts, as PullCommitPeople gives them: lowercased
	// logins with their account IDs, so a read kept across a rename
	// still matches the renamed account by its ID (#2287).
	people  []github.CommitPerson
	tooMany bool // the list was full (github.ErrTooManyCommits)
}

// commitPeopleFor is how long a read of who made a pull request's commits
// is reused for the same head and base: the same commits always have the
// same people, so it only bounds how long a renamed account's old login is
// also left out (its account ID is matched either way, #2287).
const commitPeopleFor = 10 * time.Minute

// logins is the lowercased logins of r's people, each once, in order ("" left
// out); nil for no read.
func (r *commitPeopleRead) logins() []string {
	if r == nil {
		return nil
	}
	out := make([]string, 0, len(r.people))
	for _, p := range r.people {
		if p.Login != "" && (len(out) == 0 || out[len(out)-1] != p.Login) {
			out = append(out, p.Login)
		}
	}
	return out
}

// reusableFor says whether r may stand for a read of who made pr's commits
// now: the same head, base branch and base commit (none empty), and
// younger than commitPeopleFor.
func (r *commitPeopleRead) reusableFor(pr *github.PullDetail, now time.Time) bool {
	return r != nil && pr.Head.SHA != "" && pr.Base.SHA != "" && r.head == pr.Head.SHA &&
		r.base == pr.Base.Ref && r.baseSHA == pr.Base.SHA && now.Sub(r.at) < commitPeopleFor
}

// baseChangesRead is one read of when a pull request's base branch
// changed (PullBaseChanges), kept with the merge decision it was read for
// (in Server.baseReads) so the next decision on the same pull request doesn't
// read the timeline again (#2083). A base change changes the pull
// request's updated_at, so a read is reused only for the same head, base
// branch and updated_at: a change main → release → main between two
// decisions is seen. A zero updated_at (not sent) never reuses one (fail
// closed), and none is reused longer than a decision is (mergeCacheFor).
type baseChangesRead struct {
	head, base string    // the pull request's head commit and base branch it was read for
	updated    time.Time // the pull request's updated_at it was read for
	at         time.Time // when it was read
	changes    []time.Time
}

// reusableFor says whether r may stand for a read of pr's base changes
// now: the same head, base branch and non-zero updated_at, and younger
// than mergeCacheFor.
func (r *baseChangesRead) reusableFor(pr *github.PullDetail, now time.Time) bool {
	return r != nil && !pr.UpdatedAt.IsZero() && r.updated.Equal(pr.UpdatedAt) &&
		r.head == pr.Head.SHA && r.base == pr.Base.Ref && now.Sub(r.at) < mergeCacheFor
}

// prFactsListed is prFactsAsked, plus who made the pull request (prWho):
// Mergepace merges only an agent's pull request for a claimed task.
func (s *Server) prFactsListed(ctx context.Context, repo string, number int) (f mergerule.Facts, askedAt time.Time, who prWho, err error) {
	f, askedAt, err = s.prFactsRead(ctx, repo, number, &who)
	return f, askedAt, who, err
}

func (s *Server) prFactsRead(ctx context.Context, repo string, number int, who *prWho) (mergerule.Facts, time.Time, error) {
	// One read of the settings in force for the repository's current ID
	// decides both who counts as an agent and the rules: a replaced
	// repository's old agent lists aren't used (configChecked).
	cfg, err := s.repoConfigChecked(ctx, repo)
	if settingsStop(err) {
		return mergerule.Facts{}, time.Time{}, err
	}
	return s.prFactsWith(ctx, repo, number, cfg, who)
}

// outsideTask is the task pull request pr is for, for outside_paths: found
// as the usage numbers find it (workTask), but only for an agent's pull
// request (agent): a person's has no task Paths to be outside of (#1026,
// planner's answer 1). When the claims that tell can't be read, it is the
// branch and unread is true.
func outsideTask(ctx context.Context, s *Server, repo string, pr github.PullDetail, agent bool) (task string, unread bool) {
	if !agent {
		return "", false
	}
	task, err := workTask(ctx, s, repo, pr.Head.Ref, pr.Body)
	if err != nil && !errors.Is(err, errNoHistory) {
		return pr.Head.Ref, true
	}
	return task, false
}

// outsideFacts are Facts.Task, Facts.Outside and Facts.OutsideUnread for
// pull request pr with changed files: the files none of its task's Paths
// covers (events.Covers, as the usage numbers count them), the Paths
// counting the files its agents added to their claims (withAddedPaths). A
// task that names no files has nothing to be outside of. When the task or its
// Paths can't be read (outsideTask, taskPathsNow), unread is true and the
// condition holds: fail closed.
func (s *Server) outsideFacts(ctx context.Context, repo string, pr github.PullDetail, agent bool, files []string) (task string, outside []string, unread bool) {
	task, unread = outsideTask(ctx, s, repo, pr, agent)
	if task == "" || unread {
		return task, nil, unread
	}
	paths, ok := s.taskPathsNow(ctx, repo, task)
	if !ok {
		return task, nil, true
	}
	if len(paths) == 0 {
		return task, nil, false // it names no files
	}
	for _, f := range files {
		if !events.Covers(paths, f) {
			outside = append(outside, f)
		}
	}
	return task, outside, false
}

// taskPathsNow is task's Paths, with the files its agents added to their
// claims: the ready task's (Router.TaskPaths), or else those of its oldest
// saved claim (FirstTaskClaim), the one it was handed out with (a later
// claim to fix its pull request lists the files the pull request already
// changes, which would hide what went outside). It never reads the events
// kept in memory: they hold only the newest ones and start empty after a
// restart (#4325). None with ok true means the task is known to name no files
// (namesNoFiles). ok is false when they can't be read: no such task or
// saved claim, an error reading it or the files added to its claims, or a
// claim on everything (events.AllPaths: its paths couldn't all be kept) of a
// task not known to name none. Then the caller fails closed.
func (s *Server) taskPathsNow(ctx context.Context, repo, task string) (paths []string, ok bool) {
	if s.Router != nil {
		switch p, found := s.Router.TaskPaths(repo, task); {
		case len(p) > 0:
			return s.withAddedPaths(ctx, repo, task, p)
		case found && !namesNoFiles(ctx, s, repo, task):
			return nil, false // listed, and its Paths line or kept paths can't be read
		}
	}
	if s.FirstTaskClaim != nil {
		first, found, err := s.FirstTaskClaim(ctx, repo, task)
		if err != nil {
			s.Log.Warn("task paths unread: the first claim could not be read", "repo", repo, "task", task, "err", err)
			return nil, false
		}
		// Before the list: a Paths line taken off after the hand-out still
		// holds its work to what it named.
		if found && first.Paths != "" && first.Paths != events.AllPaths {
			return s.withAddedPaths(ctx, repo, task, first.Paths.List())
		}
	}
	return nil, namesNoFiles(ctx, s, repo, task)
}

// namesNoFiles reports whether task, on repo's list, has no Paths line and no
// paths a person kept (Router.NoPathsKnown); false while that can't be told.
func namesNoFiles(ctx context.Context, s *Server, repo, task string) bool {
	if s.Router == nil {
		return false
	}
	none, err := s.Router.NoPathsKnown(ctx, repo, task)
	if err != nil {
		s.Log.Warn("task paths unread: the task list could not be read", "repo", repo, "task", task, "err", err)
	}
	return err == nil && none
}

// withAddedPaths is paths plus the files task's agents added to their
// claims (add_files, #2749), so they count as inside the task's Paths: the
// saved claim_paths_added events (TaskAddedPaths, one bounded read per
// decision, #4389), never the events kept in memory, which hold only the
// newest ones and start empty after a restart. The task's claims
// themselves aren't read here: a claim to fix a pull request lists the
// files it already changes, which would hide what went outside. ok is
// false when the saved files can't be read (an error): the caller fails
// closed. Without TaskAddedPaths (no database) no added file is known, so
// each counts as outside: stricter, never looser.
func (s *Server) withAddedPaths(ctx context.Context, repo, task string, paths []string) ([]string, bool) {
	if s.TaskAddedPaths == nil {
		return paths, true
	}
	added, err := s.TaskAddedPaths(ctx, repo, task)
	if err != nil {
		s.Log.Warn("task paths unread: the files added to its claims could not be read", "repo", repo, "task", task, "err", err)
		return nil, false
	}
	return mergePaths(paths, added), true
}

// claimedPull says whether pull request pr is an agent's by its claim: an
// agent claimed its task through Mergepace, of any source, whatever its
// branch is called and whoever's account opened it. Without the saved
// claims the recent ones decide; any other read error counts as an agent's
// (claimedTasks: fail closed). A fork's stays a person's: it can name any
// claimed task, and an "agent" line may be the looser one.
func claimedPull(ctx context.Context, s *Server, repo string, pr github.PullDetail) bool {
	return !pr.Author().FromFork && s.claimedTasks(ctx, repo, append(prTasks(pr), route.ClosingRefs(pr.Body)...))
}

// prFactsWith is prFactsRead under cfg, the settings in force for repo
// that the caller already read (repoConfigChecked or repoConfigIn).
func (s *Server) prFactsWith(ctx context.Context, repo string, number int, cfg config.Config, who *prWho) (mergerule.Facts, time.Time, error) {
	owner, name, _ := strings.Cut(repo, "/")
	gh := pullReads(s, repo)
	pr, err := gh.GetPull(ctx, owner, name, number)
	if err != nil {
		return mergerule.Facts{}, time.Time{}, err
	}
	tried := triedMerged(ctx, pr, s.Now())
	if (pr.State != "open" || pr.Merged) && !tried {
		s.noteLateAgentMerge(repo, pr, cfg)
	}
	if err := notJudged(repo, pr, tried); err != nil {
		return mergerule.Facts{}, time.Time{}, err
	}
	who.said = prchecks.SaidIn(pr.Body)
	f := mergerule.Facts{Number: number, Head: pr.Head.SHA, Lines: pr.Additions + pr.Deletions, Added: pr.Additions, Draft: pr.Draft, Alerts: -1}
	// The head's age, for "Needs no tests" (#3435): a push moves the pull
	// request's updated_at, so the time since it is at most the time since
	// the push (other changes only make it younger, which is stricter). The
	// commit's own dates aren't used: whoever pushes sets them. Unread or
	// in the future, it stays zero and "Needs no tests" never counts.
	if !pr.UpdatedAt.IsZero() {
		if age := s.Now().Sub(pr.UpdatedAt); age > 0 {
			f.HeadAge = age
		}
	}
	for _, l := range pr.Labels {
		f.Labels = append(f.Labels, l.Name)
	}
	policy := cfg.Merge
	p := pr.Author() // a fork's branch is never an agent's
	p.Number = number
	who.opener = pr.User.Login
	byBranch := replay.IsAgent(p, cfg)
	f.ByAgent = byBranch
	// The server's minimum sees agents as the server's own agent
	// detection does, added to the repository's (more is stricter).
	floor, _, hasFloor := s.Config.Lock.MergeFloor(s.Config.Merge)
	who.serverAgent = hasFloor && replay.IsAgent(p, s.Config)
	// A setup change Mergepace opened on a mergepace/ branch (#2993) is a
	// person's to merge: at least 1 person approves it whatever the rules
	// say (Facts.Setup), and it never counts as a listed agent's, so
	// Mergepace's own merging skips it even when the App's bot is listed
	// or mergepace/ is an agent branch prefix. It only makes things
	// stricter, so a fork's branch needs no special case.
	f.Setup = mergerule.SetupBranch(pr.Head.Ref)
	// The App's own pull requests count as a listed agent's only when
	// Mergepace opened them itself for a hand-off (appagent.go, #6510).
	who.listed = s.listedAgentPull(ctx, repo, p, cfg) && !f.Setup
	who.tasks = prTasks(pr)
	who.closes = closedTasks(pr)
	// Each merge set at levels sees agents as its own detection does
	// (levelSetFacts): its level's, added to the repository's in force.
	who.agentBy = func(d levels.Detection) bool {
		c := cfg
		c.Agents.BranchPrefixes, c.Agents.Authors = d.BranchPrefixes, d.Authors
		return replay.IsAgent(p, c)
	}
	otherPerson := policy.Review.OtherPerson
	agentAuthors := slices.Clone(cfg.Agents.Authors)
	for _, set := range who.sets {
		// Read for every set, so each can be decided with its own facts;
		// what one set needs never counts less for another (stricter).
		otherPerson = otherPerson || set.Policy.Review.OtherPerson
		agentAuthors = append(agentAuthors, set.Agents.Authors...)
	}
	// The reads below that need only the pull request start now, together
	// (none waits on another's answer), and are taken in the order they
	// were read one after another before: a read that fails still fails
	// the decision there (fail closed), and the rest are stopped.
	reads := s.startFactReads(ctx, gh, owner, name, number, &pr, who.peopleKept, agentAuthors, cfg.CI.TrustedStatuses)
	defer reads.stop()
	// Anyone can name a branch without an agent's prefix (#1674), so a pull
	// request whose task an agent claimed through Mergepace is an agent's
	// too: more agents is stricter. Read whatever the lines in force ask:
	// more than opened_by depends on it (outsideFacts, needsPersonFacts,
	// and a preview of other rules).
	if !f.ByAgent {
		f.ByAgent = claimedPull(ctx, s, repo, pr)
		who.claimedAgent = f.ByAgent
	}
	// One whose landing label counts is an agent's for every set of rules
	// (#1563). Set before the reads below that ask it, so a change to agent
	// rules, settings or CI with no task still needs a person.
	if l, err := s.landedPull(ctx, repo, landlabel.Pull{Number: number, Branch: pr.Head.Ref, Labels: f.Labels, Fork: p.FromFork, Draft: pr.Draft}, cfg); err != nil {
		s.Log.Warn("merge check: couldn't read who put the landing label on, so it doesn't count", "repo", repo, "pr", number, "err", err)
	} else if l != "" {
		who.landLabel, who.claimedAgent, f.ByAgent = l, true, true
	}
	who.fork = p.FromFork
	who.conflict, who.base, who.baseSHA = pr.Mergeable != nil && !*pr.Mergeable, pr.Base.Ref, pr.Base.SHA
	who.carryOn = cfg.Merge.CarryOn()
	// The checks agents reported on this head (#154): shown in every
	// answer, and needed when merge.agent_checks is on here or in the
	// server's minimum. A read that fails counts as unread, never as
	// none failed (fail closed).
	who.agentChecks, f.AgentChecksUnread = s.readAgentChecks(ctx, repo, number, pr.Head.SHA)
	f.AgentChecks = ruleAgentChecks(who.agentChecks)
	// A removed file without a patch is typed in the base commit's tree,
	// so a deleted picture isn't taken for a submodule (#1848); one that
	// can't be read there still counts (fail closed).
	changes, err := reads.changes.Wait()
	if err != nil {
		return f, time.Time{}, err
	}
	// A moved submodule pointer counts as changing .gitmodules (risky).
	f.Files, f.Submodules = changes.Files, changes.Submodules
	f.Partial = changes.Entries < pr.ChangedFiles // GitHub stops listing at 3,000
	// outside_paths (#1026): the files outside its task's Paths. Read for
	// every decision (no host call), so a preview under other rules sees
	// them too.
	f.Task, f.Outside, f.OutsideUnread = s.outsideFacts(ctx, repo, pr, f.ByAgent, changes.Files)
	marks, _ := s.TaskHooks.(apperrors.IssueMarks)
	f.FromError, f.FromErrorUnread = apperrors.FixesError(ctx, marks, repo, slices.Concat(who.tasks, route.ClosingRefs(pr.Body), []string{f.Task}), s.Config.AppErrorsOffered(owner))
	// A task no person allowed that reaches agent rules, .mergepace.yml or
	// CI needs a person to merge (#4630; needsPersonFacts).
	hold := needsPersonHold(ctx, s.Router, repo, cfg, f)
	f.NeedsPerson, f.NeedsPersonFiles, who.noTask, who.plannerUnread = hold.Needs, hold.Files, hold.NoTask, hold.PlannerUnread
	f.NeedsPersonNoTask = who.noTask
	// Who can't approve this commit, nor make its CI green with a status
	// (#1632): the pull request's author, whoever wrote or committed its
	// head, and the agent accounts (bots, too, for approvals).
	heads, err := reads.accounts.Wait()
	if err != nil {
		return f, time.Time{}, err
	}
	author, committer := heads.author, heads.committer
	who.headPeople, who.headRead = []string{author.Login, committer.Login}, true
	untrusted := append([]string{pr.User.Login, author.Login, committer.Login}, agentAuthors...)
	// The pull request's author and the head commit's author and committer
	// are left out by account ID too, where one is at hand (#2083): their
	// IDs, against a review's or comment's own author ID and the
	// write-access lookup's. The login match stays (nothing looser).
	excludedIDs := map[int64]bool{}
	for _, id := range []int64{pr.User.ID, author.ID, committer.ID} {
		if id > 0 {
			excludedIDs[id] = true
		}
	}
	leftOutID := func(id int64) bool { return id > 0 && excludedIDs[id] }
	// Who wrote or committed any commit in the pull request, not only its
	// head (#1652). The commits are read at most once per decision, before
	// CI (#2046): a status from any of them doesn't make CI green either.
	// An earlier decision's read for the same head and base is reused
	// (who.peopleKept). Past GitHub's list (250 commits) the people of the
	// commits listed are used (peopleTooMany); any other read error fails
	// the decision (fail closed).
	who.peopleRead, err = reads.people.Wait()
	if err != nil {
		return f, time.Time{}, err
	}
	peopleRead, peopleTooMany := who.peopleRead.people, who.peopleRead.tooMany
	// They are left out by account ID too (#2287), as the head's author
	// and committer are: a renamed account that made an earlier commit
	// is still told by its ID. The login match stays (nothing looser).
	peopleList := who.peopleRead.logins()
	for _, p := range peopleRead {
		if p.ID > 0 {
			excludedIDs[p.ID] = true
		}
	}
	// Green means the base branch's required checks are on the head and
	// green, no check suite is still running, and no status from the
	// accounts above, nor from anyone who made a commit, made it so.
	// (Read by startFactReads, as soon as those were.)
	commitCI, err := reads.ci.Wait()
	if err != nil {
		return f, time.Time{}, err
	}
	ci := commitCI.State
	f.CIState, who.ciQueued, who.ciStoppedFrom = ci, commitCI.QueuedSince, commitCI.StoppedSince
	who.ciFailed, who.ciFailedMore = commitCI.Failed, commitCI.FailedMore
	who.requiredUnread, who.requiredLimited = commitCI.RequiredUnread, commitCI.RequiredRateLimited
	if ci == github.ChecksPassing {
		f.CI = mergerule.Passing
	} else {
		f.CI = mergerule.NotPassing
	}
	if n, err := reads.alerts.Wait(); err == nil {
		f.Alerts = n
	} else if !errors.Is(err, github.ErrNoAccess) {
		return f, time.Time{}, err
	}

	excluded := map[string]bool{}
	// own: the accounts left out above (and, with review.other_person on,
	// who built it), whose verdict comments are looked up even when GitHub
	// shows them as outsiders (skipVerdict), as the dispatcher looks up
	// the pull request's author and the agent accounts (writerOwn). Not
	// the people of earlier commits: the dispatcher reads those as anyone
	// else, so their requests for changes count the same way here.
	own := map[string]bool{}
	for _, l := range untrusted {
		if l != "" {
			excluded[strings.ToLower(l)] = true
			own[strings.ToLower(l)] = true
		}
	}
	// Nor can anyone who wrote or committed any commit in the pull request,
	// not only its head (#1652; read above, peopleList, which CI leaves
	// out too). A commit whose author and committer link to no account
	// excludes nobody. They are always left out, whether or not a review
	// or verdict could count, and never added to own (#2326): so a
	// "Request changes" comment from one of them counts the same way with
	// or without an unrelated review. Past GitHub's list (250 commits) not
	// everyone can be told, so no person's approval counts (tooMany, fail
	// closed), and the people of the commits listed are still left out,
	// trusted accounts included.
	tooMany := peopleTooMany
	for _, l := range peopleList {
		excluded[strings.ToLower(l)] = true
	}
	// With review.other_person on (#481, #1634), who built it: their own
	// GitHub reviews and verdicts don't count either, and approvals
	// through Mergepace count only from others (mergepaceApprovalsOn).
	// When that can't be read, the decision fails (fail closed).
	var built *builders
	if otherPerson {
		b, err := s.prBuildersOf(ctx, repo, builtFrom{pd: pr, files: changes.Files, partial: f.Partial, agent: byBranch, claimFor: claimFor(cfg)})
		if err != nil {
			return f, time.Time{}, err
		}
		built = &b
		who.built, who.builtIDs, who.builtKnown = b.logins, b.ids, true
		tooMany = tooMany || b.thereUnknown
		for l := range b.reviewers() {
			excluded[l] = true
			own[l] = true
		}
	}
	can := func(login string) bool {
		l := strings.ToLower(login)
		return !tooMany && l != "" && !excluded[l] && !strings.HasSuffix(l, "[bot]")
	}
	// Who may answer principles in a verdict comment (#3470): as for
	// approving comments, nobody left out above, never a bot, nobody past
	// GitHub's commit list. The maps aren't changed after this.
	who.answerers = &reviewAnswerers{excluded: excluded, tooMany: tooMany, ids: map[int64]bool{}, built: built}
	for id := range excludedIDs {
		who.answerers.ids[id] = true
	}
	if built != nil {
		for id := range built.ids {
			who.answerers.ids[id] = true
		}
	}
	writers := map[string]bool{}
	accountIDs := map[string]int64{} // login → its account ID, from the same lookup
	checks := 0
	// lookup says whether login has write access, asking under ctx; checked
	// is false when the lookup cap (maxReviewerChecks) stopped it before
	// asking.
	lookup := func(ctx context.Context, login string) (ok, checked bool, err error) {
		l := strings.ToLower(login)
		if ok, seen := writers[l]; seen {
			return ok, true, nil
		}
		if checks >= maxReviewerChecks {
			return false, false, nil
		}
		checks++
		perm, id, err := gh.Permission(ctx, owner, name, login)
		if err != nil {
			return false, false, err
		}
		ok = perm == "admin" || perm == "maintain" || perm == "write"
		writers[l] = ok
		if id > 0 {
			accountIDs[l] = id
		}
		return ok, true, nil
	}
	// builtByID says whether account ID id (0: not known) is one of who
	// built it (#1989, #1991): the ID of a review's or comment's own
	// author ties it to that account, whoever holds its login now, and
	// needs no lookup.
	builtByID := func(id int64) bool {
		return built != nil && id > 0 && built.ids[id]
	}
	// builtBy says whether login, written by account id (0: not known), is
	// one of who built it by account ID (#1989): a builder who renamed
	// their GitHub account after claiming isn't left out by login, but
	// keeps their ID. Both the author's own ID and the ID lookup read for
	// the login are checked (nothing looser than either); a login with
	// neither is matched by login alone (excluded), as before. It covers
	// GitHub reviews and verdicts, trusted reviewer accounts, and
	// connector sessions through Mergepace (by their login, through
	// writer).
	builtBy := func(login string, id int64) bool {
		return builtByID(id) || builtByID(accountIDs[strings.ToLower(login)])
	}
	// writerOf is the lookup for approvals by login, written by account id
	// (0: not known): past the cap, nobody else counts, and an error fails
	// the decision. With review.other_person on, a builder found by
	// account ID doesn't count either; one found by the author's own ID
	// isn't looked up.
	writerOf := func(login string, id int64) (bool, error) {
		if builtByID(id) || leftOutID(id) {
			return false, nil
		}
		ok, _, err := lookup(ctx, login)
		if err != nil || !ok {
			return false, err
		}
		return !builtBy(login, id) && !leftOutID(accountIDs[strings.ToLower(login)]), nil
	}
	writer := func(login string) (bool, error) { return writerOf(login, 0) }

	// When the base branch changed (#1631), read at most once and only
	// when a GitHub approval of the head (#1837), an approval through
	// Mergepace saved before bases were recorded, or a "Review on" verdict
	// needs it; an earlier decision's read for the same head, base branch
	// and updated_at is reused (who.baseKept, #2083). baseChangedSince says whether
	// the base changed at or after t, or that it can't be told (the
	// timeline can't be read, or is too long): then those approvals and
	// verdicts don't count, and a refused answer says why (who.baseUnread).
	var baseChanges []time.Time
	baseRead, baseKnown := false, false
	var baseErr error
	baseChangedSince := func(t time.Time) bool {
		if !baseRead {
			baseRead = true
			if k := who.baseKept; k.reusableFor(&pr, s.Now()) {
				baseChanges, baseKnown, who.baseRead = k.changes, true, k
			} else {
				at := s.Now()
				baseChanges, baseErr = gh.PullBaseChanges(ctx, owner, name, number)
				baseKnown = baseErr == nil
				switch {
				case baseKnown:
					who.baseRead = &baseChangesRead{head: pr.Head.SHA, base: pr.Base.Ref, updated: pr.UpdatedAt, at: at, changes: baseChanges}
				case errors.Is(baseErr, github.ErrTimelineTooLong):
					// Not a GitHub hiccup: the answer says what to do.
				default:
					s.Log.Warn("couldn't read when the pull request's base branch changed; approvals that need it don't count until it can be read", "repo", repo, "pr", number, "err", baseErr)
				}
			}
		}
		if !baseKnown {
			who.baseUnread = baseErr
		}
		return baseChangedAfter(baseChanges, baseKnown, t, 0, true)
	}
	// countsOnBase says whether an approval or verdict given at t counts:
	// may says whether its author may approve (write access and the
	// rest), and the base branch mustn't have changed since. Whichever
	// check saves a read goes first (#2083): before the timeline is read
	// (or while it can't be), may, so an approval by someone who can't
	// approve needs no timeline read and only approvals that would count
	// are said to be left out for it (who.baseUnread); once it is read,
	// the base check is free and saves a write-access lookup. Once it
	// turned out unreadable, nothing that needs it counts, so no lookup is
	// spent on it (#2101): the lookups (maxReviewerChecks) are kept for
	// what may still count, and the answer already says why
	// (who.baseUnread). Every order fails closed.
	countsOnBase := func(t time.Time, may func() (bool, error)) (bool, error) {
		if baseRead {
			if baseChangedSince(t) {
				return false, nil
			}
			return may()
		}
		ok, err := may()
		if err != nil || !ok {
			return false, err
		}
		return !baseChangedSince(t), nil
	}
	reviews, err := reads.reviews.Wait()
	if err != nil {
		return f, time.Time{}, err
	}
	// A request for changes on an earlier head still holds while the head
	// only merged the base branch in since (#1996): it reads as given on
	// the head. Only requests: an approval of an earlier head counts only
	// through its own carry-over (mergepaceApprovalsCarried).
	asksFold := askFoldOf(s, repo, number, pr.Head.SHA, carryFrom{base: pr.Base.Ref, baseSHA: pr.Base.SHA})
	reviews = asksFold.reviews(ctx, reviews, false)
	trusted := map[string]bool{}
	for _, l := range policy.Reviewers {
		trusted[strings.ToLower(l)] = true
	}
	// The accounts any merge set at levels trusts are counted here; each
	// set then keeps only those it trusts itself (levelSetFacts).
	for _, set := range who.sets {
		for _, l := range set.Reviewers {
			if l = strings.ToLower(strings.TrimSpace(l)); l != "" {
				trusted[l] = true
			}
		}
	}
	// Reviewer approvals, one per identity. An account and its own agent
	// sessions through Mergepace (<login>/<name>) are one reviewer group:
	// together they count as many as the sessions, and at least 1.
	need := policy.MostReviewers()
	if hasFloor {
		need = max(need, floor.MostReviewers())
	}
	for _, set := range who.sets {
		need = max(need, set.Policy.MostReviewers())
	}
	var tally reviewerTally
	trustedOK := map[string]codehost.Review{}   // trusted account → its latest review, while it approves this commit
	trustedAsks := map[string]codehost.Review{} // trusted account → its latest review, while it asks for changes on this commit
	latest := map[string]codehost.Review{}      // each person's latest review counts
	others := map[string]codehost.Review{}      // the latest review of each account left out (the author, agents, bots)
	for _, r := range reviews {
		l := strings.ToLower(r.Login)
		if r.Verdict == codehost.Comment || l == "" {
			continue
		}
		if excluded[l] || builtByID(codehost.AccountNumber(r.AccountID)) || leftOutID(codehost.AccountNumber(r.AccountID)) {
			// Left out of the rules, but the dispatcher may count it
			// (changeRequest), so changesAskedKnown reads it. A builder
			// found by the review's own author ID (#1991) is left out as
			// by login: their approval doesn't count, and their own change
			// request isn't another person's in changesAsked and the stats.
			others[l] = r
			continue
		}
		if trusted[l] {
			// A trusted reviewer account (often a bot): its approval of this
			// commit counts as a reviewer agent's, not as a person's. A later
			// review withdraws it.
			if r.Verdict == codehost.Approve && r.SHA == pr.Head.SHA {
				trustedOK[l] = r
			} else {
				delete(trustedOK, l)
			}
			if r.Verdict == codehost.RequestChanges && r.SHA == pr.Head.SHA {
				trustedAsks[l] = r
			} else {
				delete(trustedAsks, l)
			}
			continue
		}
		if !can(r.Login) {
			others[l] = r
			continue
		}
		latest[l] = r
	}
	people := make([]string, 0, len(latest))
	// lateAsks: outsiders whose newest review asks for changes on the
	// head. Their approvals never count, but a writer can show as an
	// outsider (#524) and the dispatcher looks every asker up
	// (changeRequest), so changesAsked still looks them up, after
	// everyone else (fail closed past the cap).
	var lateAsks []codehost.Review
	for l, r := range latest {
		if r.Standing == codehost.StandingOutsider {
			// No write access: never looked up for approvals, so outsiders
			// can't use up the lookups (maxReviewerChecks) before real
			// reviewers (#1651). Skipped here, after latest holds each
			// login's newest review, so an older review can never stand in
			// for a newer one.
			delete(latest, l)
			if r.Verdict == codehost.RequestChanges && r.SHA == pr.Head.SHA {
				lateAsks = append(lateAsks, r)
			}
			continue
		}
		people = append(people, l)
	}
	sort.Slice(lateAsks, func(i, j int) bool { // by login: the same order every time
		return strings.ToLower(lateAsks[i].Login) < strings.ToLower(lateAsks[j].Login)
	})
	// Likely writers first, then by login: the same order every time, in
	// case the lookup cap is reached.
	sort.Slice(people, func(i, j int) bool {
		gi, gj := latest[people[i]].Standing.Order(), latest[people[j]].Standing.Order()
		if gi != gj {
			return gi < gj
		}
		return people[i] < people[j]
	})
	for _, l := range people {
		r := latest[l]
		if r.Verdict != codehost.Approve || r.SHA != pr.Head.SHA {
			continue
		}
		// GitHub keeps an approval after the base branch changes unless
		// the branch's rules dismiss stale approvals, but it was about
		// another diff (#1837): it ends, as approvals through Mergepace do.
		ok, err := countsOnBase(r.At, func() (bool, error) { return writerOf(r.Login, codehost.AccountNumber(r.AccountID)) })
		if err != nil {
			return f, time.Time{}, err
		}
		if ok {
			f.Approvals++
			tally.addAccountOf(r.Login, codehost.AccountNumber(r.AccountID))
		}
	}
	accounts := make([]string, 0, len(trustedOK))
	for l := range trustedOK {
		accounts = append(accounts, l)
	}
	sort.Strings(accounts)
	for _, l := range accounts {
		// A trusted account that isn't a bot counts only while it has
		// write access (#1652): someone else could take over a renamed or
		// deleted login. Past the lookup cap or on an error it doesn't
		// count. A bot's login can't be registered by a person, so bots
		// aren't looked up. Past GitHub's commit list (tooMany) one that
		// isn't a bot may have made an unlisted commit, so it doesn't
		// count (#2046, fail closed); a bot that made a listed commit is
		// already left out.
		r := trustedOK[l]
		if tooMany && !strings.HasSuffix(l, "[bot]") {
			continue
		}
		ok, _ := countsOnBase(r.At, func() (bool, error) { // as for people (#1837)
			if strings.HasSuffix(l, "[bot]") {
				return true, nil
			}
			ok, checked, err := lookup(ctx, r.Login)
			return err == nil && checked && ok && !builtBy(r.Login, codehost.AccountNumber(r.AccountID)) && !leftOutID(accountIDs[l]), nil
		})
		if !ok {
			continue
		}
		tally.addAccountOf(r.Login, codehost.AccountNumber(r.AccountID))
		who.trustedCounted = append(who.trustedCounted, l)
	}
	// The default branch, for approvals saved before bases were recorded:
	// from the pull request, or read once from the repository when it
	// doesn't say. Unknown ("") counts as not the default branch.
	defaultBranch, defaultRead := "", false
	if pr.Base.Repo != nil && pr.Base.Repo.DefaultBranch != "" {
		defaultBranch, defaultRead = pr.Base.Repo.DefaultBranch, true
	}
	onBase := func(a approvals.Approval) bool {
		if a.Base == "" && !defaultRead {
			defaultRead = true
			if r, err := gh.GetRepo(ctx, owner, name); err == nil {
				defaultBranch = r.DefaultBranch
			}
		}
		return a.OnBase(pr.Base.Ref, defaultBranch, baseChangedSince)
	}
	if tally.count() < need {
		carry := carryFrom{on: who.carryOn, base: pr.Base.Ref, baseSHA: pr.Base.SHA}
		who.approvalsUnchecked = s.mergepaceApprovalsCarried(ctx, repo, number, pr.Head.SHA, carry, built, writer, onBase, func(a approvals.Approval) bool {
			// The server-wide access key can't approve on a GitHub App server (#423).
			// mergepaceApprovals drops such approvals before handing any,
			// so this is only a backstop should that ever change; no test
			// reaches it.
			if s.App != nil && a.TokenNonce == approvals.SharedToken {
				return false
			}
			tally.addApproval(a)
			if a.SHA != pr.Head.SHA {
				who.carriedFrom = a.SHA // carried over (#5062)
			}
			return tally.count() >= need
		})
	}
	// The comments are read at most once: for approvals still missing (a
	// read error then fails the decision), and for the stats.
	var comments []codehost.Note
	read := false
	if tally.count() < need {
		if comments, err = gh.ChangeNotes(ctx, owner, name, number); err != nil {
			return f, time.Time{}, err
		}
		read = true
	}
	want := "Review on " + pr.Head.SHA + ": Approve"
	if tally.count() < need {
		// Newest first, likely writers before the rest (#1651); outsiders
		// have no write access, so they are skipped without a lookup.
		var verdicts []codehost.Note
		for i := len(comments) - 1; i >= 0; i-- {
			if c := comments[i]; c.Standing != codehost.StandingOutsider {
				verdicts = append(verdicts, c)
			}
		}
		sort.SliceStable(verdicts, func(i, j int) bool {
			return verdicts[i].Standing.Order() < verdicts[j].Standing.Order()
		})
		for _, c := range verdicts {
			if tally.count() >= need {
				break
			}
			// An edited comment may have been changed by someone else with
			// write access, so it proves nothing about its author. A login
			// already counted (as an account or through its sessions) adds
			// nothing. A verdict written before the base branch changed
			// (or when that can't be told) was about another diff (#1631).
			if tally.hasOf(c.Login, codehost.AccountNumber(c.AccountID)) || !c.Unedited || !hasLine(c.Body, want) {
				continue
			}
			if !can(c.Login) {
				continue
			}
			ok, err := countsOnBase(c.At, func() (bool, error) { return writerOf(c.Login, codehost.AccountNumber(c.AccountID)) })
			if err != nil {
				return f, time.Time{}, err
			}
			if ok {
				tally.addAccountOf(c.Login, codehost.AccountNumber(c.AccountID))
			}
		}
	}
	f.Reviewers = tally.list()
	// The needed kinds of reviewers the head calls, and whose approval of
	// each is in (#1234): counted apart from the general one, with the same
	// checks (its key, its account's write access, its claims, who built
	// it, its base). A person's approval on the code host counts for each.
	if who.kindsErr == nil && len(who.kinds) > 0 {
		who.kindLines, who.kindAsks = s.kindLinesOn(ctx, repo, number, pr.Base.Ref, pr.Head.SHA, who.kinds, f, built, writer, onBase)
	}

	// The stats (ChangesAsked) come last, under their own short deadline: a
	// slow or rate-limited read for them must not slow or fail the decision.
	// They never fail: a read or lookup that errs, runs out of time or is
	// past the cap counts as not asking.
	sctx, cancel := context.WithTimeout(ctx, s.changesAskedFor())
	defer cancel()
	unsure := false // a lookup the stats needed failed or was past the cap
	statsWriter := func(login string) (ok, checked bool) {
		ok, checked, err := lookup(sctx, login)
		if err != nil || !checked {
			unsure = true
			return false, false
		}
		return ok, checked
	}
	commentsOK := read
	asks := make([]codehost.Review, 0, len(trustedAsks))
	for _, r := range trustedAsks {
		asks = append(asks, r)
	}
	sort.Slice(asks, func(i, j int) bool { // as people: by lowercased login
		return strings.ToLower(asks[i].Login) < strings.ToLower(asks[j].Login)
	})
	// As for approvals, a trusted account that isn't a bot asks only while
	// it has write access (#1652).
	kept := asks[:0]
	for _, r := range asks {
		if strings.HasSuffix(strings.ToLower(r.Login), "[bot]") {
			kept = append(kept, r)
		} else if ok, checked := statsWriter(r.Login); ok && checked {
			kept = append(kept, r)
		}
	}
	asks = kept
	var folded []codehost.Note // comments as the requests read them (asksFold), once
	foldedDone := false
	askedWith := changesAskedWith(asks, people, latest, lateAsks, pr.Head.SHA, own, statsWriter, func() ([]codehost.Note, bool) {
		if !read {
			read = true
			var rerr error
			comments, rerr = gh.ChangeNotes(sctx, owner, name, number)
			commentsOK = rerr == nil // for the stats only: no answer, not an error
		}
		if !foldedDone && commentsOK {
			foldedDone = true
			folded = asksFold.notes(sctx, comments)
		}
		return folded, commentsOK
	})
	f.ChangesAsked, who.changesAskedBy, who.changesAskedLine = askedWith.asked, askedWith.by, askedWith.line
	if askedWith.asked {
		who.changesAskedNote = asksFold.noteFor(askedWith.by, askedWith.at)
	}
	askedAt := askedWith.at
	who.changesKnown = f.ChangesAsked || changesAskedKnown(commentsOK && !unsure, comments, others, pr.Head.SHA)
	if commentsOK {
		asking, approving := verdictComments(comments, pr.Head.SHA, own, statsWriter)
		for _, c := range asking {
			s.noteReviewComment(repo, number, pr.Head.SHA, c, verdictChangesAsked)
		}
		for _, c := range approving {
			s.noteReviewComment(repo, number, pr.Head.SHA, c, verdictApproved)
		}
	}
	return f, askedAt, nil
}

// changesAskedKnown says whether a reading of Facts.ChangesAsked that found
// nothing asked can be trusted to mean nothing asks for changes on head: ok
// (the comments were read, and no write-access lookup failed or was past the
// cap), the list of comments isn't full (commentsMax: the newest may be
// missing, and approvedLater then lets every asking review go), and no
// review the reading leaves out (others: each left-out account's latest
// review: the pull request's author, whoever made the head, the agent
// accounts and bots) asks for changes on head, as the dispatcher may count
// those (changeRequest). Anything it can't tell is "not known": the hold
// stays (fail closed).
//
// A left-out review counts here whoever wrote it, a bot or an account
// without write access included, though only a writer's request holds the
// head (changeRequest looks that up): deliberate. Looking up write access
// here would spend the decision's lookups (maxReviewerChecks) on accounts
// the rules leave out, and the cost is bounded: such a reading only keeps
// the dispatcher's hold until the dispatcher reads the head again (at
// most dispatchSeenFor), and that reading decides.
func changesAskedKnown(ok bool, comments []codehost.Note, others map[string]codehost.Review, head string) bool {
	if !ok || len(comments) >= commentsMax {
		return false
	}
	for _, r := range others {
		if r.Verdict == codehost.RequestChanges && r.SHA == head {
			return false
		}
	}
	return true
}

// The verdicts a review event records (events.Review's Detail starts with
// one), as the webhook records a review on the git host.
const (
	verdictChangesAsked = "changes_asked"
	verdictApproved     = "approved"
)

// noteReviewComment records a review event with verdict (verdictChangesAsked
// or verdictApproved) for a verdict comment by an account with write access
// (verdictComments: "Review on <head>: Request changes", which counts for
// Facts.ChangesAsked, or "Review on <head>: Approve", so the stats count the
// pull request as reviewed, #2756) (design, "What is recorded"), once per
// comment: events.Log.AddOnce keeps the comment's key (verdict, pull
// request, head, author, written time) and checks and adds under one lock,
// so later decisions, or two at once, don't record it again; after a restart
// a review event with the same verdict, head and author made at or after
// the comment was written counts as this one. The event carries the time it
// is recorded, so the Activity list stays in order. Never the comment's
// text. It is for the events and stats only: it decides nothing.
func (s *Server) noteReviewComment(repo string, pr int, head string, note codehost.Note, verdict string) {
	if note.Login == "" || note.At.IsZero() {
		return
	}
	e := events.Event{Repo: repo, Kind: events.Review, PR: pr, Agent: note.Login,
		Detail: verdict + " " + head12(head)}
	kind := "review-comment" // the key a request for changes has always had
	if verdict != verdictChangesAsked {
		kind = "review-comment-" + verdict
	}
	key := fmt.Sprintf("%s %d %s %s %s", kind, pr, head, strings.ToLower(note.Login),
		note.At.UTC().Format(time.RFC3339Nano))
	s.Events.AddOnce(e, key, note.At)
}

// askingComments are the unedited comments asking for changes on head
// (asksChanges: "Review on <head>: Request changes", or with one word
// before "review") by accounts with write access, oldest first: each is a review
// event (design, "What is recorded"), even when another verdict came after
// it, so two reviewers asking between two decisions are both recorded. An
// author past the lookup cap, or whose lookup fails, is left out (the stats
// are best-effort). Unlike commentAsking and approvedLater it doesn't give up
// on a full list (commentsMax): it decides nothing, and a missing newest
// comment only goes unrecorded. Two asking comments from one account on one
// head, seen at the same decision, give one event: the event recorded for
// the first is made after the second was written, so noteReviewComment's
// fallback (a review event for the same head and author since the comment)
// matches it.
//
// Outsiders' comments (skipVerdict) are looked up after everyone else's
// (#2046): a writer can show as an outsider (#524), and the dispatcher holds
// the head for them too. Each person is looked up once, at their newest
// asking comment (#2326): the answer stands for their older ones, so a
// lookup that fails or is past the cap isn't asked again for each, so that
// person's older asking comments aren't recorded either (events and stats
// only: holds are the dispatcher's).
func askingComments(comments []codehost.Note, head string, own map[string]bool, writer func(string) (ok, checked bool)) []codehost.Note {
	asking, _ := verdictComments(comments, head, own, writer)
	return asking
}

// mergeAnswer is what can_merge returns.
type mergeAnswer struct {
	Repo string `json:"repo"`
	PR   int    `json:"pr"`
	// Head is the commit the answer is about: merge exactly this commit.
	Head string `json:"head"`
	// AgentChecks are the checks agents reported on Head (report_checks,
	// #154). They never replace the code host's required checks.
	AgentChecks []agentCheckOut `json:"agent_checks,omitempty"`
	Checked     time.Time       `json:"checked"`
	CI          string          `json:"ci"` // passing, failing, pending, stopped or none
	Draft       bool            `json:"draft,omitempty"`
	// WaitsForCI: the answer would change once CI is green (so "don't
	// merge" may only mean "not yet").
	WaitsForCI bool `json:"waits_for_ci,omitempty"`
	// noTests: no check at all ran on Head (CI is none) and every set of
	// rules the decision was made with counted its tests as passing under
	// "Needs no tests" (chainNoTests, #3912). Mergepace's own actions then
	// treat the head as if CI passed (testsPass). Kept in memory only.
	noTests bool
	mergerule.Decision
	// RulesFrom is the level whose rules are in force for the repository
	// (the rules `rule` and `rule_name` come from, unless DecidedByFloor
	// is set), with locked: true when that level locks them. Empty while
	// settings at levels aren't read.
	RulesFrom *levelOut `json:"rules_from,omitempty"`
	// DecidedByFloor is the level of the "only stricter" set that decided,
	// when one above the rules in force did (the server's minimum, an
	// organization's or a project's).
	DecidedByFloor *levelOut `json:"decided_by_floor,omitempty"`
	// settingsKey is the repository's chain of settings versions the
	// decision was made with (levelsRead.key; "" while the switch is
	// off): the merge rules check records it. Kept in memory only.
	settingsKey string
	MergeWith   string `json:"merge_with,omitempty"` // when allowed: how to merge exactly that commit
	// changesAsked: a reviewer asked for changes on Head
	// (Facts.ChangesAsked), at changesAskedAt (when the newest such verdict
	// was given). Kept with the decision for Stuck now (changesAskedOn) and
	// for the hold (changesHeld): can_merge says so and doesn't allow
	// merging (holdChanges, #881), and Mergepace doesn't merge that head
	// itself (mergeAllowed). Never sent as a field of its own, and the
	// rules don't read it, so the merge check's verdict doesn't change.
	// changesKnown: that reading could tell (prWho.changesKnown).
	// reviewInOnceGreen: the tests of Head are still running and the review
	// it needs is in: with them passing, the rules would allow it (or ask
	// only for agent checks). Such a head waits for its tests, not for a
	// review (#5805). Kept in memory only.
	reviewInOnceGreen bool
	changesAsked      bool
	changesAskedAt    time.Time
	changesKnown      bool
	changesAskedBy    string // who asked (changesAsked's by)
	// changesAskedLine is the first line of what they wrote (reviewLine):
	// outside text, quoted on the change's page as the reviewer's words,
	// never acted on (#1807). Kept in memory only, with the verdict.
	changesAskedLine string
	// changesAskedNote says, when that request was asked on an earlier
	// head and still holds over commits that only merged the base branch
	// in (#1996), why: Mergepace's own words, never the reviewer's.
	changesAskedNote string
	// risky: the head touches a risky path (Policy.Risky), so its review
	// and any fix need a strong agent (#82). alerts: the repository has
	// open security alerts, or they couldn't be read (the alert line
	// counts that as matching), so its review needs a strong agent. Kept
	// in memory only.
	risky, alerts bool
	// alertsHold: nothing but security alerts that can't be read holds it
	// (alertsHold). Kept in memory only.
	alertsHold bool
	// byAgent: an agent the repository names opened it
	// (replay.IsListedAgent: an agent branch or agents.authors, never
	// another app's bot); only those are merged by Mergepace (Merging).
	// Kept in memory only.
	byAgent bool
	// authorClaimed: not byAgent, yet Mergepace merges it because its own
	// author claimed one of its tasks through Mergepace (agentsWork,
	// #3331). Set when the merge brake holds it (noteAuthorClaimed), so the
	// board's held reason counts it (mergesWaiting) with no read of its own.
	// Kept in memory only.
	authorClaimed bool
	// landLabel: the landing label Mergepace merges it by although no agent
	// claimed a task for it (agentsWork, #1563); "" when none counts. Kept
	// in memory only.
	landLabel string
	// tasks: the tasks the pull request does (prTasks); Mergepace merges
	// it only when an agent claimed one of them through Mergepace
	// (taskClaimed). Kept in memory only.
	tasks []string
	// closes: the tasks it closes (prWho.closes), not those it is "Part
	// of": Mergepace doesn't merge it while one waits for an answer to a
	// question (questionHeld, #2152). Kept in memory only.
	closes []string
	// noTask: it needs a person (Facts.NeedsPerson) and names no task
	// Mergepace can find, so Today offers no Allow (prWho.noTask). Kept in
	// memory only.
	noTask bool
	// plannerUnread: it needs a person (Facts.NeedsPerson) because its
	// task's planner record couldn't be read. Kept in memory only.
	plannerUnread bool
	// conflict: GitHub says Head has a merge conflict with base (the base
	// branch), seen on this head since conflictAt, so the dispatcher starts
	// a builder to fix it and Stuck now lists it. base also tells the
	// reviewer hand-outs which approvals still count (approvedAs: only
	// those given on this base). Kept in memory only: no event marks a
	// conflict, so after a restart it counts from then; "" is not known.
	conflict   bool
	base       string
	conflictAt time.Time
	// baseSHA: the base branch's commit Head was last compared with, and
	// dirs the folders Head changes (dirsAll: every one), for the
	// fresh-base rule (freshHold, #3757). Kept in memory only.
	baseSHA string
	// files are the files Head changes (for a reviewer's brief); kept in
	// memory only.
	files   []string
	dirs    []string
	dirsAll bool
	// carryOn: merge.approval_carries_over was on when Head was decided
	// (#5062), so the reads after the decision (hand-outs, principle
	// answers, approvedSince) see the approvals it counted. Kept in
	// memory only.
	carryOn bool
	// people: who wrote or committed any of Head's commits, as the
	// decision read them (commitPeopleRead; on a full list, the people of
	// the commits listed), so the dispatcher's re-read of failing CI
	// leaves their statuses out too (headCIFor, #2326). Kept in memory
	// only.
	people []string
	// headPeople: the head's own author and committer, as the decision
	// read them (prWho.headPeople), so the dispatcher's re-read of failing
	// CI needn't read the commit again (headCIFor); headRead is false when
	// the decision didn't read them. Kept in memory only.
	headPeople []string
	headRead   bool
	// ciQueued: since when a CI check on Head has waited for a runner
	// (prWho.ciQueued), so Stuck now can say CI hasn't started. Kept in
	// memory only.
	ciQueued time.Time
	// ciFailed, ciFailedMore: the failed check runs on Head (prWho's),
	// so the check run and Stuck now can name them. Kept in memory only.
	ciFailed     []github.FailedCheck
	ciFailedMore bool
	// ciStoppedAt: when Mergepace first saw CI stopped on Head (CI is
	// stopped), so Stuck now counts the ci_stopped item from then and a
	// later verdict change doesn't move it. Zero when CI isn't stopped.
	// Kept in memory only, so after a restart it counts from then: the
	// merge check's "failure" events don't say whether CI stopped or
	// failed, so they can't date the stop.
	ciStoppedAt time.Time
	// allowedAt: since when the rules allowed Head (before any hold, so a
	// pull request the merges-per-hour brake holds still has a date), so
	// Stuck now counts approved_not_merged from then. Zero when they don't
	// allow it. Kept in memory only.
	allowedAt time.Time
	// facts are what the decision was made from (keptFacts; cut when the
	// file list wasn't kept), so the Rules
	// page can decide the same pull request again under rules nobody saved
	// yet without reading the git host (rulesprs.go); hasFacts says they
	// were read. Kept in memory only.
	facts         mergerule.Facts
	hasFacts, cut bool
	// checklist: what the pull request checklist finds missing (#6108),
	// for the merge rules check's summary. It only reports: nothing
	// decides from it. Kept in memory only, never sent.
	checklist []prchecks.Item
	// answerers: whose verdict comments on Head may answer principles
	// (prWho.answerers). Kept in memory only; never changed once set.
	answerers *reviewAnswerers
	// sortedBy: how the facts sorted approvals (approvalsKey of the
	// policy, taken before the read).
	sortedBy string
	// brake: the title saved with a hold (mainHold, freshHold, a merge
	// train), "" otherwise; hold: its words on the check. Never sent.
	brake string
	hold  checkmsg.Hold
	// wasAllowed: the rules allowed the head (its review in) before a hold
	// (the pause, the brake, a fresh base) made the answer "not now". Lets
	// reviewIsIn tell a held approved head from a held unreviewed one
	// (#5480). Never sent.
	wasAllowed bool
	// phase: what the pull request waits on and the line that decided
	// (stats.Phase), recorded as pr_phase by notePhase. Left empty for a
	// pull request no agent opened (!byAgent): the Timeline leaves those
	// out, so they get no rows. Never sent.
	phase stats.PhaseResult
	// sharedHeld: the rules allowed it, but what the other server copies
	// recorded lately couldn't be read (events.Log.SharedKnown) (#919).
	// Only a flag: Allowed, Needs and Outcome stay as the rules decided,
	// so the kept decision, the posted check and the hand-outs are
	// unchanged; the two places a merge happens apply it (can_merge in
	// holdChangesPaused, Mergepace's own merge in mergeAllowed). Never
	// sent; a "yes" is never reused anyway.
	sharedHeld bool
	// levelsUnread: not decided, because the settings at levels in force
	// can't be read or used yet (levelsNotYet); Why says so. Never sent.
	levelsUnread bool
	// fixMain: ans's pull request is the fix for main's current break, as
	// mainHold read main (isFixForMain), so Mergepace's own merge
	// (mergeAllowed) lets it past the brake without reading main again.
	// False until mainHold ran, or when main couldn't be read (fail
	// closed). Never sent.
	fixMain bool
	// kindLines: where each needed kind of reviewer the head calls stands
	// (#1234), for the merge check's list; kindsHeld: the rules allowed
	// it but a needed kind hasn't approved (or the kinds can't be read:
	// kindsUnread), so it isn't allowed (kindsHold). Never sent.
	kindLines   []approvals.KindLine
	kindAsks    []approvals.ChangeRequest
	kindsHeld   bool
	kindsUnread bool
	// rulesWait: a rule the reviewer checks (Block merge or Send back) has
	// no answer on Head yet, so a reviewer agent is needed whatever the
	// merge rules ask (noteRulesWait, #1520). fork: it comes from another
	// repository, so none is started for that. Kept in memory only.
	rulesWait, fork bool
	// mergeHeld: why Mergepace's own merge of this allowed head waits, in
	// words, with when it tries again where that is known (holdMerge,
	// #3543); "" while nothing holds it. Set on the kept decision only,
	// so repo_status's held says it. Never sent.
	mergeHeld string
}

// testsPass reports whether Mergepace's own actions (its merge, its
// reviewer, the ready counts) may treat ans's head as tested: CI passed on
// it, or no check ran and the merge decision counted "Needs no tests"
// (noTests, #3912). Failing, pending or stopped checks never count.
func (ans mergeAnswer) testsPass() bool {
	return ans.CI == github.ChecksPassing || (ans.CI == github.ChecksNone && ans.noTests)
}

// chainNoTests reports whether every set in chain counts its pull
// request's tests as passing under its own "Needs no tests" (noTestsCovered):
// a set that doesn't (a server minimum with no such folders, say) keeps
// the head waiting for tests, so nothing gets looser than the strictest
// set allows. An empty chain counts nothing.
func chainNoTests(chain []mergerule.Set) bool {
	if len(chain) == 0 {
		return false
	}
	for _, set := range chain {
		if !noTestsCovered(set.Policy, set.Facts) {
			return false
		}
	}
	return true
}

// sharedUnknownWhy is what a merge decision says while what the other
// server copies recorded lately can't be read (#919).
const sharedUnknownWhy = "Mergepace couldn't check just now what its other copies merged lately, so nothing merges until it can."

// "Not yet" decisions are reused briefly: one costs up to about 75 GitHub
// reads. "Yes" is never reused.
const (
	mergeCacheFor = 30 * time.Second
	mergeCacheMax = 2000
)

type mergeEntry struct {
	at   time.Time
	ans  mergeAnswer
	err  error
	done chan struct{} // closed when the read finishes
	// repoID: the repository's code host and ID the decision was made
	// for (repoIDRead.key). A decision for another ID isn't reused: the
	// repository was replaced, so its rules may be other ones.
	repoID string
	// levels: the repository's chain of versions the decision was made
	// with (levelsRead.key; "" while the switch is off). A decision for
	// another chain isn't reused: a setting at one of its levels changed.
	levels string
	// seen: the approvals made through Mergepace (every server copy's,
	// read from the database, #919) on the decided head, read right after
	// the decision. One that isn't among them makes the decision stale
	// (approvedSince). Nil when they weren't read: then it is always
	// stale. Set before done is closed.
	seen map[string]bool
	// check guards stale and the writes of checks: callers asking at
	// the same time whether e is stale ask the database once between
	// them (approvedSince); checks counts the answers.
	check  sync.Mutex
	checks atomic.Uint64
	stale  bool
	// people: for an entry under peopleKey only, the last read of who
	// made the pull request's commits (prWho.peopleRead), with at set to
	// when it was read and done closed; it holds no decision.
	people *commitPeopleRead
}

// baseEntry is a pull request's last read of when its base branch changed
// (#2083), kept in Server.baseReads under "repo#pr": bounded and evicted
// as the decisions are (mergeCacheMax, mergeCacheFor; keepBaseRead) and
// dropped when the rules change (forgetMerge), but kept when the decision
// is dropped (forgetPR) or not kept (a "yes"), as a decision made again
// then reads the same timeline.
type baseEntry struct {
	repoID string // the repository's code host and ID it was read for (repoIDRead.key)
	read   *baseChangesRead
}

// keepBaseRead keeps b as the last read of when the base branch of the
// pull request key ("repo#pr") changed, for repository ID repoID. At most
// mergeCacheMax are kept: when full, the biggest organization gives up its
// oldest read (makeRoom). s.mu must be held.
func (s *Server) keepBaseRead(key, repoID string, b *baseChangesRead, now time.Time) {
	if s.baseReads == nil {
		s.baseReads = map[string]baseEntry{}
	}
	if _, ok := s.baseReads[key]; !ok {
		makeRoom(s.baseReads, mergeCacheMax, func(e baseEntry) time.Time { return e.read.at }, nil)
	}
	s.baseReads[key] = baseEntry{repoID: repoID, read: b}
}

// mergeEntryAt is when a decision was made (zero while it is being read).
func mergeEntryAt(e *mergeEntry) time.Time { return e.at }

// mergeEntryBusy reports whether a read for e is still going: callers wait
// on its done channel, so it is never evicted.
func mergeEntryBusy(e *mergeEntry) bool {
	if e.done == nil {
		return false
	}
	select {
	case <-e.done:
		return false
	default:
		return true
	}
}

// cacheOrg is the group a cache key ("owner/repo#pr...", lower case)
// belongs to: its owner.
func cacheOrg(key string) string {
	org, _, _ := strings.Cut(key, "/")
	return org
}

// makeRoom frees one place in m for a new key when it holds max entries
// and reports whether there is room. The biggest organization (ties: the
// one with the oldest entry) gives up its oldest entry, so one large
// organization never empties another's, and a full cache is never started
// again from empty. Entries for which busy says true are never dropped;
// when every entry of every organization is busy it returns false and the
// caller keeps the new one without caching. s.mu must be held.
func makeRoom[V any](m map[string]V, max int, at func(V) time.Time, busy func(V) bool) bool {
	if len(m) < max {
		return true
	}
	type oldest struct {
		key  string
		at   time.Time
		have bool
	}
	size := map[string]int{}
	old := map[string]oldest{}
	for k, v := range m {
		org := cacheOrg(k)
		size[org]++
		if busy != nil && busy(v) {
			continue
		}
		if o := old[org]; !o.have || at(v).Before(o.at) || (at(v).Equal(o.at) && k < o.key) {
			old[org] = oldest{k, at(v), true}
		}
	}
	best, bestOrg := oldest{}, ""
	for org, o := range old {
		if bestOrg == "" || size[org] > size[bestOrg] || (size[org] == size[bestOrg] && (o.at.Before(best.at) || (o.at.Equal(best.at) && org < bestOrg))) {
			best, bestOrg = o, org
		}
	}
	if bestOrg == "" {
		return false
	}
	delete(m, best.key)
	return true
}

// peopleKey follows "repo#pr" for the entry in Server.merges that keeps the
// last read of who made the pull request's commits (commitPeopleRead).
const peopleKey = "\x00people"

// kindLinesOn is where each needed kind of reviewer in kinds that the head
// sha calls (reviewkinds.Called: from f's files and labels; a list that
// isn't whole calls every needed kind) stands (#1234): approved when an
// approval through Mergepace of that kind, on sha itself, counts as the
// general reviewer's would (mergepaceApprovalsOn, with the same builders,
// write access and base checks), or one on an earlier commit that stays on
// base (kindStays, #1235) does, or by a person when a person's approval
// on the code host counts (f.Approvals). One that can't be checked just now
// waits (fail closed). A needed kind's saved request for changes
// (request_changes, #1514) holds it unless an approval of that kind given
// after it counts, or a person approved; while the requests can't be read,
// every needed kind waits. shown are the requests the check lists: those
// that hold, and each advice only kind's newest on the head.
func (s *Server) kindLinesOn(ctx context.Context, repo string, pr int, base, sha string, kinds []reviewkinds.Kind, f mergerule.Facts, built *builders,
	writer func(string) (bool, error), onBase func(approvals.Approval) bool) (_ []approvals.KindLine, shown []approvals.ChangeRequest) {
	whole := !f.Partial
	var called []approvals.NeededKind
	var advice []string
	byName := map[string]reviewkinds.Kind{}
	for _, k := range reviewkinds.Called(kinds, reviewkinds.Changes{Files: f.Files, Labels: f.Labels, Whole: whole}) {
		switch {
		case k.Needed():
			called = append(called, approvals.NeededKind{Name: k.Name, Files: k.Files})
			byName[k.Name] = k
		case !k.NoReview:
			advice = append(advice, k.Name)
		}
	}
	if len(called)+len(advice) == 0 {
		return nil, nil
	}
	// The kinds' change requests on the pull request (#1514), read once
	// from what was saved: while they can't be read, no needed kind's
	// approval counts (fail closed).
	asks, askErr := s.Approvals.Requests(ctx, repo, pr)
	if askErr != nil {
		s.Log.Warn("couldn't read the kinds' change requests; the kinds hold the pull request", "repo", repo, "pr", pr, "err", askErr)
	}
	// An advice only kind's newest request on the head shows; it holds
	// nothing.
	for _, k := range advice {
		if r, ok := approvals.NewestAsk(asks, k); ok && r.SHA == sha {
			shown = append(shown, r)
		}
	}
	if len(called) == 0 {
		return nil, append(shown, approvals.CouldntTryShown(asks, advice, nil, sha)...)
	}
	approvedAt := map[string]time.Time{} // by kind: its newest approval that counts
	kindApproved := func(kind string) (bool, string) {
		counts := func(at string, ok func(approvals.Approval) bool) (approved bool) {
			s.mergepaceApprovalsWhy(ctx, repo, pr, at, carryFrom{kind: kind}, built, writer, onBase, func(a approvals.Approval) bool {
				if ok(a) {
					approved = true
					if a.At.After(approvedAt[kind]) {
						approvedAt[kind] = a.At
					}
				}
				return false // every one, for the newest time
			}, nil)
			return approved
		}
		if counts(sha, func(approvals.Approval) bool { return true }) {
			return true, ""
		}
		at := s.kindStays(ctx, repo, pr, base, sha, byName[kind], counts)
		return at != "", at
	}
	type kindVerdict struct {
		ok bool
		at string
	}
	// Each kind's approvals are read once; while the requests can't be
	// read, none counts, so the kind waits.
	memo := map[string]kindVerdict{}
	verdict := func(kind string) (bool, string) {
		if v, done := memo[kind]; done {
			return v.ok, v.at
		}
		v := kindVerdict{}
		if askErr == nil {
			v.ok, v.at = kindApproved(kind)
		}
		memo[kind] = v
		return v.ok, v.at
	}
	lines := approvals.KindLinesAsked(called, f.Files, whole, f.Approvals > 0, verdict, func(kind string) (approvals.ChangeRequest, bool) {
		r, ok := approvals.NewestAsk(asks, kind)
		if !ok || r.Advice {
			return approvals.ChangeRequest{}, false
		}
		verdict(kind) // its newest approval's time
		if !r.Stands(approvedAt[kind]) {
			return approvals.ChangeRequest{}, false
		}
		shown = append(shown, r)
		return r, true
	})
	return lines, append(shown, approvals.CouldntTryShown(asks, advice, lines, sha)...)
}

// kindsHold holds ans, decided with who, while a needed kind of reviewer
// its head calls hasn't approved (#1234): on top of what the rules ask, so
// it is never looser. Kinds that can't be read hold it too (fail closed).
// The rules' own outcome and needs stay, so no general reviewer is started
// again for it: the dispatcher starts the waiting kinds (kindsWaiting).
func kindsHold(ans *mergeAnswer, who *prWho) {
	ans.kindLines, ans.kindAsks = who.kindLines, who.kindAsks
	if who.kindsErr != nil {
		ans.kindsUnread = true
		if ans.Allowed {
			ans.Allowed, ans.kindsHeld = false, true
			ans.Why += " " + kindsUnreadWhy
		}
		return
	}
	waiting := approvals.Waiting(who.kindLines)
	if len(waiting) == 0 || !ans.Allowed {
		return
	}
	ans.Allowed, ans.kindsHeld = false, true
	if asked := approvals.Asked(who.kindLines); len(asked) > 0 {
		ans.Why += " " + KindsAskedWhy(asked)
		if len(asked) == len(waiting) {
			return
		}
		waiting = slices.DeleteFunc(waiting, func(k string) bool { return slices.Contains(asked, k) })
	}
	ans.Why += " " + KindsWaitWhy(waiting)
}

// KindsAskedWhy is the sentence a decision held by needed kinds of
// reviewers that asked for changes adds (#1514): who asked, and what lifts
// it.
func KindsAskedWhy(kinds []string) string {
	return fmt.Sprintf("The %s %s asked for changes: a builder fixes them, then the same %s again, or a person with write access approves it.",
		wording.AndList(kinds), wording.Plural(len(kinds), "reviewer", "reviewers"),
		wording.Plural(len(kinds), "reviewer approves", "reviewers approve"))
}

// kindsUnreadWhy is what a decision held because the kinds of reviewers
// can't be read says.
const kindsUnreadWhy = "Mergepace can't read this repository's kinds of reviewers just now, so it doesn't merge until it can: try again in a minute."

// KindsWaitWhy is the sentence a decision held by needed kinds of
// reviewers adds: which reviews it waits for, and who can give them.
func KindsWaitWhy(kinds []string) string {
	return fmt.Sprintf("It waits for the %s %s: %s needed on top of the rules. Mergepace starts %s, or a person with write access approves it.",
		wording.AndList(kinds), wording.Plural(len(kinds), "review", "reviews"), wording.Plural(len(kinds), "that kind of reviewer is", "those kinds of reviewers are"),
		wording.Plural(len(kinds), "that reviewer", "those reviewers"))
}

// approvalKey names one approval for mergeEntry.seen. The time is the
// approving copy's, only used to tell an approval made again under the
// same name from the one seen: no clocks are compared.
func approvalKey(a approvals.Approval) string {
	return a.Agent + "\x00" + a.TokenNonce + "\x00" + a.Kind + "\x00" + a.At.UTC().Format(time.RFC3339Nano)
}

// approvalsSeen reads the approvals made through Mergepace that stand for
// ans.Head (headApprovals) for
// mergeEntry.seen; nil when there is no head, or they can't be read.
func (s *Server) approvalsSeen(ans mergeAnswer) map[string]bool {
	if ans.Head == "" || !s.Approvals.Shared() {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	list, err := s.headApprovalsAll(ctx, ans.Repo, ans.PR, ans.Head, ans.carryFrom())
	if err != nil {
		return nil
	}
	seen := make(map[string]bool, len(list))
	for _, a := range list {
		seen[approvalKey(a)] = true
	}
	return seen
}

// approvedSince says whether a reviewer agent approved e's head through
// Mergepace, on any server copy, since e was decided: an approval that
// isn't among those read right after the decision (mergeEntry.seen). A
// copy forgets its own decision when it records an approval (forgetPR);
// this catches those recorded on another copy, whatever the copies'
// clocks say. If the approvals can't be read (now, or after the
// decision), it says yes, so the decision is made again. Callers asking
// at the same time share one answer: one that waited while another asked
// takes that answer, read after it asked.
func (s *Server) approvedSince(repo string, number int, e *mergeEntry) bool {
	// A "yes" (only ever handed to the callers that waited on it) has no
	// more to learn from a new approval.
	if e.ans.Allowed || e.ans.Head == "" || !s.Approvals.Shared() {
		return false
	}
	asked := e.checks.Load()
	e.check.Lock()
	defer e.check.Unlock()
	if e.checks.Load() != asked {
		return e.stale // read while this caller waited
	}
	stale := e.seen == nil
	if !stale {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		list, err := s.headApprovalsAll(ctx, repo, number, e.ans.Head, e.ans.carryFrom())
		cancel()
		stale = err != nil
		for _, a := range list {
			if !e.seen[approvalKey(a)] {
				stale = true
				break
			}
		}
	}
	e.stale = stale
	e.checks.Add(1)
	return stale
}

// mergeChain is the chain of rule sets a pull request is decided with
// (mergerule.DecideChain): the server's minimum first, when lock.merge in
// the server's file isn't open, then the repository's rules (policy, with
// its facts f). Once the switch is on, the repository's rules are the merge
// sets at levels (who.sets): every set locked "only stricter" above the
// set in force, top first, then the set in force (policy), each with its
// own facts (levelSetFacts). The server's minimum applies either way. It
// needs nothing but what the decision already read.
func (s *Server) mergeChain(policy mergerule.Policy, f mergerule.Facts, who *prWho) []mergerule.Set {
	var chain []mergerule.Set
	if floor, level, ok := s.Config.Lock.MergeFloor(s.Config.Merge); ok {
		chain = append(chain, mergerule.Set{Level: level, Policy: floor, Facts: floorFacts(f, policy, s.Config.Merge.Reviewers, who)})
	}
	if len(who.sets) == 0 {
		return append(chain, mergerule.Set{Policy: policy, Facts: f})
	}
	last := len(who.sets) - 1
	for _, set := range who.sets[:last] {
		chain = append(chain, mergerule.Set{Level: levels.SetName(set.Level), Policy: set.Policy, Facts: levelSetFacts(f, set, who)})
	}
	return append(chain, mergerule.Set{Policy: policy, Facts: levelSetFacts(f, who.sets[last], who)})
}

// levelOut names a level in an answer: its kind ("server", "org",
// "project", "repo"), its stable ID and the name people see. Locked is
// true on rules_from when that level locks the rules in force.
type levelOut struct {
	Level  string `json:"level"`
	ID     string `json:"id,omitempty"`
	Name   string `json:"name"`
	Locked bool   `json:"locked,omitempty"`
	ref    levels.Ref
}

func levelOutOf(r levels.Ref, locked bool) *levelOut {
	return &levelOut{Level: string(r.Kind), ID: r.ID, Name: r.Name, Locked: locked, ref: r}
}

// serverFloorOn reports whether the server's own minimum (lock.merge) is
// the first set of every merge chain (mergeChain).
func (s *Server) serverFloorOn() bool {
	_, _, ok := s.Config.Lock.MergeFloor(s.Config.Merge)
	return ok
}

// decidedLevels says which level's rules are in force (the last set of the
// chain) and, when the set at index decided below that one's own, which
// level's floor did. The chain is the server's minimum (when serverFloor),
// then one set per levels.MergeSet (just the repository's own while none).
func decidedLevels(decided, chainLen int, sets []levels.MergeSet, lv *levelsRead, serverFloor bool) (from, floor *levelOut) {
	if len(sets) > 0 {
		locked := lv != nil && lv.eff.Get(levels.Merge).LockedBy != nil
		from = levelOutOf(sets[len(sets)-1].Level, locked)
	}
	if decided < 0 || decided >= chainLen-1 {
		return from, nil
	}
	if serverFloor {
		if decided == 0 {
			return from, levelOutOf(levels.Ref{Kind: levels.Server, Name: "this server"}, false)
		}
		decided--
	}
	if decided < len(sets)-1 {
		floor = levelOutOf(sets[decided].Level, false)
	}
	return from, floor
}

// lineWords names the line of p that decided d: "Line 2 (Risky files)",
// or "Everything else".
func lineWords(d mergerule.Decision, p mergerule.Policy) string {
	if d.Rule <= 0 || d.Rule > len(p.Rules) {
		return "Everything else"
	}
	if n := p.Rules[d.Rule-1].Name; n != "" {
		return fmt.Sprintf("Line %d (%s)", d.Rule, n)
	}
	return fmt.Sprintf("Line %d", d.Rule)
}

// levelSetFacts are f as a merge set at levels sees them (projects design,
// "Only stricter": each set with its own facts):
//   - its risky files are the set's list (levels.MergeSet.RiskyFiles: its
//     level's, added to the repository's in force);
//   - an agent's pull request by the set's own agent detection, or because
//     an agent claimed its task;
//   - a trusted reviewer account's approval counts only when the set trusts
//     the account: one trusted only below the set's level doesn't.
func levelSetFacts(f mergerule.Facts, set levels.MergeSet, who *prWho) mergerule.Facts {
	ff := f
	ff.RiskyFiles = slices.Clone(set.RiskyFiles)
	ff.ByAgent = who.claimedAgent || (who.agentBy != nil && who.agentBy(set.Agents))
	drop := map[string]bool{}
	for _, l := range who.trustedCounted {
		if len(set.Trusted([]string{l})) == 0 {
			drop[strings.ToLower(l)] = true
		}
	}
	if len(drop) > 0 {
		ff.Reviewers = slices.DeleteFunc(slices.Clone(f.Reviewers), func(r string) bool { return drop[strings.ToLower(r)] })
	}
	return ff
}

// floorFacts are f as the server's minimum sees them (projects design, "Only
// stricter": each set is decided with its own facts):
//   - its risky files are the server's list (mergerule.Sensitive) added to
//     the repository's list in force (policy.RiskyPaths, found entries
//     included);
//   - an agent's pull request by the server's agent detection too;
//   - a trusted reviewer account counts only when the server trusts it
//     (serverTrusted, the server file's merge.reviewers): a repository
//     can't weaken the minimum by trusting its own.
func floorFacts(f mergerule.Facts, policy mergerule.Policy, serverTrusted []string, who *prWho) mergerule.Facts {
	ff := f
	ff.RiskyFiles = append(append(slices.Clone(mergerule.Sensitive), f.RiskyFiles...), policy.RiskyPaths()...)
	ff.ByAgent = f.ByAgent || who.serverAgent
	drop := map[string]bool{}
	for _, l := range who.trustedCounted {
		if !slices.ContainsFunc(serverTrusted, func(t string) bool { return strings.EqualFold(strings.TrimSpace(t), l) }) {
			drop[strings.ToLower(l)] = true
		}
	}
	if len(drop) > 0 {
		ff.Reviewers = slices.DeleteFunc(slices.Clone(f.Reviewers), func(r string) bool { return drop[strings.ToLower(r)] })
	}
	return ff
}

// decideMerge applies repo's rules to pull request number, reusing a
// decision made in the last 30 seconds (or one being made now) for the
// repository with the same ID.
func (s *Server) decideMerge(ctx context.Context, repo string, number int) (mergeAnswer, error) {
	key := strings.ToLower(repo) + "#" + strconv.Itoa(number)
	// A try on a merged pull request notes nothing and is kept apart: no
	// other question ever takes its answer.
	tried := triesMerged(ctx)
	if tried {
		key += "#try"
	}
	// The ID first: a decision kept for an earlier repository with this
	// name isn't reused, and the rules are read for this ID only. Read
	// without the caller's cancel (readRepoID has its own time limit): a
	// caller that gave up would otherwise read "ID unknown".
	rid := s.readRepoID(context.WithoutCancel(ctx), repo)
	unknown := rid.byID && rid.id == ""
	// Once the switch is on, the settings at levels in force, read once
	// for the whole decision (kept in memory; read again when the settings
	// version moved). Until they can be read nothing is decided: "not
	// yet", saying why. A decision kept for another chain of versions isn't
	// reused.
	lv, lerr := s.readLevels(context.WithoutCancel(ctx), repo, rid)
	if levelsNotRead(lerr) {
		return s.levelsNotYet(ctx, repo, number, lerr)
	}
	var levelsKey string
	if lv != nil {
		levelsKey = lv.key
	}
	var now time.Time
	for {
		now = s.Now()
		s.mu.Lock()
		if s.merges == nil {
			s.merges = map[string]*mergeEntry{}
		}
		e, ok := s.merges[key]
		if !ok || e.repoID != rid.key() || e.levels != levelsKey || !(e.at.IsZero() || now.Sub(e.at) < mergeCacheFor) {
			break // s.mu held: decide here
		}
		s.mu.Unlock()
		select {
		case <-e.done:
		case <-ctx.Done():
			return mergeAnswer{}, ctx.Err()
		}
		if e.err != nil || !s.approvedSince(repo, number, e) {
			return e.ans, e.err
		}
		// An approval came in on another server copy since: the first
		// caller to see it drops the decision and decides again; the
		// others, back at the top, wait on that new decision.
		s.mu.Lock()
		if s.merges[key] == e {
			delete(s.merges, key)
		}
		s.mu.Unlock()
	}
	// The last read of when the base branch changed (Server.baseReads);
	// prFactsWith checks it against the head, the base branch, updated_at
	// and its age.
	var keptBase *baseChangesRead
	if b, ok := s.baseReads[key]; ok && b.repoID == rid.key() {
		keptBase = b.read
	}
	pkey := key + peopleKey
	var keptPeople *commitPeopleRead
	if b := s.merges[pkey]; b != nil && b.repoID == rid.key() {
		keptPeople = b.people
	}
	e := &mergeEntry{done: make(chan struct{}), repoID: rid.key(), levels: levelsKey}
	who := prWho{baseKept: keptBase, peopleKept: keptPeople}
	// A read for an ID that can't be read just now (it decides nothing)
	// doesn't take the place of a decision being made for the real ID:
	// the callers waiting there keep it.
	// When every entry of the biggest organization is still being read,
	// this one is kept without caching: nothing waiting is dropped.
	if old, ok := s.merges[key]; !unknown || !ok || !old.at.IsZero() {
		if _, held := s.merges[key]; held || makeRoom(s.merges, mergeCacheMax, mergeEntryAt, mergeEntryBusy) {
			s.merges[key] = e
		}
	}
	s.mu.Unlock()

	// Read with its own deadline, so one caller giving up doesn't fail the
	// others waiting on the same read.
	// Merge checks are urgent: they go on while the git host's budget is
	// kept for them (#573).
	base := integration.WithPriority(integration.WithCaller(context.Background(), "merge check"), integration.Urgent)
	if tried {
		base = tryMergedCtx(base)
	}
	rctx, cancel := context.WithTimeout(base, 30*time.Second)
	// The settings of the repository with this ID, read once for both the
	// rules and who counts as an agent: none while its ID isn't known (an
	// error: nothing merges), the defaults when it was replaced.
	cfg, load, sets, perr := s.configLevels(rctx, repo, rid, lv)
	if lerr != nil {
		perr = lerr // the ID can't be read: nothing is decided
	}
	// The kinds of reviewers in force, from saved settings only (#1234),
	// with the repository ID and settings at levels this decision already
	// read.
	kr := kindReadsOf(rctx, s, repo)
	kr.levels = func() (*levelsRead, error) { return lv, lerr }
	kr.own = func() (settings.Settings, error) { st, _, err := s.settingsAt(repo, rid); return st, err }
	who.kinds, who.kindsErr = kr.kinds(repo)
	who.sets = sets
	policy := cfg.Merge
	var (
		f       mergerule.Facts
		askedAt time.Time
		err     error
	)
	if settingsStop(perr) {
		err = perr
	} else {
		f, askedAt, err = s.prFactsWith(rctx, repo, number, cfg, &who)
	}
	// The server's default rules, while nothing is saved, ask a reviewer
	// agent for risky files and open security alerts when nobody else can
	// approve (#391), read now, for this decision.
	var soloWhy string
	if err == nil {
		policy, soloWhy = s.soloRules(rctx, repo, rid, lv, policy, f, &who)
	}
	cancel()
	// Who built it, for the hand-outs, the pace and notifications: only
	// what this read found (a failed read forgets them: not known).
	if !tried {
		s.noteBuilders(repo, number, builtFor{repoID: rid.key(), head: f.Head, logins: who.built, ids: who.builtIDs}, who.builtKnown && err == nil, now)
	}
	if undecidable(err) && f.Head != "" {
		// prFactsWith sets f.Head and f.Draft before it reads reviews and
		// claims, so this wrap always applies: without it the check would
		// warn and retry.
		err = &undecidedError{head: f.Head, draft: f.Draft, err: err} // its check says why
	}
	sortedBy := approvalsKey(policy)
	ans := mergeAnswer{Repo: repo, PR: number, Head: f.Head, Checked: now, CI: f.CIState, settingsKey: levelsKey}
	if err == nil {
		chain := s.mergeChain(policy, f, &who)
		// The repository's own facts are those its set in force sees.
		f = chain[len(chain)-1].Facts
		cd := mergerule.DecideChain(chain)
		if last := len(chain) - 1; cd.Allowed && cd.Set != last {
			// Every set allows it: the repository's own line is shown
			// unless the minimum asks for strictly more (its outcome is
			// what the dispatcher reads).
			if own := policy.Decide(chain[last].Facts); mergerule.Stricter(own.Outcome, cd.Outcome) == own.Outcome {
				cd.Decision, cd.Set, cd.Level = own, last, ""
			}
		}
		ans.Decision, ans.WaitsForCI = cd.Decision, cd.WaitsForCI
		ans.Needs = inWordsOf(hostInfo(s.Router, repo), ans.Needs)
		kindsHold(&ans, &who)
		ans.alertsHold = alertsHold(chain, cd.Decision, &who)
		ans.reviewInOnceGreen = reviewInOnceGreen(chain, cd, f.CIState)
		ans.noTests = f.CIState == github.ChecksNone && chainNoTests(chain)
		ans.RulesFrom, ans.DecidedByFloor = decidedLevels(cd.Set, len(chain), who.sets, lv, s.serverFloorOn())
		// The set that decided: its rules and facts (its line numbers
		// are its own).
		decidedBy, decidedFacts := policy, f
		if cd.Set >= 0 && cd.Set < len(chain)-1 {
			decidedBy, decidedFacts = chain[cd.Set].Policy, chain[cd.Set].Facts
			ans.Why += " " + lineWords(ans.Decision, decidedBy) + ", from " + cd.Level + ", which every repository's own rules are decided with."
		} else if rf := ans.RulesFrom; rf != nil && rf.Level != string(levels.Repo) {
			// The rules in force come from above the repository: say
			// which line and whose (projects design, "API and MCP").
			ans.Why += " " + lineWords(ans.Decision, decidedBy) + ", from " + levels.SetName(rf.ref) + "."
		}
		// Why it waits for a review, naming the file or the rule, saved
		// with the decision so the change's page shows it (#1807).
		ans.Held = mergerule.HeldWhy(decidedBy, decidedFacts, ans.Decision)
		if perr != nil { // replaced: say the defaults decided
			ans.Why = replacedNote(perr) + ans.Why
		}
		if soloWhy != "" && cd.Set == len(chain)-1 && soloLine(policy, ans.Decision) {
			// Say which the risky-files line asks here, and why (#391).
			ans.Why += " " + soloWhy
		}
		if load != foundLoaded && cd.Set == len(chain)-1 && ans.Decision.Rule > 0 && foundUnknownRule(policy.Rules[ans.Decision.Rule-1]) {
			// Every file counts as risky while the saved found entries
			// can't be read (fail closed): say why, from this
			// decision's own read.
			if load == foundBusy {
				ans.Why += " " + foundBusyWhy
			} else {
				ans.Why += " " + foundCantLoadWhy
			}
		}
		if len(who.agentChecks) > 0 {
			ans.AgentChecks = agentChecksOut(who.agentChecks)
			ans.Why += " " + agentChecksText(f.Head, who.agentChecks)
		}
		// The pull request checklist (#6108): from the files and the
		// description already read, after the decision, which it never
		// changes. A cut-short file list lists nothing.
		ans.checklist, _ = prchecks.Check(cfg.PRChecklistInForce(), f.Files, f.Partial, who.said)
		ans.facts, ans.cut = keptFacts(f)
		ans.hasFacts, ans.sortedBy = true, sortedBy
		ans.risky, ans.alerts = policy.Risky(f), f.Alerts != 0
		ans.Draft, ans.byAgent, ans.tasks, ans.closes, ans.noTask, ans.plannerUnread = f.Draft, who.listed, who.tasks, who.closes, who.noTask, who.plannerUnread
		ans.landLabel, ans.fork = who.landLabel, who.fork
		ans.changesAsked, ans.changesAskedAt, ans.changesKnown, ans.changesAskedBy = f.ChangesAsked, askedAt, who.changesKnown, who.changesAskedBy
		ans.changesAskedLine, ans.changesAskedNote = who.changesAskedLine, who.changesAskedNote
		ans.noteConflict(&who, f)
		ans.carryOn = who.carryOn
		if who.carriedFrom != "" {
			// An approval carried over (#5062): the decision and the
			// check run say so in one line.
			ans.Why += " " + carriedText(who.carriedFrom, who.base)
		}
		// A doc next to code changes its folder (#4062). Only an allowed
		// answer is held by its folders, and with every folder counted
		// already the docs make no difference: nothing read otherwise.
		var docs *docsFacts
		if ans.Allowed && !f.Partial && len(f.Submodules) == 0 {
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), freshReadFor)
			docs = s.docsFactsFor(dctx, repo, f.Files)
			cancel()
		}
		ans.files = f.Files
		ans.dirs, ans.dirsAll = prDirs(f.Files, f.Partial, f.Submodules, docs)
		if who.peopleRead != nil {
			ans.people = who.peopleRead.logins()
		}
		ans.headPeople, ans.headRead = who.headPeople, who.headRead
		ans.answerers = who.answerers
		if ans.answerers != nil && who.baseRead != nil {
			a := *ans.answerers
			a.base = who.baseRead
			ans.answerers = &a
		}
		ans.ciQueued = who.ciQueued
		ans.ciFailed, ans.ciFailedMore = who.ciFailed, who.ciFailedMore
		// Since when the conflict and stopped CI have been seen on this
		// head: kept apart from the kept decision, which events drop.
		if !tried {
			ans.conflictAt, ans.ciStoppedAt, ans.allowedAt = s.firstSeen(repo, number, ans.Head, ans.conflict, f.CIState == github.ChecksStopped, ans.Allowed, who.ciStoppedFrom, now)
		}
		// Only agent pull requests have a Timeline, so only theirs get a
		// phase (and pr_phase rows).
		if ans.byAgent && !tried {
			ans.phase = stats.Phase(decidedFacts, decidedBy, ans.Decision, s.testsSeen(repo, now))
		}
		if f.CIState == github.ChecksStopped && !ans.Allowed {
			ans.Why += " " + ciStoppedWhy
		}
		if !ans.Allowed {
			// No tests ran and "Needs no tests" doesn't cover it: the
			// same words as the pull request list and Setup (#3920).
			if why := s.noTestsHeld(ctx, repo, decidedBy, decidedFacts, now); why != "" {
				ans.Why += " " + why
			}
		}
		if why := requiredWhy(who); why != "" && f.CIState == github.ChecksPending && !ans.Allowed {
			// CI shows only "pending" while the required checks can't
			// be read (fail closed): say why, and what to check (#1755),
			// or to wait when GitHub's rate limit refused the read.
			ans.Why += " " + why
		}
		if who.baseUnread != nil && !ans.Allowed {
			// GitHub approvals left out because when the base branch
			// changed can't be told (fail closed): say why, and what to do
			// (#2083).
			ans.Why += " " + baseUnreadWhy(who.baseUnread)
		}
		if who.approvalsUnchecked && approvalsMissing(ans.Decision, decidedFacts) {
			// The merge stays refused (fail closed); say why it may change
			// soon (#1750), only when missing approvals are part of why it
			// is refused: a refusal for something else (CI failing, a rule
			// that never merges, a draft) wouldn't change with them
			// (#2205).
			ans.Why += " " + approvalsUncheckedWhy
		}
		if ans.Allowed && ans.Head != "" && !tried && !s.Events.SharedKnown(repo) {
			// What the other server copies recorded lately (their
			// merges, for the merges-per-hour cap, and their hand-outs)
			// can't be read: nothing merges, for can_merge and
			// Mergepace's own merges alike (#919). Only flagged here:
			// the rules' decision stays as it is, so the kept decision
			// and the posted check don't make an approved head look
			// unapproved; holdChangesPaused and mergeAllowed hold it.
			// SharedKnown waits briefly, here, before any server-wide
			// lock is taken; the brake read under the merge check
			// queue's lock then uses what it just read. It is checked
			// again soon (noteHeld).
			ans.sharedHeld = true
			s.noteHeld(repo, number)
		}
		if ans.Allowed {
			ans.MergeWith = fmt.Sprintf("Merge exactly commit %s, with a merge method the repository allows, for example: gh pr merge %d --repo %s --squash --match-head-commit %s", f.Head, number, repo, f.Head)
			if sourceElsewhere(s.Router, repo) != nil {
				ans.MergeWith = fmt.Sprintf("Merge exactly commit %s on the repository's own host, with a merge method the repository allows, and only while it is still the newest one there.", f.Head)
			}
		}
	}
	if err == nil && !ans.Allowed {
		// A "not yet" is kept: what approvals it saw, so one made since
		// on another copy makes it stale (approvedSince). One recorded
		// between the rules' read and this one is taken as seen: kept
		// at most mergeCacheFor.
		e.seen = s.approvalsSeen(ans)
	}
	s.mu.Lock()
	e.ans, e.err, e.at = ans, err, s.Now()
	if b := who.baseRead; b != nil && b != keptBase {
		s.keepBaseRead(key, rid.key(), b, s.Now())
	}
	if p := who.peopleRead; p != nil && p != keptPeople {
		done := make(chan struct{})
		close(done)
		if _, held := s.merges[pkey]; held || makeRoom(s.merges, mergeCacheMax, mergeEntryAt, mergeEntryBusy) {
			s.merges[pkey] = &mergeEntry{at: p.at, repoID: rid.key(), people: p, done: done}
		}
	}
	if ((err != nil && !errors.Is(err, errClosed)) || ans.Allowed) && s.merges[key] == e {
		// Don't keep GitHub hiccups, nor a "yes" (held or not): an
		// approval can be withdrawn the next second, so each "yes" is
		// read fresh. (A decision for a newer ID may have taken the
		// place meanwhile.)
		delete(s.merges, key)
	}
	s.mu.Unlock()
	close(e.done)
	if err != nil {
		return mergeAnswer{}, err
	}
	return ans, nil
}

// levelsNotYet is the answer while the settings at levels in force for
// repo can't be decided on (levelsNotRead): not allowed, on the pull
// request's head, saying why. The merge rules check shows it in progress
// (its title is why), so nothing merges on an earlier "yes" and the head
// is checked again. It is never kept: the next question reads the levels
// again.
func (s *Server) levelsNotYet(ctx context.Context, repo string, number int, why error) (mergeAnswer, error) {
	owner, name, _ := strings.Cut(repo, "/")
	rctx, cancel := context.WithTimeout(integration.WithPriority(integration.WithCaller(context.WithoutCancel(ctx), "merge check"), integration.Urgent), 30*time.Second)
	defer cancel()
	pr, err := pullReads(s, repo).GetPull(rctx, owner, name, number)
	if err != nil {
		return mergeAnswer{}, err
	}
	if err := notJudged(repo, pr, triedMerged(ctx, pr, s.Now())); err != nil {
		return mergeAnswer{}, err
	}
	text := why.Error()
	ans := mergeAnswer{Repo: repo, PR: number, Head: pr.Head.SHA, Checked: s.Now(), Draft: pr.Draft}
	ans.Why, ans.Name = text, "Not decided yet"
	ans.brake, ans.levelsUnread = text, true
	ans.hold = checkmsg.SettingsUnread
	return ans, nil
}

// testsSeenFor is how far back test results count for testsSeen (design,
// "The phase of an open pull request": "in the last 30 days").
const testsSeenFor = 30 * 24 * time.Hour

// testsSeen says repo had test results on a pull request (ci_passed or
// ci_failed) in the 30 days before now, among its newest events.
func (s *Server) testsSeen(repo string, now time.Time) bool {
	for _, e := range s.Events.Recent(repo, events.KeepPerRepo) { // newest first
		if now.Sub(e.At) > testsSeenFor {
			return false
		}
		if e.Kind == events.CIPassed || e.Kind == events.CIFailed {
			return true
		}
	}
	return false
}

// phaseOwner is the owner of a checkKey ("repo#pr"), in lower case: the group
// the phases evict by.
func phaseOwner(k string) string {
	repo, _, _ := strings.Cut(k, "#")
	return ownerOf(repo)
}

// phasesMax bounds the remembered last phase per pull request.
const phasesMax = 20000

// seenPhase is the last pr_phase recorded for a pull request.
type seenPhase struct {
	head  string
	phase stats.PhaseResult
}

// notePhase records pr_phase for pull request pr of repo when its phase or
// deciding line changed, or its head changed, since the last one recorded
// (design, "When the phase is recorded"). The merge check and every
// can_merge answer call it, so the same answer twice is one event.
func (s *Server) notePhase(repo string, pr int, head string, p stats.PhaseResult) {
	if p.Phase == "" {
		return
	}
	k := checkKey(repo, pr)
	q := s.queue()
	q.mu.Lock()
	cur := seenPhase{head: head, phase: p}
	if old, ok := q.phases.Get(k); ok && old == cur {
		q.mu.Unlock()
		return
	}
	q.phases.Put(k, cur)
	// Added while q.mu is held, so two decisions at once save their events
	// in the order remembered: the last one saved is the phase kept (the
	// log has its own lock and doesn't call back here).
	s.Events.Add(events.Event{Repo: repo, Kind: events.PRPhase, PR: pr,
		Detail: fmt.Sprintf("%s %s %d %s", p.Phase, head12(head), p.Line, p.LineKind)})
	q.mu.Unlock()
}

// forgetPhase drops the last phase remembered for a pull request, so the
// next decision is recorded even when it is the same (a reopen).
func (s *Server) forgetPhase(repo string, pr int) {
	q := s.queue()
	q.mu.Lock()
	q.phases.Delete(checkKey(repo, pr))
	q.mu.Unlock()
}

// ciStopped is the one wording for CI that was stopped
// (github.ChecksStopped): nothing to fix, it needs running again. The merge
// rules check uses it as its title and ciStoppedWhy starts with it, so the
// two stay in step.
const ciStopped = "CI was stopped: run it again"

// ciStoppedWhy is added to a decision's why when CI on its commit was
// stopped.
const ciStoppedWhy = ciStopped + ". A check on this commit was cancelled, went stale or waits for a person to act, so it doesn't count as passing; there's nothing to fix in the code."

// approvalsMissing reports whether d, decided on f, is refused at least
// because reviewer approvals are missing: approvals made through Mergepace
// count only as reviewers (Facts.Reviewers), so only a "reviewer agent"
// outcome on a pull request that isn't a draft can change with them.
func approvalsMissing(d mergerule.Decision, f mergerule.Facts) bool {
	return !d.Allowed && !f.Draft && d.Outcome.Kind == mergerule.ReviewerAgent &&
		f.ReviewerCount() < d.Outcome.ReviewersNeeded()
}

// approvalsUncheckedWhy is added to a refused decision's why when
// approvals made through Mergepace couldn't all be checked (#1750).
const approvalsUncheckedWhy = "Couldn't check approvals made through Mergepace; try again in a minute."

// baseUnreadWhy is added to a refused decision's why when approvals (GitHub
// ones, verdicts, or ones through Mergepace saved before bases were
// recorded) were left out because when the base branch changed couldn't
// be read (#2083): err is that read's error.
func baseUnreadWhy(err error) string {
	if errors.Is(err, github.ErrTimelineTooLong) {
		return baseTooLongWhy
	}
	return baseUnreadAgainWhy
}

const (
	baseTooLongWhy     = "Not decided on approvals: this pull request's history is too long for Mergepace to tell whether its base branch changed after they were given, so they don't count. Open a new pull request, or have someone who can bypass the branch's rules merge it by hand."
	baseUnreadAgainWhy = "Not decided on approvals: Mergepace couldn't read whether the base branch changed after they were given, so they don't count. Try again in a minute."
)

// requiredUnreadWhy is added to a refused decision's why when CI is
// pending because the checks the base branch requires couldn't be read
// (#1755).
const requiredUnreadWhy = "Mergepace can't read which checks the base branch requires. Check that the GitHub App can read the branch's protection, then try again."

// requiredLimitedWhy is requiredUnreadWhy when GitHub's rate limit refused
// the read (#2101): nothing is wrong with the App's permissions.
const requiredLimitedWhy = "Mergepace can't read which checks the base branch requires just now: GitHub's rate limit refused the read. Try again in a few minutes."

// noteConflict keeps the base branch the code host compared the head with
// and whether they conflict. While such a head waits for tests, neither
// waiting nor other rules get it merged (GitHub starts no pull request tests
// on it): what it needs says what does.
func (a *mergeAnswer) noteConflict(who *prWho, f mergerule.Facts) {
	a.conflict, a.base, a.baseSHA = who.conflict, who.base, who.baseSHA
	if a.conflict && a.WaitsForCI && !f.Draft && (f.CIState == github.ChecksNone || f.CIState == github.ChecksPending) {
		base := baseName(a.base)
		a.Needs = fmt.Sprintf("It conflicts with %s: merge %s into its branch, fix the conflict and push. Tests may not start on it until then.", base, base)
	}
}

// requiredWhy is what a refused decision adds when the checks the base
// branch requires couldn't be read: requiredLimitedWhy, requiredUnreadWhy,
// or "" when they were read.
func requiredWhy(who prWho) string {
	switch {
	case who.requiredLimited:
		return requiredLimitedWhy
	case who.requiredUnread:
		return requiredUnreadWhy
	}
	return ""
}

// foundUnknownRule reports whether r is the Risky files line with the
// "every file" entry joined in because the saved found entries can't be
// read; a rule people wrote with "**" themselves isn't.
func foundUnknownRule(r mergerule.Rule) bool {
	return r.Name == mergerule.LineRisky && slices.Contains(r.When.Touches, settings.Unknown)
}

// foundCantLoadWhy is added to a decision's why when the Risky files line
// matched only because the saved found entries can't be read (every file
// counts as risky then: fail closed).
const foundCantLoadWhy = "Mergepace can't read the risky files it found in this repository just now, so every file counts as risky until it can. This clears by itself once its database answers again; if it lasts, ask whoever runs Mergepace to check the database."

// foundBusyWhy is foundCantLoadWhy when only the wait for another read of
// the same repository's found entries ran out (foundBusy): nothing is
// wrong, so it says to try again rather than to check the database.
const foundBusyWhy = "Mergepace was still reading the risky files it found in this repository just now, so every file counts as risky for this answer. Try again shortly."

// forgetPR drops the cached decision for one pull request (it changed).
func (s *Server) forgetPR(repo string, number int) {
	s.mu.Lock()
	delete(s.merges, strings.ToLower(repo)+"#"+strconv.Itoa(number))
	s.mu.Unlock()
}

// SettingsChangedElsewhere drops what was worked out from repo's old
// settings, when they changed on another server copy and were read here
// (#919, #1284): the cached merge decisions and the router's snapshot, as
// a change made on this copy does.
func (s *Server) SettingsChangedElsewhere(repo string) {
	s.forgetMerge(repo)
	s.afterSettings(repo)
}

// forgetMerge drops cached decisions for repo (rules changed).
func (s *Server) forgetMerge(repo string) {
	prefix := strings.ToLower(repo) + "#"
	s.mu.Lock()
	for k := range s.merges {
		if strings.HasPrefix(k, prefix) {
			delete(s.merges, k)
		}
	}
	for k := range s.baseReads {
		if strings.HasPrefix(k, prefix) {
			delete(s.baseReads, k)
		}
	}
	s.mu.Unlock()
}

// undecidable reports whether err keeps a pull request from being decided
// until something on it changes (a new review, a new head), not until
// GitHub answers again: past 1,000 reviews, too many claims to tell who
// built it, or no database to read who built it from (until the server
// gets one, #2124). Trying again changes nothing, so it isn't retried
// (#2009).
func undecidable(err error) bool {
	return errors.Is(err, github.ErrTooManyReviews) || errors.Is(err, errTooManyClaims) || errors.Is(err, errNoDatabase) || errors.Is(err, errSavedBranch)
}
