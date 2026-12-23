package route

import (
	"context"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/github"
)

func followUpIssue(n int, title string, age time.Duration, labels ...string) github.Issue {
	is := github.Issue{Number: n, Title: title, CreatedAt: now.Add(-age)}
	for _, l := range labels {
		is.Labels = append(is.Labels, github.Label{Name: l})
	}
	return is
}

// seeOpenIssues makes the router read the list of every open issue the way
// a decision about an After: line does.
func seeOpenIssues(t *testing.T, issues []github.Issue) *Router {
	t.Helper()
	lf := &listFake{fake: baseFake(), all: issues}
	r := newRouter(t, lf.fake)
	r.Src = lf
	l := &stateLookup{r: r, ctx: context.Background(), repo: "acme/app", budget: 5}
	l.state(1)
	if lf.allReads != 1 {
		t.Fatalf("read the open issues %d times, want 1", lf.allReads)
	}
	return r
}

// A planner start names the unlabeled follow-up issues open for over 48
// hours, oldest first, at most 10, from the list the router already read.
func TestWaitingFollowUpsNamesOldUnlabeled(t *testing.T) {
	t.Parallel()
	h := time.Hour
	issues := []github.Issue{
		followUpIssue(5, "Follow-ups from #4", 49*h),
		followUpIssue(6, "Follow-ups from #5", 100*h),
		followUpIssue(7, "Follow-ups from #6", 47*h),             // too young
		followUpIssue(8, "Follow-ups from #7", 200*h, "a-label"), // has a label
		followUpIssue(9, "Add a thing", 200*h),                   // not a follow-up
	}
	pr := followUpIssue(10, "Follow-ups from #8", 300*h)
	pr.PullRequest = &struct {
		URL string `json:"url"`
	}{URL: "x"}
	issues = append(issues, pr)
	r := seeOpenIssues(t, issues)
	got := r.WaitingFollowUps("Acme/App")
	if len(got) != 2 || got[0].Number != 6 || got[1].Number != 5 {
		t.Fatalf("waiting %+v, want #6 then #5", got)
	}
}

func TestWaitingFollowUpsAtMostTen(t *testing.T) {
	t.Parallel()
	var issues []github.Issue
	for i := 0; i < 15; i++ {
		issues = append(issues, followUpIssue(100+i, "Follow-ups from #1", time.Duration(100+i)*time.Hour))
	}
	got := seeOpenIssues(t, issues).WaitingFollowUps("acme/app")
	if len(got) != MaxWaitingFollowUps || got[0].Number != 114 {
		t.Fatalf("got %d, first %+v, want %d starting at #114", len(got), got, MaxWaitingFollowUps)
	}
}

// None waiting, or no list read yet or one read long ago: nothing is named.
func TestWaitingFollowUpsNamesNothing(t *testing.T) {
	t.Parallel()
	r := seeOpenIssues(t, []github.Issue{followUpIssue(5, "Follow-ups from #4", time.Hour)})
	if got := r.WaitingFollowUps("acme/app"); len(got) != 0 {
		t.Fatalf("a young one named: %+v", got)
	}
	if got := newRouter(t, baseFake()).WaitingFollowUps("acme/app"); got != nil {
		t.Fatalf("no list read, got %+v", got)
	}
	r = seeOpenIssues(t, []github.Issue{followUpIssue(5, "Follow-ups from #4", 99*time.Hour)})
	if len(r.WaitingFollowUps("acme/app")) != 1 {
		t.Fatal("a fresh list names it")
	}
	if got := r.WaitingFollowUps("other/app"); got != nil {
		t.Fatalf("another repository's list used: %+v", got)
	}
	at := now.Add(followUpListFresh)
	r.Now = func() time.Time { return at }
	if got := r.WaitingFollowUps("acme/app"); got != nil {
		t.Fatalf("an old list named %+v", got)
	}
}
