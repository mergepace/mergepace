package github

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/mergepace/mergepace/internal/codehost"
	"github.com/mergepace/mergepace/internal/events"
)

// maxJobAttempts is the most check runs JobAttempts reads of one commit:
// one page. A commit with more is read as far as that.
const maxJobAttempts = 100

// JobAttempts lists every attempt of every job on commit sha, not only the
// newest (check runs with filter=all), oldest first.
func (c *Client) JobAttempts(ctx context.Context, owner, name, sha string) ([]codehost.JobAttempt, error) {
	var page struct {
		CheckRuns []struct {
			ID         int64     `json:"id"`
			Name       string    `json:"name"`
			Status     string    `json:"status"`
			Conclusion string    `json:"conclusion"`
			StartedAt  time.Time `json:"started_at"`
		} `json:"check_runs"`
	}
	q := url.Values{"filter": {"all"}, "per_page": {fmt.Sprint(maxJobAttempts)}}
	if err := c.get(ctx, fmt.Sprintf("%s/commits/%s/check-runs?%s", repoPath(owner, name), url.PathEscape(sha), q.Encode()), &page); err != nil {
		return nil, err
	}
	out := make([]codehost.JobAttempt, 0, len(page.CheckRuns))
	for _, r := range page.CheckRuns {
		out = append(out, neutralAttempt(r.ID, r.Name, r.Status, r.Conclusion, r.StartedAt))
	}
	return out, nil
}

// maxFailedTests is the most test names FailedTests returns for one check
// run.
const maxFailedTests = 10

// FailedTests returns the names of the tests a check run's failure
// annotations point at (the annotation's title; failing Go tests print
// "--- FAIL: TestName"), at most maxFailedTests, in order. Empty when the
// job left no annotations or none names a test: the job is then the unit.
func (c *Client) FailedTests(ctx context.Context, owner, name string, checkRunID int64) ([]string, error) {
	found, err := c.FailedTestFiles(ctx, owner, name, checkRunID)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, t := range found {
		out = append(out, t.Name)
	}
	return out, nil
}

// FailedTestFiles is FailedTests with the file of each annotation: its path,
// kept only when it is a plain repository-relative file path
// (events.SafeRepoFile), else empty.
func (c *Client) FailedTestFiles(ctx context.Context, owner, name string, checkRunID int64) ([]events.FailedTest, error) {
	out, _, err := c.FailedAttempt(ctx, owner, name, checkRunID)
	return out, err
}

// runnerProblemNotes are the failure annotations GitHub leaves when a job
// failed because its runner was lost or its run was cancelled, not because
// of anything in the code. A failure while the runner set the job up (see
// setupProblemPhrases) counts the same.
var runnerProblemNotes = []string{
	"The self-hosted runner lost communication with the server.",
	"The hosted runner lost communication with the server.",
	"The operation was canceled.",
}

// setupProblemPhrases are what GitHub's failure annotations say when a job
// failed while the runner was setting it up (starting its containers),
// before any step of the job's own ran. The job is not an unreliable test.
var setupProblemPhrases = []string{
	"Failed to initialize container",
	"Failed to start service container",
	"No space left on device",
}

// isRunnerProblemNote says whether an annotation's message (or title) is
// one of runnerProblemNotes.
func isRunnerProblemNote(title, message string) bool {
	for _, s := range []string{message, title} {
		s = strings.TrimSpace(s)
		for _, p := range runnerProblemNotes {
			if s == p || strings.HasPrefix(s, p+" ") {
				return true
			}
		}
		for _, p := range setupProblemPhrases {
			if strings.Contains(s, p) {
				return true
			}
		}
	}
	return false
}

// FailedAttempt is FailedTestFiles plus whether the attempt failed only
// because of its runner: it has failure annotations, and every one of them
// says the runner was lost or the run was cancelled. An attempt with any
// other failure annotation is not a runner problem. It is the same read as
// FailedTestFiles, so it costs no extra call, except for an attempt with no
// failure annotation: GitHub leaves none when a runner dies mid-job, so the
// job itself is read then (lostRunner; a check run of GitHub Actions has
// its job's ID). A job that can't be read is not a runner problem.
func (c *Client) FailedAttempt(ctx context.Context, owner, name string, checkRunID int64) (tests []events.FailedTest, runnerProblem bool, err error) {
	var notes []struct {
		Level   string `json:"annotation_level"`
		Title   string `json:"title"`
		Message string `json:"message"`
		Path    string `json:"path"`
	}
	if err := c.get(ctx, fmt.Sprintf("%s/check-runs/%d/annotations?per_page=50", repoPath(owner, name), checkRunID), &notes); err != nil {
		return nil, false, err
	}
	var out []events.FailedTest
	seen := map[string]bool{}
	failures, runner := 0, 0
	for _, n := range notes {
		if n.Level != "failure" {
			continue
		}
		failures++
		if isRunnerProblemNote(n.Title, n.Message) {
			runner++
			continue
		}
		if len(out) == maxFailedTests {
			continue
		}
		t := testName(n.Title, n.Message)
		if t == "" || seen[t] {
			continue
		}
		seen[t] = true
		out = append(out, events.FailedTest{Name: t, Path: events.SafeRepoFile(n.Path)})
	}
	if failures == 0 {
		var job unfinishedJob
		if err := c.get(ctx, fmt.Sprintf("%s/actions/jobs/%d", repoPath(owner, name), checkRunID), &job); err != nil {
			return out, false, nil // another app's check, or unread: counts as it did
		}
		return out, job.lostRunner(), nil
	}
	return out, runner == failures, nil
}

// testName is the test an annotation names: its title when it is one word
// (a test's name), else the name after "--- FAIL:" in the title or message.
func testName(title, message string) string {
	title = strings.TrimSpace(title)
	for _, s := range []string{title, message} {
		for _, line := range strings.Split(s, "\n") {
			if _, rest, ok := strings.Cut(line, "--- FAIL:"); ok {
				if f := strings.Fields(rest); len(f) > 0 {
					return capName(f[0])
				}
			}
		}
	}
	if title != "" && !strings.ContainsAny(title, " \t") {
		return capName(title)
	}
	return ""
}

func capName(s string) string {
	if len(s) > 80 {
		s = strings.ToValidUTF8(s[:80], "")
	}
	return s
}
