package web

import (
	"time"

	"github.com/mergepace/mergepace/internal/github"
	"github.com/mergepace/mergepace/internal/mergerule"
	"testing"

	"github.com/mergepace/mergepace/internal/route"
)

func TestReviewBlocksCountsChainsSecurityAndWait(t *testing.T) {
	t.Parallel()
	q := &route.Queue{
		PullChains: map[int]int{1: 5, 2: 1},
		Security:   map[int]bool{3: true},
	}
	// A chain of waits counts past the direct ones.
	if got := reviewBlocks(1, q, 1, false); got != 5 {
		t.Errorf("chain: got %d, want 5", got)
	}
	// Direct waits still count when no chain is known.
	if got := reviewBlocks(2, q, 2, false); got != 2 {
		t.Errorf("direct: got %d, want 2", got)
	}
	// A security pull request and one past the merge wait go first.
	if got := reviewBlocks(0, q, 3, false); got != dispatchBlocksMax {
		t.Errorf("security: got %d", got)
	}
	if got := reviewBlocks(0, q, 4, true); got != dispatchBlocksMax {
		t.Errorf("merge wait: got %d", got)
	}
	// Capped, and no queue means the direct count.
	q.PullChains[5] = dispatchBlocksMax * 3
	if got := reviewBlocks(0, q, 5, false); got != dispatchBlocksMax {
		t.Errorf("cap: got %d", got)
	}
	if got := reviewBlocks(4, nil, 6, false); got != 4 {
		t.Errorf("nil queue: got %d, want 4", got)
	}
}

// #1668: through the dispatcher's facts, a pull request's Blocks counts the
// whole chain of tasks behind it, not only the ones waiting for its files.
func TestRepoFactsBlocksCountsAfterChain(t *testing.T) {
	t.Parallel()

	h := newDispatchHost(t)
	h.set(func() {
		h.pulls = []string{agentPull(1, "h1", -time.Hour)}
		h.files = map[int]string{1: `[{"filename":"docs/a.md"}]`}
		h.bodies[1] = "Closes #11"
		h.issues = []string{
			`{"number":71,"title":"A","body":"Paths: docs/a.md","labels":[{"name":"agent-ready"}]}`,
			`{"number":72,"title":"B","body":"Paths: docs/z.md\nAfter: #71","labels":[{"name":"agent-ready"}]}`,
		}
	})
	h.app.keepAnswer(answer(1, "h1", github.ChecksPassing, mergerule.ReviewerAgent, false))
	f := h.facts(t)
	if len(f.WaitingReview) != 1 || f.WaitingReview[0].Blocks != 2 {
		t.Fatalf("waiting %+v, want #1 with Blocks 2 (the chain), where the direct count is 1", f.WaitingReview)
	}
}
