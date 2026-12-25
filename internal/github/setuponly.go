package github

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Setup steps every repository has: the code host's own job setup and its
// service-container step. A repository names its own in ci.setup_steps.
const (
	setUpJobStep      = "Set up job"
	initContainerStep = "Initialize containers"
)

// SetupOnly reports whether the CI failure on sha happened before any test
// ran, and names the setup step it failed in (the first one, "" when it
// didn't): every failed GitHub Actions run on it has failed jobs whose only
// failed step is a setup step, with no later step of the job having run. A
// setup step is "Set up job", the service-container step ("Initialize
// containers"), or one of named, the repository's own (ci.setup_steps,
// #816: a composite action that checks the runner's disk, say), matched
// exactly. The code was never tested, so there is nothing for an agent to
// fix; the run needs running again.
//
// One more failed job of a run may be its summary job (#816, as #744 did
// for a lost runner): a job that started once every job that failed in
// setup had ended, so it can only report their failure. Only one such job
// a run, and only when every other failed job of the run failed in setup
// and each one's end is known.
//
// It reads what CleanupOnly reads (through failedJobsAll: no new request)
// and fails closed the same way: CI that isn't failing or isn't
// ci.ActionsOnly, more runs or more jobs than were read, an unreadable job
// list (the error is returned), a failed test step or any other failed,
// cancelled or unfinished job or step, a failed job that started before a
// setup failure ended or whose start isn't known, and a failure with no
// step to show it give "". Step names are outside text used only as facts
// to match; the one returned is one of the setup steps' own names.
func (c *Client) SetupOnly(ctx context.Context, owner, name string, ci CI, runs ActionsRuns, named []string) (string, error) {
	step := ""
	only, err := c.failedJobsAll(ctx, owner, name, ci, runs, func(jobs []cleanupJob) bool {
		s, ok := setupOnlyJobs(jobs, named)
		if ok && step == "" {
			step = s
		}
		return ok
	})
	if err != nil || !only {
		return "", err
	}
	return step, nil
}

// setupOnlyJobs reports whether jobs, a failed run's, failed only in a
// setup step (a built-in one or one of named) with no test step run after
// it, besides at most one summary job, and names the first such step: see
// SetupOnly.
func setupOnlyJobs(jobs []cleanupJob, named []string) (string, bool) {
	var (
		step     string
		lastEnd  time.Time // when the last job that failed in setup ended
		endKnown = true
		others   []cleanupJob // failed jobs that didn't fail in setup
	)
	for _, j := range jobs {
		if j.Status == "completed" && passedConclusion(j.Conclusion) {
			continue
		}
		if j.Status != "completed" || j.Conclusion != "failure" {
			return "", false
		}
		failed, ok := setupFailedStep(j, named)
		if !ok {
			others = append(others, j)
			continue
		}
		if step == "" {
			step = failed
		}
		if j.CompletedAt == nil || j.CompletedAt.IsZero() {
			endKnown = false
		} else if j.CompletedAt.After(lastEnd) {
			lastEnd = *j.CompletedAt
		}
	}
	if step == "" || len(others) > 1 {
		return "", false
	}
	for _, j := range others {
		// The summary job: started once every setup failure had ended.
		if !endKnown || j.StartedAt.IsZero() || j.StartedAt.Before(lastEnd) {
			return "", false
		}
	}
	return step, true
}

// setupFailedStep names the step j, a failed job, failed in when that is
// a setup step with nothing but clean-up or skipped steps after it, and
// setup steps that passed before it.
func setupFailedStep(j cleanupJob, named []string) (string, bool) {
	failed := ""
	for _, st := range j.Steps {
		setup := st.Name == setUpJobStep || st.Name == initContainerStep || (st.Name != "" && slices.Contains(named, st.Name))
		tidy := st.Name == "Complete job" || strings.HasPrefix(st.Name, "Post ")
		switch {
		case st.Status != "completed":
			return "", false
		case tidy:
			// clean-up runs whatever happened before it
		case setup && st.Conclusion == "failure" && failed == "":
			failed = st.Name
		case setup && passedConclusion(st.Conclusion) && failed == "", st.Conclusion == "skipped":
			// a setup step that passed before the failure, or any step
			// that never ran
		default:
			return "", false // a real step ran, failed or was stopped
		}
	}
	return failed, failed != ""
}

// SetupFailedAttempt reports whether the failed job attempt checkRunID (a
// check run of GitHub Actions has its job's ID) failed only in a setup step,
// by the same check as SetupOnly (setupFailedStep: a built-in setup step or
// one of named, nothing but clean-up or skipped steps after it): no test ran
// (#969). A job that can't be read is an error, and one with any other
// failed or unfinished step is false.
func (c *Client) SetupFailedAttempt(ctx context.Context, owner, name string, checkRunID int64, named []string) (bool, error) {
	var job cleanupJob
	if err := c.get(ctx, fmt.Sprintf("%s/actions/jobs/%d", repoPath(owner, name), checkRunID), &job); err != nil {
		return false, err
	}
	if job.Status != "completed" || job.Conclusion != "failure" {
		return false, nil
	}
	_, ok := setupFailedStep(job, named)
	return ok, nil
}
