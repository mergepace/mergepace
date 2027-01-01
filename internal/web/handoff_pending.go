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
	"github.com/mergepace/mergepace/internal/branchclean"
	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/duework"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/integration"
	"github.com/mergepace/mergepace/internal/interrupted"
	"github.com/mergepace/mergepace/internal/launcher"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/levels"
	"github.com/mergepace/mergepace/internal/prompts"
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
	// The names a claim handed out before the shorter branch names was told
	// stay accepted: a pushed branch is never refused for a naming change.
	old, _ := n.Legacy().Suggest(t.Ref, t.Title, t.Paths, t.Labels(), t.Tier)
	oldClaim, _ := n.Legacy().Suggest(t.Ref, t.Title, l.Paths, t.Labels(), t.Tier)
	for _, base := range []string{named, withClaim, old, oldClaim} {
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

// The resume note (docs/design/resume/README.md, section 4; #1473). The
// answer that hands out a task an earlier run left unfinished carries
// resume_note: where that run's work is and what it left. interrupted.Resume
// decides what it says from what the router knows (route.Result.Past) and
// what the code host has; prompts.ResumeText writes it.

// resumePart is what a hand-out's answer says of the run before.
type resumePart struct {
	// ResumeNote is the note, "" for a task no earlier run left unfinished.
	// Mergepace's own words come first, then a marked block of outside text.
	ResumeNote string `json:"resume_note,omitempty"`
	// ResumeStart is the start ID of the run that stopped last on the task,
	// "" when it isn't known: a worker that still has that run's folder goes
	// on in it (cmd/mergepace, work_resume.go; #1474).
	ResumeStart string `json:"resume_start,omitempty"`
}

// resumeLine starts the instructions of an answer with a resume note.
const resumeLine = "An earlier run left this task unfinished: read resume_note first and go on from its work."

// told is instructions with resumeLine first, when there is a note.
func (p resumePart) told(instructions string) string {
	if p.ResumeNote == "" {
		return instructions
	}
	return strings.TrimSpace(resumeLine + " " + instructions)
}

// resumeWait bounds the reads of one resume note: the answer waits for it.
const resumeWait = 10 * time.Second

// resumeHost is what the note reads from the code host (*github.Client is
// one).
type resumeHost interface {
	BranchRef(ctx context.Context, owner, name, branch string) (string, bool, error)
	CommitMessage(ctx context.Context, owner, name, sha string) (time.Time, string, error)
	CompareCommits(ctx context.Context, owner, name, base, head string) (github.Compare, error)
	CommitCI(ctx context.Context, owner, name, sha, skip string, skipApp int64) (github.CI, error)
}

// resumeOf is res's resumePart, for a claim whose own saved branch is saved.
func (s *Server) resumeOf(ctx context.Context, repo string, res route.Result, saved savedPart) resumePart {
	owner, name, ok := strings.Cut(repo, "/")
	host, can := s.changeHostOf().(resumeHost)
	if res.Status != route.Assigned || res.Past == nil {
		return resumePart{}
	}
	var part resumePart
	if res.Past.Stop != nil {
		part.ResumeStart = res.Past.Stop.Start
	}
	if !ok || !can || sourceElsewhere(s.Router, repo) != nil {
		return part
	}
	ctx, cancel := context.WithTimeout(ctx, resumeWait)
	defer cancel()
	past := *res.Past
	if s.BranchPushes != nil {
		list, err := savework.SavedFor(ctx, s.BranchPushes, repo, res.Task.Ref, saved.SavedBranch, s.Now())
		if err != nil {
			s.Log.Warn("resume note: couldn't read the task's saved branches; the note goes without them", "repo", repo, "task", res.Task.Ref, "err", err)
		}
		past.Saved = list
	}
	n := interrupted.Resume(ctx, &resumeReads{s: s, host: host, repo: repo, owner: owner, name: name}, past)
	part.ResumeNote = prompts.ResumeText(n, s.handoutBranch(repo, res))
	return part
}

// resumeReads is interrupted.Host for one repository.
type resumeReads struct {
	s                 *Server
	host              resumeHost
	repo, owner, name string
}

func (r *resumeReads) Branch(ctx context.Context, branch string) (string, bool, error) {
	return r.host.BranchRef(ctx, r.owner, r.name, branch)
}

func (r *resumeReads) Commit(ctx context.Context, sha string) (time.Time, string, error) {
	return r.host.CommitMessage(ctx, r.owner, r.name, sha)
}

func (r *resumeReads) Compare(ctx context.Context, base, head string) (interrupted.Diff, error) {
	c, err := r.host.CompareCommits(ctx, r.owner, r.name, base, head)
	return interrupted.Diff{Ahead: c.Status == "ahead", Files: c.Files, Cut: !c.FilesComplete}, err
}

// Checks is sha's CI, with the names of what failed, then the checks the
// builder reported on it, for a pull request.
func (r *resumeReads) Checks(ctx context.Context, sha string, pr int) ([]interrupted.Check, error) {
	ci, err := r.host.CommitCI(ctx, r.owner, r.name, sha, CheckName, r.s.appID())
	if err != nil {
		return nil, err
	}
	var out []interrupted.Check
	switch ci.State {
	case github.ChecksPassing:
		out = append(out, interrupted.Check{Name: "CI", Result: "passed"})
	case github.ChecksPending:
		out = append(out, interrupted.Check{Name: "CI", Result: "still running"})
	case github.ChecksFailing:
		for _, f := range ci.Failed {
			out = append(out, interrupted.Check{Name: f.Name, Result: "failed"})
		}
		if ci.FailedMore || ci.StatusFailed || len(ci.Failed) == 0 {
			out = append(out, interrupted.Check{Name: "CI", Result: "failed"})
		}
	case github.ChecksStopped:
		out = append(out, interrupted.Check{Name: "CI", Result: "stopped without a result"})
	}
	if pr <= 0 || r.s.AgentChecks == nil {
		return out, nil
	}
	reported, err := r.s.AgentChecks.AgentChecks(ctx, r.repo, pr, sha)
	for _, c := range reported {
		result := "failed"
		switch {
		case c.Skipped:
			result = "not run"
		case c.Passed:
			result = "passed"
		}
		out = append(out, interrupted.Check{Name: c.Name + " (reported by the builder)", Result: result})
	}
	return out, err
}

// errFindingsUnread: the review that asks for changes couldn't be read.
var errFindingsUnread = errors.New("the review couldn't be read")

// Findings is what the review asking for changes on pr's head asks for, as
// start_info's review_findings has it: none when the last decision on it
// says no changes are asked.
func (r *resumeReads) Findings(ctx context.Context, pr int) ([]string, error) {
	if ans, _, ok := r.s.keptDecision(r.repo, pr); ok && ans.changesKnown && !ans.changesAsked {
		return nil, nil
	}
	f := r.s.startFixFindings(ctx, launcher.Start{Role: launcher.RoleBuilder, Rule: string(dispatch.RuleChanges), Repo: r.repo, PR: pr})
	if f == nil || f.Note != fixFindingsNote {
		return nil, errFindingsUnread
	}
	var out []string
	if f.Body != "" {
		out = append(out, f.Reviewer+": "+f.Body)
	}
	for _, c := range f.Comments {
		out = append(out, fmt.Sprintf("%s:%d: %s", c.Path, c.Line, c.Text))
	}
	return out, nil
}

// Agents' leftover branches (#1647): the wiring of internal/branchclean.
// The logic is there; this file only hands it the code host, the facts
// Mergepace keeps and the setting in force.

// LeftoverJobName is the due-work job that looks at each repository's
// branches; keep it the same between versions (its saved rows).
const LeftoverJobName = "leftover branches"

// leftoverStore is the database's part for leftover branches
// (*store.DB). It is read from BranchPushes, the same database, so the
// Server needs no field of its own; without a database it is nil and
// nothing is looked at or deleted.
type leftoverStore interface {
	branchclean.Store
	LeftoverLook(ctx context.Context, repo string) (branchclean.Look, bool, error)
}

func (s *Server) leftovers() leftoverStore {
	st, _ := s.BranchPushes.(leftoverStore)
	return st
}

// LeftoverJob is the per-repository job that looks at repos' branches on
// the due-work schedule (never on a page view) and, where the setting is
// on, deletes agents' leftovers, a few each round. It follows each
// repository's pace: none while it is quiet (a visit or an event starts it
// again).
func (s *Server) LeftoverJob(repos func(context.Context) ([]string, error)) duework.Job {
	return duework.Job{Name: LeftoverJobName, Repos: repos, Loop: true, Run: func(ctx context.Context, repo string, now time.Time) (time.Time, error) {
		if s.leftovers() == nil {
			return time.Time{}, nil // no database: nothing to save a look in
		}
		if _, stopped := s.SetupPace(repo); stopped {
			return time.Time{}, nil
		}
		wait := s.leftoverWait(ctx, repo)
		if last := duework.LastRun(ctx); !last.IsZero() && now.Before(branchclean.Next(wait > 0, last)) {
			return branchclean.Next(wait > 0, last), nil // saved: a cold start doesn't look again
		}
		ctx = integration.WithPriority(integration.WithCaller(ctx, "leftover branches"), integration.Background)
		if _, err := s.leftoverSweeper(ctx, repo).Look(ctx, branchclean.Round{Repo: repo, RepoID: s.leftoverRepoID(ctx, repo), Pattern: s.leftoverPattern(ctx, repo), Wait: wait, Now: now}); err != nil && !errors.Is(err, branchclean.ErrNoHost) {
			s.Log.Warn("leftover branches: couldn't look at the branches; Mergepace tries again later, and deletes nothing it couldn't check", "repo", repo, "err", err)
		}
		return branchclean.Next(wait > 0, now), nil
	}}
}

// leftoverWait is the setting in force for repo: 0 (off) when it can't
// be read.
func (s *Server) leftoverWait(ctx context.Context, repo string) time.Duration {
	if s.Router == nil {
		return 0
	}
	cfg, err := s.Router.ConfigOf(repo)
	if err != nil {
		return 0
	}
	if s.Settings == nil {
		return config.LeftoverWait(cfg.LeftoverBranches)
	}
	lv, err := s.readLevels(ctx, repo, s.readRepoID(ctx, repo))
	switch {
	case err != nil:
		return 0
	case lv == nil:
		return config.LeftoverWait(cfg.LeftoverBranches)
	}
	return levels.LeftoverWait(lv.eff, cfg)
}

// leftoverPattern is repo's branch name pattern in force (namingAt).
func (s *Server) leftoverPattern(ctx context.Context, repo string) string {
	return s.namingAt(ctx, repo, s.readRepoID(ctx, repo)).Pattern
}

// leftoverRepoID is repo's stable ID on the main code host, "" when it
// can't be read (the host's reads then fail, and nothing is deleted).
func (s *Server) leftoverRepoID(ctx context.Context, repo string) string {
	id, _ := s.checkRepoID(ctx, repo, false)
	return id
}

// leftoverSweeper is the sweeper for repo: on the main code host only, and
// only when it lists branches (codehost.BranchLister); otherwise its look
// says the host can't.
func (s *Server) leftoverSweeper(ctx context.Context, repo string) branchclean.Sweeper {
	sw := branchclean.Sweeper{Store: s.leftovers(), Record: s.recordLeftover}
	h := s.revertHost()
	if h == nil || sourceElsewhere(s.Router, repo) != nil {
		return sw
	}
	lister, ok := h.(codehost.BranchLister)
	if !ok || !h.Caps().Has(codehost.CapTrain) {
		return sw
	}
	sw.Host = leftoverHost{BranchLister: lister, Host: h}
	sw.Reader = leftoverReader{s: s, h: h}
	return sw
}

// leftoverHost is the code host's branch reads and its DeleteBranch.
type leftoverHost struct {
	codehost.BranchLister
	codehost.Host
}

func (h leftoverHost) DeleteBranch(ctx context.Context, repoID, branch string) error {
	return h.Host.DeleteBranch(ctx, repoID, branch)
}

// recordLeftover puts a delete in the history.
func (s *Server) recordLeftover(d branchclean.Deleted) {
	if s.Events == nil {
		return
	}
	mark := events.BranchMergeUnread
	switch d.NeverMerged {
	case branchclean.Yes:
		mark = events.BranchNeverMerged
	case branchclean.No:
		mark = events.BranchMerged
	}
	s.Events.Add(events.Event{At: d.At, Repo: d.Repo, Kind: events.BranchDeleted, Agent: "Mergepace", Task: "#" + strconv.Itoa(d.Task),
		Detail: events.BranchDeletedDetail(d.Head, mark, d.Branch)})
}

// leftoverReader is the facts a look reads besides the branches: from the
// code host (the default branch, open pull requests), the task source (the
// issue), the claims and the saved pushes.
type leftoverReader struct {
	s *Server
	h codehost.Host
}

func (r leftoverReader) DefaultBranch(ctx context.Context, repo string) (string, error) {
	info, err := r.h.Repo(ctx, repo)
	return info.DefaultBranch, err
}

func (r leftoverReader) OpenChanges(ctx context.Context, repo string) ([]codehost.Change, error) {
	id, err := r.s.checkRepoID(ctx, repo, false)
	if err != nil {
		return nil, err
	}
	return r.h.OpenChanges(ctx, id)
}

// issueStater is the task source's read of one issue's state.
type issueStater interface {
	IssueState(ctx context.Context, owner, name string, number int) (string, error)
}

func (r leftoverReader) IssueState(ctx context.Context, repo string, n int) (string, error) {
	if r.s.Router == nil {
		return "", codehost.ErrUnsupported
	}
	src, ok := r.s.Router.SrcOf(repo).(issueStater)
	owner, name, found := strings.Cut(repo, "/")
	if !ok || !found {
		return "", codehost.ErrUnsupported
	}
	return src.IssueState(ctx, owner, name, n)
}

func (r leftoverReader) Claimed(_ context.Context, repo, task, branch string) (bool, error) {
	if r.s.Router == nil || r.s.Router.Leases == nil {
		return false, codehost.ErrUnsupported
	}
	live, err := r.s.Router.Leases.ReadActive(repo, r.s.Now())
	if err != nil {
		return false, err
	}
	for _, l := range live {
		if strings.EqualFold(l.Task, task) || l.Task == branch {
			return true, nil
		}
	}
	return false, nil
}

func (r leftoverReader) LastPush(ctx context.Context, repo, branch string) (time.Time, bool, error) {
	if r.s.BranchPushes == nil {
		return time.Time{}, false, codehost.ErrUnsupported
	}
	pushes, err := r.s.BranchPushes.BranchPushes(ctx, repo, branch)
	if err != nil {
		return time.Time{}, false, err
	}
	at, ok := pushes[branch]
	return at, ok, nil
}

// leftoverLines are the lines a change of the setting at repo's level adds
// to its confirmation when it deletes more than before: from the saved
// look, never a read of the code host.
func (s *Server) leftoverLines(ctx context.Context, repo string) []string {
	st := s.leftovers()
	if st == nil || repo == "" {
		return nil
	}
	l, found, err := st.LeftoverLook(ctx, repo)
	if err != nil {
		return []string{"Looser: Mergepace couldn't read which branches it would delete just now."}
	}
	return branchclean.Lines(l, found, s.Now())
}
