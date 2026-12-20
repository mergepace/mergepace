package route

import (
	"context"
	"slices"
	"strings"

	"github.com/mergepace/mergepace/internal/match"
)

// The needs_person floor for the paths a claim names (#38). With ideas at
// decide, the floor holds a listed task whose Paths line could reach the
// files that steer agents, Mergepace or CI (needsperson.go); claim_task
// also names its own paths, under any ref. A claim whose own paths could
// reach those files (decided as for a task's Paths line: heldPath, on the
// files of the default branch, fail closed) is refused unless each such
// path sits inside the Paths line of the task it claims, and a person
// allowed that task (#310): a task that was never held doesn't let a claim
// name a new rules file inside its Paths line ("internal/sim/AGENTS.md"
// under "internal/sim/**"), since a rules file counts before it exists. A
// ref that isn't one of the ready tasks has no Paths line to sit inside, so
// such a claim under it is refused.

// claimPathsHeld is claim_task's refusal (ok true) when paths, claimed
// for task, could reach NeedsPersonFiles outside the Paths of t, the ready
// task with that ref (listed false: none). The caller has already
// refused a listed task held for a person, so a listed t here is allowed
// or was never held; a held path inside a task that was never held is
// refused all the same. The allows are read only when a held path sits
// inside t's Paths line, and count as none when they can't be read (fail
// closed).
func (r *Router) claimPathsHeld(ctx context.Context, repo, task string, paths []string, t Task, listed bool) (Result, bool) {
	tree := &rulesOnBranch{r: r, ctx: ctx, repo: repo}
	var outside, notAllowed []string
	allowRead, allowed := false, false
	for _, p := range paths {
		if !tree.heldPath(p) {
			continue
		}
		if !listed || t.PathsUnread != "" || !insidePaths(p, t.Paths) {
			outside = append(outside, strings.TrimSpace(p))
			continue
		}
		if !allowRead {
			allowRead = true
			allowed = allowedFor(t, r.allows(ctx, repo, []string{t.Ref}))
		}
		if !allowed {
			notAllowed = append(notAllowed, strings.TrimSpace(p))
		}
	}
	if len(outside) == 0 && len(notAllowed) == 0 {
		return Result{}, false
	}
	asked := Task{Ref: task, Paths: paths}
	reason := claimPathsReason(task, outside, listed)
	if len(outside) == 0 {
		reason = claimNotAllowedReason(task, notAllowed)
	}
	return Result{Status: Wait, Why: NoFreeTask, Task: &asked, Reason: reason}, true
}

// claimNotAllowedReason says why a claim's own paths inside its task's
// Paths line are refused: no person allowed that task.
func claimNotAllowedReason(task string, files []string) string {
	return "Not claimed: " + strings.Join(files, ", ") + " could change agent rules, .mergepace.yml or CI, and no person allowed " + task + " for it. A person with write access must name it in the task's Paths line and allow the task on the repository's Today page first. Claim without it, pick another task, or stop."
}

// claimPathsReason says why a claim's own paths are refused, and how a
// person can allow the work.
func claimPathsReason(task string, outside []string, listed bool) string {
	files := strings.Join(outside, ", ")
	if listed {
		return "Not claimed: " + files + " could change agent rules, .mergepace.yml or CI, and isn't in " + task + "'s Paths line. A person with write access must add it to the task's Paths line and allow the task on the repository's Today page first. Claim without it, pick another task, or stop."
	}
	return "Not claimed: " + files + " could change agent rules, .mergepace.yml or CI, and " + task + " isn't one of the ready tasks. A person with write access must write a task with it in the Paths line and allow it on the repository's Today page first. Claim without it, pick another task, or stop."
}

// listedTask is the task with ref in tasks.
func listedTask(tasks []Task, ref string) (Task, bool) {
	i := slices.IndexFunc(tasks, func(t Task) bool { return t.Ref == ref })
	if i < 0 {
		return Task{}, false
	}
	return tasks[i], true
}

// insidePaths reports whether every file the claimed entry c could reach
// is one a Paths entry reaches: c is one of them, sits under a plain one
// (a folder, "docs" or "docs/**"), or is a plain path one matches, or that
// sits in a folder one matches. Decided on the strict side, so an unsure
// answer refuses: case counts, and an entry with ".", "..", "\", a brace
// or a "[!" class is never inside.
func insidePaths(c string, paths []string) bool {
	c, ok := plainEntry(c)
	if !ok {
		return false
	}
	cGlob := strings.ContainsAny(c, "*?[")
	for _, q := range paths {
		q, ok := plainEntry(q)
		if !ok {
			continue
		}
		if c == q {
			return true
		}
		dir := strings.TrimSuffix(q, "/**")
		if !strings.ContainsAny(dir, "*?[") && strings.HasPrefix(c, dir+"/") {
			return true
		}
		if cGlob {
			continue
		}
		// A plain path: q matches it, or a folder it sits in.
		for p := c; p != ""; {
			if match.Glob(q, p) {
				return true
			}
			i := strings.LastIndex(p, "/")
			if i < 0 {
				break
			}
			p = p[:i]
		}
	}
	return false
}

// plainEntry is p tidied for insidePaths (a leading "./" and a trailing
// "/" dropped); ok false when it is empty or has a part read differently
// by different tools or one that leaves its folder ("." or "..").
func plainEntry(p string) (string, bool) {
	p = strings.TrimSpace(p)
	for strings.HasPrefix(p, "./") {
		p = strings.TrimPrefix(p, "./")
	}
	p = strings.TrimSuffix(p, "/")
	if p == "" || unreadableEntry(p) || strings.HasPrefix(p, "/") {
		return "", false
	}
	for _, s := range strings.Split(p, "/") {
		if s == "" || s == "." || s == ".." {
			return "", false
		}
	}
	return p, true
}
