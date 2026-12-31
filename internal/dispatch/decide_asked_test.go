package dispatch

import (
	"strings"
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/events"
)

// askedFor is an admin's "Start a builder on this pull request now" for pr,
// pressed d ago.
func askedFor(pr int, d time.Duration) events.Event {
	return events.Event{Kind: events.BuilderAsked, Repo: "acme/app", PR: pr, Agent: "octo", At: ago(d)}
}

// #5721: a stuck agent pull request an admin asked a builder for gets one,
// past the pace target and the rule's own tries, but never past "Most
// agents at once", the start budget or what still keeps a builder off it.
func TestDecideAsked(t *testing.T) {
	t.Parallel()
	// Checks nobody reported, and their builders for this head (ChecksTries,
	// since the base last moved) have already come and gone: no rule
	// starts another by itself.
	checksTried := func(f *Facts) {
		f.LastMerge = ago(5 * time.Hour)
		f.ChecksMissing = []ChecksMissing{{PR: 12, Head: "eee", Task: "#6"}}
		f.Starts = checksTriedAt(12, "eee", "#6", 4*time.Hour, 3*time.Hour)
	}
	asked := func(f *Facts) {
		checksTried(f)
		f.ReviewEvents = []events.Event{askedFor(12, 2*time.Minute)}
	}
	// Requested changes whose two builders stopped without a fix.
	changesTried := func(f *Facts) {
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", ReviewAt: ago(5 * time.Hour), Task: "#3", Writer: true}}
		f.Starts = []Start{
			{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(4 * time.Hour), CalledIn: true, Ended: true, ClaimGranted: true},
			{Role: RoleBuilder, Rule: RuleChanges, PR: 9, ReviewID: "r1", Task: "#3", At: ago(3 * time.Hour), CalledIn: true, Ended: true, ClaimGranted: true},
		}
	}
	runDecideCases(t, []decideCase{
		{
			name: "without an ask: nothing starts for it",
			edit: checksTried,
			want: want{none: true},
		},
		{
			name: "asked: one builder, through the rule that fits",
			edit: asked,
			want: want{rules: []Rule{RuleChecks}},
		},
		{
			name: "asked while the pace target is reached: still one",
			edit: func(f *Facts) {
				asked(f)
				f.PaceTarget, f.ActiveAgents = 1, 1
			},
			want: want{rules: []Rule{RuleChecks}},
		},
		{
			name: "asked at Most agents at once: none, and the hold says so",
			edit: func(f *Facts) {
				asked(f)
				f.MaxAgents, f.ActiveAgents = 2, 2
			},
			want: want{held: []string{"“Agents at once” allows (2)"}},
		},
		{
			name: "asked with the day's starts used up: none, and the hold says so",
			edit: func(f *Facts) {
				asked(f)
				f.StartsToday = f.Budget
			},
			want: want{held: []string{"agent starts of the last 24 hours are used"}},
		},
		{
			name: "the ask is older than AskedLasts: it lapsed",
			edit: func(f *Facts) {
				checksTried(f)
				f.ReviewEvents = []events.Event{askedFor(12, AskedLasts)}
			},
			want: want{none: true},
		},
		{
			name: "a builder already started after the ask: no second one",
			edit: func(f *Facts) {
				asked(f)
				f.Starts = append(f.Starts, Start{Role: RoleBuilder, Rule: RuleChecks, PR: 12, Head: "eee", Task: "#6", At: ago(time.Minute), Ended: true, CalledIn: true})
			},
			want: want{none: true},
		},
		{
			name: "asked while its task is held: none",
			edit: func(f *Facts) {
				asked(f)
				f.ChecksMissing[0].TaskHeld = true
			},
			want: want{none: true},
		},
		{
			name: "asked while a builder is on it: none",
			edit: func(f *Facts) {
				asked(f)
				f.Starts = append(f.Starts, Start{Role: RoleBuilder, Rule: RuleCIFailing, PR: 12, Head: "eee", Task: "#6", At: ago(5 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute)})
			},
			want: want{none: true},
		},
		{
			name: "asked for a pull request that needs no builder: none",
			edit: func(f *Facts) {
				f.ReviewEvents = []events.Event{askedFor(77, time.Minute)}
			},
			want: want{none: true},
		},
		{
			name: "requested changes past their tries, asked: one changes builder",
			edit: func(f *Facts) {
				changesTried(f)
				f.ReviewEvents = []events.Event{askedFor(9, time.Minute)}
			},
			want: want{rules: []Rule{RuleChanges}, notHeld: []string{"none pushed a fix"}},
		},
		{
			name: "requested changes at Most review rounds, asked: none (a person hands it out again)",
			edit: func(f *Facts) {
				changesTried(f)
				f.ChangesRequested[0].Rounds, f.ChangesRequested[0].MaxRounds = 3, 3
				f.ReviewEvents = []events.Event{askedFor(9, time.Minute)}
			},
			want: want{held: []string{"review rounds"}},
		},
		{
			name: "requested changes whose rounds can't be read, asked: none (fail closed)",
			edit: func(f *Facts) {
				changesTried(f)
				f.ChangesRequested[0].RoundsUnread = true
				f.ReviewEvents = []events.Event{askedFor(9, time.Minute)}
			},
			want: want{held: []string{"Couldn't read how many review rounds"}},
		},
		{
			name: "an abandoned draft already tried, asked: one builder continues it",
			edit: func(f *Facts) {
				f.Conflicts = []Conflict{{PR: 15, Head: "ddd", Task: "#8", Abandoned: true}}
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleConflict, PR: 15, Head: "ddd", Task: "#8", At: ago(2 * time.Hour), CalledIn: true, Ended: true, ClaimGranted: true}}
				f.ReviewEvents = []events.Event{askedFor(15, time.Minute)}
			},
			want: want{rules: []Rule{RuleConflict}},
		},
	})
}

// The asked builder's reason is its rule's, and says an admin asked for it.
func TestDecideAskedReason(t *testing.T) {
	t.Parallel()
	f := base()
	f.Conflicts = []Conflict{{PR: 15, Head: "ddd", Task: "#8", Abandoned: true}}
	f.Starts = []Start{{Role: RoleBuilder, Rule: RuleConflict, PR: 15, Head: "ddd", Task: "#8", At: ago(2 * time.Hour), CalledIn: true, Ended: true, ClaimGranted: true}}
	f.ReviewEvents = []events.Event{askedFor(15, time.Minute)}
	got := Decide(f)
	if len(got.Starts) != 1 {
		t.Fatalf("starts = %+v, want one", got.Starts)
	}
	s := got.Starts[0]
	if s.Role != RoleBuilder || s.PR != 15 || s.Head != "ddd" || s.Task != "#8" {
		t.Errorf("start = %+v, want a builder for #15 at ddd, task #8", s)
	}
	if !strings.Contains(s.Reason, "unfinished draft") || !strings.Contains(s.Reason, AskedNote) {
		t.Errorf("reason = %q, want the abandoned draft's, with %q", s.Reason, AskedNote)
	}
}

// Two asks in one run: the older first, and only one a run.
func TestDecideAskedOldestFirst(t *testing.T) {
	t.Parallel()
	f := base()
	f.LastMerge = ago(5 * time.Hour)
	f.ChecksMissing = []ChecksMissing{{PR: 12, Head: "eee", Task: "#6"}, {PR: 13, Head: "fff", Task: "#7"}}
	f.Starts = append(checksTriedAt(12, "eee", "#6", 4*time.Hour, 3*time.Hour), checksTriedAt(13, "fff", "#7", 4*time.Hour, 3*time.Hour)...)
	f.ReviewEvents = []events.Event{askedFor(12, time.Minute), askedFor(13, 3*time.Minute)}
	got := Decide(f)
	if len(got.Starts) != 1 || got.Starts[0].PR != 13 {
		t.Fatalf("starts = %+v, want one, for #13 (asked first)", got.Starts)
	}
}

// AskedBusy: a second press starts nothing while the first one's ask waits
// or its builder still works; once that run ends, a press counts again.
func TestAskedBusy(t *testing.T) {
	t.Parallel()
	ask := []events.Event{askedFor(12, 2*time.Minute)}
	started := Start{ID: "s-1", Role: RoleBuilder, Rule: RuleChecks, PR: 12, At: ago(time.Minute)}
	ended := started
	ended.Ended, ended.CalledIn = true, true
	quiet := Start{ID: "s-2", Role: RoleBuilder, Rule: RuleChanges, PR: 12, At: ago(time.Hour), CalledIn: true, ClaimGranted: true, LastSeen: ago(50 * time.Minute)}
	tests := []struct {
		name     string
		evs      []events.Event
		starts   []Start
		claiming map[string]bool
		want     bool
	}{
		{name: "nothing asked, nothing started", want: false},
		{name: "asked, not started yet", evs: ask, want: true},
		{name: "asked and its builder is starting", evs: ask, starts: []Start{started}, want: true},
		{name: "asked and its builder's run ended", evs: ask, starts: []Start{ended}, want: false},
		{name: "a fixer gone quiet", starts: []Start{quiet}, want: false},
		{name: "a fixer gone quiet but holding a claim", starts: []Start{quiet}, claiming: map[string]bool{"s-2": true}, want: true},
		{name: "a reviewer for it doesn't count", starts: []Start{{Role: RoleReviewer, Rule: RuleReview, PR: 12, At: ago(time.Minute)}}, want: false},
		{name: "another pull request's builder doesn't count", starts: []Start{{Role: RoleBuilder, Rule: RuleChecks, PR: 13, At: ago(time.Minute)}}, want: false},
		{name: "an ask that lapsed", evs: []events.Event{askedFor(12, AskedLasts)}, want: false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := AskedBusy(tc.evs, tc.starts, tc.claiming, 12, now); got != tc.want {
				t.Errorf("AskedBusy = %v, want %v", got, tc.want)
			}
		})
	}
}
