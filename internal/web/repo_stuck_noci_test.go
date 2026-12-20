package web

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// A pull request with no checks on its head shows as no_ci on Stuck now once
// the merge check last changed 30 minutes ago or more; one that "Needs no
// tests" covers doesn't (#170). Only saved facts are used.
func TestStuckNoCI(t *testing.T) {
	t.Parallel()

	for name, noTests := range map[string]bool{"no checks": false, "needs no tests": true} {
		app, _ := boardServer(t)
		now := app.Now()
		st := route.Status{InFlight: []route.InFlight{{Source: "PR #2", PR: 2}}}
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "none", noTests: noTests,
			Decision: mergerule.Decision{Outcome: mergerule.Outcome{Kind: mergerule.People, People: 1}, Needs: "A person approves."}})
		app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.MergeCheck, PR: 2})
		var got bool
		for _, it := range app.stuckNow(context.Background(), "acme/app", st, nil) {
			got = got || it.Kind == stuck.NoCI
		}
		if got == noTests {
			t.Errorf("%s: no_ci shown = %v", name, got)
		}
	}
}
