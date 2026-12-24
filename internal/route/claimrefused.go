package route

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/launcher"
)

// StartClaim is what Claim answered a run Mergepace started (#3481):
// Granted, or refused because the open pull request HeldBy holds File, or
// because main is broken (MainBroken), or because another agent's claim on
// task HeldClaim holds File, or because the task asked for is held for a
// person (HeldPerson: its Paths line needs a person's allow on Today, or
// can't be read, #4393; or it was edited after it was labelled by someone
// without write access, #5319), or because the pace target was reached
// (HeldPace, #816: the run was told to wait, so it claimed nothing through
// no fault of its own). Only Mergepace's own answer fills it, never
// anything the run wrote.
type StartClaim struct {
	Granted    bool
	HeldBy     int
	File       string
	MainBroken bool
	HeldClaim  string
	HeldPerson bool
	HeldPace   bool
}

// startClaimOf is what res, Claim's answer, says for the start's record,
// and whether it is worth recording: a grant, a refusal for files an open
// pull request or another agent's claim holds, one for a broken main, one
// for a task held for a person, or one for the pace target (#816). Every
// other answer (a question, the usage limits, a task that couldn't be
// read …) isn't recorded, so the start counts as before.
func startClaimOf(res Result) (StartClaim, bool) {
	switch {
	case res.Status == Assigned && res.Lease != nil:
		return StartClaim{Granted: true}, true
	case res.Status == Wait && res.Why == MainBroken:
		return StartClaim{MainBroken: true}, true
	case res.Status == Wait && res.Why == PaceReached:
		return StartClaim{HeldPace: true}, true
	case res.Status == Wait && res.Why == NoFreeTask:
		for _, s := range res.Skipped {
			if s.Kind == SkipNeedsPerson || s.Kind == SkipEditedAfterLabel {
				return StartClaim{HeldPerson: true}, true
			}
		}
	case res.Status == Conflict:
		for _, s := range res.Skipped {
			if s.Kind != SkipFiles || len(s.Blockers) == 0 {
				continue
			}
			var c StartClaim
			// An open pull request is named "PR #N" (InFlight.Source),
			// its blocker "#N"; a claim is named "<agent> on <task>", its
			// blocker its task.
			if n, ok := strings.CutPrefix(s.With, "PR #"); ok {
				pr, err := strconv.Atoi(n)
				if err != nil || pr <= 0 || "#"+n != s.Blockers[0] {
					continue
				}
				c.HeldBy = pr
			} else if task := s.Blockers[0]; task != "" && strings.HasSuffix(s.With, " on "+task) {
				c.HeldClaim = task
			} else {
				continue
			}
			if len(s.Conflicts) > 0 {
				// "a ↔ b" pairs a file asked for with the test (or code)
				// file held: the one asked for comes first.
				c.File, _, _ = strings.Cut(s.Conflicts[0], " ↔ ")
			}
			return c, true
		}
	}
	return StartClaim{}, false
}

// HeldForPerson reports which of refs, repo's tasks, are held for a person
// now (needsperson.go: allowed on Today, or their Paths line corrected,
// releases them; editedafterlabel.go: labelled again by a maintainer), from the cached task list: no read of the code host
// unless that list is stale. A ref that isn't an open task isn't held.
// Keys are lower case. The dispatcher asks only for the tasks of the pull
// requests it may start a fixer for (#4393).
func (r *Router) HeldForPerson(ctx context.Context, repo string, refs []string) (map[string]bool, error) {
	if len(refs) == 0 {
		return map[string]bool{}, nil
	}
	cfg, err := r.cfg(repo)
	if err != nil {
		return nil, err
	}
	tasks, err := r.openTasks(ctx, repo)
	if err != nil {
		return nil, hostErr(err)
	}
	want := make(map[string]bool, len(refs))
	for _, ref := range refs {
		want[strings.ToLower(ref)] = true
	}
	var asked []Task
	for _, t := range tasks {
		if want[strings.ToLower(t.Ref)] {
			asked = append(asked, t)
		}
	}
	out := map[string]bool{}
	for _, t := range r.markEdited(ctx, repo, r.markNeedsPerson(ctx, repo, cfg, asked)) {
		if t.needsPerson || t.edited != nil {
			out[strings.ToLower(t.Ref)] = true
		}
	}
	return out, nil
}

// noteStartClaim records res on the start whose ID ends agent's name, for
// the caller's holder (NoteStartClaim). Nothing is recorded for an agent
// without a start ID, without a holder, or with no NoteStartClaim set.
func (r *Router) noteStartClaim(ctx context.Context, repo, agent, task string, res Result) {
	if r.NoteStartClaim == nil || task == FixMainRef {
		return
	}
	holder := HolderFrom(ctx)
	if holder == "" {
		return
	}
	_, id, ok := launcher.StartIDFromAgent(agent)
	if !ok {
		return
	}
	c, ok := startClaimOf(res)
	if !ok {
		return
	}
	for _, t := range r.startTasks(repo, agent, task) {
		r.NoteStartClaim(ctx, repo, id, holder, t, c)
	}
}

// startTasks are the task names a start could carry for a claim on task:
// task itself and, when task is the branch of the claimer's own open pull
// request, the issues that pull request says it closes or is part of (#5040).
// The dispatcher starts a fixer for a "Part of #N" pull request with task
// "#N", while the builder claims the branch name; recording the refusal only
// under the branch name left the start unmarked, so a fixer started again
// every run. Read from the last snapshot: no call to the code host.
func (r *Router) startTasks(repo, agent, task string) []string {
	out := []string{task}
	r.mu.Lock()
	snap := r.last[strings.ToLower(repo)]
	r.mu.Unlock()
	if snap == nil {
		return out
	}
	for _, f := range snap.inFlight {
		if f.Branch != task || !mayBeOwn(snap, f, agent) {
			continue
		}
		for _, n := range slices.Concat(f.closes, f.partOf) {
			if ref := "#" + strconv.Itoa(n); !slices.Contains(out, ref) {
				out = append(out, ref)
			}
		}
	}
	return out
}
