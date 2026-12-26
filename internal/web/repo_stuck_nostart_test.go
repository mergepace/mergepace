package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/codehost/githubhost/githubtest"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// A pull request whose CI waits only for required checks that never
// started on its head (its commit message skipped CI, say) shows as no_ci
// on Stuck now and in repo_status, naming the checks, from the last CI read
// of the head: Stuck now reads nothing new (#1358). One with a check still
// running doesn't.
func TestStuckRequiredChecksNeverStarted(t *testing.T) {
	t.Parallel()
	run := func(name, status, conclusion string) string {
		return `{"name":"` + name + `","status":"` + status + `","conclusion":"` + conclusion + `","app":{"id":2,"slug":"github-actions"}}`
	}
	for name, tc := range map[string]struct {
		runs string
		want bool
	}{
		"never started": {runs: run("CodeQL", "completed", "success"), want: true},
		"still running": {runs: run("CodeQL", "completed", "success") + "," + run("lint", "in_progress", ""), want: false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			routes := githubtest.Routes{
				"/repos/acme/app/commits/abc123/check-runs":   `{"total_count":1,"check_runs":[` + tc.runs + `]}`,
				"/repos/acme/app/commits/abc123/statuses":     `[]`,
				"/repos/acme/app/branches/main":               `{"name":"main","protected":false}`,
				"/repos/acme/app/commits/abc123/check-suites": `{"total_count":0,"check_suites":[]}`,
				"/repos/acme/app/rules/branches/main":         `[{"type":"required_status_checks","parameters":{"required_status_checks":[{"context":"test"}]}}]`,
			}
			gh := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reads.Add(1)
				routes.ServeHTTP(w, r)
			}))
			t.Cleanup(gh.Close)
			app, _ := boardServerOn(t, gh)
			// The merge check's own read of the head, as it made it.
			ci, err := app.GitHub.CommitCIFor(context.Background(), "acme", "app", "abc123", "", 0, "main", nil, nil)
			if err != nil || ci.State != github.ChecksPending {
				t.Fatalf("CI = %+v, %v", ci, err)
			}
			read := reads.Load()
			now := app.Now()
			st := route.Status{InFlight: []route.InFlight{{Source: "PR #2", PR: 2}}}
			app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: github.ChecksPending,
				Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 1}, Needs: "A person approves."}})
			app.Events.Add(events.Event{At: now.Add(-13 * time.Hour), Repo: "acme/app", Kind: events.MergeCheck, PR: 2})
			var got *stuck.Item
			for _, it := range app.stuckNow(context.Background(), "acme/app", st, nil) {
				if it.Kind == stuck.NoCI {
					got = &it
				}
			}
			if n := reads.Load() - read; n != 0 {
				t.Errorf("Stuck now read the code host %d times", n)
			}
			if (got != nil) != tc.want {
				t.Fatalf("no_ci shown = %v, want %v", got != nil, tc.want)
			}
			if got != nil && (!strings.Contains(got.Why, "`test`") || !strings.Contains(got.Fix, "words that skip CI")) {
				t.Errorf("item = %+v", *got)
			}
		})
	}
}
