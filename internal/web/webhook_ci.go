package web

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/route"
)

// queueChecks finds the pull requests an event may change the merge rules
// check of, and queues them.
func (s *Server) queueChecks(event, action, repo string, pr int, issue *webhookIssue, run, suite, workflow *checkEvent, sha string) {
	if !s.checksOn() || repo == "" {
		return
	}
	switch event {
	case "pull_request", "pull_request_review":
		s.queueCheck(repo, pr)
	case "issue_comment":
		if issue != nil && issue.PullRequest != nil {
			s.queueCheck(repo, issue.Number)
		}
	case "check_run", "check_suite", "workflow_run":
		ev := map[string]*checkEvent{"check_run": run, "check_suite": suite, "workflow_run": workflow}[event]
		if ev == nil {
			return
		}
		if ev.App != nil && ev.App.ID == s.App.ID && action != "rerequested" {
			return // our own check changing isn't news (someone asking to re-run it is)
		}
		// Only this repository's pull requests: a run may list another
		// repository's (a fork's) by number.
		prs := ev.prNumbers(repo)
		if len(prs) == 0 && ev.onQueueBranch() {
			// CI on a merge queue's commit: no pull request has it as
			// its head, so nothing is looked up (mergeGroupCheck posts
			// there).
			return
		}
		if len(prs) == 0 {
			// GitHub leaves the list empty for pull requests from forks, or
			// lists only the fork's own pull request (another repository's,
			// left out above): find this repository's by the commit.
			s.queueCommitChecks(repo, ev.HeadSHA)
			return
		}
		for _, n := range prs {
			if s.jobStartOnPending(action, repo, n, ev.HeadSHA) {
				continue
			}
			if action == "rerequested" {
				s.forgetPosted(repo, n) // post it again even if nothing changed
			}
			if action == "completed" {
				s.noteCIDone(repo, n) // a check still waiting after it is decided again soon (#4)
			}
			s.queueCICheck(repo, n)
		}
	case "status":
		s.queueCommitChecks(repo, sha)
	case "dependabot_alert", "code_scanning_alert":
		s.queueRepoChecks(repo) // rules may depend on open alerts
	}
}

// jobStartOnPending reports whether a CI job starting (a check run created,
// a suite or workflow run requested, a workflow run in progress) is on a
// head whose kept decision already has CI pending: a job starting can't
// make a pending head any looser, so its check isn't queued again and the
// kept decision stays. With no kept decision, one on another head or one
// whose CI isn't pending (a new suite turns passing back to pending), or
// one that saw a check still waiting for a runner, the check is queued as
// for any other event. (#3251, #3622)
func (s *Server) jobStartOnPending(action, repo string, pr int, head string) bool {
	switch action {
	case "created", "requested", "in_progress":
	default:
		return false
	}
	if head == "" {
		return false
	}
	ans, _, ok := s.keptDecision(repo, pr)
	// A decision that saw a check waiting for a runner (ciQueued) is
	// decided again: a job starting is how Stuck now's ci_not_started
	// learns CI started (#3622).
	return ok && ans.Head == head && ans.CI == github.ChecksPending && ans.ciQueued.IsZero()
}

// mainRunWait caps the reads one default-branch run may make (the runs on
// the branch after a restart, the pull request that broke it).
const mainRunWait = 3 * time.Minute

// noteCIEvent keeps the run of a workflow_run delivery, or the job of a
// workflow_job delivery, for repo (#3500): while they arrive, main's runs
// and the runner wait are read from what was kept instead of asking
// GitHub (github.Client.KeepRuns). The run and job are data: only their
// IDs, states and times are kept, and an older copy never replaces a
// newer one. When they can't be kept, GitHub is read for them as before.
func (s *Server) noteCIEvent(ctx context.Context, event, repo string, body []byte) {
	if s.GitHub == nil || event != "workflow_run" && event != "workflow_job" {
		return
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok || owner == "" || name == "" {
		return
	}
	var p struct {
		WorkflowRun *github.Run   `json:"workflow_run"`
		WorkflowJob *github.CIJob `json:"workflow_job"`
	}
	if json.Unmarshal(body, &p) != nil {
		return
	}
	// A delivery whose own newest time is EventsFresh old (GitHub's
	// "Redeliver" of an old one), or that carries none, is kept but
	// doesn't say events arrive now (#3885): the feed would look fresh
	// while the newest deliveries may be missing (fail safe: GitHub is
	// read).
	now := s.Now()
	stale := func(times ...*time.Time) bool {
		var newest time.Time
		for _, at := range times {
			if at != nil && at.After(newest) {
				newest = *at
			}
		}
		return newest.IsZero() || now.Sub(newest) >= github.EventsFresh
	}
	var err error
	switch {
	case event == "workflow_run" && p.WorkflowRun != nil:
		run := *p.WorkflowRun
		if stale(&run.UpdatedAt, run.RunStartedAt) {
			err = s.GitHub.NoteStaleRunEvent(ctx, owner, name, run)
		} else {
			err = s.GitHub.NoteRunEvent(ctx, owner, name, run)
		}
	case event == "workflow_job" && p.WorkflowJob != nil:
		job := *p.WorkflowJob
		if stale(&job.CreatedAt, job.StartedAt, job.CompletedAt) {
			err = s.GitHub.NoteStaleJobEvent(ctx, owner, name, job)
		} else {
			err = s.GitHub.NoteJobEvent(ctx, owner, name, job)
		}
		s.noteTestQueued(repo, job) // flowfacts.go, #6464
	}
	if err != nil {
		s.Log.Warn("webhook: couldn't keep a CI run or job; Mergepace reads them from GitHub instead", "event", event, "repo", repo, "err", err)
	}
}

// notePush tells the GitHub client about a push to the default branch
// (github.Client.NotePush), so main's runs are read from GitHub if no run
// for its new head is kept within EventsFresh: its workflow run delivery
// may never have come (#3885). A branch deleted (no new head) is skipped.
func (s *Server) notePush(event string, p *webhookPayload) {
	if s.GitHub == nil || event != "push" || p.Repository == nil || p.Repository.DefaultBranch == "" ||
		p.Ref != "refs/heads/"+p.Repository.DefaultBranch || strings.Trim(p.After, "0") == "" {
		return
	}
	owner, name, ok := strings.Cut(repoName(p.Repository), "/")
	if !ok || owner == "" || name == "" {
		return
	}
	s.GitHub.NotePush(owner, name, p.Repository.DefaultBranch, p.After)
}

// noteMainRun follows a finished workflow run that a push to the default
// branch started, and records main_red / main_green when the branch turns
// red or green (Router.NoteMainRun). It reads GitHub at most twice, so it
// runs apart from the delivery; one repository's runs go one at a time.
func (s *Server) noteMainRun(ctx context.Context, event, action, repo, defaultBranch string, run *checkEvent) {
	if event != "workflow_run" || action != "completed" || run == nil || s.Router == nil || repo == "" ||
		defaultBranch == "" || run.Event != "push" || run.HeadBranch != defaultBranch {
		return
	}
	if s.App != nil && run.App != nil && run.App.ID == s.App.ID {
		return // Mergepace's own
	}
	s.followMain(ctx, repo, defaultBranch, github.Run{ID: run.ID, Name: run.Name, HeadBranch: run.HeadBranch, HeadSHA: run.HeadSHA, Event: run.Event,
		Status: "completed", Conclusion: run.Conclusion, CreatedAt: run.CreatedAt, RunAttempt: run.RunAttempt}, false)
}

// noteFlaky hands a finished workflow run (re-runs included, on main's
// commits and pull requests' alike) to Router.NoteFlaky, which reads every
// attempt of the commit's jobs, and records a flaky event for each job that
// failed and then passed on it, once per commit and job (across server
// copies and restarts). It reads the code host, so it runs apart from the
// delivery.
func (s *Server) noteFlaky(ctx context.Context, event, action, repo string, run *checkEvent) {
	if event != "workflow_run" || action != "completed" || run == nil || s.Router == nil || repo == "" ||
		run.Conclusion != "success" || run.RunAttempt < 2 || run.HeadSHA == "" {
		return
	}
	if s.App != nil && run.App != nil && run.App.ID == s.App.ID {
		return // Mergepace's own
	}
	pr := 0
	if prs := run.prNumbers(repo); len(prs) > 0 {
		pr = prs[0]
	}
	r := github.Run{ID: run.ID, Name: run.Name, HeadBranch: run.HeadBranch, HeadSHA: run.HeadSHA, Event: run.Event,
		Status: "completed", Conclusion: run.Conclusion, CreatedAt: run.CreatedAt, RunAttempt: run.RunAttempt}
	// One read per commit: a burst of re-runs finishing waits as one, and
	// one finishing during the read reads once more after it.
	s.addHookWork(ctx, hookWork{Repo: repo, Key: "flaky|" + strings.ToLower(repo) + "|" + strings.ToLower(run.HeadSHA), Kind: "flaky", Again: true,
		Facts: &flakyFacts{Run: hookRunOf(r), PR: pr}})
}

// flakyFacts is what noteFlaky's read needs: the re-run that passed and
// its pull request (0: none).
type flakyFacts struct {
	Run hookRun `json:"run"`
	PR  int     `json:"pr,omitempty"`
}

func (f *flakyFacts) run(ctx context.Context, s *Server, repo string) {
	if s.Router == nil {
		return
	}
	run := f.Run.run()
	// The run that passed, as a link built from the code host's web
	// address, the repository and the run's ID only (never from text the
	// CI wrote).
	runRef := fmt.Sprintf("%s/%s/actions/runs/%s", s.webBase(), repo, run.ID)
	list, err := s.Router.NoteFlaky(ctx, repo, run, f.PR)
	if err != nil {
		s.Log.Warn("flaky tests: couldn't read the commit's CI attempts; the next re-run tries again", "repo", repo, "err", err)
		return
	}
	write := s.writeFlakyIssues
	if ownRunEvent(run.Event) {
		write = s.writeOwnFlakyIssues
	}
	for _, e := range list {
		key := "flaky:" + run.SHA + ":" + e.Detail
		if _, job, _ := events.ParseFlaky(e.Detail); job != "" {
			key = "flaky:" + run.SHA + ":" + job
		}
		if s.firstEventOnce(repo, key) {
			s.Events.AddOnce(e, key, time.Time{})
			write(ctx, repo, e, runRef)
		}
	}
}

// noteStoppedPull hands a finished workflow run of an open pull request that
// was cancelled or never started to Router.RerunStoppedPull
// (ci.rerun_stopped_on_pulls, off by default). It reads the code host, so it
// runs apart from the delivery, as saved work: one per run, so a redelivery
// waits as one.
func (s *Server) noteStoppedPull(ctx context.Context, event, action, repo string, run *checkEvent) {
	if event != "workflow_run" || action != "completed" || run == nil || s.Router == nil || repo == "" ||
		(run.Event != "pull_request" && run.Event != "pull_request_target") {
		return
	}
	if s.App != nil && run.App != nil && run.App.ID == s.App.ID {
		return // Mergepace's own
	}
	r := github.Run{ID: run.ID, Name: run.Name, HeadBranch: run.HeadBranch, HeadSHA: run.HeadSHA, Event: run.Event,
		Status: "completed", Conclusion: run.Conclusion, CreatedAt: run.CreatedAt, RunAttempt: run.RunAttempt}
	prs := run.prNumbers(repo)
	if !(route.StoppedRun(hookRunOf(r).run()) || route.SetupFailedRun(hookRunOf(r).run())) || len(prs) == 0 {
		return
	}
	s.addHookWork(ctx, hookWork{Repo: repo, Key: fmt.Sprintf("rerunpr|%s|%d", strings.ToLower(repo), run.ID), Kind: "rerunpr",
		Facts: &stoppedPullFacts{Run: hookRunOf(r), PR: prs[0]}})
}

// stoppedPullFacts is what noteStoppedPull's read needs: the stopped run
// and its pull request.
type stoppedPullFacts struct {
	Run hookRun `json:"run"`
	PR  int     `json:"pr"`
}

func (f *stoppedPullFacts) run(ctx context.Context, s *Server, repo string) {
	if s.Router == nil {
		return
	}
	run := f.Run.run()
	if run.Failure == codehost.FailureTests {
		s.rerunSetupPull(ctx, repo, run, f.PR) // a failed run: only if it never reached a test
		return
	}
	key := fmt.Sprintf("rerun-stopped:%s", run.ID)
	// Saved, so a restart or another server copy never re-runs it again,
	// and Stuck reads that the head was re-run (stoppedRerunDone).
	res, asked, err := s.Router.RerunStoppedPull(ctx, repo, run, f.PR, s.RerunStoppedOnPulls, func() bool { return s.firstStoppedRerun(repo, key, run.SHA) })
	if err != nil && !asked {
		s.Log.Warn("rerun stopped CI: couldn't read the pull request, so nothing was re-run", "repo", repo, "pr", f.PR)
		return
	}
	if asked && res != codehost.RerunStarted {
		s.Log.Info("rerun stopped CI: the stopped run wasn't re-run; Stuck now says so and Run again stays", "repo", repo, "pr", f.PR, "run", run.ID, "outcome", string(res))
	}
}

// hookRun is the part of a github.Run that saved webhook work reads.
type hookRun struct {
	ID         int64     `json:"id"`
	Kind       string    `json:"kind,omitempty"`
	Name       string    `json:"name"`
	HeadBranch string    `json:"head_branch"`
	HeadSHA    string    `json:"head_sha"`
	Event      string    `json:"event,omitempty"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	CreatedAt  time.Time `json:"created_at"`
	RunAttempt int       `json:"run_attempt,omitempty"`
}

func hookRunOf(r github.Run) hookRun {
	return hookRun{ID: r.ID, Kind: r.Kind, Name: r.Name, HeadBranch: r.HeadBranch, HeadSHA: r.HeadSHA, Event: r.Event,
		Status: r.Status, Conclusion: r.Conclusion, CreatedAt: r.CreatedAt, RunAttempt: r.RunAttempt}
}

// run is r as the router reads it.
func (r hookRun) run() codehost.Run {
	raw := github.Run{ID: r.ID, Kind: r.Kind, Name: r.Name, HeadBranch: r.HeadBranch, HeadSHA: r.HeadSHA}
	raw.Event, raw.Status, raw.Conclusion, raw.CreatedAt, raw.RunAttempt = r.Event, r.Status, r.Conclusion, r.CreatedAt, r.RunAttempt
	return raw.Neutral()
}
