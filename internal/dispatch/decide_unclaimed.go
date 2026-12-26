package dispatch

import "fmt"

// unclaimedStartsFor counts the builders started by rule for pull request
// pr at head whose runs ended without a claim granted and weren't refused
// one by Mergepace (#6575), nor told to wait for the pace target (#816). A
// run still running or still within its call-in window isn't counted: it
// may yet claim.
func (d *decider) unclaimedStartsFor(rule Rule, pr int, head string) (n int, launcher string) {
	for _, s := range d.f.Starts {
		if s.Role != RoleBuilder || s.Rule != rule || s.PR != pr || s.Head != head {
			continue
		}
		if s.ClaimGranted || s.ClaimRefused() || s.HeldPace || d.running(s) || d.pending(s) {
			continue
		}
		n++
		if s.Launcher != "" {
			launcher = s.Launcher
		}
	}
	return n, launcher
}

// UnclaimedFixWhy is the held line for a pull request whose fix builders
// ended without claiming anything (#6575). launcher is the one that started
// them ("" when not known). It sends people to the failed CI run first
// (#816): CI that stopped before any test leaves a builder nothing to fix,
// and that is more often the cause than the launcher.
func UnclaimedFixWhy(n, pr int, launcher string) string {
	where := launcherWhere(launcher)
	return fmt.Sprintf("#%d: %d builders ended without claiming anything, so none more is started for this commit. First open its failed CI run: if it stopped before any test ran (a full disk, a setup step), run it again. If the tests did fail, check the agent on %s: its tools (it may not be allowed to use Mergepace's) and its sign-in. Push to start again.", pr, n, where)
}

// setupOnly reports whether c's CI failed only in a setup step
// (CIFailure.SetupStep, #816): then no builder is started for it, and a
// hold says the tests never ran and to run it again. A pull request whose
// task is held, that waits for an answer or that changes no files isn't
// one a builder would be started for anyway: its own hold says so, and
// none is added here (but no builder is started either).
func (d *decider) setupOnly(c CIFailure) bool {
	if c.SetupStep == "" {
		return false
	}
	if !c.TaskHeld && !d.waitsForAnswer(c.PR, c.Task) && !d.emptyPR(c.PR, c.Task) {
		d.holdReason(HeldWaiting, c.PR, c.Task, SetupOnlyWhy(c.PR, c.SetupStep))
	}
	return true
}

// SetupOnlyWhy is the held line for pull request pr whose CI failed in the
// setup step step before any test ran (#816).
func SetupOnlyWhy(pr int, step string) string {
	return fmt.Sprintf("#%d: the tests never ran: CI stopped in the setup step “%s”, so there is no code to fix and no builder is started for this commit. Run the failed jobs again on the pull request's Checks tab.", pr, step)
}

// holdUnclaimedFix reports whether rule (ci_failing or checks) has started
// MaxUnclaimedStartsPerHead builders for pr at head that ended without a
// claim, and if so holds the pull request with a line saying where to look.
// A new head counts from zero, since starts are matched by head (#6575).
func (d *decider) holdUnclaimedFix(rule Rule, pr int, head, task string) bool {
	n, launcher := d.unclaimedStartsFor(rule, pr, head)
	if n < MaxUnclaimedStartsPerHead {
		return false
	}
	d.holdReason(HeldSilentFixer, pr, task, UnclaimedFixWhy(n, pr, launcher))
	return true
}

// launcherWhere names the launcher that started the builders, or the
// connection when it isn't known.
func launcherWhere(launcher string) string {
	if launcher == "" {
		return "the connection they were started through"
	}
	return "the launcher " + launcher
}

// MaxPassedRefusedFixStarts is the most builders for one commit that may
// get no claim when every refusal was one that passes by itself (the pace
// target, a broken main): one more round than MaxRefusedFixStarts, so the
// pull request isn't left for good once the reason is gone (#1173).
const MaxPassedRefusedFixStarts = 2 * MaxRefusedFixStarts

// passes reports whether s got no claim for a reason that passes by itself:
// told to wait for the pace target, or refused for a broken main, and for
// no file, claim or person.
func (s Start) passes() bool {
	return !s.ClaimGranted && (s.HeldPace || s.HeldMain) && s.HeldBy == 0 && s.HeldClaim == "" && !s.HeldPerson
}

// refusedFixCapped reports whether no builder may start for pr at head
// because too many got no claim: MaxRefusedFixStarts, or
// MaxPassedRefusedFixStarts when every refusal was one that passes (#1173).
// What it returns is the count, and why says which reason they got.
func (d *decider) refusedFixCapped(rule Rule, pr int, head string) (capped bool, n int, why string) {
	n = d.refusedStartsFor(RoleBuilder, rule, pr, head)
	passing, main := 0, false
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && s.Rule == rule && s.PR == pr && s.Head == head && s.passes() {
			passing++
			main = main || s.HeldMain
		}
	}
	switch {
	case n < MaxRefusedFixStarts:
		return false, n, ""
	case passing < n:
		return true, n, ""
	case main:
		why = "main was broken"
	default:
		why = "enough agents were working"
	}
	return n >= MaxPassedRefusedFixStarts, n, why
}

// holdRefusedFix is the last check before a ci_failing or checks start for
// pr at head: it reports whether MaxRefusedFixStarts builders already got no
// claim for this commit, which is why none more is started. It then holds
// the pull request with a line saying what happened and what to check: the
// latest refused start's HeldBy holds the files (#6584). Nothing is added
// while the task is held or waits for an answer: those holds already say why.
func (d *decider) holdRefusedFix(rule Rule, pr int, head, task string) bool {
	capped, n, why := d.refusedFixCapped(rule, pr, head)
	if !capped {
		return false
	}
	if d.waitsForAnswer(pr, task) {
		return true
	}
	var latest Start
	for _, s := range d.f.Starts {
		if s.Role == RoleBuilder && s.Rule == rule && s.PR == pr && s.Head == head && !s.ClaimGranted && s.At.After(latest.At) {
			latest = s
		}
	}
	d.holdReason(HeldSilentFixer, pr, task, RefusedFixWhy(n, pr, latest.HeldBy, latest.Launcher, why))
	return true
}

// RefusedFixWhy is the held line for a pull request whose fix builders got
// no claim. heldBy is the pull request that held the files of the latest
// refused one (0 when it wasn't refused for files).
// why, when known, is the reason the builders got (#1173).
func RefusedFixWhy(n, pr, heldBy int, launcher, why string) string {
	if why != "" {
		return fmt.Sprintf("#%d: %d builders started to fix it got no claim, because %s each time, so none more is started for this commit. Push to start again.", pr, n, why)
	}
	if heldBy > 0 {
		return fmt.Sprintf("#%d: %d builders started to fix it got no claim, because #%d holds files it changes, so none more is started for this commit. Merge or close #%d, or push to start again.", pr, n, heldBy, heldBy)
	}
	return fmt.Sprintf("#%d: %d builders started to fix it got no claim, so none more is started for this commit. Check %s, or push to start again.", pr, n, launcherWhere(launcher))
}
