package web

import (
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

const (
	setupJobs = `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Set up job","status":"completed","conclusion":"failure"},{"name":"Run tests","status":"completed","conclusion":"skipped"}]}]}`
	// lostRunnerJobs: the runner died while the first job was being set up,
	// so the summary job after it failed too.
	lostRunnerJobs = `{"total_count":2,"jobs":[` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-23T16:50:27Z","completed_at":"2026-12-23T16:50:32Z","steps":[{"name":"Set up job","status":"in_progress","conclusion":null}]},` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-23T16:50:34Z","completed_at":"2026-12-23T16:50:38Z","steps":[{"name":"Summary","status":"completed","conclusion":"failure"}]}]}`
	// ownSetupJobs: the repository's own setup step (a composite action
	// checking the runner's disk) stopped the job, then the summary job
	// failed because of it (#816).
	ownSetupJobs = `{"total_count":2,"jobs":[` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-24T10:00:00Z","completed_at":"2026-12-24T10:01:00Z","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"Run ./.github/actions/check-disk","status":"completed","conclusion":"failure"},{"name":"Run tests","status":"completed","conclusion":"skipped"}]},` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-24T10:01:05Z","completed_at":"2026-12-24T10:01:20Z","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"All passed","status":"completed","conclusion":"failure"}]}]}`
	// ownSetupAndTests: the same step stopped one job, while a job beside
	// it failed its tests on its own.
	ownSetupAndTests = `{"total_count":2,"jobs":[` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-24T10:00:00Z","completed_at":"2026-12-24T10:01:00Z","steps":[{"name":"Run ./.github/actions/check-disk","status":"completed","conclusion":"failure"},{"name":"Run tests","status":"completed","conclusion":"skipped"}]},` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-24T10:00:00Z","completed_at":"2026-12-24T10:03:00Z","steps":[{"name":"Run tests","status":"completed","conclusion":"failure"}]}]}`
	testJobs = `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","steps":[{"name":"Set up job","status":"completed","conclusion":"success"},{"name":"Run tests","status":"completed","conclusion":"failure"}]}]}`
)

// A `failure` run whose failed jobs never reached a test is re-run once,
// like a stopped one; a real test failure, the setting off, a closed pull
// request, a newer push, a second attempt and unreadable jobs write nothing.
func TestWebhookSetupFailedPullRunRerunOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, jobs, pull string
		jobsStatus       int
		on               bool
		attempt          string
		want             int32
		named            []string // ci.setup_steps
	}{
		{"own setup step named", ownSetupJobs, "open", 200, true, "1", 1, []string{"Run ./.github/actions/check-disk"}},
		{"own setup step not named", ownSetupJobs, "open", 200, true, "1", 0, nil},
		{"own setup step named, setting off", ownSetupJobs, "open", 200, false, "1", 0, []string{"Run ./.github/actions/check-disk"}},
		{"own setup step named, a test failed beside it", ownSetupAndTests, "open", 200, true, "1", 0, []string{"Run ./.github/actions/check-disk"}},
		{"setup failed", setupJobs, "open", 200, true, "1", 1, nil},
		{"runner lost", lostRunnerJobs, "open", 200, true, "1", 1, nil},
		{"runner lost, setting off", lostRunnerJobs, "open", 200, false, "1", 0, nil},
		{"real test failure", testJobs, "open", 200, true, "1", 0, nil},
		{"setting off", setupJobs, "open", 200, false, "1", 0, nil},
		{"closed pull request", setupJobs, "closed", 200, true, "1", 0, nil},
		{"newer push", setupJobs, "newer", 200, true, "1", 0, nil},
		{"second attempt", setupJobs, "open", 200, true, "2", 0, nil},
		{"unreadable jobs", setupJobs, "open", 500, true, "1", 0, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var reruns, writes atomic.Int32
			head := "aaaa11110000"
			if c.pull == "newer" {
				head = "cccc33330000"
			}
			state := c.pull
			if state == "newer" {
				state = "open"
			}
			routes := githubtest.Routes{
				"/repos/acme/app/pulls/12": fmt.Sprintf(`{"number":12,"state":%q,"head":{"sha":%q}}`, state, head),
			}
			gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/runs/9/rerun-failed-jobs"):
					reruns.Add(1)
					w.WriteHeader(http.StatusCreated)
				case r.Method != http.MethodGet:
					writes.Add(1)
					http.Error(w, "unexpected write", http.StatusTeapot)
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					fmt.Fprint(w, `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`)
				case strings.HasSuffix(r.URL.Path, "/statuses"):
					fmt.Fprint(w, `[]`)
				case strings.HasSuffix(r.URL.Path, "/check-suites"):
					fmt.Fprint(w, `{"total_count":0,"check_suites":[]}`)
				case strings.HasSuffix(r.URL.Path, "/status"):
					fmt.Fprint(w, `{"state":"pending","total_count":0}`)
				case strings.HasSuffix(r.URL.Path, "/actions/runs"):
					fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"id":9,"status":"completed","conclusion":"failure","run_attempt":1}]}`)
				case strings.HasSuffix(r.URL.Path, "/jobs"):
					w.WriteHeader(c.jobsStatus)
					fmt.Fprint(w, c.jobs)
				default:
					routes.ServeHTTP(w, r)
				}
			}))
			client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
			leases, _ := lease.Open("")
			cfg := config.Default()
			cfg.CI.RerunStoppedOnPulls = c.on
			cfg.CI.SetupSteps = c.named
			app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
			app.WebhookSecret = "s3cret"
			db := &savedOnce{}
			app.EventOnce = db
			srv := serveApp(t, app)
			body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},"workflow_run":{"id":9,` +
				`"name":"ci","head_branch":"fix","event":"pull_request","head_sha":"aaaa11110000","conclusion":"failure",` +
				`"run_attempt":` + c.attempt + `,"pull_requests":[{"number":12}]}}`
			deliverTwice(t, app, srv.URL, "workflow_run", body) // the second is a redelivery
			if got := reruns.Load(); got != c.want {
				t.Errorf("%d re-runs, want %d", got, c.want)
			}
			if writes.Load() != 0 {
				t.Errorf("a write other than the re-run")
			}
			if got := db.has("acme/app", stoppedRerunHeadKey("aaaa11110000")); got != (c.want == 1) {
				t.Errorf("head's re-run saved %v, want %v", got, c.want == 1)
			}
		})
	}
}

// A git host that never answers the jobs read never holds the delivery:
// the read is saved work.
func TestWebhookSetupFailedPullJobsNeverAnswer(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/jobs"):
			select {
			case <-release:
			case <-r.Context().Done():
			}
			http.Error(w, "late", http.StatusInternalServerError)
		case strings.HasSuffix(r.URL.Path, "/pulls/12"):
			fmt.Fprint(w, `{"number":12,"state":"open","head":{"sha":"aaaa11110000"}}`)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			fmt.Fprint(w, `{"total_count":1,"check_runs":[{"name":"test","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`)
		case strings.HasSuffix(r.URL.Path, "/statuses"):
			fmt.Fprint(w, `[]`)
		case strings.HasSuffix(r.URL.Path, "/check-suites"):
			fmt.Fprint(w, `{"total_count":0,"check_suites":[]}`)
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"state":"pending","total_count":0}`)
		case strings.HasSuffix(r.URL.Path, "/actions/runs"):
			fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"id":9,"status":"completed","conclusion":"failure","run_attempt":1}]}`)
		default:
			http.NotFound(w, r)
		}
	}))
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	leases, _ := lease.Open("")
	cfg := config.Default()
	cfg.CI.RerunStoppedOnPulls = true
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	app.EventOnce = &savedOnce{}
	srv := serveApp(t, app)
	body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},"workflow_run":{"id":9,` +
		`"name":"ci","head_branch":"fix","event":"pull_request","head_sha":"aaaa11110000","conclusion":"failure",` +
		`"run_attempt":1,"pull_requests":[{"number":12}]}}`
	if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
		t.Fatalf("delivery: %d", code)
	}
	close(release)
	settleBackground(t, app)
}
