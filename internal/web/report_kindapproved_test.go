package web

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// The Report's Reviews filter lists an approval made for one kind (#1535),
// and no other filter does.
func TestReviewsFilterShowsKindApproval(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{events.Approved, events.KindApproved, events.Review} {
		for _, show := range []string{"merged", "problems", "reviews", "tasks", "changes"} {
			if got, want := inFilter(events.Event{Kind: kind, PR: 7}, show), show == "reviews"; got != want {
				t.Errorf("inFilter(%s, %s) = %v, want %v", kind, show, got, want)
			}
		}
	}
}

// The team report takes a kind's approval as a verdict on its commit: it is
// the first review, and a second verdict on the same commit is the same
// round.
func TestTeamReportCountsKindApproval(t *testing.T) {
	t.Parallel()
	to := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	ev := func(minutes int, kind string, pr int, detail string) events.Event {
		return events.Event{At: to.Add(-3*time.Hour + time.Duration(minutes)*time.Minute), Repo: "acme/app", Kind: kind, PR: pr, Detail: detail}
	}
	rep := buildTeamReport(teamFacts{Repo: "acme/app", From: to.Add(-24 * time.Hour), To: to, Events: []events.Event{
		ev(0, events.PROpened, 10, ""),
		ev(30, events.KindApproved, 10, "abc1234 Database"), // short: only the cut leaves a commit
		ev(40, events.Approved, 10, "abc1234"),
		ev(0, events.PROpened, 11, ""),
		ev(50, events.KindApproved, 11, "bbbbbbbbbbbbcccc Database"),
	}})
	if len(rep.Pulls.List) != 2 {
		t.Fatalf("pulls = %+v, want 2", rep.Pulls.List)
	}
	for i, want := range []int{30, 50} {
		p := rep.Pulls.List[i]
		if p.FirstReviewMinutes == nil || *p.FirstReviewMinutes != want || p.ReviewRounds != 1 {
			t.Errorf("#%d: %+v, want a first review after %d minutes and 1 round", p.PR, p, want)
		}
	}
}
