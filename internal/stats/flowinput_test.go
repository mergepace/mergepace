package stats

import (
	"strings"
	"testing"
	"time"
)

func TestFlowInputOfSumsDays(t *testing.T) {
	t.Parallel()
	d1 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	got := FlowInputOf([]FlowDay{
		{Date: d1, FolderWaits: 3, FolderWaitSeconds: 3600, FolderWaitLongest: 2000, Folders: map[string]int{"a": 2, "-": 1},
			TrainsFormed: 1, TrainSkipped: map[string]int{"ci": 2}, Deploys: 4, TestRunsQueued: 5, QueuedSeconds: 500, QueuedLongest: 300},
		{Date: d1.AddDate(0, 0, 1), FolderWaits: 2, FolderWaitSeconds: 600, FolderWaitLongest: 900, Folders: map[string]int{"a": 2},
			TrainSkipped: map[string]int{"ci": 1}, TestRunsQueued: 1, QueuedSeconds: 100, QueuedLongest: 100},
	})
	if got.FolderWaits.Times != 5 || got.FolderWaits.Total != 70*time.Minute || got.FolderWaits.Longest != 2000*time.Second {
		t.Fatalf("folder waits: %+v", got.FolderWaits)
	}
	if got.Folders["a"] != 4 || got.Folders["-"] != 1 || got.TrainSkipped["ci"] != 3 || !got.TrainForming || got.Deploys != 4 {
		t.Fatalf("counts: %+v", got)
	}
	if got.TestRuns != 6 || got.QueuedTotal != 600*time.Second || got.QueuedLongest != 300*time.Second {
		t.Fatalf("queued: %+v", got)
	}
}

func TestFlowInputOfLeavesUnsavedNumbersZero(t *testing.T) {
	t.Parallel()
	got := FlowInputOf([]FlowDay{{FolderWaits: 9, TestRunsQueued: 9, Deploys: 50}})
	if got.MergedAgentPulls != 0 || got.Merges != 0 || got.TrainOn || got.WaitedTogether != 0 || got.OpenLimit != 0 ||
		got.CatchUpRuns != 0 || got.QueuedMost != 0 || got.ReplacedRuns != 0 || got.MergesWithDeploy != 0 {
		t.Fatalf("numbers no row holds must stay zero: %+v", got)
	}
	if z := FlowInputOf(nil); z.FolderWaits.Times != 0 || z.TestRuns != 0 || z.Folders != nil {
		t.Fatalf("no days: %+v", z)
	}
}

func TestRunnerWaitLeavesOutBusiestWhenNotSaved(t *testing.T) {
	t.Parallel()
	s, ok := runnerWait(SuggestInput{Flow: FlowInput{TestRuns: 12, QueuedTotal: 12 * 15 * time.Minute}})
	if !ok || s.Sentence == "" {
		t.Fatalf("rule 23 should show: %+v", s)
	}
	if want := "waited 15 min for a free test machine: add a test machine"; !strings.Contains(s.Sentence, want) {
		t.Fatalf("sentence %q lacks %q", s.Sentence, want)
	}
}
