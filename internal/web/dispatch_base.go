package web

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// dispatchBaseChanges says, for startApprovedOn, whether pull request pr's
// base branch changed at or after at, reading its timeline at most once
// (PullBaseChanges), and handing what it read to shared (a dispatcher run's
// baseChangeReads, nil elsewhere), so a run and the plan it notes read each
// timeline once. caller names the reader in the
// warning ("dispatch", "agent plan"). The approval's time is this server's, the changes'
// GitHub's: a change up to baseChangeSkew before at counts as after, as
// baseChangedRefusal compares them, and GitHub's whole seconds count a
// change in the same second as after. A timeline that can't be read (or is
// longer than Mergepace reads) says no: the approval keeps holding the
// head, as before, and the next run reads again.
func (s *Server) dispatchBaseChanges(ctx context.Context, repo string, pr int, head, caller string, shared *baseChangeReads) func(at time.Time) bool {
	return s.dispatchBaseChangesAt(ctx, repo, pr, head, time.Time{}, caller, shared)
}

// dispatchBaseChangesAt is dispatchBaseChanges that also keeps the timeline
// it reads for the next run, and reuses one kept, for the pull request's
// updated_at (keptDispatchBase); a zero updated keeps and reuses nothing.
func (s *Server) dispatchBaseChangesAt(ctx context.Context, repo string, pr int, head string, updated time.Time, caller string, shared *baseChangeReads) func(at time.Time) bool {
	var changes []time.Time
	read, known := false, false
	return func(at time.Time) bool {
		if !read {
			read = true
			if s.GitHub == nil {
				return false
			}
			if c, ok := shared.get(repo, pr, head); ok {
				changes, known = c, true
			} else if c, ok := s.keptDispatchBase(repo, pr, head, updated); ok {
				changes, known = c, true
				shared.put(repo, pr, head, changes)
			} else {
				owner, name, _ := strings.Cut(repo, "/")
				var err error
				changes, err = pullReads(s, repo).PullBaseChanges(ctx, owner, name, pr)
				known = err == nil
				if err != nil && ctx.Err() == nil {
					s.Log.Warn(caller+": couldn't read when a pull request's base branch changed; its reviewer's approval still holds it", "repo", repo, "pr", pr, "err", err)
				}
				if known {
					shared.put(repo, pr, head, changes)
					s.keepDispatchBase(repo, pr, head, updated, changes)
				}
			}
		}
		return baseChangedAfter(changes, known, at, baseChangeSkew, false)
	}
}

// releaseSilentStarts releases repo's claims of silent starts
// (route.ReleaseSilentStarts), reading when each pull request's head was
// pushed from evs (newest first). It says whether it released any.
func (s *Server) releaseSilentStarts(ctx context.Context, repo string, evs []events.Event) bool {
	pushed := map[int]time.Time{}
	for _, e := range evs {
		switch e.Kind {
		case events.PRPushed, events.PROpened, events.PRReopened:
			if _, ok := pushed[e.PR]; !ok && e.PR > 0 {
				pushed[e.PR] = e.At
			}
		}
	}
	// Runs whose final report came through the connector and that stayed
	// quiet after it (#1369).
	reportedEnded := endQuietReportedRuns(s, ctx, repo)
	// Claims of runs that stopped calling in (#62) go first: they need no
	// read of the git host.
	stalled, serr := s.Router.ReleaseStalled(repo)
	if serr != nil {
		s.Log.Warn("dispatch: couldn't check for claims whose run stopped calling in; trying next time", "repo", repo, "err", serr)
	}
	for _, l := range stalled {
		s.Log.Info("dispatch: gave back a claim: "+route.StalledReason, "repo", repo, "task", l.Task, "agent", l.Agent)
	}
	// Claims of runs whose computer went quiet (#1861): saved signs only.
	// Signs that can't be read give nothing back: it tries next time.
	var quiet []lease.Lease
	if ws := workerSignerOf(s.Launch.Store); ws != nil {
		var qerr error
		quiet, qerr = s.Router.ReleaseQuiet(repo, route.SignsOf(ctx, ws), s.started)
		if qerr != nil {
			s.Log.Warn("dispatch: couldn't check for claims whose computer went quiet; trying next time", "repo", repo, "err", qerr)
		}
	}
	for _, l := range quiet {
		s.Log.Info("dispatch: gave back a claim: "+route.ComputerQuietReason, "repo", repo, "task", l.Task, "agent", l.Agent)
	}
	gone, err := s.Router.ReleaseSilentStarts(ctx, repo, func(pr int) time.Time { return pushed[pr] })
	if err != nil {
		s.Log.Warn("dispatch: couldn't check the claims of silent starts; trying next time", "repo", repo, "err", err)
	}
	for _, l := range gone {
		s.Log.Info("dispatch: released the claim of a silent start: its pull request was pushed and its run stopped calling Mergepace", "repo", repo, "task", l.Task, "agent", l.Agent)
	}
	return len(gone) > 0 || len(stalled) > 0 || len(quiet) > 0 || reportedEnded
}

// ciHold is why CI not starting holds new work in repo (Stuck now's
// ci_not_started, for at most stuck.CIHoldFor), or "" when it doesn't.
// The hold counts from when it began (ci_hold_started, recorded the first
// time it holds after CI last moved or someone pressed "CI is fixed"), not
// from the item's Since, which moves when the oldest waiting head
// changes. Once the hold has lasted its time and the item still shows, it
// records ci_hold_ended, which the Setup page reads; from then on nothing
// holds until CI moves or someone presses "CI is fixed". The hold's events
// are kept longer (events.ReadCIHold), so the busy kinds can't push them
// out and restart the hold; a run passing after it began is recorded once
// as ci_hold_cleared, for the same reason.
//
// stuckOf gives Stuck now's items (stuckLists.Any): the hold reads only its
// ci_not_started item.
func (s *Server) ciHold(stuckOf func() []stuck.Item, repo string, evs []events.Event) string {
	h := events.ReadCIHold(s.Events.KeptLonger(repo), evs)
	if !h.Moved.IsZero() {
		s.Events.Add(events.Event{At: h.Moved, Repo: repo, Kind: events.CIHoldCleared, Detail: events.CIPassed})
		h = events.CIHoldState{}
	}
	if h.Ended {
		return ""
	}
	start := h.Start
	it, holds, lapsed := stuck.CIHold(stuckOf(), start, s.Now())
	if (holds || lapsed) && start.IsZero() {
		start = it.Since
		s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.CIHoldStarted, Detail: start.UTC().Format(time.RFC3339)})
	}
	if holds {
		return stuck.CIHoldWhy(it)
	}
	if lapsed {
		s.Events.Add(events.Event{At: s.Now(), Repo: repo, Kind: events.CIHoldEnded, Detail: start.UTC().Format(time.RFC3339)})
	}
	return ""
}

// fixHeld reports whether a pull request's task is held: its own task, or,
// for the fix for main, the fix-main task, whatever its branch is called.
// fixMainLauncher is the launcher that started the agent the fix-main task
// is kept for (route.Status.FixMainFor) while that agent isn't running, so
// the dispatcher starts it again; "" when there is none, it is running, or
// no launcher is known for it (the task then goes to the first agent that
// asks after the wait, as before).
func (s *Server) fixMainLauncher(ctx context.Context, repo string, st route.Status) string {
	if st.FixMainFor == "" {
		return ""
	}
	for _, a := range st.Running {
		if agentname.Same(a.Name, st.FixMainFor) {
			return ""
		}
	}
	ls := s.agentLaunchers()
	if ls == nil {
		return ""
	}
	byAgent, err := ls.AgentLaunchers(ctx, repo)
	if err != nil {
		return ""
	}
	return byAgent[agentname.Stable(st.FixMainFor)]
}

func fixHeld(held map[string]bool, task string, fixMain bool) bool {
	return held[task] || (fixMain && held[dispatch.FixMainTask])
}

// builderMayOwn reports whether a builder could claim p as its task's own
// pull request, by the router's rule (route.MayOwn, as route's mayBeOwn): a
// branch of the repository itself (not a fork) other than defaultBranch,
// opened by an account in agents.authors (any letter case) or by the
// claiming agent's owner. Who will run the builder isn't known here, so an
// owner is anyone but an app's bot ("…[bot]"): no agent session signs in as
// one. A bot's pull request that agents.authors doesn't list blocks every
// claim on its files, so a builder started for it could only be refused.
func builderMayOwn(p codehost.Change, defaultBranch string, cfg config.Config) bool {
	return builderMayOwnListed(p, defaultBranch, cfg, false)
}

// builderMayOwnListed is builderMayOwn where handoff says p is a hand-off's
// pull request Mergepace's own App opened (handoffAppPull): listed like an
// agents.authors account's, as the router's claims read it (#6643).
// Without it, every hand-off's pull request (an "…[bot]" author) got no
// builder for a failing CI, changes asked, a conflict or missing checks.
func builderMayOwnListed(p codehost.Change, defaultBranch string, cfg config.Config, handoff bool) bool {
	login := p.AuthorLogin
	return login != "" && route.MayOwn(p.FromFork, p.Head, defaultBranch,
		handoff || route.ListedAuthor(cfg.Agents.Authors, login), !strings.HasSuffix(strings.ToLower(login), "[bot]"))
}

// builderMayOwnPull is builderMayOwnListed with the hand-off check
// (handoffAppPull) asked only of a pull request builderMayOwn refuses.
func (s *Server) builderMayOwnPull(ctx context.Context, repo string, p codehost.Change, defaultBranch string, cfg config.Config) bool {
	return builderMayOwn(p, defaultBranch, cfg) || builderMayOwnListed(p, defaultBranch, cfg, s.handoffAppPull(ctx, repo, p))
}

// changesStand reports whether a review that counts still asks for changes
// on ans's head, so rule 3 starts no reviewer for it (#664): the merge
// check's trusted reading says so (Facts.ChangesAsked: the latest verdict of
// an account with write access, or of a trusted reviewer account, not
// withdrawn by a later approval or a dismissal), and so does what Stuck now
// shows (changesAskedOn), so a head held here shows as changes_not_fixed (changes_unchecked when only an unchecked outsider holds it),
// never as review_not_started. A review from an account without write
// access never holds a head.
//
// When the dispatcher's own reading of that head, made after the check's,
// found nothing asked from a full comment list (commentsMax), it can't tell:
// the check's request then stands (fail closed).
func (s *Server) changesStand(ans mergeAnswer) bool {
	return ans.changesAsked && (!s.changesAskedOn(ans).IsZero() || s.seenFull(ans))
}

// seenFull reports whether the dispatcher's reading of ans's head found
// nothing asked only because its comment list was full (reviewSeen.full).
func (s *Server) seenFull(ans mergeAnswer) bool {
	r, ok := s.reviewSeenOn(ans)
	return ok && r.change == nil && r.full
}

// movedPull is an agent's pull request held only because its base branch
// moved under it, with the decision it was read from (#5116).
type movedPull struct {
	p       codehost.Change
	ans     mergeAnswer
	fixable bool
}

// conflictStart is the builder start for pull request p, whose head has a
// merge conflict with its base branch, or, with moved, is held only because
// the base branch moved under it. ok false when its task can't be read
// (tried again next time).
func (s *Server) conflictStart(ctx context.Context, repo, owner, name string, p codehost.Change, ans mergeAnswer, moved bool, fixWait map[string]bool, fixMain bool) (dispatch.Conflict, bool) {
	task, err := s.failingTask(ctx, repo, owner, name, p)
	if err != nil {
		if ctx.Err() == nil {
			s.Log.Warn("dispatch: couldn't read a conflicted pull request's task; trying next time", "repo", repo, "pr", p.Number, "err", err)
		}
		return dispatch.Conflict{}, false
	}
	c := dispatch.Conflict{PR: p.Number, Head: p.HeadSHA, Base: ans.base, Moved: moved, Task: task, TaskHeld: fixHeld(fixWait, task, fixMain), Tier: dispatch.ParseTier(s.Router.CachedTier(repo, task)), FixMain: fixMain}
	if ans.risky {
		c.Tier = dispatch.TierStrong
	}
	return c, true
}

// catchUpMoved brings up to date, of pulls (agents' pull requests behind
// their base branch), only the one holding repo's "next to merge" slot
// (mayCatchUp, #5116): Mergepace merges the base branch into it itself or,
// when it can't (updateMovedBranch), a builder start comes back. The others
// wait, "Next to merge after #N" (Stuck says so, freshHeldSeen); when the
// slot passes to the next one, the next dispatch (a merge, CI or review
// event) brings it up to date: no timer. Saved facts only, except the one
// update.
func (s *Server) catchUpMoved(ctx context.Context, repo, owner, name string, pulls []movedPull, blocks map[int]int, fixWait map[string]bool, fixMain map[int]bool) []dispatch.Conflict {
	if len(pulls) == 0 {
		return nil
	}
	// A pull request Mergepace won't merge itself (it names no claimed
	// task, #5277) is left to its person: not updated, not in the slot.
	// So is one with changes asked on its head (#1996): its builder fixes
	// what was asked first, and an update would only run its tests again.
	pulls = slices.DeleteFunc(slices.Clone(pulls), func(m movedPull) bool {
		return mergeNotByMergepace(m.ans) || changesAskedKept(s, repo, m.p.Number, m.p.HeadSHA)
	})
	if len(pulls) == 0 {
		return nil
	}
	// Chains and security fixes from the router's queue (kept reads, no
	// call to the code host), so this slot goes in the merge line's order
	// (#1166); the direct counts when it can't be read.
	line := lineFactsOf(ctx, s, repo)
	if line.waiting == nil {
		line.waiting = blocks
	}
	wants := make([]catchUpPull, 0, len(pulls))
	// Only those that may be brought up to date: a pull request catchUpOf
	// refused for any other reason (its review isn't in, #5480) is neither
	// updated nor in the slot.
	eligible := make([]movedPull, 0, len(pulls))
	for _, m := range pulls {
		r, held := s.freshHeldOf(repo, m.p.Number, m.p.HeadSHA)
		w, ok := catchUpOf(m.ans, r, held, line.waiting[m.p.Number])
		if !ok {
			// Mergepace's update was refused (every try failed: only a
			// builder can do it) on a head whose review is in: still waits
			// its turn. Any other refusal leaves it alone.
			_, gaveUp := s.branchGivenUp(repo, m.p.Number, m.p.HeadSHA)
			if !gaveUp || m.ans.Draft || m.ans.conflict || !reviewIsIn(m.ans) {
				continue
			}
			w = catchUpPull{pr: m.p.Number, head: m.p.HeadSHA, blocks: line.waiting[m.p.Number], fixMain: m.ans.fixMain}
		}
		w.security = line.security[m.p.Number]
		w.since = lineSinceOf(ctx, s, repo, m.p.Number, w.since)
		wants = append(wants, w)
		eligible = append(eligible, m)
	}
	var out []dispatch.Conflict
	for _, m := range eligible {
		if ok, why := s.mayCatchUp(repo, m.p.Number, wants); !ok {
			if why != "" {
				s.Log.Debug("dispatch: a pull request waits to be brought up to date", "repo", repo, "pr", m.p.Number, "why", why)
			}
			continue
		}
		if s.updateMovedBranch(ctx, repo, owner, name, m.p.Number, m.p.HeadSHA) {
			continue
		}
		if !m.fixable || ctx.Err() != nil {
			continue
		}
		if c, ok := s.conflictStart(ctx, repo, owner, name, m.p, m.ans, true, fixWait, fixMain[m.p.Number]); ok {
			out = append(out, c)
		}
	}
	return out
}

// baseChangeReads holds the base branch changes one dispatcher run read per
// pull request and head (dispatchBaseChanges), and hands them to the agent
// plan it notes, so the plan doesn't read the same timelines again. Only a
// successful read is kept: a timeline that can't be read is read again by the
// plan and meanwhile keeps the hold. It lives for one run, at most
// dispatchMaxPulls reads long. A nil *baseChangeReads keeps nothing.
type baseChangeReads struct {
	mu sync.Mutex
	m  map[string][]time.Time
}

func baseChangeKey(repo string, pr int, head string) string {
	return strings.ToLower(repo) + "#" + strconv.Itoa(pr) + "@" + head
}

func (c *baseChangeReads) get(repo string, pr int, head string) ([]time.Time, bool) {
	if c == nil {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	ch, ok := c.m[baseChangeKey(repo, pr, head)]
	return ch, ok
}

func (c *baseChangeReads) put(repo string, pr int, head string, changes []time.Time) {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string][]time.Time{}
	}
	if len(c.m) < dispatchMaxPulls {
		c.m[baseChangeKey(repo, pr, head)] = changes
	}
}

// dispatchBaseKey is where the dispatcher keeps its read of when pull
// request pr's base branch changed, at head, in Server.baseReads: beside
// the merge decision's own entry for "repo#pr", so the same cap, age limit
// and clean-up (keepBaseRead, forgetMerge) apply (#2271).
func dispatchBaseKey(repo string, pr int, head string) string {
	return baseChangeKey(repo, pr, head) + "\x00dispatch"
}

// keptDispatchBase is the dispatcher's kept read for pull request pr at
// head and updated_at, if it is still good: a base change changes
// updated_at, so it is reused only for the same non-zero updated_at, and
// never longer than a merge decision is (mergeCacheFor).
func (s *Server) keptDispatchBase(repo string, pr int, head string, updated time.Time) ([]time.Time, bool) {
	if updated.IsZero() {
		return nil, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.baseReads[dispatchBaseKey(repo, pr, head)]
	if !ok || e.read == nil || !e.read.updated.Equal(updated) || s.Now().Sub(e.read.at) >= mergeCacheFor {
		return nil, false
	}
	return e.read.changes, true
}

// keepDispatchBase keeps a successful read for keptDispatchBase.
func (s *Server) keepDispatchBase(repo string, pr int, head string, updated time.Time, changes []time.Time) {
	if updated.IsZero() {
		return
	}
	now := s.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keepBaseRead(dispatchBaseKey(repo, pr, head), "", &baseChangesRead{head: head, updated: updated, at: now, changes: changes}, now)
}
