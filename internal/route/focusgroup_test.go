package route

import (
	"slices"
	"testing"
)

// The focus order holds whatever else sorts the tasks: an agent's own tier
// and a folder with nothing open choose only among tasks of one focus
// label, and never put anything before an urgent task.
func TestFocusOrderHoldsThroughEverySort(t *testing.T) {
	t.Parallel()
	task := func(n, label, tier, path string, priority int) Task {
		return Task{Ref: n, SourceName: "github", labels: []string{label}, Tier: tier, Paths: []string{path}, Priority: priority}
	}
	tasks := mergeTasks([]Task{
		task("#1", "next", TierStrong, "idle/a.go", 0),
		task("#2", "now", TierStandard, "busy/a.go", 0),
		task("#3", "now", TierStandard, "idle/b.go", 0),
		task("#4", "security", TierStandard, "busy/b.go", 0),
		task("#5", "next", TierStandard, "busy/c.go", UrgentPriority),
	}, []string{"security", "now", "next"}, nil)
	got := refsOf(spreadFolders(preferTier(tasks, TierStrong), folderWorkOf([]InFlight{{PR: 9, agent: true, Paths: []string{"busy/z.go"}}})))
	if want := []string{"#5", "#4", "#3", "#2", "#1"}; !slices.Equal(got, want) {
		t.Errorf("handed out %q, want %q", got, want)
	}
}
