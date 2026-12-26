package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// Pending hand-offs (#6256, part 2 of #6213). A builder that pushed its
// work but couldn't open the pull request gives its claim back with
// pushed_branch (release_claim, POST /api/v1/release). Mergepace saves the
// branch with the task before the claim ends (route.Router.SaveHandoff),
// so the task's files stay held and the task is handed out only to finish
// that branch: next_task and claim_task answer with continue_branch, and
// their instructions start with continueLine. The branch must be the one
// Mergepace named for the task, or a numbered one after it
// (<branch>-2, -3, …): anything else is refused and the claim is kept
// (fail closed). The why sent with it is one line of plain text, kept as
// data.

// releaseProblem is what is wrong with a release's reason, why and
// pushed_branch, in words that say what to send instead (the same rules
// for the API and the connector), or "".
func releaseProblem(reason, why, branch string) string {
	switch {
	case branch != "" && reason != "":
		return "Send pushed_branch or a reason (" + route.NoDocsNeeded + " or " + alreadydone.Reason + "), not both."
	case branch != "" && pushedBranchProblem(branch) != "":
		return pushedBranchProblem(branch)
	case reason != "" && reason != route.NoDocsNeeded && reason != alreadydone.Reason:
		return fmt.Sprintf("The reasons are %q, for a docs task whose docs need no change, and %q, for a task whose Done when already holds (with why and proof). Leave reason out otherwise.", route.NoDocsNeeded, alreadydone.Reason)
	case whyProblem(why):
		return fmt.Sprintf("Send why as one line of plain text, at most %d characters, or leave it out.", route.MaxCloseWhy)
	}
	return ""
}

// whyProblem says whether why, a release's one line (with a reason, a
// pushed_branch, or alone on any give-back, #6491), isn't one line of
// plain text of at most route.MaxCloseWhy characters. Empty is fine.
func whyProblem(why string) bool {
	return len([]rune(why)) > route.MaxCloseWhy || !route.PlainText(why) || strings.ContainsAny(why, "\r\n")
}

// pushedBranchProblem says what is wrong with branch as a branch name, or "".
func pushedBranchProblem(branch string) string {
	if len(branch) > route.MaxHandoffBranch || !route.PlainText(branch) {
		return fmt.Sprintf("Send pushed_branch as the branch name you pushed, at most %d characters of plain text.", route.MaxHandoffBranch)
	}
	if why := config.BranchNameProblem(branch); why != "" {
		return "pushed_branch isn't a branch name (" + why + "). Send the branch you pushed the work to."
	}
	return ""
}

// errHandoffBranch: the pushed branch isn't one Mergepace named for the
// task.
var errHandoffBranch = errors.New("not this task's branch")

// saveHandoff saves that l's task's work is on branch, before l is given
// back. A branch that isn't the task's (handoffBranchOK), a fix-main
// claim, a server that keeps no hand-offs and a save that fails are
// refused: the claim is kept, and msg says what to do (code is the API's
// status).
func (s *Server) saveHandoff(ctx context.Context, l lease.Lease, branch, why string) (code int, msg string) {
	if l.Task == route.FixMainRef {
		// A push-only run's fix (#6510): Mergepace opens its pull request.
		return s.saveFixMainHandoff(ctx, l, branch)
	}
	if l.Task == "" {
		return http.StatusUnprocessableEntity, "pushed_branch is for a task's work; leave it out for this claim. Your claim is kept."
	}
	want, title, ok := s.handoffBranchOK(ctx, l, branch)
	if !ok {
		if want == "" {
			return http.StatusUnprocessableEntity, "Mergepace can't tell which branch task " + l.Task + " may use just now, so " + branch +
				" isn't saved. Your claim is kept: ask for the task again (claim_task) to see its branch, then give the claim back with it."
		}
		return http.StatusUnprocessableEntity, "pushed_branch must be the branch Mergepace named for task " + l.Task + " (" + want +
			", or " + want + "-2, -3 and so on). Your claim is kept: send that branch, or leave pushed_branch out."
	}
	err := s.Router.SaveHandoff(ctx, l, branch, why)
	switch {
	case errors.Is(err, route.ErrNoHandoffs):
		return http.StatusUnprocessableEntity, err.Error() + " Your claim is kept."
	case err != nil:
		s.Log.Warn("couldn't save a pushed branch", "repo", l.Repo, "task", l.Task, "err", err)
		return http.StatusServiceUnavailable, "Couldn't save the pushed branch just now. Your claim is kept: try again in a minute."
	}
	// With handoff.open_pull_request on, Mergepace opens the pull request
	// itself (handoff_open.go).
	s.handoffSaved(l.Repo, route.Handoff{Task: l.Task, Branch: branch, Agent: l.Agent}, title)
	return http.StatusOK, ""
}

// handoffBranchOK says whether branch is one l's task may use: the branch
// Mergepace names for it (from the task as the cached list has it, with
// its own Paths or the claim's, under the repository's naming) or a
// numbered one after it, <branch>-2 up to the most taskBranch passes over.
// want is the branch named, "" when the task isn't in the cached list:
// then nothing is allowed (fail closed); title is the task's title.
func (s *Server) handoffBranchOK(ctx context.Context, l lease.Lease, branch string) (want, title string, ok bool) {
	t, found := s.Router.HandedOutTask(l.Repo, l.Task)
	if !found {
		return "", "", false
	}
	n := s.namingAt(ctx, l.Repo, s.readRepoID(ctx, l.Repo))
	named, _ := n.Suggest(t.Ref, t.Title, t.Paths, t.Labels(), t.Tier)
	withClaim, _ := n.Suggest(t.Ref, t.Title, l.Paths, t.Labels(), t.Tier)
	for _, base := range []string{named, withClaim} {
		if branch == base {
			return named, t.Title, true
		}
		if k, cut := strings.CutPrefix(branch, base+"-"); cut {
			if i, err := strconv.Atoi(k); err == nil && strconv.Itoa(i) == k && i >= 2 && i <= maxBranchTries+1 {
				return named, t.Title, true
			}
		}
	}
	return named, t.Title, false
}

// continueLine is the instruction a hand-out continuing a pushed branch
// starts with.
func continueLine(branch string) string {
	return "Finish the work on branch " + branch + " and open the pull request from it; don't build it again."
}

// handoutInstructions is s.instructions for res. When res continues a
// pushed branch they start with continueLine, and name that branch where
// they would name another.
func (s *Server) handoutInstructions(repo string, res route.Result) string {
	in := s.instructions(repo, res)
	if res.Status != route.Assigned || res.ContinueBranch == "" {
		return in
	}
	if b := s.branchOf(repo, res); b != "" && b != res.ContinueBranch {
		in = strings.ReplaceAll(in, "branch named "+b, "branch named "+res.ContinueBranch)
	}
	if in == "" {
		return continueLine(res.ContinueBranch)
	}
	return continueLine(res.ContinueBranch) + " " + in
}

// handoutBranch is the branch res's answer names: the pushed branch it
// continues, or the one branchOf names.
func (s *Server) handoutBranch(repo string, res route.Result) string {
	if res.Status == route.Assigned && res.ContinueBranch != "" {
		return res.ContinueBranch
	}
	return s.branchOf(repo, res)
}
