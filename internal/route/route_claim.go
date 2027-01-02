package route

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/match"
	"github.com/mergepace/mergepace/internal/pace"
)

// Claim lets an agent take a task of its own choosing, checked the same way.
//
// A task's own open pull request (one that says it fixes the task, or whose
// branch is the task, see ownPulls) doesn't block the claim, so a review fix
// can start.
// If another session that may take its claim over (lease.Store.TakeableBy:
// the same account, or for claims without one the same owner) holds the
// task and has gone quiet (no news for quietFor), the
// claim is taken over: that session's claim ends and this one gets its
// files too. A session still working on it, or another account's or
// owner's claim on the task, is a conflict.
//
// A granted claim says which of its paths match no file at the default
// branch (see withPathsNote).
//
// A claim granted (or renewed) carries the task's usage estimate
// (withEstimate).
func (r *Router) Claim(ctx context.Context, repo, agent, task string, paths []string) (Result, error) {
	res, err := r.claimTask(ctx, repo, agent, task, paths)
	if err != nil {
		return res, err
	}
	if res, err = r.ownTask(ctx, repo, agent, res); err != nil {
		return res, err
	}
	r.endReservation(ctx, repo, res)
	r.noteStartClaim(ctx, repo, agent, task, res)
	return r.withEstimate(r.doneRefusedFor(ctx, repo, r.continueFor(ctx, repo, res))), nil
}

// claimTask is Claim without the estimate.
func (r *Router) claimTask(ctx context.Context, repo, agent, task string, paths []string) (Result, error) {
	// Nothing is claimed on settings that can't be read (ConfigFor).
	if _, err := r.cfg(repo); err != nil {
		return Result{}, err
	}
	snap, err := r.decisionSnapshot(ctx, repo)
	if err != nil {
		return Result{}, err
	}
	var ws waitState
	var ask []string // files only a person can add (claimfiles.go)
	if task != FixMainRef {
		// The saved waits and reserved files (addfiles_wait.go), read
		// once for this claim.
		ws = r.readWaits(ctx, repo, snap)
		_, held, err := r.Leases.ReadHeld(repo, agent, task, HolderFrom(ctx), r.now())
		if err != nil {
			return Result{}, err
		}
		if held {
			// Canceled in its tool, it isn't held any more (tooltask.go).
			held = !r.EndToolTask(ctx, repo, task).Ended()
		}
		if !held {
			if res, ended := r.claimEndedInTool(ctx, repo, task, paths, len(ownPullsBy(snap, task, agent, OwnerFrom(ctx))) > 0); ended {
				return res, nil
			}
			// A new claim on a task with an open question is refused; one
			// the agent already holds is still renewed.
			asked, unread, label := r.asksQuestion(ctx, repo, task)
			if asked {
				return questionWait(task, paths, label), nil
			}
			if unread {
				return questionUnread(task, paths, label), nil
			}
			// A task a merged pull request already did isn't claimed
			// (doneelsewhere.go).
			if res, done := r.claimDoneByMerge(repo, task, paths, snap); done {
				return res, nil
			}
			// With ideas at decide, a task held for a person isn't
			// claimed either (needsperson.go).
			if res, held, err := r.claimNeedsPerson(ctx, repo, task, paths); held || err != nil {
				return res, err
			}
			// A task whose text says only a person does it isn't claimed
			// by a start (forperson.go).
			if res, held := r.claimForPerson(ctx, repo, agent, task); held {
				return res, nil
			}
			// Nor is one edited after it was labelled by someone without
			// write access (editedafterlabel.go).
			if res, held, err := r.claimEdited(ctx, repo, task, paths); held || err != nil {
				return res, err
			}
			// add_files found that the task needs a file an open pull
			// request holds: it waits until that one merges or closes
			// (addfiles_wait.go).
			if res, waits := claimPRWait(task, paths, ws.waits, ownPullsBy(snap, task, agent, OwnerFrom(ctx))); waits {
				return res, nil
			}
			// Someone has it on the git host (assigned, or labelled for
			// another agent): taken, as a claim another agent holds is.
			// The caller's own open pull request for it is a fix round,
			// never held back.
			if len(ownPullsBy(snap, task, agent, OwnerFrom(ctx))) == 0 {
				if res, held := r.claimHeld(ctx, repo, task, paths); held {
					return res, nil
				}
			}
			// The files it names that add_files would ask a person about
			// aren't claimed (claimfiles.go).
			if paths, ask = r.claimFiles(ctx, repo, task, paths); len(paths) == 0 && len(ask) > 0 {
				return claimAsksPerson(task, ask), nil
			}
		}
	}
	// The usage limits, read fresh for this call; nothing is claimed when
	// they can't be read (a claim already held is still renewed).
	h, err := r.readHandOut(ctx, repo, agent)
	if err != nil {
		r.logger().Warn("route: couldn't read the usage limits; nothing is claimed", "repo", repo, "err", err)
		h = &handOut{unread: true}
	}
	res, err := r.claim(ctx, repo, agent, task, paths, snap, h, ws)
	if errors.Is(err, errReleaseDue) {
		// A release's grace ended since snap was read: decide again on a
		// read made after it (heldAfterRelease).
		if snap, err = r.afterRelease(ctx, repo); err != nil {
			return Result{}, err
		}
		res, err = r.claim(ctx, repo, agent, task, paths, snap, h, ws)
	}
	if err != nil {
		return res, err
	}
	if res.Status == Assigned && len(ask) > 0 {
		res.Reason += " " + addReason(nil, nil, ask, nil)
	}
	return r.withPathsNote(ctx, repo, snap, res), nil
}

// claim is Claim once the snapshot is read, under the usage limits h
// (nil: none). A claim on a task whose own pull request is open is a fix
// round (requested changes or failing CI): it reserves a fix round's
// estimate and may use a budget's reserve; any other is new work.
// ws are the saved rows (readWaits): the files kept for tasks whose waits
// ended (a new claim on one of those tasks takes its files with paths, and
// every other claim is refused them), and the pushed branches waiting for
// their pull requests (their files are refused to every other task).
func (r *Router) claim(ctx context.Context, repo, agent, task string, paths []string, snap *snapshot, h *handOut, ws waitState) (Result, error) {
	reserved := ws.reserved
	holder := HolderFrom(ctx)
	if task == FixMainRef {
		return r.claimFixMain(repo, agent, byFrom(ctx), snap, h)
	}
	// The settings in force, read once for this decision: none may be used
	// on an error, so nothing is granted (ConfigFor).
	cfg, err := r.cfg(repo)
	if err != nil {
		return Result{}, err
	}
	ttl, lim := claimTTL(cfg), paceLimits(cfg)
	own := ownPullsBy(snap, task, agent, OwnerFrom(ctx))
	unlock := r.lockRepo(repo)
	defer unlock()
	now := r.now()
	active, err := r.Leases.ReadActive(repo, now)
	if err != nil {
		return Result{}, err
	}
	if l, ok := lease.HeldIn(active, agent, task, holder); ok {
		nl, err := r.Leases.RenewBy(l.ID, holder, r.RenewTTL(repo, l), now)
		return Result{Status: Assigned, Reason: renewReason(l.Paths, paths), Task: r.cachedTask(repo, task, l.Paths, nl.ID), Lease: &nl, Own: firstOwn(own)}, err
	}
	// holds: the caller already holds another claim, so this one adds no
	// agent. Only the claim's exact holder counts: a claim with no holder
	// passes mine for every caller, so keys sharing its name would each
	// skip the pace check (#416). A caller with no holder matches only
	// claims with no holder.
	holds := false
	var taken []lease.Lease
	for _, l := range active {
		switch {
		case exactly(l, agent, holder):
			holds = true
		case mine(l, agent, holder):
			// Its name, but a claim with no holder (for a caller with one)
			// or one a holder made (for a caller without). It is never this
			// task: FindHeld above already returned a claim of this name on
			// this task. So it is another task's claim, neither a takeover
			// nor a conflict, and it doesn't count as holding work.
		case l.Task == task && r.Leases.TakeableBy(l, agent, holder):
			if quiet := now.Sub(l.LastNews()); quiet < quietFor(ttl) {
				return stillWorking(task, paths, l.Agent, quiet), nil
			}
			taken = append(taken, l)
		case l.Task == task:
			return heldByAnother(task, paths, l.Agent, l.Expires), nil
		}
	}
	if len(own) == 0 {
		// Set aside after its claims were given back twice with no pull
		// request (taskholds.go): not even the agent that gave it back
		// claims it again.
		if res, held := r.givenBackClaim(ctx, repo, task, paths, snap); held {
			return res, nil
		}
		// Held while a reviewer checks that it is already done
		// (alreadydone.go): not even its builder claims it again.
		if res, held := r.doneCheckClaim(ctx, repo, task, paths); held {
			return res, nil
		}
		released, err := r.heldAfterRelease(repo, snap, r.taken(repo, snap, nil), now)
		if err != nil {
			return Result{}, err
		}
		// The agent that gave the claim back and has no pull request for
		// the task may claim it again at once, e.g. with other paths
		// (#2273): the hold is for a second agent, not for it.
		if m, ok := released[task]; ok && !gaveBack(m, agent, holder) {
			t := Task{Ref: task, Paths: paths}
			return Result{Status: Wait, Reason: justReleasedReason([]Skip{{Task: task, With: justReleasedWith}}), Task: &t}, nil
		}
	} else if task != FixMainRef {
		// The task's own pull request is open, so the hold above (for a
		// pull request the git host may not list yet) has nothing to wait
		// for; but a claim given back in the last releaseGrace means that
		// pull request was just handed in, so the task isn't taken straight
		// back (#2258): release_claim said it stays held. Review findings
		// and failing CI on it come later, and are claimed then.
		if res, ok, err := r.handedIn(repo, task, paths, own, snap, now); err != nil || ok {
			return res, err
		}
	}
	// A takeover skips the pace check. It usually adds no agent (the quiet
	// session it replaces stops), but it does when that session still holds
	// other tasks.
	if !holds && len(taken) == 0 {
		if res, ok := r.startCheck(repo, snap, active, lim, -r.lentTo(repo, task, active)); !ok {
			return res, nil
		}
	}
	// A task with no pull request yet is new work: it waits while too many
	// pull requests are open. A fix for an open pull request doesn't, whoever
	// opened that pull request (#6590).
	if len(own) == 0 && len(taken) == 0 && !fixesOpenPull(snap, task) {
		if res, ok := openCheck(snap, lim, r.openWaiting(repo, snap, r.asideNow(ctx, repo, snap))); !ok {
			t := Task{Ref: task, Paths: paths}
			res.Task = &t
			return res, nil
		}
	}
	res, held := h.held()
	if !held && len(own) == 0 && len(taken) == 0 && !fixesOpenPull(snap, task) {
		res, held = h.heldNew(r.handedOutTier(repo, task))
	}
	if held {
		t := Task{Ref: task, Paths: paths}
		res.Task = &t
		return res, nil
	}
	var mineReserved []string
	if files, ok := reserved[strings.ToLower(task)]; ok {
		paths, mineReserved = withReserved(paths, files)
	}
	t := *r.cachedTask(repo, task, paths, "")
	t.reserved = mineReserved
	skip := skipOwnOrNewer(own, r.fixersWaiting(repo))
	var ownPaths []string
	for _, f := range snap.inFlight {
		if _, mine := own[f.PR]; f.PR != 0 && mine {
			ownPaths = append(ownPaths, f.Paths...)
		}
	}
	busy := r.busyExcept(snap, active, agent, holder, task, skip)
	if len(own) == 0 {
		// Another pull request's fix holds files for its own builder only
		// (fixholds.go); a claim for a task with a pull request of its
		// own is never held by those, so two fixes can't wait for each other.
		busy = append(busy, r.fixHolds(snap)...)
	}
	busy = withoutAside(busy, r.asideNow(ctx, repo, snap))
	if len(own) == 0 {
		// Files reserved for another task whose wait ended
		// (addfiles_wait.go) hold new work only: a fix round on a pull
		// request that may change them already never waits for a task
		// that waits for it.
		busy = append(busy, r.heldFor(repo, ws)...)
	}
	if s, clash := firstClashOwn(t, busy, ownPaths); clash {
		return Result{Status: Conflict, Reason: "These files are already in progress elsewhere.", Task: &t, Skipped: []Skip{s}}, nil
	}
	check := claimCheck(t, agent, holder, nil)
	var w Reservation
	if h != nil {
		w = h.forTask(Task{Ref: task, Paths: paths, Tier: r.handedOutTier(repo, task)}, len(own) > 0)
	}
	within := r.withinFor(h, repo, w)
	if len(taken) == 0 {
		gate := check
		if !holds {
			gate = claimCheck(t, agent, holder, func(a []lease.Lease) (Result, bool) {
				return r.startCheck(repo, snap, a, lim, -r.lentTo(repo, task, a))
			})
		}
		l, err := r.Leases.GrantReserved(repo, agent, byFrom(ctx), task, paths, ttl, now, gate, within)
		if res, refused := h.usageRefused(err, w); refused {
			res.Task = &t
			return res, nil
		}
		if res, refused := clashRefused(err, t); refused {
			return res, nil
		}
		if err != nil {
			return Result{}, err
		}
		return Result{Status: Assigned, Reason: "Claim granted.", Task: &t, Lease: &l, Own: firstOwn(own)}, nil
	}
	// Take over: this claim keeps the old claims' files as well.
	all := append([]string(nil), paths...)
	seen := map[string]bool{}
	for _, p := range all {
		seen[p] = true
	}
	var ids []string
	for _, l := range taken {
		ids = append(ids, l.ID)
		for _, p := range l.Paths {
			if !seen[p] {
				seen[p] = true
				all = append(all, p)
			}
		}
	}
	l, err := r.Leases.TakeOverReserved(ids, repo, agent, byFrom(ctx), task, all, ttl, quietFor(ttl), now, check, within)
	if res, refused := h.usageRefused(err, w); refused {
		res.Task = &t
		return res, nil
	}
	if res, refused := takeOverRefused(err, task, paths, now); refused {
		return res, nil
	}
	if res, refused := clashRefused(err, t); refused {
		return res, nil
	}
	if err != nil {
		return Result{}, err
	}
	t.Paths = all
	return Result{Status: Assigned, Reason: takeOverReason(l), Task: &t, Lease: &l, Own: firstOwn(own)}, nil
}

// renewReason is the answer when Claim renews a claim the agent already
// holds. A renewal keeps the claim's files, so any asked-for path the claim
// doesn't cover is named rather than dropped without a word.
func renewReason(held, asked []string) string {
	var missing []string
	seen := map[string]bool{}
	for _, p := range asked {
		if seen[p] {
			continue
		}
		seen[p] = true
		covered := false
		for _, h := range held {
			if h == p {
				covered = true
				break
			}
		}
		if !covered && !match.Any(held, p) {
			missing = append(missing, p)
		}
	}
	if len(missing) == 0 {
		return "Claim renewed."
	}
	return "Claim renewed. Not added: " + strings.Join(missing, ", ") + " (to change a claim's paths, release it and claim again)."
}

// heldByAnother is the conflict for a claim on task that the caller may
// not take over (lease.Store.TakeableBy): another account's, or another
// owner's.
func heldByAnother(task string, paths []string, agent string, expires time.Time) Result {
	t := Task{Ref: task, Paths: paths}
	return Result{Status: Conflict,
		Reason: fmt.Sprintf("Another agent (%s) holds this task until %s. Only a session of the same account can take it over: pick another task, or try again after its claim ends.", agent, expires.UTC().Format("15:04 UTC")),
		Task:   &t, Skipped: []Skip{{Task: task, With: agent + " on " + task}}}
}

// clash is a claim refused inside its own change (lease.Store.GrantChecked):
// another server copy granted the task, or claimed its files, after this
// one read the claims. Within one copy, repo's lock keeps that from
// happening, so the check finds what the reads before it found.
type clash struct {
	sameTask bool        // a claim holds the task itself
	held     lease.Lease // that claim, when sameTask
	skip     Skip        // the files clash, when not sameTask
	wait     *Result     // the pace target (or a broken main) refuses one more agent
}

func (c *clash) Error() string {
	if c.wait != nil {
		return "no more agents now"
	}
	if c.sameTask {
		return c.held.Agent + " holds this task"
	}
	return "files in progress: " + c.skip.With
}

func asClash(err error) (*clash, bool) {
	var c *clash
	ok := errors.As(err, &c)
	return c, ok
}

// claimCheck is the check a grant of t to agent (as holder) runs on the
// repository's claims inside its change: no other claim on t, and no claim
// on its files other than agent's own (exactly, as busyExcept skips them).
// Claims being taken over are not among active. A hand-guided chat whose
// name holds a claim gets none (nameTaken): the name is another chat's.
//
// gate, when set, is the start check (main, pace) run on those same claims,
// last, so two server copies granting at once can't both go over the pace
// target: it refuses with a clash whose wait is the answer to give.
func claimCheck(t Task, agent, holder string, gate func(active []lease.Lease) (Result, bool)) func(active []lease.Lease) error {
	return func(active []lease.Lease) error {
		if res, taken := nameTaken(active, agent, holder); taken {
			return &clash{wait: &res}
		}
		for _, l := range active {
			if l.Task == t.Ref {
				return &clash{sameTask: true, held: l}
			}
		}
		var busy []InFlight
		for _, l := range active {
			if exactly(l, agent, holder) || len(l.Paths) == 0 {
				continue
			}
			busy = append(busy, InFlight{Source: l.Agent + " on " + l.Task, Paths: l.Paths, holds: l.Task})
		}
		if s, hit := firstClash(t, busy); hit {
			return &clash{skip: s}
		}
		if gate != nil {
			if res, ok := gate(active); !ok {
				return &clash{wait: &res}
			}
		}
		return nil
	}
}

// clashRefused turns a clash found inside Claim's change into the conflict
// Claim gives when its own reads find it.
func clashRefused(err error, t Task) (Result, bool) {
	c, ok := asClash(err)
	switch {
	case !ok:
		return Result{}, false
	case c.wait != nil:
		return *c.wait, true
	case c.sameTask:
		return heldByAnother(t.Ref, t.Paths, c.held.Agent, c.held.Expires), true
	}
	return Result{Status: Conflict, Reason: "These files are already in progress elsewhere.", Task: &t, Skipped: []Skip{c.skip}}, true
}

// takeOverRefused turns TakeOver's refusals into the conflicts Claim gives
// when its own check finds them: *lease.StillWorkingError (the old claim
// was renewed after Claim checked it) and *lease.NotOwnerError (the claim
// is another account's: it changed after Claim checked it).
func takeOverRefused(err error, task string, paths []string, now time.Time) (Result, bool) {
	var busy *lease.StillWorkingError
	if errors.As(err, &busy) {
		return stillWorking(task, paths, busy.Agent, now.Sub(busy.LastNews)), true
	}
	var other *lease.NotOwnerError
	if errors.As(err, &other) {
		return heldByAnother(task, paths, other.Agent, other.Expires), true
	}
	return Result{}, false
}

// takeOverReason is the answer for a claim granted by TakeOver. If every
// old claim had ended before TakeOver ran, nothing was taken over: it's a
// plain grant.
func takeOverReason(l lease.Lease) string {
	if l.From == "" {
		return "Claim granted."
	}
	return fmt.Sprintf("Claim granted: taken over from %s, which had gone quiet (last news %s ago). Its claim on this task has ended.", l.From, minutes(l.FromQuiet))
}

// takeOverQuiet is the grace after a missed renewal before another session
// of the same owner may take a claim over (see quietFor).
const takeOverQuiet = 15 * time.Minute

// quietFor is how long a claim lasting ttl must go without news before it can
// be taken over: a missed renewal plus takeOverQuiet. Agents are told to
// renew every renewEvery (the same formula as renewText in
// internal/web/settings.go), so a session that renews on time is never
// quiet for that long. News is the claim's LastSeen: any call its agent
// makes (lease.Store.Seen), saved with the claim so a restart keeps it.
func quietFor(ttl time.Duration) time.Duration {
	return renewEvery(ttl) + takeOverQuiet
}

// renewEvery is how often agents are told to renew a claim lasting ttl:
// half its length, and never more often than every 5 minutes.
func renewEvery(ttl time.Duration) time.Duration { return max(ttl/2, 5*time.Minute) }

// stillWorking is the answer when the session holding task was heard from
// quiet ago, too recently to take its claim over.
func stillWorking(task string, paths []string, holder string, quiet time.Duration) Result {
	t := Task{Ref: task, Paths: paths}
	return Result{Status: Conflict,
		Reason: fmt.Sprintf("%s is still working on this task (last news %s ago). Pick another task.", holder, minutes(quiet)),
		Task:   &t, Skipped: []Skip{{Task: task, With: holder + " on " + task}}}
}

// minutes says d in whole minutes ("1 min", "12 min").
func minutes(d time.Duration) string {
	return fmt.Sprintf("%d min", max(0, int(d/time.Minute)))
}

// startCheck says whether one more agent may start now: the pace target
// (PaceReached). active is repo's claims, read for this decision, and lim
// its pace settings. reserve is the slots kept for fixes (new work passes
// slotsFor, a fix passes 0): a fix never waits behind new work for a slot
// the target allows, and none adds an agent beyond the target, except a fix
// whose kept place a person's own agent took (lentTo): it passes -1.
//
// A red main doesn't stop work (#3939): next_task and claim_task answer as
// on a green main, so the target is worked out here as it would be on one.
// The pace target Status shows, which the dispatcher starts builders by,
// still doesn't grow while main is red (pace.Next), so no more agents are
// started for new work until main is fixed; the agents already running
// keep taking tasks.
func (r *Router) startCheck(repo string, snap *snapshot, active []lease.Lease, lim pace.Limits, reserve int) (Result, bool) {
	current := countAgents(active)
	d := claimPace(current, snap.signals, lim)
	if d.Agents > current+reserve {
		return Result{}, true
	}
	if d.Agents > current {
		// Room for one more, kept for a fix for an open pull request that
		// can start now: it takes the slot before a new task (#5720).
		return Result{Status: Wait, Why: PaceReached, Cause: CauseFixPlace, Reason: r.keptReason(repo, snap, active), Pace: &d}, false
	}
	working := fmt.Sprintf("%d agents are working", current)
	if current == 1 {
		working = "1 agent is working"
	}
	if pace.AtMost(d, current, lim) {
		// The limit holds the target, not the pace: say so.
		return Result{Status: Wait, Why: PaceReached, Cause: CauseMostAgents, Reason: working + ", the most at once for this repository (Most agents at once on Agents › How much).", Pace: &d}, false
	}
	return Result{Status: Wait, Why: PaceReached, Reason: fmt.Sprintf("%s and the target is %d right now: %s.", working, d.Agents, d.Reason), Pace: &d}, false
}

// claimPace is the pace target a claim is checked against with current
// agents working: main counts as green (see startCheck).
func claimPace(current int, sig pace.Signals, lim pace.Limits) pace.Decision {
	sig.MainRed = false
	return pace.Next(current, sig, lim)
}

// MaxClaimRoom bounds Status.ClaimRoom.
const MaxClaimRoom = 50

// claimRoom is Status.ClaimRoom: the target is worked out again for each
// agent more, as startCheck does when that agent claims, because it often
// rises with them.
func claimRoom(current int, sig pace.Signals, lim pace.Limits) int {
	room := 0
	for room < MaxClaimRoom && claimPace(current+room, sig, lim).Agents > current+room {
		room++
	}
	return room
}

// countAgents is how many agents hold leases: one per agent name and
// holder together, so keys that share a name (each with its own claim)
// each count, and sharing a name never gets around max_agents.
func countAgents(leases []lease.Lease) int {
	agents := map[string]bool{}
	for _, l := range leases {
		agents[l.Agent+"\x00"+l.Holder] = true
	}
	return len(agents)
}

// taken is the tasks no one else may be handed in repo: the ones a claim
// holds (whoever's), and the ones an open pull request already does (its
// own pull request: it says it closes the task, or its branch is the task).
// A Mergepace task (fix-main) is taken by a pull request that says it fixes
// it only when that pull request is from the same repository, not a fork,
// and is the fix for main's current break by Mergepace's records
// (fixMainPRs, as the merge brake sees it, #3061): saying so isn't enough.
func (r *Router) taken(repo string, snap *snapshot, active []lease.Lease) map[string]bool {
	out := map[string]bool{}
	var fixMain []int // read only when a pull request says it fixes main
	fixMainRead := false
	for _, l := range active {
		out[l.Task] = true
	}
	for _, f := range snap.inFlight {
		// A fork's pull request holds nothing back: anyone can open one
		// and write "Fixes #12" in it (outside text is data).
		if f.PR == 0 || f.fork {
			continue
		}
		for _, n := range f.closes {
			out["#"+strconv.Itoa(n)] = true
		}
		for _, ref := range f.fixes {
			switch {
			case ref == FixMainRef:
				if !fixMainRead {
					fixMain, fixMainRead = r.fixMainPRs(repo, snap, active), true
				}
				if slices.Contains(fixMain, f.PR) {
					out[ref] = true
				}
			case !f.fork:
				out[ref] = true
			}
		}
		// A task that isn't an issue can be named after its branch
		// (claim_task "fix-login" for a pull request that fixes no issue):
		// that pull request holds it. Issue refs ("#12") never match a
		// branch name, so this adds nothing for issues.
		if f.Branch != "" {
			out[f.Branch] = true
		}
	}
	return out
}

// busy is everything in flight except the asking agent's own leases (see
// mine). active is the repository's claims, read for this decision.
func (r *Router) busy(snap *snapshot, active []lease.Lease, agent, holder string) []InFlight {
	return append(r.busyExcept(snap, active, agent, holder, "", nil), r.fixHolds(snap)...)
}

// busyExcept is busy without the pull requests skip matches and, when task
// is set, without the claims on task agent may take over (they are being
// taken over; see lease.Store.TakeableBy).
func (r *Router) busyExcept(snap *snapshot, active []lease.Lease, agent, holder, task string, skip func(InFlight) bool) []InFlight {
	var out []InFlight
	for _, f := range snap.inFlight {
		if f.doneBy != 0 {
			continue // its task was done by another merged pull request
		}
		if skip == nil || !skip(f) {
			out = append(out, f)
		}
	}
	for _, l := range active {
		if exactly(l, agent, holder) || len(l.Paths) == 0 {
			continue
		}
		if task != "" && l.Task == task && r.Leases.TakeableBy(l, agent, holder) {
			continue
		}
		out = append(out, InFlight{Source: l.Agent + " on " + l.Task, Paths: l.Paths, holds: l.Task})
	}
	return out
}

// skipOwnOrNewer says which open pull requests don't hold files for a claim
// on a task with pull requests of its own (own, from ownPulls): those pull
// requests, and the ones opened after the oldest of them that also need a
// fixer (waiting, from NoteFixersWaiting). A fix for the older
// pull request goes first, so two pull requests that each wait for a fixer
// don't wait for each other (#3847); the newer one still waits for the older
// one, and any agent's claim still holds its files. A claim on a task with no
// pull request of its own skips none.
func skipOwnOrNewer(own map[int]string, waiting map[int]bool) func(InFlight) bool {
	oldest := 0
	for n := range own {
		if oldest == 0 || n < oldest {
			oldest = n
		}
	}
	return func(f InFlight) bool {
		if f.PR == 0 {
			return false
		}
		if _, mine := own[f.PR]; mine {
			return true
		}
		return oldest != 0 && f.PR > oldest && waiting[f.PR]
	}
}

// firstClashOwn is firstClash for a task whose own open pull requests
// already change ownPaths: another open pull request doesn't block those
// files, since both pull requests change them already and fixing one adds
// no new overlap. Two open pull requests sharing a file would otherwise
// each wait for the other, and neither would ever be fixed (#1148). Claims
// still block every path, and open pull requests still block files the
// task's pull requests don't change yet. Both pull requests' lists are
// files (never globs), so the files the task's own pull requests change are
// taken out of the other pull request's list, and the task's paths, globs
// included, are matched against what is left: a claim on internal/web/**
// isn't blocked by another pull request changing only files the task's own
// pull request changes too.
func firstClashOwn(t Task, busy []InFlight, ownPaths []string) (Skip, bool) {
	if len(ownPaths) == 0 {
		return firstClash(t, busy)
	}
	have := make(map[string]bool, len(ownPaths))
	for _, p := range ownPaths {
		have[p] = true
	}
	for _, b := range busy {
		if b.PR != 0 {
			var rest []string
			for _, p := range b.Paths {
				if !have[p] {
					rest = append(rest, p)
				}
			}
			b.Paths = rest
		}
		if s, clash := firstClash(t, []InFlight{b}); clash {
			return s, true
		}
	}
	return Skip{}, false
}

func firstClash(t Task, busy []InFlight) (Skip, bool) {
	for _, b := range busy {
		if ownReservation(t, b) {
			continue
		}
		if hits := lease.OverlapAny(t.Paths, b.Paths); len(hits) > 0 {
			blocker := b.holds
			if b.PR != 0 {
				blocker = "#" + strconv.Itoa(b.PR)
			}
			s := Skip{Task: t.Ref, With: b.Source, Conflicts: hits, Kind: SkipFiles, pr: b.PR}
			if blocker != "" {
				s.Blockers = []string{blocker}
			}
			return s, true
		}
	}
	return Skip{}, false
}

// ownReservation says b is files reserved for t itself, or for a task
// that comes after t (After:): never a clash.
func ownReservation(t Task, b InFlight) bool {
	if b.reservedFor == "" {
		return false
	}
	// A reservation never holds a file against a task its own task comes
	// after (#5112): the two would wait for each other.
	return strings.EqualFold(b.reservedFor, t.Ref) || slices.Contains(b.reservedAfter, strings.ToLower(t.Ref))
}
