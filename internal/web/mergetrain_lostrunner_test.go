package web

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/github"
)

// A train's CI that failed only because a runner died is stopped, not
// failed, so the same train is tested again and nobody is blamed
// (trainStopped). A real failure, or jobs that can't be read, stay failed.
func TestTrainCIReadsALostRunnerAsStopped(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, jobs string
		status     int
		want       string
	}{
		{"runner lost", lostRunnerJobs, 200, github.ChecksStopped},
		{"a test failed", testJobs, 200, github.ChecksFailing},
		{"unreadable jobs", lostRunnerJobs, 500, github.ChecksFailing},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					fmt.Fprint(w, `{"total_count":1,"check_runs":[{"name":"ci","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`)
				case strings.HasSuffix(r.URL.Path, "/statuses"), strings.Contains(r.URL.Path, "/rules/branches/"):
					fmt.Fprint(w, `[]`)
				case strings.HasSuffix(r.URL.Path, "/check-suites"):
					fmt.Fprint(w, `{"total_count":0,"check_suites":[]}`)
				case strings.HasSuffix(r.URL.Path, "/status"):
					fmt.Fprint(w, `{"state":"pending","total_count":0}`)
				case strings.HasSuffix(r.URL.Path, "/branches/main"):
					fmt.Fprint(w, `{"name":"main","protected":false}`)
				case strings.HasSuffix(r.URL.Path, "/actions/runs"):
					fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"id":9,"status":"completed","conclusion":"failure","run_attempt":1}]}`)
				case strings.HasSuffix(r.URL.Path, "/jobs"):
					w.WriteHeader(c.status)
					fmt.Fprint(w, c.jobs)
				default:
					http.NotFound(w, r)
				}
			}))
			ops := serverTrainOps{&Server{GitHub: &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}}}
			state, _, err := ops.ci(context.Background(), "acme/app", "main", "aaaa11110000")
			if err != nil || state != c.want {
				t.Fatalf("CI on the train reads %q (%v), want %q", state, err, c.want)
			}
		})
	}
}
