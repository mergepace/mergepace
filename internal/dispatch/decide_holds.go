package dispatch

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// AskedLasts is how long an admin's "Start a builder on this pull request
// now" (events.BuilderAsked, #5721) waits for its builder: the dispatcher
// runs within seconds of the press, so an ask still not started after
// this (a budget, "Most agents at once" or a missing connection held it)
// lapses rather than start a builder hours later, when nobody expects it.
const AskedLasts = time.Hour

// AskedNote ends the reason of a builder an admin asked for, so start_info
// says why it came outside the usual limits.
const AskedNote = " An admin of the repository asked for this builder on Today."

// askedAt is when the newest ask for a builder on pull request pr in evs
// was made, if one was made less than AskedLasts before now.
func askedAt(evs []events.Event, pr int, now time.Time) (time.Time, bool) {
	var at time.Time
	for _, e := range evs {
		if e.Kind != events.BuilderAsked || e.PR != pr || now.Sub(e.At) >= AskedLasts || e.At.After(now) {
			continue
		}
		if e.At.After(at) {
			at = e.At
		}
	}
	return at, !at.IsZero()
}

// askedServed reports whether a builder was started to fix pull request
// pr at or after at, the time of an ask (any fixing rule): that start is
// the ask's.
func askedServed(starts []Start, pr int, at time.Time) bool {
	for _, s := range starts {
		if s.Role == RoleBuilder && s.PR == pr && fixRule(s.Rule) && !s.At.Before(at) {
			return true
		}
	}
	return false
}

// AskedWaits reports whether an ask for a builder on pull request pr
// (events.BuilderAsked in evs) still waits at now for its builder to be
// started.
func AskedWaits(evs []events.Event, starts []Start, pr int, now time.Time) bool {
	at, ok := askedAt(evs, pr, now)
	return ok && !askedServed(starts, pr, at)
}

// AskedBusy reports whether a press of "Start a builder on this pull
// request now" for pull request pr at now would start nothing new: an ask
// for it (events.BuilderAsked in evs) still waits for its builder, or a
// builder started to fix pr is still going (running, or its agent holds a
// live claim: claiming, by lower-case start ID, as Facts.Claiming). One
// press per pull request until that run ends (#5721).
func AskedBusy(evs []events.Event, starts []Start, claiming map[string]bool, pr int, now time.Time) bool {
	if AskedWaits(evs, starts, pr, now) {
		return true
	}
	for _, s := range starts {
		if s.Role != RoleBuilder || s.PR != pr || !fixRule(s.Rule) {
			continue
		}
		claims := s.ID != "" && claiming[strings.ToLower(s.ID)]
		if claims || startRunning(s, claims, now) {
			return true
		}
	}
	return false
}

// asked starts one builder for a pull request an admin asked one for on
// Today (events.BuilderAsked in ReviewEvents, #5721) and that no builder
// was started for since: through the rule that fits it (requested
// changes, failing CI, a merge conflict or abandoned draft, missing
// checks), with that rule's reason. It goes past the pace target and the
// rule's own count of tries for that review or head, which are what left
// the pull request stuck, but never past what keeps a builder from it
// for a reason that still stands: its task held, an open question, no
// changes, a builder already on it, files held, a refused claim, review
// rounds used up or unread, a review only a person lifts, a failure that
// is main's. "Most agents at once", the daily start budget, the usage
// budgets and the connections still apply (start), and their hold says
// so. Oldest ask first; one a run.
func (d *decider) asked() {
	f := d.f
	type ask struct {
		pr int
		at time.Time
	}
	seen := map[int]bool{}
	var asks []ask
	for _, e := range f.ReviewEvents {
		if e.Kind != events.BuilderAsked || e.PR <= 0 || seen[e.PR] {
			continue
		}
		seen[e.PR] = true
		if at, ok := askedAt(f.ReviewEvents, e.PR, f.Now); ok && !askedServed(f.Starts, e.PR, at) {
			asks = append(asks, ask{e.PR, at})
		}
	}
	slices.SortFunc(asks, func(a, b ask) int { return a.at.Compare(b.at) })
	for _, a := range asks {
		if req, ok := d.askedStart(a.pr); ok {
			req.Reason += AskedNote
			d.start(req)
			return
		}
	}
}

// askedStart is the builder asked for pull request pr (asked), from the
// first of its fixing facts whose builder may start; ok is false when
// none may, or pr needs no builder any more.
func (d *decider) askedStart(pr int) (StartRequest, bool) {
	f := d.f
	free := func(task, head string, held, fixMain bool) bool {
		return !held && !d.waitsForAnswer(pr, task) && !d.isForPerson(task, fixMain) && !d.emptyPR(pr, task) && !d.fixing(pr) && !d.waitsForFiles(pr) &&
			(head == "" || !d.waitsForRefusal(pr, head, task))
	}
	for _, c := range f.ChangesRequested {
		if c.PR != pr || c.RoundsUnread || (c.MaxRounds > 0 && c.Rounds >= c.MaxRounds) || d.reviewStands(c) || d.answeredByBuilder(pr, c.AnsweredAt) {
			continue
		}
		if _, _, ok := d.approvedUnlined(c); ok {
			continue
		}
		if d.refusedFor(pr, c.ReviewID, func(s Start) bool { return d.refusalStands(s, c.Task) }) != nil {
			continue
		}
		if free(c.Task, "", c.TaskHeld, c.FixMain) {
			return d.changesStart(c), true
		}
	}
	for _, c := range f.CIFailing {
		if c.PR == pr && !d.mainsFailure(c) && free(c.Task, c.Head, c.TaskHeld, c.FixMain) {
			return d.ciFailingStart(c), true
		}
	}
	for _, c := range f.Conflicts {
		if c.PR == pr && free(c.Task, c.Head, c.TaskHeld, c.FixMain) {
			return conflictStart(c, f.Repo), true
		}
	}
	for _, c := range f.ChecksMissing {
		if c.PR == pr && free(c.Task, c.Head, c.TaskHeld, c.FixMain) {
			return checksStart(c, f.Repo), true
		}
	}
	return StartRequest{}, false
}

// watchdogHolds adds the watchdog's lines (RepoFacts.WatchdogHolds) to
// held, each once.
func (d *decider) watchdogHolds() {
	seen := map[string]bool{}
	for _, w := range d.f.WatchdogHolds {
		w = strings.TrimSpace(w)
		if w == "" || seen[w] {
			continue
		}
		seen[w] = true
		d.out.Held = append(d.out.Held, Hold{Why: w, Reason: HeldWatchdog})
	}
}

// usageWake is the earliest of the budgets' FreesAt, QuietUntil,
// PlanHeldUntil and PlanSlow that is still ahead; zero when none is.
func (d *decider) usageWake() time.Time {
	var at time.Time
	pick := func(t time.Time) {
		if t.After(d.f.Now) && (at.IsZero() || t.Before(at)) {
			at = t
		}
	}
	pick(d.f.Usage.QuietUntil)
	pick(d.f.Usage.PlanHeldUntil)
	pick(d.f.Usage.PlanSlow.Big)
	pick(d.f.Usage.PlanSlow.New)
	for _, b := range d.f.Usage.Budgets {
		pick(b.FreesAt)
	}
	return at
}

// usageCovers reports whether budget b limits work of s's tier. A tier it
// can't read covers every tier (fail closed).
func usageCovers(b BudgetState, s StartRequest) bool {
	switch Tier(b.Tier) {
	case "", TierLight, TierStandard, TierStrong:
		return b.Tier == "" || Tier(b.Tier) == s.Tier
	}
	return true
}

// usageFits reports whether s's reservation fits every budget that covers
// it; if not, it records the hold (HoldUsageBudget or HoldUsagePace) and
// returns false. It never changes the start's tier. Anything it can't
// read counts as not fitting.
func (d *decider) usageFits(s StartRequest) bool {
	u := d.f.Usage
	est := u.Estimate[s.Rule]
	if est < 0 {
		est = math.MaxInt64 / 4
	}
	for i, b := range u.Budgets {
		if !usageCovers(b, s) {
			continue
		}
		room := b.Amount - b.Counted - d.usageAdded[i]
		if s.Rule == RuleNewWork {
			room -= b.Reserve
		}
		if est > room {
			d.holdCode(HoldUsageBudget, d.about(s, Hold{Why: fmt.Sprintf("No %s is started for %s: it wouldn't fit the %s usage budget. Starts resume as the budget frees up.", s.Role, d.f.Repo, b.Name), Resets: b.FreesAt}))
			return false
		}
		if s.Rule == RuleNewWork && b.PaceRoom >= 0 && est > b.PaceRoom {
			d.holdCode(HoldUsagePace, d.about(s, Hold{Why: fmt.Sprintf("No new builder is started for %s: the %s usage budget is spread over its window and this task is above what is free now.", d.f.Repo, b.Name), Resets: b.FreesAt}))
			return false
		}
	}
	return true
}

// usageReserve adds s's reservation to every budget that covers it, for
// the next start of this decision.
func (d *decider) usageReserve(s StartRequest) {
	est := d.f.Usage.Estimate[s.Rule]
	for i, b := range d.f.Usage.Budgets {
		if usageCovers(b, s) {
			d.usageAdded[i] += est
		}
	}
}

// maxNamed is how many launchers a hold names before "and N more".
const maxNamed = 5

// ownNextSteps are the launcher reasons (Facts.Down's "<launcher> is
// <why>") that end with their own next step: a hold whose launchers all
// give one says no generic "Resume or fix one on the Agents page." after
// them, which would repeat it (#2016).
var ownNextSteps = []string{SameAccountWhy, SameAccountNoRunsAsWhy, NoKeyWhy}

// saysNextStep says whether a Facts.Down line ends with its own next step
// (ownNextSteps).
func saysNextStep(line string) bool {
	return slices.ContainsFunc(ownNextSteps, func(w string) bool { return strings.HasSuffix(line, w) })
}

// genericNextStep is " Resume or fix one on the Agents page.", said after
// the launcher reasons names (Facts.Down lines) unless each already ends
// with its own next step (saysNextStep, #2016); "" then.
func genericNextStep(names []string) string {
	if slices.ContainsFunc(names, func(n string) bool { return !saysNextStep(n) }) {
		return " Resume or fix one on the Agents page."
	}
	return ""
}

// joinNamed joins launcher states ("Reviewer is paused") with "; ", at most
// maxNamed of them, then "and N more".
func joinNamed(names []string) string {
	if len(names) <= maxNamed {
		return strings.Join(names, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(names[:maxNamed], "; "), len(names)-maxNamed)
}

// holdReason adds a reason that isn't a start held back but that Stuck now
// gives its own fix (Hold.Reason), about pull request pr and its task.
func (d *decider) holdReason(reason HoldCode, pr int, task, why string) {
	if d.quiet {
		return
	}
	d.out.Held = append(d.out.Held, Hold{Why: why, Reason: reason, PR: pr, Task: task})
}

// holdCode adds a start held back, with its code.
func (d *decider) holdCode(code HoldCode, h Hold) {
	if d.quiet {
		return
	}
	h.Code = code
	d.out.Held = append(d.out.Held, h)
}

// budget fills in a HoldBudget hold's numbers: used starts in the window
// (StartsToday plus this run's starts, made now) against Budget, and when
// the next start is allowed again: when the oldest counted starts leave
// BudgetWindow until fewer than Budget are left.
func (d *decider) budget(h Hold, used int, made []StartRequest) Hold {
	h.Used, h.Limit = used, d.f.Budget
	if d.f.Budget <= 0 || len(d.f.Counted) != d.f.StartsToday {
		return h // not known
	}
	times := slices.Clone(d.f.Counted)
	for range made {
		times = append(times, d.f.Now)
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	if i := len(times) - d.f.Budget; i >= 0 && i < len(times) {
		h.Resets = times[i].Add(BudgetWindow)
	}
	return h
}

// about says which start h is about.
func (d *decider) about(s StartRequest, h Hold) Hold {
	h.Role, h.PR, h.Task = s.Role, s.PR, s.Task
	return h
}

// reviewTier is strong for a sensitive pull request, else standard.
func reviewTier(w PRHead) Tier {
	if w.Strong {
		return TierStrong
	}
	return TierStandard
}

// calledIn reports whether s's run called Mergepace.
func calledIn(s Start) bool { return StartCalledIn(s) }

// StartCalledIn reports whether s's run called Mergepace: until then the
// start is only starting.
func StartCalledIn(s Start) bool {
	return s.CalledIn || !s.LastSeen.IsZero()
}

// pending reports whether s was made less than CallInWindow ago and hasn't
// called in yet (nor ended: a run that sent its final report called).
func (d *decider) pending(s Start) bool {
	return !calledIn(s) && !s.Ended && d.f.Now.Sub(s.At) < CallInWindow
}

// running reports whether a start still counts as running (StartRunning),
// with its live claim (Claiming) keeping a builder's full CallInWindow.
func (d *decider) running(s Start) bool { return startRunning(s, d.claiming(s), d.f.Now) }

// IdleGrace is how long a builder run Mergepace started that called in but
// holds no claim still counts as running after its last call (#2586): a
// builder works under a claim, so one with none that has stopped calling
// has given its claim back and ended, or never took a task. Without it,
// such a run counted for CallInWindow (10 minutes) after it stopped, and
// the agents working read over the target. A builder between tasks asks
// for its next one at once, which keeps it counted.
const IdleGrace = 5 * time.Minute

// StartRunning reports whether start s, whose run holds no live claim,
// still counts as running at now: not once its run sent its final report
// (Ended); else a builder that called in counts until IdleGrace after its
// last call, and any other start until CallInWindow after its last call,
// or after its start if it never called. The dispatcher and the "agents
// working" count (route.Status) both use it, so they agree on what runs;
// a run holding a claim is counted by its claim.
func StartRunning(s Start, now time.Time) bool { return startRunning(s, false, now) }

// lastCall is when s was last heard from: its last call, or its start.
func lastCall(s Start) time.Time {
	if s.LastSeen.After(s.At) {
		return s.LastSeen
	}
	return s.At
}

// idle reports whether s called in and then stayed quiet for IdleGrace.
func idle(s Start, now time.Time) bool {
	return StartCalledIn(s) && now.Sub(lastCall(s)) >= IdleGrace
}

// startRunning is StartRunning, with claiming true when s's run holds a
// live claim: such a builder keeps CallInWindow, as before (#880).
func startRunning(s Start, claiming bool, now time.Time) bool {
	if s.Ended {
		return false
	}
	last := lastCall(s)
	window := CallInWindow
	if s.Role == RoleBuilder && StartCalledIn(s) && !claiming {
		window = IdleGrace
	}
	return now.Sub(last) < window
}

// startedFor reports whether a start for this role and rule was already made
// for the pull request at head, or for the review. Empty head or reviewID
// match any.
func (d *decider) startedFor(role Role, rule Rule, pr int, head, reviewID string) bool {
	for _, s := range d.f.Starts {
		if s.Role != role || s.Rule != rule || s.PR != pr {
			continue
		}
		if head != "" && s.Head != head {
			continue
		}
		if reviewID != "" && s.ReviewID != reviewID {
			continue
		}
		return true
	}
	return false
}

// codeHostHeldFrom is when the first launcher of tier need or stronger
// that waits for the code host's reset may start again (held: one does).
func codeHostHeldFrom(byTier map[Tier]time.Time, need Tier) (until time.Time, held bool) {
	for _, t := range tiers[ParseTier(string(need)).rank():] {
		if u, ok := byTier[t]; ok && (!held || u.Before(until)) {
			until, held = u, true
		}
	}
	return until, held
}
