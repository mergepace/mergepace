package github

import (
	"context"
	"fmt"
	"time"
)

// unfinishedJob is a run's job as DidNotFinish reads it.
type unfinishedJob struct {
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	StartedAt   time.Time  `json:"started_at"`
	CompletedAt *time.Time `json:"completed_at"`
	Steps       []jobStep  `json:"steps"`
}

// jobStep is one step of a job: how far it got and how it ended.
type jobStep struct {
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
}

// lostRunner reports whether j's runner died while it worked: GitHub then
// ends the job as failed and leaves the step it was on unfinished (#744).
// A job where any step ended badly first failed on its own, and one with
// no steps never got a runner (NoRunner): neither counts.
func (j unfinishedJob) lostRunner() bool {
	if j.Status != "completed" || j.Conclusion != "failure" {
		return false
	}
	unfinished := false
	for _, st := range j.Steps {
		if st.Status != "completed" {
			unfinished = true
			continue
		}
		switch st.Conclusion {
		case "success", "skipped", "neutral":
		default:
			return false
		}
	}
	return unfinished
}

// DidNotFinish reports whether the CI failure on a head is only CI that
// didn't finish (#84): a job was cancelled, hit its time limit or lost its
// runner (lostRunner), and every other job that failed started after that, so it could only be a
// summary job that reports the stop (it runs "always" and fails because
// what it needs didn't pass). No test failed, so there is nothing for an
// agent to fix; the run needs running again.
//
// ci is the head's CI as CommitCI read it and runs its GitHub Actions
// runs as HeadRuns read them. It fails closed, giving false: CI that
// isn't failing, a failed commit status, a failed check from another app
// or more failed checks than were kept, more runs than were read, a run
// still going, a job list that isn't read whole (an error is returned for
// a list that can't be read), a failed job with no known start or one
// that started before the last stop, and a failed job when no job of the
// run stopped (a run whose conclusion says cancelled or timed out, with
// no failed job, counts as not finished). A head with no such run gives
// false. Job names and text are never read.
func (c *Client) DidNotFinish(ctx context.Context, owner, name string, ci CI, runs ActionsRuns) (bool, error) {
	if ci.State != ChecksFailing || ci.StatusFailed || ci.FailedMore || len(ci.Failed) == 0 || runs.Total > len(runs.Runs) {
		return false, nil
	}
	for _, f := range ci.Failed {
		if f.App != actionsSlug {
			return false, nil
		}
	}
	stopped := 0
	for _, run := range runs.Runs {
		if run.Status != "completed" {
			return false, nil
		}
		switch run.Conclusion {
		case "success", "skipped", "neutral":
			continue
		case "failure", "cancelled", "timed_out":
		default:
			return false, nil
		}
		var page struct {
			TotalCount int             `json:"total_count"`
			Jobs       []unfinishedJob `json:"jobs"`
		}
		jobs := fmt.Sprintf("%s/actions/runs/%d/jobs?per_page=%d", repoPath(owner, name), run.ID, maxRunJobs)
		if run.RunAttempt > 0 {
			jobs = fmt.Sprintf("%s/actions/runs/%d/attempts/%d/jobs?per_page=%d", repoPath(owner, name), run.ID, run.RunAttempt, maxRunJobs)
		}
		if err := c.get(ctx, jobs, &page); err != nil {
			return false, err
		}
		if page.TotalCount > len(page.Jobs) || !didNotFinishJobs(run.Conclusion, page.Jobs) {
			return false, nil
		}
		stopped++
	}
	return stopped > 0, nil
}

// didNotFinishJobs reports whether jobs, those of a run that ended with
// conclusion, show only a stop: see DidNotFinish.
func didNotFinishJobs(conclusion string, jobs []unfinishedJob) bool {
	var lastStop time.Time // when the last job that was stopped ended
	stops, failed := 0, 0
	for _, j := range jobs {
		if j.Status != "completed" {
			return false
		}
		lost := j.lostRunner()
		switch {
		case lost, j.Conclusion == "cancelled", j.Conclusion == "timed_out":
			stops++
			if j.CompletedAt != nil && j.CompletedAt.After(lastStop) {
				lastStop = *j.CompletedAt
			}
		case j.Conclusion == "success", j.Conclusion == "skipped", j.Conclusion == "neutral", j.Conclusion == "failure":
		default:
			return false
		}
		if j.Conclusion == "failure" && !lost {
			failed++
		}
	}
	if stops == 0 {
		return conclusion != "failure" && failed == 0 // stopped before any job ran
	}
	if lastStop.IsZero() {
		return false // not known when it stopped: fail closed
	}
	for _, j := range jobs {
		if j.Conclusion == "failure" && !j.lostRunner() && (j.StartedAt.IsZero() || j.StartedAt.Before(lastStop)) {
			return false // it may have failed on its own
		}
	}
	return true
}
