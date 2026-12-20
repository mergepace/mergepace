package web

import (
	"crypto/rand"
	"crypto/rsa"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/ghapp"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/lease"
	"github.com/mergepace/mergepace/internal/route"
)

// A re-run that passes after a failure writes the flaky test's issue once,
// linking the run on the code host's own address (an Enterprise server's,
// here the test host's), and a redelivery writes nothing more.
func TestWebhookWorkflowRerunWritesFlakyIssueOnce(t *testing.T) {
	t.Parallel()

	routes := githubtest.Routes{
		"/repos/acme/app/check-runs/1/annotations": `[{"annotation_level":"failure","title":"","message":"--- FAIL: TestRace (0.1s)"}]`,
	}
	gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/commits/aaaa11110000/check-runs") {
			io.WriteString(w, `{"check_runs":[
				{"id":1,"name":"test","status":"completed","conclusion":"failure","started_at":"2026-11-16T10:00:00Z"},
				{"id":2,"name":"test","status":"completed","conclusion":"success","started_at":"2026-11-16T10:20:00Z"}]}`)
			return
		}
		routes.ServeHTTP(w, r)
	}))
	defer gh.Close()
	client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
	leases, _ := lease.Open("")
	cfg := config.Default()
	app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	app.App = ghapp.New(99, key, gh.URL)
	app.App.HTTP = githubtest.HTTP(gh)
	app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
	app.WebhookSecret = "s3cret"
	host := newFakeFlakyHost()
	app.StatusIssues = host
	app.RepoFiles = fakeRepoFiles{file: config.FlakyIssuesLines, found: true}
	web := app.webBase()
	if web == defaultWebBase {
		t.Fatalf("the test host's web address is %q, want another than github.com", web)
	}
	srv := serveApp(t, app)

	body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},"workflow_run":{"id":9,"name":"ci","head_branch":"fix","event":"pull_request","head_sha":"aaaa11110000","conclusion":"success","run_attempt":2,"pull_requests":[{"number":12}]}}`
	for range 2 { // the second is a redelivery
		if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
		app.mainFollowing().Wait()
	}
	if got := host.took(); got != "open Flaky test: TestRace" {
		t.Fatalf("wrote %q, want one issue", got)
	}
	if len(host.bodies) != 1 || !strings.Contains(host.bodies[0], web+"/acme/app/actions/runs/9") || strings.Contains(host.bodies[0], "https://github.com/") {
		t.Errorf("the issue doesn't link the run on %s:\n%v", web, host.bodies)
	}
}
