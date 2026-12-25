package github

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"
)

// cleanupJob is a run's job as CleanupOnly reads it.
type cleanupJob struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	// RunnerName is empty (and RunnerID null) for a job no runner took.
	RunnerName string `json:"runner_name"`
	// StartedAt and CompletedAt are when the job started and ended (zero
	// and nil when not known): SetupOnly tells a summary job by them.
	StartedAt   time.Time  `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	Steps       []struct {
		Name       string `json:"name"`
		Status     string `json:"status"`
		Conclusion string `json:"conclusion"`
	} `json:"steps"`
}

// CleanupOnly reports whether the CI failure on sha is only a failed
// clean-up step: every failed GitHub Actions run on it has failed jobs
// whose steps all passed except clean-up steps, and at least one other
// step ran and passed. A clean-up step is "Complete job", or one GitHub
// adds after a job's steps to tidy up after an earlier step: "Post "
// followed by the name of an earlier step of the same job (for example
// "Post Run actions/setup-go", the cache save, when the runner's disk is
// full). A step a workflow names "Post ..." itself, with no earlier step of
// that name, is an ordinary step. There is then no code for an agent to
// fix; the run needs running again.
//
// ci is the head's CI as CommitCI read it and runs its GitHub Actions
// runs as HeadRuns read them: CleanupOnly reads no checks, statuses or
// runs of its own, only one page of jobs (maxRunJobs) of each failed run:
// of its latest attempt, or of the run when the attempt isn't known
// (run_attempt 0). It fails closed: CI that isn't failing or isn't
// ci.ActionsOnly (a failed check not from GitHub Actions, a commit status
// that isn't success, a cancelled or unfinished check, more than one page
// of checks), any other failed, cancelled, timed-out or unfinished run,
// job or step, more runs than were read, more than one page of jobs, or a
// failure with no step to show it (no runs read included), gives false.
func (c *Client) CleanupOnly(ctx context.Context, owner, name string, ci CI, runs ActionsRuns) (bool, error) {
	return c.failedJobsAll(ctx, owner, name, ci, runs, cleanupOnly)
}

// NoRunner reports whether the CI failure on sha is only jobs that never
// got a runner: every failed GitHub Actions run on it has failed jobs with
// no runner name and no steps (GitHub gives that when payments or the
// spending limit block hosted runners, or no self-hosted runner is online
// for the job). The code was never tested, so there is nothing for an
// agent to fix; a person has to fix the runner or billing, then run it
// again. It reads what CleanupOnly reads and fails closed the same way: a
// job that ran any step, or whose runner is known, counts as a real
// failure.
func (c *Client) NoRunner(ctx context.Context, owner, name string, ci CI, runs ActionsRuns) (bool, error) {
	return c.failedJobsAll(ctx, owner, name, ci, runs, noRunnerJobs)
}

// failedJobsAll applies test to the jobs of every failed Actions run on a
// failing, Actions-only head (see CleanupOnly for the fail-closed rules);
// it is true when there is a failed run and test holds for all of them.
func (c *Client) failedJobsAll(ctx context.Context, owner, name string, ci CI, runs ActionsRuns, test func([]cleanupJob) bool) (bool, error) {
	if ci.State != ChecksFailing || !ci.ActionsOnly {
		return false, nil
	}
	if runs.Total > len(runs.Runs) {
		return false, nil
	}
	failed := 0
	for _, run := range runs.Runs {
		if run.Status == "completed" && (run.Conclusion == "success" || run.Conclusion == "skipped" || run.Conclusion == "neutral") {
			continue
		}
		if run.Status != "completed" || run.Conclusion != "failure" {
			return false, nil
		}
		var page struct {
			TotalCount int          `json:"total_count"`
			Jobs       []cleanupJob `json:"jobs"`
		}
		jobs := fmt.Sprintf("%s/actions/runs/%d/jobs?per_page=%d", repoPath(owner, name), run.ID, maxRunJobs)
		if run.RunAttempt > 0 {
			jobs = fmt.Sprintf("%s/actions/runs/%d/attempts/%d/jobs?per_page=%d", repoPath(owner, name), run.ID, run.RunAttempt, maxRunJobs)
		}
		if err := c.get(ctx, jobs, &page); err != nil {
			return false, err
		}
		if page.TotalCount > len(page.Jobs) || !test(page.Jobs) {
			return false, nil
		}
		failed++
	}
	return failed > 0, nil
}

// cleanupOnly reports whether jobs, a failed run's, failed only in
// clean-up steps: see CleanupOnly.
func cleanupOnly(jobs []cleanupJob) bool {
	passed := func(conclusion string) bool {
		return conclusion == "success" || conclusion == "skipped" || conclusion == "neutral"
	}
	bad := 0
	for _, j := range jobs {
		if j.Status == "completed" && passed(j.Conclusion) {
			continue
		}
		if j.Status != "completed" || j.Conclusion != "failure" {
			return false
		}
		ran, cleanupFailed := 0, false
		earlier := make(map[string]bool, len(j.Steps))
		for _, st := range j.Steps {
			post := st.Name == "Complete job"
			if rest, ok := strings.CutPrefix(st.Name, "Post "); ok && earlier[rest] {
				post = true // GitHub's own clean-up after step rest
			}
			earlier[st.Name] = true
			switch {
			case st.Status != "completed":
				return false
			case passed(st.Conclusion):
				if !post && st.Conclusion == "success" {
					ran++
				}
			case post && st.Conclusion == "failure":
				cleanupFailed = true
			default:
				return false // a real step failed or was stopped
			}
		}
		if ran == 0 || !cleanupFailed {
			return false
		}
		bad++
	}
	return bad > 0
}

// noRunnerJobs reports whether jobs, a failed run's, failed only because
// no runner took them: see NoRunner.
func noRunnerJobs(jobs []cleanupJob) bool {
	bad := 0
	for _, j := range jobs {
		if j.Status == "completed" && (j.Conclusion == "success" || j.Conclusion == "skipped" || j.Conclusion == "neutral") {
			continue
		}
		if j.Status != "completed" || j.Conclusion != "failure" || j.RunnerName != "" || len(j.Steps) > 0 {
			return false
		}
		bad++
	}
	return bad > 0
}

// actionsSlug is GitHub Actions' app slug: the repository's own CI, whose
// failures a builder can read and fix.
const actionsSlug = "github-actions"

// OtherAppsOnly reports whether the CI failure on pull request pr's head
// is only checks from other apps that aren't required: every failed check
// run is from an app GitHub names that isn't GitHub Actions (a website
// preview, a linter app), and none is a required check of the pull
// request's base branch (by a ruleset or by branch protection). A builder
// can't fix those, so a person must look (#1365). It gives the apps' names
// (", " between them), or "" when the failure is one to fix.
//
// ci is the head's CI as CommitCI read it. It fails closed, giving "": CI
// that isn't failing, a failing commit status (statuses don't say which
// app made them), more failed checks than were kept, a failed check from
// GitHub Actions or from an app GitHub doesn't name, a required check
// among the failed ones, or required checks it can't read (an error, a
// protected branch whose protection isn't shown, more rules than it reads)
// all count as a failure to fix. Merge rules don't read it: a failing
// check still blocks merging as before.
func (c *Client) OtherAppsOnly(ctx context.Context, owner, name string, pr int, ci CI) (string, error) {
	if ci.State != ChecksFailing || ci.StatusFailed || ci.FailedMore || len(ci.Failed) == 0 {
		return "", nil
	}
	for _, f := range ci.Failed {
		if f.App == "" || f.App == actionsSlug {
			return "", nil
		}
	}
	p, err := c.GetPull(ctx, owner, name, pr)
	if err != nil {
		return "", err
	}
	if p.Base.Ref == "" {
		return "", nil
	}
	required, err := c.requiredChecks(ctx, owner, name, p.Base.Ref)
	if err != nil {
		if errors.Is(err, errRequiredUnknown) {
			return "", nil
		}
		return "", err
	}
	var apps []string
	for _, f := range ci.Failed {
		if required[f.Name] {
			return "", nil
		}
		app := appName(f)
		if !slices.Contains(apps, app) {
			apps = append(apps, app)
		}
	}
	slices.Sort(apps)
	return strings.Join(apps, ", "), nil
}

// OtherAppsPending reports whether pull request pr's head (sha) waits
// only for checks from other apps that aren't required: the repository's
// own CI (GitHub Actions) has finished, and every check run still queued
// or running is from an app GitHub names that isn't GitHub Actions (a
// website preview stuck "Building"), none of them a required check of
// the pull request's base branch (#1733). It gives those apps' names
// (", " between them) and when the last of the head's own check runs
// finished; "" when that isn't so.
//
// skip and skipApp are as for CommitCI (Mergepace's own merge rules
// check). It fails closed, giving "": more check runs than one page, no
// finished GitHub Actions run, one still running, a running check from an
// app GitHub doesn't name, a commit status still pending (statuses don't
// say which app made them), or required checks it can't read. Merge rules
// don't read it: a pending check still isn't green.
func (c *Client) OtherAppsPending(ctx context.Context, owner, name string, pr int, sha, skip string, skipApp int64) (string, time.Time, error) {
	var batch struct {
		TotalCount int `json:"total_count"`
		CheckRuns  []struct {
			Name        string    `json:"name"`
			Status      string    `json:"status"`
			CompletedAt time.Time `json:"completed_at"`
			App         struct {
				ID   int64  `json:"id"`
				Slug string `json:"slug"`
				Name string `json:"name"`
			} `json:"app"`
		} `json:"check_runs"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/commits/%s/check-runs?per_page=100&filter=latest", repoPath(owner, name), sha), &batch); err != nil {
		return "", time.Time{}, err
	}
	if batch.TotalCount > len(batch.CheckRuns) {
		return "", time.Time{}, nil
	}
	var (
		waiting  []FailedCheck
		finished time.Time
	)
	for _, r := range batch.CheckRuns {
		if skip != "" && r.Name == skip && (skipApp == 0 || r.App.ID == skipApp) {
			continue
		}
		own := r.App.Slug == actionsSlug
		switch {
		case r.Status == "completed" && own:
			if r.CompletedAt.IsZero() {
				return "", time.Time{}, nil
			}
			if r.CompletedAt.After(finished) {
				finished = r.CompletedAt
			}
		case r.Status == "completed":
		case own || r.App.Slug == "":
			return "", time.Time{}, nil
		default:
			waiting = append(waiting, FailedCheck{Name: r.Name, App: r.App.Slug, AppName: r.App.Name})
		}
	}
	if finished.IsZero() || len(waiting) == 0 {
		return "", time.Time{}, nil
	}
	var st struct {
		State      string `json:"state"`
		TotalCount int    `json:"total_count"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/commits/%s/status?per_page=1", repoPath(owner, name), sha), &st); err != nil {
		return "", time.Time{}, err
	}
	if st.TotalCount > 0 && st.State == "pending" {
		return "", time.Time{}, nil
	}
	p, err := c.GetPull(ctx, owner, name, pr)
	if err != nil {
		return "", time.Time{}, err
	}
	if p.Base.Ref == "" {
		return "", time.Time{}, nil
	}
	required, err := c.requiredChecks(ctx, owner, name, p.Base.Ref)
	if err != nil {
		if errors.Is(err, errRequiredUnknown) {
			return "", time.Time{}, nil
		}
		return "", time.Time{}, err
	}
	var apps []string
	for _, w := range waiting {
		if required[w.Name] {
			return "", time.Time{}, nil
		}
		if app := appName(w); !slices.Contains(apps, app) {
			apps = append(apps, app)
		}
	}
	slices.Sort(apps)
	return strings.Join(apps, ", "), finished, nil
}

// appName is the name of a failed check's app to show a person: GitHub's
// name for it, or its slug, kept short and to one plain line (it is the
// app maker's text).
func appName(f FailedCheck) string {
	n := strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, f.AppName))
	if n == "" {
		n = f.App
	}
	if r := []rune(n); len(r) > 60 {
		n = string(r[:60]) + "…"
	}
	return n
}

// errRequiredUnknown: which checks are required on a branch can't be read
// in full, so any of them may be.
var errRequiredUnknown = errors.New("required checks not known")

// requiredRulePages is how many pages of a branch's rules requiredChecks
// and CheckRequired read.
const requiredRulePages = 5

// requiredChecks gives the names of the checks required on branch, by its
// rulesets and by classic branch protection: requiredCheckApps' names, so
// the two reads can't drift apart. It reads only what any app that can
// read the repository may: the branch's rules and the branch itself (its
// protection summary), not the branch protection settings (which need
// Administration). A plan without rulesets counts as no rulesets.
// errRequiredUnknown means it can't tell.
func (c *Client) requiredChecks(ctx context.Context, owner, name, branch string) (map[string]bool, error) {
	apps, err := c.requiredCheckApps(ctx, owner, name, branch)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(apps))
	for check := range apps {
		out[check] = true
	}
	return out, nil
}
