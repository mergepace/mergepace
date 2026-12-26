package web

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/config"
	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
)

// trackerPull is an open pull request on a person's branch (no agent's
// prefix, a person's account) whose description is body; fork puts its head
// in another repository.
func trackerPull(n int, head, body string, fork bool) string {
	from := "acme/app"
	if fork {
		from = "someone/app"
	}
	return fmt.Sprintf(`{"number":%d,"state":"open","created_at":"%s","updated_at":"%s","head":{"ref":"octo/work-%d","sha":"%s","repo":{"full_name":%q}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"octo"},"body":%q}`,
		n, dts(-48*time.Hour), dts(-time.Hour), n, head, from, body)
}

// claimsOn answers the saved claims as if an agent claimed only refs.
func claimsOn(refs ...string) func(context.Context, string, []string) ([]events.Event, error) {
	return func(_ context.Context, _ string, tasks []string) ([]events.Event, error) {
		var out []events.Event
		for _, task := range tasks {
			if slices.Contains(refs, task) {
				out = append(out, events.Event{Kind: events.ClaimGranted, Task: task})
			}
		}
		return out, nil
	}
}

// #976: a pull request on a person's branch whose description closes a task
// of a connected tracker an agent claimed ("Fixes LIN-482") is an agent's:
// it waits for a reviewer and counts, in the dispatcher and on the board.
// A ref nobody claimed, and the same text from a fork, change nothing.
func TestRepoFactsClaimedTrackerRefInDescription(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{
			trackerPull(7, "h7", "Fixes LIN-482: the login page.", false),
			trackerPull(8, "h8", "Fixes LIN-999", false),
			trackerPull(9, "h9", "Fixes LIN-482", true),
		}
	})
	for n := 7; n <= 9; n++ {
		h.app.keepAnswer(answer(n, fmt.Sprintf("h%d", n), github.ChecksPassing, mergerule.ReviewerAgent, false))
	}
	h.app.Router.AgentPull = h.app.AgentPull // as cmd/mergepace wires it

	// Nobody claimed LIN-482: every one is a person's.
	h.app.TaskClaims = claimsOn()
	if f := h.facts(t); f.AgentPulls != 0 {
		t.Fatalf("unclaimed: agent pulls %d, want 0", f.AgentPulls)
	}

	h.app.TaskClaims = claimsOn("LIN-482")
	h.app.Router.Invalidate("acme/app")
	f := h.facts(t)
	if f.AgentPulls < 1 || !slices.ContainsFunc(f.WaitingReview, func(w dispatch.PRHead) bool { return w.PR == 7 }) {
		t.Fatalf("claimed: waiting %+v, agent pulls %d; want #7 waiting and counted", f.WaitingReview, f.AgentPulls)
	}
	st, err := h.app.Router.Status(context.Background(), "acme/app")
	if err != nil {
		t.Fatal(err)
	}
	if st.AgentPulls != 1 {
		t.Fatalf("board: %d agent pull requests, want 1 (#7 only)", st.AgentPulls)
	}
}

// agentPull reads the refs a description names as the router does, from
// the open list and from a webhook's pull request alike (#976): a claimed
// one makes the pull request an agent's; a ref nobody claimed, or a fork's
// text, doesn't.
func TestAgentPullClosingRefs(t *testing.T) {
	t.Parallel()
	_, app, _ := mergeSite(t)
	app.TaskClaims = claimsOn("LIN-482")
	ctx := context.Background()
	for name, c := range map[string]struct {
		body string
		fork bool
		want bool
	}{
		"claimed tracker ref":        {"Fixes LIN-482", false, true},
		"claimed ref, any case word": {"resolved: LIN-482.", false, true},
		"ref nobody claimed":         {"Fixes LIN-999", false, false},
		"no closing word":            {"See LIN-482", false, false},
		"from a fork":                {"Fixes LIN-482", true, false},
	} {
		payload := `{"action":"opened","pull_request":` + trackerPull(5, "h5", c.body, c.fork) + `}`
		p := payloadPull([]byte(payload))
		if p == nil {
			t.Fatalf("%s: payload not read", name)
		}
		if got := app.agentPull(ctx, "acme/app", *p, config.Config{}); got != c.want {
			t.Errorf("%s: agent's %v, want %v (refs %q)", name, got, c.want, p.ClosingRefs)
		}
	}
	if p := payloadPull([]byte(`{"pull_request":` + trackerPull(5, "h5", "Fixes LIN-482 and closes #12", false) + `}`)); p == nil || !slices.Equal(p.ClosingRefs, []string{"LIN-482", "#12"}) {
		t.Fatalf("webhook refs = %+v, want LIN-482 and #12", p)
	}
}
