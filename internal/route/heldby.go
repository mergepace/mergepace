package route

import (
	"context"
	"fmt"
	"strings"
)

// A task someone already has on its source's side counts as taken (UI
// design, new work item 6): a GitHub issue assigned to anyone, or carrying
// one of agents.labels, the way some agents are started by a person on the
// git host (assigning them an issue, or a label). Such a task is never
// handed out (readTaskLists keeps it apart), claim_task answers who has it
// (claimHeld), and the board lists it with who has it (Status.Taken).

// TakenTask is a ready task someone has on its source's side, for the
// board: held by an account (an assignee) or a label.
type TakenTask struct {
	Task  string `json:"task"` // "#12"
	Title string `json:"title,omitempty"`
	// HeldBy is the assignee's login, or the label when Label is true.
	HeldBy string `json:"held_by"`
	Label  bool   `json:"label,omitempty"`
}

// MaxTaken is the most tasks Status.Taken lists.
const MaxTaken = 50

// heldWords is who holds t, in plain words: "octocat", or "the "my-agent"
// label".
func heldWords(t Task) string {
	if t.heldByLabel {
		return fmt.Sprintf("the %q label", t.heldBy)
	}
	return t.heldBy
}

// takenTasks lists repo's ready tasks someone has on their source's side,
// from the task list cached within the task cache time (next_task, the
// queue and the pages read it), at most MaxTaken. It never calls a task
// source, so the board costs no read of its own; nil when no list is
// cached.
func (r *Router) takenTasks(repo string) []TakenTask {
	r.mu.Lock()
	defer r.mu.Unlock()
	c, found := r.tasks[strings.ToLower(repo)]
	if !found || r.now().Sub(c.at) >= r.taskTTL() || len(c.held) == 0 {
		return nil
	}
	out := make([]TakenTask, 0, min(len(c.held), MaxTaken))
	for _, t := range c.held {
		if len(out) == MaxTaken {
			break
		}
		out = append(out, TakenTask{Task: t.Ref, Title: t.Title, HeldBy: t.heldBy, Label: t.heldByLabel})
	}
	return out
}

// claimHeld answers a new claim on task when someone has it on its
// source's side (held true): a conflict naming who. When the task list
// can't be read, a task a source owns can't be checked, so the answer is to
// wait (fail closed). A task no source owns (a pull request's branch) is
// never held.
func (r *Router) claimHeld(ctx context.Context, repo, task string, paths []string) (Result, bool) {
	cfg, err := r.cfg(repo)
	if err != nil {
		return Result{}, false // the caller already refused on this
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
	_, held, _, err := r.readTaskLists(ctx, repo, false)
	if err != nil {
		t := Task{Ref: task, Paths: paths}
		return Result{Status: Wait,
			Reason: fmt.Sprintf("Couldn't read the tasks, so %s can't be checked for someone who already has it. Try again in a minute; if it keeps happening, check Mergepace can read the repository's issues.", task),
			Task:   &t}, true
	}
	for _, h := range held {
		if !strings.EqualFold(h.Ref, task) {
			continue
		}
		return heldOnSource(task, paths, h), true
	}
	return Result{}, false
}

// heldOnSource is the answer to a claim on a task h someone has on its
// source's side, like a claim another agent holds (heldByAnother).
func heldOnSource(task string, paths []string, h Task) Result {
	t := Task{Ref: task, Paths: paths}
	how := "it is assigned to " + h.heldBy
	if h.heldByLabel {
		how = "it carries the " + fmt.Sprintf("%q", h.heldBy) + " label, which starts another agent"
	}
	return Result{Status: Conflict,
		Reason: fmt.Sprintf("Another agent or a person has this task: %s, so it is held by %s. Pick another task; it is handed out again once that is removed.", how, heldWords(h)),
		Task:   &t, Skipped: []Skip{{Task: task, With: "held by " + heldWords(h)}}}
}
