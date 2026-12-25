package operator

import (
	"testing"
	"time"

	"github.com/mergepace/mergepace/internal/recovery"
)

// A fix may run only where the workspace chose "Fix what's safe"; an
// unknown mode reads as Tell me and never runs (#826).
func TestMayRunOnlyFixWhatsSafe(t *testing.T) {
	t.Parallel()
	for mode, want := range map[recovery.Mode]bool{
		recovery.ModeFix:     true,
		recovery.ModeTell:    false,
		recovery.ModeOff:     false,
		recovery.Mode(""):    false,
		recovery.Mode("FIX"): false,
	} {
		if got := MayRun(mode); got != want {
			t.Errorf("MayRun(%q) = %v, want %v", mode, got, want)
		}
	}
}

// ask_person, an action off the safe list and one without a target are
// never a fix (#826).
func TestIsFix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		c    recovery.Candidate
		want bool
	}{
		{recovery.Candidate{Action: recovery.UpdateBranch, Target: "#4", For: "#4"}, true},
		{recovery.Candidate{Action: recovery.PauseConnection, Target: "connection 1"}, true},
		{recovery.Candidate{Action: recovery.AskPerson}, false},
		{recovery.Candidate{Action: recovery.AskPerson, Target: "#4"}, false},
		{recovery.Candidate{Action: "merge_now", Target: "#4"}, false},
		{recovery.Candidate{Action: recovery.RunAgain}, false},
	} {
		if got := IsFix(tc.c); got != tc.want {
			t.Errorf("IsFix(%v) = %v, want %v", tc.c, got, tc.want)
		}
	}
}

// A press moves an offered fix to asked or suggested, and a suggested one
// to asked; nothing else, so a second press or an ended fix asks nothing
// (#826).
func TestFixStateMayAsk(t *testing.T) {
	t.Parallel()
	all := []FixState{FixOffered, FixAsked, FixSuggested, FixDone, FixRefused, FixGone, "odd"}
	allowed := map[[2]FixState]bool{
		{FixOffered, FixAsked}:     true,
		{FixOffered, FixSuggested}: true,
		{FixSuggested, FixAsked}:   true,
	}
	for _, from := range all {
		for _, to := range all {
			if got := from.MayAsk(to); got != allowed[[2]FixState{from, to}] {
				t.Errorf("%s.MayAsk(%s) = %v", from, to, got)
			}
		}
		if from.Live() == from.Ends() && from != "odd" {
			t.Errorf("%s: live %v and ends %v", from, from.Live(), from.Ends())
		}
	}
	if FixState("odd").Live() || FixState("odd").Ends() {
		t.Error("an unknown state is live or ends a fix")
	}
}

// Each fix has its own try key, apart from recovery's own (#827).
func TestFixTryKey(t *testing.T) {
	t.Parallel()
	if TryKey(4) == TryKey(5) || TryKey(4) != "operator_fix|4" {
		t.Fatalf("keys %q and %q", TryKey(4), TryKey(5))
	}
	c := recovery.Candidate{Action: recovery.HandOutAgain, Target: "#4"}
	if k := (recovery.Facts{}).Key(c); k == TryKey(4) {
		t.Fatalf("a fix's key is recovery's own: %q", k)
	}
}

// The activity names Mergepace's team and the operator's reason; a
// suggestion an admin applied names that admin, and the reason the
// suggestion gave.
func TestFixBy(t *testing.T) {
	t.Parallel()
	press := Asked{AskedBy: "op", AskedWhy: "stuck all day"}
	if who, why := By(press); who != Team || why != "stuck all day" {
		t.Fatalf("press: %q, %q", who, why)
	}
	applied := Asked{AskedBy: "octo", AskedWhy: "ok", Suggested: true, SuggestedWhy: "stuck all day"}
	if who, why := By(applied); who != "octo" || why != "stuck all day" {
		t.Fatalf("applied: %q, %q", who, why)
	}
	if got := DoneText(Asked{}, "handed #7 out again"); got != "handed #7 out again" {
		t.Fatalf("no reason: %q", got)
	}
	if !MayRunAsked(applied, recovery.ModeOff) || MayRunAsked(press, recovery.ModeTell) || !MayRunAsked(press, recovery.ModeFix) {
		t.Fatal("MayRunAsked")
	}
}

// A suggestion waits for the workspace's admins for 3 days; one with no
// time saved, or not suggested, never shows (#828).
func TestSuggestionOpen(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		state    FixState
		at, now  time.Time
		want     bool
		describe string
	}{
		{FixSuggested, at, at.Add(time.Hour), true, "an hour old"},
		{FixSuggested, at, at.Add(SuggestFor - time.Second), true, "just under 3 days"},
		{FixSuggested, at, at.Add(SuggestFor), false, "3 days old"},
		{FixSuggested, time.Time{}, at, false, "no time saved"},
		{FixOffered, at, at, false, "only offered"},
		{FixAsked, at, at, false, "applied already"},
		{FixRefused, at, at, false, "ended"},
	} {
		if got := SuggestionOpen(tc.state, tc.at, tc.now); got != tc.want {
			t.Errorf("%s: SuggestionOpen = %v, want %v", tc.describe, got, tc.want)
		}
	}
}

// A fix joins a stuck thing's item when its target or what it is for is
// one of that thing's refs (#828).
func TestSameThing(t *testing.T) {
	t.Parallel()
	refs := []string{"", "#12", " task-x "}
	for _, tc := range []struct {
		target, forRef string
		want           bool
	}{
		{"#12", "#12", true},
		{"connection 1", "#12", true},
		{"TASK-X", "", true},
		{"#13", "#14", false},
		{"", "", false},
	} {
		if got := SameThing(tc.target, tc.forRef, refs); got != tc.want {
			t.Errorf("SameThing(%q, %q) = %v, want %v", tc.target, tc.forRef, got, tc.want)
		}
	}
}

// Every safe action has a button's words, and nothing else has (#828).
func TestLabelOnlySafeActions(t *testing.T) {
	t.Parallel()
	for _, a := range recovery.SafeList {
		if a != recovery.AskPerson && Label(a) == "" {
			t.Errorf("safe action %s has no button", a)
		}
	}
	for _, a := range []recovery.Action{recovery.AskPerson, "merge_now", ""} {
		if Label(a) != "" {
			t.Errorf("Label(%q) = %q, want none", a, Label(a))
		}
	}
}
