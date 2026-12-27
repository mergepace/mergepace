package stats

import (
	"fmt"
	"strings"
	"testing"

	"github.com/mergepace/mergepace/internal/events"
)

// approvals are the two ways a reviewer approves through Mergepace: as the
// general reviewer, and for one kind (#1535). The stats count them alike.
var approvals = []struct{ name, kind, detail string }{
	{"general", events.Approved, "aaaaaaaaaaaa"},
	{"one kind", events.KindApproved, "aaaaaaaaaaaa Database"},
}

// A pull request only a kind approved is reviewed, and the review is the
// agent's that made it.
func TestKindApprovalIsAReview(t *testing.T) {
	t.Parallel()
	for _, a := range approvals {
		t.Run(a.name, func(t *testing.T) {
			t.Parallel()
			f := new(fixture).
				withAgent(0, events.ClaimGranted, "x/builder", 0, "#1", "").
				withAgent(1, events.PROpened, "octo", 10, "#1", "agent b").
				withAgent(2, a.kind, "x/db-s-1111", 10, "", a.detail).
				withAgent(3, events.PRMerged, "octo", 10, "#1", "agent b")
			pulls := Pulls(f.evs, Timeline(f.evs, at(60)), at(60))
			if len(pulls) != 1 || !pulls[0].Reviewed || pulls[0].ChangesAsked != 0 {
				t.Errorf("pulls = %+v, want one, reviewed with no changes asked", pulls)
			}
			want := []string{
				"11-01 x/builder acct=false taken 1 back 0 prs 1 merged 1 asked 0 reviews 0",
				"11-01 x/db acct=false taken 0 back 0 prs 0 merged 0 asked 0 reviews 1",
			}
			if got := agentRows(f.evs, at(60)); strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// A reviewer that approved for a kind and asked can_merge is never taken
// for the pull request's builder.
func TestKindReviewerIsNotTheBuilder(t *testing.T) {
	t.Parallel()
	for _, a := range approvals {
		t.Run(a.name, func(t *testing.T) {
			t.Parallel()
			f := new(fixture).
				withAgent(0, events.PROpened, "octo", 10, "", "agent b").
				withAgent(1, events.CanMerge, "x/db", 10, "", "not_yet").
				withAgent(2, a.kind, "x/db", 10, "", a.detail).
				withAgent(3, events.PROpened, "octo", 11, "", "agent c").
				withAgent(4, events.CanMerge, "x/db", 11, "", "not_yet").
				withAgent(5, events.CanMerge, "x/builder", 11, "", "not_yet").
				withAgent(6, a.kind, "x/db", 11, "", a.detail)
			pulls := Pulls(f.evs, Timeline(f.evs, at(60)), at(60))
			if len(pulls) != 2 {
				t.Fatalf("got %d pulls, want 2", len(pulls))
			}
			if p := pulls[0]; p.Agent != "" || p.Account != "octo" {
				t.Errorf("#10: agent %q, account %q, want the account octo", p.Agent, p.Account)
			}
			if p := pulls[1]; p.Agent != "x/builder" {
				t.Errorf("#11: agent %q, want x/builder", p.Agent)
			}
		})
	}
}

// A run that approved for a kind did something: a start, and a visit, which
// is a reviewer's by its approval alone.
func TestKindApprovalRunDidSomething(t *testing.T) {
	t.Parallel()
	for _, a := range approvals {
		t.Run(a.name, func(t *testing.T) {
			t.Parallel()
			f := new(fixture).
				withAgent(2, a.kind, "x/db-s-91d2aa0c3e", 5, "", a.detail).
				withAgent(20, a.kind, "x/visitor", 6, "", a.detail)
			var got []string
			for _, r := range Runs([]StartInfo{start("s-91d2aa0c3e", RoleReviewer, 0, 0, -1)}, f.evs, at(300)) {
				got = append(got, fmt.Sprintf("%s idle=%v", describeRun(r), r.Idle()))
			}
			want := []string{
				`s-91d2aa0c3e "x/db" reviewer start=true did=true silent=false 0-2 [] idle=false`,
				`x/visitor@` + at(20).UTC().Format("2006-01-02T15:04:05Z") + ` "x/visitor" reviewer start=false did=true silent=false 20-20 [] idle=false`,
			}
			if strings.Join(got, "\n") != strings.Join(want, "\n") {
				t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

// A kind's approval of a pull request reverted later is a review later
// wrong, and one pull request approved both ways counts once.
func TestKindApprovalLaterWrong(t *testing.T) {
	t.Parallel()
	evs := []Event{
		uev(10, events.KindApproved, "x/db", "", 10, "aaaaaaaaaaaa Database"),
		uev(11, events.Approved, "x/rev", "", 10, "aaaaaaaaaaaa"),
		uev(20, events.KindApproved, "x/db", "", 11, "bbbbbbbbbbbb Database"),
		uev(50, events.PRMerged, "", "", 11, ""),
		uev(600, events.PRReverts, "", "", 40, "11"),
	}
	for i := range evs {
		evs[i].ID = int64(i + 1)
	}
	if got := UsageRollup("acme/app", evs, UsageInputs{}, at(900)).Numbers.ReviewsWrong; got != (ReviewsWrong{Approved: 2, Wrong: 1}) {
		t.Errorf("reviews wrong = %+v, want 2 approved and 1 wrong", got)
	}
}
