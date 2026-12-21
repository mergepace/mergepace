package web

import (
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

// A cancelled or never-started run of an open pull request's newest commit
// is re-run once, only with ci.rerun_stopped_on_pulls on; failed-test runs,
// older commits, second attempts and a redelivery never are.
func TestWebhookStoppedPullRunRerunOnce(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		var reruns, writes atomic.Int32
		routes := githubtest.Routes{
			"/repos/acme/app/pulls/12": `{"number":12,"state":"open","head":{"sha":"aaaa11110000"}}`,
		}
		gh := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/actions/runs/9/rerun-failed-jobs"):
				reruns.Add(1)
				w.WriteHeader(http.StatusCreated)
			case r.Method != http.MethodGet:
				writes.Add(1)
				http.Error(w, "unexpected write", http.StatusTeapot)
			default:
				routes.ServeHTTP(w, r)
			}
		}))
		client := &github.Client{BaseURL: gh.URL, HTTP: githubtest.HTTP(gh)}
		leases, _ := lease.Open("")
		cfg := config.Default()
		cfg.CI.RerunStoppedOnPulls = on
		app, err := New(client, cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
		if err != nil {
			t.Fatal(err)
		}
		app.Router = &route.Router{Src: client, Leases: leases, Config: cfg, Now: time.Now}
		app.WebhookSecret = "s3cret"
		db := &savedOnce{}
		app.EventOnce = db
		srv := serveApp(t, app)
		send := func(id, sha, conclusion string, attempt string) {
			t.Helper()
			body := `{"action":"completed","repository":{"full_name":"acme/app","default_branch":"main"},"workflow_run":{"id":` + id +
				`,"name":"ci","head_branch":"fix","event":"pull_request","head_sha":"` + sha + `","conclusion":"` + conclusion +
				`","run_attempt":` + attempt + `,"pull_requests":[{"number":12}]}}`
			if code := deliver(t, srv.URL, "workflow_run", body, sign("s3cret", body)); code != http.StatusNoContent {
				t.Fatalf("delivery: %d", code)
			}
			app.mainFollowing().Wait()
			settleBackground(t, app)
		}
		send("10", "aaaa11110000", "failure", "1")   // failed tests: never
		send("11", "aaaa11110000", "cancelled", "2") // second attempt: never
		send("12", "bbbb22220000", "cancelled", "1") // not the newest commit: never (id 12, head differs)
		send("9", "aaaa11110000", "cancelled", "1")  // the one
		send("9", "aaaa11110000", "cancelled", "1")  // redelivered: once
		want := int32(0)
		if on {
			want = 1
		}
		if got := reruns.Load(); got != want {
			t.Errorf("setting %v: %d re-runs, want %d", on, got, want)
		}
		if writes.Load() != 0 {
			t.Errorf("setting %v: a write other than the re-run", on)
		}
		// The re-run of the head is saved (#6227), so Stuck on any copy or
		// after a restart says "Run it again."; heads never re-run aren't.
		if got := db.has("acme/app", stoppedRerunHeadKey("aaaa11110000")); got != on {
			t.Errorf("setting %v: head's re-run saved %v", on, got)
		}
		if db.has("acme/app", stoppedRerunHeadKey("bbbb22220000")) {
			t.Errorf("setting %v: a head never re-run was saved", on)
		}
		srv.Close()
		gh.Close()
	}
}
