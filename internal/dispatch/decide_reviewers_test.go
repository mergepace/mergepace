package dispatch

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/alreadydone"
	"github.com/mergepace/mergepace/internal/wording"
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

// A task given back as already done gets one reviewer of its own (#64),
// started with its reason; a reviewer already started for it since it
// was given back covers it, until it stops running and CheckIdle passes;
// after MaxChecks starts none is started and the hold says when the task
// goes back to the queue by itself (nobody has to act).
func TestDecideDoneChecks(t *testing.T) {
	t.Parallel()
	check := DoneCheck{Task: "#64", At: ago(3 * time.Hour), Reason: "check #64"}
	decide := func(starts ...Start) Decision {
		f := base()
		f.DoneChecks = []DoneCheck{check}
		f.Starts = starts
		return Decide(f)
	}
	reviewers := func(d Decision) []StartRequest {
		var out []StartRequest
		for _, s := range d.Starts {
			if s.Role == RoleReviewer {
				out = append(out, s)
			}
		}
		return out
	}
	got := reviewers(decide())
	if len(got) != 1 || got[0].Rule != RuleAlreadyDone || got[0].Task != "#64" || !strings.HasPrefix(got[0].Reason, "check #64") {
		t.Fatalf("starts = %+v; want one already_done reviewer for #64", got)
	}
	running := Start{ID: "s-00000000c1", Role: RoleReviewer, Rule: RuleAlreadyDone, Task: "#64", At: ago(10 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}
	if got := reviewers(decide(running)); len(got) != 0 {
		t.Fatalf("a reviewer is on it: starts = %+v", got)
	}
	before := running
	before.At = ago(4 * time.Hour) // started before the task was given back
	before.Ended = true
	if got := reviewers(decide(before)); len(got) != 1 {
		t.Fatalf("an older start doesn't cover it: starts = %+v", got)
	}
	stale := running
	stale.At, stale.LastSeen, stale.Ended = ago(150*time.Minute), ago(140*time.Minute), true
	if got := reviewers(decide(stale)); len(got) != 1 {
		t.Fatalf("one stopped reviewer: starts = %+v; want another", got)
	}
	second := stale
	second.ID, second.At = "s-00000000c2", ago(149*time.Minute)
	d := decide(stale, second)
	if got := reviewers(d); len(got) != 0 {
		t.Fatalf("after %d tries: starts = %+v; want none", 2, got)
	}
	held := false
	for _, h := range d.Held {
		held = held || (h.Reason == HeldWaiting && h.Task == "#64" && strings.Contains(h.Why, "goes back to the queue at "+wording.ResetAt(check.At.Add(alreadydone.PendingWait), now)))
		if h.Task == "#64" && (h.Reason == HeldNeedsPerson || strings.Contains(h.Why, "Today")) {
			t.Fatalf("hold %+v names a person's step that doesn't exist", h)
		}
	}
	if !held {
		t.Fatalf("held = %+v; want #64 to wait until it goes back to the queue", d.Held)
	}
}
