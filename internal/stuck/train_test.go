package stuck

import (
	"strings"
	"testing"
	"time"
)

// A pull request in a running merge train, or waiting for it, isn't stuck
// before the train is, and is never told to merge by hand: that would throw
// the train's tests away.
func TestFindWaitsForTheTrain(t *testing.T) {
	t.Parallel()
	pr := func(train time.Duration) PR {
		return PR{Number: 5, MergeAllowed: true, AllowedSince: at(5 * time.Hour), Tests: TestsPassing, HeadPushed: at(6 * time.Hour),
			MergeHeld: "In merge train #80.", HoldWhy: "main moved", HoldSince: at(5 * time.Hour),
			Train: 80, TrainSince: at(train), TrainBranch: "mergepace/train/80"}
	}
	if got := Find(Facts{Now: now, PRs: []PR{pr(TrainStuckAfter - tick)}}); len(got) != 0 {
		t.Fatalf("a train that still runs: %+v, want nothing stuck", got)
	}
	got := Find(Facts{Now: now, PRs: []PR{pr(TrainStuckAfter + tick)}})
	if len(got) != 1 || got[0].Kind != ApprovedNotMerged {
		t.Fatalf("a train that runs too long: %+v, want one item", got)
	}
	if !strings.Contains(got[0].Why, "merge train #80") || !strings.Contains(got[0].Fix, "mergepace/train/80") || strings.HasPrefix(got[0].Fix, "Merge it") {
		t.Errorf("item %+v: want the train named, and no advice to merge by hand", got[0])
	}
	past := pr(TrainStuckAfter - tick)
	past.Train = 0
	if got := Find(Facts{Now: now, PRs: []PR{past}}); len(got) != 1 {
		t.Errorf("no train: %+v, want the usual item", got)
	}
}
