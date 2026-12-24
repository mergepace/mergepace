package operator

import (
	"testing"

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
