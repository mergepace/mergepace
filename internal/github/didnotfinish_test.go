package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

func TestDidNotFinishJobs(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	at := func(m int) *time.Time { v := t0.Add(time.Duration(m) * time.Minute); return &v }
	job := func(conclusion string, start, end int) unfinishedJob {
		j := unfinishedJob{Status: "completed", Conclusion: conclusion, StartedAt: *at(start)}
		if end >= 0 {
			j.CompletedAt = at(end)
		}
		return j
	}
	// lost is a job whose runner died: GitHub ends the job as failed and
	// leaves the step it was on unfinished. steps are its earlier steps.
	lost := func(start, end int, steps ...jobStep) unfinishedJob {
		j := job("failure", start, end)
		j.Steps = append(steps, jobStep{Status: "in_progress"})
		return j
	}
	failedStep := func(start, end int) unfinishedJob {
		j := job("failure", start, end)
		j.Steps = []jobStep{{Status: "completed", Conclusion: "success"}, {Status: "completed", Conclusion: "failure"}}
		return j
	}
	cases := []struct {
		name       string
		conclusion string
		jobs       []unfinishedJob
		want       bool
	}{
		{"timed out, summary failed after", "failure", []unfinishedJob{job("timed_out", 0, 5), job("skipped", 5, 5), job("failure", 6, 6)}, true},
		{"cancelled, summary failed after", "failure", []unfinishedJob{job("cancelled", 0, 5), job("failure", 5, 6)}, true},
		{"cancelled and nothing failed", "cancelled", []unfinishedJob{job("cancelled", 0, 5), job("skipped", 5, 5)}, true},
		{"stopped before any job ran", "cancelled", nil, true},
		{"a test failed before the stop ended", "failure", []unfinishedJob{job("cancelled", 0, 5), job("failure", 1, 3)}, false},
		{"failed job with no start time", "failure", []unfinishedJob{job("cancelled", 0, 5), {Status: "completed", Conclusion: "failure"}}, false},
		{"stop time unknown", "failure", []unfinishedJob{job("cancelled", 0, -1), job("failure", 6, 7)}, false},
		{"plain failure, no job stopped", "failure", []unfinishedJob{job("failure", 0, 2)}, false},
		{"no jobs on a failed run", "failure", nil, false},
		{"job still running", "failure", []unfinishedJob{{Status: "in_progress"}, job("cancelled", 0, 5)}, false},
		{"runner lost while setting up", "failure", []unfinishedJob{job("success", 0, 5), lost(6, 7)}, true},
		{"runner lost in a later step", "failure", []unfinishedJob{lost(0, 5, jobStep{Status: "completed", Conclusion: "success"})}, true},
		{"runner lost, summary failed after", "failure", []unfinishedJob{lost(0, 1), job("skipped", 1, 1), failedStep(2, 3)}, true},
		{"two runners lost", "failure", []unfinishedJob{lost(0, 4), lost(1, 2)}, true},
		{"runner lost after a step failed", "failure", []unfinishedJob{lost(0, 5, jobStep{Status: "completed", Conclusion: "failure"})}, false},
		{"runner lost and a test failed beside it", "failure", []unfinishedJob{lost(0, 5), failedStep(1, 3)}, false},
		{"runner lost, end unknown", "failure", []unfinishedJob{lost(0, -1)}, false},
		{"every step finished", "failure", []unfinishedJob{failedStep(0, 2)}, false},
		{"unknown job conclusion", "failure", []unfinishedJob{job("cancelled", 0, 5), job("action_required", 6, 7)}, false},
	}
	for _, tc := range cases {
		if got := didNotFinishJobs(tc.conclusion, tc.jobs); got != tc.want {
			t.Errorf("%s: didNotFinishJobs = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestClientDidNotFinish(t *testing.T) {
	t.Parallel()
	const stoppedJobs = `{"total_count":2,"jobs":[` +
		`{"status":"completed","conclusion":"timed_out","started_at":"2026-12-18T12:00:00Z","completed_at":"2026-12-18T12:05:00Z"},` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-18T12:06:00Z","completed_at":"2026-12-18T12:06:10Z"}]}`
	const lostRunner = `{"total_count":2,"jobs":[` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-18T12:00:00Z","completed_at":"2026-12-18T12:00:05Z","steps":[{"name":"Set up job","status":"in_progress","conclusion":null}]},` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-18T12:00:07Z","completed_at":"2026-12-18T12:00:10Z","steps":[{"name":"Summary","status":"completed","conclusion":"failure"}]}]}`
	const testFailed = `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","started_at":"2026-12-18T12:00:00Z","completed_at":"2026-12-18T12:02:00Z"}]}`
	for _, tc := range []struct {
		name, jobs string
		status     int
		want, err  bool
	}{
		{"timed out then summary failed", stoppedJobs, 200, true, false},
		{"runner lost then summary failed", lostRunner, 200, true, false},
		{"a test failed", testFailed, 200, false, false},
		{"more jobs than read", `{"total_count":9,"jobs":[]}`, 200, false, false},
		{"unreadable job list", `{"message":"nope"}`, 500, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					fmt.Fprint(w, `{"total_count":2,"check_runs":[{"name":"test","status":"completed","conclusion":"timed_out","app":{"id":15368,"slug":"github-actions"}},{"name":"ci","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`)
				case strings.HasSuffix(r.URL.Path, "/status"):
					fmt.Fprint(w, `{"state":"pending","total_count":0}`)
				case strings.HasSuffix(r.URL.Path, "/actions/runs"):
					fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"id":7,"status":"completed","conclusion":"failure","run_attempt":1}]}`)
				case strings.HasSuffix(r.URL.Path, "/jobs"):
					w.WriteHeader(tc.status)
					fmt.Fprint(w, tc.jobs)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
			ctx := context.Background()
			ci, err := c.CommitCI(ctx, "o", "r", "abc", "", 0)
			if err != nil || ci.State != ChecksFailing {
				t.Fatalf("CommitCI = %+v, %v; want failing", ci, err)
			}
			runs, err := c.HeadRuns(ctx, "o", "r", "abc")
			if err != nil {
				t.Fatal(err)
			}
			got, err := c.DidNotFinish(ctx, "o", "r", ci, runs)
			if got != tc.want || (err != nil) != tc.err {
				t.Errorf("DidNotFinish = %v, %v; want %v (error %v)", got, err, tc.want, tc.err)
			}
		})
	}
}

func TestDidNotFinishFailsClosed(t *testing.T) {
	t.Parallel()
	c := &Client{}
	runs := ActionsRuns{Total: 1, Runs: []ActionsRun{{ID: 1, Status: "completed", Conclusion: "failure"}}}
	failed := []FailedCheck{{Name: "ci", App: "github-actions"}}
	for name, ci := range map[string]CI{
		"passing":       {State: ChecksPassing},
		"status failed": {State: ChecksFailing, StatusFailed: true, Failed: failed},
		"other app":     {State: ChecksFailing, Failed: []FailedCheck{{Name: "x", App: "preview"}}},
		"more failed":   {State: ChecksFailing, FailedMore: true, Failed: failed},
		"none listed":   {State: ChecksFailing},
	} {
		if got, err := c.DidNotFinish(context.Background(), "o", "r", ci, runs); got || err != nil {
			t.Errorf("%s: DidNotFinish = %v, %v; want false, nil", name, got, err)
		}
	}
	more := ActionsRuns{Total: 5, Runs: runs.Runs}
	if got, _ := c.DidNotFinish(context.Background(), "o", "r", CI{State: ChecksFailing, Failed: failed}, more); got {
		t.Error("more runs than read: want false")
	}
}
