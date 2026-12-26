package dispatch

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// reviewersFor is Decide's start for waiting heads 1..n, with `running`
// reviewers already at work (each holds the next head), RunReviews runs and
// ReviewParallel limit. fixMain names a head that is the fix-main pull request.
func reviewersFor(n, running, runs, limit, fixMain int, unhanded bool) Decision {
	f := base()
	f.RunReviews, f.ReviewParallel = runs, limit
	for i := 1; i <= n; i++ {
		h := fmt.Sprintf("head%d", i)
		f.WaitingReview = append(f.WaitingReview, PRHead{PR: i, Head: h, FixMain: i == fixMain, WaitingSince: ago(time.Duration(100-i) * time.Minute)})
	}
	for i := 0; i < running; i++ {
		id := fmt.Sprintf("s-00000000b%d", i)
		pr := n - i // the newest heads, so the oldest are still to start
		h := fmt.Sprintf("head%d", pr)
		f.Starts = append(f.Starts, Start{ID: id, Role: RoleReviewer, Rule: RuleReview, PR: pr, Head: h, At: ago(5 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)})
		if !unhanded {
			f.ReviewEvents = append(f.ReviewEvents, HandoutEvent("acme/app", Handout{PR: pr, Head: h, StartID: id, At: ago(4 * time.Minute)}))
		}
	}
	f.Handouts = LiveHandouts(f.ReviewEvents, now)
	return Decide(f)
}

func TestDecideReviewersInProportion(t *testing.T) {
	t.Parallel()
	// 7 waiting heads, 5 reviews per run, 4 at once: two reviewers do.
	for running := 0; running < 2; running++ {
		if d := reviewersFor(7, running, 5, 4, 0, false); len(d.Starts) != 1 || d.Starts[0].Role != RoleReviewer {
			t.Fatalf("with %d running: starts = %+v, held = %+v; want one reviewer", running, d.Starts, d.Held)
		}
	}
	d := reviewersFor(7, 2, 5, 4, 0, false)
	if len(d.Starts) != 0 {
		t.Fatalf("starts = %+v; the third reviewer waits", d.Starts)
	}
	want := "2 reviewers at work in acme/app review up to 5 pull requests each: #1 waits for one of them."
	if len(d.Held) != 1 || d.Held[0].Code != HoldReviewParallel || d.Held[0].Why != want {
		t.Fatalf("held = %+v; want one %s hold %q", d.Held, HoldReviewParallel, want)
	}
}

func TestDecideReviewersRunReviewsUnknown(t *testing.T) {
	t.Parallel()
	// 0: one reviewer per waiting head, up to the limit.
	if d := reviewersFor(7, 3, 0, 4, 0, false); len(d.Starts) != 1 {
		t.Fatalf("starts = %+v; want the fourth reviewer", d.Starts)
	}
	d := reviewersFor(7, 4, 0, 4, 0, false)
	if len(d.Starts) != 0 || len(d.Held) != 1 || !strings.Contains(d.Held[0].Why, "at most 4 at once") {
		t.Fatalf("starts = %+v, held = %+v; want the limit hold", d.Starts, d.Held)
	}
}

func TestDecideReviewersFixMainFirstAndUnhanded(t *testing.T) {
	t.Parallel()
	if d := reviewersFor(7, 0, 5, 4, 5, false); len(d.Starts) != 1 || d.Starts[0].PR != 5 {
		t.Fatalf("starts = %+v; want the fix-main pull request #5 first", d.Starts)
	}
	// A running reviewer with no hand-out still counts as at work.
	d := reviewersFor(7, 2, 5, 4, 0, true)
	if len(d.Starts) != 0 || len(d.Held) != 1 || d.Held[0].Code != HoldReviewParallel {
		t.Fatalf("starts = %+v, held = %+v; want the reviewers-at-work hold", d.Starts, d.Held)
	}
}

// Reviewers are started in the merge line's order (#1166): two heads alike
// in every fact go lowest number first, whatever order they came in.
func TestDecideReviewersLineOrder(t *testing.T) {
	t.Parallel()
	since := ago(time.Hour)
	f := base()
	f.WaitingReview = []PRHead{{PR: 9, Head: "h9", WaitingSince: since}, {PR: 4, Head: "h4", WaitingSince: since}}
	got := Decide(f)
	if len(got.Starts) == 0 || got.Starts[0].Rule != RuleReview || got.Starts[0].PR != 4 {
		t.Fatalf("starts = %+v, want #4's review first", got.Starts)
	}
	if p := (PRHead{PR: 4, Blocks: 3, SharesFiles: true, FixMain: true, WaitingSince: since}).place(); p.Waiting != 0 || !p.FixMain || p.Number != 4 || !p.Since.Equal(since) {
		t.Fatalf("place %+v: what it unblocks counts only as rank says", p)
	}
}
