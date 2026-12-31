package web

import (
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
