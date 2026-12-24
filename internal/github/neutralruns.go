package github

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
)

// The CI reads of the router (route.Source), in the words every code host
// shares. Each is one of the client's own reads, with the same calls.

// CIRuns is BranchRuns in neutral words.
func (c *Client) CIRuns(ctx context.Context, owner, name, branch string, n int) ([]codehost.Run, error) {
	return neutralRuns(c.BranchRuns(ctx, owner, name, branch, n))
}

// CIChecks is BranchChecks in neutral words.
func (c *Client) CIChecks(ctx context.Context, owner, name, branch, skip string, actions bool) ([]codehost.Run, error) {
	return neutralRuns(c.BranchChecks(ctx, owner, name, branch, skip, actions))
}

// CICommitRuns is CommitRuns in neutral words.
func (c *Client) CICommitRuns(ctx context.Context, owner, name, sha string, n int) ([]codehost.Run, error) {
	return neutralRuns(c.CommitRuns(ctx, owner, name, sha, n))
}

// CIRunnerLost is RunnerLost for a run's neutral ID.
func (c *Client) CIRunnerLost(ctx context.Context, owner, name, runID string, attempt int) (bool, error) {
	id, err := runNumber(runID)
	if err != nil {
		return false, err
	}
	return c.RunnerLost(ctx, owner, name, id, attempt)
}

// RerunCI is RerunFailedJobs for a run's neutral ID.
func (c *Client) RerunCI(ctx context.Context, repo, runID string) (codehost.RerunResult, error) {
	id, err := runNumber(runID)
	if err != nil {
		return codehost.RerunFailed, err
	}
	res, err := c.RerunFailedJobs(ctx, repo, id)
	return codehost.RerunResult(res), err
}

func neutralRuns(runs []Run, err error) ([]codehost.Run, error) {
	if err != nil {
		return nil, err
	}
	out := make([]codehost.Run, len(runs))
	for i, r := range runs {
		out[i] = r.Neutral()
	}
	return out, nil
}

func runNumber(id string) (int64, error) {
	n, err := strconv.ParseInt(id, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("The run ID %q isn't one of GitHub's; this is a bug in Mergepace.", id)
	}
	return n, nil
}

// Neutral is r in the words every code host shares.
func (r Run) Neutral() codehost.Run {
	out := codehost.Run{ID: strconv.FormatInt(r.ID, 10), Name: r.Name, SHA: r.HeadSHA, Branch: r.HeadBranch, Status: neutralStatus(r.Status), Result: neutralResult(r.Conclusion),
		Kind: neutralKind(r.Kind), Event: r.Event, WorkflowPath: r.Path, Attempt: r.RunAttempt, WebURL: r.HTMLURL, Updated: r.UpdatedAt, Created: r.CreatedAt}
	if out.Result == codehost.RunFailed {
		out.Failure = neutralFailure(r.Conclusion)
	}
	if r.RunStartedAt != nil {
		out.Started = *r.RunStartedAt
	}
	if out.Status == codehost.RunFinished {
		out.Finished = r.UpdatedAt
	}
	return out
}

// neutralFailure keeps the three kinds of failure replay counts apart; any other
// conclusion that reads as failed is "other".
func neutralFailure(s string) codehost.RunFailure {
	switch s {
	case "timed_out":
		return codehost.FailureTimedOut
	case "startup_failure":
		return codehost.FailureStartup
	case "failure":
		return codehost.FailureTests
	}
	return codehost.FailureOther
}

// neutralKind maps GitHub's kinds of Run: no kind is an Actions workflow run, and
// a kind it doesn't know is read as a check, which has no jobs or attempts.
func neutralKind(k string) codehost.RunKind {
	switch k {
	case "":
		return codehost.KindCI
	case RunStatus:
		return codehost.KindStatus
	}
	return codehost.KindCheck
}

func neutralStatus(s string) codehost.RunStatus {
	switch s {
	case "":
		return "" // not told
	case "completed":
		return codehost.RunFinished
	case "in_progress":
		return codehost.RunRunning
	}
	return codehost.RunQueued
}

// neutralResult reads a conclusion. Anything but a plain success of a finished
// run counts as failed, the stricter reading; "" stays "" (not finished).
func neutralResult(s string) codehost.RunResult {
	switch s {
	case "":
		return ""
	case "success":
		return codehost.RunPassed
	case "cancelled":
		return codehost.RunCancelled
	}
	return codehost.RunFailed
}

// neutralAttempt is a check run as one attempt of a job.
func neutralAttempt(id int64, job, status, conclusion string, started time.Time) codehost.JobAttempt {
	r := Run{Status: status, Conclusion: conclusion}.Neutral()
	return codehost.JobAttempt{ID: id, Job: job, Status: r.Status, Result: r.Result, Failure: r.Failure,
		Skipped: conclusion == "skipped" || conclusion == "neutral", Started: started}
}
