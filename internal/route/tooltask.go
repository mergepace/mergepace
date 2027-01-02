package route

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/lease"
)

// A task of a connected task tool (ConnectedSource) can be canceled or
// deleted there while an agent works on it. No event of the tool says so, as
// the code host's webhook does for an issue, so the calls that act on the
// task ask the tool (#1775): renew_claim, next_task and claim_task for the
// task the agent holds or gets, and a merge for the tasks it finishes.

// ToolState is how a task stands in its tool.
type ToolState string

// The states of a ToolTask.
const (
	ToolNone     ToolState = ""         // no connected tool has it, or the tool can't be asked about one task
	ToolOpen     ToolState = "open"     // still to do
	ToolDone     ToolState = "done"     // finished there
	ToolCanceled ToolState = "canceled" // ended there, its work not wanted
	ToolClosed   ToolState = "closed"   // closed in a tool that doesn't say why
	ToolGone     ToolState = "gone"     // deleted, or moved away
	ToolUnread   ToolState = "unread"   // the tool can't be asked now
)

// toolOrder is which state counts when two connected tools answer for the
// same ref: first the one that still has the task, and "gone" only when no
// tool has it and none failed to answer.
var toolOrder = []ToolState{ToolOpen, ToolCanceled, ToolClosed, ToolDone, ToolUnread, ToolGone}

// ToolTask is a task as its tool has it now.
type ToolTask struct {
	Ref string
	// Tool is the tool's name for people ("" when no tool has it).
	Tool  string
	State ToolState
}

// Ended says whether the work on t must stop: canceled, deleted, or closed
// in a tool that doesn't say why. A task finished in its tool isn't, and
// neither is one whose tool can't be asked.
func (t ToolTask) Ended() bool {
	return t.State == ToolCanceled || t.State == ToolClosed || t.State == ToolGone
}

// Why says in one sentence why t's work stops, or why it can't be told; ""
// for a task that is open, finished, or of no tool.
func (t ToolTask) Why() string {
	switch t.State {
	case ToolCanceled:
		return t.Ref + " was canceled in " + t.Tool + "."
	case ToolClosed:
		return t.Ref + " was closed in " + t.Tool + "."
	case ToolGone:
		return t.Ref + " isn't in " + t.Tool + " any more."
	case ToolUnread:
		return "Mergepace can't read " + t.Ref + " in " + t.Tool + " right now, so it can't tell whether it was canceled."
	}
	return ""
}

// toolWait bounds one look at a task in its tools, so an agent's call never
// hangs on a tool that doesn't answer.
const toolWait = 8 * time.Second

// titled is a TaskSource with a name for people.
type titled interface{ Title() string }

// titleOf is s's name for people.
func titleOf(s TaskSource) string {
	if t, ok := s.(titled); ok {
		return t.Title()
	}
	return s.Name()
}

// ToolTask asks the connected tools whether ref is still to do. It costs no
// read for a ref no tool owns ("#12").
func (r *Router) ToolTask(ctx context.Context, repo, ref string) ToolTask {
	ctx, cancel := context.WithTimeout(ctx, toolWait)
	defer cancel()
	best := ToolTask{Ref: ref}
	for _, s := range r.TaskSources {
		rs, ok := s.(RefStater)
		if _, tool := s.(ConnectedSource); !ok || !tool || !s.Owns(ref) {
			continue
		}
		st, err := rs.RefState(ctx, repo, ref)
		if errors.Is(err, ErrRefNotHere) {
			continue
		}
		now := ToolTask{Ref: ref, Tool: titleOf(s), State: toolState(st, err)}
		if now.State == ToolUnread {
			r.logger().Warn("a task couldn't be read in its task tool; nothing is taken as canceled", "repo", repo, "source", s.Name(), "err", err)
		}
		if best.State == ToolNone || slices.Index(toolOrder, now.State) < slices.Index(toolOrder, best.State) {
			best = now
		}
	}
	return best
}

// toolState is RefState's answer as a ToolState. What it doesn't know counts
// as unread.
func toolState(st string, err error) ToolState {
	switch {
	case errors.Is(err, ErrRefMissing):
		return ToolGone
	case err != nil:
		return ToolUnread
	case st == RefOpen:
		return ToolOpen
	case st == RefClosed:
		return ToolDone
	case st == RefCanceled:
		return ToolCanceled
	case st == RefClosedUnsaid:
		return ToolClosed
	}
	return ToolUnread
}

// EndToolTask is ToolTask that also ends the claims on ref when its work
// must stop (Ended), so their agents are told to stop (lease.EndTaskClosed),
// as for an issue closed on the code host.
func (r *Router) EndToolTask(ctx context.Context, repo, ref string) ToolTask {
	t := r.ToolTask(ctx, repo, ref)
	if !t.Ended() {
		return t
	}
	n, err := r.Leases.ReleaseTaskEnded(repo, ref, "released", lease.EndTaskClosed)
	switch {
	case err != nil:
		r.logger().Warn("couldn't end the claims on a task that ended in its task tool; the next call tries again", "repo", repo, "task", ref, "err", err)
	case n > 0:
		r.logger().Info("claim released: its task ended in its task tool", "repo", repo, "task", ref, "state", t.State)
	}
	return t
}

// endHeld looks at the tasks agent (as holder) holds in their tools, ends
// the claims of those whose work must stop, and says so in a sentence each.
// Claims that can't be read are left to the call that follows.
func (r *Router) endHeld(ctx context.Context, repo, agent, holder string) string {
	if r.newToolChecks() == nil {
		return "" // no connected tool: the claims needn't be read
	}
	active, err := r.Leases.ReadActive(repo, r.now())
	if err != nil {
		return ""
	}
	var said []string
	for _, l := range active {
		if mine(l, agent, holder) {
			if t := r.EndToolTask(ctx, repo, l.Task); t.Ended() {
				said = append(said, t.Why()+" Stop working on it.")
			}
		}
	}
	return strings.Join(said, " ")
}

// claimEndedInTool answers claim_task for a task the agent doesn't hold that
// isn't to do any more in its tool. fix says the agent has an open pull
// request for it: a fix to that goes on while the tool can't be read, and
// when the task is finished.
func (r *Router) claimEndedInTool(ctx context.Context, repo, task string, paths []string, fix bool) (Result, bool) {
	t := r.ToolTask(ctx, repo, task)
	why := ""
	switch {
	case t.Ended():
		why = t.Why() + " It isn't handed out. Pick another task."
	case t.State == ToolDone && !fix:
		why = t.Ref + " is finished in " + t.Tool + ", so it isn't handed out. Pick another task."
	case t.State == ToolUnread && !fix:
		why = t.Why() + " Try again in a minute."
	default:
		return Result{}, false
	}
	return Result{Status: Wait, Reason: why, Task: &Task{Ref: task, Paths: paths}}, true
}

// toolChecks is what one next_task found out about tasks in their tools: a
// task of a connected tool goes out only once its tool says, now, that it is
// still to do, since the list it came from may be a minute old. The nil one
// asks for no check.
type toolChecks struct {
	tools map[string]bool // the connected tools' names
	ok    map[string]bool // refs that may go out
	out   map[string]bool // refs that may not
	down  map[string]string
	reads int
}

// toolCheckDue is pick's answer when ref must be looked at in its tool
// first, outside the repository's lock.
type toolCheckDue struct{ task Task }

func (toolCheckDue) Error() string { return "a task must be checked in its task tool first" }

// newToolChecks is the empty one for r, nil with no connected tool.
func (r *Router) newToolChecks() *toolChecks {
	var c *toolChecks
	for _, s := range r.TaskSources {
		if _, ok := s.(ConnectedSource); ok {
			if c == nil {
				c = &toolChecks{tools: map[string]bool{}, ok: map[string]bool{}, out: map[string]bool{}, down: map[string]string{}}
			}
			c.tools[s.Name()] = true
		}
	}
	return c
}

// look says whether t may go out (ok), must be passed over, or has to be
// looked at first (due).
func (c *toolChecks) look(t Task) (ok bool, due error) {
	switch {
	case c == nil || t.Number > 0 || !c.tools[t.SourceName] || c.ok[t.Ref]:
		return true, nil
	case c.out[t.Ref] || c.down[t.SourceName] != "":
		return false, nil
	}
	return false, toolCheckDue{t}
}

// check looks at t in its tool. Past maxTaskChecks reads that gave no task
// it gives up on the tool for this call, so one call never reads a whole
// list of canceled tasks.
func (c *toolChecks) check(ctx context.Context, r *Router, repo string, t Task) {
	got := r.ToolTask(ctx, repo, t.Ref)
	c.reads++
	switch {
	case got.State == ToolNone || got.State == ToolOpen:
		c.ok[t.Ref] = true
		return
	case got.State == ToolUnread:
		c.down[t.SourceName] = "Couldn't read " + t.Ref + " in " + got.Tool + " to check it is still wanted. Try again in a minute."
	case c.reads >= maxTaskChecks:
		c.down[t.SourceName] = "The last tasks checked in " + got.Tool + " were canceled, finished or deleted. Try again in a minute."
	}
	c.out[t.Ref] = true
}

// pickChecked is pick for tasks that may be a connected tool's: each is
// looked at in its tool, outside the lock, right before it goes out.
func (r *Router) pickChecked(ctx context.Context, c *toolChecks, repo, agent, holder string, snap *snapshot, tasks []Task, waits map[int]string, reserved []InFlight, checked func(int) bool, pulled bool, maxTier string, h *handOut) (Result, int, error) {
	for {
		res, recheck, err := r.pickAs(repo, agent, lease.By{Holder: holder, Program: ProgramFrom(ctx)}, snap, tasks, waits, reserved, checked, pulled, maxTier, h, c)
		var due toolCheckDue
		if errors.As(err, &due) {
			c.check(ctx, r, repo, due.task)
			continue
		}
		if err == nil && recheck == 0 && res.Status != Assigned && c != nil && len(c.down) > 0 {
			for _, why := range c.down {
				res = Result{Status: Wait, Why: NoFreeTask, Reason: why, Skipped: res.Skipped}
			}
		}
		return res, recheck, err
	}
}
