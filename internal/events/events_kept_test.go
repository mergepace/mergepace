package events

import (
	"testing"
	"time"
)

// A deleted leftover branch's history is kept as long as the other history
// a person may look back at (#1714): after a busy stretch of ordinary
// events, the old BranchDeleted event is still in KeptLonger.
func TestBranchDeletedKeptLonger(t *testing.T) {
	t.Parallel()
	if !keptLonger[BranchDeleted] {
		t.Fatal("BranchDeleted is not kept longer")
	}
	var l Log
	at := time.Date(2026, 12, 18, 12, 0, 0, 0, time.UTC)
	l.Add(Event{At: at, Repo: "acme/app", Kind: BranchDeleted, Task: "#12", Detail: BranchDeletedDetail("abc", BranchNeverMerged, "feat/12-x")})
	for i := range 3 * KeepPerRepo {
		l.Add(Event{At: at.Add(time.Minute), Repo: "acme/app", Kind: CIPassed, PR: i})
	}
	for _, e := range l.Recent("acme/app", KeepPerRepo) {
		if e.Kind == BranchDeleted {
			t.Fatalf("ordinary trim kept %+v", e)
		}
	}
	got := l.KeptLonger("acme/app")
	if len(got) != 1 || got[0].Kind != BranchDeleted {
		t.Fatalf("KeptLonger: %+v", got)
	}
}
