package events

import (
	"slices"
	"testing"
)

// The kinds that name a person: every kind "Delete my account" renamed
// before #2592 (store's pageEventKinds then) and setting_changed, whose
// Agent is the signed-in login too; and none that names an agent.
func TestByPerson(t *testing.T) {
	t.Parallel()
	was := []string{
		"launcher_added", "launcher_removed", "launcher_paused", "launcher_resumed", "launcher_tier_changed", "launcher_roles_changed", "launcher_runs_as_changed", "launcher_runs_as_seen", "launcher_secret_replaced", "launcher_rebound",
		"launch_budget_changed", "launch_paused", "launch_resumed", "worker_key_made", "worker_key_twice",
		"paused_everything", "resumed_everything", "pause_until_changed", "agent_paused", "agent_resumed", "agent_accepted",
		"mode_changed", "agent_merged_in_hand_out", "token_cancelled_all", "usage_report_ignored", "ci_fixed",
		"integration_added", "integration_changed", "integration_removed", "integration_secret_set", "integration_secret_removed", "integration_tested",
		"run_stopped", "launcher_tested",
	}
	want := append(slices.Clone(was), SettingChanged, ProposalApplied, ProposalSkipped, ProposalDropped, TokenCancelled, MergeRecorded, MergeUndone,
		AwayStarted, AwayEnded, AgentForgotten, MergeResumed, CheckRequired, ReferenceMoved, TaskAccepted, BuilderAsked, OperatorFixed,
		// A new address on the Agents page (#843).
		LauncherAddressChanged,
		// Who put the landing label on, or took it off (#1563).
		PRLandLabel)
	slices.Sort(want)
	got := ByPersonKinds()
	if !slices.Equal(got, want) {
		t.Errorf("ByPersonKinds() = %q, want %q", got, want)
	}
	for _, k := range want {
		if !ByPerson(k) {
			t.Errorf("ByPerson(%q) = false, want true", k)
		}
	}
	for _, k := range []string{ClaimGranted, ClaimReleased, PROpened, PRMerged, Review, Approved, CanMerge, TaskAsked, TaskHeld, LauncherBroken, LauncherFixed, ApproveRefused, ProposalAgreed, ""} {
		if ByPerson(k) {
			t.Errorf("ByPerson(%q) = true: its Agent names an agent, not a person", k)
		}
	}
	// A copy: changing it changes nothing here.
	got[0] = "claim_granted"
	if ByPerson("claim_granted") || ByPersonKinds()[0] == "claim_granted" {
		t.Error("ByPersonKinds returned the set itself, not a copy")
	}
}
