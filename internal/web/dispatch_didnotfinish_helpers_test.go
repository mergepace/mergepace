package web

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// stuckPR reads the Stuck line of pull request 1 in acme/app, the one the
// dispatcher tests open.
func stuckPR(h *dispatchHost) stuck.PR {
	var p stuck.PR
	for _, sp := range h.app.stuckPRs(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #1", PR: 1}}}, nil) {
		if sp.Number == 1 {
			p = sp
		}
	}
	return p
}

// deliverTwice sends a signed delivery and its redelivery, waiting for the
// background work after each.
func deliverTwice(t *testing.T, app *Server, url, event, body string) {
	t.Helper()
	for i := 0; i < 2; i++ {
		if code := deliver(t, url, event, body, sign("s3cret", body)); code != http.StatusNoContent {
			t.Fatalf("delivery: %d", code)
		}
		app.mainFollowing().Wait()
		settleBackground(t, app)
	}
}

// failingHeadHost is a dispatch host with one agent pull request whose head
// h1 has the given check runs, workflow runs and jobs.
func failingHeadHost(t *testing.T, checks, runs, jobs string) *dispatchHost {
	h := newDispatchHost(t)
	h.people = true
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.bodies[1] = "Closes #11"
		h.extra["/repos/acme/app/commits/h1/check-runs"] = checks
		h.extra["runs/h1"] = runs
		h.extra["/repos/acme/app/actions/runs/5/attempts/1/jobs"] = jobs
	})
	return h
}
