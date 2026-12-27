package stuck

import "testing"

// With no triage-only launcher, the fix names the one next action, not
// "connection for triages" (#5832).
func TestStartBlockedFixTriage(t *testing.T) {
	t.Parallel()
	if got, want := startBlockedFix("triage"), "Add a connection with only the triage role on Agents › Connections."; got != want {
		t.Fatalf("fix %q, want %q", got, want)
	}
	if got := startBlockedFix("reviewer"); got != "Fix or add a connection for reviewers on the Agents page." {
		t.Fatalf("reviewer fix changed: %q", got)
	}
}
