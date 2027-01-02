package dispatch

// The runner turns Decide's answer into starts, safely: one run per
// repository at a time (a lock in the database), each start recorded
// before its request is sent, a timeout never retried, and a launcher that
// answered 429 left alone until it may start again. Design:
// docs/design/launch/README.md ("When Mergepace starts an agent", "No
// duplicates", "Budget and limits").

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
)

// pool is a run's launchers with what decides which one starts next.
type pool struct {
	slots []*slot
}

type slot struct {
	l    launcher.Launcher
	kind launcher.Kind
	// last is the launcher's latest start (zero: none in the window).
	last time.Time
	// hour counts its starts in the last hour that were sent or are pending.
	hour int
	// limitedUntil is when a 429 or failed answer stops holding it back.
	limitedUntil time.Time
	// codeHostUntil is when the code host's limit, reported by a run it
	// started, stops holding it back.
	codeHostUntil time.Time
	// workersHeld is true for a waiting-worker launcher whose workers are
	// all held for the code host's limits until codeHostUntil
	// (pool.workersHeld): it counts as held that way, not as having no
	// worker waiting.
	workersHeld bool
	// failedAt is its latest failed answer and lastSent its latest sent
	// start, so a start sent after a failed one lifts the failed hold.
	failedAt, lastSent time.Time
	// failures is how many failed answers in a row it has had since its
	// last sent start (failStreak): its next wait is FailWait(failures).
	failures int
	// unknownKind is true when no kind is registered under l.Kind.
	unknownKind bool
	// cantApprove is why the launcher's reviewer runs' approvals can't count
	// (Runner.ReviewersCantApprove): it starts no reviewer. "" when they can.
	cantApprove CantApprove
	// gone is why the person who added the launcher keeps it from starting
	// anything (Runner.AddersGone); "" when nothing does.
	gone string
	// credits is the hold of the account it uses (the login its runs sign
	// in as and the provider its kind runs), while it holds this launcher
	// (Runner.creditHolds); nil when none does. With two holds on it, the
	// first (interrupted.CompareKeys) and no try.
	// creditsTry is true while it may make the hold's one try, a builder
	// start; creditsTried once a start through it was picked as that try.
	credits                  *interrupted.AccountHold
	creditsTry, creditsTried bool
	// busy is the runs that still work through this waiting-worker
	// launcher (BusyRuns): while none of its workers waits, it is busy,
	// not missing (#1901).
	busy []BusyRun
}

// BusyRun is a run a worker took and that still works: read from the
// saved starts, so it is the same on every server copy and after a
// restart (#1901).
type BusyRun struct {
	// Holder is the worker key's ID (the nonce) the start went to.
	Holder     string
	LauncherID string
	// Task is the task's reference and PR its pull request; both may be
	// empty.
	Task string
	PR   int
}

// BusyRuns is the starts among starts that a worker confirmed and whose
// run still works at now (StartRunning: the one rule the dispatcher and
// the agent count use), oldest first as given.
func BusyRuns(starts []launcher.Start, now time.Time) []BusyRun {
	var out []BusyRun
	for _, st := range starts {
		if st.Offer != launcher.OfferSent || st.Holder == "" || st.Result != launcher.ResultSent {
			continue
		}
		d := Start{Role: Role(st.Role), At: st.At, CalledIn: !st.CalledIn.IsZero(), LastSeen: st.CalledIn, Ended: !st.Ended.IsZero()}
		if !StartRunning(d, now) {
			continue
		}
		out = append(out, BusyRun{Holder: st.Holder, LauncherID: st.LauncherID, Task: st.Task, PR: st.PR})
	}
	return out
}

// Ref is what the run works on, as a person reads it: "#55", or "a
// task" when the start names none.
func (b BusyRun) Ref() string {
	switch {
	case b.Task != "":
		return b.Task
	case b.PR > 0:
		return "#" + strconv.Itoa(b.PR)
	}
	return "a task"
}

// BusyLine is "Codex on build-1 works on #55" for runs of one computer
// named name ("a computer" when unknown): one line, however many runs.
func BusyLine(name string, runs []BusyRun) string {
	if name == "" {
		name = "A computer"
	}
	refs := make([]string, 0, len(runs))
	for _, r := range runs {
		refs = append(refs, r.Ref())
	}
	return name + " works on " + strings.Join(refs, " and ")
}

// busyWhy is the hold's sentence when every launcher that could take the
// work is busy with runs (names: each computer's name by worker key).
func busyWhy(runs []BusyRun, names map[string]string) string {
	by := map[string][]BusyRun{}
	var order []string
	for _, r := range runs {
		if _, ok := by[r.Holder]; !ok {
			order = append(order, r.Holder)
		}
		by[r.Holder] = append(by[r.Holder], r)
	}
	lines := make([]string, 0, len(order))
	for _, h := range order {
		lines = append(lines, BusyLine(names[h], by[h]))
	}
	return "Its computer is busy: " + joinNamed(lines) + ". New work starts when it is done."
}

// allBusy reports whether every launcher that is down for builders or
// reviewers is down only because its workers are busy, and returns their
// runs. False when none is busy or any other is down for another reason.
func (p *pool) allBusy(now time.Time) ([]BusyRun, bool) {
	var runs []BusyRun
	for _, s := range p.slots {
		for _, lr := range s.l.Serves() {
			if (lr != launcher.RoleBuilder && lr != launcher.RoleReviewer) || !startsByDispatcher(s.l, lr) || s.ok(lr, now) {
				continue
			}
			if s.why(lr, now) != whyBusy {
				return nil, false
			}
			runs = append(runs, s.busy...)
		}
	}
	return runs, len(runs) > 0
}

// whyBusy is slot.why's state for a launcher whose workers all work.
const whyBusy = "busy with a run"

// addersGone marks the launchers in gone with their reason
// (Runner.AddersGone).
func (p *pool) addersGone(gone map[string]string) {
	for _, s := range p.slots {
		if why := gone[s.l.ID]; why != "" {
			s.gone = why
		}
	}
}

// withoutGone is launchers less those gone names (Runner.AddersGone).
func withoutGone(launchers []launcher.Launcher, gone map[string]string) []launcher.Launcher {
	if len(gone) == 0 {
		return launchers
	}
	out := make([]launcher.Launcher, 0, len(launchers))
	for _, l := range launchers {
		if gone[l.ID] == "" {
			out = append(out, l)
		}
	}
	return out
}

// reviewersCantApprove marks the launchers in ids with their reason
// (Runner.ReviewersCantApprove).
func (p *pool) reviewersCantApprove(ids map[string]CantApprove) {
	for _, s := range p.slots {
		if why := ids[s.l.ID]; why != "" {
			s.cantApprove = why
		}
	}
}

func (r *Runner) newPool(repo string, launchers []launcher.Launcher, starts []launcher.Start, now time.Time) *pool {
	p := &pool{}
	byID := make(map[string]*slot, len(launchers))
	for _, l := range launchers {
		s := &slot{l: l}
		if k, ok := r.Kinds.KindFor(l.Kind); ok {
			s.kind = k
		} else {
			s.unknownKind = true
			r.log().Warn("dispatch: a connection's kind isn't known to this server, so it is skipped", "repo", repo, "launcher", l.ID, "kind", l.Kind)
		}
		p.slots = append(p.slots, s)
		byID[l.ID] = s
	}
	for _, b := range BusyRuns(starts, now) {
		if s := byID[b.LauncherID]; s != nil && WaitsForWork(s.kind) {
			s.busy = append(s.busy, b)
		}
	}
	hourAgo := now.Add(-time.Hour)
	fails := map[*slot][]time.Time{}
	sentAny := map[*slot]time.Time{}
	for _, st := range starts {
		s := byID[st.LauncherID]
		if s == nil {
			continue
		}
		if st.At.After(s.last) {
			s.last = st.At
		}
		// A failed start counts for its streak whatever its age (the
		// starts are the last BudgetWindow's), and a sent one ends it.
		switch st.Result {
		case launcher.ResultSent:
			if st.At.After(sentAny[s]) {
				sentAny[s] = st.At
			}
		case launcher.ResultFailed:
			// Not a waiting-worker launcher's, nor a recovery start's:
			// see start.
			if !WaitsForWork(s.kind) && st.Role != launcher.RoleRecovery {
				fails[s] = append(fails[s], st.At)
			}
		}
		if !st.At.After(hourAgo) {
			continue
		}
		switch st.Result {
		case launcher.ResultSent, launcher.ResultPending:
			s.hour++
			if st.Result == launcher.ResultSent && st.At.After(s.lastSent) {
				s.lastSent = st.At
			}
		case launcher.ResultLimited:
			if until := r.limitedUntil(st.Repo, st); until.After(s.limitedUntil) {
				s.limitedUntil = until
			}
		}
	}
	// A failed answer holds the launcher back for FailWait of its streak,
	// and only until a later start of it was sent: that start worked, so
	// the cause is gone.
	for _, s := range p.slots {
		var after []time.Time
		for _, t := range fails[s] {
			if t.After(sentAny[s]) {
				after = append(after, t)
			}
		}
		s.failures, s.failedAt = failStreak(after)
		if s.failures == 0 {
			continue
		}
		if until := s.failedAt.Add(FailWait(s.failures)); until.After(s.limitedUntil) {
			s.limitedUntil = until
		}
	}
	return p
}

// accountLimits is, for each start among starts that called in as an
// account held says is held, until when (start ID → until), in the shape
// codeHostLimits takes.
func accountLimits(starts []launcher.Start, held func(login string) (time.Time, bool)) map[string]time.Time {
	type answer struct {
		until time.Time
		held  bool
	}
	asked := map[string]answer{} // one question per account
	var out map[string]time.Time
	for _, st := range starts {
		login := strings.ToLower(st.MCPLogin)
		if login == "" {
			continue // called in through the API, or not yet: no account
		}
		a, ok := asked[login]
		if !ok {
			a.until, a.held = held(login)
			asked[login] = a
		}
		if !a.held {
			continue
		}
		if out == nil {
			out = map[string]time.Time{}
		}
		out[st.ID] = a.until
	}
	return out
}

// creditsTrySlot is the first of p's launchers h covers (accounts and
// providers: launcher ID to login and to the provider its kind runs) that
// could make h's try now: a builder start, were it not for the hold. One
// another hold holds too can't. Nil when none.
func (p *pool) creditsTrySlot(h interrupted.AccountHold, accounts, providers map[string]string, now time.Time) *slot {
	for _, s := range p.slots {
		if !h.Covers(s.l.ID, accounts[s.l.ID], providers[s.l.ID]) || s.l.Kind == launcher.KindWorker ||
			(s.credits != nil && s.credits.Key() != h.Key()) {
			continue
		}
		held, try := s.credits, s.creditsTry
		s.credits, s.creditsTry = nil, false
		ok := s.ok(launcher.RoleBuilder, now)
		s.credits, s.creditsTry = held, try
		if ok {
			return s
		}
	}
	return nil
}

// creditsHold holds back each of p's launchers h covers
// (interrupted.AccountHold.Covers) while h holds it
// (interrupted.AccountHold.HoldsLauncher): a waiting-worker launcher apart,
// as for the code host's limit. With try, the first of them that could
// start a builder may make one start: the hold's try. A launcher another
// hold holds already stays with that one, and makes no try.
func (p *pool) creditsHold(h interrupted.AccountHold, accounts, providers map[string]string, try bool, now time.Time) {
	var first *slot
	if try {
		first = p.creditsTrySlot(h, accounts, providers, now)
	}
	for _, s := range p.slots {
		if !h.Covers(s.l.ID, accounts[s.l.ID], providers[s.l.ID]) || s.l.Kind == launcher.KindWorker || !h.HoldsLauncher(s.l.ID, now) {
			continue
		}
		if s.credits != nil && s.credits.Key() != h.Key() {
			s.creditsTry = false
			continue
		}
		hold := h
		s.credits = &hold
		s.creditsTry = s == first
	}
}

// creditsWake is when the next of p's launchers held for account's credits
// may start: its hold's next try for repo (interrupted.AccountHold.TryAt),
// or once freed its place among the launchers that follow. Zero when none
// waits.
func (p *pool) creditsWake(account interrupted.AccountKey, repo string, now time.Time) time.Time {
	var at time.Time
	for _, s := range p.slots {
		if s.credits == nil || s.credits.Key() != account {
			continue
		}
		next := s.credits.TryAt(repo)
		if s.credits.Freed() {
			next = s.credits.FreedAt.Add(interrupted.FollowOffset(s.l.ID))
		}
		if next.After(now) && (at.IsZero() || next.Before(at)) {
			at = next
		}
	}
	return at
}

// providers is, per launcher ID of p, the one AI provider its kind runs
// (launcher.ProviderOf); a launcher whose kind runs none Mergepace can tell
// isn't in it.
func (p *pool) providers() map[string]string {
	out := map[string]string{}
	for _, s := range p.slots {
		if s.kind != nil {
			if name := launcher.ProviderOf(s.kind); name != "" {
				out[s.l.ID] = name
			}
		}
	}
	return out
}

// creditsWhy is the hold's "… is" words for a launcher held for its
// account's credits.
func (s *slot) creditsWhy(now time.Time) string {
	h := s.credits
	if h.Freed() {
		return "starting again by " + h.FreedAt.Add(interrupted.FollowOffset(s.l.ID)).UTC().Format("15:04") + " UTC: its account's credits are back, and its connections start again a few minutes apart"
	}
	next := h.NextTry()
	if next.Before(now) {
		next = now
	}
	return "waiting for its account's credits: Mergepace tries one start at about " + next.UTC().Format("15:04") + " UTC, and the connections start again once that run calls in"
}

// codeHostLimits holds back the launcher of each start in limits (start
// ID → until when) until then. Only starts among starts are known. A
// waiting-worker launcher (launcher.KindWorker) isn't held: it serves every
// waiting worker of its repository, role and tier, so only the worker key
// whose run hit the limit waits, and the launcher skips it (internal/web,
// workHub.pickLocked).
func (p *pool) codeHostLimits(starts []launcher.Start, limits map[string]time.Time) {
	if len(limits) == 0 {
		return
	}
	for _, st := range starts {
		until, ok := limits[st.ID]
		if !ok {
			continue
		}
		for _, s := range p.slots {
			if s.l.ID == st.LauncherID && s.l.Kind != launcher.KindWorker && until.After(s.codeHostUntil) {
				s.codeHostUntil = until
			}
		}
	}
}

// workersHeld holds back a waiting-worker launcher (launcher.HostHeld)
// with no worker available for any role it serves, because each is held
// for the code host's limits: until the first of them gets work again, as
// codeHostLimits holds a launcher whose run hit the limit, so the hold
// names the limit and its reset rather than that no worker waits.
func (p *pool) workersHeld(now time.Time) {
	for _, s := range p.slots {
		a, ok := s.kind.(launcher.Availability)
		hh, ok2 := s.kind.(launcher.HostHeld)
		if !ok || !ok2 {
			continue
		}
		tier := launcher.TierOf(s.l)
		var first time.Time
		for _, r := range s.l.Serves() {
			if a.Available(s.l.Repo, r, tier) {
				first = time.Time{}
				break
			}
			until, held := hh.HeldUntil(s.l.Repo, r, tier)
			if !held || !now.Before(until) {
				first = time.Time{}
				break
			}
			if first.IsZero() || until.Before(first) {
				first = until
			}
		}
		if !first.IsZero() && first.After(s.codeHostUntil) {
			s.codeHostUntil, s.workersHeld = first, true
		}
	}
}

// codeHostHeld is, per role, when the first launcher held back only by the
// code host's limit may start again (StartFacts.CodeHostHeld).
func (p *pool) codeHostHeld(now time.Time) map[Role]time.Time {
	out := map[Role]time.Time{}
	for _, s := range p.slots {
		if !now.Before(s.codeHostUntil) {
			continue
		}
		for _, r := range s.l.Serves() {
			if !s.okBesides(r, now, true) || s.nearHourlyLimit() {
				continue
			}
			if t, ok := out[Role(r)]; !ok || s.codeHostUntil.Before(t) {
				out[Role(r)] = s.codeHostUntil
			}
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// codeHostHeldTiers is codeHostHeld per role and tier
// (StartFacts.CodeHostHeldTiers).
func (p *pool) codeHostHeldTiers(now time.Time) map[Role]map[Tier]time.Time {
	var out map[Role]map[Tier]time.Time
	for _, s := range p.slots {
		if !now.Before(s.codeHostUntil) {
			continue
		}
		t := ParseTier(s.l.Tier)
		for _, r := range s.l.Serves() {
			if !s.okBesides(r, now, true) || s.nearHourlyLimit() {
				continue
			}
			if out == nil {
				out = map[Role]map[Tier]time.Time{}
			}
			if out[Role(r)] == nil {
				out[Role(r)] = map[Tier]time.Time{}
			}
			if u, ok := out[Role(r)][t]; !ok || s.codeHostUntil.Before(u) {
				out[Role(r)][t] = s.codeHostUntil
			}
		}
	}
	return out
}

// ok reports whether the launcher can start an agent of role now: it
// serves role, its adder isn't gone (Runner.AddersGone), is not paused, not broken, of a known kind, not limited or
// failing (a 429 or failed answer in the last LimitWindow) and not near its
// hourly limit. A launcher with several roles (launcher.Launcher.Roles)
// is used for each of them; its limits are the launcher's, shared by all.
func (s *slot) ok(role launcher.Role, now time.Time) bool {
	return s.okBesidesLimit(role, now) && !s.nearHourlyLimit()
}

// nearHourlyLimit reports whether the launcher is near its hourly limit.
func (s *slot) nearHourlyLimit() bool {
	limit := s.kind.HourlyLimit()
	return limit > 0 && s.hour >= limit-NearLimit
}

// okBesidesLimit is ok without the hourly limit.
func (s *slot) okBesidesLimit(role launcher.Role, now time.Time) bool {
	return s.okBesides(role, now, false)
}

// okBesides is okBesidesLimit, also without the code host's limit when
// ignoreCodeHost is true.
func (s *slot) okBesides(role launcher.Role, now time.Time, ignoreCodeHost bool) bool {
	if !ignoreCodeHost && now.Before(s.codeHostUntil) {
		return false
	}
	if s.gone != "" || s.l.Paused || s.l.Broken != "" || s.unknownKind {
		return false
	}
	if s.credits != nil && !(s.creditsTry && role == launcher.RoleBuilder) {
		return false
	}
	if !startsByDispatcher(s.l, role) {
		return false
	}
	if role == launcher.RoleReviewer && s.cantApprove != "" {
		return false
	}
	if now.Before(s.limitedUntil) {
		return false
	}
	// A worker launcher is usable only while a worker serving it waits;
	// without the code host's limit, one whose workers are all held for it
	// counts (workersHeld).
	if a, ok := s.kind.(launcher.Availability); ok && !(ignoreCodeHost && s.workersHeld) && !a.Available(s.l.Repo, role, launcher.TierOf(s.l)) {
		return false
	}
	return true
}

// nearLimit counts, per role, the launchers that could start an agent of
// that role but for their hourly limit. A launcher with several roles
// counts once for each.
func (p *pool) nearLimit(now time.Time) map[Role]int {
	out := map[Role]int{}
	for _, s := range p.slots {
		for _, r := range s.l.Serves() {
			if s.okBesidesLimit(r, now) && s.nearHourlyLimit() {
				out[Role(r)]++
			}
		}
	}
	return out
}

// down says, per role, which launchers serving it can't start an agent
// now, each in Mergepace's own words ("Reviewer (strong) is paused"): the
// state, never a launcher's own error text, which can hold outside text.
func (p *pool) down(now time.Time) map[Role][]string {
	out := map[Role][]string{}
	for _, s := range p.slots {
		for _, lr := range s.l.Serves() {
			if !startsByDispatcher(s.l, lr) || s.ok(lr, now) {
				continue
			}
			out[Role(lr)] = append(out[Role(lr)], s.name(lr)+" is "+s.why(lr, now))
		}
	}
	return out
}

// downOnce is down for the repository's hold: each launcher once, however
// many roles it serves. A launcher down for the same reason in both roles
// reads "Launcher (builders and reviewers) is paused"; one down for a
// different reason in each role is named for each.
func (p *pool) downOnce(now time.Time) []string {
	var out []string
	for _, s := range p.slots {
		var roles []launcher.Role
		for _, lr := range s.l.Serves() {
			if (lr == launcher.RoleBuilder || lr == launcher.RoleReviewer) && !s.ok(lr, now) {
				roles = append(roles, lr)
			}
		}
		if len(roles) == 2 && s.why(roles[0], now) == s.why(roles[1], now) {
			n := "Connection"
			if t := ParseTier(s.l.Tier); t != TierStandard {
				n += " (" + string(t) + ")"
			}
			out = append(out, n+" (builders and reviewers) is "+s.why(roles[0], now))
			continue
		}
		for _, lr := range roles {
			out = append(out, s.name(lr)+" is "+s.why(lr, now))
		}
	}
	return out
}

// noReviewerHold is the hold that says no reviewer can be started, read
// from the launchers' own state rather than from a start the run tried
// (#3145): while pull requests wait for a reviewer agent (waiting) and
// every launcher serving reviewers is paused, broken, of an unknown kind,
// failing, limited or held because its approvals can't count (or none
// serves reviewers), a run may try no reviewer start at all (each head
// already had one), and Stuck and repo_status would then not say why
// nothing comes. It is the same sentence as Decide's own hold when it tries
// one, and isn't added when Decide already said why no reviewer starts
// (decided). Launchers only near their hourly limit or waiting for the code
// host's limit are left to Decide: they start again on their own.
func (p *pool) noReviewerHold(repo string, waiting bool, decided []Hold, now time.Time) (Hold, bool) {
	if !waiting || p.usable(now)[RoleReviewer] > 0 {
		return Hold{}, false
	}
	for _, h := range decided {
		if h.Role == RoleReviewer && (h.Code == HoldNoLauncher || h.Code == HoldHourlyLimit || h.Code == HoldCodeHostLimit) {
			return Hold{}, false
		}
	}
	if p.nearLimit(now)[RoleReviewer] > 0 {
		return Hold{}, false
	}
	if _, ok := p.codeHostHeld(now)[RoleReviewer]; ok {
		return Hold{}, false
	}
	why := fmt.Sprintf("No %s can be started for %s: no %s connection is working. Check its connection under Connections on the Agents page.", RoleReviewer, repo, RoleReviewer)
	if down := p.down(now)[RoleReviewer]; len(down) > 0 {
		why = fmt.Sprintf("No %s can be started for %s: %s.", RoleReviewer, repo, joinNamed(down)) + genericNextStep(down)
	}
	return Hold{Why: why, Code: HoldNoLauncher, Role: RoleReviewer}, true
}

// CantApprove is why a launcher's reviewer runs' approvals can't count
// (Runner.ReviewersCantApprove).
type CantApprove string

// Why is the hold's "Reviewer is …" line for c, ending with its next step.
func (c CantApprove) Why() string {
	if c == CantApproveNoKey {
		return NoKeyWhy
	}
	return SameAccountWhy
}

// NoKeyWhy is why a launcher starts no reviewer while its last two runs got
// no approval key, in the hold's "Reviewer is …" line.
const NoKeyWhy = "getting no approval key for its runs, so its approvals don't count here: check that the connection's task is the one setup line and that its runs_as is the account its runs sign in as, then pause and resume the connection (or change its tier) to start it again, or wait: Mergepace tries one more start by itself 30 minutes after the last reviewer start"

// SameAccountWhy is why a launcher starts no reviewer while its reviewer
// runs sign in as the builders' account (Runner.ReviewersCantApprove), in
// the hold's "Reviewer is …" line.
const SameAccountWhy = "signing in as the same account as your builders, so its approvals don't count here: pick another account for it on the Agents page (Connections › Change); once it signs in as another account, pause and resume the connection (or change its tier) to start it again, or wait: Mergepace tries one more start by itself 30 minutes after the last reviewer start"

// SameAccountNoRunsAsWhy is SameAccountWhy for a launcher with no "runs as"
// account: Setup's one-click fix comes first, the reviewer key after it (#2977).
const SameAccountNoRunsAsWhy = "signing in as the same account as your builders, so its approvals don't count here: on Setup, press \"Use my account for the reviewer connections\", or pick another account for it on the Agents page (Connections › Change); once it signs in as another account, pause and resume the connection (or change its tier) to start it again, or wait: Mergepace tries one more start by itself 30 minutes after the last reviewer start"

// name is the launcher's name on the Agents page: its role, and its tier
// when that isn't standard.
func (s *slot) name(role launcher.Role) string {
	n := strings.ToUpper(string(role[:1])) + string(role[1:])
	if t := ParseTier(s.l.Tier); t != TierStandard {
		n += " (" + string(t) + ")"
	}
	return n
}

// why is the plain-words state that keeps the launcher from starting an
// agent of role now.
func (s *slot) why(role launcher.Role, now time.Time) string {
	switch {
	case s.gone != "":
		// First: resuming or fixing the launcher doesn't help.
		return s.gone
	case s.l.Paused:
		return "paused"
	case s.l.Broken != "":
		return "broken"
	case s.unknownKind:
		return "of a kind this server doesn't know"
	case s.credits != nil && !(s.creditsTry && role == launcher.RoleBuilder):
		return s.creditsWhy(now)
	case role == launcher.RoleReviewer && s.cantApprove != "":
		if s.cantApprove == CantApproveSameAccount && strings.TrimSpace(s.l.RunsAs) == "" {
			return SameAccountNoRunsAsWhy
		}
		return s.cantApprove.Why()
	case now.Before(s.codeHostUntil):
		return "waiting for the code host's API limit to reset"
	case s.failures > 0 && now.Before(s.failedAt.Add(FailWait(s.failures))):
		return "failing since " + s.failedAt.UTC().Format("15:04") + " UTC"
	case now.Before(s.limitedUntil):
		return "limited"
	case s.nearHourlyLimit():
		return "near its hourly limit"
	}
	if len(s.busy) > 0 {
		return whyBusy
	}
	return "waiting for a worker to connect"
}

// startsByDispatcher says whether the dispatcher starts agents of role
// through l: l serves role, and a triage start goes only to a launcher or
// worker key whose roles are triage alone (launcher.Launcher.TriageOnly),
// since it reads outside text (launch design, "Triage"). A launcher that
// also serves triage among other roles is never used for it, and isn't
// listed as down for it either.
func startsByDispatcher(l launcher.Launcher, role launcher.Role) bool {
	if !l.ServesRole(role) {
		return false
	}
	switch role {
	case launcher.RoleBuilder, launcher.RoleReviewer, launcher.RolePlanner, launcher.RoleImprover, launcher.RoleQA, launcher.RoleSecurity:
		return true
	case launcher.RoleTriage:
		return l.TriageOnly()
	}
	return false
}

// usable counts the launchers that can start an agent now, per role. A
// launcher with several roles counts once for each.
func (p *pool) usable(now time.Time) map[Role]int {
	out := map[Role]int{}
	for _, s := range p.slots {
		for _, r := range s.l.Serves() {
			if s.ok(r, now) {
				out[Role(r)]++
			}
		}
	}
	return out
}

// usableTiers counts the usable launchers per role and tier.
func (p *pool) usableTiers(now time.Time) map[Role]map[Tier]int {
	out := map[Role]map[Tier]int{}
	for _, s := range p.slots {
		for _, lr := range s.l.Serves() {
			if !s.ok(lr, now) {
				continue
			}
			r := Role(lr)
			if out[r] == nil {
				out[r] = map[Tier]int{}
			}
			out[r][ParseTier(s.l.Tier)]++
		}
	}
	return out
}

// usableRefs are the usable launchers of role (as usableTiers counts
// them), by ID and tier, in the pool's order: the decider picks one by its ID
// (StartRequest.Launcher, #2879).
func (p *pool) usableRefs(role launcher.Role, now time.Time) []LauncherRef {
	var out []LauncherRef
	for _, s := range p.slots {
		if s.ok(role, now) {
			out = append(out, LauncherRef{ID: s.l.ID, Tier: ParseTier(s.l.Tier)})
		}
	}
	return out
}

// pickFor is the launcher req starts through: the one it names
// (StartRequest.Launcher) while it is still usable for its role, else, for
// a request that names none or only prefers it (StartRequest.Preferred),
// pick's for the work's tier.
func (p *pool) pickFor(req StartRequest, now time.Time) (*slot, bool) {
	role := launcher.Role(req.Role)
	if req.Role == RoleRecovery {
		return p.pickRecovery(req.Launcher, now)
	}
	if req.Launcher == "" {
		return p.pick(role, req.LauncherTier, now)
	}
	for _, s := range p.slots {
		if s.l.ID == req.Launcher && s.ok(role, now) {
			s.take(now)
			return s, true
		}
	}
	if req.Preferred != "" {
		return p.pick(role, req.Tier, now)
	}
	return nil, false
}

// pick returns a usable launcher of role and of tier, or else of the
// nearest stronger tier (never a weaker one), whose last start is oldest
// (the oldest launcher first on a tie), and counts the start it is about
// to make. An empty tier is standard.
func (p *pool) pick(role launcher.Role, tier Tier, now time.Time) (*slot, bool) {
	for t := ParseTier(string(tier)); ; {
		if s, ok := p.pickExact(role, t, now); ok {
			return s, true
		}
		next, ok := stronger(t)
		if !ok {
			return nil, false
		}
		t = next
	}
}

func (p *pool) pickExact(role launcher.Role, tier Tier, now time.Time) (*slot, bool) {
	var best *slot
	for _, s := range p.slots {
		if !s.ok(role, now) || ParseTier(s.l.Tier) != tier {
			continue
		}
		if best == nil || s.last.Before(best.last) {
			best = s
		}
	}
	if best == nil {
		return nil, false
	}
	best.take(now)
	return best, true
}

// take counts the start s is about to make. An account hold's try is
// used up by it: s is held again for every later start.
func (s *slot) take(now time.Time) {
	s.last = now
	s.hour++
	if s.creditsTry {
		s.creditsTry, s.creditsTried = false, true
	}
}

// retryAt is when the first launcher that is failing or limited (not paused
// or broken: those wait for a person) may be tried again; zero when none
// waits.
func (p *pool) retryAt(now time.Time) time.Time {
	var at time.Time
	for _, s := range p.slots {
		if s.gone != "" || s.l.Paused || s.l.Broken != "" || s.unknownKind || !s.limitedUntil.After(now) {
			continue
		}
		if at.IsZero() || s.limitedUntil.Before(at) {
			at = s.limitedUntil
		}
	}
	return at
}

// limit holds launcher id back until until.
func (p *pool) limit(id string, until time.Time) {
	for _, s := range p.slots {
		if s.l.ID == id && until.After(s.limitedUntil) {
			s.limitedUntil = until
		}
	}
}

// ---- The loop ---------------------------------------------------------------
