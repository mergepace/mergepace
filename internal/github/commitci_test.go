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

// namedChecksHost answers the head's check runs as given (name, app ID,
// conclusion) and no commit status.
func namedChecksHost(t *testing.T, runs [][3]string) *Client {
	t.Helper()
	srv := githubtest.NewServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			var out []string
			for _, run := range runs {
				out = append(out, fmt.Sprintf(`{"name":%q,"status":"completed","conclusion":%q,"completed_at":"2026-12-13T21:00:00Z","app":{"id":%s,"slug":"github-actions"}}`, run[0], run[2], run[1]))
			}
			fmt.Fprintf(w, `{"total_count":%d,"check_runs":[%s]}`, len(out), strings.Join(out, ","))
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"state":"pending","total_count":0}`)
		default:
			http.NotFound(w, r)
		}
	}))
	return &Client{BaseURL: srv.URL, HTTP: githubtest.HTTP(srv)}
}

// #6574: a duplicate run of the same workflow, cancelled by its concurrency
// group while its twin passed on the same commit, doesn't make CI stopped.
func TestCommitCIPassedTwinOutweighsCancelled(t *testing.T) {
	for _, tc := range []struct {
		name string
		runs [][3]string
		want string
	}{
		{"cancelled then passed", [][3]string{{"test (all)", "15368", "cancelled"}, {"test (all)", "15368", "success"}}, ChecksPassing},
		{"passed then cancelled", [][3]string{{"test (all)", "15368", "success"}, {"test (all)", "15368", "cancelled"}}, ChecksPassing},
		{"only cancelled", [][3]string{{"test (all)", "15368", "cancelled"}}, ChecksStopped},
		{"another name passed", [][3]string{{"lint", "15368", "success"}, {"test (all)", "15368", "cancelled"}}, ChecksStopped},
		{"same name, another app passed", [][3]string{{"test (all)", "15368", "cancelled"}, {"test (all)", "999", "success"}}, ChecksStopped},
		{"stale twin", [][3]string{{"test (all)", "15368", "stale"}, {"test (all)", "15368", "success"}}, ChecksPassing},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := namedChecksHost(t, tc.runs)
			got, err := c.CommitChecks(context.Background(), "o", "r", "abc", "", 0)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}
}

// #7: a pull request whose only CI run was cancelled is stopped when the
// base branch requires that check, not pending: pending shows nothing on the
// board, so it sat for days. A required check that is not on the head at
// all, or has a cancelled run from another app than the one it is pinned
// to, stays pending (fail closed).
func TestCommitCIForRequiredCheckCancelled(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 15, 13, 0, 0, 0, time.UTC)
	cancelled := cancelledCI(now.Add(-15 * time.Minute).Format(time.RFC3339))
	for _, tc := range []struct {
		name string
		h    ciForHost
		want string
	}{
		{"required by name", ciForHost{runs: cancelled, rules: requires("ci")}, ChecksStopped},
		{"required, pinned to its app", ciForHost{runs: cancelled, rules: pinned("ci", 2)}, ChecksStopped},
		{"required, pinned to another app", ciForHost{runs: cancelled, rules: pinned("ci", 9)}, ChecksPending},
		{"another required check is missing", ciForHost{runs: cancelled, rules: requires("ci", "lint")}, ChecksPending},
		{"required check was never run", ciForHost{runs: cancelled, rules: requires("lint")}, ChecksPending},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := tc.h.client(t, now).CommitCIFor(context.Background(), "o", "r", "abc", "ci-0", 1, "main", nil, nil)
			if err != nil || got.State != tc.want {
				t.Fatalf("got %+v, %v; want %s", got, err, tc.want)
			}
			if tc.want == ChecksStopped && !got.StoppedSince.Equal(now.Add(-15*time.Minute)) {
				t.Fatalf("StoppedSince = %v, want the cancel's end", got.StoppedSince)
			}
		})
	}
}
