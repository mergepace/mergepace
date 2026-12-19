package web

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

const (
	// A job hit its time limit; the summary job failed after it (#84).
	stoppedRunJobs = `{"total_count":2,"jobs":[` +
		`{"status":"completed","conclusion":"timed_out","started_at":"2026-12-18T12:00:00Z","completed_at":"2026-12-18T12:05:00Z"},` +
		`{"status":"completed","conclusion":"failure","started_at":"2026-12-18T12:06:00Z","completed_at":"2026-12-18T12:06:10Z"}]}`
	// A test failed, nothing stopped.
	failedRunJobs = `{"total_count":1,"jobs":[{"status":"completed","conclusion":"failure","started_at":"2026-12-18T12:00:00Z","completed_at":"2026-12-18T12:02:00Z"}]}`
)

// #84: CI that didn't finish (a job timed out, then the summary job failed)
// starts no fixer, shows on the merge check and the Stuck page as CI that
// didn't finish, and a run whose job failed still starts a fixer.
func TestRepoFactsCIDidNotFinish(t *testing.T) {
	t.Parallel()
	const checks = `{"total_count":2,"check_runs":[` +
		`{"name":"test","status":"completed","conclusion":"timed_out","app":{"id":15368,"slug":"github-actions"}},` +
		`{"name":"ci","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`
	const runs = `{"total_count":1,"workflow_runs":[{"id":5,"status":"completed","conclusion":"failure","run_attempt":1}]}`
	for _, c := range []struct {
		name, jobs string
		start      bool
	}{
		{"timed out, then the summary failed", stoppedRunJobs, false},
		{"a job failed", failedRunJobs, true},
		{"not readable", `{"total_count":5,"jobs":[]}`, true},
	} {
		h := newDispatchHost(t)
		h.people = true
		h.set(func() {
			h.pulls = []string{agentPull(1, "h1", -time.Hour)}
			h.bodies[1] = "Closes #11"
			h.extra["/repos/acme/app/commits/h1/check-runs"] = checks
			h.extra["runs/h1"] = runs
			h.extra["/repos/acme/app/actions/runs/5/attempts/1/jobs"] = c.jobs
		})
		ans := answer(1, "h1", github.ChecksFailing, mergerule.ReviewerAgent, false)
		h.app.keepAnswer(ans)
		f := h.facts(t)
		if got := len(f.CIFailing) == 1; got != c.start {
			t.Fatalf("%s: CI failing %+v, want a fixer: %v", c.name, f.CIFailing, c.start)
		}
		var p stuck.PR
		for _, sp := range h.app.stuckPRs(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #1", PR: 1}}}, nil) {
			if sp.Number == 1 {
				p = sp
			}
		}
		if p.NotFinished == c.start {
			t.Fatalf("%s: Stuck sees CI that didn't finish %v, want %v", c.name, p.NotFinished, !c.start)
		}
		ans.Repo = "acme/app"
		ans.Outcome.Kind, ans.WaitsForCI = mergerule.Never, true
		title := h.app.checkRun(ans).Output.Title
		if (title == ciDidNotFinish) == c.start {
			t.Fatalf("%s: merge check title %q", c.name, title)
		}
	}
}

// #84: a failed run that only didn't finish is re-run once through the
// code host; a run whose job failed, the setting off, or jobs that can't be
// read write nothing.
func TestWebhookDidNotFinishRunRerunOnce(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, jobs string
		on         bool
		want       int32
	}{
		{"timed out, summary failed", stoppedRunJobs, true, 1},
		{"a job failed", failedRunJobs, true, 0},
		{"setting off", stoppedRunJobs, false, 0},
		{"jobs not all read", `{"total_count":5,"jobs":[]}`, true, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var reruns, writes atomic.Int32
			routes := githubtest.Routes{"/repos/acme/app/pulls/12": `{"number":12,"state":"open","head":{"sha":"aaaa11110000"}}`}
			gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/runs/9/rerun-failed-jobs"):
					reruns.Add(1)
					w.WriteHeader(http.StatusCreated)
				case r.Method != http.MethodGet:
					writes.Add(1)
					http.Error(w, "unexpected write", http.StatusTeapot)
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					fmt.Fprint(w, `{"total_count":2,"check_runs":[{"name":"test","status":"completed","conclusion":"timed_out","app":{"id":15368,"slug":"github-actions"}},{"name":"ci","status":"completed","conclusion":"failure","app":{"id":15368,"slug":"github-actions"}}]}`)
				case strings.HasSuffix(r.URL.Path, "/statuses"):
					fmt.Fprint(w, `[]`)
				case strings.HasSuffix(r.URL.Path, "/check-suites"):
					fmt.Fprint(w, `{"total_count":0,"check_suites":[]}`)
				case strings.HasSuffix(r.URL.Path, "/status"):
					fmt.Fprint(w, `{"state":"pending","total_count":0}`)
				case strings.HasSuffix(r.URL.Path, "/actions/runs"):
					fmt.Fprint(w, `{"total_count":1,"workflow_runs":[{"id":9,"status":"completed","conclusion":"failure","run_attempt":1}]}`)
				case strings.HasSuffix(r.URL.Path, "/jobs"):
					fmt.Fprint(w, c.jobs)
				default:
					routes.ServeHTTP(w, r)
				}
			}))
			client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
			leases, _ := lease.Open("")
			cfg := config.Default()
			cfg.CI.RerunStoppedOnPulls = c.on
			app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
			if err != nil {
				t.Fatal(err)
			}
			app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
			app.WebhookSecret = "s3cret"
			db := &savedOnce{}
			app.EventOnce = db
			srv := httptest.NewServer(app.Handler())
			defer srv.Close()
			body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},"workflow_run":{"id":9,` +
				`"name":"ci","head_branch":"fix","event":"pull_request","head_sha":"aaaa11110000","conclusion":"failure",` +
				`"run_attempt":1,"pull_requests":[{"number":12}]}}`
			for i := 0; i < 2; i++ { // the second is a redelivery
				if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
					t.Fatalf("delivery: %d", code)
				}
				app.mainFollowing().Wait()
				settleBackground(t, app)
			}
			if got := reruns.Load(); got != c.want {
				t.Errorf("%d re-runs, want %d", got, c.want)
			}
			if writes.Load() != 0 {
				t.Errorf("a write other than the re-run")
			}
		})
	}
}
