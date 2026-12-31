package dispatch

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
	"github.com/mergepace/mergepace/internal/interrupted"
)

func TestDecideReviewer(t *testing.T) {
	runDecideCases(t, []decideCase{
		// Rule 3: reviewer.
		{
			name: "a pull request whose task is still claimed gets no reviewer; the next one does",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa", TaskHeld: true}, {PR: 8, Head: "bbb"}}
			},
			want: want{rules: []Rule{RuleReview}, held: []string{"#7's task is still claimed"}},
		},
		{
			name: "a pull request whose task couldn't be read is named in a hold; the others still get a reviewer",
			edit: func(f *Facts) {
				f.UnreadTask = []UnreadPR{{PR: 9}}
				f.WaitingReview = []PRHead{{PR: 8, Head: "bbb"}}
			},
			want: want{rules: []Rule{RuleReview}, held: []string{"#9 waits for a review, but its task couldn't be read; Mergepace reads it again next run."}},
		},
		{
			name: "only a pull request whose task couldn't be read waits: no reviewer, a hold names it",
			edit: func(f *Facts) {
				f.UnreadTask = []UnreadPR{{PR: 9}}
			},
			want: want{held: []string{"#9 waits for a review, but its task couldn't be read"}},
		},
		{
			name: "main broken: every pull request whose task couldn't be read is named, as reviews go on (#3939)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.FixMainHeld = true
				f.UnreadTask = []UnreadPR{{PR: 9}, {PR: 10, FixMain: true}}
			},
			want: want{held: []string{"#10 waits for a review, but its task couldn't be read", "#9 waits for a review, but its task couldn't be read"}},
		},
		{
			name: "a head a reviewer Mergepace started already approved: a hold names it and says what to do; the others still get a reviewer",
			edit: func(f *Facts) {
				f.StartApproved = []PRHead{{PR: 9, Head: "ccc"}}
				f.WaitingReview = []PRHead{{PR: 8, Head: "bbb"}}
			},
			want: want{rules: []Rule{RuleReview}, held: []string{"#9 was approved by a reviewer Mergepace started; another start would count as the same reviewer: pick another account for a reviewer on the Agents page."}},
		},
		{
			name: "main broken: every pull request a started reviewer approved is named, as reviews go on (#3939)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.FixMainHeld = true
				f.StartApproved = []PRHead{{PR: 9, Head: "ccc"}, {PR: 10, Head: "ddd", FixMain: true}}
			},
			want: want{held: []string{"#10 was approved by a reviewer Mergepace started", "#9 was approved by a reviewer Mergepace started"}},
		},
		{
			name: "only a claimed pull request waits: no reviewer",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa", TaskHeld: true}}
			},
			want: want{held: []string{"#7's task is still claimed"}},
		},
		{
			name: "pull request waiting for review starts one reviewer",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}, {PR: 8, Head: "bbb"}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "no second reviewer for a head while a start without a hand-out may still review it",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
				f.Starts = []Start{{ID: "s-00000000a1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(20 * time.Minute), CalledIn: true, LastSeen: ago(10 * time.Minute)}}
			},
			want: want{none: true},
		},
		{
			name: "no second reviewer for a head while its start's hand-out is open",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa1112222333"}}
				f.Starts = []Start{{ID: "s-00000000a1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa1112222333", At: ago(20 * time.Minute), CalledIn: true, LastSeen: ago(10 * time.Minute)}}
				f.ReviewEvents = []events.Event{HandoutEvent("acme/app", Handout{PR: 7, Head: "aaa1112222333", StartID: "s-00000000a1", At: ago(20 * time.Minute)})}
				f.Handouts = LiveHandouts(f.ReviewEvents, now)
			},
			want: want{none: true},
		},
		{
			name: "a start whose hand-out expired lets a new start through",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa1112222333"}}
				f.Starts = []Start{{ID: "s-00000000a1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa1112222333", At: ago(35 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
				f.ReviewEvents = []events.Event{HandoutEvent("acme/app", Handout{PR: 7, Head: "aaa1112222333", StartID: "s-00000000a1", At: ago(35 * time.Minute)})}
				f.Handouts = LiveHandouts(f.ReviewEvents, now)
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "two reviewer agents needed: a start that approved lets a second start through at once",
			edit: func(f *Facts) {
				f.ReviewParallel = 2
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa1112222333"}}
				f.Starts = []Start{{ID: "s-00000000a1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa1112222333", At: ago(10 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
				f.ReviewEvents = []events.Event{
					HandoutEvent("acme/app", Handout{PR: 7, Head: "aaa1112222333", StartID: "s-00000000a1", At: ago(10 * time.Minute)}),
					{At: ago(2 * time.Minute), Repo: "acme/app", Kind: events.Approved, PR: 7, Agent: "octo/reviewer-s-00000000a1", Detail: "aaa1112222333"},
				}
				f.Handouts = LiveHandouts(f.ReviewEvents, now)
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "a hand-out ended by a request for changes starts no new reviewer for that head",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa1112222333", ChangesAsked: true}}
				f.Starts = []Start{{ID: "s-00000000a1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa1112222333", At: ago(10 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
				f.ReviewEvents = []events.Event{
					HandoutEvent("acme/app", Handout{PR: 7, Head: "aaa1112222333", StartID: "s-00000000a1", At: ago(10 * time.Minute)}),
					{At: ago(5 * time.Minute), Repo: "acme/app", Kind: events.Review, PR: 7, Agent: "octo", Detail: "changes_asked aaa111222233"},
				}
				f.Handouts = LiveHandouts(f.ReviewEvents, now)
			},
			want: want{none: true},
		},
		{
			name: "a request for changes event that doesn't count (no ChangesAsked) holds nothing",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa1112222333"}}
				f.ReviewEvents = []events.Event{
					HandoutEvent("acme/app", Handout{PR: 7, Head: "aaa1112222333", StartID: "s-00000000a1", At: ago(10 * time.Minute)}),
					{At: ago(5 * time.Minute), Repo: "acme/app", Kind: events.Review, PR: 7, Agent: "reader", Detail: "changes_asked aaa111222233"},
				}
				f.Handouts = LiveHandouts(f.ReviewEvents, now)
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "a request for changes on an older head doesn't hold the new head",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "ccc1112222333"}}
				f.ReviewEvents = []events.Event{
					HandoutEvent("acme/app", Handout{PR: 7, Head: "aaa1112222333", StartID: "s-00000000a1", At: ago(40 * time.Minute)}),
					{At: ago(35 * time.Minute), Repo: "acme/app", Kind: events.Review, PR: 7, Agent: "octo", Detail: "changes_asked aaa111222233"},
				}
				f.Handouts = LiveHandouts(f.ReviewEvents, now)
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "a start without a hand-out that approved doesn't hold the head",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa1112222333"}}
				f.Starts = []Start{{ID: "s-00000000a1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa1112222333", At: ago(10 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
				f.ReviewEvents = []events.Event{
					{At: ago(2 * time.Minute), Repo: "acme/app", Kind: events.Approved, PR: 7, Agent: "octo/reviewer-s-00000000a1", Detail: "aaa1112222333"},
				}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "a start without a hand-out holds its head only for HandoutIdle",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
				f.Starts = []Start{{ID: "s-00000000a1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(35 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "reviewer finished without a review: the head gets another once nothing holds it (#627)",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}}
				f.Starts = []Start{{Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(2 * time.Hour), CalledIn: true, LastSeen: ago(time.Hour)}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "new head on the same pull request gets a reviewer",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "ccc"}}
				f.Starts = []Start{{Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(2 * time.Hour), CalledIn: true, LastSeen: ago(time.Hour)}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "reviewers at once 1: a running reviewer (called in 3 minutes ago) blocks another",
			edit: func(f *Facts) {
				f.ReviewParallel = 1
				f.WaitingReview = []PRHead{{PR: 8, Head: "bbb"}}
				f.Starts = []Start{{Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(30 * time.Minute), CalledIn: true, LastSeen: ago(3 * time.Minute)}}
			},
			want: want{held: []string{"acme/app already has 1 reviewer at work (at most 1 at once, “How many at once?” under Reviewers on Agents): #8 waits for one of them."}},
		},
		{
			name: "reviewers at once 1: a reviewer started 5 minutes ago, not called in, counts as running",
			edit: func(f *Facts) {
				f.ReviewParallel = 1
				f.WaitingReview = []PRHead{{PR: 8, Head: "bbb"}}
				f.Starts = []Start{{Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(5 * time.Minute)}}
			},
			want: want{held: []string{"already has 1 reviewer at work"}},
		},
		{
			name: "default reviewers at once is 2: a second reviewer starts while one runs (#627)",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 8, Head: "bbb"}}
				f.Starts = []Start{{ID: "s-1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(5 * time.Minute)}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "default 2: two running reviewers hold a third",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 9, Head: "ccc"}}
				f.Starts = []Start{
					{ID: "s-1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(5 * time.Minute)},
					{ID: "s-2", Role: RoleReviewer, Rule: RuleReview, PR: 8, Head: "bbb", At: ago(3 * time.Minute)},
				}
			},
			want: want{held: []string{"already has 2 reviewers at work (at most 2 at once"}},
		},
		{
			name: "reviewers at once 5 allows a third",
			edit: func(f *Facts) {
				f.ReviewParallel = 5
				f.WaitingReview = []PRHead{{PR: 9, Head: "ccc"}}
				f.Starts = []Start{
					{ID: "s-1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(5 * time.Minute)},
					{ID: "s-2", Role: RoleReviewer, Rule: RuleReview, PR: 8, Head: "bbb", At: ago(3 * time.Minute)},
				}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "a head handed out to a running reviewer gets no start",
			edit: func(f *Facts) {
				f.ReviewParallel = 5
				f.WaitingReview = []PRHead{{PR: 8, Head: "bbb"}}
				f.Handouts = []Handout{{PR: 8, Head: "bbb", Agent: "octo/rev", At: ago(5 * time.Minute)}}
			},
			want: want{none: true},
		},
		{
			name: "hand-outs count, not names: a connector reviewer's hand-out fills the one place",
			edit: func(f *Facts) {
				f.ReviewParallel = 1
				f.WaitingReview = []PRHead{{PR: 8, Head: "bbb"}}
				f.Handouts = []Handout{{PR: 7, Head: "aaa", Agent: "octo/rev", At: ago(5 * time.Minute)}}
			},
			want: want{held: []string{"already has 1 reviewer at work"}},
		},
		{
			name: "a start with an open hand-out counts once",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 9, Head: "ccc"}}
				f.Starts = []Start{{ID: "s-1", Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(5 * time.Minute)}}
				f.Handouts = []Handout{{PR: 8, Head: "bbb", StartID: "s-1", Agent: "octo/rev-s-1", At: ago(time.Minute)}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "reviewer quiet for 10 minutes no longer counts as running",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 8, Head: "bbb"}}
				f.Starts = []Start{{Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(40 * time.Minute), CalledIn: true, LastSeen: ago(10 * time.Minute)}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
		{
			name: "skips a head already started and takes the next waiting one",
			edit: func(f *Facts) {
				f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}, {PR: 8, Head: "bbb"}}
				f.Starts = []Start{{Role: RoleReviewer, Rule: RuleReview, PR: 7, Head: "aaa", At: ago(time.Hour)}}
			},
			want: want{rules: []Rule{RuleReview}},
		},
	})
}

// #627: with three heads waiting, the reviewer is named for the one whose CI
// passed longest ago, not the first or newest in the list.
func TestDecideReviewsLongestWaitingFirst(t *testing.T) {
	f := base()
	f.WaitingReview = []PRHead{
		{PR: 9, Head: "c", WaitingSince: ago(10 * time.Minute)},
		{PR: 7, Head: "a", WaitingSince: ago(2 * time.Hour)},
		{PR: 8, Head: "b", WaitingSince: ago(time.Hour)},
	}
	got := Decide(f).Starts
	if len(got) != 1 || got[0].PR != 7 || got[0].Head != "a" {
		t.Fatalf("starts = %+v, want one reviewer for #7", got)
	}
}

// #1863: no reviewer runs, yet two count as at work. Three pull requests
// wait (as seen 2026-11-13); what holds #1855 back decides the case.
func TestDecideReviewSlotsFreeWhenNoReviewerWorks(t *testing.T) {
	t.Parallel()
	waiting := []PRHead{
		{PR: 1853, Head: "aaa1112222333", WaitingSince: ago(138 * time.Minute)},
		{PR: 1854, Head: "bbb1112222333", WaitingSince: ago(122 * time.Minute)},
		{PR: 1855, Head: "ccc1112222333", WaitingSince: ago(119 * time.Minute)},
	}
	// handedTo makes a reviewer start for #1853 and #1854 made at, with its
	// hand-out, called in at seen (zero: never).
	handedTo := func(f *Facts, at, seen time.Time) {
		for i, w := range waiting[:2] {
			id := fmt.Sprintf("s-00000000a%d", i)
			f.Starts = append(f.Starts, Start{ID: id, Role: RoleReviewer, Rule: RuleReview, PR: w.PR, Head: w.Head, At: at, CalledIn: !seen.IsZero(), LastSeen: seen})
			f.ReviewEvents = append(f.ReviewEvents, HandoutEvent("acme/app", Handout{PR: w.PR, Head: w.Head, StartID: id, At: at}))
		}
		f.Handouts = LiveHandouts(f.ReviewEvents, now)
	}
	const atWork = "at work"
	tests := []struct {
		name string
		edit func(*Facts)
		pr   int // the pull request a reviewer is started for; 0: none
	}{
		{
			name: "hand-outs older than HandoutIdle hold nothing: the longest waiting gets a reviewer",
			edit: func(f *Facts) { handedTo(f, ago(HandoutIdle+time.Minute), time.Time{}) },
			pr:   1853,
		},
		{
			name: "starts that never called in hold no place once past the call-in window",
			edit: func(f *Facts) { handedTo(f, ago(CallInWindow+5*time.Minute), time.Time{}) },
			pr:   1855,
		},
		{
			name: "starts not called in yet, inside the call-in window, are at work",
			edit: func(f *Facts) { handedTo(f, ago(CallInWindow-time.Minute), time.Time{}) },
		},
		{
			// #2794: a run that called in, asked about a head and ended
			// without a verdict held its place for HandoutIdle.
			name: "runs that called in and then ended hold no place",
			edit: func(f *Facts) {
				handedTo(f, ago(CallInWindow-time.Minute), ago(CallInWindow-2*time.Minute))
				for i := range f.Starts {
					f.Starts[i].Ended = true
				}
			},
			pr: 1855,
		},
		{
			name: "runs that called in and went quiet past the call-in window hold no place",
			edit: func(f *Facts) {
				handedTo(f, ago(25*time.Minute), ago(CallInWindow+time.Minute))
			},
			pr: 1855,
		},
		{
			name: "runs that called in and hold live hand-outs are at work",
			edit: func(f *Facts) {
				handedTo(f, ago(CallInWindow+5*time.Minute), ago(CallInWindow-time.Minute))
			},
		},
		{
			name: "a connector session's live hand-out is at work",
			edit: func(f *Facts) {
				handedTo(f, ago(CallInWindow+5*time.Minute), time.Time{})
				f.Handouts = append(f.Handouts, Handout{PR: 1855, Head: "ccc1112222333", Agent: "octo/rev", At: ago(time.Minute)})
				f.WaitingReview = append(f.WaitingReview, PRHead{PR: 1856, Head: "ddd1112222333", WaitingSince: ago(time.Hour)})
				f.ReviewParallel = 1
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := base()
			f.WaitingReview = slices.Clone(waiting)
			tt.edit(&f)
			d := Decide(f)
			var whys []string
			for _, h := range d.Held {
				whys = append(whys, h.Why)
			}
			held := strings.Join(whys, "\n")
			if tt.pr == 0 {
				if len(d.Starts) != 0 || !strings.Contains(held, atWork) {
					t.Fatalf("starts = %+v, held = %q; want none, held for reviewers at work", d.Starts, held)
				}
				return
			}
			if len(d.Starts) != 1 || d.Starts[0].Role != RoleReviewer || d.Starts[0].PR != tt.pr {
				t.Fatalf("starts = %+v, held = %q; want one reviewer for #%d", d.Starts, held, tt.pr)
			}
			if strings.Contains(held, atWork) {
				t.Fatalf("held = %q; no reviewer is at work", held)
			}
		})
	}
}

// A head whose CI pass is no longer known (dropped out of the kept log) has
// waited longer than any dated one, so it is reviewed first, never last.
func TestDecideReviewsUnknownWaitFirst(t *testing.T) {
	f := base()
	f.WaitingReview = []PRHead{
		{PR: 9, Head: "c", WaitingSince: ago(10 * time.Minute)},
		{PR: 8, Head: "b", WaitingSince: ago(2 * time.Hour)},
		{PR: 7, Head: "a"},
	}
	got := Decide(f).Starts
	if len(got) != 1 || got[0].PR != 7 {
		t.Fatalf("starts = %+v, want one reviewer for #7", got)
	}
}

// #895: the reviewer started again for an answered review is told why.
func TestDecideSecondReviewReason(t *testing.T) {
	f := base()
	f.WaitingReview = []PRHead{{PR: 9, Head: "aaa", ChangesAsked: true, AnsweredAt: ago(30 * time.Minute)}}
	f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(time.Hour), Task: "#3", AnsweredAt: ago(30 * time.Minute)}}
	f.Starts = []Start{changesBuilder("s-00000000c1", 50*time.Minute, 31*time.Minute)}
	d := Decide(f)
	if len(d.Starts) != 1 || d.Starts[0].Role != RoleReviewer || d.Starts[0].Head != "aaa" {
		t.Fatalf("starts %+v, want one reviewer for #9 at aaa (held %+v)", d.Starts, d.Held)
	}
	if r := d.Starts[0].Reason; !strings.Contains(r, "answered its review without pushing a change. Review the same commit again") {
		t.Errorf("reason %q", r)
	}
	// Once it started, the next run starts none for the same answer.
	f.Starts = append(f.Starts, Start{ID: "s-00000000b1", Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: "aaa", At: now})
	f.StartsToday++
	if again := Decide(f); len(again.Starts) != 0 {
		t.Errorf("second run started %+v", again.Starts)
	}
}

// #2879: a head a reviewer run of launcher X approved, which waits for
// another reviewer agent, gets its next reviewer through another usable
// reviewer launcher (the strong one first for a strong head), never X
// again and never a launcher already started for that head; with none, or
// when the approving launchers aren't known, it is held as before.
func TestDecideSecondReviewerThroughAnotherLauncher(t *testing.T) {
	t.Parallel()
	const head = "abc123"
	facts := func(strong bool, launchers []LauncherRef, through []string) Facts {
		f := base()
		f.Launchers = map[Role]int{RoleBuilder: 1, RoleReviewer: len(launchers)}
		f.ReviewerLaunchers = launchers
		f.StartApproved = []PRHead{{PR: 9, Head: head, Strong: strong}}
		if through != nil {
			f.ApprovedThrough = map[int][]string{9: through}
		}
		f.Starts = []Start{{ID: "s-00000000r1", Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: head, At: ago(time.Hour), CalledIn: true, Ended: true, Launcher: "l-x"}}
		f.ReviewEvents = []events.Event{{Kind: events.Approved, PR: 9, Detail: head, Agent: "octo/reviewer-s-00000000r1", At: ago(50 * time.Minute)}}
		return f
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
	held := func(d Decision) bool {
		for _, h := range d.Held {
			if h.Reason == HeldStartApproved {
				return true
			}
		}
		return false
	}
	x, y, z := LauncherRef{ID: "l-x", Tier: TierStandard}, LauncherRef{ID: "l-y", Tier: TierStandard}, LauncherRef{ID: "l-z", Tier: TierStrong}

	// Another launcher: started through it, by its ID and tier.
	d := Decide(facts(false, []LauncherRef{x, y}, []string{"l-x"}))
	if rs := reviewers(d); len(rs) != 1 || rs[0].Launcher != "l-y" || rs[0].LauncherTier != TierStandard || rs[0].PR != 9 || rs[0].Head != head || held(d) {
		t.Fatalf("another connection: %+v %+v", rs, d.Held)
	}
	if !strings.Contains(reviewers(d)[0].Reason, "approved by one reviewer agent and needs another") {
		t.Fatalf("reason: %q", reviewers(d)[0].Reason)
	}
	// A strong head: the strong launcher first; otherwise the standard one.
	if rs := reviewers(Decide(facts(true, []LauncherRef{x, y, z}, []string{"l-x"}))); len(rs) != 1 || rs[0].Launcher != "l-z" || rs[0].LauncherTier != TierStrong || rs[0].Tier != TierStrong {
		t.Fatalf("strong head: %+v", rs)
	}
	if rs := reviewers(Decide(facts(false, []LauncherRef{x, z, y}, []string{"l-x"}))); len(rs) != 1 || rs[0].Launcher != "l-y" {
		t.Fatalf("standard head: %+v", rs)
	}
	// The strong launcher approved a strong head: the standard one is the other.
	if rs := reviewers(Decide(facts(true, []LauncherRef{z, y}, []string{"l-z"}))); len(rs) != 1 || rs[0].Launcher != "l-y" || rs[0].LauncherTier != TierStandard {
		t.Fatalf("after the strong one: %+v", rs)
	}
	// Only the launcher that approved: held as before, nothing started.
	if d := Decide(facts(false, []LauncherRef{x}, []string{"l-x"})); len(reviewers(d)) != 0 || !held(d) {
		t.Fatalf("one connection: %+v %+v", d.Starts, d.Held)
	}
	// The approving launchers aren't known: held, even with another one.
	if d := Decide(facts(false, []LauncherRef{x, y}, nil)); len(reviewers(d)) != 0 || !held(d) {
		t.Fatalf("not known: %+v", d.Starts)
	}
	// A reviewer was already started through Y for this head (it gave no
	// approval): Y isn't started again; with no third launcher, held.
	f := facts(false, []LauncherRef{x, y}, []string{"l-x"})
	f.Starts = append(f.Starts, Start{ID: "s-00000000r2", Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: head, At: ago(3 * HandoutIdle), CalledIn: true, Ended: true, Launcher: "l-y"})
	if d := Decide(f); len(reviewers(d)) != 0 || !held(d) {
		t.Fatalf("Y already started for the head: %+v", d.Starts)
	}
	// Y's start still holds the head (no verdict yet): nothing more starts.
	f = facts(false, []LauncherRef{x, y, z}, []string{"l-x"})
	f.Starts = append(f.Starts, Start{ID: "s-00000000r3", Role: RoleReviewer, Rule: RuleReview, PR: 9, Head: head, At: ago(time.Minute), Launcher: "l-y"})
	if d := Decide(f); len(reviewers(d)) != 0 {
		t.Fatalf("Y still at work: %+v", d.Starts)
	}
}

// #3077: after MaxReviewerStarts reviewer starts for a head ended without a
// verdict that counts, no other is started for it; a new head or a verdict
// clears it. Times come from the fake clock (now).
func TestDecideReviewerStartsPerHeadAreCapped(t *testing.T) {
	t.Parallel()
	const head = "7459363aaaaaaaaaaaa"
	ended := func(id string, minutesAgo int) Start {
		return Start{ID: id, Role: RoleReviewer, Rule: RuleReview, PR: 2953, Head: head,
			At: ago(time.Duration(minutesAgo) * time.Minute), CalledIn: true, LastSeen: ago(time.Duration(minutesAgo-5) * time.Minute), Ended: true}
	}
	facts := func(starts ...Start) Facts {
		f := base()
		f.WaitingReview = []PRHead{{PR: 2953, Head: head, WaitingSince: ago(5 * time.Hour)}}
		f.Starts = starts
		return f
	}
	notCounted := func(d Decision) []Hold {
		var out []Hold
		for _, h := range d.Held {
			if h.Reason == HeldReviewNotCounted {
				out = append(out, h)
			}
		}
		return out
	}

	// One ended start: a second reviewer is still started.
	d := Decide(facts(ended("s-0000000001", 120)))
	if len(d.Starts) != 1 || len(notCounted(d)) != 0 {
		t.Fatalf("one ended start: starts %+v held %+v, want a start and no review_not_counted", d.Starts, d.Held)
	}

	// Two ended starts, no verdict: no third, and the hold says why.
	two := facts(ended("s-0000000001", 180), ended("s-0000000002", 120))
	two.ReviewEvents = []events.Event{{Kind: events.ApproveRefused, PR: 2953, At: ago(100 * time.Minute)}}
	d = Decide(two)
	if len(d.Starts) != 0 {
		t.Fatalf("two ended starts: starts %+v, want none", d.Starts)
	}
	got := notCounted(d)
	if len(got) != 1 || got[0].PR != 2953 || got[0].Why != ReviewNotCountedWhy(2953, head, ago(100*time.Minute)) || !strings.Contains(got[0].Why, "refused") {
		t.Errorf("held %+v, want one review_not_counted for #2953 naming the refusal", d.Held)
	}

	// A start still running is not an ended one.
	running := facts(ended("s-0000000001", 180), Start{ID: "s-0000000002", Role: RoleReviewer, Rule: RuleReview, PR: 2953, Head: head, At: ago(2 * time.Minute)})
	if d = Decide(running); len(notCounted(d)) != 0 {
		t.Errorf("a running start counted: held %+v", d.Held)
	}

	// A new head starts the count again.
	newHead := two
	newHead.WaitingReview = []PRHead{{PR: 2953, Head: "bbbbbbbcccccccc", WaitingSince: ago(time.Minute)}}
	if d = Decide(newHead); len(d.Starts) != 1 || len(notCounted(d)) != 0 {
		t.Errorf("new head: starts %+v held %+v, want a start", d.Starts, d.Held)
	}

	// An approval from one of the runs counts as a verdict, not a miss.
	approved := facts(ended("s-0000000001", 180), ended("s-0000000002", 120))
	approved.ReviewEvents = []events.Event{{Kind: events.Approved, PR: 2953, Detail: head, Agent: "octo/reviewer-s-0000000001", At: ago(170 * time.Minute)}}
	if d = Decide(approved); len(notCounted(d)) != 0 {
		t.Errorf("a run with a verdict counted as a miss: held %+v", d.Held)
	}

	// #3102: a verdict line that doesn't count (its account has no write
	// access) leaves the start counted; one that counts doesn't.
	line := events.Event{Kind: events.Review, PR: 2953, Detail: "Approve " + head[:12], Agent: "octo/reviewer-s-0000000001", At: ago(170 * time.Minute)}
	lined := facts(ended("s-0000000001", 180), ended("s-0000000002", 120))
	lined.ReviewEvents = []events.Event{line}
	lined.ReviewCounts = func(string, int) bool { return false }
	if d = Decide(lined); len(notCounted(d)) != 1 || len(d.Starts) != 0 {
		t.Errorf("a verdict that doesn't count freed the cap: starts %+v held %+v", d.Starts, d.Held)
	}
	lined.ReviewCounts = func(string, int) bool { return true }
	if d = Decide(lined); len(notCounted(d)) != 0 {
		t.Errorf("a verdict that counts was missed: held %+v", d.Held)
	}

	// #3102: the hold names no refusal from an earlier head: only one made
	// after the first start on this head.
	old := facts(ended("s-0000000001", 180), ended("s-0000000002", 120))
	old.ReviewEvents = []events.Event{{Kind: events.ApproveRefused, PR: 2953, At: ago(400 * time.Minute)}}
	d = Decide(old)
	if got := notCounted(d); len(got) != 1 || got[0].Why != ReviewNotCountedWhy(2953, head, time.Time{}) || strings.Contains(got[0].Why, "refused") {
		t.Errorf("held %+v, want no refusal named (an older one is from an earlier head)", d.Held)
	}
}

// docs/design/resume/README.md, section 3: a review that was interrupted
// (its run called in, then stopped without its final report) is handed
// out again at once: it isn't counted toward MaxReviewerStarts. Only
// interrupted.Most stops on one head hold it, with their own words.
func TestDecideStoppedReviewIsHandedOutAgain(t *testing.T) {
	t.Parallel()
	const head = "7459363aaaaaaaaaaaa"
	stopped := func(id string, minutesAgo int) Start {
		return Start{ID: id, Role: RoleReviewer, Rule: RuleReview, PR: 2953, Head: head,
			At: ago(time.Duration(minutesAgo) * time.Minute), CalledIn: true, LastSeen: ago(time.Duration(minutesAgo-5) * time.Minute)}
	}
	ended := func(id string, minutesAgo int) Start {
		s := stopped(id, minutesAgo)
		s.Ended = true
		return s
	}
	facts := func(starts ...Start) Facts {
		f := base()
		f.WaitingReview = []PRHead{{PR: 2953, Head: head, WaitingSince: ago(5 * time.Hour)}}
		f.Starts = starts
		return f
	}
	held := func(d Decision) []Hold {
		var out []Hold
		for _, h := range d.Held {
			if h.Reason == HeldReviewNotCounted {
				out = append(out, h)
			}
		}
		return out
	}

	// Two stopped reviews: a third reviewer is started at once.
	if d := Decide(facts(stopped("s-0000000001", 180), stopped("s-0000000002", 120))); len(d.Starts) != 1 || len(held(d)) != 0 {
		t.Fatalf("two stopped reviews: starts %+v held %+v, want a start", d.Starts, d.Held)
	}
	// One ended without a verdict and one stopped: still started.
	if d := Decide(facts(ended("s-0000000001", 180), stopped("s-0000000002", 120))); len(d.Starts) != 1 || len(held(d)) != 0 {
		t.Fatalf("one ended, one stopped: starts %+v held %+v, want a start", d.Starts, d.Held)
	}
	// A start that never called in isn't a stopped review: it counts.
	never := stopped("s-0000000002", 120)
	never.CalledIn, never.LastSeen = false, time.Time{}
	if d := Decide(facts(ended("s-0000000001", 180), never)); len(d.Starts) != 0 || len(held(d)) != 1 {
		t.Fatalf("never called in: starts %+v held %+v, want it counted", d.Starts, d.Held)
	}
	// interrupted.Most stops on the head: no other, and the hold says the runs stopped.
	var starts []Start
	for i := range interrupted.Most {
		starts = append(starts, stopped(fmt.Sprintf("s-000000001%d", i), 300-60*i))
	}
	d := Decide(facts(starts...))
	got := held(d)
	if len(d.Starts) != 0 || len(got) != 1 || got[0].Why != ReviewsStoppedWhy(2953, head) || !strings.Contains(got[0].Why, "stopped") {
		t.Fatalf("%d stops: starts %+v held %+v, want none and the stopped words", interrupted.Most, d.Starts, d.Held)
	}
}
