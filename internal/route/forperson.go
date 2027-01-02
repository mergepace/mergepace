package route

import (
	"context"
	"strings"

	"github.com/mergepace/mergepace/internal/route/sources/taskhelp"
)

// For: a person (#1985). A task whose text has the line "For: a person" may
// change, but only a person does it: next_task never hands it out, a start's
// claim_task is refused, and it isn't counted as free work. A person's own
// hand-guided session (HandGuided) may claim it. The line only holds work
// back: it allows nothing, so a task that needs an Allow still needs it.
// The name a session gives itself is a way to direct work, not a safety
// check: the Allow and the merge rules stay the safety.

// ForPersonWaits is a held task's Queued.WaitsFor ("Waits for a person to
// do it"): its text says only a person does it.
const ForPersonWaits = "a person to do it"

// ParseForPerson says whether body has a "For: a person" line of its own,
// outside code blocks (taskhelp.ParseForPerson).
func ParseForPerson(body string) bool { return taskhelp.ParseForPerson(body) }

// ForPerson says t's text asks for a person to do it.
func (t Task) ForPerson() bool { return t.forPerson }

// forPersonSkip is t's Skip when it is held as a task only a person does.
func forPersonSkip(t Task) Skip {
	return Skip{Task: t.Ref, With: "its text says a person does it (For: a person)"}
}

// forPersonReason is claim_task's answer for t when only a person does it.
func forPersonReason(t Task) string {
	return t.Ref + " isn't handed out: its text says only a person does it (a line \"For: a person\"). Pick another task, or stop. A person's own session can claim it."
}

// claimForPerson is claim_task's refusal (ok true) for task when its text
// says only a person does it and agent isn't a person's own hand-guided
// session.
func (r *Router) claimForPerson(ctx context.Context, repo, agent, task string) (Result, bool) {
	if HandGuided(agent) {
		return Result{}, false
	}
	cfg, err := r.cfg(repo)
	if err != nil {
		return Result{}, false
	}
	owned := false
	for _, src := range r.sources(repo, cfg) {
		if src.Owns(task) {
			owned = true
			break
		}
	}
	if !owned {
		return Result{}, false
	}
	asked := Task{Ref: task}
	// The cached list answers first; a task it doesn't hold (opened since)
	// is looked for on a fresh read. When the tasks can't be read, the
	// checks after this one answer as they do for every other hold.
	tasks, _, err := r.readTasks(ctx, repo, false)
	if err == nil {
		if _, listed := listedTask(tasks, task); !listed {
			tasks, _, err = r.readTasks(ctx, repo, true)
		}
	}
	if err != nil {
		r.logger().Warn("route: the tasks can't be read to check a claim isn't for a person", "repo", repo, "task", task, "err", err)
		return Result{}, false
	}
	for _, t := range tasks {
		if strings.EqualFold(t.Ref, task) && t.forPerson {
			return Result{Status: Wait, Why: NoFreeTask, Reason: forPersonReason(t), Task: &asked,
				Skipped: []Skip{forPersonSkip(t)}}, true
		}
	}
	return Result{}, false
}

// ForPersonTasks lists, in lower case, the repository's tasks whose text
// says "For: a person" (#1986): the dispatcher starts no builder to fix the
// pull request of one. Tasks someone already holds on the git host are
// included. unread is true when the tasks can't be read (the caller holds
// back, fail closed). It reads the router's shared task list, as Asked does.
func (r *Router) ForPersonTasks(ctx context.Context, repo string) (refs map[string]bool, unread bool) {
	tasks, held, _, err := r.readTaskLists(ctx, repo, false)
	if err != nil {
		r.logger().Warn("route: the tasks can't be read to tell which are for a person", "repo", repo, "err", err)
		return nil, true
	}
	for _, t := range append(tasks, held...) {
		if t.forPerson {
			if refs == nil {
				refs = map[string]bool{}
			}
			refs[strings.ToLower(t.Ref)] = true
		}
	}
	return refs, false
}
