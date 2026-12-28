package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/agentplan"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/notify"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/setupcheck"
	"github.com/mergepace/mergepace/internal/stuck"
)

// The agent plan (docs/design/launch/README.md, "The agents you need, set
// up in one step", part 1): which agents a repository needs now, against
// what is connected. It is made from what Mergepace already keeps (the
// router's cached task list and open pull requests, the merge rules check's
// kept decisions, the live waits and the launchers), so it costs no extra
// reads of the code host. It is made again, and noted for the Setup row's
// 30-minute rule, on each dispatcher run (RepoFacts), each repo_status and
// GET /api/v1/status, each GET /api/v1/repos/{owner}/{name}/agent-plan and
// each view of the Setup page. Gaps are shown, never blocking.

// keyAgentPlan is the Setup row the agent plan adds while a gap lasts.
const keyAgentPlan = "agent_plan"

// planFor makes repo's plan from st, q (nil: the tasks couldn't be read,
// so none count as free) and open (the open pull requests from the same
// snapshot), and notes it.
func (s *Server) planFor(ctx context.Context, repo string, st route.Status, q *route.Queue, open []codehost.Change) agentplan.Plan {
	return s.planForReads(ctx, repo, st, q, open, nil)
}

// planForReads is planFor with reads, what a dispatcher run already read of
// the timelines (nil: none).
func (s *Server) planForReads(ctx context.Context, repo string, st route.Status, q *route.Queue, open []codehost.Change, reads *baseChangeReads) agentplan.Plan {
	p, _ := s.planWithStuck(ctx, repo, st, q, open, reads)
	return p
}

// planWithStuck is planForReads with repo_status's stuck items for the pull
// requests unknown too long (agentplan_unknown.go).
func (s *Server) planWithStuck(ctx context.Context, repo string, st route.Status, q *route.Queue, open []codehost.Change, reads *baseChangeReads) (agentplan.Plan, []stuck.Item) {
	f := agentplan.Facts{PaceTarget: st.Target}
	if st.TargetUnknown {
		// The settings can't be read now (Status.TargetUnknown): ask for no
		// builders until they can, never a need worked out on a guess.
		f.PaceTarget = 0
	}
	if q != nil {
		f.FreeTasks = q.Ready
		f.FreeByTier = q.FreeTiers
		for _, w := range q.FileWaits {
			f.FileWaits = append(f.FileWaits, agentplan.FileWait{Holder: w.Holder, Entry: w.Entry, Tasks: w.Tasks})
		}
		for _, t := range q.Tasks {
			if t.WaitsFor == "" {
				f.FreeTiers = append(f.FreeTiers, t.Tier)
			}
		}
	}
	// Rules that can't be read now (policyChecked) ask for no reviewer:
	// the plan shows gaps only, never blocks.
	policy, err := s.policyChecked(ctx, repo)
	f.RulesAskReviewer = asksReviewer(policy)
	// decided: the open pull requests were gone over with rules and
	// settings read, so unknown is the whole list (or none wait, when the
	// rules ask for no reviewer). Otherwise the saved since-times are kept.
	decided := !settingsStop(err)
	var unknown []int
	if f.RulesAskReviewer {
		f.AccountsShort = s.rulesNeedMoreReviewers(ctx, repo, policy)
		var ran bool
		f.Waiting, f.SecondReviewer, unknown, ran = s.planWaitingRan(ctx, repo, open, reads)
		decided = decided && ran
	}
	f.PullWork = s.planChecksWaiting(ctx, repo, open)
	late := s.unknownTooLong(ctx, repo, open, unknown, decided)
	f.Waiting = append(f.Waiting, late.Counted...)
	now := s.Now()
	waiting, hostHeld := s.hub.connected(repo, now)
	working, from := s.launchersAndTiers(ctx, repo)
	f.Agents = append(waiting, working...)
	f.Running = s.planRunning(ctx, repo, now, from)
	p := agentplan.Make(f)
	if st.TargetUnknown {
		p.Builders.Text = "Builders: unknown for now, this repository's settings can't be read just now"
	}
	sayHostHeld(&p, hostHeld, now)
	sayUnknown(&p, late.Young)
	sayUnknownLate(&p, late.Lines)
	s.plans.Note(repo, p, now)
	return p, late.Stuck
}

// bigFileWait is how many tasks one claimed Paths entry must hold up before
// repo_status names it in held.
const bigFileWait = 3

// fileWaitHeld is repo_status's held lines for the claimed Paths entries
// that keep bigFileWait or more tasks waiting ("8 tasks wait for files held
// by #319 (docs/x/*-319-*.md)."), most tasks first; none when q is nil.
func fileWaitHeld(q *route.Queue) []string {
	if q == nil {
		return nil
	}
	var out []string
	for _, w := range q.FileWaits {
		if w.Tasks >= bigFileWait {
			out = append(out, agentplan.FileWait{Holder: w.Holder, Entry: w.Entry, Tasks: w.Tasks}.Text()+".")
		}
	}
	return out
}

// planNow is planFor with st read from the router, its tasks and its open
// pull requests read from the same cached snapshot.
func (s *Server) planNow(ctx context.Context, repo string, st route.Status) agentplan.Plan {
	var qp *route.Queue
	if q, err := s.Router.Queue(ctx, repo); err == nil {
		qp = &q
	} else {
		s.Log.Warn("agent plan: couldn't read the tasks; none count as free", "repo", repo, "err", err)
	}
	open, err := s.Router.OpenPulls(ctx, repo)
	if err != nil {
		s.Log.Warn("agent plan: couldn't read the open pull requests; none count as waiting", "repo", repo, "err", err)
	}
	return s.planFor(ctx, repo, st, qp, open)
}

// NotePlan notes repo's agent plan, for the dispatcher's backstop to run for
// repositories that have no launchers, so their Setup row shows without
// anyone calling repo_status or opening Setup. It only notes a repository
// whose snapshot is already cached (read within the router's cache time by
// a page, an agent or the dispatcher); for any other it does nothing, so the
// backstop never causes a git host read of an idle repository. For a cached
// one, the open pull requests come from that snapshot and the task list from
// the router's own task cache; a timeline is read for each pull request a started
// reviewer approved (at most dispatchMaxPulls), as nothing else keeps them.
// The dispatcher's own run passes what it read instead (planFor).
func (s *Server) NotePlan(ctx context.Context, repo string) {
	if s.Router == nil || !slices.Contains(s.Router.CachedRepos(), strings.ToLower(repo)) {
		return
	}
	if st, err := s.Router.Status(ctx, repo); err == nil {
		s.planNow(ctx, repo, st)
	}
}

// rulesNeedMoreReviewers reports whether a rule of p needs more reviewer
// agents than can approve, by the check Rules uses (reviewersShort over
// reviewersFact), so Team and Rules never disagree (#5511).
func (s *Server) rulesNeedMoreReviewers(ctx context.Context, repo string, p mergerule.Policy) bool {
	outs := []mergerule.Outcome{p.Default}
	for _, r := range p.Rules {
		outs = append(outs, r.Then)
	}
	if !needsReviewers(outs...) {
		return false
	}
	r := s.reviewersFact(ctx, repo)
	return slices.ContainsFunc(outs, func(o mergerule.Outcome) bool { return reviewersShort(r, o) })
}

// asksReviewer reports whether any of p's outcomes needs a reviewer agent.
func asksReviewer(p mergerule.Policy) bool {
	if p.Default.Kind == mergerule.ReviewerAgent {
		return true
	}
	return slices.ContainsFunc(p.Rules, func(r mergerule.Rule) bool { return r.Then.Kind == mergerule.ReviewerAgent })
}

// planWaiting is the agents' pull requests in open that wait for a reviewer
// agent on their current head, by the kept merge decisions (the same the
// dispatcher reads; a pull request without one isn't counted yet), at most
// dispatchMaxPulls of the agents' and as many of people's. A head with changes asked waits for its
// builder, not a reviewer, and a head a reviewer Mergepace started already
// approved gets no more reviewer starts (startApprovedOn, #1484), so it
// asks for no reviewer agent either. As in the dispatcher, an approval
// given at or before the base branch last changed holds nothing (#1841),
// and a timeline that can't be read keeps the hold (dispatchBaseChanges).
// Such a head whose rule asks for 2 or more reviewer agents is in second
// instead (#2881): it still waits, for a reviewer under another name or a
// person, and the plan says so rather than "nothing waits".
func (s *Server) planWaiting(ctx context.Context, repo string, open []codehost.Change, reads *baseChangeReads) (out []agentplan.Review, second []int, unknown []int) {
	out, second, unknown, _ = s.planWaitingRan(ctx, repo, open, reads)
	return out, second, unknown
}

// planWaitingRan is planWaiting, also saying whether it went over open:
// false when the settings couldn't be read, so unknown isn't the list.
func (s *Server) planWaitingRan(ctx context.Context, repo string, open []codehost.Change, reads *baseChangeReads) (out []agentplan.Review, second []int, unknown []int, ran bool) {
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return nil, nil, nil, false // no settings to tell agents' pull requests by: none counted
	}
	var evs []events.Event
	read := false
	looked, peopleLooked, decides := 0, 0, 0 // people's pull requests have their own cap (#4044)
	if reads != nil {
		// A dispatcher run's own plan: it just decided what it could
		// (prDecision), so no more reads for the same pull requests.
		decides = dispatchDecides
	}
	for _, p := range open {
		if looked == dispatchMaxPulls && peopleLooked == dispatchMaxPulls {
			break
		}
		// A person's pull request waits for a reviewer agent like an
		// agent's (#1553): not a draft, not from a fork. It has its own
		// cap, as in the dispatcher, so many of them never push an agent's
		// pull request past the cap (#4044).
		if s.agentPull(ctx, repo, p, cfg) {
			if looked == dispatchMaxPulls {
				continue
			}
			looked++
		} else {
			if p.Draft || p.FromFork || peopleLooked == dispatchMaxPulls {
				continue
			}
			peopleLooked++
		}
		// The kept decision, or one worked out now when none is kept (after
		// a restart): a pull request is never skipped for lack of one (#3611).
		ans, ok := s.planDecision(ctx, repo, p, &decides)
		if !ok {
			unknown = append(unknown, p.Number)
			continue
		}
		if ans.Head != p.HeadSHA || !s.reviewWaits(ans) {
			continue
		}
		if !read {
			evs, read = s.Events.KeptLonger(repo), true
		}
		if need := s.reviewNeedOn(ctx, repo, evs, p.Number, p.HeadSHA, "agent plan", nil, reads); need.Approved() {
			if need.Reviewing {
				continue // another launcher's run is reviewing it (#4323)
			}
			if ans.Outcome.ReviewersNeeded() >= 2 {
				second = append(second, p.Number)
			}
			continue
		}
		out = append(out, agentplan.Review{Reviewers: max(ans.Outcome.ReviewersNeeded(), 1), Strong: ans.risky || ans.alerts})
	}
	return out, second, unknown, true
}

// hostHeldRole is how many of a role's waiting worker keys are held only
// for the code host's limits, and when the first of them gets work again.
type hostHeldRole struct {
	n     int
	until time.Time
}

// connected is one agent per worker key waiting for repo now (an open wait,
// or one lingering between two waits), with the tiers it serves. Keys held
// for silent starts or for the code host's limits, or skipped for an offer
// they didn't confirm, and workers whose agent isn't installed or signed
// in, get no offers, so they don't count. hostHeld is, by role, the keys
// that would count but for the code host's limits (sayHostHeld).
func (h *workHub) connected(repo string, now time.Time) (out []agentplan.Agent, hostHeld map[string]hostHeldRole) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, w := range h.perRepo[strings.ToLower(repo)] {
		if (w.ended && !w.lingering(now)) || !w.ready() || h.held[w.key.Nonce] || h.skipped(w.key.Nonce, now) {
			continue
		}
		if until, held := h.hostUntil(w.key.Nonce, now); held {
			if hostHeld == nil {
				hostHeld = map[string]hostHeldRole{}
			}
			r := hostHeld[w.key.Role]
			if r.n == 0 || until.Before(r.until) {
				r.until = until
			}
			r.n++
			hostHeld[w.key.Role] = r
			continue
		}
		var tiers []string
		for t, ok := range w.tiers {
			if ok {
				tiers = append(tiers, t)
			}
		}
		// slots: 6c. One per waiting key for now, whatever its free slots.
		out = append(out, agentplan.Agent{Role: w.key.Role, Tiers: tiers})
	}
	return out, hostHeld
}

// sayHostHeld adds to p's lines the waiting worker keys that don't count
// because they are held for the code host's limits, with when they get
// work again, as their own waits are told ("1 held for GitHub's limits:
// gets work again at 14:05 UTC"), and joins p.Text again (Plan.SetText).
func sayHostHeld(p *agentplan.Plan, held map[string]hostHeldRole, now time.Time) {
	if len(held) == 0 {
		return
	}
	for _, l := range []*agentplan.Line{&p.Builders, &p.Reviewers} {
		r, ok := held[l.Role]
		if !ok {
			continue
		}
		l.Add(fmt.Sprintf("%d held for GitHub's limits: gets work again at %s", r.n, notify.ResetAt(r.until, now)))
	}
	p.SetText()
}

// workingLaunchers is repo's launchers of other kinds than the waiting
// worker's (counted by their waits) that are neither paused nor broken: one
// agent per role each serves, of its tier. The reviewer of a launcher held
// because its approvals can't count (heldReviewers, the Setup page's kept
// answer) is Held, so the plan doesn't count it.
func (s *Server) workingLaunchers(ctx context.Context, repo string) []agentplan.Agent {
	out, _ := s.launchersAndTiers(ctx, repo)
	return slices.DeleteFunc(out, func(a agentplan.Agent) bool { return a.Paused })
}

// runFrom is what a run's launcher tells the plan: its tier, and whether
// it can start more though workingLaunchers leaves it out (a waiting worker
// neither paused nor broken: busy with a run, it isn't waiting).
type runFrom struct {
	tier   string
	starts bool
}

// launchersAndTiers is workingLaunchers, and from, each of repo's launchers
// by ID, paused and broken ones too (their runs may still work), for
// planRunning: one read of the launchers for both. A paused one of any kind
// is in out as Paused, so the plan can say what a Resume would start.
func (s *Server) launchersAndTiers(ctx context.Context, repo string) (out []agentplan.Agent, from map[string]runFrom) {
	if s.Launch.Store == nil {
		return nil, nil
	}
	ls, err := s.Launch.Store.RepoLaunchers(ctx, repo)
	if err != nil {
		s.Log.Warn("agent plan: couldn't read the launchers; none count as connected", "repo", repo, "err", err)
		return nil, nil
	}
	ls = sizedLaunchers(ctx, s.Launch.Store, s.Log, repo, ls)
	var held map[string]dispatch.CantApprove
	heldRead := false
	var starts []launcher.Start // the last day's, read once for the failing holds
	startsRead := false
	now := s.Now()
	from = make(map[string]runFrom, len(ls))
	for _, l := range ls {
		working := !l.Paused && l.Broken == ""
		from[l.ID] = runFrom{tier: launcher.TierOf(l), starts: l.Kind == launcher.KindWorker && working}
		if l.Broken != "" || l.Kind == launcher.KindWorker && !l.Paused {
			continue
		}
		if l.Paused {
			for _, r := range l.Serves() {
				out = append(out, agentplan.Agent{Role: string(r), Tiers: []string{launcher.TierOf(l)}, Paused: true})
			}
			continue
		}
		for _, r := range l.Serves() {
			a := agentplan.Agent{Role: string(r), Tiers: []string{launcher.TierOf(l)}}
			if r == launcher.RoleReviewer {
				if !heldRead {
					held, heldRead = s.heldReviewers(ctx, repo), true
				}
				a.Held = held[l.ID] != ""
			}
			if !startsRead {
				startsRead = true
				starts, _ = s.Launch.Store.RecentStarts(ctx, repo, now.Add(-dispatch.BudgetWindow))
			}
			_, a.Failing = dispatch.BackoffOf(l.ID, s.waitsForWork(l), starts, now)
			out = append(out, a)
		}
	}
	return out, from
}

// planRunning is the agents working in repo now, as the Overview and
// repo_status's running count them (route.RunningAgents: the claims held
// and the runs Mergepace started that still run), each with the tier of
// the launcher that started it (from; the cached starts don't keep a
// waiting worker's own tier, so its run has its launcher's), and whether
// that launcher can still start more though it isn't counted as connected
// (a busy waiting worker). An agent no start is known for (one connected
// by hand, or while the starts can't be read) counts as standard and
// starts nothing. A fixer counts as a builder.
func (s *Server) planRunning(ctx context.Context, repo string, now time.Time, from map[string]runFrom) []agentplan.Running {
	var leases []lease.Lease
	if s.Router != nil && s.Router.Leases != nil {
		leases = s.Router.Leases.Active(repo, now)
	}
	recent, starts, _ := s.recentStarts(ctx, repo)
	byID := make(map[string]launcher.Start, len(recent))
	for _, r := range recent {
		byID[strings.ToLower(r.ID)] = r
	}
	var out []agentplan.Running
	for _, r := range route.RunningAgents(leases, starts, now) {
		role := agentplan.RoleBuilder
		if r.Role == route.RoleReviewer {
			role = agentplan.RoleReviewer
		}
		var rf runFrom
		if st, ok := byID[runStartID(r)]; ok {
			rf = from[st.LauncherID]
		}
		out = append(out, agentplan.Running{Role: role, Tier: rf.tier, Starts: rf.starts})
	}
	return out
}

// apiAgentPlan is GET /api/v1/repos/{owner}/{name}/agent-plan: the
// repository's agent plan, with the same access as GET /api/v1/status.
func (s *Server) apiAgentPlan(w http.ResponseWriter, r *http.Request) {
	repo := r.PathValue("owner") + "/" + r.PathValue("name")
	if !validRepo(repo) {
		writeErr(w, http.StatusUnprocessableEntity, "Use the repository as owner/name in the address, for example /api/v1/repos/acme/app/agent-plan.")
		return
	}
	if !inScope(w, r, repo) {
		return
	}
	st, err := s.Router.Status(r.Context(), repo)
	if err != nil {
		routeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s.planNow(r.Context(), repo, st))
}

// agentPlanRow is the Setup row for repo's agent gaps that have lasted
// agentplan.GapFor, from the last plan noted; ok is false when there is
// none.
func (s *Server) agentPlanRow(repo string) (setupcheck.Row, bool) {
	p, roles, ok := s.plans.Lasting(repo, s.Now())
	if !ok || len(roles) == 0 {
		return setupcheck.Row{}, false
	}
	var lines []string
	for _, l := range p.Lines() {
		if slices.Contains(roles, l.Role) {
			lines = append(lines, l.Text)
		}
	}
	return setupcheck.Row{
		Key:    keyAgentPlan,
		State:  setupcheck.Problem,
		Title:  p.Sentence(roles...),
		Detail: strings.Join(lines, ". ") + ". Mergepace keeps handing out the work it can start meanwhile.",
	}, true
}

// sayUnknown adds to the reviewers' line the agents' pull requests whose
// merge decision isn't known yet, so "nothing waits for a review" is never
// said while one of them may (#3611), and joins p.Text again.
func sayUnknown(p *agentplan.Plan, unknown []int) {
	if len(unknown) == 0 {
		return
	}
	refs := make([]string, 0, len(unknown))
	for _, n := range unknown {
		refs = append(refs, fmt.Sprintf("#%d", n))
	}
	p.Reviewers.Add(fmt.Sprintf("not known yet whether %s wait for a review: Mergepace is still checking them", strings.Join(refs, ", ")))
	p.SetText()
}

// planDecision is pull request p's kept decision for its current head or,
// when none is kept (after a restart, or the rules changed), one worked out
// now as can_merge does and kept (#3611): at most dispatchDecides per
// plan, one read per head. It asks no check to run. A pull request whose
// merge check is queued or running isn't read: the check is about to decide
// it. false: not known.
func (s *Server) planDecision(ctx context.Context, repo string, p codehost.Change, decides *int) (mergeAnswer, bool) {
	if p.HeadSHA == "" {
		return mergeAnswer{}, false // no head to decide on
	}
	if ans, _, ok := s.keptDecision(repo, p.Number); ok && ans.Head == p.HeadSHA {
		return ans, true
	}
	if s.checksOn() && !s.checkOff(repo) && s.checkWaiting(repo, p.Number) {
		return mergeAnswer{}, false
	}
	if *decides >= dispatchDecides {
		return mergeAnswer{}, false
	}
	*decides++
	ans, err := s.decideMerge(ctx, repo, p.Number)
	if err != nil {
		if !errors.Is(err, errClosed) && !undecidable(err) && ctx.Err() == nil {
			s.Log.Warn("agent plan: couldn't decide a pull request; trying next time", "repo", repo, "pr", p.Number, "err", err)
		}
		return mergeAnswer{}, false
	}
	s.savedRulesWait(ctx, &ans)
	s.keepAnswer(ans)
	return ans, ans.Head == p.HeadSHA
}
