package route

import (
	"context"
	"slices"
	"sync"

	"github.com/mergepace/mergepace/internal/match"
)

// The files a claim_task names for itself (#1824). A claim of a task on the
// list gets the files its Paths line covers, as next_task would give them;
// any other file it names goes through add_files' rule (askPerson): an
// agent-rules or CI file, or a risky file the Paths line doesn't allow, is
// left out of the claim and named in the answer, as add_files names it, so
// a claim never gets a file add_files would ask a person about. A claim of
// a ref that isn't on the list, or of a task with no Paths line (nothing to
// compare with: its claim names its files), keeps every file it names, as
// before. When
// the list can't be read, nothing can be told, so every file goes through
// the rule (fail closed). A claim already held is renewed with its own
// files, so none of this applies to it.

// claimFiles splits paths, named by a new claim of task, into the files the
// claim gets (give) and those only a person can add to it (ask). The list
// is the one every claim reads (readTaskLists: remembered for a short while,
// and one read shared by callers asking at the same moment).
func (r *Router) claimFiles(ctx context.Context, repo, task string, paths []string) (give, ask []string) {
	tasks, held, _, err := r.readTaskLists(ctx, repo, false)
	var t Task
	listed := true
	if err != nil {
		r.logger().Warn("route: couldn't read the tasks; a claim's risky files still need a person", "repo", repo, "task", task, "err", err)
	} else {
		t, listed = listedTask(slices.Concat(tasks, held), task)
	}
	if !listed || (err == nil && len(t.Paths) == 0) {
		return paths, nil
	}
	risky := r.riskyPaths(ctx, repo)
	line := sync.OnceValues(func() ([]string, bool) {
		if err != nil {
			return nil, false
		}
		return r.taskPathsLine(ctx, repo, task)
	})
	for _, p := range paths {
		if slices.Contains(t.Paths, p) || match.Any(t.Paths, p) {
			give = append(give, p)
			continue
		}
		if a, _ := askPerson(p, risky, line); a {
			ask = append(ask, p)
			continue
		}
		give = append(give, p)
	}
	return give, ask
}

// claimAsksPerson is claim_task's answer when every file it named is one
// only a person can add (claimFiles): nothing is claimed.
func claimAsksPerson(task string, ask []string) Result {
	asked := Task{Ref: task, Paths: ask}
	return Result{Status: Wait, Why: NoFreeTask, Task: &asked,
		Reason: "Not claimed: no file you sent can be claimed without a person. " + addReason(nil, nil, ask, nil) + " Or claim " + task + " without files to get its Paths line."}
}
