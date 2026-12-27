package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/savework"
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

// Saved work (docs/design/resume/README.md, section 1; #1471). While
// save_work is on, the answer that hands out a task also names the claim's
// saved branch and the files it may save (savedPart), which the saving
// script reads (internal/savework). The branch is deleted when the task's
// pull request merges or its issue closes (cleanSavedBranches, from the
// webhook), and otherwise savework.KeepBranch after its last push
// (savedBranchesJob). It is never work handed in: a hand-off from it is
// refused (handoffBranchOK), and a pull request someone opens from it gets
// no reviewer and no merge check, and never merges (errSavedBranch).

// savedPart is what a hand-out's answer says about saving the claim's work:
// nothing while saving is off.
type savedPart struct {
	// SavedBranch is where the saving script pushes the run's edits.
	SavedBranch string `json:"saved_branch,omitempty"`
	// SavePaths are the files it may save: the claim's.
	SavePaths []string `json:"save_paths,omitempty"`
}

// savedBranchLine tells an agent whose claim has a saved branch what it is.
const savedBranchLine = "A script saves your unfinished edits to saved_branch as you go: never push to it or open a pull request from it."

// told is instructions with savedBranchLine, when there is a saved branch.
func (p savedPart) told(instructions string) string {
	if p.SavedBranch == "" {
		return instructions
	}
	return strings.TrimSpace(instructions + " " + savedBranchLine)
}

// savedWork is res's savedPart. A claim gets a saved branch only while
// save_work is on for repo and Mergepace can delete it later: on the main
// code host, with the branch remembered in the database before it is named.
// Anything else, or anything that can't be read, saves nothing (fail
// closed).
func (s *Server) savedWork(ctx context.Context, repo string, res route.Result) savedPart {
	if res.Status != route.Assigned || res.Task == nil || res.Lease == nil || len(res.Lease.Paths) == 0 ||
		s.BranchPushes == nil || s.revertHost() == nil || sourceElsewhere(s.Router, repo) != nil {
		return savedPart{}
	}
	read := func() (*levelsRead, error) { return s.readLevels(ctx, repo, s.readRepoID(ctx, repo)) }
	if !onAtLevels(s.Router, repo, s.Settings != nil, read, config.Config.SaveWorkIn, levels.SaveWorkOn) {
		return savedPart{}
	}
	l := res.Lease
	b, err := s.savedBranches().Name(ctx, repo, res.Task.Ref, l.ID, l.Granted, s.Now())
	if err != nil {
		s.Log.Warn("saved work: couldn't remember the claim's saved branch, so none is named", "repo", repo, "task", res.Task.Ref, "err", err)
		return savedPart{}
	}
	return savedPart{SavedBranch: b, SavePaths: l.Paths}
}

// savedBranches names saved branches and deletes them on the code host.
func (s *Server) savedBranches() savework.Cleaner {
	return savework.Cleaner{Pushes: s.BranchPushes, Delete: func(ctx context.Context, repo, branch string) error {
		h := s.revertHost()
		if h == nil || sourceElsewhere(s.Router, repo) != nil {
			return codehost.ErrUnsupported
		}
		id, err := s.checkRepoID(ctx, repo, false)
		if err != nil {
			return err
		}
		return h.DeleteBranch(ctx, id, branch)
	}}
}

// fromSavedBranch reports whether a pull request of repo from headRepo's
// branch was opened from one of repo's saved branches. A fork's branch isn't
// one, whatever its name.
func fromSavedBranch(repo, headRepo, branch string) bool {
	return strings.EqualFold(headRepo, repo) && savework.Named(branch)
}

// cleanSavedBranches deletes the saved branches of repo's tasks, whose pull
// request merged or whose issue closed, in the background: the webhook
// doesn't wait for the host. What fails is left to savedBranchesJob.
func (s *Server) cleanSavedBranches(repo string, tasks []string) {
	if s.BranchPushes == nil || len(tasks) == 0 {
		return
	}
	s.goBackground("a finished task's saved branches", func() {
		ctx, cancel := context.WithTimeout(context.Background(), changeTimeout)
		defer cancel()
		if err := s.savedBranches().Clean(ctx, repo, tasks, s.Now()); err != nil {
			s.Log.Warn("saved work: couldn't delete a finished task's saved branches; it is tried again later", "repo", repo, "err", err)
		}
	})
}

// savedBranchesEvery is how often old saved branches are looked for, and
// savedBranchesNext when there were more than one look deletes.
const savedBranchesEvery, savedBranchesNext = time.Hour, time.Minute

// savedBranchesJob is the server-wide job that deletes saved branches
// savework.KeepBranch after their last push, whatever save_work is by then.
func savedBranchesJob(s *Server) duework.Job {
	return duework.Job{Name: "saved-branches", Loop: true, Run: func(ctx context.Context, _ string, now time.Time) (time.Time, error) {
		more, err := s.savedBranches().Sweep(ctx, now)
		if err != nil {
			s.Log.Warn("saved work: couldn't delete every old saved branch; it is tried again later", "err", err)
		}
		if more {
			return now.Add(savedBranchesNext), nil
		}
		return now.Add(savedBranchesEvery), nil
	}}
}
