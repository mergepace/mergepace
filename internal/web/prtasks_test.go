package web

import (
	"context"
	"slices"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/github"
)

// A pull request that says "Part of #12" does task #12, so a claim of #12
// counts for Mergepace's merging (found when an approved pull request of a
// multi-part issue never merged).
func TestPRTasksPartOf(t *testing.T) {
	t.Parallel()

	var pd github.PullDetail
	pd.Head.Ref = "claude/12-x"
	pd.Base.Ref = "main"
	pd.Body = "Part of #12 (all but one item)."
	got := prTasks(pd)
	if want := []string{"claude/12-x", "#12"}; !slices.Equal(got, want) {
		t.Fatalf("prTasks = %v, want %v", got, want)
	}
}

// A tracker's task the description says it finishes, in any form
// route.ClosingRefs reads, is one of the pull request's tasks (#874); "#N"
// refs stay github.ClosedBy's (a negated one isn't a task), and nothing is
// listed twice.
func TestPRTasksTrackersTask(t *testing.T) {
	t.Parallel()

	var pd github.PullDetail
	pd.Head.Ref = "claude/x"
	pd.Base.Ref = "main"
	pd.Body = "Fixes LIN-482, closes: ENG-7 and done group/project#12. Doesn't fix #9. Fixes #3, fixes lin-482, Fixes mergepace:fix-main."
	got := prTasks(pd)
	want := []string{"claude/x", "#3", "mergepace:fix-main", "LIN-482", "ENG-7", "group/project#12"}
	if !slices.Equal(got, want) {
		t.Fatalf("prTasks = %v, want %v", got, want)
	}
}

// "Part of #12" only names the task: with no claim of #12 (or of its
// branch) through Mergepace, the pull request still isn't an agent's
// claimed work, so Mergepace doesn't merge it. A claim of another task
// doesn't count either.
func TestPartOfStillNeedsAClaim(t *testing.T) {
	t.Parallel()

	var pd github.PullDetail
	pd.Head.Ref = "claude/12-x"
	pd.Base.Ref = "main"
	pd.Body = "Part of #12 (all but one item)."
	s := &Server{Events: &events.Log{}}
	var asked []string
	s.TaskClaims = func(_ context.Context, _ string, tasks []string) ([]events.Event, error) {
		asked = tasks
		return []events.Event{{Repo: "acme/app", Kind: events.ClaimGranted, Task: "#13"}}, nil
	}
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Task: "#11"})
	if claimed, err := s.taskClaimed(context.Background(), "acme/app", prTasks(pd)); err != nil || claimed {
		t.Fatalf("no claim of #12: claimed %v, %v; want not claimed", claimed, err)
	}
	if !slices.Contains(asked, "#12") {
		t.Fatalf("saved claims asked for %v, want #12 among them", asked)
	}
	s.Events.Add(events.Event{Repo: "acme/app", Kind: events.ClaimGranted, Task: "#12"})
	if claimed, err := s.taskClaimed(context.Background(), "acme/app", prTasks(pd)); err != nil || !claimed {
		t.Fatalf("after a claim of #12: claimed %v, %v", claimed, err)
	}
}
