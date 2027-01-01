package dispatch

// A recovery check whose helper is the organization's own agent asks for
// one start in the recovery role through the connection it picked
// (recovery design, "Your own agent"; #171). The start counts in the
// day's starts and the connection's hourly limit like any other, but
// isn't a builder or reviewer: it takes no part in the pace, the tiers or
// "Most agents at once".

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/launcher"
)

// RoleRecovery is the role of the run a recovery check starts
// (launcher.RoleRecovery). No connection serves it: the dispatcher starts
// it only through the connection a RecoveryAsk names.
const RoleRecovery Role = Role(launcher.RoleRecovery)

// RuleRecovery is the rule of a recovery start. It isn't in Rules(): the
// run gets the recovery text from start_info, not a role's rule text.
const RuleRecovery Rule = "recovery"

// HoldRecoveryStart: a recovery check asked for a start that wasn't made
// (the day's starts are used up, quiet hours, the plan's limit, a usage
// budget, or its connection can't start one now). Its Why says which.
const HoldRecoveryStart HoldCode = "recovery_start_held"

// recoveryTaskPrefix starts a recovery start's Task; the check's ID follows.
const recoveryTaskPrefix = "recovery-check:"

// RecoveryAsk is a recovery check asking for one start through the
// connection Launcher (RepoFacts.RecoveryStart).
type RecoveryAsk struct {
	CheckID  int64
	Launcher string
}

// RecoveryConn is whether the connection a RecoveryAsk names can start an
// agent now (StartFacts.RecoveryConn): ID is the connection the runner
// looked at; Usable is true when it serves the repository and isn't
// paused, broken, gone, limited, failing or near its hourly limit; else
// Why says which, in Mergepace's own words after "its connection" ("is
// paused"). The zero value starts nothing.
type RecoveryConn struct {
	ID     string
	Usable bool
	Why    string
}

// RecoveryTask is the Task of check id's recovery start.
func RecoveryTask(id int64) string { return recoveryTaskPrefix + strconv.FormatInt(id, 10) }

// RecoveryCheckOf is the check ID in a recovery start's Task, and whether
// task is one.
func RecoveryCheckOf(task string) (int64, bool) {
	rest, ok := strings.CutPrefix(task, recoveryTaskPrefix)
	if !ok {
		return 0, false
	}
	id, err := strconv.ParseInt(rest, 10, 64)
	if err != nil || id <= 0 || RecoveryTask(id) != task {
		return 0, false
	}
	return id, true
}

// recoveryStart adds the start RepoFacts.RecoveryStart asks for, once per
// check, or a HoldRecoveryStart hold saying why it can't be made now. It
// runs before the day's budget and usage holds end the run, so a held ask
// always says so in its own hold.
func (d *decider) recoveryStart() {
	f := d.f
	ask := f.RecoveryStart
	if ask == nil || ask.CheckID <= 0 || ask.Launcher == "" {
		return
	}
	s := StartRequest{Role: RoleRecovery, Rule: RuleRecovery, Task: RecoveryTask(ask.CheckID), Launcher: ask.Launcher,
		Reason: fmt.Sprintf("Recovery check %d in %s asks you to work out why work is stuck and answer once.", ask.CheckID, f.Repo)}
	for _, st := range f.Starts {
		if st.Rule == RuleRecovery && st.Task == s.Task {
			return // started already
		}
	}
	held := func(why string, resets time.Time) {
		d.holdCode(HoldRecoveryStart, d.about(s, Hold{Why: fmt.Sprintf("The recovery agent wasn't started for %s: %s", f.Repo, why), Resets: resets}))
	}
	switch {
	case f.Budget <= 0:
		held("the daily start budget is 0.", time.Time{})
	case f.StartsToday+len(d.out.Starts) >= f.Budget:
		b := d.budget(Hold{}, f.StartsToday+len(d.out.Starts), d.out.Starts)
		held(fmt.Sprintf("all %d agent starts of the last 24 hours are used.", f.Budget), b.Resets)
	case f.Now.Before(f.Usage.QuietUntil):
		held(fmt.Sprintf("it's quiet hours until %s.", resetAt(f.Usage.QuietUntil, f.Now)), f.Usage.QuietUntil)
	case f.Now.Before(f.Usage.PlanHeldUntil):
		held(fmt.Sprintf("the plan's usage limit is reached until %s.", resetAt(f.Usage.PlanHeldUntil, f.Now)), f.Usage.PlanHeldUntil)
	case f.RecoveryConn.ID != ask.Launcher || !f.RecoveryConn.Usable:
		why := "its connection can't start an agent now"
		if f.RecoveryConn.ID == ask.Launcher && f.RecoveryConn.Why != "" {
			why = "its connection " + f.RecoveryConn.Why
		}
		held(why+". Check it under Connections on the Agents page.", time.Time{})
	case !d.usageFits(s):
		held("it wouldn't fit a usage budget.", time.Time{})
	default:
		d.usageReserve(s)
		d.out.Starts = append(d.out.Starts, s)
	}
}

// recoveryConn is RecoveryConn for ask's connection in the pool of repo.
func (p *pool) recoveryConn(repo string, ask *RecoveryAsk, now time.Time) RecoveryConn {
	if ask == nil || ask.Launcher == "" {
		return RecoveryConn{}
	}
	s := p.slot(ask.Launcher)
	if s == nil {
		return RecoveryConn{ID: ask.Launcher, Why: fmt.Sprintf("isn't one of %s's connections", repo)}
	}
	if s.recoveryOK(now) {
		return RecoveryConn{ID: ask.Launcher, Usable: true}
	}
	return RecoveryConn{ID: ask.Launcher, Why: "is " + s.why(s.l.Serves()[0], now)}
}

// pickRecovery is the launcher id for a recovery start while it can start
// one now (recoveryOK), counting the start it is about to make.
func (p *pool) pickRecovery(id string, now time.Time) (*slot, bool) {
	s := p.slot(id)
	if s == nil || !s.recoveryOK(now) {
		return nil, false
	}
	s.last = now
	s.hour++
	return s, true
}

func (p *pool) slot(id string) *slot {
	for _, s := range p.slots {
		if s.l.ID == id {
			return s
		}
	}
	return nil
}

// recoveryOK reports whether the launcher can start a recovery run now:
// it could start an agent of one of its own roles now (ok: not paused,
// broken, gone, limited, failing or near its hourly limit, and a worker
// waits when it has workers).
func (s *slot) recoveryOK(now time.Time) bool {
	for _, r := range s.l.Serves() {
		if s.ok(r, now) {
			return true
		}
	}
	return false
}
