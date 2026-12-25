package github

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
)

func setupJob(steps ...[2]string) cleanupJob {
	j := cleanupJob{Status: "completed", Conclusion: "failure"}
	for _, s := range steps {
		j.Steps = append(j.Steps, struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		}{s[0], "completed", s[1]})
	}
	return j
}

// timedJob is j with when it started and ended, as minutes after 10:00.
func timedJob(j cleanupJob, started, ended int) cleanupJob {
	base := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	j.StartedAt = base.Add(time.Duration(started) * time.Minute)
	end := base.Add(time.Duration(ended) * time.Minute)
	j.CompletedAt = &end
	return j
}

func TestSetupOnlyJobs(t *testing.T) {
	t.Parallel()
	const disk = "Run ./.github/actions/check-disk"
	named := []string{disk}
	ok := setupJob([2]string{"Set up job", "failure"}, [2]string{"Run tests", "skipped"}, [2]string{"Complete job", "success"})
	own := setupJob([2]string{"Set up job", "success"}, [2]string{disk, "failure"}, [2]string{"Run tests", "skipped"}, [2]string{"Post " + disk, "skipped"}, [2]string{"Complete job", "success"})
	summary := setupJob([2]string{"Set up job", "success"}, [2]string{"Check results", "failure"}, [2]string{"Complete job", "success"})
	tests := setupJob([2]string{"Set up job", "success"}, [2]string{"Run tests", "failure"})
	cases := []struct {
		name  string
		jobs  []cleanupJob
		named []string
		want  string
	}{
		{"set up job failed", []cleanupJob{ok}, nil, "Set up job"},
		{"containers failed", []cleanupJob{setupJob([2]string{"Set up job", "success"}, [2]string{"Initialize containers", "failure"}, [2]string{"Run tests", "skipped"}, [2]string{"Post Run actions/checkout", "skipped"}, [2]string{"Complete job", "failure"})}, nil, "Initialize containers"},
		{"passed job beside it", []cleanupJob{{Status: "completed", Conclusion: "success"}, ok}, nil, "Set up job"},
		{"named step failed", []cleanupJob{own}, named, disk},
		{"the same step, not named", []cleanupJob{own}, nil, ""},
		{"another step named", []cleanupJob{own}, []string{"Run ./.github/actions/other"}, ""},
		{"named step with the summary job after it", []cleanupJob{timedJob(own, 0, 2), timedJob(own, 0, 3), timedJob(summary, 3, 4)}, named, disk},
		{"built-in setup with the summary job after it", []cleanupJob{timedJob(ok, 0, 1), timedJob(summary, 2, 3)}, nil, "Set up job"},
		{"summary job started before a setup failure ended", []cleanupJob{timedJob(own, 0, 5), timedJob(summary, 3, 6)}, named, ""},
		{"summary job's start not known", []cleanupJob{timedJob(own, 0, 2), summary}, named, ""},
		{"a setup failure's end not known", []cleanupJob{own, timedJob(summary, 3, 4)}, named, ""},
		{"two jobs after the setup failure", []cleanupJob{timedJob(own, 0, 2), timedJob(summary, 3, 4), timedJob(tests, 3, 5)}, named, ""},
		{"a job beside it failed on its own", []cleanupJob{timedJob(own, 0, 2), timedJob(tests, 0, 3)}, named, ""},
		{"only a summary job failed", []cleanupJob{timedJob(summary, 3, 4)}, named, ""},
		{"test step ran after the named step failed", []cleanupJob{setupJob([2]string{disk, "failure"}, [2]string{"Run tests", "success"})}, named, ""},
		{"test step failed before the named step", []cleanupJob{setupJob([2]string{"Run tests", "failure"}, [2]string{disk, "failure"})}, named, ""},
		{"named step passed, test failed", []cleanupJob{setupJob([2]string{disk, "success"}, [2]string{"Run tests", "failure"})}, named, ""},
		{"test step failed", []cleanupJob{tests}, nil, ""},
		{"test ran after setup failure", []cleanupJob{setupJob([2]string{"Set up job", "failure"}, [2]string{"Run tests", "success"})}, nil, ""},
		{"mix of setup and test failures", []cleanupJob{ok, tests}, nil, ""},
		{"no step shows it", []cleanupJob{{Status: "completed", Conclusion: "failure"}}, nil, ""},
		{"step unfinished", []cleanupJob{{Status: "completed", Conclusion: "failure", Steps: []struct {
			Name       string `json:"name"`
			Status     string `json:"status"`
			Conclusion string `json:"conclusion"`
		}{{Name: "Set up job", Status: "in_progress"}}}}, nil, ""},
		{"cancelled job", []cleanupJob{{Status: "completed", Conclusion: "cancelled"}}, nil, ""},
		{"no jobs", nil, named, ""},
		{"an empty name names nothing", []cleanupJob{setupJob([2]string{"", "failure"}, [2]string{"Run tests", "skipped"})}, []string{""}, ""},
	}
	for _, tc := range cases {
		got, ok := setupOnlyJobs(tc.jobs, tc.named)
		if got != tc.want || ok != (tc.want != "") {
			t.Errorf("%s: setupOnlyJobs = %q, %v; want %q", tc.name, got, ok, tc.want)
		}
	}
}

func TestClientSetupOnly(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, jobs, want string
		status           int
		err              bool
	}{
		{"set up job failed", `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Set up job","status":"completed","conclusion":"failure"},{"name":"Initialize containers","status":"completed","conclusion":"skipped"},{"name":"Test","status":"completed","conclusion":"skipped"}]}]}`, "Set up job", 200, false},
		{"named step failed, then the summary job", `{"total_count":2,"jobs":[` +
			`{"status":"completed","conclusion":"failure","started_at":"2026-12-24T10:00:00Z","completed_at":"2026-12-24T10:01:00Z","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"Run ./.github/actions/check-disk","status":"completed","conclusion":"failure"},{"name":"Test","status":"completed","conclusion":"skipped"}]},` +
			`{"status":"completed","conclusion":"failure","started_at":"2026-12-24T10:01:05Z","completed_at":"2026-12-24T10:01:20Z","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"All passed","status":"completed","conclusion":"failure"}]}]}`, "Run ./.github/actions/check-disk", 200, false},
		{"test failed", `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"Test","status":"completed","conclusion":"failure"}]}]}`, "", 200, false},
		{"more jobs than read", `{"total_count":9,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Set up job","status":"completed","conclusion":"failure"}]}]}`, "", 200, false},
		{"unreadable job list", `{"message":"nope"}`, "", 500, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var jobReads atomic.Int32
			srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					fmt.Fprint(w, `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`)
				case strings.HasSuffix(r.URL.Path, "/status"):
					fmt.Fprint(w, `{"state":"pending","total_count":0}`)
				case strings.HasSuffix(r.URL.Path, "/actions/runs"):
					fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"id":7,"status":"completed","conclusion":"failure","run_attempt":1}]}`)
				case strings.HasSuffix(r.URL.Path, "/jobs"):
					jobReads.Add(1)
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
			got, err := c.SetupOnly(ctx, "o", "r", ci, runs, []string{"Run ./.github/actions/check-disk"})
			if got != tc.want || (err != nil) != tc.err {
				t.Errorf("SetupOnly = %q, %v; want %q (error %v)", got, err, tc.want, tc.err)
			}
			if !tc.err && jobReads.Load() != 1 {
				t.Errorf("job reads = %d, want 1 (the same as CleanupOnly)", jobReads.Load())
			}
		})
	}
}

func TestClientSetupFailedAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, job string
		status    int
		want, err bool
	}{
		{"set up job failed", `{"status":"completed","conclusion":"failure","steps":[{"name":"Set up job","status":"completed","conclusion":"failure"},{"name":"Test","status":"completed","conclusion":"skipped"}]}`, 200, true, false},
		{"named step failed", `{"status":"completed","conclusion":"failure","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"Run ./.github/actions/check-disk","status":"completed","conclusion":"failure"},{"name":"Test","status":"completed","conclusion":"skipped"}]}`, 200, true, false},
		{"test failed", `{"status":"completed","conclusion":"failure","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"Test","status":"completed","conclusion":"failure"}]}`, 200, false, false},
		{"job not finished", `{"status":"in_progress","conclusion":"","steps":[{"name":"Set up job","status":"completed","conclusion":"failure"}]}`, 200, false, false},
		{"unreadable job", `{"message":"nope"}`, 500, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/actions/jobs/9") {
					http.NotFound(w, r)
					return
				}
				w.WriteHeader(tc.status)
				fmt.Fprint(w, tc.job)
			}))
			defer srv.Close()
			c := &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
			got, err := c.SetupFailedAttempt(context.Background(), "o", "r", 9, []string{"Run ./.github/actions/check-disk"})
			if got != tc.want || (err != nil) != tc.err {
				t.Errorf("SetupFailedAttempt = %v, %v; want %v (error %v)", got, err, tc.want, tc.err)
			}
		})
	}
}
