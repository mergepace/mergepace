package web

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// A fix for a pull request whose claim was just given back starts at once
// when its tests failed (or a review asked for changes) after the give-back,
// and still waits the grace when nothing did, or the failure is older.
func TestRepoFactsFixNowAfterHandIn(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		kind   string
		detail string
		after  time.Duration // the event, after the give-back (none when 0)
		held   bool
	}{
		{"tests failed after the give-back", events.CIFailed, "", 14 * time.Second, false},
		{"changes asked after the give-back", events.Review, "changes_asked h1", 14 * time.Second, false},
		{"tests failed before the give-back", events.CIFailed, "", -14 * time.Second, true},
		{"nothing happened", "", "", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newDispatchHost(t)
			h.app.Router.Events = h.app.Events // as cmd/mergepace/wire.go sets it
			h.set(func() {
				h.pulls = []string{strings.Replace(agentPull(1, "h1", -time.Hour), `"state":"open",`, `"state":"open","body":"Closes #11",`, 1)}
				h.bodies[1] = "Closes #11"
			})
			a := answer(1, "h1", github.ChecksNone, mergerule.ReviewerAgent, false)
			a.conflict, a.base, a.conflictAt = true, "main", dispatchNow.Add(-time.Hour)
			h.app.keepAnswer(a)
			at := dispatchNow.Add(-time.Minute)
			h.leases.Now = func() time.Time { return at }
			l, err := h.leases.Grant("acme/app", "builder-1", "#11", []string{"a.go"}, time.Hour, at)
			if err != nil {
				t.Fatal(err)
			}
			if err := h.leases.Release(l.ID); err != nil {
				t.Fatal(err)
			}
			h.leases.Now = h.clock
			if tc.kind != "" {
				h.app.Events.Add(events.Event{At: at.Add(tc.after), Repo: "acme/app", Kind: tc.kind, Detail: tc.detail, PR: 1})
			}
			f := h.facts(t)
			if len(f.Conflicts) != 1 || f.Conflicts[0].TaskHeld != tc.held {
				t.Fatalf("conflicts: %+v, want task held %v", f.Conflicts, tc.held)
			}
		})
	}
}
