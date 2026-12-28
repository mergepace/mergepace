package web

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/dispatch"
	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"github.com/mergepace/mergepace/internal/route"
	"github.com/mergepace/mergepace/internal/stuck"
)

// A rule that waits for a reviewer's answer puts the pull request among
// those a reviewer is started for, an agent's and a person's alike, whatever
// the merge rules ask; answered, it leaves the list (#1520).
func TestRepoFactsRuleWaitsForAReviewer(t *testing.T) {
	t.Parallel()
	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour), agentPull(2, "h2", -time.Hour), agentPull(3, "h3", -time.Hour), agentPull(5, "h5", -time.Hour),
			`{"number":6,"state":"open","updated_at":"` + dts(-time.Hour) + `","head":{"ref":"feature/x","sha":"h6","repo":{"full_name":"acme/app"}},"base":{"ref":"main","repo":{"full_name":"acme/app"}},"user":{"login":"alex"}}`}
	})
	waits := func(pr int, head, kind string, on bool) {
		ans := answer(pr, head, github.ChecksPassing, kind, false)
		ans.rulesWait = on
		h.app.keepAnswer(ans)
	}
	waiting := func() []int {
		var out []int
		for _, w := range h.facts(t).WaitingReview {
			out = append(out, w.PR)
		}
		slices.Sort(out)
		return out
	}
	waits(1, "h1", mergerule.People, true)
	waits(2, "h2", mergerule.AgentMerges, true)
	waits(3, "h3", mergerule.ReviewerAgent, true)
	waits(5, "h5", mergerule.People, false)
	waits(6, "h6", mergerule.People, true)
	if got := waiting(); !slices.Equal(got, []int{1, 2, 3, 6}) {
		t.Fatalf("waiting for a reviewer: %v", got)
	}
	waits(1, "h1", mergerule.People, false)
	waits(6, "h6", mergerule.People, false)
	if got := waiting(); !slices.Equal(got, []int{2, 3}) {
		t.Fatalf("after the answers: %v", got)
	}
	if f := h.facts(t); slices.ContainsFunc(f.ReadyToMerge, func(p dispatch.PRHead) bool { return p.PR == 2 }) {
		t.Error("a pull request whose rule waits counts as ready to merge")
	}
}

// With no connection that may review, Needs you says that no reviewer comes
// and what to do about it: for a rule, that is on Knowledge too.
func TestRuleWaitsWithNoReviewerConnected(t *testing.T) {
	t.Parallel()
	for name, out := range ruleOutcomes {
		app, _ := boardServer(t)
		now := time.Now()
		app.Launch.Store = &launchStore{}
		app.keepAnswer(mergeAnswer{Repo: "acme/app", PR: 2, Head: "abc123", Checked: now, CI: "passing", rulesWait: true,
			Decision: mergerule.Decision{Outcome: out, Needs: "Something."}})
		app.Events.Add(events.Event{At: now.Add(-2 * time.Hour), Repo: "acme/app", Kind: events.CIPassed, PR: 2})
		items := app.stuckNow(context.Background(), "acme/app", route.Status{InFlight: []route.InFlight{{Source: "PR #2", PR: 2}}}, nil)
		i := slices.IndexFunc(items, func(it stuck.Item) bool { return it.Kind == stuck.StartBlocked })
		if i < 0 || items[i].Fix != stuck.NoReviewerRulesFix || !strings.Contains(items[i].Why, "wait") {
			t.Errorf("%s: %+v", name, items)
		}
	}
}
