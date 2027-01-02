package web

// Review hand-outs on can_merge (#664; docs/design/launch/README.md,
// "Mergepace runs the team", part 3, "Reviewers per pull request"). A
// reviewer run's can_merge on a head that waits for a reviewer agent's
// approval hands it that head, so the dispatcher starts no other reviewer
// for it and no other reviewer run is handed it. Only a reviewer start (its
// agent name ends in a reviewer start's ID) is handed heads: a builder's
// can_merge, or a session's without a start ID (#3439), never is. The rules for when a hand-out ends are in
// dispatch.LiveHandouts.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mergepace/mergepace/internal/taskbrief"

	"github.com/mergepace/mergepace/internal/agentname"
	"github.com/mergepace/mergepace/internal/agenttoken"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/listcache"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/store"
	"github.com/mergepace/mergepace/internal/usage"
)

// startRunLimit is how long after its start a reviewer start's run can be
// handed heads: a start's run lasts 3 hours at most (the design's "its
// start's 3 hours").
const startRunLimit = 3 * time.Hour

// Hand-out states in a can_merge answer's "review".
const (
	handoutYours = "yours" // the head is this run's to review
	handoutTaken = "taken" // another reviewer run has it
	handoutBusy  = "busy"  // this run already has a head to review
	// handoutHeld: no head is handed to this run now (#315): it reached
	// its limit (why run_limit), or a usage limit holds the review
	// (quiet_hours, plan_limit, usage_budget), or they can't be read (no
	// why).
	handoutHeld = "held"
)

// usageLimitsUnread is a review hand-out's answer while the repository's
// usage limits can't be read: nothing is handed out until they can.
const usageLimitsUnread = "Mergepace couldn't read this repository's usage limits just now. Try again in a minute."

// reviewHandout says, in a reviewer's can_merge answer, whether the head is
// its to review.
type reviewHandout struct {
	Status string `json:"status"`
	// Until is when the hand-out ends unless a verdict on the head comes
	// first.
	Until time.Time `json:"until,omitzero"`
	// Why is a held hand-out's code (handoutHeld): run_limit,
	// quiet_hours, plan_limit or usage_budget.
	Why     string `json:"why,omitempty"`
	Message string `json:"message"`
	// Brief is where to look: the changed files, tests beside them that
	// didn't change, and past findings on them. Only on "yours".
	Brief string `json:"brief,omitempty"`
}

// canMergeReply is a can_merge answer, with the hand-out for a reviewer run.
type canMergeReply struct {
	mergeAnswer
	Review *reviewHandout `json:"review,omitempty"`
}

// waitsForReviewer reports whether ans is a head waiting for a reviewer
// agent: CI passed on it (or "Needs no tests" counted it: testsPass), it
// isn't a draft, and the deciding rule needs a reviewer agent that hasn't
// approved it yet (a head whose reviews are in and only waits for its agent
// checks, ChecksOnly, doesn't: #154), or a rule the reviewer checks has no
// answer on it, whatever the merge rules ask (rulesWait, #1520). An
// approval given for that never counts as a person's. The dispatcher's
// rule 3 reads it; the hand-outs and the agent plan read reviewWaits, which also
// leaves out a head with changes asked.
func waitsForReviewer(ans mergeAnswer) bool {
	if ans.Draft || !ans.testsPass() {
		return false
	}
	return ans.rulesWait || ans.Outcome.Kind == mergerule.ReviewerAgent && !ans.Allowed && ans.Needs != "" && !ans.ChecksOnly
}

// reviewWaits is waitsForReviewer, and no review that counts asks for
// changes on the head (changesHeld): such a head waits for its builder's
// fix, not a reviewer (#845). Every hand-out reads it, so no caller has to
// remember the changes asked.
func (s *Server) reviewWaits(ans mergeAnswer) bool {
	return waitsForReviewer(ans) && !s.changesHeld(ans)
}

// handOutIf is handOut for a can_merge answer. held is true when that
// answer's merge is held: paused (pauseMerge), the merge brake or changes
// asked (holdChanges). Then, in Watch only, and to an agent paused on the
// Agents page (reviewerPaused), nothing is handed out, as the dispatcher
// starts no reviewer. bind, when not nil, is the caller's own checks,
// asked once agent is known to be a reviewer run (reviewerRun): false means
// no hand-out. Through the API it also gives the request's key binding,
// which the run is checked by; through the connector the binding is the
// signed-in account's, and bind's binding is ignored. A run whose key or
// account already approved the head (approvedAs) isn't handed it: its
// approval would count with the earlier one as one reviewer.
func (s *Server) handOutIf(ctx context.Context, agent string, connector bool, ans mergeAnswer, held bool, bind func() (binding, bool)) *reviewHandout {
	agent = strings.TrimSpace(agent)
	if agent == "" || ans.Head == "" || held || !s.reviewWaits(ans) || s.watching(ans.Repo) || s.reviewerPaused(ctx, ans.Repo, agent) {
		return nil
	}
	startID, b, ok := s.reviewerRun(ctx, ans, agent, connector, bind)
	if !ok || s.approvedAs(ctx, ans, b) {
		return nil
	}
	// The run's own limits (#315): past its minutes or usage, or its most
	// reviews per run (a pull request it already reviews still counts as
	// its), it is told to finish the review it is on and stop.
	run, err := s.runLimits(ctx, ans.Repo, agent, startID, nil)
	if err != nil {
		s.Log.Warn("couldn't read a reviewer run's limits; no head is handed to it until they can be", "repo", ans.Repo, "agent", agent, "err", err)
		return &reviewHandout{Status: handoutHeld, Message: runLimitUnread}
	}
	if run.over || reviewsReached(s.runReviews(ans.Repo, startID), ans.PR, run.reviews) {
		return s.reviewHeld(ans.Repo, agent, route.Result{Why: route.RunLimit, Reason: route.ReviewRunLimit})
	}
	now := s.Now()
	mine := dispatch.Handout{PR: ans.PR, Head: ans.Head, Agent: agent, StartID: startID, At: now}

	// Review authors' access is looked up before the lock: no call to
	// GitHub while it is held.
	counts := s.reviewCounts(ctx, ans.Repo, s.Events.KeptLonger(ans.Repo), now)
	others := s.otherLauncherApprovals(ctx, ans, b)
	unlock := dispatch.LockHandouts(ans.Repo)
	defer unlock()
	kept := s.Events.KeptLonger(ans.Repo)
	if dispatch.GaveVerdict(kept, mine) || approvedUnder(kept, ans.PR, ans.Head, approverName(ctx, agent), others) {
		// This run already approved the head or asked for changes on it,
		// or a run of its stable name approved it (#1484): when the rule
		// needs another reviewer agent, that one is another name, so this
		// one isn't handed the head again.
		return nil
	}
	live := dispatch.LiveHandoutsCounting(kept, now, counts)
	if h, ok := dispatch.HandoutFor(live, ans.PR, ans.Head); ok {
		until := h.At.Add(dispatch.HandoutIdle)
		if sameHolder(h, mine) {
			return withBrief(s, yours(ans.PR, until), ans)
		}
		return &reviewHandout{Status: handoutTaken, Until: until,
			Message: fmt.Sprintf("Another reviewer has pull request #%d at this commit, until %s or until it gives a verdict. Don't review it: ask can_merge about another pull request that waits for a review, or stop.",
				ans.PR, until.UTC().Format("15:04 UTC"))}
	}
	// One head at a time: a run that holds another head keeps it until it
	// gives a verdict there (or it ends), so asking about this one doesn't
	// free the one it is reviewing.
	if h, ok := dispatch.HeldBy(live, mine); ok && s.stillWaits(ans.Repo, h) {
		until := h.At.Add(dispatch.HandoutIdle)
		return &reviewHandout{Status: handoutBusy, Until: until,
			Message: fmt.Sprintf("You are reviewing pull request #%d: approve it or ask for changes there first, then ask can_merge about the next one. Don't review #%d now.",
				h.PR, ans.PR)}
	}
	// A new hand-out is a review hand-out under the usage limits (#315).
	if h := s.reviewUsageHeld(ctx, ans, agent, startID); h != nil {
		return h
	}
	e := dispatch.HandoutEvent(ans.Repo, mine)
	// Who it was handed to (the key, or "account:<id>" through the
	// connector), so only the start's own account clears a reviewer hold
	// with it (ReviewersCantApprove, #2015).
	e.Holder = b.self()
	s.Events.Add(e)
	// The check says a reviewer is reading it now (#1806).
	s.recheckHold(ans.Repo, ans.PR)
	recheckWhenHandoutEnds(s, ans.Repo, ans.PR)
	return withBrief(s, yours(ans.PR, now.Add(dispatch.HandoutIdle)), ans)
}

// recheckWhenHandoutEnds writes pull request pr's check again once a
// hand-out that gets no verdict lapses (HandoutIdle), so "a reviewer agent
// is reviewing it" doesn't stay until some other event. It is a one-time
// wake-up for an event we caused, not a poll; a restart that loses it
// fails safe, as the check is written again at the next event or sweep.
func recheckWhenHandoutEnds(s *Server, repo string, pr int) {
	time.AfterFunc(dispatch.HandoutIdle+time.Second, func() {
		s.goBackground("handout ended: check", func() { recheckHandoutEnded(s, repo, pr) })
	})
}

// recheckHandoutEnded asks for pr's check to be written again when no
// reviewer holds a head of it any more (the hand-out lapsed or ended).
func recheckHandoutEnded(s *Server, repo string, pr int) {
	for _, h := range dispatch.LiveHandouts(s.Events.KeptLonger(repo), s.Now()) {
		if h.PR == pr {
			return // a newer hand-out schedules its own check
		}
	}
	s.recheckHold(repo, pr)
}

// reviewerPaused reports whether agent, calling with ctx, is paused on
// repo's Agents page (agentHeldIn: by name, access key or launcher), so
// can_merge hands it no head to review, as next_task hands it no task.
// Settings that can't be read hold it too (fail closed), as for "Only
// known agents" (reviewerNotKnown).
func (s *Server) reviewerPaused(ctx context.Context, repo, agent string) bool {
	if s.Settings == nil {
		return false
	}
	_, st, err := s.pauseChecked(repo)
	if err != nil {
		return true
	}
	_, held := s.agentHeldIn(ctx, st, repo, agent)
	return held
}

// approvedUnder reports whether evs hold an approval through Mergepace of
// pull request pr at head under name's stable name (agentname.Same: any
// start ID), so another approval under that name would count with it as one
// reviewer (#1484); a launcher's own name (agentname.OfLauncher) counts as
// the name its run typed (agentname.Plain). name is as approveBound stores
// it (approverName). An
// approval stored under one of others' names (otherLauncherApprovals) was
// made through another launcher than this run's, so the two count as two
// reviewers (#2879) and it doesn't count here.
func approvedUnder(evs []events.Event, pr int, head, name string, others map[string]bool) bool {
	for _, e := range evs {
		if e.Kind == events.Approved && e.PR == pr && strings.EqualFold(strings.TrimSpace(e.Detail), head) && sameAgent(agentname.Plain(e.Agent), agentname.Plain(name)) &&
			!others[strings.ToLower(strings.TrimSpace(e.Agent))] {
			return true
		}
	}
	return false
}

// otherLauncherApprovals are the names (lower case) of the approvals of
// ans's head made through a launcher (throughLauncher) other than the one
// binding b is ("launcher:<id>" or "ci:<id>", a reviewer run's approval
// key or a CI job's start key), as the count tells them apart
// (otherLaunchers, #2879): a run of b's launcher is another reviewer than
// they are, so it is handed the head. Empty when b isn't a launcher's, or
// when the approvals can't be read (fail closed: such a name holds the
// run back, as before). Read before the hand-outs' lock: no slow read
// while it is held.
func (s *Server) otherLauncherApprovals(ctx context.Context, ans mergeAnswer, b binding) map[string]bool {
	lid := nonceLauncher(b.nonce)
	if lid == "" || s.Approvals == nil {
		return nil
	}
	list, _, err := s.headApprovals(ctx, ans.Repo, ans.PR, ans.Head, ans.carryFrom())
	if err != nil {
		return nil
	}
	var out map[string]bool
	for _, a := range list {
		if l := throughLauncher(a); l != "" && l != lid {
			if out == nil {
				out = map[string]bool{}
			}
			out[strings.ToLower(strings.TrimSpace(a.Agent))] = true
		}
	}
	return out
}

// stillWaits reports whether hand-out h's head may still wait for a
// reviewer: unless its pull request's latest decision (kept in memory, no
// call to GitHub) is about that head and no longer waits for one (CI went
// red, a person approved it, changes were asked). A head pushed to since
// also no longer waits.
// No kept decision: it may still wait (the run stays busy).
func (s *Server) stillWaits(repo string, h dispatch.Handout) bool {
	ans, _, ok := s.keptDecision(repo, h.PR)
	if !ok {
		return true
	}
	return strings.EqualFold(ans.Head, h.Head) && s.reviewWaits(ans)
}

// maxReviewChecks bounds the review authors whose access one can_merge,
// or one pace snapshot (paceReviewCounts), looks up.
const maxReviewChecks = 10

// reviewCounts says which reviews end a hand-out in repo: as for the merge
// rules, those from the repository's trusted reviewer bots
// (mergerule.Policy.Reviewers, often without write access; no lookup) and
// those from accounts with write access, a trusted reviewer that isn't a
// bot included. It looks up, before the
// hand-out lock is taken, the other authors of the reviews in kept that are
// recent enough to end an open hand-out (at most maxReviewChecks; answers
// are cached). An account whose access isn't known (not looked up, or not
// checkable just now) counts as not having it: its review leaves the
// hand-out to end some other way (fail closed: a head is never handed to
// two reviewers).
func (s *Server) reviewCounts(ctx context.Context, repo string, kept []events.Event, now time.Time) dispatch.ReviewCounts {
	var logins []string
	for _, e := range kept {
		if e.Kind == events.Review && now.Sub(e.At) < dispatch.HandoutIdle {
			logins = append(logins, e.Agent)
		}
	}
	return s.reviewersCount(ctx, repo, logins, func() []events.Event { return kept }, false)
}

// PaceReviewCounts is route.Router.ReviewCounts: which of logins' reviews
// end a pull request's wait for a reviewer for the pace signals (#1647).
// The same accounts count as for reviewCounts, but an account whose access
// isn't known (past maxReviewChecks, or not checkable just now) counts as
// a reviewer: for the pace the safe side is holding builders, never
// starting extra.
func (s *Server) PaceReviewCounts(ctx context.Context, repo string, logins []string) dispatch.ReviewCounts {
	return s.reviewersCount(ctx, repo, logins, func() []events.Event { return s.Events.KeptLonger(repo) }, true)
}

// reviewsBy is, per lower-case login and pull request, the commits of the
// review events in evs (for builtOf).
func reviewsBy(evs []events.Event) map[string][]reviewOn {
	out := map[string][]reviewOn{}
	for _, e := range evs {
		if e.Kind != events.Review || e.PR <= 0 {
			continue
		}
		_, commit, _ := strings.Cut(e.Detail, " ")
		k := reviewKey(e.Agent, e.PR)
		out[k] = append(out[k], reviewOn{commit: commit, at: e.At})
	}
	return out
}

// reviewOf is review event e's commit, as builtOf takes it.
func reviewOf(e events.Event) []reviewOn {
	_, commit, _ := strings.Cut(e.Detail, " ")
	return []reviewOn{{commit: commit, at: e.At}}
}

// reviewKey keys reviewsBy: login (lower case) and pull request.
func reviewKey(login string, pr int) string {
	return strings.ToLower(strings.TrimSpace(login)) + "#" + strconv.Itoa(pr)
}

// reviewersCount says which of logins' reviews in repo count as a
// reviewer's: trusted reviewers that are bots (no lookup) and accounts with
// write access (at most maxReviewChecks looked up, cached). As for the
// merge rules (#1652), a trusted reviewer that isn't a bot ("…[bot]")
// counts only while it has write access: someone else could take over a
// renamed or deleted login, so it is looked up as any other account. With
// Only another person on, as for the merge rules (builtBy), a review on a
// pull request by one of who built it doesn't count (builderReview,
// #2124): builders kept for the repository with its current ID and the
// head of the reviews (reviews: the review events, read only while the
// rule is on; builtOf), matched by account ID first. unknown is what an
// account whose access isn't known, or a review on a pull request whose
// builders aren't known, counts as.
func (s *Server) reviewersCount(ctx context.Context, repo string, logins []string, reviews func() []events.Event, unknown bool) dispatch.ReviewCounts {
	writers := map[string]bool{}
	ids := map[string]int64{} // account IDs known, by lower-case login
	// The repository's ID is read once, for the rules and for the
	// builders kept with it (as notifyRepo does).
	readID := s.repoIDOnce(ctx, repo)
	// Rules that can't be read now (policyAt) name no trusted
	// reviewer: only accounts with write access count. Only another
	// person counts as on then, with no builder known (fail closed,
	// #2124): every writer's review counts as unknown does.
	policy, err := s.policyAt(ctx, repo, readID)
	unread := settingsStop(err)
	for _, l := range policy.Reviewers {
		if l = strings.ToLower(strings.TrimSpace(l)); strings.HasSuffix(l, "[bot]") {
			writers[l] = true
		}
	}
	tried := map[string]bool{}
	for _, l := range logins {
		login := strings.ToLower(strings.TrimSpace(l))
		if _, known := writers[login]; login == "" || known || tried[login] || len(tried) >= maxReviewChecks {
			continue
		}
		tried[login] = true
		if w, id, ok := s.writeAccess(ctx, repo, login); ok {
			writers[login] = w
			if id > 0 {
				ids[login] = id // the same answer names it: no second lookup
			}
		}
	}
	var rid repoIDRead
	var by map[string][]reviewOn
	if policy.Review.OtherPerson && !unread {
		rid = readID()
		by = reviewsBy(reviews())
		// Builders are matched by account ID first: look up, before any
		// lock is taken, the IDs not known yet of the writers builtOf
		// would match by ID, those no builder's login matches on a pull
		// request they reviewed (cached; at most maxReviewChecks, as
		// above). Any other ID is never asked for.
		asked := map[string]bool{}
		for k, revs := range by {
			i := strings.LastIndexByte(k, '#')
			login := k[:i]
			pr, _ := strconv.Atoi(k[i+1:])
			if _, known := ids[login]; !writers[login] || known || asked[login] || len(asked) >= maxReviewChecks || !s.needsID(repo, rid, pr, login, revs) {
				continue
			}
			asked[login] = true
			ids[login] = s.accountID(ctx, repo, login)
		}
	}
	// Builders noted after needsID ran above are matched without an ID
	// looked up for them, so builtOf says "not known": unknown (the safe side).
	return func(login string, pr int) bool {
		w, ok := writers[strings.ToLower(strings.TrimSpace(login))]
		if !ok {
			return unknown
		}
		if w && unread {
			return unknown
		}
		if w && policy.Review.OtherPerson {
			// Who built it: unknown counts as unknown does.
			l := strings.ToLower(strings.TrimSpace(login))
			if built, known := s.builtOf(repo, rid, pr, l, by[reviewKey(l, pr)], func() int64 { return ids[l] }); !known {
				return unknown
			} else if built {
				return false
			}
		}
		return w
	}
}

// writeAccess says whether login has write access to repo, as the merge
// rules ask it (merge.go): through the App's cached lookup when it is on,
// else the code host's answer, cached for permTTL. id is the account ID
// the same answer named, the one login belongs to now (0: not known). ok
// is false when that can't be found out now.
func (s *Server) writeAccess(ctx context.Context, repo, login string) (writer bool, id int64, ok bool) {
	if s.GitHub == nil {
		return false, 0, false
	}
	var perm string
	var err error
	if s.App != nil {
		perm, id, err = s.permissionWithID(ctx, login, 0, repo, false, true)
	} else {
		perm, id, err = s.hostAccount(ctx, repo, login)
	}
	if err != nil {
		return false, 0, false
	}
	return perm == "admin" || perm == "maintain" || perm == "write", max(id, 0), true
}

// needsID says whether builtOf, for login's reviews on pull request pr
// (reviews), would ask login's account ID: no builder's login matches it
// and the builders kept have IDs. Asked before the lookup, so an ID is
// looked up only when it decides something.
func (s *Server) needsID(repo string, rid repoIDRead, pr int, login string, reviews []reviewOn) bool {
	asked := false
	s.builtOf(repo, rid, pr, login, reviews, func() int64 { asked = true; return 0 })
	return asked
}

// permCacheMax bounds a permCache; past it, the busiest organization gives
// up its oldest answer, never another organization's (listcache.LRU).
const permCacheMax = 10000

// permCache keeps the answers by lower-case repository, NUL and lower-case
// login, grouped by the repository's owner.
type permCache struct {
	m *listcache.LRU[string, hostAnswer]
}

func newPermCache() *permCache {
	return &permCache{m: listcache.NewLRU[string, hostAnswer](permCacheMax, permCacheMax, func(k string) string {
		repo, _, _ := strings.Cut(k, "\x00")
		return ownerOf(repo)
	})}
}

// hostAnswer is one kept answer of the code host: the access and the
// account ID it named (0: none).
type hostAnswer struct {
	perm string
	id   int64
	at   time.Time
}

// hostAccount is login's access to repo as the code host answers it
// without the App, with the account ID the answer named, the one login
// belongs to now (0: none). It is kept for permTTL so a repeated can_merge
// or pace snapshot asks it again only after that. Errors aren't kept.
func (s *Server) hostAccount(ctx context.Context, repo, login string) (string, int64, error) {
	c := s.per.hostPerms.get(newPermCache) // the cache of the code host's answers
	key := strings.ToLower(repo) + "\x00" + strings.ToLower(login)
	now := s.Now()
	if e, ok := c.m.Get(key); ok && now.Sub(e.at) < permTTL {
		return e.perm, e.id, nil
	}
	// Callers asking at once about one login share one lookup, whose
	// answer carries both.
	out, err := s.sharedAccountCtx(ctx, "host|"+key, func() (accountAnswer, error) {
		owner, name, _ := strings.Cut(repo, "/")
		p, id, err := s.GitHub.Permission(ctx, owner, name, login)
		return accountAnswer{perm: p, id: id}, err
	})
	if err != nil {
		return "", 0, err
	}
	perm, id := out.perm, out.id
	c.m.Put(key, hostAnswer{perm: perm, id: id, at: now})
	return perm, id, nil
}

// accountID is the GitHub account ID login belongs to now, from the code
// host's access answer (hostAccount, cached), or 0 when it can't be told.
func (s *Server) accountID(ctx context.Context, repo, login string) int64 {
	if s.GitHub == nil || strings.TrimSpace(login) == "" {
		return 0
	}
	_, id, err := s.hostAccount(ctx, repo, strings.TrimSpace(login))
	if err != nil || id < 0 {
		return 0
	}
	return id
}

// endStartWait bounds recording a start's end, so a slow database doesn't
// hold the usage report's answer.
const endStartWait = 5 * time.Second

// endRunHandouts ends the hand-outs of the run that sent a final usage
// report (docs/design/launch/README.md: "A hand-out ends when that
// reviewer's run ends"): the run of startID, or without one the connector
// session agent (login/name). It records an end only when the run holds an
// open hand-out, so a report sent again records nothing. With a start ID it
// also records the end on the start (endStart), whatever its role.
func (s *Server) endRunHandouts(ctx context.Context, repo, startID, agent string) {
	if startID == "" && agent == "" {
		return
	}
	if startID != "" {
		s.endStart(ctx, repo, startID)
		s.releaseEndedClaims(ctx, repo, startID)
	}
	run := dispatch.Handout{Agent: agent, StartID: startID}
	unlock := dispatch.LockHandouts(repo)
	defer unlock()
	now := s.Now()
	// No review counts here: a hand-out still open for any reader (one a
	// review from an account without write access didn't end) is ended.
	noReview := func(string, int) bool { return false }
	if _, ok := dispatch.HeldBy(dispatch.LiveHandoutsCounting(s.Events.KeptLonger(repo), now, noReview), run); !ok {
		return
	}
	s.Events.Add(dispatch.HandoutEndEvent(repo, dispatch.HandoutEnd{Agent: agent, StartID: startID, Why: dispatch.EndRunEnded, At: now}))
}

// endStart records on repo's start startID that its run ended (#1939), so
// it stops counting as running at once (dispatch.StartRunning) for the
// dispatcher and the "agents working" count, on every server copy: the end
// is saved with the start. This copy's cached starts are dropped and the
// dispatcher asked to run, so work the start held (one fixer at a time)
// isn't kept waiting. Other copies drop their cached starts within
// runningCacheTTL, and their dispatcher reads the end on its next run.
// Without a database, or when the end can't be saved (logged), the start
// counts as running as before, until CallInWindow after its last call.
// The save keeps ctx's values but not its cancellation (the report is
// already answered for), bounded by endStartWait.
func (s *Server) endStart(ctx context.Context, repo, startID string) {
	if s.Launch.Store == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), endStartWait)
	defer cancel()
	marked, err := s.Launch.Store.MarkStartEnded(ctx, repo, startID, s.Now())
	if err != nil {
		s.Log.Warn("usage: couldn't save that a start's run ended; it counts as running until it stops calling in", "repo", repo, "start", startID, "err", err)
		return
	}
	if marked {
		s.Launch.running.reset(repo)
		s.Launch.kickIfLaunchers(repo)
	}
}

// connectorHandOut is handOut for a can_merge through the connector (held:
// see handOutIf). Its hand-out also needs write access to the repository,
// asked fresh from GitHub as for a claim: a hand-out changes who reviews
// and what the dispatcher starts, so a login that can only read the
// repository (or whose access can't be checked just now) gets its answer
// without one. Access is asked only once the caller is known to be a
// reviewer run and the head waits for one, so a builder's can_merge costs
// no extra GitHub call.
func (s *Server) connectorHandOut(ctx context.Context, agent string, ans mergeAnswer, held bool) *reviewHandout {
	return s.handOutIf(ctx, agent, true, ans, held, func() (binding, bool) { return binding{}, s.need(ctx, ans.Repo, true) == nil })
}

// apiHandOut is handOut for a can_merge through the API (r; held: see
// handOutIf). A head is handed only to a run whose approval apiApprove
// would take, by apiApprove's own checks: the request's key may approve
// (roleAllows: not a builder's start key; tokenBinding: not a CI start key
// with sign-in on, not the server-wide key on an App server, not a key
// with no maker while sign-in is on, a maker who still has write access),
// the run's start may (roleOK), and neither the name apiApprove would store
// it under (approverName) nor the key ever claimed a task in the
// repository (approverRefusal). A run that couldn't approve would hold the
// head for nothing. Anything that can't be checked hands out nothing: fail
// closed. The checks run only once the caller is known to be a reviewer
// start and the head waits for one, so a builder's can_merge costs no
// lookup.
func (s *Server) apiHandOut(r *http.Request, agent string, ans mergeAnswer, held bool) *reviewHandout {
	return s.handOutIf(r.Context(), agent, false, ans, held, func() (binding, bool) {
		var w noReply // the refusals are apiApprove's to write
		if !roleAllows(&w, r, agenttoken.RoleReviewer) || !s.roleOK(&w, r, ans.Repo, strings.TrimSpace(agent), useApprove) {
			return binding{}, false
		}
		return s.handOutBinding(&w, r, ans.Repo)
	})
}

// handOutBinding is tokenBinding for apiHandOut, with the key maker's
// write access remembered for handOutBindingTTL per repository and access
// key once GitHub said yes (rememberedWrites): a reviewer run's can_merge,
// asked again while its head waits, doesn't ask GitHub each time. The
// key's other checks run each time, and the key is checked once per call.
// A refusal, or a question GitHub didn't answer, isn't remembered.
// apiApprove still asks GitHub fresh, so an approval never counts on a
// remembered answer.
func (s *Server) handOutBinding(w http.ResponseWriter, r *http.Request, repo string) (binding, bool) {
	if scope(r) == "" || s.Tokens == nil {
		return s.tokenBinding(w, r, repo)
	}
	// With a scope the request's key isn't the server-wide one, so
	// tokenBinding's sharedOnApp refusal can't apply.
	c, err := s.Tokens.Check(strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), s.Now())
	if err != nil {
		writeErr(w, http.StatusUnauthorized, msgKeyInvalid)
		return binding{}, false
	}
	return s.keyBinding(w, r, repo, c, s.rememberedWrites)
}

// rememberedWrites is makerWrites, its yes remembered for
// handOutBindingTTL per repository and key nonce.
func (s *Server) rememberedWrites(w http.ResponseWriter, r *http.Request, repo string, c agenttoken.Claims) bool {
	m := &s.handOuts
	now := s.Now()
	k := strings.ToLower(repo) + "\x00" + c.Nonce
	m.mu.Lock()
	reads := m.cache()
	m.mu.Unlock()
	at, ok := reads.Get(k)
	if ok && now.Sub(at) < handOutBindingTTL && !now.Before(at) {
		return true
	}
	if !s.makerWrites(w, r, repo, c) {
		return false
	}
	reads.Put(k, now)
	return true
}

const (
	// handOutBindingTTL is how long rememberedWrites remembers a key
	// maker's write access: seconds, so a maker who loses write access
	// stops being handed heads soon after.
	handOutBindingTTL = 15 * time.Second
	// handOutBindingMax caps the remembered answers of one server (the
	// busiest organization's oldest goes when it's reached).
	handOutBindingMax = 1000
)

// bindingMemo is one server's remembered yes answers to makerWrites for
// hand-outs: lower-case repository and key nonce → when it was read.
type bindingMemo struct {
	mu    sync.Mutex
	reads *listcache.LRU[string, time.Time]
	// limits are the server's approval limits (Server.approveLimits),
	// kept here so reaching them creates nothing else (#2146).
	limits approveLimits
}

// noReply is a ResponseWriter that drops what it is given: apiHandOut runs
// apiApprove's checks, which write their refusals, only to learn whether
// they refuse.
type noReply struct{ h http.Header }

func (n *noReply) Header() http.Header {
	if n.h == nil {
		n.h = http.Header{}
	}
	return n.h
}
func (*noReply) Write(b []byte) (int, error) { return len(b), nil }
func (*noReply) WriteHeader(int)             {}

// reviewUsageHeld checks a new review hand-out of ans's head to agent
// against the usage limits (docs/design/usage/README.md, "A review
// hand-out" and "What agents are told"; #315): quiet hours and a plan
// limit hold it; otherwise a reviewer start's run (startID) reserves one
// review estimate (store.ReserveRun: nothing more when its start or an
// earlier hand-out already reserved that pull request), and a run without
// a start ID only checks that one fits, without reserving: nothing would
// end its reservation. nil when the hand-out may go ahead. A hold is
// recorded as task_asked "<code> via can_merge". Limits that can't be read
// hand out nothing (fail closed). Called with the hand-outs' lock held, so
// two runs can't both reserve a head.
func (s *Server) reviewUsageHeld(ctx context.Context, ans mergeAnswer, agent, startID string) *reviewHandout {
	if s.Router == nil || s.Router.Usage == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, runLimitRead)
	defer cancel()
	unread := func(err error) *reviewHandout {
		s.Log.Warn("couldn't check a review hand-out against the usage limits; nothing is handed out until they can be", "repo", ans.Repo, "pr", ans.PR, "err", err)
		return &reviewHandout{Status: handoutHeld, Message: usageLimitsUnread}
	}
	l, err := s.Router.Usage.Limits(ctx, ans.Repo, s.Now())
	if err != nil {
		return unread(err)
	}
	if !l.On {
		return nil
	}
	if l.At.IsZero() {
		l.At = s.Now()
	}
	// A budget that only tells people when it is full holds no review.
	l = l.Holding()
	if res, held := l.HeldNow(l.At); held {
		return s.reviewHeld(ans.Repo, agent, res)
	}
	w := s.Router.ReviewReservation(s.withAgentTier(ctx, ans.Repo, agent), ans.Repo, agent, ans.PR)
	if rs, ok := s.Usage.(RunLimitStore); ok && startID != "" {
		got, err := rs.ReserveRun(ctx, store.ReserveChain{Repo: ans.Repo, Budgets: l.Chain, Now: l.At},
			store.ReserveItem{StartID: startID, PR: ans.PR, Kind: w.Kind, Tier: w.Tier, HighEnd: w.HighEnd, Finishing: w.Finishing})
		switch {
		case err == nil && got.Held:
			return s.reviewHeld(ans.Repo, agent, l.HoldAnswer(got.Hold, w))
		case err == nil:
			return nil
		case !errors.Is(err, store.ErrRunNotInFlight):
			return unread(err)
		}
		// A run that already ended: checked as one without a start ID.
	}
	if hold, fits := usage.Fits(l.States(), w.Tier, w.HighEnd, !w.Finishing, l.At); !fits {
		return s.reviewHeld(ans.Repo, agent, l.HoldAnswer(hold, w))
	}
	return nil
}

// reviewHeld is a can_merge's held hand-out for res (a wait with a usage
// code and its sentence), recorded as task_asked "<code> via can_merge".
func (s *Server) reviewHeld(repo, agent string, res route.Result) *reviewHandout {
	s.noteTaskAsked(repo, agent, askedVia(res, "can_merge"))
	return &reviewHandout{Status: handoutHeld, Why: res.Why, Message: res.Reason}
}

// yours is the answer for a head handed to the caller.
func yours(pr int, until time.Time) *reviewHandout {
	return &reviewHandout{Status: handoutYours, Until: until,
		Message: fmt.Sprintf("Pull request #%d at this commit is yours to review: no other reviewer is given it until %s, or until you approve it or ask for changes. Review one pull request at a time.",
			pr, until.UTC().Format("15:04 UTC"))}
}

// sameHolder reports whether hand-out h is the run that b names: the same
// start, or for runs without one, the same agent name.
func sameHolder(h, b dispatch.Handout) bool {
	if h.StartID != "" || b.StartID != "" {
		return h.StartID == b.StartID
	}
	return strings.EqualFold(strings.TrimSpace(h.Agent), strings.TrimSpace(b.Agent))
}

// reviewerRun says whether agent is a reviewer run in ans.Repo, its start
// ID, and the binding its approval would be bound to. A name with a start
// ID counts only when that start is a reviewer start of the repository made
// less than startRunLimit ago, whatever the session (a builder start's name
// never does). A name without one never counts, through the connector
// too (#3439): it reads the answer and is handed nothing. Then
// bind (see handOutIf), when not nil, must allow it. The binding is the
// signed-in account's through the connector (connectorBinding: a sign-in
// with no account ID counts as not a reviewer, as approve would refuse it,
// errNoAccount), and bind's (the request's key) through the API. Either way
// it counts only while approverRefusal doesn't refuse it by that binding
// and the name its approval would be stored under (approverName): neither
// ever claimed a task in the repository, as approve_pr would refuse it.
// A name with a start ID also counts only while startNameRefusal doesn't
// refuse it by that binding: the start is the key's own, or no other
// account's run (the connector's account, or the key's maker: #2115,
// #2145), as approve_pr would refuse it otherwise; it is given the start
// reviewerStart read, so the start is read once (#2146). A
// reviewer start refused through the connector because its account claimed
// tasks there is recorded (noteAccountRefused, #1901). Anything Mergepace
// can't check (no database, a lookup that fails) counts as not a reviewer:
// no head is handed out.
func (s *Server) reviewerRun(ctx context.Context, ans mergeAnswer, agent string, connector bool, bind func() (binding, bool)) (startID string, b binding, ok bool) {
	repo := ans.Repo
	var st launcher.Start
	_, id, has := launcher.StartIDFromAgent(agent)
	if !has {
		// A name without a start ID is never a reviewer run, through the
		// connector too (#3439): a session that only reads can_merge's
		// answer reserves no head and keeps no reviewer off it.
		return "", binding{}, false
	}
	st, ok = s.reviewerStart(ctx, repo, id)
	if !ok {
		return "", binding{}, false
	}
	if connector {
		// The account is checked before bind (a write-access lookup), so a
		// reviewer start on an account that claimed tasks is recorded
		// whatever its access.
		if b = connectorBinding(ctx); !b.connector {
			return "", binding{}, false
		}
		if err := s.approverRefusal(ctx, repo, agent, b); err != nil {
			if err == errAccountClaimed && st.ID != "" {
				s.noteAccountRefused(ctx, ans, agent, st)
			}
			return "", binding{}, false
		}
		// A name ending with another account's start ID (#2115): approve_pr
		// refuses it, so it is handed nothing. Anything that can't be told
		// refuses too (fail closed).
		if st.ID != "" && s.startNameRefusal(ctx, repo, agent, b, knownStart(st)) != nil {
			return "", binding{}, false
		}
		// The start's role, as approve_pr checks it (mcpRoleCheck): an
		// account whose connector runs a launcher with several roles
		// (builder, planner, improver) can approve only under a reviewer
		// start's ID, so a name without one is handed nothing (#2405).
		// A role that can't be read refuses too (fail closed).
		if s.mcpRoleCheck(ctx, repo, agent, useApprove) != nil {
			return "", binding{}, false
		}
		if bind != nil {
			if _, ok := bind(); !ok {
				return "", binding{}, false
			}
		}
		return st.ID, b, true
	}
	if bind != nil {
		if b, ok = bind(); !ok {
			return "", binding{}, false
		}
	}
	if s.approverRefusal(ctx, repo, approverName(ctx, agent), b) != nil {
		return "", binding{}, false
	}
	// A key naming another account's start (#2145): approve refuses it, so
	// it is handed nothing. Anything that can't be told refuses too (fail
	// closed).
	if st.ID != "" && s.startNameRefusal(ctx, repo, agent, b, knownStart(st)) != nil {
		return "", binding{}, false
	}
	return st.ID, b, true
}

// reviewerStartName reports whether agent's name ends with the ID of a
// reviewer start of repo (reviewerStart): only such a name is added to
// Agents seen by can_merge (#3439). A name without a start ID is never one,
// and costs no lookup.
func (s *Server) reviewerStartName(ctx context.Context, repo, agent string) bool {
	_, id, has := launcher.StartIDFromAgent(agent)
	if !has {
		return false
	}
	_, ok := s.reviewerStart(ctx, repo, id)
	return ok
}

// reviewerStart is repo's reviewer start with ID id, made less than
// startRunLimit ago; false when there is none, it was made for one kind of
// reviewer, or the starts can't be read (no database, a lookup that
// fails).
func (s *Server) reviewerStart(ctx context.Context, repo, id string) (launcher.Start, bool) {
	if s.Launch.Store == nil {
		return launcher.Start{}, false
	}
	starts, err := s.Launch.Store.RecentStarts(ctx, repo, s.Now().Add(-startRunLimit))
	if err != nil {
		s.Log.Warn("couldn't read the starts, so no reviewer run is known", "repo", repo, "err", err)
		return launcher.Start{}, false
	}
	for _, c := range starts {
		if strings.EqualFold(c.ID, id) {
			// A reviewer of one kind (#1233) looks beside the general
			// reviewer and can't approve yet: it is never handed a head.
			return c, c.Role == launcher.RoleReviewer && c.Kind == ""
		}
	}
	return launcher.Start{}, false
}

// approvedAs reports whether the key or connector account of binding b
// (binding.self, as approverKey reads an approval) already approved ans's
// head through Mergepace, under any name: another approval through it
// would count with that one as one reviewer (same_reviewer), so its run
// isn't handed the head, as a run of the same name isn't (approvedUnder).
// Only approvals that may count (approvals.Approval.Counts) are compared,
// and, as sameReviewer does, only those given on the pull request's base
// now (ans.base): one given before the base changed no longer counts, so
// it doesn't keep its key or account from the head. While the base isn't
// known, and for an approval saved before bases were recorded, every base
// matches (no hand-out: the stricter side). Approvals that can't be read
// count as approved: no hand-out, as none of them would count then either.
// A binding with no key (b.self() == "") never matches.
func (s *Server) approvedAs(ctx context.Context, ans mergeAnswer, b binding) bool {
	key := b.self()
	if key == "" {
		return false
	}
	list, _, err := s.headApprovals(ctx, ans.Repo, ans.PR, ans.Head, ans.carryFrom())
	if err != nil {
		return true
	}
	for _, a := range list {
		onBase := ans.base == "" || a.Base == "" || a.Base == ans.base
		if onBase && a.Counts() && a.Bound() == !b.connector && approverKey(a) == key {
			return true
		}
	}
	return false
}

// noteAccountRefused records (recordApproveRefused) that reviewer start
// st, asking about ans through the connector as agent, was handed nothing
// because its account claimed tasks in the repository: its approvals
// through the connector can't count there, so ReviewersCantApprove can
// stop starting reviewers through its launcher (#1901). Not recorded while
// another run holds the head: a run that could approve with its key
// wouldn't have been handed that head either. (ReviewersCantApprove counts
// it only for a start whose own run signs in as the same account,
// startAccount, so neither is one of another account.) A refusal already noted in the last hour
// (refusedNotes) reads no events (#2015).
func (s *Server) noteAccountRefused(ctx context.Context, ans mergeAnswer, agent string, st launcher.Start) {
	b := connectorBinding(ctx)
	if b.maker == 0 || b.maker != startAccount(st, true) || s.refusedNotes().seen(ans.Repo, approveRefusedKey(ans.Repo, st.ID, ans.PR), s.Now()) {
		return
	}
	live := dispatch.LiveHandouts(s.Events.KeptLonger(ans.Repo), s.Now())
	if h, ok := dispatch.HandoutFor(live, ans.PR, ans.Head); ok && !strings.EqualFold(h.StartID, st.ID) {
		return
	}
	s.recordApproveRefused(ans.Repo, ans.PR, agent, st.ID, b.maker, false)
}

// cache is the remembered answers, made on first use (under mu).
func (m *bindingMemo) cache() *listcache.LRU[string, time.Time] {
	if m.reads == nil {
		m.reads = listcache.NewLRU[string, time.Time](handOutBindingMax, handOutBindingMax, func(k string) string {
			repo, _, _ := strings.Cut(k, "\x00")
			return ownerOf(repo)
		})
	}
	return m.reads
}

// withBrief adds the review brief (taskbrief.ForReview) to a "yours"
// hand-out, from the changed files can_merge already read, the cached tree
// and the saved findings: no code host call. Recent merges are left out.
func withBrief(s *Server, h *reviewHandout, ans mergeAnswer) *reviewHandout {
	var tree []string
	if t, ok := s.trees().Cached(ans.Repo); ok {
		tree = t.Paths()
	}
	h.Brief = taskbrief.ForReview(ans.files, tree, s.briefFindings(ans.Repo)).Text()
	return h
}
