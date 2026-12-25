package dispatch

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestDecideFixer(t *testing.T) {
	runDecideCases(t, []decideCase{
		// Rule 2: fixer.
		{
			name: "main red with the fix task held starts nothing",
			edit: func(f *Facts) {
				f.MainRed = true
				f.FixMainHeld = true
			},
			want: want{held: []string{"Main is broken"}},
		},
		{
			name: "fixer started 5 minutes ago and not called in: no second fixer",
			edit: func(f *Facts) {
				f.MainRed = true
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleFixMain, Task: FixMainTask, At: ago(5 * time.Minute)}}
			},
			want: want{held: []string{"fixer was started and hasn't called in", "Main is broken"}},
		},
		{
			name: "fixer started 11 minutes ago never called in: start another",
			edit: func(f *Facts) {
				f.MainRed = true
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleFixMain, Task: FixMainTask, At: ago(11 * time.Minute)}}
			},
			want: want{rules: []Rule{RuleFixMain}},
		},
		{
			name: "fixer that called in 2 minutes ago and holds no task yet: no second fixer (#1923)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleFixMain, At: ago(3 * time.Minute), CalledIn: true, LastSeen: ago(2 * time.Minute)}}
			},
			want: want{held: []string{"A fixer is already working on main.", "Main is broken"}},
		},
		{
			name: "fixer that stopped calling in 11 minutes ago with no task: start another (#1923)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleFixMain, At: ago(20 * time.Minute), CalledIn: true, LastSeen: ago(11 * time.Minute)}}
			},
			want: want{rules: []Rule{RuleFixMain}},
		},
		{
			name: "fixer whose run sent its final report a minute ago: start another at once (#1939)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleFixMain, At: ago(3 * time.Minute), CalledIn: true, LastSeen: ago(time.Minute), Ended: true}}
			},
			want: want{rules: []Rule{RuleFixMain}},
		},
		{
			name: "fixer that ended before it was seen to call in: start another at once (#1939)",
			edit: func(f *Facts) {
				f.MainRed = true
				f.Starts = []Start{{Role: RoleBuilder, Rule: RuleFixMain, At: ago(3 * time.Minute), Ended: true}}
			},
			want: want{rules: []Rule{RuleFixMain}},
		},
	})
}

// While main is red, the reviewer started is for the fix-main pull request,
// even when another one has waited longer (#693).
func TestDecideMainRedReviewsFixMainPR(t *testing.T) {
	f := base()
	f.MainRed = true
	f.FixMainHeld = true
	f.WaitingReview = []PRHead{{PR: 7, Head: "aaa"}, {PR: 12, Head: "fff", FixMain: true, WaitingSince: ago(time.Minute)}}
	f.ReadyToMerge = []PRHead{{PR: 8, Head: "bbb"}, {PR: 13, Head: "ggg", FixMain: true}}
	got := Decide(f)
	if len(got.Starts) != 2 || got.Starts[0].PR != 12 || got.Starts[0].Head != "fff" || got.Starts[1].PR != 13 {
		t.Fatalf("starts = %+v, want a reviewer for #12 at fff and a merger for #13", got.Starts)
	}
}

// mainsTestA is a failure on main, and on a pull request whose failure is
// main's own (#4738).
var mainsTestA = []FailedJob{{Name: "test", Tests: []string{"TestA"}}}

// While main is broken, the fix-main pull request itself gets a builder
// when it needs fixing first (#740); other pull requests' fixes go on, but
// not for a failure that is main's (#4738).
func TestDecideMainRedFixesFixMainPR(t *testing.T) {
	others := func(f *Facts) {
		f.MainRed = true
		f.FixMainHeld = true
		f.MainFailed = mainsTestA
		f.ChangesRequested = []ChangeRequest{{PR: 9, ReviewID: "r1", Task: "#3"}}
		f.CIFailing = []CIFailure{{PR: 10, Head: "ccc", Task: "#4", Failed: mainsTestA}}
		f.Conflicts = []Conflict{{PR: 11, Head: "ddd", Task: "#5"}}
	}
	tests := []struct {
		name string
		edit func(*Facts)
		rule Rule
	}{
		{"failing CI", func(f *Facts) {
			f.CIFailing = append(f.CIFailing, CIFailure{PR: 12, Head: "fff", Task: "fix-main-branch", FixMain: true})
		}, RuleCIFailing},
		{"requested changes", func(f *Facts) {
			f.ChangesRequested = append(f.ChangesRequested, ChangeRequest{PR: 12, ReviewID: "r2", Task: "fix-main-branch", FixMain: true})
		}, RuleChanges},
		{"merge conflict", func(f *Facts) {
			f.Conflicts = append(f.Conflicts, Conflict{PR: 12, Head: "fff", Base: "main", Task: "fix-main-branch", FixMain: true})
		}, RuleConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			f := base()
			others(&f)
			tc.edit(&f)
			got := Decide(f)
			// The fix-main pull request's builder goes first; the other
			// pull requests' fixes go on too (#3939), but no builder for
			// #10's failing CI: it is main's failure (#4738).
			if len(got.Starts) == 0 || got.Starts[0].PR != 12 || got.Starts[0].Rule != tc.rule || got.Starts[0].Role != RoleBuilder {
				t.Fatalf("starts = %+v, want a %s builder for #12 first", got.Starts, tc.rule)
			}
			if prs := startPRs(got.Starts[1:]); !slices.Equal(prs, []int{9, 11}) {
				t.Errorf("then starts for %v, want #9 and #11 (not #10's failing CI)", prs)
			}
			checkStarts(t, got)
			for _, h := range got.Held {
				if strings.HasPrefix(h.Why, FixMainStalledPrefix) {
					t.Errorf("held %q: a builder was just started for it", h.Why)
				}
			}
		})
	}

	t.Run("no fix-main pull request: the others' fixes go on, but not failing CI", func(t *testing.T) {
		f := base()
		others(&f)
		if prs := startPRs(Decide(f).Starts); !slices.Equal(prs, []int{9, 11}) {
			t.Fatalf("starts for %v, want #9 and #11", prs)
		}
	})
	t.Run("task claimed: no builder, not stalled", func(t *testing.T) {
		f := base()
		others(&f)
		f.CIFailing = append(f.CIFailing, CIFailure{PR: 12, Head: "fff", Task: "fix-main-branch", FixMain: true, TaskHeld: true})
		got := Decide(f)
		if prs := startPRs(got.Starts); !slices.Equal(prs, []int{9, 11}) {
			t.Fatalf("starts for %v, want #9 and #11 only", prs)
		}
		for _, h := range got.Held {
			if strings.HasPrefix(h.Why, FixMainStalledPrefix) {
				t.Errorf("held %q: someone holds its task", h.Why)
			}
		}
	})
}

// startPRs are the pull requests of starts, in order.
func startPRs(starts []StartRequest) []int {
	var out []int
	for _, s := range starts {
		out = append(out, s.PR)
	}
	return out
}

// #3061: a pull request that only says it fixes main (FixMainRefused) holds
// nothing: a fixer is started, and the pull request is named in Held with
// its own code, the same sentence each run, once however often it is
// listed, so the stuck list says why it can't merge.
func TestDecideMainRedNamesRefusedFixPR(t *testing.T) {
	f := base()
	f.MainRed = true
	f.FixMainRefused = []int{35, 35}
	got := Decide(f)
	if len(got.Starts) != 1 || got.Starts[0].Rule != RuleFixMain {
		t.Fatalf("starts = %+v, want one fixer: the refused pull request doesn't hold the task", got.Starts)
	}
	var refused []Hold
	for _, h := range got.Held {
		if h.Reason == HeldFixMainRefused {
			refused = append(refused, h)
		}
	}
	want := "Main is broken, and PR #35 says it fixes it, but it isn't on the branch Mergepace gave the fix-main task, so it can't merge while main is broken."
	if len(refused) != 1 || refused[0].PR != 35 || refused[0].Why != want || refused[0].Code != "" {
		t.Fatalf("held = %+v, want one fix_main_refused reason for #35: %q", got.Held, want)
	}
	if again := Decide(f); !slices.ContainsFunc(again.Held, func(h Hold) bool { return h.Why == want }) {
		t.Errorf("the next run's held %+v changed the sentence", again.Held)
	}
	// Green main names none.
	f.MainRed = false
	for _, h := range Decide(f).Held {
		if h.Reason == HeldFixMainRefused {
			t.Errorf("main green: held %q", h.Why)
		}
	}
}

// A fix-main pull request nobody is fixing is named in Held, the same
// sentence each run, so the stuck list shows it (#740).
func TestDecideMainRedNamesStalledFixMainPR(t *testing.T) {
	f := base()
	f.MainRed = true
	f.FixMainHeld = true
	f.MainFailed = mainsTestA
	f.LastMerge = ago(4 * time.Hour) // the base hasn't moved since the tries
	f.CIFailing = []CIFailure{{PR: 10, Head: "ccc", Task: "#4", Failed: mainsTestA}, {PR: 12, Head: "fff", Task: "fix-main-branch", FixMain: true}}
	// A builder already tried this head and is no longer running.
	f.Starts = []Start{
		{Role: RoleBuilder, Rule: RuleCIFailing, PR: 12, Head: "fff", At: ago(3 * time.Hour), CalledIn: true, ClaimGranted: true, LastSeen: ago(170 * time.Minute)},
		{Role: RoleBuilder, Rule: RuleCIFailing, PR: 12, Head: "fff", At: ago(time.Hour), CalledIn: true, ClaimGranted: true, LastSeen: ago(50 * time.Minute)},
	}
	got := Decide(f)
	if len(got.Starts) != 0 {
		t.Fatalf("starts = %+v, want none: this head had its tries", got.Starts)
	}
	want := FixMainStalledPrefix + "12, isn't moving: CI is failing on it, and no builder is on it."
	var stalled []string
	for _, h := range got.Held {
		if strings.HasPrefix(h.Why, FixMainStalledPrefix) {
			stalled = append(stalled, h.Why)
		}
	}
	if len(stalled) != 1 || stalled[0] != want {
		t.Fatalf("stalled holds = %q, want [%q]", stalled, want)
	}
	if again := Decide(f); !slices.ContainsFunc(again.Held, func(h Hold) bool { return h.Why == want }) {
		t.Errorf("the next run doesn't give the same sentence: %+v", again.Held)
	}

	// While its builder is still running, it is moving.
	f.Starts[0].LastSeen = ago(time.Minute)
	for _, h := range Decide(f).Held {
		if strings.HasPrefix(h.Why, FixMainStalledPrefix) {
			t.Errorf("held %q while its builder is running", h.Why)
		}
	}
}

// Main red only because a deploy failed (#304): the code may be fine, so no
// fixer is started, the hold says so, and a test run failing still starts one.
func TestDecideDeployOnlyStartsNoFixer(t *testing.T) {
	f := base()
	f.MainRed = true
	f.MainFailed = mainsTestA
	f.MainDeployOnly = true
	got := Decide(f)
	for _, s := range got.Starts {
		if s.Rule == RuleFixMain {
			t.Fatalf("starts = %+v, want no fixer for a failing deploy", got.Starts)
		}
	}
	found := false
	for _, h := range got.Held {
		found = found || strings.Contains(h.Why, "Only a deploy failed on main")
	}
	if !found {
		t.Fatalf("held = %+v, want a hold that says only a deploy failed", got.Held)
	}

	f.MainDeployOnly = false
	got = Decide(f)
	if !slices.ContainsFunc(got.Starts, func(s StartRequest) bool { return s.Rule == RuleFixMain }) {
		t.Fatalf("starts = %+v, want a fixer when a test run fails", got.Starts)
	}
}

// Fixers that take the fix-main task and leave main red don't go on for
// ever: after MaxFixTriesPerHead for one commit a person is told, and a new
// commit counts from zero.
func TestDecideFixMainTriesEnd(t *testing.T) {
	t.Parallel()
	tried := func(n int, head string) Facts {
		f := base()
		f.MainRed, f.MainHead = true, "bbb"
		for i := range n {
			at := ago(time.Duration(i+1) * time.Hour)
			f.Starts = append(f.Starts, Start{Role: RoleBuilder, Rule: RuleFixMain, Task: FixMainTask, Head: head, At: at, CalledIn: true, ClaimGranted: true, LastSeen: at, Ended: true})
		}
		return f
	}
	tests := []struct {
		name  string
		n     int
		head  string
		fixer bool
	}{
		{"a try left", MaxFixTriesPerHead - 1, "bbb", true},
		{"no try left", MaxFixTriesPerHead, "bbb", false},
		{"tries at an older commit", MaxFixTriesPerHead, "aaa", true},
	}
	for _, tc := range tests {
		got := Decide(tried(tc.n, tc.head))
		if starts := slices.ContainsFunc(got.Starts, func(s StartRequest) bool { return s.Rule == RuleFixMain }); starts != tc.fixer {
			t.Errorf("%s: fixer started %v, want %v", tc.name, starts, tc.fixer)
		}
		if held := slices.ContainsFunc(got.Held, func(h Hold) bool { return h.Why == TriedFixMainWhy(MaxFixTriesPerHead) }); held == tc.fixer {
			t.Errorf("%s: held as tried %v, want %v", tc.name, held, !tc.fixer)
		}
	}
}
